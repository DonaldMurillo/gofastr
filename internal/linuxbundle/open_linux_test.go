//go:build linux && (amd64 || arm64)

package linuxbundle_test

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle/linuxbundletest"
)

func TestOpenRefusesABadPayload(t *testing.T) {
	spec := linuxbundletest.Default("1.0.0")
	elf := linuxbundletest.ELF(spec.Arch, "")
	outside := append([]byte(nil), elf...)
	binary.LittleEndian.PutUint64(outside[24:], 0x500000) // entry past the one PF_X segment
	noexec := append([]byte(nil), elf...)
	binary.LittleEndian.PutUint32(noexec[64+4:], 4) // PF_R only
	for name, exe := range map[string][]byte{"an entry point outside the executable segment": outside, "no executable segment": noexec} {
		t.Run(name, func(t *testing.T) {
			dir := linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.EntriesWithExecutable(spec, exe))
			if b, err := linuxbundle.Open(dir, false, true); err == nil {
				b.Close()
				t.Fatal("Open accepted the executable")
			}
		})
	}
	for name, icon := range map[string][]byte{"an icon wider than 4096": linuxbundletest.PNGSized(4097, 1), "an icon taller than 4096": linuxbundletest.PNGSized(1, 4097), "an icon that is not a PNG": []byte("GIF89a")} {
		t.Run(name, func(t *testing.T) {
			dir := linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.EntriesWithIcon(spec, icon))
			if b, err := linuxbundle.Open(dir, false, true); err == nil {
				b.Close()
				t.Fatal("Open accepted the icon")
			}
		})
	}
	t.Run("a 4096 pixel icon is accepted", func(t *testing.T) {
		dir := linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.EntriesWithIcon(spec, linuxbundletest.PNGSized(4096, 1)))
		b, err := linuxbundle.Open(dir, false, true)
		if err != nil {
			t.Fatal(err)
		}
		b.Close()
	})
}

func TestOpenInstalledRefusesAChangedInstallation(t *testing.T) {
	spec := linuxbundletest.Default("1.0.0")
	launcher, desktopEntry := []byte("l"), []byte("d")
	chmod := func(rel string, mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, rel), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := map[string]func(*testing.T, string){
		"the directory open to others":   chmod(".", 0o755),
		"bin open to others":             chmod("bin", 0o755),
		"the manifest readable by all":   chmod(linuxbundle.ManifestName, 0o644),
		"the receipt readable by all":    chmod(linuxbundle.ReceiptName, 0o644),
		"a payload file readable by all": chmod("README.txt", 0o644),
		"a receipt naming another app": func(t *testing.T, dir string) {
			linuxbundletest.RewriteReceipt(t, dir, linuxbundle.NewReceipt("dev.gofastr.other", linuxbundletest.InstalledManifest(t, dir), launcher, desktopEntry))
		},
		"a receipt for another manifest": func(t *testing.T, dir string) {
			linuxbundletest.RewriteReceipt(t, dir, linuxbundle.NewReceipt(spec.ID, []byte("{}"), launcher, desktopEntry))
		},
		"a receipt with an unknown field": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, linuxbundle.ReceiptName), []byte(`{"schema_version":1,"extra":true}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			dir := linuxbundletest.Install(t, filepath.Join(t.TempDir(), "apps"), spec, launcher, desktopEntry)
			change(t, dir)
			if b, _, err := linuxbundle.OpenInstalled(dir, spec.ID); err == nil {
				b.Close()
				t.Fatal("OpenInstalled accepted it")
			}
		})
	}
	t.Run("an installation opened under another id", func(t *testing.T) {
		dir := linuxbundletest.Install(t, filepath.Join(t.TempDir(), "apps"), spec, launcher, desktopEntry)
		if b, _, err := linuxbundle.OpenInstalled(dir, "dev.gofastr.other"); err == nil {
			b.Close()
			t.Fatal("OpenInstalled accepted another app's id")
		}
	})
	t.Run("an unchanged installation", func(t *testing.T) {
		dir := linuxbundletest.Install(t, filepath.Join(t.TempDir(), "apps"), spec, launcher, desktopEntry)
		b, r, err := linuxbundle.OpenInstalled(dir, spec.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		if r.LauncherSHA256 != linuxbundle.Digest(launcher) {
			t.Fatal("receipt does not carry the launcher digest")
		}
	})
}

// withTools is a bundle that ships a helper program and a data file.
func withTools(version string) linuxbundletest.Spec {
	spec := linuxbundletest.Default(version)
	spec.Resources = []linuxbundletest.Entry{
		{Name: "resources/tools/bin/cc", Mode: 0o755, Data: []byte("#!/bin/sh\necho " + version + "\n")},
		{Name: "resources/tools/lib/a.h", Mode: 0o644, Data: []byte("a")},
	}
	return spec
}

func TestOpenAcceptsOnlyResourcesBesideThePayload(t *testing.T) {
	entry := func(name string, mode int64) linuxbundletest.Entry {
		return linuxbundletest.Entry{Name: name, Mode: mode, Data: []byte("x")}
	}
	open := func(t *testing.T, resources ...linuxbundletest.Entry) error {
		t.Helper()
		spec := linuxbundletest.Default("1.0.0")
		spec.Resources = resources
		b, err := linuxbundle.Open(linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.Entries(spec)), false, true)
		if err == nil {
			b.Close()
		}
		return err
	}
	for _, ok := range []linuxbundletest.Entry{entry("resources/a", 0o644), entry("resources/deep/er/tool", 0o755), entry("resources/manifest.json", 0o644)} {
		if err := open(t, ok); err != nil {
			t.Errorf("%s: %v", ok.Name, err)
		}
	}
	for _, bad := range []linuxbundletest.Entry{entry("extra.txt", 0o644), entry("bin/tool", 0o755), entry("other/a", 0o644), entry("resources", 0o644), entry("resources/a", 0o600), entry("resources/a\nb", 0o644)} {
		if err := open(t, bad); err == nil {
			t.Errorf("%q at %o: accepted", bad.Name, bad.Mode)
		}
	}
	for name, change := range map[string]func(dir string) error{
		"an unlisted folder": func(dir string) error { return os.Mkdir(filepath.Join(dir, "resources", "empty"), 0o700) },
		"an unlisted file": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "resources", "tools", "extra"), nil, 0o600)
		},
		"a changed helper": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "resources", "tools", "bin", "cc"), []byte("evil"), 0o600)
		},
		"a missing helper": func(dir string) error { return os.Remove(filepath.Join(dir, "resources", "tools", "bin", "cc")) },
	} {
		dir := linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.Entries(withTools("1.0.0")))
		if err := change(dir); err != nil {
			t.Fatal(err)
		}
		if b, err := linuxbundle.Open(dir, false, true); err == nil {
			b.Close()
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOpenNeedsEveryFixedFile(t *testing.T) {
	spec := withTools("1.0.0")
	entries := linuxbundletest.Entries(spec)
	for i, e := range entries {
		if e.Name == linuxbundle.ManifestName {
			continue
		}
		var m linuxbundle.Manifest
		if err := json.Unmarshal(entries[len(entries)-1].Data, &m); err != nil {
			t.Fatal(err)
		}
		short, err := linuxbundle.WithManifest(m, slices.Delete(slices.Clone(entries[:len(entries)-1]), i, i+1))
		if err != nil {
			t.Fatal(err)
		}
		b, err := linuxbundle.Open(linuxbundletest.WriteSource(t, t.TempDir(), short), false, true)
		if err == nil {
			b.Close()
		}
		if optional := strings.HasPrefix(e.Name, "resources/"); (err == nil) != optional {
			t.Errorf("a bundle without %s: %v", e.Name, err)
		}
	}
}

// populated installs spec's bundle in a new directory with Populate and
// answers what it created, in order, the receipt last.
func populated(t *testing.T, spec linuxbundletest.Spec) (dest *os.Root, created []string) {
	t.Helper()
	src, err := linuxbundle.Open(linuxbundletest.WriteSource(t, t.TempDir(), linuxbundletest.Entries(spec)), false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if dest, err = os.OpenRoot(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dest.Close() })
	if created, err = linuxbundle.Populate(src, dest); err != nil {
		t.Fatal(err)
	}
	if err := linuxbundle.WriteReceipt(dest, linuxbundle.NewReceipt(spec.ID, src.RawManifest, nil, nil)); err != nil {
		t.Fatal(err)
	}
	return dest, append(created, linuxbundle.ReceiptName)
}

func TestPopulateWritesResourcesOwnerOnly(t *testing.T) {
	spec := withTools("1.0.0")
	dest, created := populated(t, spec)
	openInstalled := func() error {
		b, _, err := linuxbundle.OpenInstalled(dest.Name(), spec.ID)
		if err == nil {
			b.Close()
		}
		return err
	}
	if err := openInstalled(); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"resources", "resources/tools", "resources/tools/bin"} {
		opened := dest.Chmod(folder, 0o755)
		if openInstalled() == nil {
			t.Errorf("%s open to others: accepted", folder)
		}
		if err := errors.Join(opened, dest.Chmod(folder, 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Backward(created) {
		if err := dest.Remove(name); err != nil {
			t.Fatalf("removing what Populate created, last first: %v", err)
		}
	}
}

func TestManifestSizeIsCheckedWhenBuilding(t *testing.T) {
	spec := linuxbundletest.Default("1.0.0")
	entries := linuxbundletest.Entries(spec)
	entries = entries[:len(entries)-1]
	for i := range linuxbundle.MaxManifest / 400 {
		entries = append(entries, linuxbundletest.Entry{Name: fmt.Sprintf("resources/%0240d", i), Mode: 0o644})
	}
	if _, err := linuxbundle.WithManifest(linuxbundle.Manifest{ID: spec.ID}, entries); err == nil {
		t.Fatal("built a manifest Open refuses")
	}
}

// onlyOwnerWrites is false where this user has no private group, which is what
// makes the 0775 folders of Ubuntu safe.
func onlyOwnerWrites(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileperm.OnlyOwnerWrites(path, info)
}

func directoryMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func refusesDirectory(t *testing.T, name string) {
	t.Helper()
	if root, err := linuxbundle.OpenDirectory(name, true); err == nil {
		root.Close()
		t.Fatalf("OpenDirectory accepted %s", name)
	}
}

func acceptsDirectory(t *testing.T, name string) {
	t.Helper()
	root, err := linuxbundle.OpenDirectory(name, true)
	if err != nil {
		t.Fatalf("OpenDirectory refused %s: %v", name, err)
	}
	root.Close()
}

func TestOpenDirectoryRefusesAnUnsafeChain(t *testing.T) {
	t.Run("a symlink in the chain", chainWithSymlink)
	t.Run("a file in the chain", chainWithFile)
	t.Run("a writable ancestor without the sticky bit", chainWithWritableAncestor)
	t.Run("a sticky final directory writable by others", chainWithStickyLeaf)
	t.Run("missing parts are created owner-only and existing modes kept", chainWithMissingParts)
	t.Run("a missing directory is not created without create", chainNotCreated)
}

func chainWithSymlink(t *testing.T) {
	base, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	refusesDirectory(t, filepath.Join(base, "link", "apps"))
	if _, err := os.Lstat(filepath.Join(target, "apps")); !os.IsNotExist(err) {
		t.Fatalf("created through the symlink: %v", err)
	}
}

func chainWithFile(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refusesDirectory(t, filepath.Join(base, "file", "apps"))
}

func chainWithWritableAncestor(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, perm := range []os.FileMode{0o777, 0o757, 0o775} {
		if err := os.Chmod(shared, perm); err != nil {
			t.Fatal(err)
		}
		if perm == 0o775 && onlyOwnerWrites(t, shared) {
			acceptsDirectory(t, filepath.Join(shared, "apps"))
		} else {
			refusesDirectory(t, filepath.Join(shared, "apps"))
		}
		if got := directoryMode(t, shared); got != perm {
			t.Fatalf("ancestor mode changed to %v", got)
		}
	}
}

func chainWithStickyLeaf(t *testing.T) {
	leaf := filepath.Join(t.TempDir(), "apps")
	if err := os.Mkdir(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(leaf, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	refusesDirectory(t, leaf)
	if got := directoryMode(t, leaf); got != 0o777 {
		t.Fatalf("final directory mode changed to %v", got)
	}
}

func chainWithMissingParts(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := linuxbundle.OpenDirectory(filepath.Join(base, "a", "b"), true)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	for path, want := range map[string]os.FileMode{base: 0o755, filepath.Join(base, "a"): 0o700, filepath.Join(base, "a", "b"): 0o700} {
		if got := directoryMode(t, path); got != want {
			t.Fatalf("%s mode %v want %v", path, got, want)
		}
	}
}

func chainNotCreated(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "apps")
	if root, err := linuxbundle.OpenDirectory(missing, false); err == nil {
		root.Close()
		t.Fatal("opened a missing directory")
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("created without create: %v", err)
	}
}
