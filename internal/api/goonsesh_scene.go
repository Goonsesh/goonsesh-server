package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// One scene of the library as goonsesh.com's post detail shows it, and the few things the owner may
// change from there: favourite / save (goonsesh's like and bookmark), a cum (Stash's O-counter), a
// view (Stash's play count), and the credits — performers, studio, categories (Stash tags) and source
// links. Every write is named here; nothing else of Stash's API is reachable from outside the house.

// goonsesh's own marks on a scene are Stash tags under a parent tag "Goonsesh", so they mean the same
// thing in Stash's own UI (a filter away). They are never shown as categories.
const (
	goonseshTagParent   = "Goonsesh"
	goonseshTagFavorite = "Goonsesh: Favorite"
	goonseshTagSaved    = "Goonsesh: Saved"
	goonseshTagPrefix   = "Goonsesh: "
)

func isGoonseshMarkTag(name string) bool {
	return name == goonseshTagParent || strings.HasPrefix(name, goonseshTagPrefix)
}

type goonseshFileInfo struct {
	Name       string  `json:"name"`
	Size       int64   `json:"size"`
	Duration   float64 `json:"duration"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Format     string  `json:"format"`
	VideoCodec string  `json:"videoCodec"`
	AudioCodec string  `json:"audioCodec"`
	FrameRate  float64 `json:"frameRate"`
	BitRate    int64   `json:"bitRate"`
	// Where the file is on this computer, and how the databases know it. Read by the owner's own
	// browser straight from this server; goonsesh never sees it.
	Path   string `json:"path"`
	OSHash string `json:"oshash,omitempty"`
	PHash  string `json:"phash,omitempty"`
}

type goonseshSceneDetail struct {
	goonseshScene
	Details        string             `json:"details"`
	ProductionDate string             `json:"productionDate,omitempty"`
	Galleries      []goonseshGallery  `json:"galleries"`
	Code           string             `json:"code"`
	Director       string             `json:"director"`
	AddedAt        string             `json:"addedAt"`
	PlayCount      int                `json:"playCount"`
	PlayDuration   float64            `json:"playDuration"`
	LastPlayedAt   string             `json:"lastPlayedAt,omitempty"`
	Organized      bool               `json:"organized"`
	Files          []goonseshFileInfo `json:"files"`
	// Who gave it its cover, when somebody did: "member" (the owner chose it) or "photo" (one of its
	// photo sets did, goonsesh_covers.go); empty while it is the scan's own frame. A copy into the
	// cloud takes such a cover along.
	CoverBy string `json:"coverBy,omitempty"`
	goonseshSceneHistory
}

func goonseshSceneDetailFor(ctx context.Context, repo models.Repository, scene *models.Scene) (goonseshSceneDetail, error) {
	detail := goonseshSceneDetail{
		Details: scene.Details, Code: scene.Code, Director: scene.Director, Organized: scene.Organized,
		AddedAt:      scene.CreatedAt.Format(time.RFC3339),
		PlayDuration: goonseshFinite(scene.PlayDuration), Files: []goonseshFileInfo{},
	}
	detail.goonseshScene = goonseshSceneFor(ctx, repo, scene)
	var err error
	if scene.ProductionDate != nil {
		detail.ProductionDate = scene.ProductionDate.String()
	}
	detail.Galleries = goonseshSceneGalleries(ctx, repo, scene)
	detail.CoverBy = goonseshSceneCoverBy(ctx, repo, scene)
	detail.goonseshSceneHistory = goonseshHistoryFor(ctx, repo, scene)
	if detail.PlayCount, err = repo.Scene.CountViews(ctx, scene.ID); err != nil {
		return detail, err
	}
	if last, err := repo.Scene.GetManyLastViewed(ctx, []int{scene.ID}); err == nil && len(last) == 1 && last[0] != nil {
		detail.LastPlayedAt = last[0].Format(time.RFC3339)
	}
	if err := scene.LoadFiles(ctx, repo.Scene); err == nil {
		for _, f := range scene.Files.List() {
			detail.Files = append(detail.Files, goonseshFileInfo{
				Name: f.Basename, Size: f.Size, Duration: goonseshFinite(f.Duration), Width: f.Width, Height: f.Height,
				Format: f.Format, VideoCodec: f.VideoCodec, AudioCodec: f.AudioCodec, FrameRate: goonseshFinite(f.FrameRate),
				BitRate: f.BitRate, Path: f.Path,
				OSHash: f.Fingerprints.GetString(models.FingerprintTypeOshash),
				PHash:  goonseshPHash(f.Fingerprints),
			})
		}
	}
	return detail, nil
}

func goonseshSceneFromRequest(r *http.Request) *models.Scene {
	scene, _ := r.Context().Value(sceneKey).(*models.Scene)
	return scene
}

// writeGoonseshSceneDetail answers with the scene as it is now — after a write, so the page shows what was
// actually stored.
func writeGoonseshSceneDetail(w http.ResponseWriter, r *http.Request, repo models.Repository, id int) {
	var detail goonseshSceneDetail
	err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
		scene, err := repo.Scene.Find(ctx, id)
		if err != nil {
			return err
		}
		if scene == nil {
			return errors.New("scene not found")
		}
		detail, err = goonseshSceneDetailFor(ctx, repo, scene)
		return err
	})
	if err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, detail)
}

func goonseshSceneDetailHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeGoonseshSceneDetail(w, r, repo, goonseshSceneFromRequest(r).ID)
	}
}

func readGoonseshBody(r *http.Request, into any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(into)
}

// readGoonseshBulk reads a body that names many videos.
func readGoonseshBulk(r *http.Request, into any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(into)
}

// goonseshMarkTag finds (or makes) one of goonsesh's own tags, under the "Goonsesh" parent.
func goonseshMarkTag(ctx context.Context, repo models.Repository, name string) (int, error) {
	if tag, err := repo.Tag.FindByName(ctx, name, true); err != nil {
		return 0, err
	} else if tag != nil {
		return tag.ID, nil
	}
	parent, err := repo.Tag.FindByName(ctx, goonseshTagParent, true)
	if err != nil {
		return 0, err
	}
	if parent == nil {
		p := models.NewTag()
		p.Name = goonseshTagParent
		p.Description = "Marks set on goonsesh.com — favourites and saved scenes."
		if err := repo.Tag.Create(ctx, &models.CreateTagInput{Tag: &p}); err != nil {
			return 0, err
		}
		parent = &p
	}
	t := models.NewTag()
	t.Name = name
	t.ParentIDs = models.NewRelatedIDs([]int{parent.ID})
	if err := repo.Tag.Create(ctx, &models.CreateTagInput{Tag: &t}); err != nil {
		return 0, err
	}
	return t.ID, nil
}

// goonseshSceneMark sets or clears favourite / saved: {"on": true}.
func goonseshSceneMark(repo models.Repository, tagName string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			On bool `json:"on"`
		}
		if err := readGoonseshBody(r, &in); err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			tagID, err := goonseshMarkTag(ctx, repo, tagName)
			if err != nil {
				return err
			}
			mode := models.RelationshipUpdateModeRemove
			if in.On {
				mode = models.RelationshipUpdateModeAdd
			}
			partial := models.NewScenePartial()
			partial.TagIDs = &models.UpdateIDs{IDs: []int{tagID}, Mode: mode}
			_, err = repo.Scene.UpdatePartial(ctx, scene.ID, partial)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshSceneDetail(w, r, repo, scene.ID)
	}
}

// goonseshSceneO logs a cum — Stash's O-counter, with its date.
func goonseshSceneO(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scene := goonseshSceneFromRequest(r)
		// {"undo": true} takes the latest one back, {"remove": time} that one; nothing: one more.
		var change goonseshHistoryChange
		if r.ContentLength != 0 {
			_ = readGoonseshBody(r, &change)
		}
		var count int
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			var dates []time.Time
			var err error
			if remove, which := change.removal(); remove {
				dates, err = repo.Scene.DeleteO(ctx, scene.ID, which)
			} else {
				dates, err = repo.Scene.AddO(ctx, scene.ID, []time.Time{time.Now()})
			}
			count = len(dates)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]int{"oCount": count})
	}
}

// goonseshSceneView counts a watch — Stash's play count and play time: {"seconds": 42}.
func goonseshSceneView(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// {"undo": true} / {"remove": time} take a watch back out of the history.
		var in goonseshHistoryChange
		_ = readGoonseshBody(r, &in)
		scene := goonseshSceneFromRequest(r)
		var count int
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			if remove, which := in.removal(); remove {
				dates, err := repo.Scene.DeleteViews(ctx, scene.ID, which)
				count = len(dates)
				return err
			}
			dates, err := repo.Scene.AddViews(ctx, scene.ID, []time.Time{time.Now()})
			if err != nil {
				return err
			}
			count = len(dates)
			if in.Seconds > 0 && in.Seconds < 24*3600 {
				seconds := in.Seconds
				_, err = repo.Scene.SaveActivity(ctx, scene.ID, nil, &seconds)
			}
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]int{"playCount": count})
	}
}

// goonseshCreditChange is one edit from the post detail's tag panel.
type goonseshCreditChange struct {
	Action string `json:"action"` // "add" | "remove"
	Type   string `json:"type"`   // "performer" | "studio" | "tag" | "scene" | "video" (album) | "gallery" (scene)
	ID     int    `json:"id"`     // an existing performer / studio / tag (or album, scene) of this library
	Name   string `json:"name"`   // or a name: found in the library, or added to it
	URL    string `json:"url"`    // scene: the source link
	Title  string `json:"title"`  // scene: its title
}

func cleanGoonseshName(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

// goonseshCreditID resolves a credit to the library's own id: by id, else by name — found without
// regard to case, or added.
func goonseshCreditID(ctx context.Context, repo models.Repository, kind string, id int, name string) (int, error) {
	if id > 0 {
		return id, nil
	}
	name = cleanGoonseshName(name)
	if name == "" || len(name) > 200 {
		return 0, errors.New("name missing")
	}
	switch kind {
	case "performer":
		found, err := repo.Performer.FindByNames(ctx, []string{name}, true)
		if err != nil {
			return 0, err
		}
		if len(found) > 0 && found[0] != nil {
			return found[0].ID, nil
		}
		p := models.NewPerformer()
		p.Name = name
		if err := repo.Performer.Create(ctx, &models.CreatePerformerInput{Performer: &p}); err != nil {
			return 0, err
		}
		return p.ID, nil
	case "studio":
		found, err := repo.Studio.FindByName(ctx, name, true)
		if err != nil {
			return 0, err
		}
		if found != nil {
			return found.ID, nil
		}
		s := models.NewStudio()
		s.Name = name
		if err := repo.Studio.Create(ctx, &models.CreateStudioInput{Studio: &s}); err != nil {
			return 0, err
		}
		return s.ID, nil
	case "tag":
		if isGoonseshMarkTag(name) {
			return 0, errors.New("reserved name")
		}
		found, err := repo.Tag.FindByName(ctx, name, true)
		if err != nil {
			return 0, err
		}
		if found != nil {
			return found.ID, nil
		}
		t := models.NewTag()
		t.Name = name
		if err := repo.Tag.Create(ctx, &models.CreateTagInput{Tag: &t}); err != nil {
			return 0, err
		}
		return t.ID, nil
	}
	return 0, errors.New("unknown type")
}

func goonseshSceneCredits(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in goonseshCreditChange
		if err := readGoonseshBody(r, &in); err != nil || (in.Action != "add" && in.Action != "remove") {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		scene := goonseshSceneFromRequest(r)
		mode := models.RelationshipUpdateModeAdd
		if in.Action == "remove" {
			mode = models.RelationshipUpdateModeRemove
		}
		err := txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			partial := models.NewScenePartial()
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
			case "gallery":
				// A photo album under this scene (it takes over what the scene says), or off it.
				return goonseshLinkAlbum(ctx, repo, in.ID, scene.ID, in.Action == "add")
			case "scene":
				link := strings.TrimSpace(in.URL)
				if link != "" {
					if len(link) > 2000 || !(strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")) {
						return errors.New("invalid link")
					}
					partial.URLs = &models.UpdateStrings{Values: []string{link}, Mode: mode}
				}
				if title := cleanGoonseshName(in.Title); in.Action == "add" && title != "" {
					partial.Title = models.NewOptionalString(title)
				}
				if link == "" && in.Action == "remove" {
					return errors.New("link missing")
				}
			default:
				return errors.New("unknown type")
			}
			// Its albums share its names.
			if err := goonseshShareWithAlbums(ctx, repo, scene.ID, partial); err != nil {
				return err
			}
			_, err := repo.Scene.UpdatePartial(ctx, scene.ID, partial)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if in.Type == "gallery" && in.Action == "add" {
			if err := goonseshAutoCover(r.Context(), repo, scene.ID); err != nil {
				logger.Warnf("goonsesh: cover of scene %d from its photos: %v", scene.ID, err)
			}
		}
		writeGoonseshSceneDetail(w, r, repo, scene.ID)
	}
}

// goonseshNamed is a performer, studio or tag with how many scenes of the library have it (the
// filter panel's lists ask for the counts).
type goonseshNamed struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Scenes *int   `json:"scenes,omitempty"`
	Albums *int   `json:"albums,omitempty"` // with &of=albums: the album filter's lists
}

// goonseshNameCriterion holds a scene query to one performer, studio or tag.
// goonseshStudios is "of one of these studios, or of a studio under one of them": a network's
// videos are its series' videos too, so a video of a series is found under both names.
func goonseshStudios(ids []string) *models.HierarchicalMultiCriterionInput {
	all := -1
	return &models.HierarchicalMultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes, Depth: &all}
}

func goonseshNameCriterion(kind string, id int) *models.SceneFilterType {
	ids := []string{strconv.Itoa(id)}
	switch kind {
	case "performer":
		return &models.SceneFilterType{Performers: &models.MultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}}
	case "studio":
		return &models.SceneFilterType{Studios: goonseshStudios(ids)}
	default:
		return &models.SceneFilterType{Tags: &models.HierarchicalMultiCriterionInput{Value: ids, Modifier: models.CriterionModifierIncludes}}
	}
}

func goonseshSceneCount(ctx context.Context, repo models.Repository, filter *models.SceneFilterType, q ...*string) int {
	zero := 0
	find := &models.FindFilterType{PerPage: &zero}
	if len(q) > 0 {
		find.Q = q[0]
	}
	result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
		QueryOptions: models.QueryOptions{FindFilter: find, Count: true},
		SceneFilter:  filter,
	})
	if err != nil {
		return 0
	}
	return result.Count
}

// goonseshNames is the library's own performers / studios / tags, most scenes first:
//   - the tag panel's typeahead: ?type=performer&q=mia (8 names);
//   - the filter panel's lists: &page=2&per_page=24&counts=1 — each with its scene count, names
//     without a scene left out, and whether there is a next page;
//   - the names of picked ids: &ids=3,9.
func goonseshNames(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		kind := query.Get("type")
		if kind != "performer" && kind != "studio" && kind != "tag" {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown type"})
			return
		}
		q := strings.TrimSpace(query.Get("q"))
		page, _ := strconv.Atoi(query.Get("page"))
		if page < 1 {
			page = 1
		}
		limit, _ := strconv.Atoi(query.Get("per_page"))
		if limit < 1 || limit > 60 {
			limit = 8
		}
		withCounts := query.Get("counts") == "1"
		// The album overview's filter counts albums, most albums first.
		ofAlbums := query.Get("of") == "albums"
		ids := goonseshIDs(query["ids"])
		sort, desc := "scenes_count", models.SortDirectionEnumDesc
		if ofAlbums {
			sort = "galleries_count"
		}
		find := &models.FindFilterType{Page: &page, PerPage: &limit, Sort: &sort, Direction: &desc}
		if q != "" {
			find.Q = &q
		}
		out := []goonseshNamed{}
		hasMore := false
		err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			var found []goonseshRef
			if kind == "studio" && withCounts && len(ids) == 0 {
				var err error
				out, hasMore, err = goonseshStudioNames(ctx, repo, find.Q, page, limit, ofAlbums)
				return err
			}
			if len(ids) > 0 {
				for _, raw := range ids {
					id, _ := strconv.Atoi(raw)
					switch kind {
					case "performer":
						if p, err := repo.Performer.Find(ctx, id); err == nil && p != nil {
							found = append(found, goonseshRef{ID: p.ID, Name: p.Name})
						}
					case "studio":
						if st, err := repo.Studio.Find(ctx, id); err == nil && st != nil {
							found = append(found, goonseshRef{ID: st.ID, Name: st.Name})
						}
					case "tag":
						if t, err := repo.Tag.Find(ctx, id); err == nil && t != nil {
							found = append(found, goonseshRef{ID: t.ID, Name: t.Name})
						}
					}
				}
			} else {
				switch kind {
				case "performer":
					performers, _, err := repo.Performer.Query(ctx, nil, find)
					if err != nil {
						return err
					}
					for _, p := range performers {
						found = append(found, goonseshRef{ID: p.ID, Name: p.Name})
					}
				case "studio":
					studios, _, err := repo.Studio.Query(ctx, nil, find)
					if err != nil {
						return err
					}
					for _, st := range studios {
						found = append(found, goonseshRef{ID: st.ID, Name: st.Name})
					}
				case "tag":
					tags, _, err := repo.Tag.Query(ctx, nil, find)
					if err != nil {
						return err
					}
					for _, t := range tags {
						found = append(found, goonseshRef{ID: t.ID, Name: t.Name})
					}
				}
				hasMore = len(found) == limit
			}
			for _, ref := range found {
				if kind == "tag" && isGoonseshMarkTag(ref.Name) {
					continue
				}
				item := goonseshNamed{ID: ref.ID, Name: ref.Name}
				if withCounts {
					var n int
					if ofAlbums {
						n = goonseshAlbumCount(ctx, repo, kind, ref.ID)
						item.Albums = &n
					} else {
						n = goonseshSceneCount(ctx, repo, goonseshNameCriterion(kind, ref.ID))
						item.Scenes = &n
					}
					if n == 0 && len(ids) == 0 {
						// Most first: from here on nothing has any.
						hasMore = false
						continue
					}
				}
				out = append(out, item)
			}
			return nil
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"items": out, "hasMore": hasMore})
	}
}

// goonseshMarkFilter narrows a scene query to favourites or saved scenes (?only=favorite|saved).
func goonseshMarkFilter(ctx context.Context, repo models.Repository, only string) (*models.HierarchicalMultiCriterionInput, error) {
	name := map[string]string{"favorite": goonseshTagFavorite, "saved": goonseshTagSaved}[only]
	if name == "" {
		return nil, nil
	}
	tag, err := repo.Tag.FindByName(ctx, name, true)
	if err != nil {
		return nil, err
	}
	id := -1 // nothing marked yet: matches nothing
	if tag != nil {
		id = tag.ID
	}
	return &models.HierarchicalMultiCriterionInput{Value: []string{strconv.Itoa(id)}, Modifier: models.CriterionModifierIncludes}, nil
}

// goonseshPHash: the perceptual hash as the databases print it (hex); "" while it is not made yet.
// Not Stash's Fingerprints.GetInt64: its nil check is the wrong way round, so it panics for a video
// without a phash (every new video until the generate step reaches it, and every one it fails on)
// and answers 0 for one with a phash. The panic took the video's whole page down.
func goonseshPHash(fingerprints models.Fingerprints) string {
	fingerprint := fingerprints.For(models.FingerprintTypePhash)
	if fingerprint == nil {
		return ""
	}
	if value := fingerprint.Int64(); value != 0 {
		return strconv.FormatUint(uint64(value), 16)
	}
	return ""
}

// goonseshStudioNames is the filter's list of studios, most videos (or albums) first. A network
// counts what its series have, so it is listed even when no video names it directly: it is placed
// among the studios without series by that count, and the pages stay the same from one to the next.
func goonseshStudioNames(ctx context.Context, repo models.Repository, q *string, page, limit int, ofAlbums bool) ([]goonseshNamed, bool, error) {
	count := func(id int) int {
		if ofAlbums {
			return goonseshAlbumCount(ctx, repo, "studio", id)
		}
		return goonseshSceneCount(ctx, repo, goonseshNameCriterion("studio", id))
	}
	named := func(st *models.Studio, n int) goonseshNamed {
		item := goonseshNamed{ID: st.ID, Name: st.Name}
		if ofAlbums {
			item.Albums = &n
		} else {
			item.Scenes = &n
		}
		return item
	}
	sortBy, desc := "scenes_count", models.SortDirectionEnumDesc
	if ofAlbums {
		sortBy = "galleries_count"
	}
	all, zero := -1, 0
	withSeries := &models.StudioFilterType{ChildCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierGreaterThan}}
	plainOnes := func() *models.StudioFilterType {
		return &models.StudioFilterType{ChildCount: &models.IntCriterionInput{Value: 0, Modifier: models.CriterionModifierEquals}}
	}

	type network struct {
		item  goonseshNamed
		n, at int
	}
	parents, _, err := repo.Studio.Query(ctx, withSeries, &models.FindFilterType{PerPage: &all, Q: q})
	if err != nil {
		return nil, false, err
	}
	networks := []network{}
	for _, st := range parents {
		if n := count(st.ID); n > 0 {
			networks = append(networks, network{item: named(st, n), n: n})
		}
	}
	sort.SliceStable(networks, func(a, b int) bool {
		if networks[a].n != networks[b].n {
			return networks[a].n > networks[b].n
		}
		return strings.ToLower(networks[a].item.Name) < strings.ToLower(networks[b].item.Name)
	})
	for i := range networks {
		// Its place: after the studios without series that have more, and the networks before it.
		filter := plainOnes()
		more := &models.IntCriterionInput{Value: networks[i].n, Modifier: models.CriterionModifierGreaterThan}
		if ofAlbums {
			filter.GalleryCount = more
		} else {
			filter.SceneCount = more
		}
		_, above, err := repo.Studio.Query(ctx, filter, &models.FindFilterType{PerPage: &zero, Q: q})
		if err != nil {
			return nil, false, err
		}
		networks[i].at = above + i
	}

	start, end := (page-1)*limit, page*limit
	before := 0
	here := []network{}
	for _, top := range networks {
		switch {
		case top.at < start:
			before++
		case top.at < end:
			here = append(here, top)
		}
	}
	// The studios without series this page has room for.
	offset, need := start-before, limit-len(here)
	plain := []*models.Studio{}
	for p := offset/limit + 1; len(plain) < offset%limit+need; p++ {
		at := p
		batch, _, err := repo.Studio.Query(ctx, plainOnes(), &models.FindFilterType{Page: &at, PerPage: &limit, Sort: &sortBy, Direction: &desc, Q: q})
		if err != nil {
			return nil, false, err
		}
		plain = append(plain, batch...)
		if len(batch) < limit {
			break
		}
	}
	if skip := offset % limit; skip < len(plain) {
		plain = plain[skip:]
	} else {
		plain = nil
	}

	out := []goonseshNamed{}
	ended := false
	for i := start; i < end; i++ {
		if len(here) > 0 && (here[0].at <= i || ended || len(plain) == 0) {
			out = append(out, here[0].item)
			here = here[1:]
			continue
		}
		if ended || len(plain) == 0 {
			break
		}
		st := plain[0]
		plain = plain[1:]
		n := count(st.ID)
		if n == 0 {
			// Most first: from here on nothing has any.
			ended = true
			i--
			continue
		}
		out = append(out, named(st, n))
	}
	return out, len(out) == limit && !ended, nil
}
