package hostenv

import (
	"strings"
	"testing"
)

func TestSetup(t *testing.T) {
	for value, want := range map[string]SetupMode{
		"": SetupAuto, "auto": SetupAuto, "off": SetupOff, "OFF": SetupOff, " Force\n": SetupForce,
	} {
		t.Setenv("GOFASTR_SETUP", value)
		if got, err := Setup(); got != want || err != nil {
			t.Errorf("GOFASTR_SETUP=%q: got %d, %v; want %d", value, got, err, want)
		}
	}
	t.Setenv("GOFASTR_SETUP", "yes")
	if got, err := Setup(); err == nil || !strings.Contains(err.Error(), `"yes"`) || got == SetupForce {
		t.Errorf("GOFASTR_SETUP=yes: got %d, %v; want an error that names it", got, err)
	}
}

func TestInBrowser(t *testing.T) {
	for value, want := range map[string]bool{"": false, "browser": true, "cloudflare": false} {
		t.Setenv("GOFASTR_WASM_HOST", value)
		if got := InBrowser(); got != want {
			t.Errorf("GOFASTR_WASM_HOST=%q: got %v", value, got)
		}
	}
}

func TestSecretIsReturnedAsSet(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", " short ")
	if got := Secret(); got != " short " {
		t.Errorf("got %q", got)
	}
}
