package scene

import (
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/jsonschema"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/assert"
)

// A video's additional studios leave a library by name and come into another under that library's IDs.
func TestAdditionalStudiosTravelByName(t *testing.T) {
	db := mocks.NewDatabase()
	db.Studio.On("Find", testCtx, 7).Return(&models.Studio{ID: 7, Name: "Second"}, nil)
	db.Studio.On("Find", testCtx, 12).Return(&models.Studio{ID: 12, Name: "Third"}, nil)
	fields := map[string]interface{}{"goonsesh_studio_12": true, "goonsesh_studio_7": true, "mine": "kept"}
	assert.Nil(t, GoonseshExportStudios(testCtx, db.Studio, fields))
	assert.Equal(t, map[string]interface{}{"goonsesh_studios": "Second\nThird", "mine": "kept"}, fields)

	db.Studio.On("FindByName", testCtx, "First", false).Return(&models.Studio{ID: 1}, nil)
	db.Studio.On("FindByName", testCtx, "Second", false).Return(&models.Studio{ID: 40}, nil)
	db.Studio.On("FindByName", testCtx, "Third", false).Return(nil, nil)
	fields["goonsesh_studio_99"] = true // another library's ID, from an older export
	i := Importer{
		StudioWriter:        db.Studio,
		Input:               jsonschema.Scene{Studio: "First", CustomFields: fields},
		MissingRefBehaviour: models.ImportMissingRefEnumIgnore,
	}
	assert.Nil(t, i.PreImport(testCtx))
	assert.Equal(t, models.CustomFieldMap{"goonsesh_studio_40": true, "mine": "kept"}, models.CustomFieldMap(i.customFields))
}
