package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

// A failed seed row aborts the boot, so the emitted hook names the row by
// its one-based position, as a human counts YAML list entries, and wraps
// the cause: a ValidationError's text names each field and its message
// (crud.TestValidationErrorNamesItsFields), and callers of App.Start may
// errors.As it.
func TestSeedCreateErrorCarriesFieldDetail(t *testing.T) {
	t.Parallel()
	main := RenderAppSpecMain(seedDetailAppSpec())
	for _, want := range []string{
		"return seedCreateError(s.Entity, i+1, err)",
		"func seedCreateError(entity string, index int, err error) error",
		`return fmt.Errorf("seed %s row %d: %w", entity, index, err)`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("emitted main.go missing %q:\n%s", want, main)
		}
	}
}

// The message lands in application logs, and seed rows carry admin emails
// and passwords: the row's VALUES must never appear; only its position.
func TestSeedErrorOmitsRowValues(t *testing.T) {
	t.Parallel()
	main := RenderAppSpecMain(seedDetailAppSpec())
	if strings.Contains(main, "seedRowLabel") {
		t.Errorf("emitted main.go labels failing rows by value (seedRowLabel):\n%s", main)
	}
	if strings.Contains(main, `fmt.Sprintf("%v", row)`) {
		t.Errorf("emitted main.go formats the row map — values would reach the logs:\n%s", main)
	}
}

func seedDetailAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "SeedDetail", Module: "example.com/seeddetail"},
		Seed: []appspec.AppSpecSeedEntity{{
			Entity: "posts",
			Rows:   []map[string]any{{"title": "Hello"}},
		}},
	}
}
