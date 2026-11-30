//go:build goonsesh_headless

package main

import (
	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager/config"
)

// The server-only build (the Linux server download, -tags goonsesh_headless): no window, no tray, no
// GTK — it links nothing but the C library, so it runs on any Linux. Setup is done from another
// device's browser at http://<server>:9977.
const guiBuild = false

// Its newer versions come as the server package, not the .deb.
func init() { goonsesh.LinuxPackage = "linux-tar" }

func runApp(*config.Config) { waitForSignal() }
