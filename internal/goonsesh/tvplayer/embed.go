// Package tvplayer is GoonseshTV for a television: goonsesh-tv, a small program that plays the
// channels with mpv, full screen (a Raspberry Pi on the TV's HDMI, no desktop needed), and
// install.sh, which sets it up to start with the Pi. Served by internal/api/goonsesh_tv_device.go
// on the home network only.
package tvplayer

import "embed"

//go:embed goonsesh-tv install.sh
var Files embed.FS
