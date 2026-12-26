package appgen

import (
	"strings"
	"testing"
)

// An app with no secret still writes local state (.gofastr/, the SQLite
// file) that must stay out of git.
func TestGitignoreShipsWithoutSecrets(t *testing.T) {
	t.Parallel()
	files := renderSpecYAML(t, `app:
  name: Plain
  module: example.com/plain
screens:
  - name: home
    route: /
`)
	if fileContent(files, ".env") != "" {
		t.Fatal("premise: this app spec holds no secret")
	}
	ignore := fileContent(files, ".gitignore")
	for _, line := range []string{".gofastr/", "*.db", "dist/browser/", "dist/cloudflare/*", "!dist/cloudflare/wrangler.jsonc"} {
		if !strings.Contains(ignore, "\n"+line+"\n") {
			t.Errorf(".gitignore has no line %s:\n%s", line, ignore)
		}
	}
}
