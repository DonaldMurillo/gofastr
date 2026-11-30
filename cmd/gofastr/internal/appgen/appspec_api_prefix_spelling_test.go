package appgen

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// Every spelling of api_prefix the loader accepts names the one path the framework mounts the entities at.
func TestAPIPrefixSpellingsShareTheFrameworkMount(t *testing.T) {
	const head = `app:
  name: Prefix
  module: example.com/prefix
  api_prefix: "%s"
  pwa:
    enabled: true
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
`
	load := func(t *testing.T, prefix, rest string) (appspec.AppSpec, error) {
		path := filepath.Join(t.TempDir(), "gofastr.yml")
		clitest.WriteTestFile(t, path, strings.Replace(head, "%s", prefix, 1)+rest)
		return appspec.LoadAppSpec(path)
	}
	for _, prefix := range []string{"v1/api", "/v1/api/", "v1//api", "./v1/api", "v1/api/.", "v1/x/../api"} {
		t.Run(prefix, func(t *testing.T) {
			bp, err := load(t, prefix, `screens:
  - name: write
    route: /write
    body:
      - kind: entity_form
        entity: posts
        fields: [title]
`)
			if err != nil {
				t.Fatal(err)
			}
			if bp.App.APIBase() != "/v1/api" {
				t.Errorf("APIBase() = %q, want /v1/api", bp.App.APIBase())
			}
			raw := bp
			raw.App.APIPrefix = prefix
			for _, b := range []appspec.AppSpec{bp, raw} {
				if lit := appSpecPWAOptionLiteral(b); !strings.Contains(lit, `DenyPaths: []string{"/v1/api"}`) {
					t.Errorf("api_prefix stored as %q: the PWA deny list does not name the API mount /v1/api:\n%s", b.App.APIPrefix, lit)
				}
			}
			if src := fileContent(mustRenderAppSpecFiles(t, bp), "screen_write.go"); !strings.Contains(src, `interactive.Post("/v1/api/posts")`) {
				t.Errorf("the form does not post to /v1/api/posts:\n%s", src)
			}

			_, err = load(t, prefix, `screens:
  - name: clash
    route: /v1/api/posts
    body:
      - kind: markdown
        text: hi
`)
			if err == nil || !strings.Contains(err.Error(), "/v1/api/posts") {
				t.Errorf("a screen on the posts API mount /v1/api/posts loaded: %v", err)
			}

			if _, err := load(t, prefix, `endpoints:
  - name: feature
    entity: posts
    method: POST
    path: "{id}/feature"
    handler: entities/posts_endpoints.go#Feature
`); err != nil {
				t.Errorf("one endpoint under /v1/api/posts: %v", err)
			}
			_, err = load(t, prefix, `endpoints:
  - name: feature
    entity: posts
    method: GET
    path: "{id}/feature"
    handler: entities/posts_endpoints.go#Feature
  - name: search
    entity: posts
    method: GET
    path: "search/{term}"
    handler: entities/posts_endpoints.go#Search
`)
			if err == nil || !strings.Contains(err.Error(), "GET /v1/api/posts/search/{term}") {
				t.Errorf("two overlapping endpoints under /v1/api/posts: %v", err)
			}
		})
	}
}
