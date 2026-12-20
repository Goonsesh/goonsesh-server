package scene

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/stashapp/stash/pkg/models"
)

// A video's additional studios are custom fields named after the studio's ID
// (internal/api/goonsesh_studios.go). Another library gives the studio another ID, so an exported
// video carries their names instead, one per line.
const (
	goonseshStudioField  = "goonsesh_studio_"
	goonseshStudiosField = "goonsesh_studios"
)

func goonseshStudioOf(field string) (int, bool) {
	suffix, ok := strings.CutPrefix(field, goonseshStudioField)
	if !ok {
		return 0, false
	}
	id, err := strconv.Atoi(suffix)
	return id, err == nil && id > 0
}

// GoonseshExportStudios turns the additional studios among a video's custom fields into their names.
func GoonseshExportStudios(ctx context.Context, reader models.StudioGetter, fields map[string]interface{}) error {
	var ids []int
	for field := range fields {
		if id, ok := goonseshStudioOf(field); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	var names []string
	for _, id := range ids {
		studio, err := reader.Find(ctx, id)
		if err != nil {
			return err
		}
		delete(fields, goonseshStudioField+strconv.Itoa(id))
		if studio != nil {
			names = append(names, studio.Name)
		}
	}
	if len(names) > 0 {
		fields[goonseshStudiosField] = strings.Join(names, "\n")
	}
	return nil
}

// populateGoonseshStudios is the way back: the names become this library's studios.
func (i *Importer) populateGoonseshStudios(ctx context.Context) error {
	names, _ := i.customFields[goonseshStudiosField].(string)
	if i.customFields == nil {
		return nil
	}
	i.customFields = maps.Clone(i.customFields)
	delete(i.customFields, goonseshStudiosField)
	// An ID of the library it came from says nothing here.
	maps.DeleteFunc(i.customFields, func(field string, _ interface{}) bool {
		_, ok := goonseshStudioOf(field)
		return ok
	})
	for _, name := range strings.Split(names, "\n") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		studio, err := i.StudioWriter.FindByName(ctx, name, false)
		if err != nil {
			return fmt.Errorf("error finding studio by name: %v", err)
		}
		id := 0
		switch {
		case studio != nil:
			id = studio.ID
		case i.MissingRefBehaviour == models.ImportMissingRefEnumFail:
			return fmt.Errorf("scene studio '%s' not found", name)
		case i.MissingRefBehaviour == models.ImportMissingRefEnumCreate:
			if id, err = i.createStudio(ctx, name); err != nil {
				return err
			}
		default:
			continue
		}
		if i.scene.StudioID == nil || *i.scene.StudioID != id {
			i.customFields[goonseshStudioField+strconv.Itoa(id)] = true
		}
	}
	return nil
}
