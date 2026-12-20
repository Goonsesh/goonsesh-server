package identify

import (
	"context"
	"strconv"

	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
)

// GoonseshStudio finds the studio a metadata database names, or creates it as Identify does: with
// its ID there, its network and its picture. The result itself is left as it is.
func GoonseshStudio(ctx context.Context, endpoint string, w models.StudioReaderWriter, scraped *models.ScrapedStudio) (int, error) {
	s := *scraped
	if s.Parent != nil {
		parent := *s.Parent
		s.Parent = &parent
	}
	if err := match.ScrapedStudioHierarchy(ctx, w, &s, endpoint); err != nil {
		return 0, err
	}
	if s.StoredID != nil {
		return strconv.Atoi(*s.StoredID)
	}
	id, err := createMissingStudio(ctx, endpoint, w, &s)
	if err != nil {
		return 0, err
	}
	return *id, nil
}
