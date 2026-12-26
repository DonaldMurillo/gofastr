package desktopcmd

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func buildFeedArchive(t *testing.T, dir string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, e := range map[string]struct {
		content []byte
		mode    fs.FileMode
	}{
		"Notes.app/":                     {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/":            {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/":      {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/Notes": {[]byte("#!binary"), 0o755},
		"Notes.app/Contents/Info.plist": {renderInfoPlist(infoPlistValues{
			Name: "Notes", DisplayName: "Notes", Identifier: "dev.gofastr.notes",
			Executable: "Notes", ShortVersion: "1.2.0", Version: "1.2.0",
		}), 0o644},
	} {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		w := must(zw.CreateHeader(hdr))(t)
		if e.content != nil {
			must(w.Write(e.content))(t)
		}
	}
	noErr(t, zw.Close())
	p := filepath.Join(dir, "Notes-1.2.0.zip")
	writeFileMode(t, p, buf.Bytes(), 0o600)
	return p
}

func makeKeyAndArchive(t *testing.T) (dir, key, archive string) {
	t.Helper()
	dir = t.TempDir()
	key = filepath.Join(dir, "update.key")
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != -1 {
		t.Fatalf("keygen exited %d", code)
	}
	return dir, key, buildFeedArchive(t, dir)
}

func TestDesktopKeygenWritesPair(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "update.key")
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != -1 {
		t.Fatalf("keygen exited %d", code)
	}
	priv, pub := must(os.ReadFile(key))(t), must(os.ReadFile(key+".pub"))(t)
	if len(priv) != 128 || len(pub) != 64 {
		t.Fatalf("key lengths priv=%d pub=%d", len(priv), len(pub))
	}
	filepermtest.AssertOwnerOnly(t, key, 0o600)
	filepermtest.AssertOwnerOnly(t, key+".pub", 0o600)
	seed := must(hex.DecodeString(string(priv)[:64]))(t)
	if hex.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)) != string(pub) {
		t.Fatal(".pub does not match private key's public half")
	}
}

func TestDesktopKeygenNeedsOutput(t *testing.T) {
	if _, code := verbOutput(t, func() { runDesktopKeygen(nil) }); code != 2 {
		t.Fatalf("keygen without -o exited %d, want 2", code)
	}
}

func TestDesktopKeygenRefusesOverwrite(t *testing.T) {
	key := filepath.Join(t.TempDir(), "update.key")
	writeFileMode(t, key, []byte("existing"), 0o600)
	if out, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != 1 || !strings.Contains(out, "refuses to overwrite") {
		t.Fatalf("exit=%d out=%q", code, out)
	}
}

func TestDesktopKeygenFlagParsing(t *testing.T) {
	if f := parseDesktopKeygenFlags([]string{"-o", "/tmp/k"}); f.out != "/tmp/k" {
		t.Fatalf("out = %q", f.out)
	}
	if f := parseDesktopKeygenFlags([]string{"--out=/tmp/k2"}); f.out != "/tmp/k2" {
		t.Fatalf("out = %q", f.out)
	}
}

func TestDesktopKeygenRefusesSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privilege on Windows")
	}
	for _, tc := range []struct {
		name              string
		linkPub, dangling bool
	}{
		{"live pub link", true, false}, {"dangling pub link", true, true},
		{"live key link", false, false}, {"dangling key link", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkKeygenSymlinkRefusal(t, tc.linkPub, tc.dangling) })
	}
}

func checkKeygenSymlinkRefusal(t *testing.T, linkPub, dangling bool) {
	t.Helper()
	dir := t.TempDir()
	key, target := filepath.Join(dir, "update.key"), filepath.Join(dir, "elsewhere")
	if !dangling {
		writeFileMode(t, target, []byte("keep"), 0o600)
	}
	link := key
	if linkPub {
		link = key + ".pub"
	}
	noErr(t, os.Symlink(target, link))
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != 1 {
		t.Fatalf("keygen exited %d, want 1", code)
	}
	got, err := os.ReadFile(target)
	if (dangling && !os.IsNotExist(err)) || (!dangling && string(got) != "keep") {
		t.Fatalf("keygen touched symlink target: %q %v", got, err)
	}
	if linkPub {
		if _, err := os.Lstat(key); !os.IsNotExist(err) {
			t.Fatal("refused keygen left private key behind")
		}
	}
}

func TestKeygenHelpShortCircuitsLaterArguments(t *testing.T) {
	for _, help := range []string{"--help", "-h"} {
		for _, tail := range [][]string{{"--bogus"}, {"-o"}, {"unexpected"}} {
			path := filepath.Join(t.TempDir(), "update.key")
			args := append([]string{"-o", path, help}, tail...)
			if output, code := verbOutput(t, func() { runDesktopKeygen(args) }); code != 0 || !strings.Contains(output, "Usage: gofastr desktop") {
				t.Errorf("keygen %v exited %d: %s", args, code, output)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("help created a private key: %v", err)
			}
		}
	}
}

func TestKeygenHelpPreservesEarlierFlagErrors(t *testing.T) {
	for _, args := range [][]string{{"--bogus", "--help"}, {"-o", "--help"}} {
		if _, code := verbOutput(t, func() { parseDesktopKeygenFlags(args) }); code != 2 {
			t.Errorf("keygen %v exited %d, want 2", args, code)
		}
	}
}

func TestDesktopFeedWritesVerifiedPair(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	out := filepath.Join(dir, "feed")
	if _, code := verbOutput(t, func() {
		runDesktopFeed([]string{"--key", key, "--version", "1.2.0", "--notes", "What changed", "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes-1.2.0.zip", "-o", out})
	}); code != -1 {
		t.Fatalf("feed exited %d", code)
	}
	manifest, sigFile := must(os.ReadFile(filepath.Join(out, "manifest.json")))(t), must(os.ReadFile(filepath.Join(out, "manifest.json.sig")))(t)
	pub := must(hex.DecodeString(string(must(os.ReadFile(key + ".pub"))(t))))(t)
	sig := must(base64.StdEncoding.DecodeString(string(sigFile)))(t)
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(pub), manifest, sig) {
		t.Fatal("signature did not verify over manifest")
	}
	var m map[string]any
	noErr(t, json.Unmarshal(manifest, &m))
	entry := m["platforms"].(map[string]any)["darwin-arm64"].(map[string]any)
	archiveBytes := must(os.ReadFile(archive))(t)
	sum := sha256.Sum256(archiveBytes)
	if m["version"] != "1.2.0" || m["notes"] != "What changed" || entry["url"] != "https://example.com/Notes-1.2.0.zip" ||
		entry["size"].(float64) != float64(len(archiveBytes)) || entry["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest mismatch: %v", m)
	}
}

func TestDesktopFeedStampsExpiry(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	for name, tc := range map[string]struct {
		flag []string
		days int
	}{"default": {nil, 30}, "one week": {[]string{"--valid-days", "7"}, 7}} {
		out := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		args := append([]string{"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes.zip", "-o", out}, tc.flag...)
		start := time.Now()
		printed, code := verbOutput(t, func() { runDesktopFeed(args) })
		if code != -1 {
			t.Fatalf("%s: feed exited %d: %s", name, code, printed)
		}
		var manifest struct {
			Expires time.Time `json:"expires"`
		}
		noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(out, "manifest.json")))(t), &manifest))
		want := start.Add(time.Duration(tc.days) * 24 * time.Hour)
		if d := manifest.Expires.Sub(want); d < -time.Minute || d > time.Minute {
			t.Errorf("%s: expires %s, want about %s", name, manifest.Expires, want)
		}
		if !strings.Contains(printed, "expires in "+strconv.Itoa(tc.days)+" days") {
			t.Errorf("%s: output missing expiry notice: %s", name, printed)
		}
	}
}

func TestFeedLifetimeFlag(t *testing.T) {
	day := 24 * time.Hour
	for in, want := range map[string]time.Duration{"": 0, "1": day, "30": 30 * day, "365": 365 * day} {
		if got, err := feedLifetime(in); err != nil || got != want {
			t.Errorf("--valid-days %q = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "-1", "366", "1.5", "30d", "nine", "99999999999999999999"} {
		if got, err := feedLifetime(in); err == nil {
			t.Errorf("--valid-days %q accepted as %v", in, got)
		}
	}
}

func TestDesktopFeedRefusesBadInputs(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	out := filepath.Join(dir, "feed")
	base := []string{"--key", key, "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes.zip", "-o", out}
	txt := filepath.Join(dir, "plain.txt")
	writeFileMode(t, txt, []byte("text"), 0o600)
	badZip := filepath.Join(dir, "noapp.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = must(zw.Create("readme.txt"))(t).Write([]byte("hi"))
	noErr(t, zw.Close())
	writeFileMode(t, badZip, buf.Bytes(), 0o600)

	for name, args := range map[string][]string{
		"non-semver version": append(append([]string{}, base...), "--version", "1.2"),
		"bad platform":       {"--key", key, "--version", "1.2.0", "--platform", "darwin arm64", "--archive", archive, "--url", "https://e.com/a.zip", "-o", out},
		"plain http url":     append(append([]string{}, base...), "--version", "1.2.0", "--url", "http://example.com/Notes.zip"),
		"version mismatch":   append(append([]string{}, base...), "--version", "1.3.0"),
		"zero valid-days":    append(append([]string{}, base...), "--version", "1.2.0", "--valid-days", "0"),
		"long valid-days":    append(append([]string{}, base...), "--version", "1.2.0", "--valid-days", "366"),
		"non-zip archive":    {"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", txt, "--url", "https://e.com/a.zip", "-o", out},
		"no app root":        {"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", badZip, "--url", "https://e.com/a.zip", "-o", out},
	} {
		if _, code := verbOutput(t, func() { runDesktopFeed(args) }); code != 1 {
			t.Errorf("%s accepted (exit %d)", name, code)
		}
	}
	if s, code := verbOutput(t, func() { runDesktopFeed([]string{"--key", key}) }); code != 2 || !strings.Contains(s, "--version --platform --archive --url") {
		t.Fatalf("missing-flag feedback = %q, exit %d", s, code)
	}
	if s, code := verbOutput(t, func() { runDesktopFeed(nil) }); code != 2 || !strings.Contains(s, "feed is missing --key --version --platform --archive --url") {
		t.Fatalf("no-flag feedback = %q, exit %d", s, code)
	}
}

func TestDesktopExtraVerbRouting(t *testing.T) {
	if desktopExtraVerb(nil) || desktopExtraVerb([]string{"nope"}) {
		t.Fatal("empty or unknown verb claimed")
	}
	for _, verb := range []string{"keygen", "feed"} {
		if _, code := verbOutput(t, func() { desktopExtraVerb([]string{verb}) }); code != 2 {
			t.Fatalf("%s without flags exited %d, want 2", verb, code)
		}
	}
}

func TestDesktopFeedFlagParsing(t *testing.T) {
	f := parseDesktopFeedFlags([]string{"--key", "k", "--version", "1.2.0", "--notes", "n", "--platform", "darwin-arm64", "--archive", "a.zip", "--url", "https://e.com/a.zip", "-o", "/tmp/feed"})
	if f.key != "k" || f.version != "1.2.0" || f.notes != "n" || f.platform != "darwin-arm64" || f.archive != "a.zip" || f.url != "https://e.com/a.zip" || f.out != "/tmp/feed" {
		t.Fatalf("flags = %+v", f)
	}
	if def := parseDesktopFeedFlags([]string{"--key=k"}); def.out != "." {
		t.Fatalf("default out = %q, want .", def.out)
	}
}
