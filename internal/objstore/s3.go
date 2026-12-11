// S3 bucket: a small S3 REST client (GET, PUT, DELETE, ListObjectsV2) signed with AWS Signature V4,
// using only the standard library. It works with AWS S3 and S3-compatible servers (RustFS, MinIO, R2).
//
// URL:   s3://bucket/prefix?region=eu-west-1&endpoint=http://127.0.0.1:9000
//   - endpoint set   → path-style requests:      <endpoint>/<bucket>/<key>   (RustFS, MinIO, R2)
//   - endpoint unset → virtual-hosted requests:  https://<bucket>.s3.<region>.amazonaws.com/<key>
//
// Credentials: AGENT_KANBAN_S3_ACCESS_KEY_ID / AGENT_KANBAN_S3_SECRET_ACCESS_KEY, else the standard
// AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY / AWS_SESSION_TOKEN (all three from one source; optional
// AGENT_KANBAN_S3_SESSION_TOKEN). Region: ?region=, AGENT_KANBAN_S3_REGION,
// AWS_REGION, AWS_DEFAULT_REGION, else us-east-1.
package objstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

type s3Bucket struct {
	base                       *url.URL // where object paths are appended: endpoint/bucket or https://bucket.s3.region.amazonaws.com
	region, key, secret, token string
	http                       *http.Client
}

func newS3(u *url.URL, env func(string) string) (Bucket, error) {
	bucket := u.Host
	if bucket == "" {
		return nil, errors.New("s3 url needs a bucket: s3://bucket/prefix")
	}
	q := u.Query()
	b := &s3Bucket{
		region: firstEnv(env, q.Get("region"), "AGENT_KANBAN_S3_REGION", "AWS_REGION", "AWS_DEFAULT_REGION"),
		http:   &http.Client{Timeout: 30 * time.Second},
	}
	// Key, secret and token come from one source together: mixing an AWS SSO session token into
	// agent-kanban's own static keys would make every request fail with 403.
	src := "AWS_"
	if env("AGENT_KANBAN_S3_ACCESS_KEY_ID") != "" {
		src = "AGENT_KANBAN_S3_"
	}
	b.key, b.secret, b.token = env(src+"ACCESS_KEY_ID"), env(src+"SECRET_ACCESS_KEY"), env(src+"SESSION_TOKEN")
	if b.region == "" {
		b.region = "us-east-1"
	}
	if !validRegion.MatchString(b.region) { // it goes into the AWS hostname below
		return nil, fmt.Errorf("s3: invalid region %q", b.region)
	}
	if b.key == "" || b.secret == "" {
		return nil, errors.New("s3: set AGENT_KANBAN_S3_ACCESS_KEY_ID and AGENT_KANBAN_S3_SECRET_ACCESS_KEY (or AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY)")
	}
	var err error
	if ep := q.Get("endpoint"); ep != "" {
		b.base, err = url.Parse(strings.TrimRight(ep, "/") + "/" + bucket)
	} else {
		b.base, err = url.Parse("https://" + bucket + ".s3." + b.region + ".amazonaws.com")
	}
	return b, err
}

// validRegion is an AWS region name, e.g. eu-west-1.
var validRegion = regexp.MustCompile(`^[a-z0-9-]+$`)

// firstEnv returns v, else the first of the environment variables that is set.
func firstEnv(env func(string) string, v string, names ...string) string {
	for _, n := range names {
		if v != "" {
			break
		}
		v = env(n)
	}
	return v
}

func (b *s3Bucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	resp, body, err := b.do(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, "", err
	}
	return body, etag(resp), nil
}

func (b *s3Bucket) Put(ctx context.Context, key string, data []byte, ifMatch string) (string, error) {
	h := http.Header{"Content-Type": {"application/json"}}
	// Conditional writes (S3 supports both since 2024; RustFS and MinIO too):
	// If-None-Match: * creates only when the key is absent; If-Match: <etag> replaces only that version.
	// A lost race answers 412 Precondition Failed (or 409 ConditionalRequestConflict while another write is in flight).
	switch ifMatch {
	case "":
	case "*":
		h.Set("If-None-Match", "*")
	default:
		h.Set("If-Match", `"`+ifMatch+`"`)
	}
	resp, _, err := b.do(ctx, http.MethodPut, key, nil, h, data)
	if err != nil {
		return "", err
	}
	return etag(resp), nil
}

func (b *s3Bucket) Delete(ctx context.Context, key string) error {
	_, _, err := b.do(ctx, http.MethodDelete, key, nil, nil, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// List pages through ListObjectsV2 (1000 keys a page).
func (b *s3Bucket) List(ctx context.Context, prefix string) (map[string]string, error) {
	out := map[string]string{}
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	for {
		_, body, err := b.do(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Contents []struct {
				Key  string
				ETag string
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		if err := xml.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("s3 list: %w", err)
		}
		for _, c := range page.Contents {
			out[c.Key] = strings.Trim(c.ETag, `"`)
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return out, nil
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

func etag(r *http.Response) string { return strings.Trim(r.Header.Get("ETag"), `"`) }

// do sends one signed request. key "" addresses the bucket itself (for listing).
func (b *s3Bucket) do(ctx context.Context, method, key string, q url.Values, h http.Header, body []byte) (*http.Response, []byte, error) {
	u := *b.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + key
	u.RawQuery = canonicalQuery(q)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	for k, v := range h {
		req.Header[k] = v
	}
	if b.token != "" {
		req.Header.Set("X-Amz-Security-Token", b.token)
	}
	b.sign(req, body, time.Now())
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, nil, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, fmt.Errorf("s3 %s %s: %w", method, key, fs.ErrNotExist)
	case resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusConflict:
		return nil, nil, fmt.Errorf("s3 %s %s: %w", method, key, ErrPrecondition)
	case resp.StatusCode >= 300:
		return nil, nil, fmt.Errorf("s3 %s %s: %s: %s", method, key, resp.Status, bytes.TrimSpace(data[:min(len(data), 300)]))
	}
	return resp, data, nil
}

// sign adds AWS Signature V4 headers to req. It signs host and every header already set on req.
// Steps follow AWS's "Create a signed AWS API request" guide:
// canonical request → string to sign → signing key (HMAC chain over date/region/service) → signature.
func (b *s3Bucket) sign(req *http.Request, body []byte, now time.Time) {
	now = now.UTC()
	amzDate, day := now.Format("20060102T150405Z"), now.Format("20060102")
	payload := sha256.Sum256(body)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(payload[:]))

	// Canonical headers: lowercase names, sorted, trimmed values, each line "name:value\n".
	hdr := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		hdr[strings.ToLower(k)] = strings.TrimSpace(strings.Join(v, ","))
	}
	names := slices.Sorted(maps.Keys(hdr))
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + hdr[n] + "\n")
	}
	signed := strings.Join(names, ";")

	// S3 canonical URI: each path segment URI-encoded once (not twice, unlike other services).
	canonical := strings.Join([]string{req.Method, uriEncode(req.URL.Path, false), req.URL.RawQuery,
		ch.String(), signed, hex.EncodeToString(payload[:])}, "\n")
	scope := day + "/" + b.region + "/s3/aws4_request"
	cr := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(cr[:])

	k := hmacSHA256([]byte("AWS4"+b.secret), day)
	for _, part := range []string{b.region, "s3", "aws4_request"} {
		k = hmacSHA256(k, part)
	}
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+b.key+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// canonicalQuery sorts the parameters and encodes keys and values the SigV4 way (%20, never +).
// The same string is sent on the wire, so what is signed is exactly what the server sees.
func canonicalQuery(q url.Values) string {
	parts := make([]string, 0, len(q))
	for k, vs := range q {
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes everything but A-Z a-z 0-9 - _ . ~ (and '/' unless encodeSlash).
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || c == '/' && !encodeSlash {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
