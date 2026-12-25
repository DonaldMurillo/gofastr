package appgen

import (
	"os"
	"path/filepath"
	"testing"
)

// An entity whose Access permission sits in a constant stops pack and
// --add (PackReadEntities), but the client, SDK, CLI and endpoint
// generators, which never use Exposure, still read its fields.
func TestCodegenReadsPastAnUnreadableExposure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := `package entities

const readPerm = "ledger:read"

func registerLedger(app *framework.App) {
	app.Entity("ledger", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &framework.ExposureConfig{Access: &framework.AccessConfig{Read: readPerm}},
	})
}
`
	if err := os.MkdirAll(filepath.Join(dir, "entities"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entities", "ledger.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PackReadEntities(dir); err == nil {
		t.Error("PackReadEntities read an Access permission held in a constant; want a refusal")
	}
	decls, err := readEntitiesForCodegen(dir)
	if err != nil || len(decls) != 1 || len(decls[0].Fields) != 1 {
		t.Fatalf("readEntitiesForCodegen = %+v, %v; want ledger with its field", decls, err)
	}
}
