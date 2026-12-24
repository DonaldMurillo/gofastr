package journal_test

import (
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// A field that changes only the case of its name keeps its values: the
// seed rows and weights take the new spelling. They used to lose the
// column, so the next restart or undo derived rows without it.
func TestCaseRenameKeepsSeedColumn(t *testing.T) {
	posts := func(field string) *world.Entity {
		return &world.Entity{Name: "posts", Fields: []world.Field{{Name: field, Type: "string"}}}
	}
	s, err := journal.ReplayEntries([]journal.Entry{
		pageEntry(t, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: posts("title")}),
		pageEntry(t, "2", journal.OpAddSeed, journal.AddSeedPayload{Seed: &world.Seed{Entity: "posts",
			Rows: []map[string]any{{"id": "p1", "title": "x", "gone": "y"}}, Weights: map[string]map[string]int{"title": {"x": 1}}}}),
		planEntry(t, "3", journal.KindPlanProposed, journal.PlanProposedPayload{PlanID: "p", Steps: []string{"x"},
			Targets: []journal.PlanTarget{{Op: "update_entity", Name: "posts"}}}),
		planEntry(t, "4", journal.KindPlanApproved, journal.PlanApprovedPayload{PlanID: "p"}),
		pageEntry(t, "5", journal.OpUpdateEntity, journal.UpdateEntityPayload{Entity: posts("Title"), PlanID: "p"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := s.World.Seeds[0]
	if want := []map[string]any{{"id": "p1", "Title": "x"}}; !reflect.DeepEqual(seed.Rows, want) {
		t.Errorf("seed rows = %v, want %v", seed.Rows, want)
	}
	if want := map[string]map[string]int{"Title": {"x": 1}}; !reflect.DeepEqual(seed.Weights, want) {
		t.Errorf("seed weights = %v, want %v", seed.Weights, want)
	}
}
