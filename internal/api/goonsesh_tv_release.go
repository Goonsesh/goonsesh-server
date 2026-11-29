package api

import (
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"time"
)

// GoonseshTV is not part of the public release (2026-11-24): goonsesh.com shows it to nobody but
// its testers, and a server answers its routes only where it is already in use — a television was
// added, or a channel was made — or where GOONSESH_TV=1 says so. On every other server those paths
// are what any path it never had is: not found. Nothing is deleted or migrated either way.
const goonseshTvEnv = "GOONSESH_TV"

// How long an answer holds: a television asks for a video segment every few seconds.
const goonseshTvOnFor = 30 * time.Second

var (
	goonseshTvOnMu    sync.Mutex
	goonseshTvOnAt    time.Time
	goonseshTvOnValue bool
)

func goonseshTvOn() bool {
	if os.Getenv(goonseshTvEnv) == "1" {
		return true
	}
	goonseshTvOnMu.Lock()
	defer goonseshTvOnMu.Unlock()
	if !goonseshTvOnAt.IsZero() && time.Since(goonseshTvOnAt) < goonseshTvOnFor {
		return goonseshTvOnValue
	}
	goonseshTvMu.Lock()
	devices, _ := goonseshTvDevices()
	var channels []json.RawMessage
	_, _ = goonseshTvReadJSON("channels.json", &channels)
	goonseshTvMu.Unlock()
	goonseshTvOnValue = len(devices) > 0 || len(channels) > 0
	goonseshTvOnAt = time.Now()
	return goonseshTvOnValue
}

// goonseshTvOnly lets a request through where GoonseshTV is in use (goonseshTvOn).
func goonseshTvOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !goonseshTvOn() {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
