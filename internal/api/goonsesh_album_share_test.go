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
