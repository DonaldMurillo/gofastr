package localentity

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/localdb"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func f64(v float64) *float64 { return &v }

// freshDB declares a database no other run has used, so the tests that
// declare inside their body stay re-runnable (-count=N).
var dbSeq atomic.Int64

func freshDB() *localdb.DB { return localdb.New(fmt.Sprintf("le-test-%d", dbSeq.Add(1))) }

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected a panic containing %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic = %v, want it to contain %q", r, want)
		}
	}()
	fn()
}

var (
	testDB  = localdb.New("localentity-test")
	members = Define(testDB, "members", []schema.Field{
		{Name: "nickname", Type: schema.String, Required: true, Max: f64(20)},
		{Name: "level", Type: schema.Int, Required: true, Min: f64(1), Max: f64(100)},
		{Name: "kind", Type: schema.Enum, Values: []string{"a", "b"}, Default: "a"},
		{Name: "shiny", Type: schema.Bool},
	}, Indexed("level"), MaxRecords(6), WithMessages(Messages{Full: "Team full"}))
)

func attr(t *testing.T, h render.HTML, name string) string {
	t.Helper()
	m := regexp.MustCompile(name + `="([^"]*)"`).FindStringSubmatch(string(h))
	if m == nil {
		t.Fatalf("no %s in %s", name, h)
	}
	return html.UnescapeString(m[1])
}

// Define declares the backing store itself: keyed by a minted id,
// created_at and updated_at indexed, plus every Indexed field.
func TestDefineDeclaresTheStore(t *testing.T) {
	var manifest map[string]struct {
		Stores map[string]struct {
			KeyPath string                     `json:"keyPath"`
			AutoKey bool                       `json:"autoKey"`
			Indexes map[string]json.RawMessage `json:"indexes"`
		} `json:"stores"`
	}
	if err := json.Unmarshal(localdb.ManifestJSON(), &manifest); err != nil {
		t.Fatal(err)
	}
	st := manifest["localentity-test"].Stores["members"]
	if st.KeyPath != "id" || !st.AutoKey {
		t.Fatalf("store = %+v, want keyed by an AutoKey id", st)
	}
	for _, ix := range []string{"by_created_at", "by_updated_at", "by_level"} {
		if _, ok := st.Indexes[ix]; !ok {
			t.Errorf("missing index %s in %v", ix, st.Indexes)
		}
	}
	if len(st.Indexes) != 3 {
		t.Errorf("indexes = %v, want exactly the built-ins and level", st.Indexes)
	}
}

// The form carrier hands the behaviour the declaration it validates
// against: types, bounds, choices, defaults, the cap and the words.
func TestFormCarriesTheSpec(t *testing.T) {
	h := members.Form("team-form", render.HTML("<form></form>"))
	if got := attr(t, h, "data-fui-local-form"); got != "localentity-test/members" {
		t.Fatalf("form target = %q", got)
	}
	if !strings.Contains(string(h), `id="team-form"`) || !strings.Contains(string(h), "<form></form>") {
		t.Fatalf("carrier lost its id or its form: %s", h)
	}
	var spec struct {
		Fields []struct {
			Name   string   `json:"name"`
			T      string   `json:"t"`
			Req    bool     `json:"req"`
			Min    *float64 `json:"min"`
			Max    *float64 `json:"max"`
			Values []string `json:"values"`
			Def    any      `json:"def"`
		} `json:"fields"`
		Max  int               `json:"max"`
		Msgs map[string]string `json:"msgs"`
	}
	if err := json.Unmarshal([]byte(attr(t, h, "data-fui-local-schema")), &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Fields) != 4 || spec.Max != 6 {
		t.Fatalf("spec = %+v", spec)
	}
	f := spec.Fields
	if f[0].Name != "nickname" || f[0].T != "string" || !f[0].Req || *f[0].Max != 20 {
		t.Errorf("nickname = %+v", f[0])
	}
	if f[1].T != "int" || *f[1].Min != 1 || *f[1].Max != 100 {
		t.Errorf("level = %+v", f[1])
	}
	if f[2].T != "enum" || strings.Join(f[2].Values, ",") != "a,b" || f[2].Def != "a" {
		t.Errorf("kind = %+v", f[2])
	}
	if f[3].T != "bool" {
		t.Errorf("shiny = %+v", f[3])
	}
	if len(spec.Msgs) != 1 || spec.Msgs["full"] != "Team full" {
		t.Errorf("messages = %v; want only the override (defaults are phrases)", spec.Msgs)
	}
}

// A Default reaches the spec as the browser stores a submitted value:
// a Timestamp default is RFC 3339 in UTC with the milliseconds
// toISOString() writes, so a record the default fills sorts with the
// ones the form saved.
func TestDefineNormalizesTimestampDefault(t *testing.T) {
	e := Define(freshDB(), "t", []schema.Field{
		{Name: "at", Type: schema.Timestamp, Default: "2024-05-01T16:30:45.123+02:00"},
		{Name: "early", Type: schema.Timestamp, Default: "0050-01-01T00:00:00Z"},
		{Name: "first", Type: schema.Timestamp, Default: "0000-01-01T01:00:00+01:00"},
		{Name: "last", Type: schema.Timestamp, Default: "9999-12-31T22:59:59.999999999-01:00"},
	})
	h := e.Form("f", render.HTML("<form></form>"))
	var spec struct {
		Fields []struct {
			Name string `json:"name"`
			Def  any    `json:"def"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(attr(t, h, "data-fui-local-schema")), &spec); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"at":    "2024-05-01T14:30:45.123Z",
		"early": "0050-01-01T00:00:00.000Z",
		"first": "0000-01-01T00:00:00.000Z",
		"last":  "9999-12-31T23:59:59.999Z",
	}
	if len(spec.Fields) != len(want) {
		t.Fatalf("got %d fields, want %d", len(spec.Fields), len(want))
	}
	for _, f := range spec.Fields {
		if got, _ := f.Def.(string); got != want[f.Name] {
			t.Errorf("%s default = %v, want %q", f.Name, f.Def, want[f.Name])
		}
	}
}

func TestDefineRefusesUnreadableTimestampDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, value string
	}{
		{"comma fraction", "2024-05-01T14:30:45,123Z"},
		{"single-digit hour", "2024-05-01T4:30:45Z"},
		{"offset hour overflow", "2024-05-01T14:30:45+24:00"},
		{"offset minute overflow", "2024-05-01T14:30:45+00:60"},
		{"UTC before year 0000", "0000-01-01T00:00:00+01:00"},
		{"UTC after year 9999", "9999-12-31T23:00:00-01:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustPanic(t, `field "at": default `+fmt.Sprintf("%q", tc.value), func() {
				Define(freshDB(), "t", []schema.Field{{Name: "at", Type: schema.Timestamp, Default: tc.value}})
			})
		})
	}
}

func TestDefineKeepsLargeFloatDefault(t *testing.T) {
	e := Define(freshDB(), "t", []schema.Field{
		{Name: "reading", Type: schema.Float, Default: 1e100},
	})
	h := e.Form("f", render.HTML("<form></form>"))
	var spec struct {
		Fields []struct {
			Default float64 `json:"def"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(attr(t, h, "data-fui-local-schema")), &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Fields) != 1 || spec.Fields[0].Default != 1e100 {
		t.Fatalf("fields = %+v, want a Float default of 1e100", spec.Fields)
	}
}

func TestListRowAndCount(t *testing.T) {
	l := members.List(ListConfig{OrderBy: "level", Desc: true, Limit: 6})
	row := l.Row(func(r Row) render.HTML {
		return render.HTML("<div>") + r.Text("nickname") + r.Text("created_at") +
			r.Delete(render.HTML("<button>x</button>")) + r.Edit("team-form", render.HTML("<button>e</button>")) + render.HTML("</div>")
	})
	h := l.Render(row, l.Empty(render.HTML("<p>none</p>")))
	for name, want := range map[string]string{
		"data-fui-local-list":  "localentity-test/members",
		"data-fui-local-order": "by_level",
		"data-fui-local-dir":   "prev",
		"data-fui-local-limit": "6",
		"data-cui-comp":        "local-entity",
	} {
		if got := attr(t, h, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, want := range []string{
		`<template data-fui-local-row="">`, `<template data-fui-local-empty="">`,
		`data-fui-local-text="nickname"`, `data-fui-local-text="created_at"`,
		`data-fui-local-delete=""`, `data-fui-local-edit="team-form"`,
	} {
		if !strings.Contains(string(h), want) {
			t.Errorf("list markup lacks %s:\n%s", want, h)
		}
	}
	if got := attr(t, members.Count(), "data-fui-local-count"); got != "localentity-test/members" {
		t.Errorf("count target = %q", got)
	}
	// The default order is creation, oldest first, everything.
	d := members.List(ListConfig{}).Render("", "")
	if attr(t, d, "data-fui-local-order") != "by_created_at" ||
		strings.Contains(string(d), "data-fui-local-dir") || strings.Contains(string(d), "data-fui-local-limit") {
		t.Errorf("default list = %s", d)
	}
}

// Every refusal is a startup panic naming what is wrong.
func TestRefusals(t *testing.T) {
	db := freshDB()
	str := []schema.Field{{Name: "name", Type: schema.String}}
	mustPanic(t, "needs a localdb.DB", func() { Define(nil, "x", str) })
	mustPanic(t, "at least one field", func() { Define(db, "x", nil) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: "Name", Type: schema.String}}) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: "__proto__", Type: schema.String}}) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: "_x", Type: schema.String}}) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: strings.Repeat("a", 62), Type: schema.String}}) })
	mustPanic(t, "built in", func() { Define(db, "x", []schema.Field{{Name: "created_at", Type: schema.String}}) })
	mustPanic(t, "declared twice", func() { Define(db, "x", append(str, str...)) })
	mustPanic(t, "cannot store", func() { Define(db, "x", []schema.Field{{Name: "owner", Type: schema.Relation}}) })
	mustPanic(t, "cannot store", func() { Define(db, "x", []schema.Field{{Name: "blob", Type: schema.JSON}}) })
	mustPanic(t, "lists no Values", func() { Define(db, "x", []schema.Field{{Name: "kind", Type: schema.Enum}}) })
	mustPanic(t, "unknown field", func() { Define(db, "x", str, Indexed("nope")) })
	mustPanic(t, "cannot be indexed", func() { Define(db, "x", []schema.Field{{Name: "on", Type: schema.Bool}}, Indexed("on")) })
	mustPanic(t, "must be Required", func() { Define(db, "x", []schema.Field{{Name: "level", Type: schema.Int}}, Indexed("level")) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: "constructor", Type: schema.String}}) })
	mustPanic(t, "snake_case", func() { Define(db, "x", []schema.Field{{Name: "prototype", Type: schema.String}}) })
	mustPanic(t, "must not be negative", func() { Define(db, "x", str, MaxRecords(-1)) })
	mustPanic(t, "JSON values", func() { Define(db, "y", []schema.Field{{Name: "name", Type: schema.String, Default: func() {}}}) })
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "level", Type: schema.Int, Default: true}})
	})
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "level", Type: schema.Int, Min: f64(1), Default: 0}})
	})
	mustPanic(t, "9007199254740993", func() {
		Define(db, "x", []schema.Field{{Name: "level", Type: schema.Int, Default: json.Number("9007199254740993")}})
	})
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "kind", Type: schema.Enum, Values: []string{"a", "b"}, Default: "c"}})
	})
	mustPanic(t, "outside Min and Max lengths", func() {
		Define(db, "x", []schema.Field{{Name: "kind", Type: schema.Enum, Values: []string{"abcd"}, Max: f64(3), Default: "abcd"}})
	})
	mustPanic(t, "does not match the field's Pattern", func() {
		Define(db, "x", []schema.Field{{Name: "kind", Type: schema.Enum, Values: []string{"b"}, Pattern: "^a$", Default: "b"}})
	})
	mustPanic(t, "required field cannot have an empty default", func() {
		Define(db, "x", []schema.Field{{Name: "name", Type: schema.String, Required: true, Default: ""}})
	})
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "name", Type: schema.String, Max: f64(3), Default: "abcd"}})
	})
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "at", Type: schema.Timestamp, Default: "yesterday"}})
	})
	mustPanic(t, "default", func() {
		Define(db, "x", []schema.Field{{Name: "due", Type: schema.Date, Default: "2024-02-31"}})
	})

	mustPanic(t, "needs an index", func() { members.List(ListConfig{OrderBy: "nickname"}) })
	mustPanic(t, "needs an index", func() { members.List(ListConfig{OrderBy: "missing"}) })
	mustPanic(t, "must not be negative", func() { members.List(ListConfig{Limit: -1}) })
	l := members.List(ListConfig{})
	mustPanic(t, "unknown field", func() { l.Row(func(r Row) render.HTML { return r.Text("missing") }) })
	mustPanic(t, "form carrier's id", func() { l.Row(func(r Row) render.HTML { return r.Edit("", "") }) })
}

// Indexed may name the built-ins (they are indexed anyway), and a
// Pattern must be one the browser reads the way Go does.
func TestIndexedBuiltinsAndPatterns(t *testing.T) {
	db := freshDB()
	Define(db, "a", []schema.Field{{Name: "name", Type: schema.String, Required: true}}, Indexed("updated_at", "created_at", "name"))
	Define(db, "b", []schema.Field{{Name: "code", Type: schema.String, Pattern: `^(?:[A-Z]{2}|\p{Lu}\d)$`}})
	for p, want := range map[string]string{
		`(?i)^[a-z]+$`:    "inline flags",
		`(?P<x>a)`:        "inline flags",
		`^a\z`:            `\z`,
		`\Aa`:             `\A`,
		`[[:alpha:]]`:     "POSIX",
		`\pL`:             "general category",
		`\x{41}`:          `\x`,
		`^\d{3}\-\d{4}$`:  `\-`,
		`^a\@b$`:          `\@`,
		`^\12$`:           `\1`,
		`^[^[:space:]]+$`: "POSIX",
		`^\p{Greek}+$`:    "general category",
		`a{`:              "quantifier",
		`a]`:              "lone",
		`[]a]`:            "opens a class",
		`a(`:              "does not compile",
	} {
		mustPanic(t, want, func() { Define(db, "p", []schema.Field{{Name: "code", Type: schema.String, Pattern: p}}) })
	}
}

// A Save clicked while the form module is still loading is held and
// replayed by the kernel, so the registration must declare the click.
func TestFormBehaviourRetainsSaveClicks(t *testing.T) {
	e, ok := registry.LookupBehavior("localentity-form")
	if !ok || len(e.Interactions) != 1 || e.Interactions[0].Event != "click" ||
		e.Interactions[0].Selector != `[data-fui-local-form] [type="submit"]` {
		t.Fatalf("localentity-form interactions = %+v", e)
	}
}

// #669 parked bug: the shared subset admitted \s, \S and a bare ., which
// Go and JavaScript read differently — JS u-mode \s is Unicode
// whitespace where Go's is ASCII [ \t\n\f\r], and . skips all four JS
// line terminators (\n \r \u2028 \u2029) but only \n in Go. They are
// refused; the class spelling that names its characters is accepted on
// both sides.
func TestCheckPatternRefusesJSGoAmbiguous(t *testing.T) {
	for _, p := range []string{
		`\s+`,           // JS: Unicode whitespace; Go: ASCII only
		`\S`,            // the complement of a different set
		`a.b`,           // . outside a class: different line-terminator sets
		`.*\s`,          // both in one pattern
		`[[:alpha:]]\s`, // a POSIX class beside \s (the class is its own refusal)
	} {
		if err := checkPattern(p); err == nil {
			t.Errorf("checkPattern(%q) accepted a pattern Go and JS read differently", p)
		}
	}
	for _, p := range []string{
		`[ \t\n\r\f\v]+`, // the explicit whitespace class, identical in both
		`a\.b`,           // an escaped literal dot
		`a[.b]`,          // a dot inside a class is a literal
		`\d{4}-\d{2}`,    // the rest of the subset stands
	} {
		if err := checkPattern(p); err != nil {
			t.Errorf("checkPattern(%q) = %v, want accepted", p, err)
		}
	}
}

// JavaScript's u mode compiles neither shape, so the browser refused every
// value of such a field.
func TestCheckPatternRefusesWhatOnlyGoCompiles(t *testing.T) {
	for _, p := range []string{
		`^[\w-.]+$`, `[\d-x]`, `[^\W-_]`, `[\p{L}-']`, `[a\w-\d]`,
		`^*a`, `a$?`, `\b+a`, `\B{2}a`,
	} {
		if err := checkPattern(p); err == nil {
			t.Errorf("checkPattern(%q) accepted a pattern JavaScript does not compile", p)
		}
	}
	for _, p := range []string{
		`^[\w.-]+$`, `[\w\-.]`, `[-\w]`, `[^-\d]`, `[a-z\d]`, `[\\-a]`, `\d-x`,
		`^a*$`, `\$?`, `(?:^)*a`, `[$^]*`, `[\d^]+`,
	} {
		if err := checkPattern(p); err != nil {
			t.Errorf("checkPattern(%q) = %v, want accepted", p, err)
		}
	}
}

func TestPatternQuantifierForms(t *testing.T) {
	for _, p := range []string{`a{2}`, `a{2,}`, `a{2,5}`} {
		if err := checkPattern(p); err != nil {
			t.Errorf("checkPattern(%q) = %v, want accepted", p, err)
		}
	}
	if checkPattern(`a{,5}`) == nil {
		t.Error("checkPattern accepted a { that is not a quantifier")
	}
}

var sweepFail = Define(testDB, "sweepfail", []schema.Field{{Name: "n", Type: schema.String}}, WithMessages(Messages{Failed: "Not saved"}))

func TestListCarriesFailedMessage(t *testing.T) {
	l := sweepFail.List(ListConfig{})
	h := l.Render(l.Row(func(Row) render.HTML { return "<div></div>" }), l.Empty("<p></p>"))
	if got := attr(t, h, "data-fui-local-fail"); got != "Not saved" {
		t.Fatalf("fail attribute = %q, want the Failed message", got)
	}
}

func TestBehavioursAndCarrierStyle(t *testing.T) {
	form, _ := registry.LookupBehavior("localentity-form")
	if !slices.Equal(form.Requires, []string{"localdb", "formerrors"}) {
		t.Errorf("localentity-form requires %v, want [localdb formerrors]", form.Requires)
	}
	list, _ := registry.LookupBehavior("localentity")
	if !slices.Equal(list.Requires, []string{"localdb"}) {
		t.Errorf("localentity requires %v, want [localdb]", list.Requires)
	}
	if css := carrierStyle.Entry().StyleFn(style.Theme{}); !strings.Contains(css, "display:contents") {
		t.Errorf("carrier style %q does not lay the carriers out as absent", css)
	}
}

func BenchmarkLocalEntityCheckPattern(b *testing.B) {
	f := schema.Field{Name: "code", Type: schema.String, Pattern: `^[A-Z]{2,4}-[0-9]{4,8}$`, Default: "INV-202601"}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := checkPattern(f.Pattern); err != nil {
			b.Fatal(err)
		}
		if _, err := validDefault(f); err != nil {
			b.Fatal(err)
		}
	}
}
