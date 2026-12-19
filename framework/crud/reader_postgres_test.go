package crud

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// TestPGReaderHidesScopedRowsAndCounts runs the Reader's scoped reads and
// relation counts against a live Postgres: the gated key subqueries, the
// grouped count and the $N numbering across them.
func TestPGReaderHidesScopedRowsAndCounts(t *testing.T) {
	f := newReaderFixtureOn(t, pgtest.DB(t), scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	r := f.handler(f.issues).Reader(aliceT1())

	rows, err := r.List(ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := joinedIDs(rows); got != "i1,i2,i8" {
		t.Errorf("List = %s, want i1,i2,i8", got)
	}
	if n, err := r.Count(ListOptions{}); err != nil || n != 3 {
		t.Errorf("Count = %d, %v", n, err)
	}
	for _, id := range []string{"i3", "i4", "i5", "i6", "i7"} {
		if _, err := r.Get(id); !IsNotFound(err) {
			t.Errorf("Get(%s) = %v, want not found", id, err)
		}
	}
	eq := ListOptions{Filters: []filter.ParsedFilter{{Field: "id", Op: filter.OpEq, Value: "i4"}}}
	if ok, err := r.Exists(eq); err != nil || ok {
		t.Errorf("Exists(i4) = %v, %v", ok, err)
	}

	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i4"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i4": 0})
	got, err = r.CountRelated("outgoing", []string{"i1", "i2"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 6, "i2": 1})
	links := f.handler(f.links).Reader(aliceT1())
	got, err = links.CountRelated("blocked", []string{"l12", "l14"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l12": 1, "l14": 0})
	got, err = r.CountRelated("blocked_by", []string{"i2", "i8"}, ListOptions{})
	wantCounts(t, "blocked_by", got, err, map[string]int{"i2": 1, "i8": 0})

	anon := f.handler(f.issues).Reader(ctxWithUser("alice"))
	if _, err := anon.CountRelated("blocks", nil, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("CountRelated with no tenant: %v, want ErrForbidden", err)
	}
}

// TestPGCountRelatedSurvivesAwkwardTableNames is
// TestCountRelatedSurvivesAwkwardTableNames on Postgres, which folds and
// quotes table names by its own rules.
func TestPGCountRelatedSurvivesAwkwardTableNames(t *testing.T) {
	countOverAwkwardTables(t, pgtest.DB)
}
