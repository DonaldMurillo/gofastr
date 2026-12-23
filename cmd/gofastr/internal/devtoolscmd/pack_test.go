package devtoolscmd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func unzip(t *testing.T, path string) map[string][]byte {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	out := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if out[f.Name], err = io.ReadAll(r); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestZipHoldsTheExtension(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a.zip"), filepath.Join(dir, "b.zip")
	if code, out := run(t, "--zip="+first, "--version=v1.2.3"); code != -1 || !strings.Contains(out, first) {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
	if code, out := run(t, "--zip", second, "--version", "1.2.3"); code != -1 {
		t.Fatalf("exit %d, output:\n%s", code, out)
	}
	a, errA := os.ReadFile(first)
	b, errB := os.ReadFile(second)
	if errA != nil || errB != nil || !bytes.Equal(a, b) {
		t.Errorf("two zips of one version differ (%v, %v)", errA, errB)
	}

	files, err := extensionFiles("v1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	got := unzip(t, first)
	if len(got) != len(files) {
		t.Errorf("the zip holds %d files, want %d", len(got), len(files))
	}
	for _, f := range files {
		if !bytes.Equal(got[f.name], f.body) {
			t.Errorf("%s is missing at the zip's root or differs from the unpacked extension's", f.name)
		}
	}
	var m manifest
	if err := json.Unmarshal(got["manifest.json"], &m); err != nil || m.Version != "1.2.3" {
		t.Errorf("manifest version %q, %v", m.Version, err)
	}
	if len(m.Description) > 132 {
		t.Errorf("the description is %d characters, and the Chrome Web Store takes 132", len(m.Description))
	}
}

func TestIconsHaveTheSizesTheManifestSays(t *testing.T) {
	icons, sizes, err := iconFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []string{"16", "32", "48", "128"} {
		i := slices.IndexFunc(icons, func(f file) bool { return f.name == sizes[size] })
		if i < 0 {
			t.Errorf("no icon of %s pixels", size)
			continue
		}
		icon, err := png.DecodeConfig(bytes.NewReader(icons[i].body))
		if err != nil || strconv.Itoa(icon.Width) != size || icon.Height != icon.Width {
			t.Errorf("%s is %dx%d, %v", icons[i].name, icon.Width, icon.Height, err)
		}
	}
	store, err := png.Decode(bytes.NewReader(icons[len(icons)-1].body))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, margin := store.At(15, 64).RGBA()
	_, _, _, tile := store.At(18, 64).RGBA()
	if margin != 0 || tile == 0 {
		t.Errorf("the store icon has alpha %d in its 16-pixel margin and %d in its tile", margin, tile)
	}
}

func TestZipRefusesWhatNoStoreTakes(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, file, version, want string }{
		{"a development build", "a.zip", "dev", `"dev" is not a release version`},
		{"a pseudo-version", "a.zip", "v0.0.0-20261222000000-abcdef", "not a release version"},
		{"a commit after a release", "a.zip", "v0.102.1-0.20261223023531-2f3194aae115", "not a release version"},
		{"a release with local changes", "a.zip", "v0.102.0+dirty", "not a release version"},
		{"half a version", "a.zip", "v1.2", "not a release version"},
		{"text after the version", "a.zip", "v1.2.3x", "not a release version"},
		{"another file type", "main.go", "v1.2.3", "ends in .zip"},
	} {
		if code, out := run(t, "--zip="+filepath.Join(dir, tc.file), "--version="+tc.version); code != 2 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d, output:\n%s", tc.name, code, out)
		}
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("a refusal wrote %v", got)
	}
}
