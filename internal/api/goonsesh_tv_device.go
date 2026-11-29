package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/goonsesh/tvplayer"
)

// GoonseshTV on a television (an old Raspberry Pi on the HDMI port, running by
// itself): a device in the house — a Raspberry Pi with mpv, the
// goonsesh-tv program (internal/goonsesh/tvplayer) — watches the channels without a goonsesh login.
// The owner adds it on goonsesh.com (the TV guide) and gets a key once; the device shows the key
// with every request. A key opens GoonseshTV and nothing else — the plan and the scenes' streams —
// and only on this machine's own network, never through the relay. Kept as a hash, revoked by
// removing the device.

const (
	goonseshTvMaxDevices = 10
	goonseshTvDeviceHdr  = "X-Goonsesh-Device"
	// How often a device's "last seen" is written down: not on every video segment.
	goonseshTvSeenEvery = time.Minute
)

type goonseshTvDevice struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	KeyHash   string `json:"keyHash,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	LastSeen  int64  `json:"lastSeen,omitempty"`
}

func goonseshTvKeyHash(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:])
}

func goonseshTvDevices() ([]goonseshTvDevice, error) {
	devices := []goonseshTvDevice{}
	_, err := goonseshTvReadJSON("devices.json", &devices)
	return devices, err
}

// goonseshTvDevicesOut is the list as the owner sees it: no hashes.
func goonseshTvDevicesOut(devices []goonseshTvDevice) []goonseshTvDevice {
	out := make([]goonseshTvDevice, 0, len(devices))
	for _, d := range devices {
		d.KeyHash = ""
		out = append(out, d)
	}
	return out
}

// goonseshTvDeviceList answers the owner (goonsesh.com's guide) with the devices and this
// server's address in the house, for the install command.
func goonseshTvDeviceList(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		goonseshTvMu.Lock()
		devices, err := goonseshTvDevices()
		goonseshTvMu.Unlock()
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"devices": goonseshTvDevicesOut(devices), "lanUrl": agent.Status().PublicURL})
	}
}

// goonseshTvDeviceAdd makes a device and its key ({"name": "Living room"}): the key is in this
// answer and nowhere else, ever.
func goonseshTvDeviceAdd(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		name := cleanGoonseshName(in.Name)
		if name == "" {
			name = "TV"
		}
		if len([]rune(name)) > goonseshTvNameMax {
			name = string([]rune(name)[:goonseshTvNameMax])
		}
		goonseshTvMu.Lock()
		defer goonseshTvMu.Unlock()
		devices, err := goonseshTvDevices()
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if len(devices) >= goonseshTvMaxDevices {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "at most 10 devices"})
			return
		}
		id, key := make([]byte, 4), make([]byte, 24)
		_, _ = rand.Read(id)
		_, _ = rand.Read(key)
		keyText := hex.EncodeToString(key)
		device := goonseshTvDevice{ID: hex.EncodeToString(id), Name: name, KeyHash: goonseshTvKeyHash(keyText), CreatedAt: time.Now().UnixMilli()}
		devices = append(devices, device)
		if err := goonseshTvWriteJSON("devices.json", devices); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		device.KeyHash = ""
		writeGoonseshJSON(w, http.StatusOK, map[string]any{
			"device": device, "key": keyText,
			"devices": goonseshTvDevicesOut(devices), "lanUrl": agent.Status().PublicURL,
		})
	}
}

// goonseshTvDeviceRemove takes a device's key away (a POST: goonseshCORS allows GET and POST).
func goonseshTvDeviceRemove(agent *goonsesh.Agent) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "deviceId")
		goonseshTvMu.Lock()
		defer goonseshTvMu.Unlock()
		devices, err := goonseshTvDevices()
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		kept := devices[:0]
		for _, d := range devices {
			if d.ID != id {
				kept = append(kept, d)
			}
		}
		if err := goonseshTvWriteJSON("devices.json", kept); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"devices": goonseshTvDevicesOut(kept), "lanUrl": agent.Status().PublicURL})
	}
}

// goonseshTvDeviceKey admits a request carrying a device's key — in the X-Goonsesh-Device header
// (the program sends it with every request, mpv with every stream) or as ?k=.
func goonseshTvDeviceKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(goonseshTvDeviceHdr)
		if key == "" {
			key = r.URL.Query().Get("k")
		}
		if key == "" {
			writeGoonseshJSON(w, http.StatusUnauthorized, map[string]string{"error": "no device key"})
			return
		}
		hash := []byte(goonseshTvKeyHash(key))
		goonseshTvMu.Lock()
		devices, err := goonseshTvDevices()
		found := -1
		if err == nil {
			for i, d := range devices {
				if subtle.ConstantTimeCompare(hash, []byte(d.KeyHash)) == 1 {
					found = i
				}
			}
		}
		if found >= 0 && time.Since(time.UnixMilli(devices[found].LastSeen)) > goonseshTvSeenEvery {
			devices[found].LastSeen = time.Now().UnixMilli()
			_ = goonseshTvWriteJSON("devices.json", devices)
		}
		goonseshTvMu.Unlock()
		if found < 0 {
			writeGoonseshJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown device — add it again in GoonseshTV on goonsesh.com"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mountGoonseshTvDeviceRoutes: what a television in the house reads — on this machine's own
// routes only (getGoonseshRoutes), never the relay's, and from the home network only.
//
//	/goonsesh/device/install.sh   the installer for a Raspberry Pi (no key: it holds none)
//	/goonsesh/device/goonsesh-tv  the program it installs
//	/goonsesh/device/tv           the channels and today's plan (key)
//	/goonsesh/device/scene/<id>/… a scene's stream, the file or the transcode (key)
func (s *Server) mountGoonseshTvDeviceRoutes(r chi.Router) {
	repo := s.manager.Repository
	scenes := sceneRoutes{
		routes:            routes{txnManager: repo.TxnManager},
		sceneFinder:       repo.Scene,
		fileGetter:        repo.File,
		captionFinder:     repo.File,
		sceneMarkerFinder: repo.SceneMarker,
		tagFinder:         repo.Tag,
	}
	r.Group(func(r chi.Router) {
		r.Use(goonseshTvOnly)
		r.Use(goonseshLocalOnly)
		r.Get(goonseshPrefix+"/device/install.sh", goonseshTvInstaller)
		r.Get(goonseshPrefix+"/device/goonsesh-tv", goonseshTvProgram)
		r.Group(func(r chi.Router) {
			r.Use(goonseshTvDeviceKey)
			r.Get(goonseshPrefix+"/device/tv", goonseshTvHandler(repo))
			r.Route(goonseshPrefix+"/device/scene/{sceneId}", func(r chi.Router) {
				r.Use(scenes.SceneCtx)
				r.Get("/stream", scenes.StreamDirect)
				r.Get("/stream.m3u8", scenes.StreamHLS)
				r.Get("/stream.m3u8/{segment}.ts", scenes.StreamHLSSegment)
			})
		})
	})
}

// goonseshTvInstaller is install.sh with this server's address in it — the one the Raspberry Pi
// fetched it from: `curl -fsSL http://<server>/goonsesh/device/install.sh | sudo bash -s -- <key>`.
func goonseshTvInstaller(w http.ResponseWriter, r *http.Request) {
	script, err := fs.ReadFile(tvplayer.Files, "install.sh")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	server := "http://" + r.Host
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(bytes.ReplaceAll(script, []byte("__GOONSESH_SERVER__"), []byte(server)))
}

func goonseshTvProgram(w http.ResponseWriter, r *http.Request) {
	program, err := fs.ReadFile(tvplayer.Files, "goonsesh-tv")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/x-python; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(program)
}
