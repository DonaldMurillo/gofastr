package appgen

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// exposure.reader in gofastr.yml or a JSON declaration reaches
// ExposureConfig.Reader and the generated registration, so a declared
// CRUD-off entity can open itself to a crud.Reader.
func TestExposureReaderDeclarationReachesTheConfig(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteTestFile(t, path, `
app:
  name: Headless
entities:
  - name: ledger
    exposure:
      crud: false
      reader: true
    fields:
      - name: title
        type: string
`)
	bp, err := appspec.LoadAppSpec(path)
	if err != nil {
		t.Fatalf("LoadAppSpec: %v", err)
	}
	decl := bp.Entities[0]
	if cfg, err := decl.Config(); err != nil || !cfg.Exposure.Reader {
		t.Fatalf("YAML exposure.reader: Config() = %+v, %v; want Reader", cfg.Exposure, err)
	}
	generated, err := RenderEntityRegistration(decl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(generated, "Reader: true") {
		t.Errorf("generated registration lacks Reader: true:\n%s", generated)
	}

	var jd entity.EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"ledger","exposure":{"crud":false,"reader":true},"fields":[{"name":"title","type":"string"}]}`), &jd); err != nil {
		t.Fatal(err)
	}
	if cfg, err := jd.Config(); err != nil || !cfg.Exposure.Reader {
		t.Fatalf("JSON exposure.reader: Config() = %+v, %v; want Reader", cfg.Exposure, err)
	}

	var flatJSON entity.EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"ledger","crud":false,"reader":true,"fields":[{"name":"title","type":"string"}]}`), &flatJSON); err != nil {
		t.Fatal(err)
	}
	if cfg, err := flatJSON.Config(); err != nil || !cfg.Exposure.Reader {
		t.Fatalf("JSON flat reader: Config() = %+v, %v; want Reader", cfg.Exposure, err)
	}
}
