package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// An album's own details, edited from its page on goonsesh.com like a scene's: its credits (cast,
// studio, tags, source links), the scenes it belongs to, and its fields. Linking an album to a
// scene merges what the two say (goonseshMergeSceneAlbum); so does "Merge tags with the video"
// later, after one of them has changed.

// goonseshGalleryMetaFor is everything about an album but its pictures: what its page and its tag
// panel show. The pictures, a page at a time, are goonseshGalleryImages.
func goonseshGalleryMetaFor(ctx context.Context, repo models.Repository, g *models.Gallery) goonseshGallery {
	out := goonseshGallery{
		ID: g.ID, Title: goonseshGalleryTitle(ctx, repo, g, nil), OwnTitle: g.Title, Details: g.Details,
		Code: g.Code, Photographer: g.Photographer, Organized: g.Organized,
		Cast: []goonseshRef{}, Tags: []goonseshRef{}, URLs: []string{}, Videos: []goonseshAlbumVid{},
	}
	if g.Date != nil {
		out.Date = g.Date.String()
	}
	if g.Rating != nil {
		out.Rating = *g.Rating
	}
	if g.StudioID != nil {
		if st, err := repo.Studio.Find(ctx, *g.StudioID); err == nil && st != nil {
			_ = st.LoadStashIDs(ctx, repo.Studio)
			out.Studio = &goonseshRef{ID: st.ID, Name: st.Name, GoonseshID: goonseshIDOf(st.StashIDs.List())}
			out.StudioRef = out.Studio
		}
	}
	if err := g.LoadPerformerIDs(ctx, repo.Gallery); err == nil && len(g.PerformerIDs.List()) > 0 {
		if performers, err := repo.Performer.FindMany(ctx, g.PerformerIDs.List()); err == nil {
			for _, p := range performers {
				if p != nil {
					_ = p.LoadStashIDs(ctx, repo.Performer)
					out.Cast = append(out.Cast, goonseshRef{ID: p.ID, Name: p.Name, GoonseshID: goonseshIDOf(p.StashIDs.List())})
				}
			}
		}
	}
	if err := g.LoadTagIDs(ctx, repo.Gallery); err == nil && len(g.TagIDs.List()) > 0 {
		if tags, err := repo.Tag.FindMany(ctx, g.TagIDs.List()); err == nil {
			for _, t := range tags {
				if t != nil && !isGoonseshMarkTag(t.Name) {
					_ = t.LoadStashIDs(ctx, repo.Tag)
					out.Tags = append(out.Tags, goonseshRef{ID: t.ID, Name: t.Name, GoonseshID: goonseshIDOf(t.StashIDs.List())})
				}
			}
		}
	}
	if err := g.LoadURLs(ctx, repo.Gallery); err == nil {
		out.URLs = append(out.URLs, g.URLs.List()...)
	}
	if scenes, err := repo.Scene.FindByGalleryID(ctx, g.ID); err == nil {
		for _, sc := range scenes {
			if sc == nil {
				continue
			}
			out.Videos = append(out.Videos, goonseshAlbumVid{ID: sc.ID, Title: goonseshSceneName(ctx, repo, sc)})
			// The video's source links are the album's too (the same footage): its Source tab and a
			// post of it carry them, after its own. VideoURLs says which, so the tab does not offer to
			// remove them there.
			if err := sc.LoadURLs(ctx, repo.Scene); err == nil {
				for _, link := range sc.URLs.List() {
					if link != "" && !slices.Contains(out.URLs, link) {
						out.URLs = append(out.URLs, link)
						out.VideoURLs = append(out.VideoURLs, link)
					}
				}
			}
		}
	}
	// Storage describes the entire album, independent of photo filters and pagination.
	zero := 0
	if totals, err := repo.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &zero}, Count: true},
		TotalSize:    true,
		ImageFilter: &models.ImageFilterType{Galleries: &models.MultiCriterionInput{
			Value: []string{strconv.Itoa(g.ID)}, Modifier: models.CriterionModifierIncludes,
		}},
	}); err == nil {
		out.ImageCount = totals.Count
		out.Size = int64(totals.TotalSize)
	}
	if out.ImageCount > 0 {
		out.ClipCount = goonseshGalleryClipCount(ctx, repo, g.ID)
	}
	return out
}

// goonseshSceneName is a scene's title, or its file's name without the extension.
func goonseshSceneName(ctx context.Context, repo models.Repository, scene *models.Scene) string {
	if scene.Title != "" {
		return scene.Title
	}
	if err := scene.LoadPrimaryFile(ctx, repo.File); err == nil {
		if f := scene.Files.Primary(); f != nil {
			return strings.TrimSuffix(f.Basename, filepath.Ext(f.Basename))
		}
	}
	return scene.GetTitle()
}

// goonseshMergeSceneAlbum makes a scene and its album agree, so that each has everything: each gets the other's performers and tags (never the member's
// like/save marks), and the studio, release date, description and studio code of one fill what
// the other leaves empty. Nothing is replaced or removed. Not the title: an album without one is
// called after its scene anyway (goonseshGalleryTitle), and keeps up when the scene is renamed.
func goonseshMergeSceneAlbum(ctx context.Context, repo models.Repository, galleryID, sceneID int) error {
	g, err := repo.Gallery.Find(ctx, galleryID)
	if err != nil || g == nil {
		return errors.New("album not found")
	}
	scene, err := repo.Scene.Find(ctx, sceneID)
	if err != nil || scene == nil {
		return errors.New("video not found")
	}
	if err := g.LoadPerformerIDs(ctx, repo.Gallery); err != nil {
		return err
	}
	if err := g.LoadTagIDs(ctx, repo.Gallery); err != nil {
		return err
	}
	if err := scene.LoadPerformerIDs(ctx, repo.Scene); err != nil {
		return err
	}
	if err := scene.LoadTagIDs(ctx, repo.Scene); err != nil {
		return err
	}
	// The ids of one side the other lacks; tags without the marks.
	missing := func(from, to []int, tags bool) []int {
		have := map[int]bool{}
		for _, id := range to {
			have[id] = true
		}
		out := []int{}
		for _, id := range from {
			if have[id] {
				continue
			}
			if tags {
				if t, err := repo.Tag.Find(ctx, id); err != nil || t == nil || isGoonseshMarkTag(t.Name) {
					continue
				}
			}
			out = append(out, id)
		}
		return out
	}
	add := func(ids []int) *models.UpdateIDs {
		if len(ids) == 0 {
			return nil
		}
		return &models.UpdateIDs{IDs: ids, Mode: models.RelationshipUpdateModeAdd}
	}

	album := models.NewGalleryPartial()
	album.PerformerIDs = add(missing(scene.PerformerIDs.List(), g.PerformerIDs.List(), false))
	album.TagIDs = add(missing(scene.TagIDs.List(), g.TagIDs.List(), true))
	video := models.NewScenePartial()
	video.PerformerIDs = add(missing(g.PerformerIDs.List(), scene.PerformerIDs.List(), false))
	video.TagIDs = add(missing(g.TagIDs.List(), scene.TagIDs.List(), true))
	switch {
	case g.StudioID == nil && scene.StudioID != nil:
		album.StudioID = models.NewOptionalInt(*scene.StudioID)
	case scene.StudioID == nil && g.StudioID != nil:
		video.StudioID = models.NewOptionalInt(*g.StudioID)
	}
	switch {
	case g.Date == nil && scene.Date != nil:
		album.Date = models.NewOptionalDate(*scene.Date)
	case scene.Date == nil && g.Date != nil:
		video.Date = models.NewOptionalDate(*g.Date)
	}
	switch {
	case g.Details == "" && scene.Details != "":
		album.Details = models.NewOptionalString(scene.Details)
	case scene.Details == "" && g.Details != "":
		video.Details = models.NewOptionalString(g.Details)
	}
	switch {
	case g.Code == "" && scene.Code != "":
		album.Code = models.NewOptionalString(scene.Code)
	case scene.Code == "" && g.Code != "":
		video.Code = models.NewOptionalString(g.Code)
	}
	if _, err := repo.Gallery.UpdatePartial(ctx, galleryID, album); err != nil {
		return err
	}
	_, err = repo.Scene.UpdatePartial(ctx, sceneID, video)
	return err
}

// goonseshShareWithAlbums puts a change of a scene's names on the albums under it too (a category
// confirmed on a video belongs on its photos): performers and categories
// added or taken off, never the member's like/save marks, and the studio. Call it before the scene's
// own update: a studio taken off the scene comes off an album only where it was the same one.
func goonseshShareWithAlbums(ctx context.Context, repo models.Repository, sceneID int, change models.ScenePartial) error {
	studio := change.StudioID.Set
	if change.PerformerIDs == nil && change.TagIDs == nil && !studio {
		return nil
	}
	albums, err := repo.Gallery.FindBySceneID(ctx, sceneID)
	if err != nil || len(albums) == 0 {
		return err
	}
	var before *int
	if studio {
		scene, err := repo.Scene.Find(ctx, sceneID)
		if err != nil || scene == nil {
			return err
		}
		before = scene.StudioID
	}
	performers := change.PerformerIDs
	var tags *models.UpdateIDs
	if change.TagIDs != nil {
		ids := []int{}
		for _, id := range change.TagIDs.IDs {
			if t, err := repo.Tag.Find(ctx, id); err == nil && t != nil && !isGoonseshMarkTag(t.Name) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			tags = &models.UpdateIDs{IDs: ids, Mode: change.TagIDs.Mode}
		}
	}
	for _, g := range albums {
		album := models.NewGalleryPartial()
		album.PerformerIDs = performers
		album.TagIDs = tags
		switch {
		case studio && !change.StudioID.Null && (before == nil || g.StudioID == nil || *g.StudioID == *before):
			album.StudioID = change.StudioID
		case studio && before != nil && g.StudioID != nil && *g.StudioID == *before:
			album.StudioID = models.NewOptionalIntPtr(nil)
		}
		if album.PerformerIDs == nil && album.TagIDs == nil && !album.StudioID.Set {
			continue
		}
		if _, err := repo.Gallery.UpdatePartial(ctx, g.ID, album); err != nil {
			return err
		}
	}
	return nil
}

// goonseshVideoNamesOntoAlbums gives the albums under a video the video's names they lack:
// performers, categories (never the member's marks) and, where an album has none, the studio. It
// only adds. Used where names reach a video without the tag panel: a result taken in Look up, the
// automatic lookups, and once for the albums that were already there (goonseshAlbumNamesCatchUp).
func goonseshVideoNamesOntoAlbums(ctx context.Context, repo models.Repository, sceneID int) (int, error) {
	albums, err := repo.Gallery.FindBySceneID(ctx, sceneID)
	if err != nil || len(albums) == 0 {
		return 0, err
	}
	scene, err := repo.Scene.Find(ctx, sceneID)
	if err != nil || scene == nil {
		return 0, err
	}
	if err := scene.LoadPerformerIDs(ctx, repo.Scene); err != nil {
		return 0, err
	}
	if err := scene.LoadTagIDs(ctx, repo.Scene); err != nil {
		return 0, err
	}
	tags := []int{}
	for _, id := range scene.TagIDs.List() {
		if t, err := repo.Tag.Find(ctx, id); err == nil && t != nil && !isGoonseshMarkTag(t.Name) {
			tags = append(tags, id)
		}
	}
	lacking := func(from, have []int) []int {
		had := map[int]bool{}
		for _, id := range have {
			had[id] = true
		}
		out := []int{}
		for _, id := range from {
			if !had[id] {
				out = append(out, id)
			}
		}
		return out
	}
	changed := 0
	for _, g := range albums {
		if err := g.LoadPerformerIDs(ctx, repo.Gallery); err != nil {
			return changed, err
		}
		if err := g.LoadTagIDs(ctx, repo.Gallery); err != nil {
			return changed, err
		}
		album := models.NewGalleryPartial()
		if ids := lacking(scene.PerformerIDs.List(), g.PerformerIDs.List()); len(ids) > 0 {
			album.PerformerIDs = &models.UpdateIDs{IDs: ids, Mode: models.RelationshipUpdateModeAdd}
		}
		if ids := lacking(tags, g.TagIDs.List()); len(ids) > 0 {
			album.TagIDs = &models.UpdateIDs{IDs: ids, Mode: models.RelationshipUpdateModeAdd}
		}
		if g.StudioID == nil && scene.StudioID != nil {
			album.StudioID = models.NewOptionalInt(*scene.StudioID)
		}
		if album.PerformerIDs == nil && album.TagIDs == nil && !album.StudioID.Set {
			continue
		}
		if _, err := repo.Gallery.UpdatePartial(ctx, g.ID, album); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// goonseshAlbumNamesCatchUp gives every album under a video its video's names, once:
// albums put under a video before names reached them that way (a lookup after the
// photo set was matched) had none.
func goonseshAlbumNamesCatchUp(ctx context.Context, repo models.Repository) (int, error) {
	changed := 0
	err := txn.WithTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		galleries, err := repo.Gallery.All(ctx)
		if err != nil {
			return err
		}
		seen := map[int]bool{}
		for _, g := range galleries {
			if err := g.LoadSceneIDs(ctx, repo.Gallery); err != nil {
				return err
			}
			for _, sceneID := range g.SceneIDs.List() {
				if seen[sceneID] {
					continue
				}
				seen[sceneID] = true
				n, err := goonseshVideoNamesOntoAlbums(ctx, repo, sceneID)
				if err != nil {
					return err
				}
				changed += n
			}
		}
		return nil
	})
	return changed, err
}

// goonseshLinkAlbum puts an album under a scene (merging what the two say) or takes it off.
func goonseshLinkAlbum(ctx context.Context, repo models.Repository, galleryID, sceneID int, link bool) error {
	if scene, err := repo.Scene.Find(ctx, sceneID); err != nil || scene == nil {
		return errors.New("video not found")
	}
	if g, err := repo.Gallery.Find(ctx, galleryID); err != nil || g == nil {
		return errors.New("album not found")
	}
	mode := models.RelationshipUpdateModeAdd
	if !link {
		mode = models.RelationshipUpdateModeRemove
	}
	partial := models.NewGalleryPartial()
	partial.SceneIDs = &models.UpdateIDs{IDs: []int{sceneID}, Mode: mode}
	if _, err := repo.Gallery.UpdatePartial(ctx, galleryID, partial); err != nil {
		return err
	}
	if link {
		return goonseshMergeSceneAlbum(ctx, repo, galleryID, sceneID)
	}
	return nil
}

func goonseshGalleryID(r *http.Request) (int, bool) {
	id, err := strconv.Atoi(chi.URLParam(r, "galleryId"))
	return id, err == nil && id > 0
}

func writeGoonseshGalleryMeta(w http.ResponseWriter, r *http.Request, repo models.Repository, id int) {
	var out goonseshGallery
	err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
		g, err := repo.Gallery.Find(ctx, id)
		if err != nil || g == nil {
			return errors.New("not found")
		}
		out = goonseshGalleryMetaFor(ctx, repo, g)
		return nil
	})
	if err != nil {
		writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, out)
}

// goonseshGalleryCredits adds or removes one credit of an album, like a scene's (goonseshSceneCredits):
// a performer, the studio, a tag, a source link ("scene") — or a scene it belongs to ("video", by id).
func goonseshGalleryCredits(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in goonseshCreditChange
		galleryID, ok := goonseshGalleryID(r)
		if err := readGoonseshBody(r, &in); err != nil || !ok || (in.Action != "add" && in.Action != "remove") {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		mode := models.RelationshipUpdateModeAdd
		if in.Action == "remove" {
			mode = models.RelationshipUpdateModeRemove
		}
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			partial := models.NewGalleryPartial()
			switch in.Type {
			case "performer", "tag":
				id, err := goonseshCreditID(ctx, repo, in.Type, in.ID, in.Name)
				if err != nil {
					return err
				}
				update := &models.UpdateIDs{IDs: []int{id}, Mode: mode}
				if in.Type == "performer" {
					partial.PerformerIDs = update
				} else {
					partial.TagIDs = update
				}
			case "studio":
				if in.Action == "remove" {
					partial.StudioID = models.NewOptionalIntPtr(nil)
				} else {
					id, err := goonseshCreditID(ctx, repo, "studio", in.ID, in.Name)
					if err != nil {
						return err
					}
					partial.StudioID = models.NewOptionalInt(id)
				}
			case "scene":
				link := strings.TrimSpace(in.URL)
				if link == "" || len(link) > 2000 || !(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")) {
					return errors.New("invalid link")
				}
				partial.URLs = &models.UpdateStrings{Values: []string{link}, Mode: mode}
				// A name given with the link names the album, as on a scene.
				if title := cleanGoonseshName(in.Title); in.Action == "add" && title != "" {
					partial.Title = models.NewOptionalString(title)
				}
			case "video":
				return goonseshLinkAlbum(ctx, repo, galleryID, in.ID, in.Action == "add")
			default:
				return errors.New("unknown type")
			}
			_, err := repo.Gallery.UpdatePartial(ctx, galleryID, partial)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if in.Type == "video" && in.Action == "add" {
			if err := goonseshAutoCover(r.Context(), repo, in.ID); err != nil {
				logger.Warnf("goonsesh: cover of scene %d from its photos: %v", in.ID, err)
			}
		}
		writeGoonseshGalleryMeta(w, r, repo, galleryID)
	}
}

// goonseshGalleryEdit is the album's "Info" tab. Only the fields present change; "" clears one.
func goonseshGalleryEdit(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title        *string `json:"title"`
			Details      *string `json:"details"`
			Date         *string `json:"date"`
			Code         *string `json:"code"`
			Photographer *string `json:"photographer"`
			Rating       *int    `json:"rating"`
			Organized    *bool   `json:"organized"`
		}
		galleryID, ok := goonseshGalleryID(r)
		if err := readGoonseshBody(r, &in); err != nil || !ok {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		partial := models.NewGalleryPartial()
		text := func(value *string, limit int) (models.OptionalString, error) {
			clean := strings.TrimSpace(*value)
			if len(clean) > limit {
				return models.OptionalString{}, fmt.Errorf("at most %d characters", limit)
			}
			return models.NewOptionalString(clean), nil
		}
		var err error
		if in.Title != nil {
			partial.Title, err = text(in.Title, 300)
		}
		if in.Details != nil && err == nil {
			partial.Details, err = text(in.Details, 20000)
		}
		if in.Code != nil && err == nil {
			partial.Code, err = text(in.Code, 100)
		}
		if in.Photographer != nil && err == nil {
			partial.Photographer, err = text(in.Photographer, 200)
		}
		if in.Date != nil && err == nil {
			partial.Date, err = goonseshOptionalDate(*in.Date)
		}
		if in.Rating != nil && err == nil {
			switch {
			case *in.Rating == 0:
				partial.Rating = models.NewOptionalIntPtr(nil)
			case *in.Rating > 0 && *in.Rating <= 100:
				partial.Rating = models.NewOptionalInt(*in.Rating)
			default:
				err = errors.New("rating is 1–100")
			}
		}
		if in.Organized != nil {
			partial.Organized = models.NewOptionalBool(*in.Organized)
		}
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			_, err := repo.Gallery.UpdatePartial(ctx, galleryID, partial)
			return err
		}); err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshGalleryMeta(w, r, repo, galleryID)
	}
}

// goonseshGalleryMerge merges the album with its scenes again ({"id": 12} for one of them, every
// one without) — after one of them was tagged, say.
func goonseshGalleryMerge(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID int `json:"id"`
		}
		galleryID, ok := goonseshGalleryID(r)
		if err := readGoonseshBody(r, &in); err != nil || !ok {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			scenes, err := repo.Scene.FindByGalleryID(ctx, galleryID)
			if err != nil {
				return err
			}
			for _, sc := range scenes {
				if sc == nil || (in.ID != 0 && sc.ID != in.ID) {
					continue
				}
				if err := goonseshMergeSceneAlbum(ctx, repo, galleryID, sc.ID); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshGalleryMeta(w, r, repo, galleryID)
	}
}
