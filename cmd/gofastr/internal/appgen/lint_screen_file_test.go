package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

func TestScreenFileLeftOutOfTheBuildWarns(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{
		{Name: "home", Route: "/"},
		{Name: "smoke_test", Route: "/smoke"},
		{Name: "MaintenanceWindows", Route: "/maintenance"},
		// Drawn in screen_hosts_crud.go.
		{Name: "hosts_linux", Route: "/hosts", Body: []appspec.AppSpecBlock{{Type: "entity_list", Entity: "hosts"}}},
	}}
	got := CommonLintFindings(bp, t.TempDir())
	if len(got) != 2 {
		t.Fatalf("warnings = %q, want one for smoke_test and one for MaintenanceWindows", got)
	}
	for i, want := range [][]string{
		{`"smoke_test"`, "screen_smoke_test.go", "/smoke answers 404"},
		{`"MaintenanceWindows"`, "screen_maintenance_windows.go", "/maintenance answers 404"},
	} {
		for _, part := range want {
			if !strings.Contains(got[i], part) {
				t.Errorf("warning lacks %q: %s", part, got[i])
			}
		}
	}
}
