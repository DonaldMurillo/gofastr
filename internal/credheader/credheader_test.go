package credheader

import (
	"net/http"
	"slices"
	"testing"
)

func TestNamesAreTheCredentialCanon(t *testing.T) {
	want := []string{"Authorization", "X-API-Key", "X-Gofastr-Embed", "Cookie"}
	if got := Names(); !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v; a credential header added or dropped is a deliberate edit to this list", got, want)
	}
	Names()[0] = "changed"
	if Names()[0] != "Authorization" {
		t.Fatal("Names shares its slice with callers")
	}
	for _, name := range want {
		h := http.Header{}
		h.Add(name, "")
		if Carries(h) {
			t.Errorf("an empty %s counts as a credential", name)
		}
		h.Add(name, "v")
		if !Carries(h) {
			t.Errorf("a request with %s carries no credential", name)
		}
	}
	if Carries(http.Header{"X-Other": {"v"}}) {
		t.Error("a non-credential header counts as a credential")
	}
}

func TestStripAmbientKeepsOnlyTheEmbedGrant(t *testing.T) {
	h := http.Header{}
	for _, name := range Names() {
		h.Set(name, "v")
	}
	h.Set("Accept", "text/html")
	StripAmbient(h)
	for _, name := range Names() {
		if got := h.Get(name); (name == Embed) != (got != "") {
			t.Errorf("after StripAmbient %s = %q", name, got)
		}
	}
	if h.Get("Accept") == "" {
		t.Error("StripAmbient removed a header that carries no credential")
	}
}
