package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// The library's own performer, studio and category pages — for a name goonsesh has no page for, the
// page is the member's own, made of what their library knows (Stash's performer, studio and tag).
//
// And the link between the two: once a name is found on goonsesh, the library remembers which page
// it is — as a Stash ID under goonsesh's endpoint, the way Stash links its performers to StashDB —
// so the next tap goes there directly, and it holds in Stash's own UI too.
const goonseshEndpoint = "https://goonsesh.com"

func goonseshIDOf(ids []models.StashID) string {
	for _, id := range ids {
		if id.Endpoint == goonseshEndpoint {
			return id.StashID
		}
	}
	return ""
}

type goonseshFact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type goonseshEntity struct {
	Type           string         `json:"type"` // performer | studio | category
	ID             int            `json:"id"`
	Name           string         `json:"name"`
	Disambiguation string         `json:"disambiguation,omitempty"`
	Gender         string         `json:"gender,omitempty"`
	Aliases        []string       `json:"aliases"`
	Details        string         `json:"details"`
	URLs           []string       `json:"urls"`
	Facts          []goonseshFact `json:"facts"`
	Scenes         int            `json:"scenes"`
	HasImage       bool           `json:"hasImage"`
	ImageVersion   int64          `json:"imageVersion"`
	GoonseshID     string         `json:"goonseshId,omitempty"`
}

func addGoonseshFact(facts []goonseshFact, label, value string) []goonseshFact {
	if value = strings.TrimSpace(value); value != "" {
		facts = append(facts, goonseshFact{Label: label, Value: value})
	}
	return facts
}

func performerFacts(p *models.Performer) []goonseshFact {
	facts := []goonseshFact{}
	if p.Birthdate != nil {
		born := p.Birthdate.String()
		if t, err := time.Parse("2006-01-02", born); err == nil {
			age := time.Now().Year() - t.Year()
			if time.Now().YearDay() < t.YearDay() {
				age--
			}
			born = fmt.Sprintf("%s (%d)", t.Format("Jan 2, 2006"), age)
		}
		facts = addGoonseshFact(facts, "Born", born)
	}
	facts = addGoonseshFact(facts, "Country", p.Country)
	facts = addGoonseshFact(facts, "Ethnicity", p.Ethnicity)
	facts = addGoonseshFact(facts, "Hair", p.HairColor)
	facts = addGoonseshFact(facts, "Eyes", p.EyeColor)
	if p.Height != nil && *p.Height > 0 {
		facts = addGoonseshFact(facts, "Height", fmt.Sprintf("%d cm", *p.Height))
	}
	facts = addGoonseshFact(facts, "Measurements", p.Measurements)
	if p.CareerStart != nil {
		career := goonseshYear(p.CareerStart) + " –"
		if p.CareerEnd != nil {
			career += " " + goonseshYear(p.CareerEnd)
		}
		facts = addGoonseshFact(facts, "Career", career)
	}
	return facts
}

func goonseshYear(d *models.Date) string {
	text := d.String()
	if len(text) > 4 {
		return text[:4]
	}
	return text
}

func countGoonseshScenes(ctx context.Context, repo models.Repository, filter *models.SceneFilterType) int {
	zero := 0
	result, err := repo.Scene.Query(ctx, models.SceneQueryOptions{
		QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{PerPage: &zero}, Count: true},
		SceneFilter:  filter,
	})
	if err != nil {
		return 0
	}
	return result.Count
}

func goonseshEntityType(r *http.Request) (string, int, error) {
	kind := chi.URLParam(r, "entityType")
	id, err := strconv.Atoi(chi.URLParam(r, "entityId"))
	if err != nil || id <= 0 {
		return "", 0, errors.New("bad id")
	}
	switch kind {
	case "performer", "studio", "category":
		return kind, id, nil
	}
	return "", 0, errors.New("unknown type")
}

func loadGoonseshEntity(ctx context.Context, repo models.Repository, kind string, id int) (*goonseshEntity, error) {
	includes := []string{strconv.Itoa(id)}
	switch kind {
	case "performer":
		p, err := repo.Performer.Find(ctx, id)
		if err != nil || p == nil {
			return nil, errors.New("not found")
		}
		_ = p.LoadAliases(ctx, repo.Performer)
		_ = p.LoadURLs(ctx, repo.Performer)
		_ = p.LoadStashIDs(ctx, repo.Performer)
		hasImage, _ := repo.Performer.HasImage(ctx, id)
		out := &goonseshEntity{
			Type: kind, ID: p.ID, Name: p.Name, Disambiguation: p.Disambiguation, Details: p.Details,
			Aliases: p.Aliases.List(), URLs: p.URLs.List(), Facts: performerFacts(p), HasImage: hasImage,
			ImageVersion: p.UpdatedAt.Unix(), GoonseshID: goonseshIDOf(p.StashIDs.List()),
			Scenes: countGoonseshScenes(ctx, repo, &models.SceneFilterType{Performers: &models.MultiCriterionInput{Value: includes, Modifier: models.CriterionModifierIncludes}}),
		}
		if p.Gender != nil {
			out.Gender = p.Gender.String()
		}
		return out, nil
	case "studio":
		s, err := repo.Studio.Find(ctx, id)
		if err != nil || s == nil {
			return nil, errors.New("not found")
		}
		_ = s.LoadAliases(ctx, repo.Studio)
		_ = s.LoadURLs(ctx, repo.Studio)
		_ = s.LoadStashIDs(ctx, repo.Studio)
		hasImage, _ := repo.Studio.HasImage(ctx, id)
		facts := []goonseshFact{}
		if s.ParentID != nil {
			if parent, err := repo.Studio.Find(ctx, *s.ParentID); err == nil && parent != nil {
				facts = addGoonseshFact(facts, "Network", parent.Name)
			}
		}
		return &goonseshEntity{
			Type: kind, ID: s.ID, Name: s.Name, Details: s.Details, Aliases: s.Aliases.List(), URLs: s.URLs.List(),
			Facts: facts, HasImage: hasImage, ImageVersion: s.UpdatedAt.Unix(), GoonseshID: goonseshIDOf(s.StashIDs.List()),
			Scenes: countGoonseshScenes(ctx, repo, &models.SceneFilterType{Studios: &models.HierarchicalMultiCriterionInput{Value: includes, Modifier: models.CriterionModifierIncludes}}),
		}, nil
	default:
		t, err := repo.Tag.Find(ctx, id)
		if err != nil || t == nil || isGoonseshMarkTag(t.Name) {
			return nil, errors.New("not found")
		}
		_ = t.LoadAliases(ctx, repo.Tag)
		_ = t.LoadStashIDs(ctx, repo.Tag)
		hasImage, _ := repo.Tag.HasImage(ctx, id)
		return &goonseshEntity{
			Type: kind, ID: t.ID, Name: t.Name, Details: t.Description, Aliases: t.Aliases.List(), URLs: []string{},
			Facts: []goonseshFact{}, HasImage: hasImage, ImageVersion: t.UpdatedAt.Unix(), GoonseshID: goonseshIDOf(t.StashIDs.List()),
			Scenes: countGoonseshScenes(ctx, repo, &models.SceneFilterType{Tags: &models.HierarchicalMultiCriterionInput{Value: includes, Modifier: models.CriterionModifierIncludes}}),
		}, nil
	}
}

func goonseshEntityHandler(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var entity *goonseshEntity
		err = txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			entity, err = loadGoonseshEntity(ctx, repo, kind, id)
			return err
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, entity)
	}
}

// goonseshEntityLink remembers which goonsesh page a library name is: {"goonseshId": "abc123"}, or
// "" to forget it.
func goonseshEntityLink(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		var in struct {
			GoonseshID string `json:"goonseshId"`
		}
		if err == nil {
			err = readGoonseshBody(r, &in)
		}
		in.GoonseshID = strings.TrimSpace(in.GoonseshID)
		if err != nil || len(in.GoonseshID) > 128 || strings.ContainsAny(in.GoonseshID, "/?#") {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
			return
		}
		err = txn.WithTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			return goonseshSetEntityLink(ctx, repo, kind, id, in.GoonseshID)
		})
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]string{"goonseshId": in.GoonseshID})
	}
}

// goonseshSetEntityLink keeps a library name's goonsesh page as its Stash ID with goonsesh's
// endpoint ("" forgets it); every other endpoint's IDs (StashDB, TPDB) stay as they are.
func goonseshSetEntityLink(ctx context.Context, repo models.Repository, kind string, id int, goonseshID string) error {
	var current []models.StashID
	switch kind {
	case "performer":
		p, err := repo.Performer.Find(ctx, id)
		if err != nil || p == nil {
			return errors.New("not found")
		}
		if err := p.LoadStashIDs(ctx, repo.Performer); err != nil {
			return err
		}
		current = p.StashIDs.List()
	case "studio":
		s, err := repo.Studio.Find(ctx, id)
		if err != nil || s == nil {
			return errors.New("not found")
		}
		if err := s.LoadStashIDs(ctx, repo.Studio); err != nil {
			return err
		}
		current = s.StashIDs.List()
	default:
		t, err := repo.Tag.Find(ctx, id)
		if err != nil || t == nil {
			return errors.New("not found")
		}
		if err := t.LoadStashIDs(ctx, repo.Tag); err != nil {
			return err
		}
		current = t.StashIDs.List()
	}
	// Every other endpoint's IDs (StashDB, TPDB) stay as they are.
	next := []models.StashID{}
	for _, sid := range current {
		if sid.Endpoint != goonseshEndpoint {
			next = append(next, sid)
		}
	}
	if goonseshID != "" {
		next = append(next, models.StashID{Endpoint: goonseshEndpoint, StashID: goonseshID, UpdatedAt: time.Now()})
	}
	update := &models.UpdateStashIDs{StashIDs: next, Mode: models.RelationshipUpdateModeSet}
	switch kind {
	case "performer":
		partial := models.NewPerformerPartial()
		partial.StashIDs = update
		_, err := repo.Performer.UpdatePartial(ctx, id, partial)
		return err
	case "studio":
		partial := models.NewStudioPartial()
		partial.ID = id
		partial.StashIDs = update
		_, err := repo.Studio.UpdatePartial(ctx, partial)
		return err
	default:
		partial := models.NewTagPartial()
		partial.StashIDs = update
		_, err := repo.Tag.UpdatePartial(ctx, id, partial)
		return err
	}
}

// goonseshEntityImage serves a performer's photo, a studio's logo or a tag's image, sized for a
// profile header and kept beside the grid covers.
func goonseshEntityImage(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, id, err := goonseshEntityType(r)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		version := r.URL.Query().Get("v")
		if _, err := strconv.ParseInt(version, 10, 64); err != nil {
			version = "0"
		}
		path := filepath.Join(goonseshThumbDir(), fmt.Sprintf("%s-%d-%s.jpg", kind, id, version))
		if data, err := os.ReadFile(path); err == nil {
			serveGoonseshThumb(w, data)
			return
		}
		var image []byte
		if err := txn.WithReadTxn(r.Context(), repo.TxnManager, func(ctx context.Context) error {
			var err error
			switch kind {
			case "performer":
				image, err = repo.Performer.GetImage(ctx, id)
			case "studio":
				image, err = repo.Studio.GetImage(ctx, id)
			default:
				image, err = repo.Tag.GetImage(ctx, id)
			}
			return err
		}); err != nil || len(image) == 0 {
			http.NotFound(w, r)
			return
		}
		data, err := goonseshResizeCover(image, goonseshThumbWidth)
		if err != nil {
			// SVG logos and the like: as they are.
			serveGoonseshThumb(w, image)
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			_ = os.WriteFile(path, data, 0o644)
		}
		serveGoonseshThumb(w, data)
	}
}
