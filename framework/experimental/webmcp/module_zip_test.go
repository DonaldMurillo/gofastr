package webmcp

import (
	"archive/zip"
	"bytes"
	"go/build"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"
)

// TestModuleZipRetainsEmbeddedFiles guards against placing //go:embed targets
// (or the vendored polyfill license) under a path that golang.org/x/mod/zip strips.
//
//gofastr:test-reads /go.mod vendor/
func TestModuleZipRetainsEmbeddedFiles(t *testing.T) {
	goModBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "go.mod"))
	must(t, err)
	mf, err := modfile.ParseLax("go.mod", goModBytes, nil)
	if err != nil || mf.Module == nil {
		t.Fatalf("parse go.mod: %v", err)
	}
	pkgDir, err := os.Getwd()
	must(t, err)
	const pkgRel = "framework/experimental/webmcp"
	zipFiles := buildPackageModuleZip(t, mf.Module.Mod.Path, pkgRel, pkgDir, goModBytes)
	rels := append(packageEmbedFiles(t, pkgDir), "vendor/polyfill.js", "vendor/LICENSE")
	for _, rel := range rels {
		wantPath := path.Join(pkgRel, rel)
		zf, ok := zipFiles[wantPath]
		if !ok {
			t.Errorf("omitted from module zip: %s", wantPath)
			continue
		}
		assertZipFileMatchesDisk(t, zf, filepath.Join(pkgDir, filepath.FromSlash(rel)))
	}
}

func buildPackageModuleZip(t *testing.T, modPath, pkgRel, pkgDir string, goModBytes []byte) map[string]*zip.File {
	t.Helper()
	tmpRoot := t.TempDir()
	must(t, os.WriteFile(filepath.Join(tmpRoot, "go.mod"), goModBytes, 0o644))
	must(t, copyTree(pkgDir, filepath.Join(tmpRoot, filepath.FromSlash(pkgRel))))
	mv := module.Version{Path: modPath, Version: "v0.0.0-test"}
	var buf bytes.Buffer
	must(t, modzip.CreateFromDir(&buf, mv, tmpRoot))
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	must(t, err)
	prefix, out := modPath+"@"+mv.Version+"/", make(map[string]*zip.File, len(zr.File))
	for _, zf := range zr.File {
		out[strings.TrimPrefix(zf.Name, prefix)] = zf
	}
	return out
}

func packageEmbedFiles(t *testing.T, pkgDir string) []string {
	t.Helper()
	bp, err := build.Default.ImportDir(pkgDir, 0)
	must(t, err)
	if len(bp.EmbedPatterns) == 0 {
		t.Fatal("expected //go:embed patterns in package webmcp, found none")
	}
	pkgFS, seen := os.DirFS(pkgDir), map[string]bool{}
	var out []string
	for _, raw := range bp.EmbedPatterns {
		matches, err := fs.Glob(pkgFS, strings.TrimPrefix(raw, "all:"))
		must(t, err)
		for _, m := range matches {
			must(t, fs.WalkDir(pkgFS, m, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && !seen[p] {
					seen[p], out = true, append(out, p)
				}
				return err
			}))
		}
	}
	if len(out) == 0 {
		t.Fatal("resolved zero embedded files for package webmcp")
	}
	return out
}

func assertZipFileMatchesDisk(t *testing.T, zf *zip.File, diskPath string) {
	t.Helper()
	want, err := os.ReadFile(diskPath)
	must(t, err)
	rc, err := zf.Open()
	must(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	must(t, err)
	if !bytes.Equal(got, want) {
		t.Errorf("zip entry %s differs from %s (%d vs %d bytes)", zf.Name, diskPath, len(got), len(want))
	}
}

func copyTree(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
}
