package api

import (
	"net/http"
)

// GoonseshTV is for everybody since 0.2.17, until then for goonsesh's testers
// only. It is on unless the member switches it off in this app's settings (Library: GoonseshTV).
// Off, its routes are what any path the server never had is, not found: goonsesh.com shows no way
// in (the status says "tv": false), and its stream on the home network (goonsesh_tv_stream.go) is
// off too. Its channels stay as they are, for when it is on again. They are set on goonsesh.com.
func goonseshTvOn() bool {
	return goonseshBoard.tvEnabled()
}

// goonseshTvOnly lets a request through where GoonseshTV is on (goonseshTvOn).
func goonseshTvOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !goonseshTvOn() {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
