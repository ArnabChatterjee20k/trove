// Package web holds the built React app.
package web

import "embed"

// Dist is the output of `npm run build`.
//
//go:embed all:dist
var Dist embed.FS
