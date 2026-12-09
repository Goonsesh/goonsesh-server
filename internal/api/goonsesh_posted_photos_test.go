package api

import (
	"context"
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
			images, count, err = goonseshGalleryImagesPosted(ctx, lib.repo, gallery, page, perPage, posted)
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
