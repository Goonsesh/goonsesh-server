package manager

import (
	"path/filepath"

	"github.com/stashapp/stash/internal/manager/config"
)

// goonseshOwnPaths are the server's own folders: previews and covers (generated), pictures (blobs)
// and the transcode cache. A scan never takes them in, even when a library folder holds them: the
// member moved the library's files into a library folder (2026-12-06), and the next scan made a
// gallery of every thumbnail folder and a scene of every preview. Each also as its real path, since
// the same folder can be written two ways (on a Mac, /Volumes/Macintosh HD is a link to "/"). Goonsesh fork.
func goonseshOwnPaths(c *config.Config) []string {
	var out []string
	for _, path := range []string{c.GetGeneratedPath(), c.GetBlobsPath(), c.GetCachePath()} {
		if path == "" {
			continue
		}
		out = append(out, path)
		if real, err := filepath.EvalSymlinks(path); err == nil && real != path {
			out = append(out, real)
		}
	}
	return out
}
