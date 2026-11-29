package api

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/stashapp/stash/pkg/models"
)

// A picker's free text read the way a member types it ("jane doe some studio" finds
// every video of Jane Doe at Some Studio): the names the library knows — performers
// (and their aliases), studios, tags — matched as whole words, longest first, and whatever is left
// searched in the titles. The video picker of an album uses it (?match= on /goonsesh/api/scenes),
// and the album picker of a video (?match= on /goonsesh/api/galleries).

type goonseshMatch struct {
	performers []string // ids: all of them
	studios    []string // any of them
	tags       []string // all of them
	rest       string   // the words that are no name
}

func (m goonseshMatch) named() bool {
	return len(m.performers)+len(m.studios)+len(m.tags) > 0
}

func (m goonseshMatch) restQ() *string {
	if m.rest == "" {
		return nil
	}
	rest := m.rest
	return &rest
}

func (m goonseshMatch) sceneFilter() *models.SceneFilterType {
	filter := &models.SceneFilterType{}
	if len(m.performers) > 0 {
		filter.Performers = &models.MultiCriterionInput{Value: m.performers, Modifier: models.CriterionModifierIncludesAll}
	}
	if len(m.studios) > 0 {
		filter.Studios = &models.HierarchicalMultiCriterionInput{Value: m.studios, Modifier: models.CriterionModifierIncludes}
	}
	if len(m.tags) > 0 {
		filter.Tags = &models.HierarchicalMultiCriterionInput{Value: m.tags, Modifier: models.CriterionModifierIncludesAll}
	}
	return filter
}

// addToAlbums narrows an album query (which may hold other criteria) to the matched names.
func (m goonseshMatch) addToAlbums(filter *models.GalleryFilterType) {
	if len(m.performers) > 0 {
		filter.Performers = &models.MultiCriterionInput{Value: m.performers, Modifier: models.CriterionModifierIncludesAll}
	}
	if len(m.studios) > 0 {
		filter.Studios = &models.HierarchicalMultiCriterionInput{Value: m.studios, Modifier: models.CriterionModifierIncludes}
	}
	if len(m.tags) > 0 {
		filter.Tags = &models.HierarchicalMultiCriterionInput{Value: m.tags, Modifier: models.CriterionModifierIncludesAll}
	}
}

// goonseshWords is text as lower-case words: what is not a letter or a digit separates them.
func goonseshWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

type goonseshMatchName struct {
	kind  string // performer | studio | tag
	id    int
	words []string
}

// goonseshMatchText reads text as names of the library and the rest.
func goonseshMatchText(ctx context.Context, repo models.Repository, text string) goonseshMatch {
	words := goonseshWords(text)
	candidates := []goonseshMatchName{}
	seen := map[string]bool{}
	add := func(kind string, id int, name string) {
		w := goonseshWords(name)
		key := kind + ":" + strconv.Itoa(id) + ":" + strings.Join(w, " ")
		if len(w) == 0 || seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, goonseshMatchName{kind: kind, id: id, words: w})
	}
	asked := map[string]bool{}
	perPage := 40
	for _, word := range words {
		if len([]rune(word)) < 2 || asked[word] {
			continue
		}
		asked[word] = true
		q := word
		find := &models.FindFilterType{Q: &q, PerPage: &perPage}
		if performers, _, err := repo.Performer.Query(ctx, nil, find); err == nil {
			for _, p := range performers {
				add("performer", p.ID, p.Name)
				if err := p.LoadAliases(ctx, repo.Performer); err == nil {
					for _, alias := range p.Aliases.List() {
						add("performer", p.ID, alias)
					}
				}
			}
		}
		if studios, _, err := repo.Studio.Query(ctx, nil, find); err == nil {
			for _, st := range studios {
				add("studio", st.ID, st.Name)
			}
		}
		if tags, _, err := repo.Tag.Query(ctx, nil, find); err == nil {
			for _, t := range tags {
				if !isGoonseshMarkTag(t.Name) {
					add("tag", t.ID, t.Name)
				}
			}
		}
	}
	// The longest names first: "brazzers exxtra" before "brazzers".
	sort.SliceStable(candidates, func(i, j int) bool { return len(candidates[i].words) > len(candidates[j].words) })
	used := make([]bool, len(words))
	var out goonseshMatch
	picked := map[string]bool{}
	for _, c := range candidates {
		n := len(c.words)
		for start := 0; start+n <= len(words); start++ {
			fits := true
			for k := 0; k < n && fits; k++ {
				fits = !used[start+k] && words[start+k] == c.words[k]
			}
			if !fits {
				continue
			}
			for k := 0; k < n; k++ {
				used[start+k] = true
			}
			key := c.kind + ":" + strconv.Itoa(c.id)
			if !picked[key] {
				picked[key] = true
				id := strconv.Itoa(c.id)
				switch c.kind {
				case "performer":
					out.performers = append(out.performers, id)
				case "studio":
					out.studios = append(out.studios, id)
				default:
					out.tags = append(out.tags, id)
				}
			}
			break
		}
	}
	rest := []string{}
	for i, word := range words {
		if !used[i] {
			rest = append(rest, word)
		}
	}
	out.rest = strings.Join(rest, " ")
	return out
}
