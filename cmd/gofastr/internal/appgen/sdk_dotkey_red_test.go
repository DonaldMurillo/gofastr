//go:build red

package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func bughuntRunSDKFixture(t *testing.T, fixture, run string) ([]byte, error) {
	t.Helper()
	timestamps := false
	declarations := []framework.EntityDeclaration{{
		Name: "tags", PrimaryKey: []string{"slug"}, Timestamps: &timestamps,
		Fields: []framework.FieldDeclaration{{Name: "slug", Type: "string", Required: true}, {Name: "label", Type: "string"}},
	}}
	spec, err := buildSDKSpec(declarations, &SdkOptions{module: "example.com/repo", apiPrefix: "api"})
	mustNoErr(t, err)
	files, err := renderSDKGoFiles(spec)
	mustNoErr(t, err)
	directory := t.TempDir()
	for _, file := range files {
		mustWriteFile(t, filepath.Join(directory, file.Name), file.Content)
	}
	mustWriteFile(t, filepath.Join(directory, "bughunt_fixture_test.go"), fixture)
	repoRoot := initLocalGoMod(t, directory, "example.com/repo")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, directory))
	command := exec.Command("go", "test", "-count=1", "-run", "^"+run+"$", ".")
	command.Dir = directory
	command.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod")
	return command.CombinedOutput()
}

const bughuntDotKeyFixture = `package client_test

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"testing"

	client "example.com/repo"
	"example.com/repo/local"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestDotKeysRoundTrip(t *testing.T) {
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	if _, err := database.Exec("CREATE TABLE tags (slug TEXT PRIMARY KEY, label TEXT)"); err != nil {
		t.Fatal(err)
	}
	public := true
	application := framework.NewApp(framework.WithDB(database), framework.WithAPIPrefix("api"))
	application.Entity("tags", framework.EntityConfig{
		PrimaryKey: []string{"slug"},
		Fields:     []schema.Field{{Name: "slug", Type: schema.String, Required: true}, {Name: "label", Type: schema.String}},
		Exposure:   &framework.ExposureConfig{CRUD: &public, Public: true},
	}.WithTimestamps(false))
	server := httptest.NewServer(application.Router())
	defer server.Close()
	api := client.NewClient(server.URL+"/api", nil)
	for name, repo := range map[string]client.TagsRepo{
		"Local":  local.NewTagsLocal(application.InProcessHandler()),
		"Remote": client.NewTagsRemote(api),
	} {
		for _, slug := range []string{"a/b", "a b", "a%2Fb", "x?y", "h#i", "a/../b", name + "-plain"} {
			if _, err := repo.Create(context.Background(), client.TagsInput{Slug: slug}); err != nil {
				t.Fatalf("%s control create %q: %v", name, slug, err)
			}
			if got, err := repo.Get(context.Background(), slug); err != nil || got.Slug != slug {
				t.Fatalf("%s control get %q: %+v, %v", name, slug, got, err)
			}
			if err := repo.Delete(context.Background(), slug); err != nil {
				t.Fatalf("%s control delete %q: %v", name, slug, err)
			}
		}
		for _, slug := range []string{"..", "."} {
			created, err := repo.Create(context.Background(), client.TagsInput{Slug: slug})
			if err != nil || created.Slug != slug {
				t.Fatalf("%s create %q: %+v, %v", name, slug, created, err)
			}
			var raw struct {
				Data client.Tags ` + "`json:\"data\"`" + `
			}
			escaped := map[string]string{"..": "%2E%2E", ".": "%2E"}[slug]
			if err := api.Do(context.Background(), "GET", "/tags/"+escaped, nil, &raw); err != nil || raw.Data.Slug != slug {
				t.Fatalf("REST GET /tags/%s: %+v, %v", escaped, raw, err)
			}
			if got, err := repo.Get(context.Background(), slug); err != nil || got.Slug != slug {
				t.Errorf("%s: Get(%q) after Create(%q) = %+v, %v; want the created row", name, slug, slug, got, err)
			}
			if err := repo.Delete(context.Background(), slug); err != nil {
				t.Errorf("%s: Delete(%q) = %v; want nil", name, slug, err)
				_ = api.Do(context.Background(), "DELETE", "/tags/"+escaped, nil, nil)
			}
		}
	}
}
`

func TestRedSDKDotKeys(t *testing.T) {
	if output, err := bughuntRunSDKFixture(t, bughuntDotKeyFixture, "TestDotKeysRoundTrip"); err != nil {
		t.Fatalf("generated SDK cannot address a row keyed \".\" or \"..\": %v\n%s", err, output)
	}
}
