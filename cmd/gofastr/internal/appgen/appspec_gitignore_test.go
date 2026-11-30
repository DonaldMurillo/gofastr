package appgen

import (
	"strings"
	"testing"
)

// An app with no secret still writes local state (.gofastr/, the SQLite
// file) that must stay out of git.
func TestGitignoreShipsWithoutSecrets(t *testing.T) {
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
	if ignore := fileContent(files, ".gitignore"); !strings.Contains(ignore, ".gofastr/") || !strings.Contains(ignore, "*.db") {
		t.Errorf(".gitignore missing or incomplete:\n%s", ignore)
	}
}
