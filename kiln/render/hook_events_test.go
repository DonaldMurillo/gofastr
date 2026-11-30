package render

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Every event authoring admits registers on its own framework hook type, and an unknown one fails.
func TestHookEventsAllMap(t *testing.T) {
	for _, when := range world.HookEvents {
		app := framework.NewApp()
		w := world.New()
		w.Hooks = append(w.Hooks, &world.Hook{ID: "h", Entity: "posts", When: when})
		if err := applyHooks(app, w); err != nil {
			t.Fatalf("world admits hook event %q but render cannot register it: %v", when, err)
		}
		for _, other := range world.HookEvents {
			got := len(app.HookRegistry("posts").HooksFor(world.HookTypes[other]))
			if want := map[bool]int{true: 1}[other == when]; got != want {
				t.Errorf("hook %q: %d hooks on %s, want %d", when, got, other, want)
			}
		}
	}
	w := world.New()
	w.Hooks = append(w.Hooks, &world.Hook{ID: "h", Entity: "posts", When: "whenever"})
	if err := applyHooks(framework.NewApp(), w); err == nil {
		t.Error("applyHooks accepted an unknown event")
	}
}
