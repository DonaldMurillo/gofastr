package packcmd

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	_ "github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/packcmd/testdata/pluginreceivers"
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
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			a, err := appspec.DecodeAppSpecFile(path)
			mustNoErr(t, err, "parse "+path)
			assertYAMLRoundTrip(t, a)
		})
	}
}

// TestPack_StubDescriptionRoundTrips exercises stubsToAny's map form: a stub
// with a description serializes as {name, description} and must decode back
// equal. No committed example sets a stub description, so the example-driven
// round-trip above cannot see this path.
func TestPack_StubDescriptionRoundTrips(t *testing.T) {
	assertYAMLRoundTrip(t, appspec.AppSpec{
		App:        appspec.AppSpecApp{Name: "probe"},
		Middleware: []appspec.AppSpecNamedStub{{Name: "logger", Description: "logs each request"}},
		Plugins:    []appspec.AppSpecNamedStub{{Name: "metrics", Description: "counts things"}},
		Helpers:    []appspec.AppSpecNamedStub{{Name: "slugify", Description: "makes slugs"}},
	})
}

// TestPack_SeedCountWeightsRoundTrips guards the #330 fix: seed count and
// weights are decoded into AppSpecSeedEntity (appspec.go decodeAppSpecSeed)
// and were then dropped by the serializer — the same decoded-but-never-emitted
// shape as #318. No committed example uses count/weights, which is exactly how
// the omission stayed invisible to the example round-trip.
func TestPack_SeedCountWeightsRoundTrips(t *testing.T) {
	a := mustDecodeSpec(t, "seed:\n  - entity: ticket\n    count: 7\n    weights:\n      status:\n        open: 5\n        closed: 1\n    rows:\n      - title: first\n")
	if len(a.Seed) != 1 || a.Seed[0].Count != 7 || a.Seed[0].Weights["status"]["open"] != 5 {
		t.Fatalf("fixture does not exercise the fix: %+v", a.Seed)
	}
	assertYAMLRoundTrip(t, a)
}

// TestPack_EntityRenamesRoundTrip guards the other omission the construct
// guard caught: entities.<name>.renames is decoded into
// EntityDeclaration.Renames and was never emitted back.
func TestPack_EntityRenamesRoundTrip(t *testing.T) {
	a := mustDecodeSpec(t, "entities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n    renames:\n      title: heading\n")
	if len(a.Entities) != 1 || a.Entities[0].Renames["title"] != "heading" {
		t.Fatalf("fixture does not exercise the fix: %+v", a.Entities)
	}
	assertYAMLRoundTrip(t, a)
}

// TestPack_QuotedValuesRoundTripExactBytes guards the #330 quoting fix:
// non-printable runes are escaped so they come back exactly, and printable
// multi-byte runes must NOT be escaped — mangling café to \u00e9 would
// round-trip but ship unreadable YAML. A byte that is not UTF-8 has no YAML
// spelling at all (YAML 1.2 reads "\xff" as U+00FF, which core/yaml now
// does), so the serializer refuses it rather than write a value that
// decodes as another string; see TestPack_InvalidUTF8ValueRefused.
func TestPack_QuotedValuesRoundTripExactBytes(t *testing.T) {
	values := []string{"x\x01y'", "d\x7fe'", "n\u00a0m'", "caf\u00e9'", "\u65e5\u672c\u8a9e'"}
	rows := make([]map[string]any, len(values))
	for i, v := range values {
		rows[i] = map[string]any{"note": v}
	}
	yml := assertYAMLRoundTrip(t, appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: rows}}})
	assertContains(t, yml, "café", "日本語")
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
		t.Run(spec.name, func(t *testing.T) { checkConstructSpecCoverage(t, spec) })
	}
}

func checkConstructSpecCoverage(t *testing.T, spec constructSpec) {
	t.Helper()
	zbp, zeroElem := spec.build()
	if spec.leaveOneOut {
		probeLeafValue(t, zeroElem)
	}
	base := appSpecToMap(*zbp)
	emitted := map[string]bool{}
	rt := zeroElem.Type()
	for i := range rt.NumField() {
		checkConstructFieldProbe(t, spec, rt, i, base, emitted)
	}
	if spec.leaveOneOut {
		recordMapKeys(emitted, spec.at(base))
	}
	checkConstructOrder(t, spec, emitted)
}

func checkConstructFieldProbe(t *testing.T, spec constructSpec, rt reflect.Type, i int, base map[string]any, emitted map[string]bool) {
	t.Helper()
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
		if !reflect.DeepEqual(base, out) {
			t.Errorf("%s is exempted (%s) but probing it changes the output", field, reason)
		}
		return
	}
	assertFieldMovesOutput(t, field, base, out, "appSpecToMap")
	if !spec.leaveOneOut {
		recordMapKeys(emitted, spec.at(out))
	}
}

func recordMapKeys(dst map[string]bool, m map[string]any) {
	for k := range m {
		dst[k] = true
	}
}

func checkConstructOrder(t *testing.T, spec constructSpec, emitted map[string]bool) {
	t.Helper()
	if spec.order == nil {
		if got := orderFor(spec.key); got != nil {
			t.Errorf("orderFor(%q) = %v but %s spec carries no order list", spec.key, got, spec.name)
		}
		return
	}
	if !spec.orderSubset {
		assertOrderMatchesEmitted(t, emitted, spec.order, spec.orderName)
		return
	}
	ordered := map[string]bool{}
	for _, k := range spec.order {
		ordered[k] = true
	}
	for k := range emitted {
		if !ordered[k] {
			t.Errorf("%s does not order %q, which the serializer emits", spec.orderName, k)
		}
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
		nestedSpec("entities", entityOrder, "entityOrder", func(bp *appspec.AppSpec) *framework.EntityDeclaration {
			bp.Entities = []framework.EntityDeclaration{{}}
			return &bp.Entities[0]
		}, "entities"),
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
		nestedSpec("screens", screenOrder, "screenOrder", func(bp *appspec.AppSpec) *appspec.AppSpecScreen {
			bp.Screens = []appspec.AppSpecScreen{{}}
			return &bp.Screens[0]
		}, "screens"),
		nestedSpec("body", blockOrder, "blockOrder", func(bp *appspec.AppSpec) *appspec.AppSpecBlock {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{}}}}
			return &bp.Screens[0].Body[0]
		}, "screens", 0, "body"),
		nestedSpec("children", blockOrder, "blockOrder", func(bp *appspec.AppSpec) *appspec.AppSpecBlock {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{Children: []appspec.AppSpecBlock{{}}}}}}
			return &bp.Screens[0].Body[0].Children[0]
		}, "screens", 0, "body", 0, "children"),
		nestedSpec("actions", actionOrder, "actionOrder", func(bp *appspec.AppSpec) *appspec.AppSpecAction {
			bp.Screens = []appspec.AppSpecScreen{{Body: []appspec.AppSpecBlock{{Actions: []appspec.AppSpecAction{{}}}}}}
			return &bp.Screens[0].Body[0].Actions[0]
		}, "screens", 0, "body", 0, "actions"),
		nestedSpec("nav", navOrder, "navOrder", func(bp *appspec.AppSpec) *appspec.AppSpecNavItem {
			bp.Nav = []appspec.AppSpecNavItem{{}}
			return &bp.Nav[0]
		}, "nav"),
		nestedSpec("items", navOrder, "navOrder", func(bp *appspec.AppSpec) *appspec.AppSpecNavItem {
			bp.Nav = []appspec.AppSpecNavItem{{Items: []appspec.AppSpecNavItem{{}}}}
			return &bp.Nav[0].Items[0]
		}, "nav", 0, "items"),
		nestedSpec("seed", seedOrder, "seedOrder", func(bp *appspec.AppSpec) *appspec.AppSpecSeedEntity {
			bp.Seed = []appspec.AppSpecSeedEntity{{}}
			return &bp.Seed[0]
		}, "seed"),
		nestedSpec("endpoints", endpointOrder, "endpointOrder", func(bp *appspec.AppSpec) *settings.Endpoint {
			bp.Endpoints = []settings.Endpoint{{}}
			return &bp.Endpoints[0]
		}, "endpoints"),
		nestedSpec("stubs", stubOrder, "stubOrder", func(bp *appspec.AppSpec) *appspec.AppSpecNamedStub {
			bp.Middleware = []appspec.AppSpecNamedStub{{}}
			return &bp.Middleware[0]
		}, "middleware"),
		// ----- nested structs, probed leave-one-out (see constructSpec) -----
		nestedStruct(constructSpec{name: "auth", order: authOrder, orderName: "authOrder", key: "auth"}, func(bp *appspec.AppSpec) *appspec.AppSpecAuth {
			return &bp.App.Auth
		}, "app", "auth"),
		nestedStruct(constructSpec{name: "admin", order: adminOrder, orderName: "adminOrder", key: "admin"}, func(bp *appspec.AppSpec) *appspec.AppSpecAdmin {
			return &bp.App.Admin
		}, "app", "admin"),
		nestedStruct(constructSpec{name: "pwa", key: "pwa"}, func(bp *appspec.AppSpec) *appspec.AppSpecPWA {
			return &bp.App.PWA
		}, "app", "pwa"),
		nestedStruct(constructSpec{name: "access", order: accessOrder, orderName: "accessOrder", key: "access", orderSubset: true}, func(bp *appspec.AppSpec) *appspec.AppSpecAccess {
			bp.Screens = []appspec.AppSpecScreen{{}}
			return &bp.Screens[0].Access
		}, "screens", 0, "access"),
		nestedStruct(constructSpec{name: "scope", key: "scope"}, func(bp *appspec.AppSpec) *framework.ScopeDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Scope: &framework.ScopeDeclaration{}}}
			return bp.Entities[0].Scope
		}, "entities", 0, "scope"),
		nestedStruct(constructSpec{name: "pagination", key: "pagination"}, func(bp *appspec.AppSpec) *framework.PaginationDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Pagination: &framework.PaginationDeclaration{}}}
			return bp.Entities[0].Pagination
		}, "entities", 0, "pagination"),
		nestedStruct(constructSpec{name: "exposure", key: "exposure"}, func(bp *appspec.AppSpec) *framework.ExposureDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Exposure: &framework.ExposureDeclaration{}}}
			return bp.Entities[0].Exposure
		}, "entities", 0, "exposure"),
		nestedStruct(constructSpec{name: "exposure.access", order: accessOrder, orderName: "accessOrder", key: "access", orderSubset: true}, func(bp *appspec.AppSpec) *framework.AccessDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Exposure: &framework.ExposureDeclaration{Access: &framework.AccessDeclaration{}}}}
			return bp.Entities[0].Exposure.Access
		}, "entities", 0, "exposure", "access"),
		nestedStruct(constructSpec{name: "read_scope", order: readScopeOrder, orderName: "readScopeOrder", key: "read_scope"}, func(bp *appspec.AppSpec) *framework.ReadScopeDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Exposure: &framework.ExposureDeclaration{ReadScope: &framework.ReadScopeDeclaration{}}}}
			return bp.Entities[0].Exposure.ReadScope
		}, "entities", 0, "exposure", "read_scope"),
		nestedStruct(constructSpec{name: "filter", order: predicateOrder, orderName: "predicateOrder", key: "filter"}, func(bp *appspec.AppSpec) *framework.RowPredicateDeclaration {
			bp.Entities = []framework.EntityDeclaration{{Exposure: &framework.ExposureDeclaration{ReadScope: &framework.ReadScopeDeclaration{Filter: []framework.RowPredicateDeclaration{{}}}}}}
			return &bp.Entities[0].Exposure.ReadScope.Filter[0]
		}, "entities", 0, "exposure", "read_scope", "filter", 0),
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
	mustNoErr(t, err, "parse")
	entityIndex := make(map[string]framework.EntityDeclaration, len(a.Entities))
	for _, d := range a.Entities {
		entityIndex[d.Name] = d
	}
	seed, err := packReadSeed(clitest.MeridianDir(), entityIndex)
	mustNoErr(t, err, "packReadSeed")
	if !reflect.DeepEqual(a.Seed, seed) {
		t.Errorf("seed mismatch:\n%s", clitest.FirstAppSpecDiff(a.Seed, seed))
	}
	nav, err := packReadNav(clitest.MeridianDir())
	mustNoErr(t, err, "packReadNav")
	if !reflect.DeepEqual(a.Nav, nav) {
		t.Errorf("nav mismatch:\n%s", clitest.FirstAppSpecDiff(a.Nav, nav))
	}
}

func TestPack_ReadScreens(t *testing.T) {
	a, _ := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	got, err := packReadScreens(clitest.MeridianDir())
	mustNoErr(t, err, "packReadScreens")
	if !reflect.DeepEqual(a.Screens, got) {
		t.Errorf("screens mismatch:\n%s", clitest.FirstAppSpecDiff(a.Screens, got))
	}
}

// TestPack_MeridianRoundTrip is the acceptance gate: packing the generated
// Meridian app reconstructs its authored spec plus the description customized
// in main.go. As features are added, this catches generator/pack divergence.
func TestPack_MeridianRoundTrip(t *testing.T) {
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	mustNoErr(t, err, "parse meridian.yml")
	a.App.Description = "Meridian is the revenue console for modern SaaS: customers, subscriptions, invoices, and live MRR in one calm place."
	b := mustPackDir(t, meridianWithEnv(t, a))
	a.App.Admin.Path, a.App.Admin.Role = "", ""
	assertSpecEqual(t, b, a)
}

// TestPackSelfReferentialHelperNoHang verifies the hop-depth bound in
// reverseEntityResource: a self-referential or mutually-recursive zero-arg
// helper must break the walk, not loop forever.
func TestPackSelfReferentialHelperNoHang(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "screens.go", "package screens\nfunc a() interface{} { return a() }\nfunc b() interface{} { return c() }\nfunc c() interface{} { return b() }\n", 0)
	mustNoErr(t, err, "parse")
	helpers := packHelperReturns(f)
	for name, src := range map[string]string{"self-ref": "a().List(ctx)", "mutual": "b().List(ctx)"} {
		call := mustParseExpr(t, src).(*ast.CallExpr)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, ok := reverseBlock(call, helpers); ok {
				t.Errorf("%s: expected not-reversible", name)
			}
		}()
		select {
		case <-done:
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
	mustNoErr(t, err, "render app spec")
	dir := t.TempDir()
	for _, f := range files {
		mustWriteFile(t, filepath.Join(dir, f.Name), f.Content)
	}
	return dir
}

// TestPack_TimestampsEntityRoundTrips guards that an entity declared with
// timestamps: true survives generate→pack. The generator emits the config as
// EntityConfig{...}.WithTimestamps(true), so pack must see through the method
// wrapper to recover the fields. Otherwise the whole entity config is lost.
func TestPack_TimestampsEntityRoundTrips(t *testing.T) {
	ts := true
	got := mustPackEntities(t, entityPackApp("TS", framework.EntityDeclaration{
		Name: "posts", Timestamps: &ts,
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
	}))
	if len(got) != 1 || got[0].Timestamps == nil || !*got[0].Timestamps {
		t.Fatalf("timestamps lost: %#v", got)
	}
	if len(got[0].Fields) != 1 || got[0].Fields[0].Name != "title" {
		t.Fatalf("fields lost through the WithTimestamps wrapper: %+v", got[0].Fields)
	}
}

func TestPack_GroupedEntityConfigsRoundTrip(t *testing.T) {
	crud := false
	got := mustPackEntities(t, entityPackApp("Grouped", framework.EntityDeclaration{
		Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		Scope:      &framework.ScopeDeclaration{OwnerField: "user_id", SoftDelete: true},
		Pagination: &framework.PaginationDeclaration{CursorFields: []string{"created_at", "id"}, MaxListLimit: 50},
		Exposure:   &framework.ExposureDeclaration{CRUD: &crud, MCP: true, Access: &framework.AccessDeclaration{Read: "notes:read"}},
	}))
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
	for _, group := range []string{"scope", "pagination", "exposure"} {
		if _, ok := m[group]; !ok {
			t.Fatalf("packed YAML map flattened %s: %#v", group, m)
		}
	}
	for _, flat := range []string{"soft_delete", "multi_tenant", "tenant_field", "owner_field", "cross_owner_read", "cursor_field", "cursor_fields", "max_list_limit", "crud", "mcp", "public", "reader", "access"} {
		if _, ok := m[flat]; ok {
			t.Errorf("packed YAML map contains removed flat key %q: %#v", flat, m)
		}
	}
}

// TestPack_PublicEntityRoundTrips guards that a public entity survives
// generate and pack without moving exposure.public back to a flat key.
func TestPack_PublicEntityRoundTrips(t *testing.T) {
	got := mustPackEntities(t, entityPackApp("Pub", framework.EntityDeclaration{
		Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
		Name: "posts", Exposure: &framework.ExposureDeclaration{Public: true},
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
	}))
	if len(got) != 1 || !got[0].Exposure.Public {
		t.Fatalf("public flag lost on read-back: %#v", got)
	}
	m := entityToMap(got[0])
	if exposure, ok := m["exposure"].(map[string]any); !ok || exposure["public"] != true {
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
	got := mustPackEntities(t, entityPackApp("Rdr", framework.EntityDeclaration{
		Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
		Name: "ledger", Exposure: &framework.ExposureDeclaration{CRUD: &off, Reader: true},
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
	}))
	if len(got) != 1 {
		t.Fatalf("packReadEntities = %d entities", len(got))
	}
	if x := got[0].Exposure; x == nil || !x.Reader || x.CRUD == nil || *x.CRUD {
		t.Errorf("reader flag or crud: false lost on read-back: %#v", got[0].Exposure)
	}
	m := entityToMap(got[0])
	if _, ok := m["reader"]; ok {
		t.Errorf("entityToMap emitted a flat reader key: %#v", m)
	}
	if exposure, ok := m["exposure"].(map[string]any); !ok || exposure["reader"] != true || exposure["crud"] != false {
		t.Errorf("entityToMap exposure = %#v, want crud: false and reader: true", exposure)
	}
}

// TestPack_ScreenlessAppRoundTrips guards that packing a valid generated app
// with entities but no screens does not error on a missing screens.go.
func TestPack_ScreenlessAppRoundTrips(t *testing.T) {
	bp := entityPackApp("NoScreens", framework.EntityDeclaration{
		Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
	})
	packed, _ := packRoundTripBP(t, bp)
	if len(packed.Screens) != 0 || len(packed.Entities) != 1 {
		t.Errorf("recovered %d screens, %d entities; want 0, 1", len(packed.Screens), len(packed.Entities))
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
	bp := entityPackApp("Navy", framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true}
	bp.Nav = []appspec.AppSpecNavItem{{Label: "Notes", Href: "/notes"}, {Label: "Admin Console", Href: "/admin", Role: "admin"}}
	nav, err := packReadNav(materializeAppSpec(t, bp))
	mustNoErr(t, err, "packReadNav")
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
func findPackedBlockByKind(screens []appspec.AppSpecScreen, kind string) (appspec.AppSpecBlock, bool) {
	for _, screen := range screens {
		for _, b := range screen.Body {
			if b.Kind == kind {
				return b, true
			}
		}
	}
	return appspec.AppSpecBlock{}, false
}

func TestPack_RoundTripsAuthNextThroughHtmlInput(t *testing.T) {
	bp := entityPackApp("Authy", framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
	bp.Screens = []appspec.AppSpecScreen{
		{Name: "login", Route: "/login", Body: []appspec.AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/auth/login", "next": "/app", "register_href": "/signup"}}}},
		{Name: "signup", Route: "/signup", Body: []appspec.AppSpecBlock{{Kind: "signup_form", Props: map[string]any{"action": "/auth/register", "next": "/app", "login_href": "/login"}}}},
	}
	dir := materializeAppSpec(t, bp)
	screensSrc := clitest.ReadFile(t, dir, "screen_login.go")
	assertContains(t, screensSrc, `html.Input(html.InputConfig{Type: "hidden", Name: "next", Value: handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), "/app")})`)
	assertNotContains(t, screensSrc, "render.Raw(")
	packed := mustPackDir(t, dir)
	login, haveLogin := findPackedBlockByKind(packed.Screens, "login_form")
	signup, haveSignup := findPackedBlockByKind(packed.Screens, "signup_form")
	if !haveLogin || !haveSignup {
		t.Fatalf("auth screens lost in round-trip: %#v", packed.Screens)
	}
	if login.Props["next"] != "/app" || login.Props["register_href"] != "/signup" {
		t.Errorf("login props = %#v", login.Props)
	}
	if signup.Props["next"] != "/app" || signup.Props["login_href"] != "/login" {
		t.Errorf("signup props = %#v", signup.Props)
	}
}

func TestPackRefusesExpressionIndex(t *testing.T) {
	spec := appspec.AppSpec{Entities: []framework.EntityDeclaration{{
		Name:    "customers",
		Indices: []framework.Index{{Name: "by_status", Columns: []string{"status"}}, {Name: "lower_email", Expression: "lower(email)", Unique: true}},
	}}}
	out, err := encodeAppSpecYAML(spec)
	if err == nil || !strings.Contains(err.Error(), "customers") || !strings.Contains(err.Error(), "lower_email") || !strings.Contains(err.Error(), "Expression") {
		t.Fatalf("got %v, want an error naming the entity, index and Expression", err)
	}
	if out != "" {
		t.Fatalf("pack returned partial YAML: %s", out)
	}
}

func TestPack_InvalidUTF8ValueRefused(t *testing.T) {
	a := appspec.AppSpec{Seed: []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"note": "a\xffb'"}}}}}
	if _, err := encodeAppSpecYAML(a); err == nil || !strings.Contains(err.Error(), "not UTF-8") || !strings.Contains(err.Error(), "note") {
		t.Fatalf("encodeAppSpecYAML of invalid UTF-8: %v", err)
	}
}

func TestPackAdminIgnoresPrintConfig(t *testing.T) {
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	mustNoErr(t, err, "parse")
	dir := meridianWithEnv(t, a)
	mainGo := filepath.Join(dir, "main.go")
	mustWriteFile(t, mainGo, mustReadFile(t, mainGo)+"\nvar printBattery = print.New(print.Config{PathPrefix: \"/print\"})\n")
	app, err := packReadApp(dir)
	mustNoErr(t, err, "packReadApp")
	if !app.Admin.Enabled || app.Admin.Path != "" {
		t.Fatalf("admin = %+v, want enabled at default path", app.Admin)
	}
}

func TestPackedEndpointKeepsHints(t *testing.T) {
	e := settings.Endpoint{
		Name: "clear", Entity: "posts", Method: "DELETE", Path: "{id}/cache", Handler: "entities/posts.go#Clear", MCP: true,
		Hints: settings.EndpointHints{Title: "Clear the cache", Destructive: settings.HintFalse, OpenWorld: settings.HintTrue},
	}
	want := map[string]any{"title": "Clear the cache", "destructive": false, "open_world": true}
	if got := endpointToMap(e)["hints"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("packed hints = %#v, want %#v", got, want)
	}
	e.Hints = settings.EndpointHints{}
	if _, present := endpointToMap(e)["hints"]; present {
		t.Fatal("endpoint with no hints packs a hints key")
	}
}

func TestPackReadStubsRecoversPointerAndGenericPlugins(t *testing.T) {
	bp := &appspec.AppSpec{}
	mustNoErr(t, packReadStubs(filepath.Join("testdata", "pluginreceivers"), bp), "packReadStubs")
	names := make([]string, len(bp.Plugins))
	for i, plugin := range bp.Plugins {
		names[i] = plugin.Name
	}
	if want := []string{"admin", "report", "export"}; !slices.Equal(names, want) {
		t.Fatalf("packed plugins = %v, want %v", names, want)
	}
}

func TestPack_AccessAnyoneRoundTrips(t *testing.T) {
	want := framework.AccessDeclaration{Read: "contacts:read", Create: framework.Anyone, Update: "contacts:write", Delete: "contacts:admin"}
	bp := entityPackApp("Contact", framework.EntityDeclaration{
		Name: "contacts", Exposure: &framework.ExposureDeclaration{Access: &want},
		Fields: []framework.FieldDeclaration{{Name: "email", Type: "string", Required: true}},
	})
	got, _ := packRoundTripBP(t, bp)
	if len(got.Entities) != 1 || got.Entities[0].Exposure == nil || got.Entities[0].Exposure.Access == nil {
		t.Fatalf("access lost on read-back: %#v", got.Entities)
	}
	if *got.Entities[0].Exposure.Access != want {
		t.Errorf("access = %+v, want %+v", *got.Entities[0].Exposure.Access, want)
	}
}

func TestPack_SectionLabelClassIDRoundTrip(t *testing.T) {
	e := mustParseExpr(t, `ui.Section(ui.SectionConfig{Ctx: ctx, Heading: "", Eyebrow: "", Description: "", Label: "Featured Courses", Class: "featured-courses", ID: "featured"}, ui.Stack(ui.StackConfig{Align: ui.AlignStart}))`)
	b, ok := reverseBlock(e.(*ast.CallExpr), nil)
	if !ok || b.Kind != "section" {
		t.Fatalf("reverseBlock = %+v, %v", b, ok)
	}
	if want := map[string]any{"label": "Featured Courses", "class": "featured-courses", "id": "featured"}; !maps.Equal(b.Props, want) {
		t.Errorf("section props = %v, want %v", b.Props, want)
	}
}

func TestPack_DarkThemeOverlayRoundTrips(t *testing.T) {
	dark := map[string]string{"background": "#15141B", "primary": "#8B80F2", "text": "#ECEAF3"}
	bp := entityPackApp("Dark", framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}})
	bp.App.Theme, bp.App.ThemeDark = map[string]string{"primary": "#4338CA"}, dark
	got, _ := packRoundTripBP(t, bp)
	if !maps.Equal(got.App.ThemeDark, dark) {
		t.Errorf("theme.dark = %v, want %v", got.App.ThemeDark, dark)
	}
}

const ownedTasks = "app:\n  name: p\nentities:\n  - name: tasks\n    table: tasks\n    scope:\n      owner_field: user_id\n    fields:\n      - name: title\n        type: string\n"

func TestPackDropsTheSynthesizedOwnerColumn(t *testing.T) {
	bp := mustDecodeSpec(t, ownedTasks)
	owner := bp.Entities[0].Fields[0]
	owner.Name, owner.Hidden = "user_id", true
	bp.Entities[0].Fields = append(bp.Entities[0].Fields, owner)
	assertNotContains(t, mustEncodeSpec(t, bp), "name: user_id")
	owner.Hidden = false
	bp.Entities[0].Fields[1] = owner
	assertContains(t, mustEncodeSpec(t, bp), "name: user_id")
}

func TestPackFloatStaysAFloat(t *testing.T) {
	bp := mustDecodeSpec(t, ownedTasks)
	bp.Entities[0].Properties = map[string]any{"price": float64(99), "list": []any{map[string]any{"a": "b"}, float64(2)}}
	out := mustEncodeSpec(t, bp)
	back := mustDecodeSpec(t, out)
	if v, ok := back.Entities[0].Properties["price"].(float64); !ok || v != 99 {
		t.Fatalf("99.0 came back as %#v (%T)\n%s", back.Entities[0].Properties["price"], back.Entities[0].Properties["price"], out)
	}
}

func TestReverseEntityUIStopsOnARecursiveHelper(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "screens.go", "package screens\nfunc a() interface{} { return a() }\n", 0)
	mustNoErr(t, err)
	helpers := packHelperReturns(f)
	done := make(chan bool)
	go func() {
		_, ok := reverseEntityUI(&ast.CallExpr{Fun: &ast.Ident{Name: "a"}}, helpers)
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("self-referential helper reversed to a block")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reverseEntityUI followed a self-referential helper forever")
	}
}

func buildHelperChain(t *testing.T, n int, last string) map[string]ast.Expr {
	t.Helper()
	var src strings.Builder
	src.WriteString("package screens\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&src, "func h%d() interface{} { return h%d() }\n", i, i+1)
	}
	fmt.Fprintf(&src, "func h%d() interface{} { return %s }\n", n, last)
	f, err := parser.ParseFile(token.NewFileSet(), "screens.go", src.String(), 0)
	mustNoErr(t, err)
	return packHelperReturns(f)
}

func TestHelperHopsStopAfter32(t *testing.T) {
	h1 := &ast.CallExpr{Fun: &ast.Ident{Name: "h1"}}
	for _, n := range []int{32, 33} {
		want := n <= 32
		if _, ok := reverseEntityUI(h1, buildHelperChain(t, n, `appUI.List("note")`)); ok != want {
			t.Errorf("appUI list behind %d helpers: reversed %v, want %v", n, ok, want)
		}
		if _, ok := reverseEntityUI(h1, buildHelperChain(t, n-1, `appUI.List("note").Bulk()`)); ok != want {
			t.Errorf("appUI list+chain behind %d helpers: reversed %v, want %v", n-1, ok, want)
		}
		resource := &ast.CallExpr{Fun: &ast.SelectorExpr{X: h1, Sel: &ast.Ident{Name: "List"}}, Args: []ast.Expr{&ast.Ident{Name: "ctx"}}}
		if _, ok := reverseEntityResource(resource, buildHelperChain(t, n, `appResources["note"]`)); ok != want {
			t.Errorf("resource list behind %d helpers: reversed %v, want %v", n, ok, want)
		}
	}
}

func cleanupPackSpec() appspec.AppSpec {
	return entityPackApp("Pack probe", framework.EntityDeclaration{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}})
}

func checkRecoveredScreenTypes(t *testing.T, kinds []string, got []appspec.AppSpecScreen, err error) {
	t.Helper()
	if err != nil || len(got) != len(kinds) {
		t.Fatalf("recovered screens = %v, error = %v", got, err)
	}
	for i, kind := range kinds {
		actual, err := appspec.ScreenTypeConst(got[i].Type)
		want, _ := appspec.ScreenTypeConst(kind)
		if err != nil || actual != want {
			t.Errorf("%s screen recovered with type %q, want %q", got[i].Name, got[i].Type, kind)
		}
	}
}

func buildLegacyScreenTypesDir(t *testing.T, kinds []string) string {
	t.Helper()
	legacy := t.TempDir()
	var register, screens strings.Builder
	register.WriteString("package main\nfunc RegisterGenerated() {\n")
	screens.WriteString("package main\n")
	for _, kind := range kinds {
		screen := appspec.ToCamelCase(kind) + "Screen"
		constant, err := appspec.ScreenTypeConst(kind)
		mustNoErr(t, err)
		fmt.Fprintf(&screens, "func (%s) ScreenType() app.ScreenType { return %s }\n", screen, constant)
		fmt.Fprintf(&register, "site.Register(%q, &%s{}, layout)\n", "/"+kind, screen)
	}
	register.WriteString("}\n")
	mustWriteFile(t, filepath.Join(legacy, "app.go"), register.String())
	mustWriteFile(t, filepath.Join(legacy, "screens.go"), screens.String())
	return legacy
}

func TestPackRecoversScreenTypes(t *testing.T) {
	bp := cleanupPackSpec()
	kinds := []string{"drawer", "sheet", "dialog", "page"}
	for _, kind := range kinds {
		bp.Screens = append(bp.Screens, appspec.AppSpecScreen{Name: kind, Route: "/" + kind, Type: kind, Body: []appspec.AppSpecBlock{{Type: "paragraph", Text: "screen body"}}})
	}
	dir := materializeAppSpec(t, bp)
	t.Run("per-screen", func(t *testing.T) {
		got, err := packReadScreens(dir)
		checkRecoveredScreenTypes(t, kinds, got, err)
	})
	t.Run("aggregated", func(t *testing.T) {
		got, err := packReadScreens(buildLegacyScreenTypesDir(t, kinds))
		checkRecoveredScreenTypes(t, kinds, got, err)
	})
}

func TestPackAuthFormUsesActionPath(t *testing.T) {
	bp := cleanupPackSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true, BasePath: "/register-area"}
	bp.Screens = []appspec.AppSpecScreen{{
		Name: "sign_in", Route: "/sign-in",
		Body: []appspec.AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/register-area/login?next=/register", "register_href": "/sign-up"}}},
	}}
	got, _ := packRoundTripBP(t, bp)
	if len(got.Screens) != 1 || len(got.Screens[0].Body) != 1 {
		t.Fatalf("pack screens = %v", got.Screens)
	}
	if block := got.Screens[0].Body[0]; block.Kind != "login_form" || block.Props["register_href"] != "/sign-up" {
		t.Fatalf("packed login block = %#v", block)
	}
	mustNoErr(t, appspec.ValidateAppSpec(got), "validate packed app spec")
}

func mustRunPackStdout(t *testing.T, bp appspec.AppSpec) string {
	t.Helper()
	dir := materializeAppSpec(t, bp)
	var out string
	if code := expectExit(t, func() { out = clitest.CovT_capStdout(t, func() { RunPack([]string{dir}) }) }); code != -1 && code != 0 {
		t.Fatalf("pack exited %d", code)
	}
	return out
}

func TestPackWritesDecodableNumericStrings(t *testing.T) {
	bp := cleanupPackSpec()
	bp.Seed = []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"title": "1e999"}}}}
	got := mustDecodeSpec(t, mustRunPackStdout(t, bp))
	if len(got.Seed) != 1 || len(got.Seed[0].Rows) != 1 || got.Seed[0].Rows[0]["title"] != "1e999" {
		t.Fatalf("packed seed = %#v", got.Seed)
	}
}

func TestPackRefusesYAMLThatCannotDecode(t *testing.T) {
	dir := materializeAppSpec(t, cleanupPackSpec())
	mustWriteFile(t, filepath.Join(dir, "stubs.go"), "package main\nfunc seedData() []seedEntity { return []seedEntity{{Rows: []map[string]any{{\"title\": \"a row without an entity\"}}}} }\n")
	out := filepath.Join(t.TempDir(), "snapshot.yml")
	if code := expectExit(t, func() { RunPack([]string{dir, "-o", out}) }); code != 1 {
		t.Errorf("pack with undecodable seed exited %d, want 1", code)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("pack wrote undecodable YAML, stat error = %v", err)
	}
}

func TestPackEntityRecoverySkipsTestFiles(t *testing.T) {
	dir := materializeAppSpec(t, cleanupPackSpec())
	mustWriteFile(t, filepath.Join(dir, "entities", "broken_test.go"), "no valid Go source")
	got, err := appgen.PackReadEntities(dir)
	if err != nil || len(got) != 1 || got[0].Name != "notes" {
		t.Fatalf("packed entities = %v, error = %v", got, err)
	}
}

func checkSymlinkedGoLeaf(t *testing.T, bp appspec.AppSpec, leaf string) {
	t.Helper()
	dir := materializeAppSpec(t, bp)
	path := filepath.Join(dir, leaf)
	target := path + ".txt"
	mustNoErr(t, os.Rename(path, target))
	mustNoErr(t, os.Symlink(filepath.Base(target), path))
	got, err := packAppSpec(dir)
	if leaf == "app.go" {
		if err == nil || !strings.Contains(err.Error(), leaf) || !strings.Contains(err.Error(), "regular") {
			t.Fatalf("required symlink %s must be reported, got %v", leaf, err)
		}
		return
	}
	mustNoErr(t, err)
	assertSymlinkedLeafSkipped(t, leaf, got)
	check, err := checkPack(dir, got)
	mustNoErr(t, err)
	if !slices.ContainsFunc(check.Unread, func(note packFileNote) bool {
		return note.Path == leaf && strings.Contains(note.Note, "a symlink")
	}) {
		t.Errorf("check did not report skipping %s: %v", leaf, check.Unread)
	}
}

func assertSymlinkedLeafSkipped(t *testing.T, leaf string, got appspec.AppSpec) {
	t.Helper()
	switch {
	case leaf == "main.go" && got.App.LLMMD:
		t.Error("packed LLM setting came from symlinked main.go")
	case leaf == "stubs.go" && len(got.Seed) != 0:
		t.Errorf("seed came from symlinked stubs.go: %v", got.Seed)
	case leaf == "entities/notes.go" && len(got.Entities) != 0:
		t.Errorf("entity came from symlinked source: %v", got.Entities)
	case leaf == "screen_notes.go" && len(got.Screens) != 0:
		t.Errorf("screen came from symlinked source: %v", got.Screens)
	}
}

func TestPackRecoverySkipsSymlinkedGo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	bp := cleanupPackSpec()
	bp.App.LLMMD = true
	bp.Screens = []appspec.AppSpecScreen{{Name: "notes", Route: "/notes", Body: []appspec.AppSpecBlock{{Type: "paragraph", Text: "linked screen"}}}}
	bp.Seed = []appspec.AppSpecSeedEntity{{Entity: "notes", Rows: []map[string]any{{"title": "linked seed"}}}}
	for _, leaf := range []string{"stubs.go", "app.go", "main.go", "entities/notes.go", "screen_notes.go"} {
		t.Run(leaf, func(t *testing.T) { checkSymlinkedGoLeaf(t, bp, leaf) })
	}
}

func TestPackRejectsExtraAppDirectory(t *testing.T) {
	dir := materializeAppSpec(t, cleanupPackSpec())
	out := filepath.Join(t.TempDir(), "snapshot.yml")
	if code := expectExit(t, func() { RunPack([]string{t.TempDir(), "-o", out, dir}) }); code != 2 {
		t.Errorf("pack with two app directories exited %d, want 2", code)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("pack with two app directories wrote output, stat error = %v", err)
	}
}

func TestPackUsageErrorsExit2(t *testing.T) {
	for _, arg := range []string{"-zzz", "-o", "--out=", ""} {
		t.Run(arg, func(t *testing.T) {
			if code := expectExit(t, func() { RunPack([]string{arg}) }); code != 2 {
				t.Errorf("pack %q exited %d, want 2", arg, code)
			}
		})
	}
}

func TestPackLineChartCallShapes(t *testing.T) {
	for _, tc := range []struct{ expr, title string }{
		{`lineChart(ctx, "notes", "title")`, ""},
		{`ui.Card(ui.CardConfig{Heading: "By title"}, lineChart(ctx, "notes", "title"))`, "By title"},
		{`render.Tag("div", nil, html.Heading(2, render.Text("By title")), appUI.LineChart(ctx, "notes", "title"))`, "By title"},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			got, ok := reverseBlock(mustParseExpr(t, tc.expr), nil)
			source, _ := got.Props["source"].(map[string]any)
			title, _ := got.Props["title"].(string)
			if !ok || got.Kind != "line_chart" || source["entity"] != "notes" || source["group_by"] != "title" || title != tc.title {
				t.Fatalf("reversed block = %#v, ok = %t", got, ok)
			}
		})
	}
}

func TestPackWritesQuotedEntityPropertyKey(t *testing.T) {
	bp := cleanupPackSpec()
	bp.Entities[0].Properties = map[string]any{"host:port": "localhost"}
	got := mustDecodeSpec(t, mustRunPackStdout(t, bp))
	if len(got.Entities) != 1 || got.Entities[0].Properties["host:port"] != "localhost" {
		t.Fatalf("packed entities = %#v", got.Entities)
	}
}

const gatedAppSpec = `app:
  name: Gate
  module: example.com/gate
  entity_llm_md: false
  auth:
    enabled: true
    dev_mode: true
  admin:
    enabled: true
    role: boss
    login_path: /login
entities:
  - name: notes
    fields:
      - name: title
        type: string
screens:
  - name: reports
    route: /reports
    title: Reports
    access:
      role: boss
    body:
      - kind: text
        text: Hi
  - name: notes
    route: /notes
    title: Notes
    access:
      role: boss
    body:
      - kind: entity_list
        entity: notes
        create: true
        fields:
          - title
  - name: note_detail
    route: "/notes/{id}"
    title: Note
    access:
      role: boss
    body:
      - kind: entity_detail
        entity: notes
nav:
  - label: Notes
    href: /notes
    role: boss
  - label: Office
    items:
      - label: Admin
        href: /admin
        role: boss
`

func editGatedApp(t *testing.T, file, old, replacement string) (dir, at string) {
	t.Helper()
	dir = materializeAppSpec(t, mustLoadSpecYAML(t, gatedAppSpec))
	src := clitest.ReadFile(t, dir, file)
	before, after, found := strings.Cut(src, old)
	if !found {
		t.Fatalf("%s holds no %q", file, old)
	}
	mustWriteFile(t, filepath.Join(dir, file), before+replacement+after)
	return dir, fmt.Sprintf("read %s:%d:", file, strings.Count(before, "\n")+1)
}

func TestPackRefusesAccessItCannotRead(t *testing.T) {
	const (
		reports     = `.WithPolicy(authPolicy("/login", "boss"))`
		create      = `&NotesCreateScreen{}).WithTitle("New Note").WithPolicy(authPolicy("/login", "boss"))`
		record      = "site.RegisterScreen(record, appLayout)"
		nav         = `{Label: chromeTextNotes.Text(ctx), Href: "/notes", Roles: []string{"boss"}}`
		childRoles  = `Href: "/admin", Roles: []string{"boss"}`
		adminHooks  = "applyAdminBatteryConfigurators(&adminCfg)"
		returnNav   = "return cfg"
		authLiteral = "auth.AuthConfig{DevMode: true"
	)
	for _, tc := range []struct{ file, old, replacement, subject, key string }{
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("/login", bossRole))`, `screen "reports"`, "authPolicy role"},
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("/login", bossRole()))`, `screen "reports"`, "authPolicy role"},
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("/login", "bo"+"ss"))`, `screen "reports"`, "authPolicy role"},
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("boss"))`, `screen "reports"`, "WithPolicy"},
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("/login", "boss", "staff"))`, `screen "reports"`, "WithPolicy"},
		{"screen_reports.go", reports, `.WithPolicy(bossOnly)`, `screen "reports"`, "WithPolicy"},
		{"screen_reports.go", reports, `.WithPolicy(app.PolicyFunc(bossOnly))`, `screen "reports"`, "WithPolicy"},
		{"screen_reports.go", reports, `.WithPolicy(requireAll("staff", "boss"))`, `screen "reports"`, "WithPolicy"},
		{"screen_reports.go", reports, reports + `.WithPolicy(authPolicy("/login", "chief"))`, `screen "reports"`, "WithPolicy"},
		{"screen_notes_crud.go", record, "record.WithPolicy(bossOnly); " + record, `screen "note_detail"`, "WithPolicy"},
		{"screen_notes_crud.go", record, record + `; record = record.WithTitle("Note").WithPolicy(authPolicy("/login", chief))`, `screen "note_detail"`, "authPolicy role"},
		{"screen_notes_crud.go", create, strings.Replace(create, "boss", "chief", 1), `screen "notes_create"`, "WithPolicy"},
		{"app.go", nav, strings.Replace(nav, `"boss"`, "bossRole", 1), `nav item "Notes"`, "Roles"},
		{"app.go", nav, strings.Replace(nav, `[]string{"boss"}`, "bossRoles", 1), `nav item "Notes"`, "Roles"},
		{"app.go", nav, strings.Replace(nav, `"boss"`, `"boss", "staff"`, 1), `nav item "Notes"`, "Roles"},
		{"app.go", childRoles, strings.Replace(childRoles, `"boss"`, "bossRole", 1), `nav item "Admin"`, "Roles"},
		{"app.go", nav, `navLink("Notes", "/notes", "boss")`, "nav", "Items"},
		{"app.go", nav, `{"Notes", "/notes", "", nil, []string{"boss"}, false, "", "", false}`, "nav", "Items"},
		{"app.go", returnNav, `cfg.Items[1].Roles = []string{"boss"}; ` + returnNav, "nav", "Roles"},
		{"app.go", authLiteral, authLiteral + ", InviteOnly: true", "AuthConfig", "InviteOnly"},
		{"app.go", authLiteral, authLiteral + `, DefaultRoles: []string{"pending"}`, "AuthConfig", "DefaultRoles"},
		{"main.go", "NoLLMMD: true", "NoLLMMD: hideDocs", "AppConfig", "NoLLMMD"},
		{"main.go", `AdminRole: "boss"`, "AdminRole: bossRole", "admin.Config", "AdminRole"},
		{"main.go", "AllEntities: true", `Entities: []string{"notes"}`, "admin.Config", "Entities"},
		{"main.go", "AllEntities: true", "AllEntities: false", "admin.Config", "AllEntities"},
		{"main.go", adminHooks, "adminCfg.Authorize = bossOnly", "admin.Config", "Authorize"},
	} {
		dir, at := editGatedApp(t, tc.file, tc.old, tc.replacement)
		got, err := packAppSpec(dir)
		ue, ok := errors.AsType[*appspec.UnreadableError](err)
		if !ok || ue.Subject != tc.subject || ue.Key != tc.key || !strings.HasPrefix(err.Error(), at) {
			t.Errorf("%s: %s packed with err %v and screens %+v; want %q for %s at %q", tc.file, tc.replacement, err, got.Screens, tc.key, tc.subject, at)
		}
	}
}

func TestPackKeepsTheRoleOfEveryPolicy(t *testing.T) {
	const reports = `.WithPolicy(authPolicy("/login", "boss"))`
	const record = `&NoteDetailScreen{}).WithTitle("Note")`
	want := mustPackDir(t, materializeAppSpec(t, mustLoadSpecYAML(t, gatedAppSpec)))
	for _, tc := range [][3]string{
		{"screen_reports.go", reports, `.WithPolicy(authPolicy("/login", ""))` + reports},
		{"screen_reports.go", reports, reports + `.WithPolicy(authPolicy("/login", ""))`},
		{"screen_reports.go", reports, reports + `.WithPolicy(guestPolicy(home))`},
		{"screen_reports.go", reports, strings.Replace(reports, `"/login"`, "loginPath", 1)},
		{"screen_notes_crud.go", record + reports, record + "\n\trecord.WithPolicy(authPolicy(\"/login\", \"boss\"))"},
		{"app.go", "auth.AuthConfig{DevMode: true", "auth.AuthConfig{DevMode: true, InviteOnly: false, DefaultRoles: nil"},
	} {
		dir, _ := editGatedApp(t, tc[0], tc[1], tc[2])
		assertSpecEqual(t, mustPackDir(t, dir), want)
	}
}

func TestPackRefusesALegacyScreenPolicy(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "screens.go"), "package main\n\ntype HomeScreen struct{}\n")
	mustWriteFile(t, filepath.Join(dir, "app.go"), "package main\n\nfunc RegisterGenerated() {\n\tsite.RegisterScreen(app.NewScreen(\"/\", &HomeScreen{}).WithPolicy(membersOnly), nil)\n}\n")
	got, err := packReadScreens(dir)
	if err == nil || !strings.HasPrefix(err.Error(), `read app.go:4:67: screen "home": WithPolicy: `) {
		t.Errorf("packed %+v, %v; want the policy refused where it stands", got, err)
	}
}
