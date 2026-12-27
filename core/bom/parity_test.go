//gofastr:test-reads /core/dotenv/ /core/markdown/ /core/yaml/

package bom_test

import (
	"go/build"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/secrets"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// TestReadersIgnoreBOM feeds each reader of a hand-written text file the
// same input with and without a leading byte order mark and wants the
// same result. A reader added for a new file kind joins this table.
// core/migrate's parseMigration and the upgrade text matcher are
// unexported and carry the same case in their own packages.
func TestReadersIgnoreBOM(t *testing.T) {
	readers := []struct {
		name string
		in   string
		read func(string) (any, error)
	}{
		{"dotenv", "KEY=value\nOTHER=2\n", func(s string) (any, error) {
			return dotenv.Parse(strings.NewReader(s))
		}},
		{"harness-secrets", harnessSecretsFixtureKey + "=fixture\n", newHarnessSecretsReader(t)},
		{"yaml", "name: shop\nport: 8080\n", func(s string) (any, error) {
			n, err := yaml.Parse(s)
			if err != nil {
				return nil, err
			}
			if v := n.Map["name"]; v != nil {
				return v.Value, nil
			}
			return nil, nil
		}},
		{"markdown", "---\ntitle: Hello\n---\n# Body\n", func(s string) (any, error) {
			d := markdown.Render(s)
			return []any{d.Frontmatter, d.HTML}, nil
		}},
		{"routines", "CREATE OR REPLACE FUNCTION f() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql;\n", func(s string) (any, error) {
			fsys := fstest.MapFS{"r/f.pg.sql": {Data: []byte(s)}}
			return migrate.RoutinesFS(fsys, "r")
		}},
	}
	for _, r := range readers {
		t.Run(r.name, func(t *testing.T) {
			plain, err := r.read(r.in)
			if err != nil {
				t.Fatalf("without a BOM: %v", err)
			}
			marked, err := r.read(bom.UTF8 + r.in)
			if err != nil {
				t.Fatalf("with a BOM: %v", err)
			}
			if !reflect.DeepEqual(plain, marked) {
				t.Errorf("a leading BOM changed the result:\nplain  %#v\nmarked %#v", plain, marked)
			}
		})
	}
}

const harnessSecretsFixtureKey = "HARNESS_BOM_PARITY_TEST_API_KEY"

func newHarnessSecretsReader(t *testing.T) func(string) (any, error) {
	t.Helper()
	repo := t.TempDir()
	dir := filepath.Join(repo, ".harness-secrets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(harnessSecretsFixtureKey, "")
	return func(s string) (any, error) {
		if err := os.Unsetenv(harnessSecretsFixtureKey); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "env"), []byte(s), 0o600); err != nil {
			return nil, err
		}
		_, err := secrets.LoadWithConsent(repo, "", true, nil)
		return os.Getenv(harnessSecretsFixtureKey), err
	}
}

// TestUnmountableReadersSkipBOMPackage holds the readers that
// `gofastr unmount` can copy out of the module free of internal/ imports.
// They share core/bom directly without importing any gofastr internal/ package.
func TestUnmountableReadersSkipBOMPackage(t *testing.T) {
	const wantBOM = "github.com/DonaldMurillo/gofastr/core/bom"
	for _, dir := range []string{"core/dotenv", "core/markdown", "core/yaml"} {
		pkg, err := build.ImportDir(filepath.Join("..", "..", dir), 0)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		usesBOM := false
		for _, imp := range pkg.Imports {
			if strings.HasPrefix(imp, "github.com/DonaldMurillo/gofastr/internal/") {
				t.Errorf("%s imports %s: an unmounted copy would not build", dir, imp)
			}
			if imp == wantBOM {
				usesBOM = true
			}
		}
		if !usesBOM {
			t.Errorf("%s does not import %s: share core/bom rather than duplicating BOM trimming", dir, wantBOM)
		}
	}
}
