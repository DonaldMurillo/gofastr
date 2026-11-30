package retired

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/retired/names"
)

// fixtureEntries is what the table generator hands names.Keep for two
// breaking notes, plus the generic names a note can name that New must
// drop. names.Keep's own tests pin the keep rule; these pin that New
// reads only what it keeps.
func fixtureEntries() []names.Entry {
	button := &names.Note{Version: "v9.0.0", Change: "the ui-button class is gone"}
	form := &names.Note{Version: "v9.1.0", Change: "the ui-form family is renamed"}
	generic := &names.Note{Version: "v9.1.0", Change: "the kit stopped emitting two generic names"}
	return []names.Entry{
		{Kind: "class", Name: "ui-button", Note: button},
		{Kind: "attr", Name: "data-fui-signal", Note: button},
		{Kind: "attr", Name: "data-fui-toggle-", Note: button},
		{Kind: "class", Name: "ui-hero", Note: button},
		{Kind: "class", Name: "ui-form", Note: form},
		{Kind: "class", Name: "ui-button__icon", Note: form},
		{Kind: "class", Name: "ui-button--wide", Note: form},
		{Kind: "class", Name: "ui-button", Note: form}, // a later mention keeps the first note
		{Kind: "class", Name: "card", Note: generic},
		{Kind: "class", Name: "ui-form-old", Note: generic},
		{Kind: "attr", Name: "data-placeholder", Note: generic},
		{Kind: "attr", Name: "data-when-name", Note: generic},
		{Kind: "attr", Name: "data-hui-old", Note: generic},
		{Kind: "attr", Name: "DATA-FUI-SIGNAL", Note: generic}, // attribute names fold: a duplicate
	}
}

func fixtureSet(t *testing.T) *Set {
	t.Helper()
	return New(fixtureEntries())
}

// The first entry naming a name wins in the built set, for classes,
// exact attributes and attribute prefixes alike.
func TestNewKeepsFirstNote(t *testing.T) {
	set := fixtureSet(t)
	if note := set.matchClass("ui-button"); note == nil || note.Version != "v9.0.0" {
		t.Errorf("ui-button matched %+v, want the v9.0.0 note", note)
	}
	if note := set.matchAttr([]byte("data-fui-signal")); note == nil || note.Version != "v9.0.0" {
		t.Errorf("data-fui-signal matched %+v, want the v9.0.0 note", note)
	}
	if note := set.matchAttr([]byte("data-fui-toggle-open")); note == nil || note.Version != "v9.0.0" {
		t.Errorf("data-fui-toggle-open matched %+v, want the v9.0.0 note", note)
	}
}

// Only the kit's own namespaces reach the runtime set: an app may own a
// "card" class or a data-placeholder attribute, and the kit no longer
// emitting one says nothing about the app's markup. The source scan
// still reports them.
func TestSetKitNamespacesOnly(t *testing.T) {
	set := fixtureSet(t)
	for _, name := range []string{"card"} {
		if set.matchClass(name) != nil {
			t.Errorf("generic class %q reached the runtime set", name)
		}
	}
	if set.matchClass("ui-form-old") == nil {
		t.Error("kit class ui-form-old missing")
	}
	for _, name := range []string{"data-placeholder", "data-when-name"} {
		if set.matchAttr([]byte(name)) != nil {
			t.Errorf("generic attr %q reached the runtime set", name)
		}
	}
	if set.matchAttr([]byte("data-hui-old")) == nil {
		t.Error("kit attr data-hui-old missing")
	}
}

func TestSetClassMatching(t *testing.T) {
	set := fixtureSet(t)
	cases := []struct {
		token string
		want  string // note change line, "" for no match
	}{
		{"ui-button", "the ui-button class is gone"},
		{"ui-button--lg", "the ui-button class is gone"},
		{"ui-button__icon", "the ui-form family is renamed"},
		{"ui-button__icon--active", "the ui-form family is renamed"},
		{"ui-button__icon__dot", "the ui-form family is renamed"},
		{"ui-button--wide--active", "the ui-form family is renamed"},
		{"ui-button--wide__dot", "the ui-form family is renamed"},
		{"fui-button", ""},
		{"xui-button", ""},
		{"ui-buttonx", ""},
		{"ui-buttonxy", ""},
		{"button", ""},
		{"ui-form", "the ui-form family is renamed"},
	}
	for _, tc := range cases {
		note := set.matchClass(tc.token)
		if tc.want == "" {
			if note != nil {
				t.Errorf("class %q matched %q", tc.token, note.Change)
			}
			continue
		}
		if note == nil || note.Change != tc.want {
			t.Errorf("class %q matched %+v, want note %q", tc.token, note, tc.want)
		}
	}
}

func TestSetAttrMatching(t *testing.T) {
	set := fixtureSet(t)
	// Exact, case-insensitive (HTML attribute names fold).
	for _, a := range []string{"data-fui-signal", "DATA-FUI-SIGNAL", "Data-Fui-Signal"} {
		if set.matchAttr([]byte(a)) == nil {
			t.Errorf("attr %q did not match", a)
		}
	}
	// Prefix form: an entry ending in "-" matches extensions.
	for _, a := range []string{"data-fui-toggle-open", "data-fui-toggle-"} {
		if set.matchAttr([]byte(a)) == nil {
			t.Errorf("attr %q did not match the prefix entry", a)
		}
	}
	for _, a := range []string{"data-fui-signal-x", "data-fui-togglex", "data-fui-comp", "data-hui-signal"} {
		if set.matchAttr([]byte(a)) != nil {
			t.Errorf("attr %q matched but should not", a)
		}
	}
}

func TestSetCheck(t *testing.T) {
	set := fixtureSet(t)
	findings := set.Check([]byte(`<div class="fui-hero" data-fui-comp="ui-sidebar">
<span class='ui-button--lg x' DATA-FUI-SIGNAL>y</span>
<script>var a = '<b class="ui-button">'</script>`))
	want := []string{
		`retired markup: class "ui-button--lg" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
		`retired markup: attr "DATA-FUI-SIGNAL" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
	}
	if len(findings) != len(want) {
		t.Fatalf("findings %v, want %v", findings, want)
	}
	for i, f := range findings {
		if got := f.Message(); got != want[i] {
			t.Errorf("finding %d = %s, want %s", i, got, want[i])
		}
	}
}

func TestSetCheckFoldsOnlyASCIIAttributeCase(t *testing.T) {
	note := &names.Note{Version: "v9.0.0", Change: "the old stack marker is gone"}
	set := New([]names.Entry{{Kind: "attr", Name: "data-fui-toast-stack", Note: note}})
	for _, tc := range []struct {
		html string
		want string
	}{
		{`<i data-fui-toast-stacK>`, ""},
		{`<i data-fui-toast-stacK DATA-FUI-TOAST-STACK>`, "DATA-FUI-TOAST-STACK"},
	} {
		got := set.Check([]byte(tc.html))
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: got %v, want no findings", tc.html, got)
			}
		} else if len(got) != 1 || got[0].Name != tc.want {
			t.Errorf("%s: got %v, want only %s", tc.html, got, tc.want)
		}
	}
}

// The same retired spelling on many elements is one finding per
// response; a different BEM spelling is its own finding (it is its own
// rename).
func TestSetCheckDedupes(t *testing.T) {
	set := fixtureSet(t)
	findings := set.Check([]byte(`<i class="ui-button"></i><i class="ui-button"></i><i class="ui-button"></i><i class="ui-button--sm"></i>`))
	if len(findings) != 2 {
		t.Fatalf("want 2 deduped findings, got %v", findings)
	}
	if findings[0].Name != "ui-button" || findings[1].Name != "ui-button--sm" {
		t.Fatalf("findings = %v", findings)
	}
}

func TestSetCheckEmpty(t *testing.T) {
	var set Set
	if got := set.Check([]byte(`<div class="anything" data-fui-whatever>`)); got != nil {
		t.Fatalf("empty set found %v", got)
	}
}

func TestSetCheckNil(t *testing.T) {
	var set *Set
	if got := set.Check([]byte(`<div class="ui-button">`)); got != nil {
		t.Fatalf("nil set found %v", got)
	}
}

// Current builds the set from the generated table once and caches it:
// the load counter proves both the caching and the "only when scanned"
// contract.
func TestCurrentLoadsOnce(t *testing.T) {
	ResetForTest(t)
	if Loads() != 0 {
		t.Fatalf("loads = %d after reset", Loads())
	}
	first := Current()
	if first == nil {
		t.Fatal("Current() = nil")
	}
	if Loads() != 1 {
		t.Fatalf("loads = %d after first Current()", Loads())
	}
	Current()
	if Loads() != 1 {
		t.Fatalf("loads = %d after second Current()", Loads())
	}
}

// A reset taken while nothing is loaded must leave the next caller a
// real load, not an empty set: an empty set would turn every later
// harness check into a silent pass.
func TestResetRestoresColdLoad(t *testing.T) {
	ResetForTest(t)
	t.Run("inner", func(t *testing.T) { ResetForTest(t) })
	if !Current().nonEmpty {
		t.Fatal("Current() is empty after an inner reset ended")
	}
}

func TestNilSetMatchesNothing(t *testing.T) {
	var s *Set
	if got := s.Check([]byte("<div>")); len(got) != 0 {
		t.Fatalf("nil set matched %#v", got)
	}
}

func TestCheckResumesAfterBangCommentEnd(t *testing.T) {
	s := fixtureSet(t)
	got := s.Check([]byte(`<!-- comment --!><div class="ui-button">`))
	if len(got) != 1 || got[0].Name != "ui-button" {
		t.Fatalf("Findings = %#v, want ui-button", got)
	}
}

func TestCheckDeduplicatesAttributeNamesIgnoringCase(t *testing.T) {
	s := fixtureSet(t)
	got := s.Check([]byte(`<div DATA-FUI-SIGNAL><div data-fui-signal>`))
	if len(got) != 1 || got[0].Name != "DATA-FUI-SIGNAL" {
		t.Fatalf("Findings = %#v, want first spelling", got)
	}
}
