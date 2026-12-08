package mcpserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// UTCP (https://www.utcp.io) exposes the MCP tools as plain HTTP: GET /utcp returns a manual
// describing each tool, and its call template POSTs the tool's arguments as the JSON body to
// /utcp/{tool}. Both keep the ?agent=&project= query, so changes are attributed as over MCP.
//
// Auth is off by default. With AGENT_KANBAN_TOKEN set, the manual declares it as an api_key auth
// whose value the client fills from its own ${TOKEN} variable, so the token never appears in the manual.

// withToken requires "Authorization: Bearer <token>" when a token is set (for /mcp and /utcp).
func withToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, got, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
		if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "missing or wrong bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// noCrossSite refuses requests from other sites' pages. Serving /mcp or the manual adds the agent
// as a member even on a GET, which CrossOriginProtection lets through (an <img src=".../utcp?agent=x">).
// Browsers send Sec-Fetch-Site; agents and UTCP clients don't, so they pass.
func noCrossSite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// session connects an in-process client to srv, so UTCP calls run the exact MCP tool code.
// ponytail: one MCP handshake per HTTP request, cheap in-memory; pool sessions if it ever shows in a profile.
func session(ctx context.Context, srv *mcp.Server) (*mcp.ClientSession, error) {
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	return mcp.NewClient(&mcp.Implementation{Name: "utcp"}, nil).Connect(ctx, ct, nil)
}

func utcpManual(get func(*http.Request) *mcp.Server, version, baseURL string, auth bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv := get(r)
		if srv == nil {
			http.Error(w, "unknown project", http.StatusNotFound)
			return
		}
		cs, err := session(r.Context(), srv)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer cs.Close()
		tools := []any{}
		for t, err := range cs.Tools(r.Context(), nil) {
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			tmpl := map[string]any{
				"name":               "agent-kanban",
				"call_template_type": "http",
				"http_method":        "POST",
				"url":                baseURL + "/utcp/" + t.Name + "?" + r.URL.RawQuery,
				"content_type":       "application/json",
				"body_field":         "body",
			}
			if auth {
				tmpl["auth"] = map[string]any{"auth_type": "api_key", "api_key": "Bearer ${TOKEN}", "var_name": "Authorization", "location": "header"}
			}
			tools = append(tools, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				// the tool's own arguments travel as the request body (body_field), so their JSON types survive
				"inputs": map[string]any{"type": "object", "required": []string{"body"},
					"properties": map[string]any{"body": t.InputSchema}},
				"outputs":            map[string]any{"type": "string"},
				"tags":               []string{"kanban"}, // the reference client's default search matches tags and descriptions
				"tool_call_template": tmpl,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"utcp_version": "1.0.1", "manual_version": version, "tools": tools})
	})
}

// utcpCall runs one tool. UTCP clients send no body (and no Content-Type) for a tool called without
// arguments, so CSRF is blocked by Sec-Fetch-Site/Origin (CrossOriginProtection), not by requiring JSON.
func utcpCall(get func(*http.Request) *mcp.Server) http.Handler {
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv := get(r)
		if srv == nil {
			http.Error(w, "unknown project", http.StatusNotFound)
			return
		}
		args := map[string]any{}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 20<<20)).Decode(&args); err != nil && err != io.EOF {
			http.Error(w, "bad request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		// UTCP clients send arguments not under "body" as query params, which would silently be dropped
		for k := range r.URL.Query() {
			if k != "agent" && k != "project" {
				http.Error(w, `unexpected query parameter "`+k+`": send the tool's arguments under "body"`, http.StatusBadRequest)
				return
			}
		}
		cs, err := session(r.Context(), srv)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer cs.Close()
		res, err := cs.CallTool(r.Context(), &mcp.CallToolParams{Name: r.PathValue("tool"), Arguments: args})
		if err != nil {
			var rpc *jsonrpc.Error
			if errors.As(err, &rpc) && (rpc.Code == jsonrpc.CodeInvalidParams || rpc.Code == jsonrpc.CodeMethodNotFound) {
				http.Error(w, err.Error(), http.StatusBadRequest) // unknown tool
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if res.IsError {
			w.WriteHeader(http.StatusBadRequest)
		}
		for _, c := range res.Content {
			if t, ok := c.(*mcp.TextContent); ok {
				io.WriteString(w, t.Text)
			}
		}
	}))
}
