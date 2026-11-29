package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// GoonseshTV's routes do not exist on a server that never used it, and do with GOONSESH_TV=1.
func TestGoonseshTvIsOffUnlessInUse(t *testing.T) {
	reached := false
	handler := goonseshTvOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	ask := func() int {
		goonseshTvOnAt = time.Time{}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/goonsesh/api/tv", nil))
		return recorder.Code
	}

	t.Setenv(goonseshTvEnv, "")
	if code := ask(); code != http.StatusNotFound || reached {
		t.Fatalf("a server that never used GoonseshTV answered %d (reached: %v)", code, reached)
	}
	t.Setenv(goonseshTvEnv, "1")
	if code := ask(); code != http.StatusNoContent || !reached {
		t.Fatalf("GOONSESH_TV=1 answered %d (reached: %v)", code, reached)
	}
}
