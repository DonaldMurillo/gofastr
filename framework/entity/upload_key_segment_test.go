package entity

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

// A file field stores under uploads/<entity>/<field>/, so an entity or file
// field name LocalStorage cannot hold as a key segment is refused at boot.
func TestValidateRefusesUnwritableUploadSegments(t *testing.T) {
	cases := []struct {
		name, entity, field string
		fieldType           schema.FieldType
		wantErr             bool
	}{
		{"plain", "posts", "cover", schema.Image, false},
		{"reserved entity", "aux", "cover", schema.Image, true},
		{"reserved entity with dot", "con.d", "doc", schema.File, true},
		{"reserved field", "posts", "nul", schema.File, true},
		{"reserved field upper", "posts", "COM1", schema.Image, true},
		{"entity ends in a dot", "posts.", "doc", schema.File, true},
		{"entity with colon", "a:b", "doc", schema.File, true},
		{"reserved names without a file field", "aux", "con", schema.String, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := Define(tc.entity, EntityConfig{
				Table:  "t",
				Fields: []schema.Field{{Name: tc.field, Type: tc.fieldType}},
			})
			err := e.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() = %v, want error %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, upload.ErrInvalidKey) {
				t.Fatalf("Validate() = %v, want it to wrap upload.ErrInvalidKey", err)
			}
		})
	}
}
