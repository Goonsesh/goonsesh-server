package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"testing"

	"github.com/stashapp/stash/pkg/txn"
)

// A gallery's pictures say which post shows them, and posted=no / yes leave the others out, in the
// gallery's order and pages.
func TestGoonseshGalleryPostedFilter(t *testing.T) {
	lib := newCoverLibrary(t)
	gallery := lib.gallery(lib.scene(0))
	photos := lib.photos(gallery, [2]int{1600, 1200}, [2]int{1600, 1200}, [2]int{1600, 1200}, [2]int{1600, 1200})

	goonseshPosted.mu.Lock()
	saved := goonseshPosted.state
	goonseshPosted.state = goonseshPostedState{Found: map[string]goonseshPostedFound{
		strconv.Itoa(photos[1]): {PostID: "postA", Index: 2, Hash: "00000000000000ff"},
		strconv.Itoa(photos[3]): {PostID: "postB", Index: 0, Hash: "ff00000000000000"},
	}}
	goonseshPosted.mu.Unlock()
	defer func() {
		goonseshPosted.mu.Lock()
		goonseshPosted.state = saved
		goonseshPosted.mu.Unlock()
	}()

	list := func(posted string, page, perPage int) ([]int, int, []goonseshGalleryImage) {
		var images []goonseshGalleryImage
		var count int
		if err := txn.WithReadTxn(context.Background(), lib.repo.TxnManager, func(ctx context.Context) error {
			var err error
			images, count, err = goonseshGalleryImagesPosted(ctx, lib.repo, gallery, page, perPage, posted, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, img := range images {
			ids = append(ids, img.ID)
		}
		return ids, count, images
	}
	same := func(a, b []int) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	ids, count, images := list("", 1, 60)
	if count != 4 || !same(ids, photos) {
		t.Fatalf("all: %v (%d)", ids, count)
	}
	for _, img := range images {
		want := img.ID == photos[1] || img.ID == photos[3]
		if (img.Posted != nil) != want {
			t.Errorf("picture %d: posted %+v", img.ID, img.Posted)
		}
	}
	if images[1].Posted == nil || images[1].Posted.PostID != "postA" || images[1].Posted.Index != 2 {
		t.Errorf("the posted picture: %+v", images[1].Posted)
	}
	if ids, count, _ := list("no", 1, 60); count != 2 || !same(ids, []int{photos[0], photos[2]}) {
		t.Errorf("posted=no: %v (%d)", ids, count)
	}
	if ids, count, _ := list("yes", 1, 60); count != 2 || !same(ids, []int{photos[1], photos[3]}) {
		t.Errorf("posted=yes: %v (%d)", ids, count)
	}
	if ids, count, _ := list("no", 2, 1); count != 2 || !same(ids, []int{photos[2]}) {
		t.Errorf("posted=no, second page of one: %v (%d)", ids, count)
	}
}

// "Found on goonsesh" on the albums overview keeps only the albums with a posted picture, counts and
// pages only those, and says "found": true; without it the overview is unchanged.
func TestGoonseshAlbumsFoundFilter(t *testing.T) {
	lib := newCoverLibrary(t)
	first := lib.gallery(lib.scene(0))
	firstPhotos := lib.photos(first, [2]int{1600, 1200}, [2]int{1600, 1200})
	plain := lib.gallery(lib.scene(0))
	lib.photos(plain, [2]int{1600, 1200})
	last := lib.gallery(lib.scene(0))
	lastPhotos := lib.photos(last, [2]int{1600, 1200})

	goonseshPosted.mu.Lock()
	saved := goonseshPosted.state
	goonseshPosted.state = goonseshPostedState{Found: map[string]goonseshPostedFound{
		strconv.Itoa(firstPhotos[1]): {PostID: "postA", Hash: "00000000000000ff"},
		strconv.Itoa(lastPhotos[0]):  {PostID: "postB", Hash: "ff00000000000000"},
	}}
	goonseshPosted.mu.Unlock()
	defer func() {
		goonseshPosted.mu.Lock()
		goonseshPosted.state = saved
		goonseshPosted.mu.Unlock()
	}()

	type answer struct {
		Galleries []goonseshAlbum `json:"galleries"`
		Total     int             `json:"total"`
		Found     *bool           `json:"found"`
	}
	list := func(query string) ([]int, answer) {
		rec := httptest.NewRecorder()
		goonseshAlbums(lib.repo)(rec, httptest.NewRequest(http.MethodGet, "/goonsesh/api/galleries?"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", query, rec.Code, rec.Body.String())
		}
		var got answer
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, album := range got.Galleries {
			ids = append(ids, album.ID)
		}
		return ids, got
	}
	sorted := func(ids []int) []int {
		out := append([]int(nil), ids...)
		sort.Ints(out)
		return out
	}

	if ids, got := list("found=1"); got.Total != 2 || got.Found == nil || !*got.Found || fmt.Sprint(sorted(ids)) != fmt.Sprint([]int{first, last}) {
		t.Fatalf("found=1: %v total %d found %v, want albums %d and %d", ids, got.Total, got.Found, first, last)
	}
	one, got := list("found=1&per_page=1&page=1")
	two, _ := list("found=1&per_page=1&page=2")
	if got.Total != 2 || len(one) != 1 || len(two) != 1 || fmt.Sprint(sorted(append(one, two...))) != fmt.Sprint([]int{first, last}) {
		t.Errorf("found=1, a page of one: %v then %v (total %d)", one, two, got.Total)
	}
	if ids, got := list(""); got.Total != 3 || len(ids) != 3 || got.Found != nil {
		t.Errorf("without found: %v total %d found %v", ids, got.Total, got.Found)
	}

	goonseshPosted.mu.Lock()
	goonseshPosted.state = goonseshPostedState{}
	goonseshPosted.mu.Unlock()
	if ids, got := list("found=1"); got.Total != 0 || len(ids) != 0 || got.Found == nil {
		t.Errorf("nothing posted: %v total %d found %v", ids, got.Total, got.Found)
	}
}
