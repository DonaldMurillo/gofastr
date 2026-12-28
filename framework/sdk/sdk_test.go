package sdk

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func hashOf(named []NamedConfig) string { return SchemaHash(named, "") }

func postsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "views", Type: schema.Int},
			{Name: "secret", Type: schema.String, Hidden: true},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	}
}

type versionedTestRegistry struct{ ents []*entity.Entity }

func (r *versionedTestRegistry) All() map[string]*entity.Entity {
	m := make(map[string]*entity.Entity, len(r.ents))
	for _, e := range r.ents {
		m[e.Config.Name] = e
	}
	return m
}
func (r *versionedTestRegistry) AllSorted() []*entity.Entity { return r.ents }
func (r *versionedTestRegistry) Get(name string) (*entity.Entity, error) {
	for _, e := range r.ents {
		if e.Config.Name == name {
			return e, nil
		}
	}
	return nil, fmt.Errorf("entity %q not found", name)
}

func displayRich() *entity.DisplayConfig {
	return &entity.DisplayConfig{
		Singular: "Invoice", Plural: "Invoices", TitleFields: []string{"number"},
		Columns: []string{"number", "amount", "status"},
		Nav:     &entity.EntityNav{Group: "billing", Icon: "receipt", Order: 1},
		Views:   []entity.ListView{{Key: "open", Where: `status = "open"`, Sort: "number ASC"}},
		Facets:  []string{"status"},
		Fields:  map[string]entity.FieldDisplay{"number": {Label: "No", Placeholder: "INV-1"}},
		Form:    &entity.EntityForm{Main: []entity.FormItem{{Row: []string{"number", "amount"}}}, Side: []entity.FormItem{{Field: "status"}}},
		Card:    &entity.CardFields{Title: "number", Badge: "status"}, PageSizes: []int{10, 25},
	}
}

func displayConfig(display *entity.DisplayConfig) entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open"}, Default: "draft"},
		},
		Display: display,
	}
}

func statesConfig(mutate func(*entity.StatesConfig)) entity.EntityConfig {
	st := &entity.StatesConfig{
		Field: "status", Initial: []string{"draft", "open"},
		Transitions: []entity.Transition{
			{Key: "issue", From: []string{"draft"}, To: "open"},
			{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
		},
	}
	if mutate != nil {
		mutate(st)
	}
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "paid"}, Default: "draft"},
			{Name: "paid_on", Type: schema.Date},
		},
		States: st,
	}
}

func enumConfig(values ...string) entity.EntityConfig {
	return entity.EntityConfig{Name: "posts", Fields: []schema.Field{{Name: "status", Type: schema.String, Values: values}}}.WithTimestamps(false)
}

func sweepHash(fields []schema.Field, search []string, eps []entity.Endpoint) string {
	return hashOf([]NamedConfig{{Name: "posts", Config: entity.EntityConfig{Fields: fields, SearchFields: search, Endpoints: eps}}})
}

func TestSchemaHashDeterministic(t *testing.T) {
	a := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}})
	b := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}})
	if a != b || !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("unexpected hashes: %s vs %s", a, b)
	}
}

func TestSchemaHashChangesOnFieldType(t *testing.T) {
	base := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}})
	changed := postsConfig()
	changed.Fields[1].Type = schema.Float
	if hashOf([]NamedConfig{{Name: "posts", Config: changed}}) == base {
		t.Fatal("field type change did not change the hash")
	}
}

func TestSchemaHashIgnoresHiddenFields(t *testing.T) {
	base := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}})
	changed := postsConfig()
	changed.Fields[2].Type = schema.Text
	if hashOf([]NamedConfig{{Name: "posts", Config: changed}}) != base {
		t.Fatal("hidden field change leaked into the hash")
	}
}

func TestSchemaHashMatchesDefinedEntity(t *testing.T) {
	raw := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}})
	defined := entity.Define("posts", postsConfig())
	if viaRegistry := hashOf([]NamedConfig{{Name: defined.Config.Name, Config: defined.Config}}); raw != viaRegistry {
		t.Fatalf("raw vs Defined mismatch: %s vs %s", raw, viaRegistry)
	}
}

func TestSchemaHashEntityOrderIrrelevant(t *testing.T) {
	users := entity.EntityConfig{Fields: []schema.Field{{Name: "email", Type: schema.String}}}
	ab := hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}, {Name: "users", Config: users}})
	ba := hashOf([]NamedConfig{{Name: "users", Config: users}, {Name: "posts", Config: postsConfig()}})
	if ab != ba {
		t.Fatal("entity order changed the hash")
	}
}

func TestSchemaHashChangesWhenNoQueryChanges(t *testing.T) {
	cfg := func(noQuery bool) entity.EntityConfig {
		return entity.EntityConfig{Fields: []schema.Field{{Name: "number", Type: schema.String, NoQuery: noQuery}}}.WithTimestamps(false)
	}
	if hashOf([]NamedConfig{{Name: "cards", Config: cfg(false)}}) == hashOf([]NamedConfig{{Name: "cards", Config: cfg(true)}}) {
		t.Fatal("SchemaHash did not change when NoQuery changed")
	}
}

func TestSchemaHashSeesBigDefaults(t *testing.T) {
	hash := func(def any) string {
		return hashOf([]NamedConfig{{Name: "cards", Config: entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.Int, Default: def}}}.WithTimestamps(false)}})
	}
	if hash(int64(9007199254740993)) == hash(int64(9007199254740992)) {
		t.Fatal("defaults 9007199254740993 and 9007199254740992 hashed the same")
	}
	if hash(5) != hash(float64(5)) {
		t.Fatal("int 5 and float64 5 defaults hashed differently")
	}
}

func TestDisplayDoesNotChangeSchemaHash(t *testing.T) {
	base := hashOf([]NamedConfig{{Name: "invoices", Config: displayConfig(nil)}})
	if got := hashOf([]NamedConfig{{Name: "invoices", Config: displayConfig(displayRich())}}); got != base {
		t.Fatalf("adding Display changed hash: %s vs %s", base, got)
	}
	other := displayRich()
	other.Singular, other.Columns, other.Form.Side, other.PageSizes = "Bill", []string{"amount"}, nil, []int{5}
	other.Fields["amount"] = entity.FieldDisplay{Help: "total"}
	if got := hashOf([]NamedConfig{{Name: "invoices", Config: displayConfig(other)}}); got != base {
		t.Fatalf("changing Display changed hash: %s vs %s", base, got)
	}
	cfg := displayConfig(nil)
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "memo", Type: schema.Text})
	if hashOf([]NamedConfig{{Name: "invoices", Config: cfg}}) == base {
		t.Fatal("real schema change did not move the hash")
	}
}

func TestNoDriftForGroupMountedEntity(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}}}
	manifestHash := hashOf([]NamedConfig{{Name: "posts", Config: entity.Define("posts", cfg).Config}})
	v1 := entity.Define("posts", cfg)
	v1.Version = "/api/v1"
	if liveHash := hashOf(RegistryNamedConfigs(&versionedTestRegistry{ents: []*entity.Entity{v1}}, []string{"posts"})); liveHash != manifestHash {
		t.Fatalf("group-mounted drift: manifest=%s live=%s", manifestHash, liveHash)
	}
}

func TestForeignKeysMoveSchemaHash(t *testing.T) {
	hash := func(fks ...string) string {
		return hashOf([]NamedConfig{{Name: "lines", Config: entity.EntityConfig{
			Fields:    []schema.Field{{Name: "order_store", Type: schema.String}, {Name: "order_no", Type: schema.Int}, {Name: "line_store", Type: schema.String}},
			Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "order", Entity: "orders", ForeignKey: fks}},
		}}})
	}
	base := hash("order_store", "order_no")
	for name, fks := range map[string][]string{"reordered": {"order_no", "order_store"}, "retargeted": {"line_store", "order_no"}} {
		if hash(fks...) == base {
			t.Errorf("%s foreign key did not move hash", name)
		}
	}
}

func TestHashKeepsAmbiguousEnumsDistinct(t *testing.T) {
	one, two := enumConfig("draft ready"), enumConfig("draft", "ready")
	manifest := hashOf([]NamedConfig{{Name: "posts", Config: one}})
	live := hashOf([]NamedConfig{{Name: "posts", Config: one, Version: "/api/v1"}, {Name: "posts", Config: two, Version: "/api/v2"}})
	if live == manifest {
		t.Fatalf("divergent enum schemas collapsed to %s", live)
	}
}

func TestHashIsInputOrderIndependent(t *testing.T) {
	one, two := enumConfig("draft ready"), enumConfig("draft", "ready")
	fwd := hashOf([]NamedConfig{{Name: "posts", Config: one, Version: "/api/v1"}, {Name: "posts", Config: two, Version: "/api/v2"}})
	rev := hashOf([]NamedConfig{{Name: "posts", Config: two, Version: "/api/v2"}, {Name: "posts", Config: one, Version: "/api/v1"}})
	if fwd != rev {
		t.Fatalf("order changed hash: %s vs %s", fwd, rev)
	}
}

func TestSchemaHashIncludesJSONCase(t *testing.T) {
	cfg := NamedConfig{Name: "posts", Config: entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}}
	camel, snake := SchemaHash([]NamedConfig{cfg}, "camelCase"), SchemaHash([]NamedConfig{cfg}, "snake_case")
	if camel == snake || SchemaHash([]NamedConfig{cfg}, "") != camel || SchemaHash([]NamedConfig{cfg}, "snake_case") != snake || !strings.HasPrefix(camel, "sha256:") {
		t.Fatalf("JSONCase hashing broken: camel=%s snake=%s", camel, snake)
	}
}

func TestPrimaryKeyOrderMovesSchemaHash(t *testing.T) {
	hash := func(pk ...string) string {
		return hashOf([]NamedConfig{{Name: "depots", Config: entity.EntityConfig{
			PrimaryKey: pk,
			Fields:     []schema.Field{{Name: "region", Type: schema.String, Required: true}, {Name: "code", Type: schema.String, Required: true}, {Name: "label", Type: schema.String}},
		}}})
	}
	base := hash("region", "code")
	for name, pk := range map[string][]string{"reordered": {"code", "region"}, "narrowed": {"code"}, "retargeted": {"region", "label"}} {
		if hash(pk...) == base {
			t.Errorf("%s primary key did not move hash", name)
		}
	}
	if hash("region", "code") != base {
		t.Error("same primary key hashed differently")
	}
}

func TestStatesChangeMovesSchemaHash(t *testing.T) {
	base := hashOf([]NamedConfig{{Name: "invoices", Config: statesConfig(nil)}})
	for name, mutate := range map[string]func(*entity.StatesConfig){
		"a new move": func(st *entity.StatesConfig) {
			st.Transitions = append(st.Transitions, entity.Transition{Key: "void", From: []string{"draft"}, To: "void"})
		},
		"a changed destination":       func(st *entity.StatesConfig) { st.Transitions[0].To = "void" },
		"a dropped stamp":             func(st *entity.StatesConfig) { st.Transitions[1].Stamp = "" },
		"a narrowed initial set":      func(st *entity.StatesConfig) { st.Initial = []string{"draft"} },
		"a move needing a permission": func(st *entity.StatesConfig) { st.Transitions[1].Permission = "invoices:pay" },
		"the advisory release":        func(st *entity.StatesConfig) { st.Advisory = true },
	} {
		if hashOf([]NamedConfig{{Name: "invoices", Config: statesConfig(mutate)}}) == base {
			t.Errorf("%s did not move hash", name)
		}
	}
	noStates := statesConfig(nil)
	noStates.States = nil
	if hashOf([]NamedConfig{{Name: "invoices", Config: noStates}}) == base {
		t.Error("removing States did not move hash")
	}
}

func TestStatesEntityDisplayStillIgnored(t *testing.T) {
	base := hashOf([]NamedConfig{{Name: "invoices", Config: statesConfig(nil)}})
	withDisplay := statesConfig(nil)
	withDisplay.Display = displayRich()
	if got := hashOf([]NamedConfig{{Name: "invoices", Config: withDisplay}}); got != base {
		t.Fatalf("adding Display moved hash: %s vs %s", base, got)
	}
}

func TestRegistryNamedConfigsResolvesVersionedEntity(t *testing.T) {
	v1, v2 := entity.Define("posts", postsConfig()), entity.Define("posts", postsConfig())
	v1.Version, v2.Version = "/api/v1", "/api/v2"
	named := RegistryNamedConfigs(&versionedTestRegistry{ents: []*entity.Entity{v1, v2}}, []string{"posts"})
	if len(named) != 2 {
		t.Fatalf("got %d versioned configs, want 2", len(named))
	}
	seen := map[string]bool{}
	for _, n := range named {
		seen[n.Version] = true
	}
	if !seen["/api/v1"] || !seen["/api/v2"] {
		t.Errorf("versions = %v", seen)
	}
}

func TestSchemaHashIgnoresMountPoint(t *testing.T) {
	if hashOf([]NamedConfig{{Name: "posts", Config: postsConfig()}}) != hashOf([]NamedConfig{{Name: "posts", Config: postsConfig(), Version: "/api/v1"}}) {
		t.Fatal("mount point moved hash")
	}
}

func TestSchemaHashCollapsesIdenticalVersions(t *testing.T) {
	cfg := postsConfig()
	if hashOf([]NamedConfig{{Name: "posts", Config: cfg}}) != hashOf([]NamedConfig{{Name: "posts", Config: cfg, Version: "/api/v1"}, {Name: "posts", Config: cfg, Version: "/api/v2"}}) {
		t.Fatal("identical versions did not collapse")
	}
}

func TestSchemaHashVersionedDeterministic(t *testing.T) {
	v1 := NamedConfig{Name: "posts", Config: postsConfig(), Version: "/api/v1"}
	v2 := NamedConfig{Name: "posts", Config: postsConfig(), Version: "/api/v2"}
	v2.Config.Fields = append(v2.Config.Fields, schema.Field{Name: "subtitle", Type: schema.String})
	if hashOf([]NamedConfig{v1, v2}) != hashOf([]NamedConfig{v2, v1}) {
		t.Fatal("divergent versioned entities order changed hash")
	}
}

func TestSchemaHashKeepsEveryDivergentVersion(t *testing.T) {
	v1 := NamedConfig{Name: "posts", Config: entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}}}
	v2 := NamedConfig{Name: "posts", Config: entity.EntityConfig{Fields: []schema.Field{{Name: "body", Type: schema.Text}}}}
	both := hashOf([]NamedConfig{v1, v2})
	if both == hashOf([]NamedConfig{v1}) || both == hashOf([]NamedConfig{v2}) {
		t.Fatal("divergent versions must both reach hash")
	}
}

func TestSchemaHashCoversWireSurface(t *testing.T) {
	title, body := schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "body", Type: schema.Text}
	sdkEP := entity.Endpoint{Name: "publish", Method: "POST", Path: "publish", SDK: true}
	base := sweepHash([]schema.Field{title, body}, []string{"title", "body"}, []entity.Endpoint{sdkEP})
	renamed, moved := title, sdkEP
	renamed.WireName, moved.Path = "headline", "release"
	for name, h := range map[string]string{
		"wire name":     sweepHash([]schema.Field{renamed, body}, []string{"title", "body"}, []entity.Endpoint{sdkEP}),
		"search fields": sweepHash([]schema.Field{title, body}, []string{"title"}, []entity.Endpoint{sdkEP}),
		"sdk endpoint":  sweepHash([]schema.Field{title, body}, []string{"title", "body"}, []entity.Endpoint{moved}),
	} {
		if h == base {
			t.Errorf("changed %s did not move hash", name)
		}
	}
	handOnly := entity.Endpoint{Name: "ping", Method: "GET", Path: "ping"}
	for name, h := range map[string]string{
		"field order":           sweepHash([]schema.Field{body, title}, []string{"title", "body"}, []entity.Endpoint{sdkEP}),
		"search order":          sweepHash([]schema.Field{title, body}, []string{"body", "title"}, []entity.Endpoint{sdkEP}),
		"hand-written endpoint": sweepHash([]schema.Field{title, body}, []string{"title", "body"}, []entity.Endpoint{sdkEP, handOnly}),
	} {
		if h != base {
			t.Errorf("%s moved hash", name)
		}
	}
}

func TestPackZipDeterministic(t *testing.T) {
	files := []File{{Path: "go.mod", Data: []byte("module local/x\n")}, {Path: "client.go", Data: []byte("package client\n")}}
	a, err := PackZip("x-sdk", files)
	if err != nil {
		t.Fatal(err)
	}
	b, err := PackZip("x-sdk", []File{files[1], files[0]})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two packs of same files differ")
	}
}

func TestPackZipPrefixesEntries(t *testing.T) {
	raw, err := PackZip("myapp-sdk", []File{{Path: "go.mod", Data: []byte("module m\n")}})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "myapp-sdk/go.mod" || zr.File[0].Modified.Year() > 1980 {
		t.Fatalf("unexpected entry: %+v", zr.File)
	}
}

func TestPackZipSortsAndFixesMode(t *testing.T) {
	raw, err := PackZip("", []File{{Path: "b.go", Data: []byte("b")}, {Path: "a.go", Data: []byte("a")}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if r.File[0].Name != "a.go" {
		t.Errorf("first entry = %q, want a.go", r.File[0].Name)
	}
	for _, f := range r.File {
		if f.Mode().Perm() != 0o644 {
			t.Errorf("%s: mode %v, want 0644", f.Name, f.Mode())
		}
	}
}

func TestPackZipRejectsUnsafePaths(t *testing.T) {
	for _, p := range []string{"", "/abs", "../escape", `types\client.go`, "C:/sdk/client.go", "D:client.go", "client\x00.go"} {
		if _, err := PackZip("p", []File{{Path: p}}); err == nil {
			t.Errorf("path %q was accepted", p)
		}
	}
	for _, prefix := range []string{`release\sdk`, "C:/sdk", "./C:/sdk", "D:sdk", "sdk\x00"} {
		if _, err := PackZip(prefix, []File{{Path: "client.go"}}); err == nil {
			t.Errorf("prefix %q was accepted", prefix)
		}
	}
}

func TestPackZipAllowsDotsInFileNames(t *testing.T) {
	if _, err := PackZip("release..candidate", []File{{Path: "examples/client..test.js"}}); err != nil {
		t.Fatal(err)
	}
}

func TestPackZipRejectsDuplicateNames(t *testing.T) {
	if _, err := PackZip("sdk", []File{{Path: "client.js", Data: []byte("a")}, {Path: "client.js", Data: []byte("b")}}); err == nil {
		t.Fatal("accepted duplicate names")
	}
}

func TestPackZipRejectsFileDirectoryConflict(t *testing.T) {
	if _, err := PackZip("sdk", []File{{Path: "a"}, {Path: "a-b"}, {Path: "a/b"}}); err == nil {
		t.Fatal("accepted file/directory conflict")
	}
}

func escapingZipEntries(t *testing.T, raw []byte) []string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("unreadable zip: %v", err)
	}
	var out []string
	for _, f := range zr.File {
		name := strings.TrimPrefix(f.Name, "./")
		if strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") {
			out = append(out, f.Name)
		}
	}
	return out
}

func TestPackZipPrefixCannotEscapeDir(t *testing.T) {
	files := []File{{Path: "go.mod", Data: []byte("module x\n")}}
	for _, prefix := range []string{"../evil-sdk", "a/../../evil-sdk", "/abs-root-sdk", "..", "app-sdk/.."} {
		if raw, err := PackZip(prefix, files); err == nil {
			for _, esc := range escapingZipEntries(t, raw) {
				t.Errorf("prefix %q produced escaping entry %q", prefix, esc)
			}
		}
	}
	if raw, err := PackZip("app-sdk", files); err != nil || len(escapingZipEntries(t, raw)) != 0 {
		t.Fatalf("clean prefix failed: err=%v", err)
	}
}

func TestReadManifestValidates(t *testing.T) {
	good := `{"schemaVersion":1,"app":"x","entities":["posts"],"artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","bytes":2,"directory":"x-sdk"}}}`
	m, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(good)}})
	if err != nil || m.Artifacts["go"].File != GoArtifact {
		t.Fatalf("good manifest failed: %+v, %v", m, err)
	}
	for name, bad := range map[string]string{
		"malformed": `{`, "no version": `{"artifacts":{"go":{"file":"f","sha256":"ab"}}}`,
		"no artifact": `{"schemaVersion":1,"artifacts":{}}`, "no sha": `{"schemaVersion":1,"artifacts":{"go":{"file":"f"}}}`,
	} {
		if _, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(bad)}}); err == nil {
			t.Fatalf("%s manifest accepted", name)
		}
	}
	if _, err := ReadManifest(fstest.MapFS{}); err == nil {
		t.Fatal("missing manifest accepted")
	}
}

func TestReadManifestRefusesEachMissingPart(t *testing.T) {
	for name, bad := range map[string]string{
		"no version":  `{"entities":["posts"],"artifacts":{"go":{"file":"f","sha256":"ab"}}}`,
		"no artifact": `{"schemaVersion":2,"entities":["posts"],"artifacts":{}}`,
		"no sha":      `{"schemaVersion":2,"entities":["posts"],"artifacts":{"go":{"file":"f"}}}`,
		"no file":     `{"schemaVersion":2,"entities":["posts"],"artifacts":{"go":{"sha256":"ab"}}}`,
	} {
		if _, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(bad)}}); err == nil {
			t.Errorf("%s manifest accepted", name)
		}
	}
}

func TestReadManifestRequiresSafeGoArchiveDirectory(t *testing.T) {
	for _, dir := range []string{"", ".", "..", "../myapp-sdk", "myapp/sdk", "My App-sdk", "sdk\necho unexpected"} {
		t.Run(dir, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schemaVersion":%d,"entities":["posts"],"artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","directory":%q}}}`, SchemaVersion, dir)
			if _, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(raw)}}); err == nil {
				t.Errorf("accepted unsafe Go archive directory %q", dir)
			}
		})
	}
}

func TestReadManifestRejectsNegativeArtifactSize(t *testing.T) {
	body := []byte(`{"schemaVersion":2,"app":"x","entities":["item"],"schemaHash":"sha256:ab","artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","bytes":-1,"directory":"x-sdk"}}}`)
	if _, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: body}}); err == nil {
		t.Fatal("accepted negative artifact size")
	}
}

func TestReadManifestRejectsEmptyEntities(t *testing.T) {
	for name, mf := range map[string]string{
		"empty entities":   `{"schemaVersion":2,"app":"x","entities":[],"schemaHash":"sha256:ab","artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","bytes":2}}}`,
		"omitted entities": `{"schemaVersion":2,"app":"x","schemaHash":"sha256:ab","artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","bytes":2}}}`,
	} {
		if _, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(mf)}}); err == nil {
			t.Errorf("CONTRACT: %s manifest passed ReadManifest", name)
		}
	}
}

func TestReadManifestSources(t *testing.T) {
	const art = `"artifacts":{"go":{"file":"sdk-go.zip","sha256":"ab","directory":"app-sdk"}}`
	for name, tc := range map[string]struct {
		raw string
		ok  bool
	}{
		"openapi":               {`{"schemaVersion":2,"source":"openapi","entities":[],` + art + `}`, true},
		"openapi null entities": {`{"schemaVersion":2,"source":"openapi","entities":null,` + art + `}`, true},
		"openapi with entities": {`{"schemaVersion":2,"source":"openapi","entities":["posts"],` + art + `}`, false},
		"entities":              {`{"schemaVersion":2,"entities":["posts"],` + art + `}`, true},
		"entities missing":      {`{"schemaVersion":2,"entities":[],` + art + `}`, false},
		"unknown source":        {`{"schemaVersion":2,"source":"graphql","entities":[],` + art + `}`, false},
	} {
		m, err := ReadManifest(fstest.MapFS{ManifestFile: {Data: []byte(tc.raw)}})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", name, err, tc.ok)
		}
		if err == nil && strings.Contains(tc.raw, "openapi") && m.Source != SourceOpenAPI {
			t.Errorf("%s: source %q", name, m.Source)
		}
	}
}

func TestOpenAPIHashIsCanonical(t *testing.T) {
	a, err := OpenAPIHash([]byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"operationId":"a"}}},"n":1.0}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenAPIHash([]byte("{\n  \"paths\": {\"/a\": {\"get\": {\"operationId\": \"a\"}}},\n  \"n\": 1,\n  \"openapi\": \"3.1.0\"\n}\n"))
	if err != nil || a != b || !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("reformatting moved hash: %s vs %s (%v)", a, b, err)
	}
	if c, err := OpenAPIHash([]byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"operationId":"b"}}},"n":1}`)); err != nil || c == a {
		t.Fatalf("renamed operation kept hash: %v", err)
	}
	for _, bad := range []string{``, `{`, `{"a":1}{}`, `{"a":1,"a":2}`} {
		if _, err := OpenAPIHash([]byte(bad)); err == nil {
			t.Errorf("%q hashed", bad)
		}
	}
}

func TestExampleHost(t *testing.T) {
	for input, want := range map[string]string{
		"":                       "https://your-app.example.com",
		"https://app.test/path/": "https://app.test/path",
		"https://app.test///":    "https://app.test",
	} {
		if got := ExampleHost(input); got != want {
			t.Errorf("ExampleHost(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRegistryNamedConfigsSkipsUnknown(t *testing.T) {
	reg := &versionedTestRegistry{ents: []*entity.Entity{entity.Define("posts", postsConfig())}}
	if named := RegistryNamedConfigs(reg, []string{"posts", "gone"}); len(named) != 1 || named[0].Name != "posts" {
		t.Fatalf("unexpected configs: %+v", named)
	}
}
