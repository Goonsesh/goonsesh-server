package manager

import (
	"context"
	"fmt"
	"strings"

	"github.com/stashapp/stash/internal/identify"
	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/stashbox"
)

// What goonsesh's routes need of the identify task's parts (task_identify.go), which are this
// package's own: its sources — a metadata database (a stash-box), the names in a video's path — and
// an identifier built on them. Nothing here changes how Stash's own Identify task works.

const goonseshFileNameScraper = "builtin_autotag"

func (s *Manager) goonseshStashBoxSource(box *models.StashBox) stashboxSource {
	return stashboxSource{
		Client:                 stashbox.NewClient(*box, stashbox.ExcludeTagPatterns(s.Config.GetScraperExcludeTagPatterns())),
		endpoint:               box.Endpoint,
		txnManager:             s.Repository.TxnManager,
		sceneFingerprintGetter: s.SceneService,
		matcher: match.SceneRelationships{
			PerformerFinder: s.Repository.Performer,
			TagFinder:       s.Repository.Tag,
			StudioFinder:    s.Repository.Studio,
		},
	}
}

// GoonseshStashBoxSource looks a video up in a metadata database by its fingerprints.
func (s *Manager) GoonseshStashBoxSource(box *models.StashBox) identify.ScraperSource {
	return identify.ScraperSource{
		Name:       "stash-box: " + box.Endpoint,
		Scraper:    s.goonseshStashBoxSource(box),
		RemoteSite: box.Endpoint,
	}
}

// GoonseshFileNameSource finds the names the library already knows — performers, a studio, tags —
// in a video's path (Stash's auto-tag, one video at a time). A performer known by one word only
// ("Angel", "Summer") is left out: such a word is in too many file names that do not mean them.
func (s *Manager) GoonseshFileNameSource() identify.ScraperSource {
	return identify.ScraperSource{
		Name:    "file names",
		Scraper: goonseshFileNames{scraperSource{cache: s.ScraperCache, scraperID: goonseshFileNameScraper}},
	}
}

type goonseshFileNames struct{ scraperSource }

func (s goonseshFileNames) ScrapeScenes(ctx context.Context, sceneID int) ([]*models.ScrapedScene, error) {
	found, err := s.scraperSource.ScrapeScenes(ctx, sceneID)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	scene := found[0]
	var performers []*models.ScrapedPerformer
	for _, performer := range scene.Performers {
		if performer.Name != nil && strings.Contains(strings.TrimSpace(*performer.Name), " ") {
			performers = append(performers, performer)
		}
	}
	scene.Performers = performers
	if len(scene.Performers) == 0 && scene.Studio == nil && len(scene.Tags) == 0 {
		return nil, nil
	}
	return found, nil
}

func (s goonseshFileNames) String() string { return "file names" }

// GoonseshOneScene is a source that answers one result already at hand: what the member picked.
func GoonseshOneScene(name, remoteSite string, scene *models.ScrapedScene) identify.ScraperSource {
	return identify.ScraperSource{Name: name, Scraper: goonseshOneScene{scene}, RemoteSite: remoteSite}
}

type goonseshOneScene struct{ scene *models.ScrapedScene }

func (s goonseshOneScene) ScrapeScenes(context.Context, int) ([]*models.ScrapedScene, error) {
	return []*models.ScrapedScene{s.scene}, nil
}

func (s goonseshOneScene) String() string { return "the member's pick" }

// GoonseshSceneIdentifier fills videos in from the sources, the first that knows the video.
func (s *Manager) GoonseshSceneIdentifier(defaults *identify.MetadataOptions, sources []identify.ScraperSource) *identify.SceneIdentifier {
	r := s.Repository
	return &identify.SceneIdentifier{
		TxnManager:                  r.TxnManager,
		SceneReaderUpdater:          r.Scene,
		StudioReaderWriter:          r.Studio,
		PerformerCreator:            r.Performer,
		TagFinderCreator:            r.Tag,
		DefaultOptions:              defaults,
		Sources:                     sources,
		SceneUpdatePostHookExecutor: s.PluginCache,
	}
}

// GoonseshStashBoxScenes asks a metadata database for a video: by its fingerprints, or — with a
// query — by words (a title, a performer). The results' names are matched to the library's.
func (s *Manager) GoonseshStashBoxScenes(ctx context.Context, box *models.StashBox, sceneID int, query string) ([]*models.ScrapedScene, error) {
	source := s.goonseshStashBoxSource(box)
	if strings.TrimSpace(query) == "" {
		return source.ScrapeScenes(ctx, sceneID)
	}
	results, err := source.QueryScene(ctx, query)
	if err != nil {
		return nil, err
	}
	if err := s.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
		for _, result := range results {
			if err := source.matcher.MatchRelationships(ctx, result, box.Endpoint); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("matching the results' names: %w", err)
	}
	return results, nil
}

// GoonseshStashBoxUser checks a metadata database's address and key: the account's name, or why not.
func GoonseshStashBoxUser(ctx context.Context, box models.StashBox) (string, error) {
	user, err := stashbox.NewClient(box).GetUser(ctx)
	if err != nil {
		return "", err
	}
	if user == nil || user.Me == nil {
		return "", fmt.Errorf("no account for this key")
	}
	return user.Me.Name, nil
}
