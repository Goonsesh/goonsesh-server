package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stashapp/stash/pkg/models"
)

// A name confirmed on a video is on its photo album too: the tag panel's change
// and the bulk edit both reach the albums under the video; the member's marks stay the video's.
func TestAVideosNamesReachItsAlbums(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	album := lib.gallery(scene)
	apart := lib.gallery(lib.scene(0)) // under another video

	credit := func(body string) {
		t.Helper()
		var found *models.Scene
		lib.write(func(ctx context.Context) error {
			var err error
			found, err = lib.repo.Scene.Find(ctx, scene)
			return err
		})
		req := httptest.NewRequest(http.MethodPost, "/credits", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), sceneKey, found))
		rec := httptest.NewRecorder()
		goonseshSceneCredits(lib.repo)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	names := func(id int) (tags []string, studio *int) {
		lib.write(func(ctx context.Context) error {
			g, err := lib.repo.Gallery.Find(ctx, id)
			if err != nil {
				return err
			}
			if err := g.LoadTagIDs(ctx, lib.repo.Gallery); err != nil {
				return err
			}
			for _, tagID := range g.TagIDs.List() {
				tag, err := lib.repo.Tag.Find(ctx, tagID)
				if err != nil {
					return err
				}
				tags = append(tags, tag.Name)
			}
			studio = g.StudioID
			return nil
		})
		return tags, studio
	}

	credit(`{"action":"add","type":"tag","name":"Blonde"}`)
	if tags, _ := names(album); len(tags) != 1 || tags[0] != "Blonde" {
		t.Fatalf("the album's tags after confirming one on the video: %v", tags)
	}
	if tags, _ := names(apart); len(tags) != 0 {
		t.Fatalf("an album under another video got %v", tags)
	}

	credit(`{"action":"add","type":"studio","name":"Blacked"}`)
	if _, studio := names(album); studio == nil {
		t.Fatal("the video's studio did not reach its album")
	}
	credit(`{"action":"remove","type":"studio"}`)
	if _, studio := names(album); studio != nil {
		t.Fatalf("the video's studio taken off stayed on its album: %d", *studio)
	}

	credit(`{"action":"remove","type":"tag","name":"Blonde"}`)
	if tags, _ := names(album); len(tags) != 0 {
		t.Fatalf("a tag taken off the video stayed on its album: %v", tags)
	}

	// Many videos at once: the same.
	req := httptest.NewRequest(http.MethodPost, "/scenes/edit", strings.NewReader(
		`{"ids":[`+strconv.Itoa(scene)+`],"changes":[{"action":"add","type":"tag","name":"Outdoor"}]}`))
	rec := httptest.NewRecorder()
	goonseshScenesEdit(lib.repo)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk edit: %d %s", rec.Code, rec.Body.String())
	}
	if tags, _ := names(album); len(tags) != 1 || tags[0] != "Outdoor" {
		t.Fatalf("the album's tags after a bulk edit of its video: %v", tags)
	}

	// The member's marks are the video's alone.
	var mark int
	lib.write(func(ctx context.Context) error {
		var err error
		mark, err = goonseshMarkTag(ctx, lib.repo, goonseshTagFavorite)
		if err != nil {
			return err
		}
		return goonseshShareWithAlbums(ctx, lib.repo, scene, models.ScenePartial{
			TagIDs: &models.UpdateIDs{IDs: []int{mark}, Mode: models.RelationshipUpdateModeAdd},
		})
	})
	if tags, _ := names(album); len(tags) != 1 {
		t.Fatalf("a mark reached the album: %v", tags)
	}
}

// Once, for the albums already under a video: each gets the video's names it
// lacks, never the marks; an album's own names and studio stay. A second run changes nothing.
func TestTheAlbumsGetTheirVideosNamesOnce(t *testing.T) {
	lib := newCoverLibrary(t)
	scene := lib.scene(0)
	bare := lib.gallery(scene)
	named := lib.gallery(scene)
	var alone int // under no video
	lib.write(func(ctx context.Context) error {
		g := &models.Gallery{}
		err := lib.repo.Gallery.Create(ctx, &models.CreateGalleryInput{Gallery: g})
		alone = g.ID
		return err
	})

	tag := func(ctx context.Context, name string) int {
		created := &models.Tag{Name: name}
		if err := lib.repo.Tag.Create(ctx, &models.CreateTagInput{Tag: created}); err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	var blonde, own, studio, other int
	lib.write(func(ctx context.Context) error {
		blonde, own = tag(ctx, "Blonde"), tag(ctx, "Pool")
		mark, err := goonseshMarkTag(ctx, lib.repo, goonseshTagFavorite)
		if err != nil {
			return err
		}
		for _, name := range []string{"Blacked", "Vixen"} {
			s := &models.Studio{Name: name}
			if err := lib.repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: s}); err != nil {
				return err
			}
			if studio == 0 {
				studio = s.ID
			} else {
				other = s.ID
			}
		}
		if _, err := lib.repo.Scene.UpdatePartial(ctx, scene, models.ScenePartial{
			TagIDs:   &models.UpdateIDs{IDs: []int{blonde, mark}, Mode: models.RelationshipUpdateModeSet},
			StudioID: models.NewOptionalInt(studio),
		}); err != nil {
			return err
		}
		_, err = lib.repo.Gallery.UpdatePartial(ctx, named, models.GalleryPartial{
			TagIDs:   &models.UpdateIDs{IDs: []int{own}, Mode: models.RelationshipUpdateModeSet},
			StudioID: models.NewOptionalInt(other),
		})
		return err
	})

	n, err := goonseshAlbumNamesCatchUp(context.Background(), lib.repo)
	if err != nil || n != 2 {
		t.Fatalf("catch-up: %d albums, %v; want 2", n, err)
	}
	read := func(id int) (tags []int, studio *int) {
		lib.write(func(ctx context.Context) error {
			g, err := lib.repo.Gallery.Find(ctx, id)
			if err != nil {
				return err
			}
			if err := g.LoadTagIDs(ctx, lib.repo.Gallery); err != nil {
				return err
			}
			tags, studio = g.TagIDs.List(), g.StudioID
			return nil
		})
		return tags, studio
	}
	if tags, s := read(bare); len(tags) != 1 || tags[0] != blonde || s == nil || *s != studio {
		t.Fatalf("the bare album: tags %v studio %v, want [%d] and %d", tags, s, blonde, studio)
	}
	if tags, s := read(named); len(tags) != 2 || s == nil || *s != other {
		t.Fatalf("the named album keeps its own: tags %v studio %v", tags, s)
	}
	if tags, _ := read(alone); len(tags) != 0 {
		t.Fatalf("an album under no video got %v", tags)
	}
	if n, err := goonseshAlbumNamesCatchUp(context.Background(), lib.repo); err != nil || n != 0 {
		t.Fatalf("a second run changed %d albums (%v)", n, err)
	}
}
