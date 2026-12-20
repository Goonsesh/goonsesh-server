package sqlite

import "context"

// Every video and the studios it names: its own and the additional ones (internal/api/goonsesh_studios.go).
const sceneStudioCredits = `SELECT id AS scene_id, studio_id FROM scenes WHERE studio_id IS NOT NULL
UNION ALL SELECT scene_id, CAST(SUBSTR(field, 17) AS INTEGER) FROM scene_custom_fields WHERE field GLOB 'goonsesh_studio_[0-9]*'`

// GoonseshStudioCounts is how many videos (or albums with pictures) each studio has, a network with
// what its series have, every one counted once. An album has its own studio and its videos'. One pass
// for all of them: the filter's list asked the database once or twice for every studio.
func (qb *StudioStore) GoonseshStudioCounts(ctx context.Context, ofAlbums bool) (map[int]int, error) {
	type pair struct{ item, studio int }
	read := func(query string, each func(pair)) error {
		rows, err := dbWrapper.QueryxContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pair
			if err := rows.Scan(&p.item, &p.studio); err != nil {
				return err
			}
			each(p)
		}
		return rows.Err()
	}

	parents := map[int]int{}
	if err := read(`SELECT id, parent_id FROM studios WHERE parent_id IS NOT NULL`, func(p pair) { parents[p.item] = p.studio }); err != nil {
		return nil, err
	}
	query := sceneStudioCredits
	if ofAlbums {
		query = `SELECT gallery_id, studio_id FROM (
    SELECT id AS gallery_id, studio_id FROM galleries WHERE studio_id IS NOT NULL
    UNION ALL SELECT sg.gallery_id, c.studio_id FROM scenes_galleries sg JOIN (` + sceneStudioCredits + `) c ON c.scene_id = sg.scene_id
) WHERE gallery_id IN (SELECT gallery_id FROM galleries_images)`
	}
	counts := map[int]int{}
	seen := map[pair]bool{}
	err := read(query, func(p pair) {
		// Up through its networks. One already counted for this item has counted the rest of the way.
		for p.studio != 0 && !seen[p] {
			seen[p] = true
			counts[p.studio]++
			p.studio = parents[p.studio]
		}
	})
	return counts, err
}
