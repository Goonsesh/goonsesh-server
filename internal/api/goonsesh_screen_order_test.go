package api

import (
	"context"
	"net/url"
	"reflect"
	"testing"
)

func TestGalleriesInOrderComeWholeInTheirOrderSkippingTheWrongShape(t *testing.T) {
	lib := newCoverLibrary(t)
	first := lib.gallery(lib.scene(0))
	a := lib.photos(first, [2]int{1600, 900}, [2]int{900, 1600}, [2]int{1600, 900})
	second := lib.gallery(lib.scene(0))
	b := lib.photos(second, [2]int{1600, 900}, [2]int{1600, 900})

	q := url.Values{"orientation": {"landscape"}, "quality": {"any"}, "order": {"galleries"}, "seq": {"test"}}
	next := func() int {
		t.Helper()
		id, err := goonseshNextGalleryPhotoID(context.Background(), lib.repo, q)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	got := []int{next(), next(), next(), next()}
	wantA := []int{a[0], a[2]} // the portrait one skipped
	var order [][]int
	if got[0] == a[0] {
		order = [][]int{wantA, b}
	} else {
		order = [][]int{b, wantA}
	}
	want := append(append([]int{}, order[0]...), order[1]...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A new round after every gallery came once.
	if fifth := next(); fifth != a[0] && fifth != b[0] {
		t.Fatalf("a new round starts with a gallery's first photo, got %d", fifth)
	}
	// Another consumer keeps its own place.
	other := url.Values{"orientation": {"landscape"}, "quality": {"any"}, "order": {"galleries"}, "seq": {"other"}}
	if id, err := goonseshNextGalleryPhotoID(context.Background(), lib.repo, other); err != nil || (id != a[0] && id != b[0]) {
		t.Fatalf("other consumer: %d %v", id, err)
	}
}
