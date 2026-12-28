package gzembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io/fs"
	"maps"
	"slices"
	"sync"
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

func buildTestTarGZ(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		body := entries[name]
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
	return buf.Bytes()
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
	archive := buildTestTarGZ(t, map[string]string{
		"a.txt":          "alpha",
		"sub/b.txt":      "beta",
		"sub/deep/c.txt": "gamma",
	})
	for _, tc := range []struct {
		name string
		tfs  *TarFS
	}{
		{"Data", &TarFS{Data: archive}},
		{"DataPtr", &TarFS{DataPtr: &archive}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := fstest.TestFS(tc.tfs, "a.txt", "sub/b.txt", "sub/deep/c.txt"); err != nil {
				t.Fatal(err)
			}
			if got := tc.tfs.MustString("sub/b.txt"); got != "beta" {
				t.Fatalf("MustString() = %q, want %q", got, "beta")
			}
		})
	}
}

func TestTarFSCorruptTrailerPanicsRepeatedly(t *testing.T) {
	valid := buildTestTarGZ(t, map[string]string{"a.txt": "alpha"})
	truncated := slices.Clone(valid[:len(valid)-4])
	badCRC := slices.Clone(valid)
	badCRC[len(badCRC)-6] ^= 0xff

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"truncated-trailer", truncated},
		{"corrupt-crc32", badCRC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tfs := &TarFS{Data: tc.data}
			assertPanics(t, tc.name+"/first", func() { _, _ = tfs.ReadFile("a.txt") })
			assertPanics(t, tc.name+"/second", func() { _, _ = tfs.ReadFile("a.txt") })
		})
	}
}

func TestTarFSReadFileMutationIsolationAndMustStringPanics(t *testing.T) {
	archive := buildTestTarGZ(t, map[string]string{"a.txt": "alpha", "sub/b.txt": "beta"})
	tfs := &TarFS{DataPtr: &archive}

	got, err := tfs.ReadFile("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	got[0] = 'X'

	if again := tfs.MustString("a.txt"); again != "alpha" {
		t.Fatalf("mutating ReadFile slice corrupted TarFS: got %q, want alpha", again)
	}
	assertPanics(t, "missing", func() { _ = tfs.MustString("missing.txt") })
	assertPanics(t, "dir", func() { _ = tfs.MustString("sub") })
	assertPanics(t, "invalid", func() { _ = tfs.MustString("../a.txt") })
}

func TestTarFSConcurrentReads(t *testing.T) {
	archive := buildTestTarGZ(t, map[string]string{"a.txt": "alpha", "sub/b.txt": "beta"})
	tfs := &TarFS{DataPtr: &archive}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := tfs.MustString("a.txt"); got != "alpha" {
				t.Errorf("MustString(a.txt) = %q", got)
			}
			b, err := tfs.ReadFile("sub/b.txt")
			if err != nil || string(b) != "beta" {
				t.Errorf("ReadFile(sub/b.txt) = %q, %v", b, err)
			}
			entries, err := fs.ReadDir(tfs, "sub")
			if err != nil || len(entries) != 1 {
				t.Errorf("ReadDir(sub) = %v, %v", entries, err)
			}
			if _, err := fs.Stat(tfs, "a.txt"); err != nil {
				t.Errorf("Stat(a.txt) = %v", err)
			}
		}()
	}
	wg.Wait()
}
