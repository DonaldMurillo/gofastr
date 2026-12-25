package appgen

import (
	"strings"
	"testing"
)

// A spec with a Postgres URL and no driver generated an app that opened the
// URL with SQLite, while migrate generate wrote Postgres DDL from the same
// file.
func TestAppFollowsTheURLsEngine(t *testing.T) {
	t.Parallel()
	for url, driver := range map[string]string{
		"postgres://demo@localhost/demo":           "postgres",
		"PostgreSQL://demo:fixture@localhost/demo": "postgres",
		"file:demo.db": "sqlite",
		"file:x.db?note=postgres://demo@localhost/x": "sqlite",
	} {
		files := filesByName(mustRenderAppSpecFiles(t, loadE2EAppSpec(t, e2eAppSpecYAML(t, "", url))))
		if !strings.Contains(files["main.go"], `getEnv("DB_DRIVER", "`+driver+`")`) {
			t.Errorf("url %s: main.go does not default DB_DRIVER to %s", url, driver)
		}
		for _, name := range []string{"e2e_test.go", "axe_test.go"} {
			if got := strings.Contains(files[name], "DB_DRIVER=postgres"); got != (driver == "postgres") {
				t.Errorf("url %s: %s boots on Postgres = %v, want driver %s", url, name, got, driver)
			}
		}
	}
}

// With no driver, sql.Open would take a keyword string for a SQLite file name.
func TestKeywordDSNNeedsADriver(t *testing.T) {
	t.Parallel()
	const url = `"host=db dbname=app password=fixture"`
	_, err := RenderAppSpecCode(loadE2EAppSpec(t, e2eAppSpecYAML(t, "", url)))
	if err == nil || !strings.Contains(err.Error(), "app.db.driver") || strings.Contains(err.Error(), "fixture") {
		t.Errorf("render = %v, want a refusal that names app.db.driver and holds no password", err)
	}
	if _, err := RenderAppSpecCode(loadE2EAppSpec(t, e2eAppSpecYAML(t, "postgres", url))); err != nil {
		t.Errorf("with app.db.driver set: %v", err)
	}
}
