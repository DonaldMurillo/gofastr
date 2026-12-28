package packcmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
)

// meridianWithEnv returns a copy of the meridian app with the gitignored .env
// the generator emits beside it. A fresh checkout doesn't have it; the seed
// password lives ONLY there, by design, so packing the committed tree
// cannot recover the app spec's secrets without it. A developer's own .env
// is copied as it is. The copy keeps the write out of the repo: a file
// created and removed in examples/meridian moves the listing every repo
// walker hashes, and Go's test cache re-ran them all.
//
//gofastr:test-reads examples/meridian/
func meridianWithEnv(t *testing.T, bp appspec.AppSpec) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "meridian")
	if err := os.CopyFS(dir, os.DirFS(clitest.MeridianDir())); err != nil {
		t.Fatalf("copy %s: %v", clitest.MeridianDir(), err)
	}
	path := filepath.Join(dir, ".env")
	if _, err := os.Stat(path); err == nil {
		return dir
	}
	if env := appgen.RenderAppSpecEnv(bp); env != "" {
		if err := os.WriteFile(path, []byte(env), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return dir
}

// TestPack_SerializerRoundTrip is the core invariant: serializing a parsed
// app spec and re-parsing it yields an identical App spec. It runs against
// EVERY committed example app spec, not a hand-picked one: the test used to
// run Meridian alone, and Meridian happens to be the one example that
// declares no middleware/plugins/helpers — the fixture guarding the inverse
// claim was the fixture least able to observe it failing (#318).
//
//gofastr:test-reads examples/*/gofastr.yml internal/testapps/*/gofastr.yml
func TestPack_SerializerRoundTrip(t *testing.T) {
	matches := clitest.ExampleAppSpecPaths(t)
	if len(matches) == 0 {
		t.Fatal("no example app specs found")
	}
	for _, path := range matches {
		path := path
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			a, err := appspec.DecodeAppSpecFile(path)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			yml, err := encodeAppSpecYAML(a)
			if err != nil {
				t.Fatalf("serialize: %v", err)
			}
			b, err := decodeAppSpecString(yml)
			if err != nil {
				t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, yml)
			}
			if !reflect.DeepEqual(a, b) {
				t.Errorf("round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), yml)
			}
		})
	}
}

// TestPack_StubDescriptionRoundTrips exercises stubsToAny's map form: a stub
// with a description serializes as {name, description} and must decode back
// equal. No committed example sets a stub description, so the example-driven
// round-trip above cannot see this path.
func TestPack_StubDescriptionRoundTrips(t *testing.T) {
	a := appspec.AppSpec{
		App:        appspec.AppSpecApp{Name: "probe"},
		Middleware: []appspec.AppSpecNamedStub{{Name: "logger", Description: "logs each request"}},
		Plugins:    []appspec.AppSpecNamedStub{{Name: "metrics", Description: "counts things"}},
		Helpers:    []appspec.AppSpecNamedStub{{Name: "slugify", Description: "makes slugs"}},
	}
	yml, err := encodeAppSpecYAML(a)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	b, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, yml)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("stub description round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), yml)
	}
}

// TestPack_SeedCountWeightsRoundTrips guards the #330 fix: seed count and
// weights are decoded into AppSpecSeedEntity (appspec.go decodeAppSpecSeed)
// and were then dropped by the serializer — the same decoded-but-never-emitted
// shape as #318. No committed example uses count/weights, which is exactly how
// the omission stayed invisible to the example round-trip.
func TestPack_SeedCountWeightsRoundTrips(t *testing.T) {
	yml := `seed:
  - entity: ticket
    count: 7
    weights:
      status:
        open: 5
        closed: 1
    rows:
      - title: first
`
	a, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(a.Seed) != 1 || a.Seed[0].Count != 7 || a.Seed[0].Weights["status"]["open"] != 5 {
		t.Fatalf("fixture does not exercise the fix: %+v", a.Seed)
	}
	out, err := encodeAppSpecYAML(a)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	b, err := decodeAppSpecString(out)
	if err != nil {
		t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, out)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("seed count/weights round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), out)
	}
}

// TestPack_EntityRenamesRoundTrip guards the other omission the construct
// guard caught: entities.<name>.renames is decoded into
// EntityDeclaration.Renames and was never emitted back.
func TestPack_EntityRenamesRoundTrip(t *testing.T) {
	yml := `entities:
  - name: posts
    fields:
      - name: title
        type: string
    renames:
      title: heading
`
	a, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(a.Entities) != 1 || a.Entities[0].Renames["title"] != "heading" {
		t.Fatalf("fixture does not exercise the fix: %+v", a.Entities)
	}
	out, err := encodeAppSpecYAML(a)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	b, err := decodeAppSpecString(out)
	if err != nil {
		t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, out)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("entity renames round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), out)
	}
}

// TestPack_QuotedValuesRoundTripExactBytes guards the #330 quoting fix:
// non-printable runes are escaped so they come back exactly, and printable
// multi-byte runes must NOT be escaped — mangling café to \u00e9 would
// round-trip but ship unreadable YAML. A byte that is not UTF-8 has no YAML
// spelling at all (YAML 1.2 reads "\xff" as U+00FF, which core/yaml now
// does), so the serializer refuses it rather than write a value that
// decodes as another string; see TestPack_InvalidUTF8ValueRefused.
func TestPack_QuotedValuesRoundTripExactBytes(t *testing.T) {
	values := []string{
		"x\x01y'",             // non-printable control rune
		"d\x7fe'",             // DEL
		"n\u00a0m'",           // NBSP: non-printable per unicode.IsPrint, needs \uNNNN
		"caf\u00e9'",          // printable multi-byte: must pass through literally
		"\u65e5\u672c\u8a9e'", // CJK: same
	}
	rows := make([]map[string]any, len(values))
	for i, v := range values {
		rows[i] = map[string]any{"note": v}
	}
	a := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: rows}}}
	yml, err := encodeAppSpecYAML(a)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	for _, lit := range []string{"café", "日本語"} {
		if !strings.Contains(yml, lit) {
			t.Errorf("serialized yaml escaped the printable multi-byte rune %q instead of emitting it literally:\n%s", lit, yml)
		}
	}
	b, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, yml)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("quoted-value round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), yml)
	}
}

// TestPackSerializerCoversEveryAppSpecField is the durable half of the
// #318 fix. topLevelOrder listed middleware/plugins/helpers all along while
// appSpecToMap silently dropped them; nothing compared the two lists. This
// derives the comparison from the struct itself, so it needs no hand-kept
// fixture: every field App spec can carry must make the serializer emit its
// top-level key, and the emitted key set must equal set(topLevelOrder)
// exactly. A key ordered but never emitted is the #318 regression; a key
// emitted but not ordered silently ships unsorted.
//
// Boundary, stated honestly: this guards struct→serializer→order agreement.
// It cannot see decodeAppSpec. A construct added to the decoder and the
// struct but not the serializer stays invisible here; that side is guarded
// by TestPack_SerializerRoundTrip, for every construct a committed example
// actually uses.
func TestPackSerializerCoversEveryAppSpecField(t *testing.T) {
	rt := reflect.TypeOf(appspec.AppSpec{})
	emitted := map[string]bool{}
	zero := appSpecToMap(appspec.AppSpec{})
	for i := range rt.NumField() {
		if !rt.Field(i).IsExported() {
			continue // render state (the file's phrase collector), never in the spec
		}
		bpv := reflect.New(rt).Elem()
		probeLeafValue(t, bpv.Field(i))
		keys := appSpecToMap(bpv.Interface().(appspec.AppSpec))
		assertFieldMovesOutput(t, rt.Field(i).Name, zero, keys, "appSpecToMap")
		for k := range keys {
			emitted[k] = true
		}
	}
	assertOrderMatchesEmitted(t, emitted, topLevelOrder, "topLevelOrder")
}

// The app section has the same failure mode one level down: decodeApp read
// description/base_url/public_openapi that appToMap never emitted. No
// committed example sets them, so the example round-trip cannot see this
// class either.
func TestPackSerializerCoversEveryAppField(t *testing.T) {
	rt := reflect.TypeOf(appspec.AppSpecApp{})
	emitted := map[string]bool{}
	zero := appToMap(appspec.AppSpecApp{})
	for i := range rt.NumField() {
		appv := reflect.New(rt).Elem()
		probeLeafValue(t, appv.Field(i))
		keys := appToMap(appv.Interface().(appspec.AppSpecApp))
		assertFieldMovesOutput(t, rt.Field(i).Name, zero, keys, "appToMap")
		for k := range keys {
			emitted[k] = true
		}
	}
	assertOrderMatchesEmitted(t, emitted, appOrder, "appOrder")
}

// TestPackSerializerCoversEveryConstructField extends the two guards above
// one level down: into the structs inside each slice-of-struct construct,
// and (since the pointer/nested-struct extension) into the structs nested
// inside those. The top-level guards prove a construct KEY appears when the
// App spec field is set; they cannot see fields dropped inside the element,
// because the key's mere presence already differs from the zero output. That
// is the seed.Count/Weights shape exactly (#330): decoded into
// AppSpecSeedEntity, dropped by appSpecToMap, invisible to every guard
// above and to every committed example. Each construct field must move the
// serializer output — slice elements probed alone, nested structs probed
// leave-one-out — and the keys emitted must match the construct's order
// list where one exists. Before the extension, deleting any single
// emission line inside scope, pagination, auth, or pwa left this guard
// green (pwa is only PARTLY closed even now — see KNOWN FRONTIER below):
// the constructs' parent keys moved the output, the fields inside
// them were never probed, and only a committed example using the field
// (SerializerRoundTrip) stood in the way — coverage by accident.
func TestPackSerializerCoversEveryConstructField(t *testing.T) {
	for _, spec := range constructSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			zbp, zeroElem := spec.build()
			// base is what every field probe is compared against. Slice
			// constructs probe one field alone and compare against the
			// zero element's output — the empty construct container is
			// already present on both sides, so only the probed field's
			// emission can differ. Nested structs cannot work that way:
			// their container only emits when a gate sibling is set (pwa
			// needs Enabled, screen access needs Auth or Role, auth needs
			// any of four fields), so probing jwt_secret alone never opens
			// the container and the guard would fail a healthy serializer.
			// Nested specs invert the probe: every leaf set — container
			// guaranteed open — then exactly one field zeroed per probe.
			// The zeroed field's absence must be visible in the output; a
			// dropped emission line makes the probe identical to base,
			// which is the red.
			base := appSpecToMap(*zbp)
			if spec.leaveOneOut {
				probeLeafValue(t, zeroElem)
				base = appSpecToMap(*zbp)
			}
			emitted := map[string]bool{}
			rt := zeroElem.Type()
			for i := range rt.NumField() {
				bp, elem := spec.build()
				if spec.leaveOneOut {
					probeLeafValue(t, elem)
					elem.Field(i).Set(reflect.Zero(rt.Field(i).Type))
				} else {
					probeLeafValue(t, elem.Field(i))
				}
				out := appSpecToMap(*bp)
				field := spec.name + "." + rt.Field(i).Name
				if reason, ok := constructOmissions[field]; ok {
					// The exemption must be total: the probed field may not
					// leak into the output either.
					if !reflect.DeepEqual(base, out) {
						t.Errorf("%s is exempted (%s) but probing it changes the output: an exempted field must be dropped completely", field, reason)
					}
					continue
				}
				assertFieldMovesOutput(t, field, base, out, "appSpecToMap")
				if !spec.leaveOneOut {
					if m := spec.at(out); m != nil {
						for k := range m {
							emitted[k] = true
						}
					}
				}
			}
			if spec.leaveOneOut {
				if m := spec.at(base); m != nil {
					for k := range m {
						emitted[k] = true
					}
				}
			}
			switch {
			case spec.order == nil:
				if got := orderFor(spec.key); got != nil {
					t.Errorf("orderFor(%q) = %v but the %s spec carries no order list; pass it so emitted keys are checked against it", spec.key, got, spec.name)
				}
			case spec.orderSubset:
				// accessOrder spans two constructs (screen access emits
				// auth/role, entity access emits read/create/update/delete),
				// so set equality cannot hold per construct. The inverse
				// direction — every listed key emitted by SOME construct —
				// is pinned by the per-field probes above: each list key
				// maps to a struct field, and a field that stops emitting
				// fails its own leave-one-out probe.
				ordered := map[string]bool{}
				for _, k := range spec.order {
					ordered[k] = true
				}
				for k := range emitted {
					if !ordered[k] {
						t.Errorf("%s does not order %q, which the serializer emits; keys outside the order ship unsorted", spec.orderName, k)
					}
				}
			default:
				assertOrderMatchesEmitted(t, emitted, spec.order, spec.orderName)
			}
		})
	}
}

// KNOWN FRONTIER — what this guard still cannot see.
//
// The extension above reaches slice elements and ONE level of nested struct.
// It does not reach structs nested inside a block's props. Every field of
// three of those is invisible: the props map itself (p.*), a props source
// (src.*), and a pricing plan (plan.*) — plus pwa.enabled. Measured by
// deleting each emission line in pack.go and running the pack surface:
// 22 of the 137 distinct emission lines can be removed with everything
// green.
//
// Why pwa.enabled specifically survives: pwa's container gate is
// `if a.PWA.Enabled` — the SAME field — so zeroing it makes the whole
// container vanish and the probe passes on the container's absence, never
// observing that the `enabled` key went missing. pwa also has no order
// list (orderFor("pwa") returning nil is a pinned contract), so there is
// no key-set check to catch it either. To close it: for leaveOneOut specs,
// also assert each non-exempt field's key appears in at(base).
//
// The class is what matters, not the names. An enumerated list rots, and
// this one already did: it first shipped naming ten fields, which was a
// SAMPLE of three per container mistaken for the set. Re-derive rather than
// trust — delete emission lines one at a time and run
// `go test ./cmd/gofastr/ -run 'TestPackSerializerCoversEvery|TestPack_SerializerRoundTrip'`.
//
// None of the 22 is a live bug: every key is emitted correctly today. What
// is missing is anything that would notice if one stopped — the #318 shape,
// two levels below where #330 reached and one below where this pass reaches.
//

// constructOmissions names construct fields that deliberately do NOT reach
// the serializer output, with the reason. An omission listed here is part
// of the contract; an omission not listed here fails the guard above.
var constructOmissions = map[string]string{
	"entities.Endpoints": "derived runtime wiring, not an authoring key: the decoder splits entity-level endpoints into decl.Endpoints (Method/Path/Name/Description, MCP hard-false, handler dropped) and a top-level App spec.Endpoints stub carrying the full authoring form (entity, handler, mcp). Emitting decl.Endpoints back under the entity would duplicate every endpoint on re-parse.",
	"indices.Expression": "decodeIndices accepts only name, columns and unique. encodeAppSpecYAML rejects non-empty expressions before building the map (TestPackRefusesExpressionIndex).",
	"seed.Authored":      "generator-set, not an authoring key: ExpandAppSpecSeed records where the authored rows end so stubs.go can carry the recipe beside the rows and pack can split them again. The packed spec writes the recipe (count/weights) plus the authored rows only; authoring `authored:` in YAML is refused by the seed decoder's key allow-list.",
}

// constructSpec: how to build a App spec holding one zero element of a
// construct, and where that element's emitted map lands in appSpecToMap's
// output. at returns nil when the element emits a non-map (a bare stub
// scalar), so key collection skips it.
type constructSpec struct {
	name      string
	order     []string
	orderName string
	// key is the construct's emitted YAML container key. Consumed only when
	// order is nil, to pin that the writer really has no order list for it
	// (freeze.OrderedKeys then sorts it alphabetically): a nil order is a
	// checked contract, not a forgotten field. If orderFor learns the key,
	// the spec must grow the list.
	key string
	// leaveOneOut marks a spec whose element is a nested struct reached
	// through a parent (App.Auth, Screen.Access, Entity.Scope, …) rather
	// than a slice element. These probe leave-one-out instead of
	// probe-alone; see the test body for why probe-alone false-reds here.
	leaveOneOut bool
	// orderSubset marks an order list shared by several constructs
	// (accessOrder spans screen access and entity access): assert only that
	// every emitted key is ordered, not set equality.
	orderSubset bool
	build       func() (*appspec.AppSpec, reflect.Value)
	at          func(map[string]any) map[string]any
}

// nestedSpec builds a constructSpec whose zero element is planted by plant
// (which returns a pointer to the planted element) anywhere inside a fresh
// spec: a field, relation or index of the first entity, a screen body
// block, a block's children or actions, a nav item's sub-items. The
// emitted map is dug at path extended with the element's index 0.
func nestedSpec[T any](name string, order []string, orderName string, plant func(bp *appspec.AppSpec) *T, path ...any) constructSpec {
	elemPath := append(path, 0) // path is this call's own slice; extend it once
	return constructSpec{
		name: name, order: order, orderName: orderName,
		build: func() (*appspec.AppSpec, reflect.Value) {
			bp := &appspec.AppSpec{}
			return bp, reflect.ValueOf(plant(bp)).Elem()
		},
		at: func(out map[string]any) map[string]any { return digEmitted(out, elemPath...) },
	}
}

// nestedStruct is nestedSpec's leaveOneOut sibling: the zero element is a
// nested struct planted by plant (a pointer to the planted struct) rather
// than a slice element — App.Auth, Screen.Access, Entity.Scope, … — so the
// emitted map is dug at path as-is, with no index to append. The remaining
// constructSpec fields (order, key, orderSubset, …) come from spec.
func nestedStruct[T any](spec constructSpec, plant func(bp *appspec.AppSpec) *T, path ...any) constructSpec {
	spec.leaveOneOut = true
	spec.build = func() (*appspec.AppSpec, reflect.Value) {
		bp := &appspec.AppSpec{}
		return bp, reflect.ValueOf(plant(bp)).Elem()
	}
	spec.at = func(out map[string]any) map[string]any { return digEmitted(out, path...) }
	return spec
}

func constructSpecs() []constructSpec {
	return []constructSpec{
		{
			name: "entities", order: entityOrder, orderName: "entityOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Entities: []framework.EntityDeclaration{{}}}
				return bp, reflect.ValueOf(&bp.Entities[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "entities", 0) },
		},
		nestedSpec("fields", fieldOrder, "fieldOrder", func(bp *appspec.AppSpec) *framework.FieldDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Fields: []framework.FieldDeclaration{{}}}}
			return &bp.Entities[0].Fields[0]
		}, "entities", 0, "fields"),
		nestedSpec("relations", relationOrder, "relationOrder", func(bp *appspec.AppSpec) *framework.Relation {
			bp.Entities = []framework.EntityDeclaration{{Relations: []framework.Relation{{}}}}
			return &bp.Entities[0].Relations[0]
		}, "entities", 0, "relations"),
		nestedSpec("indices", indexOrder, "indexOrder", func(bp *appspec.AppSpec) *framework.Index {
			bp.Entities = []framework.EntityDeclaration{{Indices: []framework.Index{{}}}}
			return &bp.Entities[0].Indices[0]
		}, "entities", 0, "indices"),
		{
			name: "screens", order: screenOrder, orderName: "screenOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Screens: []appspec.AppSpecScreen{{}}}
				return bp, reflect.ValueOf(&bp.Screens[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "screens", 0) },
		},
		nestedSpec("body", blockOrder, "blockOrder", func(bp *appspec.AppSpec) *appspec.AppSpecBlock {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{}}}}
			return &bp.Screens[0].Body[0]
		}, "screens", 0, "body"),
		nestedSpec("children", blockOrder, "blockOrder", func(bp *appspec.AppSpec) *appspec.AppSpecBlock {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{}}}}
			b := &bp.Screens[0].Body[0]
			b.Children = []appspec.AppSpecBlock{{}}
			return &b.Children[0]
		}, "screens", 0, "body", 0, "children"),
		nestedSpec("actions", actionOrder, "actionOrder", func(bp *appspec.AppSpec) *appspec.AppSpecAction {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{}}}}
			b := &bp.Screens[0].Body[0]
			b.Actions = []appspec.AppSpecAction{{}}
			return &b.Actions[0]
		}, "screens", 0, "body", 0, "actions"),
		{
			name: "nav", order: navOrder, orderName: "navOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Nav: []appspec.AppSpecNavItem{{}}}
				return bp, reflect.ValueOf(&bp.Nav[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "nav", 0) },
		},
		nestedSpec("items", navOrder, "navOrder", func(bp *appspec.AppSpec) *appspec.AppSpecNavItem {
			bp.Nav = []appspec.AppSpecNavItem{{Items: []appspec.AppSpecNavItem{{}}}}
			return &bp.Nav[0].Items[0]
		}, "nav", 0, "items"),
		{
			name: "seed", order: seedOrder, orderName: "seedOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{}}}
				return bp, reflect.ValueOf(&bp.Seed[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "seed", 0) },
		},
		{
			name: "endpoints", order: endpointOrder, orderName: "endpointOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Endpoints: []settings.Endpoint{{}}}
				return bp, reflect.ValueOf(&bp.Endpoints[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "endpoints", 0) },
		},
		{
			name: "stubs", order: stubOrder, orderName: "stubOrder",
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Middleware: []appspec.AppSpecNamedStub{{}}}
				return bp, reflect.ValueOf(&bp.Middleware[0]).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "middleware", 0) },
		},
		// ----- nested structs, probed leave-one-out (see constructSpec) -----
		nestedStruct(constructSpec{name: "auth", order: authOrder, orderName: "authOrder", key: "auth"}, func(bp *appspec.AppSpec) *appspec.AppSpecAuth {
			bp.App = appspec.AppSpecApp{Auth: appspec.AppSpecAuth{}}
			return &bp.App.Auth
		}, "app", "auth"),
		nestedStruct(constructSpec{name: "admin", order: adminOrder, orderName: "adminOrder", key: "admin"}, func(bp *appspec.AppSpec) *appspec.AppSpecAdmin {
			bp.App = appspec.AppSpecApp{Admin: appspec.AppSpecAdmin{}}
			return &bp.App.Admin
		}, "app", "admin"),
		// No order list exists for pwa: orderFor("pwa") is nil and the
		// writer sorts its keys alphabetically.
		nestedStruct(constructSpec{name: "pwa", key: "pwa"}, func(bp *appspec.AppSpec) *appspec.AppSpecPWA {
			bp.App = appspec.AppSpecApp{PWA: appspec.AppSpecPWA{}}
			return &bp.App.PWA
		}, "app", "pwa"),
		{
			// accessOrder is shared with exposure.access below: subset check.
			name: "access", order: accessOrder, orderName: "accessOrder", key: "access",
			leaveOneOut: true, orderSubset: true,
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Screens: []appspec.AppSpecScreen{{Access: appspec.AppSpecAccess{}}}}
				return bp, reflect.ValueOf(&bp.Screens[0].Access).Elem()
			},
			at: func(out map[string]any) map[string]any { return digEmitted(out, "screens", 0, "access") },
		},
		// orderFor("scope") is nil: sorted
		nestedStruct(constructSpec{name: "scope", key: "scope"}, func(bp *appspec.AppSpec) *framework.ScopeDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}}}
			return bp.Entities[0].Scope
		}, "entities", 0, "scope"),
		// orderFor("pagination") is nil: sorted
		nestedStruct(constructSpec{name: "pagination", key: "pagination"}, func(bp *appspec.AppSpec) *framework.PaginationDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Pagination: &framework.PaginationDeclaration{}}}
			return bp.Entities[0].Pagination
		}, "entities", 0, "pagination"),
		// orderFor("exposure") is nil: sorted
		nestedStruct(constructSpec{name: "exposure", key: "exposure"}, func(bp *appspec.AppSpec) *framework.ExposureDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Exposure: &framework.ExposureDeclaration{}}}
			return bp.Entities[0].Exposure
		}, "entities", 0, "exposure"),
		{
			name: "exposure.access", order: accessOrder, orderName: "accessOrder", key: "access",
			leaveOneOut: true, orderSubset: true,
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Entities: []framework.EntityDeclaration{{
					Exposure: &framework.ExposureDeclaration{Access: &framework.AccessDeclaration{}},
				}}}
				return bp, reflect.ValueOf(bp.Entities[0].Exposure.Access).Elem()
			},
			at: func(out map[string]any) map[string]any {
				return digEmitted(out, "entities", 0, "exposure", "access")
			},
		},
		{
			name: "read_scope", order: readScopeOrder, orderName: "readScopeOrder", key: "read_scope", leaveOneOut: true,
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Entities: []framework.EntityDeclaration{{
					Exposure: &framework.ExposureDeclaration{ReadScope: &framework.ReadScopeDeclaration{}},
				}}}
				return bp, reflect.ValueOf(bp.Entities[0].Exposure.ReadScope).Elem()
			},
			at: func(out map[string]any) map[string]any {
				return digEmitted(out, "entities", 0, "exposure", "read_scope")
			},
		},
		{
			name: "filter", order: predicateOrder, orderName: "predicateOrder", key: "filter", leaveOneOut: true,
			build: func() (*appspec.AppSpec, reflect.Value) {
				bp := &appspec.AppSpec{Entities: []framework.EntityDeclaration{{
					Exposure: &framework.ExposureDeclaration{
						ReadScope: &framework.ReadScopeDeclaration{Filter: []framework.RowPredicateDeclaration{{}}},
					},
				}}}
				return bp, reflect.ValueOf(&bp.Entities[0].Exposure.ReadScope.Filter[0]).Elem()
			},
			at: func(out map[string]any) map[string]any {
				return digEmitted(out, "entities", 0, "exposure", "read_scope", "filter", 0)
			},
		},
	}
}

// digEmitted follows a path of map keys (string) and list indices (int)
// into an appSpecToMap result and returns the map at the end, or nil when
// the path is absent or ends at a non-map (a bare stub scalar).
func digEmitted(v any, path ...any) map[string]any {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v, ok = m[p]
			if !ok {
				return nil
			}
		case int:
			l, ok := v.([]any)
			if !ok || p >= len(l) {
				return nil
			}
			v = l[p]
		}
	}
	m, _ := v.(map[string]any)
	return m
}

// assertFieldMovesOutput closes the hole the two set-agreement checks above
// leave open. They compare the serializer against the key order, so a construct
// BOTH are ignorant of cancels out and passes silently — which is the #318
// shape exactly: Middleware was decoded into the struct, never emitted, and no
// committed example carried it, so neither the order check nor the example
// round-trip could see it. The struct field is the ground truth, so populating
// any one field must change what the serializer writes.
//
// Comparing against the zero-value output rather than checking for a non-empty
// map is load-bearing: a zero AppSpecApp already emits api_prefix (the
// condition is != "api", which "" satisfies), so "emitted something" is true
// for every field and proves nothing. Watched both forms against a Widgets
// field that neither the serializer nor topLevelOrder knows about: the
// non-empty form passes, this one fails.
func assertFieldMovesOutput(t *testing.T, field string, zero, probed map[string]any, fn string) {
	t.Helper()
	if reflect.DeepEqual(zero, probed) {
		t.Errorf("%s writes the same output whether %s is set or not: the field decodes into the struct and serializes to nothing, and no key-order check can see that", fn, field)
	}
}

// probeLeafValue sets v to a non-zero value the serializers treat as
// "present". The exact value is irrelevant; emission is keyed on
// non-emptiness. Structs get every leaf set so Enabled-only emission
// conditions (auth, admin, pwa) fire regardless of field order.
func probeLeafValue(t *testing.T, v reflect.Value) {
	t.Helper()
	probeLeaf(t, v, 0)
}

// probeLeafDepthBound caps probeLeaf's recursion. Slice ELEMENTS are probed
// as well — a one-element slice holding a zero-valued element is exactly how
// seed.Count/Weights stayed invisible to the coverage guards — but
// AppSpecBlock.Children and AppSpecNavItem.Items contain themselves, so
// the walk needs a depth bound or it does not terminate.
const probeLeafDepthBound = 8

func probeLeaf(t *testing.T, v reflect.Value, depth int) {
	t.Helper()
	if !v.CanSet() {
		t.Fatalf("probe: field %s of %s cannot be set", v.String(), v.Type())
	}
	if depth > probeLeafDepthBound {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("probe")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		ev := reflect.New(v.Type().Elem()).Elem()
		probeLeaf(t, k, depth+1)
		probeLeaf(t, ev, depth+1)
		m.SetMapIndex(k, ev)
		v.Set(m)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		probeLeaf(t, v.Index(0), depth+1)
	case reflect.Ptr:
		// Recurse into the pointee, don't stop at allocating it: a zero
		// pointee only proves the nil-gated container opens, never that the
		// serializer sees the fields inside it. Pointees left zero are how
		// Scope/Exposure/Pagination fields stayed invisible to this walk.
		v.Set(reflect.New(v.Type().Elem()))
		probeLeaf(t, v.Elem(), depth+1)
	case reflect.Interface:
		// Only the empty interface accepts an arbitrary probe string. Named
		// interfaces (entity.Endpoint's http.Handler, mcp.ToolHandler) are
		// runtime wiring, never YAML; leave them nil rather than panic.
		if v.Type().NumMethod() == 0 {
			v.Set(reflect.ValueOf("probe"))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			probeLeaf(t, v.Field(i), depth+1)
		}
	}
}

func assertOrderMatchesEmitted(t *testing.T, emitted map[string]bool, order []string, name string) {
	t.Helper()
	ordered := map[string]bool{}
	for _, k := range order {
		ordered[k] = true
	}
	for k := range emitted {
		if !ordered[k] {
			t.Errorf("%s does not order %q, which the serializer emits; keys outside the order ship unsorted", name, k)
		}
	}
	for k := range ordered {
		if !emitted[k] {
			t.Errorf("%s lists %q but the serializer never emits it — the #318 regression (ordered, decoded, dropped)", name, k)
		}
	}
}

func TestPack_ReadSeedAndNav(t *testing.T) {
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	entityIndex := make(map[string]framework.EntityDeclaration, len(a.Entities))
	for _, d := range a.Entities {
		entityIndex[d.Name] = d
	}
	seed, err := packReadSeed(clitest.MeridianDir(), entityIndex)
	if err != nil {
		t.Fatalf("packReadSeed: %v", err)
	}
	if !reflect.DeepEqual(a.Seed, seed) {
		t.Errorf("seed mismatch:\n%s", clitest.FirstAppSpecDiff(a.Seed, seed))
	}
	nav, err := packReadNav(clitest.MeridianDir())
	if err != nil {
		t.Fatalf("packReadNav: %v", err)
	}
	if !reflect.DeepEqual(a.Nav, nav) {
		t.Errorf("nav mismatch:\n%s", clitest.FirstAppSpecDiff(a.Nav, nav))
	}
}

func TestPack_ReadScreens(t *testing.T) {
	a, _ := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	got, err := packReadScreens(clitest.MeridianDir())
	if err != nil {
		t.Fatalf("packReadScreens: %v", err)
	}
	if !reflect.DeepEqual(a.Screens, got) {
		t.Errorf("screens mismatch:\n%s", clitest.FirstAppSpecDiff(a.Screens, got))
	}
}

// TestPack_MeridianRoundTrip is the acceptance gate: packing the generated
// Meridian app reconstructs its authored spec plus the description customized
// in main.go. As features are added, this catches generator/pack divergence.
func TestPack_MeridianRoundTrip(t *testing.T) {
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	if err != nil {
		t.Fatalf("parse meridian.yml: %v", err)
	}
	a.App.Description = "Meridian is the revenue console for modern SaaS: customers, subscriptions, invoices, and live MRR in one calm place."
	dir := meridianWithEnv(t, a)
	b, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	a.App.Admin.Path, a.App.Admin.Role = "", ""
	if !reflect.DeepEqual(a, b) {
		t.Errorf("round-trip mismatch:\n%s", clitest.FirstAppSpecDiff(a, b))
	}
}

// TestPackSelfReferentialHelperNoHang verifies the hop-depth bound in
// reverseEntityResource: a self-referential or mutually-recursive zero-arg
// helper must break the walk, not loop forever.
func TestPackSelfReferentialHelperNoHang(t *testing.T) {
	src := `package screens
func a() interface{} { return a() }
func b() interface{} { return c() }
func c() interface{} { return b() }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "screens.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	helpers := packHelperReturns(f)

	// Construct a().List(ctx): the call shape reverseEntityResource walks.
	selfRef := &ast.CallExpr{
		Fun: &ast.SelectorExpr{
			X:   &ast.CallExpr{Fun: &ast.Ident{Name: "a"}},
			Sel: &ast.Ident{Name: "List"},
		},
		Args: []ast.Expr{&ast.Ident{Name: "ctx"}},
	}
	// Mutually recursive: b() → c() → b() → …
	mutual := &ast.CallExpr{
		Fun: &ast.SelectorExpr{
			X:   &ast.CallExpr{Fun: &ast.Ident{Name: "b"}},
			Sel: &ast.Ident{Name: "List"},
		},
		Args: []ast.Expr{&ast.Ident{Name: "ctx"}},
	}

	for name, call := range map[string]*ast.CallExpr{"self-ref": selfRef, "mutual": mutual} {
		done := make(chan struct{})
		go func(call *ast.CallExpr) {
			defer close(done)
			if _, ok := reverseBlock(call, helpers); ok {
				t.Errorf("%s: expected not-reversible", name)
			}
		}(call)
		select {
		case <-done:
			// returned: bound works
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: reverseBlock hung (hop-depth bound missing)", name)
		}
	}
}

// materializeAppSpec renders bp to a temp dir and returns the dir: the
// on-disk shape gofastr pack reads back.
func materializeAppSpec(t *testing.T, bp appspec.AppSpec) string {
	t.Helper()
	files, err := appgen.RenderAppSpecCode(bp)
	if err == nil {
		files, err = appgen.StampGeneratedFiles("app", files)
	}
	if err != nil {
		t.Fatalf("render app spec: %v", err)
	}
	dir := t.TempDir()
	for _, f := range files {
		p := filepath.Join(dir, f.Name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestPack_TimestampsEntityRoundTrips guards that an entity declared with
// timestamps: true survives generate→pack. The generator emits the config as
// EntityConfig{...}.WithTimestamps(true), so pack must see through the method
// wrapper to recover the fields. Otherwise the whole entity config is lost.
func TestPack_TimestampsEntityRoundTrips(t *testing.T) {
	ts := true
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "TS", Module: "example.com/ts", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{
			Name:       "posts",
			Timestamps: &ts,
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string", Required: true},
			},
		}},
	}
	dir := materializeAppSpec(t, bp)
	got, err := appgen.PackReadEntities(dir)
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("recovered %d entities, want 1", len(got))
	}
	if got[0].Timestamps == nil || !*got[0].Timestamps {
		t.Errorf("timestamps lost: %+v", got[0].Timestamps)
	}
	if len(got[0].Fields) != 1 || got[0].Fields[0].Name != "title" {
		t.Fatalf("fields lost through the WithTimestamps wrapper: %+v", got[0].Fields)
	}
}

func TestPack_GroupedEntityConfigsRoundTrip(t *testing.T) {
	crud := false
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Grouped", Module: "example.com/grouped", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{
			Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
			Scope:      &framework.ScopeDeclaration{OwnerField: "user_id", SoftDelete: true},
			Pagination: &framework.PaginationDeclaration{CursorFields: []string{"created_at", "id"}, MaxListLimit: 50},
			Exposure:   &framework.ExposureDeclaration{CRUD: &crud, MCP: true, Access: &framework.AccessDeclaration{Read: "notes:read"}},
		}},
	}
	dir := materializeAppSpec(t, bp)
	got, err := appgen.PackReadEntities(dir)
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	if len(got) != 1 || got[0].Scope == nil || got[0].Pagination == nil || got[0].Exposure == nil {
		t.Fatalf("grouped configs lost: %#v", got)
	}
	if got[0].Scope.OwnerField != "user_id" || !got[0].Scope.SoftDelete || got[0].Pagination.MaxListLimit != 50 {
		t.Fatalf("grouped values changed: %#v", got[0])
	}
	if got[0].Exposure.CRUD == nil || *got[0].Exposure.CRUD || !got[0].Exposure.MCP || got[0].Exposure.Access.Read != "notes:read" {
		t.Fatalf("grouped exposure changed: %#v", got[0].Exposure)
	}
	m := entityToMap(got[0])
	if _, ok := m["scope"]; !ok {
		t.Fatalf("packed YAML map flattened scope: %#v", m)
	}
	if _, ok := m["pagination"]; !ok {
		t.Fatalf("packed YAML map flattened pagination: %#v", m)
	}
	if _, ok := m["exposure"]; !ok {
		t.Fatalf("packed YAML map flattened exposure: %#v", m)
	}
	for _, flat := range []string{
		"soft_delete", "multi_tenant", "tenant_field", "owner_field",
		"cross_owner_read", "cursor_field", "cursor_fields", "max_list_limit",
		"crud", "mcp", "public", "reader", "access",
	} {
		if _, ok := m[flat]; ok {
			t.Errorf("packed YAML map contains removed flat key %q: %#v", flat, m)
		}
	}
}

// TestPack_PublicEntityRoundTrips guards that a public entity survives
// generate and pack without moving exposure.public back to a flat key.
func TestPack_PublicEntityRoundTrips(t *testing.T) {
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Pub", Module: "example.com/pub", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "posts", Exposure: &framework.ExposureDeclaration{Public: true}, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}}},
	}
	dir := materializeAppSpec(t, bp)
	got, err := appgen.PackReadEntities(dir)
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("recovered %d entities, want 1", len(got))
	}
	if !got[0].Exposure.Public {
		t.Errorf("public flag lost on read-back: Public=%v", got[0].Exposure.Public)
	}
	m := entityToMap(got[0])
	exposure, ok := m["exposure"].(map[string]any)
	if !ok || exposure["public"] != true {
		t.Errorf("entityToMap exposure = %#v, want public: true", m["exposure"])
	}
	if _, ok := m["public"]; ok {
		t.Errorf("entityToMap emitted removed flat public key: %#v", m)
	}
}

// TestPack_StrictInputRoundTrips guards that strict_input survives YAML decode,
// code generation, AST read-back, and pack serialization.
func TestPack_StrictInputRoundTrips(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Strict", Module: "example.com/strict", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{
			Name:        "posts",
			StrictInput: true,
			Fields:      []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
		}},
	}
	dir := materializeAppSpec(t, bp)
	got, err := appgen.PackReadEntities(dir)
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	if len(got) != 1 || !got[0].StrictInput {
		t.Fatalf("strict_input lost on read-back: %#v", got)
	}
	m := entityToMap(got[0])
	if m["strict_input"] != true {
		t.Errorf("entityToMap strict_input = %#v, want true", m["strict_input"])
	}
}

// TestPack_ReaderEntityRoundTrips guards that a CRUD-off entity's
// exposure.reader survives generate and pack, so packing never closes an
// entity the app opened to a crud.Reader.
func TestPack_ReaderEntityRoundTrips(t *testing.T) {
	off := false
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Rdr", Module: "example.com/rdr", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{}, Name: "ledger", Exposure: &framework.ExposureDeclaration{CRUD: &off, Reader: true}, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}}},
	}
	got, err := appgen.PackReadEntities(materializeAppSpec(t, bp))
	if err != nil || len(got) != 1 {
		t.Fatalf("packReadEntities = %d entities, %v", len(got), err)
	}
	if x := got[0].Exposure; x == nil || !x.Reader || x.CRUD == nil || *x.CRUD {
		t.Errorf("reader flag or crud: false lost on read-back: %#v", got[0].Exposure)
	}
	m := entityToMap(got[0])
	if _, ok := m["reader"]; ok {
		t.Errorf("entityToMap emitted a flat reader key: %#v", m)
	}
	exposure, ok := m["exposure"].(map[string]any)
	if !ok || exposure["reader"] != true || exposure["crud"] != false {
		t.Errorf("entityToMap exposure = %#v, want crud: false and reader: true", exposure)
	}
}

// TestPack_ScreenlessAppRoundTrips guards that packing a valid generated app
// with entities but no screens does not error on a missing screens.go.
func TestPack_ScreenlessAppRoundTrips(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "NoScreens", Module: "example.com/noscreens", DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: []framework.EntityDeclaration{{
			Name:   "posts",
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
		}},
	}
	dir := materializeAppSpec(t, bp)
	packed, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec on a screenless app errored: %v", err)
	}
	if len(packed.Screens) != 0 {
		t.Errorf("recovered %d screens, want 0", len(packed.Screens))
	}
	if len(packed.Entities) != 1 {
		t.Errorf("recovered %d entities, want 1", len(packed.Entities))
	}
}

// packReadNav reads sidebarConfig's AST, so it depends on the SHAPE the
// generator emits. When the sidebar started resolving its auth control per
// request, that builder changed from a single `return ui.SidebarConfig{…}` to
// `cfg := ui.SidebarConfig{…}` … `return cfg`, and the reader, which asserted
// the returned expression was a composite literal, began reporting no nav at
// all. It reported it silently: "no nav" and "nav could not be read" are the
// same answer.
//
// Meridian is hand-maintained, so its own round-trip test only caught this
// once meridian was edited to match. This drives the GENERATOR's output
// directly, which is the shape every app spec actually ships.
func TestPackReadsNavFromAGeneratedAuthApp(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{
			Name: "Navy", Module: "example.com/navy",
			DBDriver: "sqlite", DBURL: "file:navy.db",
			// Auth on is what makes the generator emit the per-request
			// builder, the shape that broke the reader.
			Auth: appspec.AppSpecAuth{Enabled: true},
		},
		Entities: []framework.EntityDeclaration{{
			Name:   "notes",
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		}},
		Nav: []appspec.AppSpecNavItem{
			{Label: "Notes", Href: "/notes"},
			{Label: "Admin Console", Href: "/admin", Role: "admin"},
		},
	}
	dir := materializeAppSpec(t, bp)

	nav, err := packReadNav(dir)
	if err != nil {
		t.Fatalf("packReadNav: %v", err)
	}
	if len(nav) != len(bp.Nav) {
		t.Fatalf("packReadNav returned %d items, want %d — the reader lost the generator's sidebar shape:\n%#v", len(nav), len(bp.Nav), nav)
	}
	for i, want := range bp.Nav {
		if nav[i].Label != want.Label || nav[i].Href != want.Href || nav[i].Role != want.Role {
			t.Errorf("nav[%d] = %+v, want %+v", i, nav[i], want)
		}
	}
}

// TestPack_RoundTripsAuthNextThroughHtmlInput pins the auth form's
// hidden next input end to end: the generator emits it as
// html.Input(html.InputConfig{Type: "hidden", Name: "next", …}) — not
// a hand-rolled <input> string through render.Raw — and pack reads the
// expression back. It is the only shape pack reads; examples/meridian
// (the hand-maintained auth screens) emits the same expression.
func TestPack_RoundTripsAuthNextThroughHtmlInput(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Authy", Module: "example.com/authy", DBDriver: "sqlite", DBURL: "file:authy.db"},
		Entities: []framework.EntityDeclaration{{
			Name:   "notes",
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		}},
		Screens: []appspec.AppSpecScreen{
			{Name: "login", Route: "/login", Body: []appspec.AppSpecBlock{
				{Kind: "login_form", Props: map[string]any{"action": "/auth/login", "next": "/app", "register_href": "/signup"}},
			}},
			{Name: "signup", Route: "/signup", Body: []appspec.AppSpecBlock{
				{Kind: "signup_form", Props: map[string]any{"action": "/auth/register", "next": "/app", "login_href": "/login"}},
			}},
		},
	}
	dir := materializeAppSpec(t, bp)

	// Pin the emitted shape first: if the emitter drifts back to a raw
	// string, the parser's html.Input arm goes dead and this test is
	// the one that says so.
	screensSrc, err := os.ReadFile(filepath.Join(dir, "screen_login.go"))
	if err != nil {
		t.Fatalf("read generated login screen: %v", err)
	}
	if !strings.Contains(string(screensSrc), `html.Input(html.InputConfig{Type: "hidden", Name: "next", Value: handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), "/app")})`) {
		t.Fatalf("the hidden next input is not emitted through html.Input:\n%s", screensSrc)
	}
	if strings.Contains(string(screensSrc), "render.Raw(") {
		t.Fatalf("the auth form still carries raw markup:\n%s", screensSrc)
	}

	packed, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	var login, signup appspec.AppSpecBlock
	var haveLogin, haveSignup bool
	for _, screen := range packed.Screens {
		for _, b := range screen.Body {
			switch b.Kind {
			case "login_form":
				login, haveLogin = b, true
			case "signup_form":
				signup, haveSignup = b, true
			}
		}
	}
	if !haveLogin || !haveSignup {
		t.Fatalf("auth screens lost in round-trip: %#v", packed.Screens)
	}
	if got, _ := login.Props["next"].(string); got != "/app" {
		t.Errorf("login next = %q, want /app — the parser lost the configured fallback", got)
	}
	if got, _ := login.Props["register_href"].(string); got != "/signup" {
		t.Errorf("login register_href = %q, want /signup", got)
	}
	if got, _ := signup.Props["next"].(string); got != "/app" {
		t.Errorf("signup next = %q, want /app", got)
	}
	if got, _ := signup.Props["login_href"].(string); got != "/login" {
		t.Errorf("signup login_href = %q, want /login", got)
	}
}

func TestPackRefusesExpressionIndex(t *testing.T) {
	spec := appspec.AppSpec{Entities: []framework.EntityDeclaration{{
		Name: "customers",
		Indices: []framework.Index{
			{Name: "by_status", Columns: []string{"status"}},
			{Name: "lower_email", Expression: "lower(email)", Unique: true},
		},
	}}}
	out, err := encodeAppSpecYAML(spec)
	if err == nil || !strings.Contains(err.Error(), "customers") || !strings.Contains(err.Error(), "lower_email") || !strings.Contains(err.Error(), "Expression") {
		t.Fatalf("got %v, want an error naming the entity, index and Expression", err)
	}
	if out != "" {
		t.Fatalf("pack returned partial YAML: %s", out)
	}
}

// A value holding a byte that is not UTF-8 cannot be written as YAML: the
// "\xff" escape the serializer used to write decodes, per YAML 1.2, as
// U+00FF, so "a\xffb" came back as "aÿb" with no error. The serializer
// refuses it and names where it sits.
func TestPack_InvalidUTF8ValueRefused(t *testing.T) {
	a := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"note": "a\xffb'"}}}}}
	_, err := encodeAppSpecYAML(a)
	if err == nil || !strings.Contains(err.Error(), "not UTF-8") || !strings.Contains(err.Error(), "note") {
		t.Fatalf("encodeAppSpecYAML of an invalid UTF-8 value: %v, want a refusal naming the field", err)
	}
}

// print.Config carries a PathPrefix too. A main.go that wires it after the
// admin battery must still pack the admin path from admin.Config.
func TestPackAdminIgnoresPrintConfig(t *testing.T) {
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	dir := meridianWithEnv(t, a)
	mainGo := filepath.Join(dir, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	src = append(src, "\nvar printBattery = print.New(print.Config{PathPrefix: \"/print\"})\n"...)
	if err := os.WriteFile(mainGo, src, 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := packReadApp(dir)
	if err != nil {
		t.Fatalf("packReadApp: %v", err)
	}
	if !app.Admin.Enabled || app.Admin.Path != "" {
		t.Fatalf("admin = %+v, want enabled at the default path", app.Admin)
	}
}
