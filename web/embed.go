// Package web holds the embedded single-page UI.
package web

import "embed"

//go:embed index.html graph.js logo.svg
var FS embed.FS
