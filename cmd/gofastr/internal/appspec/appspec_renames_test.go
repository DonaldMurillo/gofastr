package appspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBP writes an app spec and loads it, returning the error for inspection.
func loadBPWithEntity(t *testing.T, entityYAML string) (AppSpec, error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	bp := "app:\n  name: testapp\nentities:\n" + entityYAML
	if err := os.WriteFile(path, []byte(bp), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadAppSpec(path)
}

// TestRenamesDecodeFromYAML: a rename declared in app spec YAML reaches
// EntityConfig.Renames, so the schema diff can emit RENAME COLUMN instead of a
// data-losing drop+add. Renames were Go-declaration-only, which left the
// app spec workflow, the only input the standalone migration generator reads,
// unable to express the difference.
func TestRenamesDecodeFromYAML(t *testing.T) {
	bp, err := loadBPWithEntity(t, `  - name: posts
    table: posts
    renames:
      headline: title
    fields:
      - name: title
        type: string
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(bp.Entities) != 1 {
		t.Fatalf("entities = %d, want 1", len(bp.Entities))
	}
	cfg, err := bp.Entities[0].Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if got := cfg.Renames["headline"]; got != "title" {
		t.Errorf("Renames[headline] = %q, want \"title\"", got)
	}
}

// TestRenamesRejectUnsafeIdentifier: both sides of a rename become column names
// in emitted ALTER TABLE DDL, so they must be safe identifiers: an app spec is
// agent-transcribed text, not developer-authored SQL.
func TestRenamesRejectUnsafeIdentifier(t *testing.T) {
	for _, bad := range []string{
		`      "old\"; DROP TABLE posts; --": title`,
		`      headline: "title\"; DROP TABLE posts; --"`,
	} {
		_, err := loadBPWithEntity(t, `  - name: posts
    table: posts
    renames:
`+bad+`
    fields:
      - name: title
        type: string
`)
		if err == nil {
			t.Errorf("expected rejection for rename %s", strings.TrimSpace(bad))
			continue
		}
		// Must be rejected as an unsafe column name, not merely as an
		// unrecognised key. Otherwise this passes before the feature exists.
		if !strings.Contains(err.Error(), "not a safe column name") {
			t.Errorf("rename %s rejected for the wrong reason: %v", strings.TrimSpace(bad), err)
		}
	}
}

// TestRenamesTargetMustBeDeclared: a rename to a column the entity does not
// declare would never fire, so it is a typo worth catching at validate time.
func TestRenamesTargetMustBeDeclared(t *testing.T) {
	_, err := loadBPWithEntity(t, `  - name: posts
    table: posts
    renames:
      headline: nope
    fields:
      - name: title
        type: string
`)
	if err == nil {
		t.Fatal("expected a rename to an undeclared field to be rejected")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Errorf("error should name the undeclared target: %v", err)
	}
}

// A hint outlives its rename, so a field that takes the old name again met a
// refusal whose only advice was to remove that field. Removing the hint is
// the way out once every database has the new column.
func TestRenameHintAdvisesItsOwnRemoval(t *testing.T) {
	_, err := loadBPWithEntity(t, `  - name: posts
    table: posts
    renames:
      headline: title
    fields:
      - name: title
        type: string
      - name: headline
        type: string
`)
	if err == nil {
		t.Fatal("expected a rename of a declared field to be rejected")
	}
	for _, want := range []string{"remove the old field", "or remove the hint if the rename has already run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
}

// Several bad renames are reported sorted by the old name, so the same
// spec gives the same error text on every run (2026-10-27 M5).
func TestRenameErrorsInSortedOrder(t *testing.T) {
	for range 10 {
		_, err := loadBPWithEntity(t, `  - name: posts
    table: posts
    renames:
      dd: nope_d
      bb: nope_b
      aa: nope_a
      cc: nope_c
    fields:
      - name: title
        type: string
`)
		if err == nil {
			t.Fatal("expected the undeclared rename targets to be rejected")
		}
		msg := err.Error()
		a, b, c, d := strings.Index(msg, "nope_a"), strings.Index(msg, "nope_b"), strings.Index(msg, "nope_c"), strings.Index(msg, "nope_d")
		if a < 0 || !(a < b && b < c && c < d) {
			t.Fatalf("rename errors out of order: %v", err)
		}
	}
}

// TestAuthFooterHrefRejectedAtValidate: ui.Link degrades an unsafe footer href
// to a dead link at render time, which is safe but silent. The author gets a
// broken link instead of an error. Every sibling problem in validateAppSpec
// (theme values, relation names, screen layouts) fails the generate, so this
// one does too. It shares urlsafe.Anchor with the renderer, so validate and
// render cannot disagree about what is safe.
func TestAuthFooterHrefRejectedAtValidate(t *testing.T) {
	block := func(kind, key, href string) string {
		return `  - name: login
    route: /login
    body:
      - kind: ` + kind + `
        props:
          ` + key + `: "` + href + `"
`
	}
	for _, c := range []struct {
		name, kind, key, href string
		wantErr               bool
	}{
		{"login javascript", "login_form", "register_href", "javascript:fetch('//x')", true},
		{"signup javascript", "signup_form", "login_href", "javascript:alert(1)", true},
		{"login data uri", "login_form", "register_href", "data:text/html,<script>", true},
		{"login forgot javascript", "login_form", "forgot_href", "javascript:alert(1)", true},
		{"signup register javascript", "signup_form", "register_href", "javascript:alert(1)", true},
		{"login login_href javascript", "login_form", "login_href", "javascript:alert(1)", true},
		{"relative ok", "login_form", "register_href", "/signup", false},
		{"mailto ok", "login_form", "register_href", "mailto:help@example.com", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "gofastr.yml")
			bp := "app:\n  name: testapp\nscreens:\n" + block(c.kind, c.key, c.href)
			if err := os.WriteFile(path, []byte(bp), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadAppSpec(path)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected %q to be rejected", c.href)
				}
				if !strings.Contains(err.Error(), c.key) {
					t.Errorf("error should name the offending prop %q: %v", c.key, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%q should be accepted: %v", c.href, err)
			}
		})
	}
}
