package api

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestGoonseshGlobalShuffle(t *testing.T) {
	lib := newCoverLibrary(t)
	a := lib.gallery(lib.scene(0))
	b := lib.gallery(lib.scene(0))
	for _, g := range []int{a, b} {
		lib.photos(g, [2]int{16, 16}, [2]int{16, 16}, [2]int{16, 16})
	}
	read := func(params string) photoShuffle {
		w := httptest.NewRecorder()
		goonseshAlbums(lib.repo).ServeHTTP(w, httptest.NewRequest("GET", "/goonsesh/api/galleries?shuffle_photos=1&per_page=2&"+params, nil))
		var body photoShuffle
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || !body.ShufflePhotos {
			t.Fatal(w.Body.String())
		}
		return body
	}
	seen := map[int]bool{}
	for p := 1; p <= 3; p++ {
		page := read("seed=7&page=" + strconv.Itoa(p))
		if page.Total != 6 || len(page.Images) != 2 {
			t.Fatal(page)
		}
		for _, img := range page.Images {
			if seen[img.ID] {
				t.Fatal("duplicate")
			}
			seen[img.ID] = true
		}
	}
	if read("seed=7").Images[0].ID != read("seed=7").Images[0].ID {
		t.Fatal("unstable")
	}
	if read("exclude="+strconv.Itoa(a)).Total != 3 {
		t.Fatal("excluded album")
	}
	for seed := 1; seed <= 32; seed++ {
		if read("seed=" + strconv.Itoa(seed)).Images[0].GalleryID == b {
			return
		}
	}
	t.Fatal("last album never selected first")
}
