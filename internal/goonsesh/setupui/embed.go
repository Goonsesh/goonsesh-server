// Package setupui is the Goonsesh Server setup screen: sign in with goonsesh, choose the library,
// done. Served by internal/api/goonsesh_setup.go, on this machine's network only.
package setupui

import "embed"

//go:embed index.html setup.css setup.js logo.png icon.png
var Files embed.FS
