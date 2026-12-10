package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stashapp/stash/internal/goonsesh"
)

// goonsesh.com opens the app's window only for a browser on this computer.
func TestTheWindowOpensOnlyForABrowserOnThisComputer(t *testing.T) {
	shown := 0
	goonsesh.AttachShowWindow(func() { shown++ })
	t.Cleanup(func() { goonsesh.AttachShowWindow(nil) })

	ask := func(ip string) int {
		r := httptest.NewRequest(http.MethodPost, "/goonsesh/api/window", nil)
		r = r.WithContext(context.WithValue(r.Context(), IPCtxKey, net.ParseIP(ip)))
		w := httptest.NewRecorder()
		goonseshShowWindowHere(w, r)
		return w.Code
	}
	if code := ask("127.0.0.1"); code != http.StatusOK || shown != 1 {
		t.Fatalf("this computer: %d, shown %d", code, shown)
	}
	if code := ask("192.168.0.77"); code != http.StatusForbidden || shown != 1 {
		t.Fatalf("another computer on the network: %d, shown %d", code, shown)
	}

	goonsesh.AttachShowWindow(nil)
	if code := ask("::1"); code != http.StatusConflict {
		t.Fatalf("no window (a server on its own): %d", code)
	}
}
