package appgen

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The generated app hands api_prefix to framework.AppConfig, which mounts
// the entities at mountpath.NormalizePrefix of it; a generated screen must
// post to that same path, whatever spelling the spec used.
func TestScreenAPIBaseMatchesTheFrameworkMount(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"v1//api", "./v1/api", "v1/api/."} {
		t.Run(prefix, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gofastr.yml")
			clitest.WriteTestFile(t, path, `app:
  name: Prefix
  module: example.com/prefix
  api_prefix: "`+prefix+`"
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
screens:
  - name: write
    route: /write
    body:
      - kind: entity_form
        entity: posts
        fields: [title]
`)
			bp, err := appspec.LoadAppSpec(path)
			if err != nil {
				t.Fatal(err)
			}
			src := fileContent(mustRenderAppSpecFiles(t, bp), "screen_write.go")
			if !strings.Contains(src, `interactive.Post("/v1/api/posts")`) {
				t.Fatalf("api_prefix %q: the form does not post to /v1/api/posts:\n%s", prefix, src)
			}
		})
	}
}
