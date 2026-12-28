package buildoutput

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestStaticExportNeedsBothRegularAssets(t *testing.T) {
	file := func() *fstest.MapFile { return &fstest.MapFile{Data: []byte("x")} }
	for name, tree := range map[string]fstest.MapFS{
		"runtime only": {"out/__gofastr/runtime.js": file()},
		"css only":     {"out/__gofastr/app.css": file()},
		"css a dir":    {"out/__gofastr/runtime.js": file(), "out/__gofastr/app.css": &fstest.MapFile{Mode: fs.ModeDir}},
	} {
		if StaticExport(tree, "out") {
			t.Errorf("%s: read as an exported site", name)
		}
	}
}

func TestStaticExportPreservesModuleSource(t *testing.T) {
	for _, module := range []bool{false, true} {
		tree := fstest.MapFS{"preview/__gofastr/runtime.js": &fstest.MapFile{Data: []byte("runtime")}, "preview/__gofastr/app.css": &fstest.MapFile{Data: []byte("css")}}
		if module {
			tree["preview/go.mod"] = &fstest.MapFile{Data: []byte("module app")}
		}
		if got := StaticExport(tree, "preview"); got == module {
			t.Errorf("module=%v: StaticExport=%v", module, got)
		}
	}
}
