package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core/settings"
)

func TestEndpointFileLeftOutOfTheBuildWarns(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Endpoints: []settings.Endpoint{
		{Name: "refund", Handler: "entities/orders_endpoints.go#Refund"},
		{Name: "clean", Handler: "entities/clean_windows.go#CleanWindows"},
		{Name: "sign", Handler: "entities/sign_linux_arm64.go#Sign"},
	}}
	got := CommonLintFindings(bp, t.TempDir())
	if len(got) != 2 {
		t.Fatalf("warnings = %q, want one for clean and one for sign", got)
	}
	for i, want := range [][]string{
		{`"clean"`, "entities/clean_windows.go", "undefined: CleanWindows", "entities/clean_windows_endpoint.go"},
		{`"sign"`, "entities/sign_linux_arm64.go", "undefined: Sign"},
	} {
		for _, part := range want {
			if !strings.Contains(got[i], part) {
				t.Errorf("warning lacks %q: %s", part, got[i])
			}
		}
	}
}
