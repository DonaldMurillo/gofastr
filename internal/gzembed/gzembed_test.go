package gzembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
	"testing/fstest"
)

func TestBytesAndString(t *testing.T) {
	want := "hello compressed world\n"
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(want)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if got := String(buf.Bytes()); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestTarFSConformance(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	entries := map[string]string{
		"a.txt":          "alpha",
		"sub/b.txt":      "beta",
		"sub/deep/c.txt": "gamma",
	}
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	tfs := &TarFS{Data: buf.Bytes()}
	if err := fstest.TestFS(tfs, "a.txt", "sub/b.txt", "sub/deep/c.txt"); err != nil {
		t.Fatal(err)
	}
	if got := tfs.MustString("sub/b.txt"); got != "beta" {
		t.Fatalf("MustString() = %q, want %q", got, "beta")
	}
}
