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
// (or the vendored polyfill license) under a path that golang.org/x/mod/zip
// omits when packaging a release archive for proxy.golang.org — in particular,
// subdirectories under vendor/ are treated as vendored Go packages and stripped.
//
//gofastr:test-reads /go.mod vendor/
func TestModuleZipRetainsEmbeddedFiles(t *testing.T) {
	goModPath := filepath.Join("..", "..", "..", "go.mod")
	goModBytes, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatalf("read repo go.mod: %v", err)
	}
	mf, err := modfile.ParseLax("go.mod", goModBytes, nil)
	if err != nil || mf.Module == nil {
		t.Fatalf("parse repo go.mod: %v", err)
	}
	modPath := mf.Module.Mod.Path

	pkgDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	const pkgRel = "framework/experimental/webmcp"

	// Mirror go.mod and this package into a temporary module root so
	// modzip.CreateFromDir runs the exact rules (including the Go version in
	// go.mod) that proxy.golang.org and `go` apply when creating a module zip.
	tmpRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpRoot, "go.mod"), goModBytes, 0o644); err != nil {
		t.Fatalf("stage go.mod: %v", err)
	}
	if err := copyTree(pkgDir, filepath.Join(tmpRoot, filepath.FromSlash(pkgRel))); err != nil {
		t.Fatalf("stage package tree: %v", err)
	}

	mv := module.Version{Path: modPath, Version: "v0.0.0-test"}
	var buf bytes.Buffer
	if err := modzip.CreateFromDir(&buf, mv, tmpRoot); err != nil {
		t.Fatalf("modzip.CreateFromDir: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("open module zip: %v", err)
	}

	prefix := modPath + "@" + mv.Version + "/"
	zipFiles := make(map[string]*zip.File, len(zr.File))
	for _, zf := range zr.File {
		zipFiles[strings.TrimPrefix(zf.Name, prefix)] = zf
	}

	bp, err := build.Default.ImportDir(pkgDir, 0)
	if err != nil {
		t.Fatalf("build.ImportDir: %v", err)
	}
	if len(bp.EmbedPatterns) == 0 {
		t.Fatal("expected //go:embed patterns in package webmcp, found none")
	}

	embedded := resolveEmbedPatterns(t, pkgDir, bp.EmbedPatterns)
	if len(embedded) == 0 {
		t.Fatal("resolved zero embedded files for package webmcp")
	}
	for _, rel := range embedded {
		wantPath := path.Join(pkgRel, rel)
		zf, ok := zipFiles[wantPath]
		if !ok {
			t.Errorf("embedded file %s was omitted from the module zip", wantPath)
			continue
		}
		assertZipFileMatchesDisk(t, zf, filepath.Join(pkgDir, filepath.FromSlash(rel)))
	}

	for _, extra := range []string{"vendor/polyfill.js", "vendor/LICENSE"} {
		wantPath := path.Join(pkgRel, extra)
		zf, ok := zipFiles[wantPath]
		if !ok {
			t.Errorf("required asset %s was omitted from the module zip", wantPath)
			continue
		}
		assertZipFileMatchesDisk(t, zf, filepath.Join(pkgDir, filepath.FromSlash(extra)))
	}
}

func resolveEmbedPatterns(t *testing.T, pkgDir string, patterns []string) []string {
	t.Helper()
	pkgFS := os.DirFS(pkgDir)
	seen := make(map[string]bool)
	var out []string
	for _, raw := range patterns {
		pat := strings.TrimPrefix(raw, "all:")
		matches, err := fs.Glob(pkgFS, pat)
		if err != nil {
			t.Fatalf("glob embed pattern %q: %v", raw, err)
		}
		for _, m := range matches {
			err := fs.WalkDir(pkgFS, m, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk embed match %q: %v", m, err)
			}
		}
	}
	return out
}

func assertZipFileMatchesDisk(t *testing.T, zf *zip.File, diskPath string) {
	t.Helper()
	want, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read %s: %v", diskPath, err)
	}
	rc, err := zf.Open()
	if err != nil {
		t.Fatalf("open zip entry %s: %v", zf.Name, err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read zip entry %s: %v", zf.Name, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("zip entry %s bytes differ from %s (%d vs %d bytes)", zf.Name, diskPath, len(got), len(want))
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
