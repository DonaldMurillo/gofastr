package appspec

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDirSpecErrorNamesTheFragment(t *testing.T) {
	for _, tc := range []struct{ bad, want string }{
		{"app:\n  name: Shop\n   module: x\n", "unexpected indentation"},
		{"entities:\n  - name: posts\n    feilds: []\n", `unknown key "feilds"`},
	} {
		dir := writeSpecDir(t, map[string]string{
			"00-app.yml":   "app:\n  name: Shop\n  module: example.com/shop\n",
			"10-posts.yml": tc.bad,
			"20-more.yml":  "entities:\n  - name: tags\n    fields:\n      - name: label\n        type: string\n",
		})
		_, err := LoadAppSpec(dir)
		assertErrContains(t, err, "LoadAppSpec(dir)", "10-posts.yml", tc.want)
	}
}

func TestDirMergeFollowsASharedFragment(t *testing.T) {
	shared := writeSpecDir(t, map[string]string{"posts.yml": "entities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n"})
	dir := writeSpecDir(t, map[string]string{"app.yml": "app:\n  name: Shop\n  module: example.com/shop\n"})
	if err := os.Symlink(filepath.Join(shared, "posts.yml"), filepath.Join(dir, "posts.yml")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	bp, err := LoadAppSpec(dir)
	if err != nil || len(bp.Entities) != 1 {
		t.Fatalf("entities=%v err=%v, want the linked file's posts", bp.Entities, err)
	}
}
func TestDirMergePreservesSeedFromEveryFile(t *testing.T) {
	dir := writeSpecDir(t, map[string]string{
		"a.yml": "app:\n  name: Demo\n  module: ex.com/demo\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\nseed:\n  - entity: posts\n    rows:\n      - title: seeded post\n",
		"b.yml": "entities:\n  - name: tags\n    fields:\n      - name: label\n        type: string\nseed:\n  - entity: tags\n    rows:\n      - label: seeded tag\n",
	})
	bp, err := LoadAppSpecPath(dir, false)
	if err != nil {
		t.Fatalf("dir merge: %v", err)
	}
	if len(bp.Seed) != 2 {
		t.Fatalf("want 2 seed entities, got %d (%+v)", len(bp.Seed), bp.Seed)
	}
	entities := map[string]bool{}
	for _, s := range bp.Seed {
		entities[s.Entity] = true
	}
	if !entities["posts"] || !entities["tags"] {
		t.Fatalf("directory merge lost a seed entity: got %v", entities)
	}
}

func TestDirMergeKeepsAppKeysAndHooks(t *testing.T) {
	dir := writeSpecDir(t, map[string]string{
		"00-app.yml":   "app:\n  name: Demo\n  module: ex.com/demo\n  api_prefix: \"\"\n  auth:\n    enabled: true\n    dev_mode: false\n",
		"10-theme.yml": "app:\n  theme:\n    primary: \"#112233\"\n",
		"20-hooks.yml": "entities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\nhooks:\n  - id: check_title\n    entity: posts\n    when: before_create\n    handler: CheckTitle\n",
	})
	bp, err := LoadAppSpecPath(dir, false)
	if err != nil {
		t.Fatalf("dir merge: %v", err)
	}
	if bp.App.Name != "Demo" || bp.App.Module != "ex.com/demo" || !bp.App.Auth.Enabled || bp.App.Auth.DevMode || bp.App.APIPrefix != "" || bp.App.Theme["primary"] != "#112233" {
		t.Fatalf("app lost fields: %+v", bp.App)
	}
	if len(bp.Hooks) != 1 || bp.Hooks[0].Handler != "CheckTitle" {
		t.Fatalf("hooks lost: %+v", bp.Hooks)
	}
}

func TestDirMergeRefusesAppKeyInTwoFiles(t *testing.T) {
	dir := writeSpecDir(t, map[string]string{
		"00-app.yml":   "app:\n  name: Demo\n  auth:\n    enabled: true\n",
		"10-other.yml": "app:\n  auth:\n    enabled: false\n",
	})
	_, err := LoadAppSpecPath(dir, false)
	assertErrContains(t, err, "LoadAppSpecPath", "app.auth.enabled", "00-app.yml", "10-other.yml")
}

func TestMergeAppSpecsAppendsEverySlice(t *testing.T) {
	var b AppSpec
	bv := reflect.ValueOf(&b).Elem()
	var sliceNames []string
	for i := 0; i < bv.NumField(); i++ {
		f := bv.Type().Field(i)
		if !f.IsExported() || f.Type.Kind() != reflect.Slice {
			continue
		}
		field := bv.Field(i)
		if !field.CanSet() {
			t.Fatalf("field %s not settable", f.Name)
		}
		field.Set(reflect.MakeSlice(f.Type, 1, 1))
		sliceNames = append(sliceNames, f.Name)
	}
	mv := reflect.ValueOf(MergeAppSpecs(AppSpec{}, b))
	for _, name := range sliceNames {
		if got := mv.FieldByName(name).Len(); got != 1 {
			t.Errorf("MergeAppSpecs dropped %s: len %d", name, got)
		}
	}
}
