package gzembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
	"testing/fstest"
)

func assertPanics(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("%s: expected panic, returned normally", label)
		}
	}()
	fn()
}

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
	gz := buf.Bytes()
	if got := Bytes(gz); !bytes.Equal(got, []byte(want)) {
		t.Fatalf("Bytes() = %q, want %q", got, want)
	}
	if got := String(gz); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}

	corruptCases := []struct {
		name string
		data []byte
	}{
		{name: "not-gzip", data: []byte("plain text, not gzip")},
		{name: "truncated-gzip", data: gz[:len(gz)-4]},
	}
	for _, tc := range corruptCases {
		assertPanics(t, "Bytes/"+tc.name, func() { _ = Bytes(tc.data) })
		assertPanics(t, "String/"+tc.name, func() { _ = String(tc.data) })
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
	if got := tfs.MustStringOne("sub/b.txt"); got != "beta" {
		t.Fatalf("cold MustStringOne() = %q, want %q", got, "beta")
	}
	batch, err := tfs.ReadBatch("a.txt", "sub/deep/c.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(batch["a.txt"]) != "alpha" || string(batch["sub/deep/c.txt"]) != "gamma" {
		t.Fatalf("cold ReadBatch() = %q", batch)
	}
	if err := fstest.TestFS(tfs, "a.txt", "sub/b.txt", "sub/deep/c.txt"); err != nil {
		t.Fatal(err)
	}
	if got := tfs.MustString("sub/b.txt"); got != "beta" {
		t.Fatalf("MustString() = %q, want %q", got, "beta")
	}
	if got := tfs.MustStringOne("sub/deep/c.txt"); got != "gamma" {
		t.Fatalf("warm MustStringOne() = %q, want %q", got, "gamma")
	}
}
