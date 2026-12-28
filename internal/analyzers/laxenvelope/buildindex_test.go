package laxenvelope

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// _-prefixed directories are scratch space (go build ignores them too), so
// a strict decode there must not credit a type the module never builds.
func TestBuildIndexSkipsUnderscoreDirs(t *testing.T) {
	root := t.TempDir()
	decode := func(typ string) string {
		return "package p\n\nimport (\n\t\"example.test/handler\"\n\t\"example.test/proto\"\n)\n\n" +
			"func f(b []byte) {\n\tvar x proto." + typ + "\n\t_ = handler.UnmarshalStrict(b, &x)\n}\n"
	}
	files := map[string]string{
		"go.mod":        "module example.test\n",
		"pub/p.go":      decode("T"),
		"_scratch/p.go": decode("S"),
		"testdata/p.go": decode("V"),
		"nested/go.mod": "module example.test/nested\n",
		"nested/p.go":   decode("W"),
		"pub/p_test.go": decode("X"),
		// I6: a strict decode that passes options is still indexed.
		"opts/p.go": "package p\n\nimport (\n\t\"example.test/handler\"\n\t\"example.test/proto\"\n)\n\n" +
			"func f(b []byte) {\n\tvar x proto.U\n\t_ = handler.UnmarshalStrict(b, &x, handler.UseNumber())\n}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := buildIndex(root, "example.test").strict
	want := map[string]string{"example.test/proto.T": "example.test/pub", "example.test/proto.U": "example.test/opts"}
	if !maps.Equal(got, want) {
		t.Fatalf("indexed %v, want %v", got, want)
	}
}

func TestBuildIndexWalksLikeSourcewalk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root, outside := t.TempDir(), t.TempDir()
	decode := func(typ string) string {
		return "package p\n\nimport (\n\t\"example.test/handler\"\n\t\"example.test/proto\"\n)\n\n" +
			"func f(b []byte) {\n\tvar x proto." + typ + "\n\t_ = handler.UnmarshalStrict(b, &x)\n}\n"
	}
	files := map[string]string{
		filepath.Join(root, "go.mod"):          "module example.test\n",
		filepath.Join(root, "bin", "p.go"):     decode("B"),
		filepath.Join(root, "build", "p.go"):   decode("D"),
		filepath.Join(root, "tmp", "p.go"):     decode("M"),
		filepath.Join(root, "vendor", "p.go"):  decode("N"),
		filepath.Join(root, ".hidden", "p.go"): decode("H"),
		filepath.Join(outside, "p.go"):         decode("L"),
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	got := buildIndex(root, "example.test").strict
	want := map[string]string{"example.test/proto.L": "example.test/linked"}
	if !maps.Equal(got, want) {
		t.Fatalf("indexed %v, want %v", got, want)
	}
}

func TestBuildIndexResolvesQualifiedNamesPerFunction(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.test\n",
		"p/p.go": "package p\n\nimport (\n\t\"example.test/handler\"\n\t\"example.test/proto\"\n)\n\n" +
			"type Own struct{}\n\n" +
			"func declares() {\n\tvar x proto.T\n\t_ = x\n}\n\n" +
			"func decodes(b []byte, x map[string]any) {\n\t_ = handler.UnmarshalStrict(b, &x)\n}\n\n" +
			"func bare(b []byte) {\n\tvar o Own\n\t_ = handler.UnmarshalStrict(b, &o)\n}\n\n" +
			"func control(b []byte) {\n\tvar z proto.Z\n\t_ = handler.UnmarshalStrict(b, &z)\n}\n\n" +
			"func outer(b []byte) {\n\tvar y proto.Y\n\tf := func() {}\n\tf()\n\t_ = handler.UnmarshalStrict(b, &y)\n}\n\n" +
			"func shadows(b []byte) {\n\tvar w proto.W\n\tg := func(w Own) { _ = handler.UnmarshalStrict(b, &w) }\n\tg(Own{})\n\t_ = w\n}\n\n" +
			"func leaks(b []byte) {\n\th := func(v proto.V) { _ = v }\n\th(proto.V{})\n\tv := make(map[string]any)\n\t_ = handler.UnmarshalStrict(b, &v)\n}\n\n" +
			"func inner(b []byte) {\n\tvar x proto.X\n\tfunc() { _ = handler.UnmarshalStrict(b, &x) }()\n}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := buildIndex(root, "example.test").strict
	want := map[string]string{"example.test/proto.Z": "example.test/p", "example.test/proto.Y": "example.test/p", "example.test/proto.X": "example.test/p"}
	if !maps.Equal(got, want) {
		t.Fatalf("indexed %v, want %v", got, want)
	}
}
