// Package web holds the browser UI's files: the html/template sources and the
// static assets (CSS, JS, fonts, icons). The handlers live in internal/web;
// this package only embeds the files so the binary carries them. The
// mockups in web/mockups are reference material and are not embedded.
package web

import "embed"

// Files holds templates/ and static/.
//
//go:embed templates static
var Files embed.FS
