// Package web embeds the static single-binary UI.
package web

import "embed"

// FS holds the UI pages and assets, served by internal/server.
//
//go:embed index.html login.html session.html tokens.html users.html projects.html task.html app.js style.css
var FS embed.FS
