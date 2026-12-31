package datadir

import "testing"

func TestOverrideIsWhatTheEnvironmentNames(t *testing.T) {
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", "")
	if got := Override(); got != "" {
		t.Fatalf("Override with the variable empty = %q", got)
	}
	dir := t.TempDir()
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", dir)
	if got := Override(); got != dir || Env != "GOFASTR_DESKTOP_DATA_DIR" {
		t.Fatalf("Override = %q through %s, want %q", got, Env, dir)
	}
}
