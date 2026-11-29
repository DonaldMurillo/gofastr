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
