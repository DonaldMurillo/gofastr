package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

func testExpires() string { return time.Now().Add(time.Hour).UTC().Format(time.RFC3339) }

func sampleFeed() Feed {
	return Feed{
		Expires: testExpires(), Version: "1.2.0", Notes: "What changed",
		Platforms: map[string]PlatformEntry{"darwin-arm64": {URL: "https://example.com/Notes-1.2.0.zip", SHA256: strings.Repeat("0", 64), Size: 12}},
	}
}

func testFeed(t *testing.T, f Feed) (manifest, sig []byte, pub ed25519.PublicKey, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, _ = ed25519.GenerateKey(nil)
	manifest, sig, err := SignFeed(f, priv)
	if err != nil {
		t.Fatal(err)
	}
	return manifest, sig, pub, priv
}

func writeKeyFile(t *testing.T, dir string) (keyPath, pubPath string, pub ed25519.PublicKey, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, _ = ed25519.GenerateKey(nil)
	keyPath = filepath.Join(dir, "update.key")
	pubPath = keyPath + ".pub"
	if err := errors.Join(
		os.WriteFile(keyPath, []byte(hex.EncodeToString(priv.Seed())+hex.EncodeToString(pub)), 0o600),
		os.WriteFile(pubPath, []byte(hex.EncodeToString(pub)), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	return keyPath, pubPath, pub, priv
}

func writeArchive(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "Notes-1.2.0.zip")
	if err := os.WriteFile(p, bundleZip(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeExistingFeed(t *testing.T, dir string, manifest, signature []byte) {
	t.Helper()
	for name, data := range map[string][]byte{"manifest.json": manifest, "manifest.json.sig": signature} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFeedPair(t *testing.T, dir string) (manifest, sig []byte) {
	t.Helper()
	m, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(filepath.Join(dir, "manifest.json.sig"))
	if err != nil {
		t.Fatal(err)
	}
	return m, s
}

func parseWrittenFeed(t *testing.T, dir string, pub ed25519.PublicKey) *Feed {
	t.Helper()
	m, s := readFeedPair(t, dir)
	f, err := ParseFeed(m, s, pub, time.Now())
	if err != nil {
		t.Fatalf("ParseFeed failed: %v", err)
	}
	return f
}

func TestParseFeedRoundTrip(t *testing.T) {
	manifest, sig, pub, _ := testFeed(t, sampleFeed())
	f, err := ParseFeed(manifest, sig, pub, time.Now())
	if err != nil || f.Version != "1.2.0" || f.Notes != "What changed" {
		t.Fatalf("feed = %+v, %v", f, err)
	}
	if e, err := f.Select("").Entry("darwin-arm64"); err != nil || e.Size != 12 {
		t.Fatalf("entry = %+v, %v", e, err)
	}
}

func TestParseFeedRejectsBadSignatureBeforeParse(t *testing.T) {
	manifest, sig, pub, _ := testFeed(t, sampleFeed())
	bad := bytes.Clone(manifest)
	bad[0], bad[len(bad)-2] = '{', 'x'
	tampered := bytes.Clone(manifest)
	tampered[len(tampered)-3] = '9'
	_, otherPriv, _ := ed25519.GenerateKey(nil)
	_, wrongSig, err := SignFeed(sampleFeed(), otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ m, s []byte }{
		"corrupt json": {bad, sig},
		"tampered":     {tampered, sig},
		"wrong key":    {manifest, wrongSig},
		"garbage sig":  {manifest, []byte("!!!not base64!!!")},
		"short sig":    {manifest, []byte("QUJDRA==")},
	} {
		if _, err := ParseFeed(tc.m, tc.s, pub, time.Now()); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: err = %v, want ErrBadSignature", name, err)
		}
	}
}

func TestParseFeedRejectsOversizeManifest(t *testing.T) {
	f := sampleFeed()
	f.Notes = strings.Repeat("n", MaxManifestSize)
	manifest, sig, pub, _ := testFeed(t, f)
	if len(manifest) <= MaxManifestSize {
		t.Fatalf("test manifest is %d bytes, need > %d", len(manifest), MaxManifestSize)
	}
	if _, err := ParseFeed(manifest, sig, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("err = %v, want ErrBadManifest", err)
	}
}

func TestParseFeedRejectsBadSemver(t *testing.T) {
	f1 := sampleFeed()
	f1.Version = "1.2"
	f2 := sampleFeed()
	f2.Channels = map[string]Release{"beta": {Version: "beta", Platforms: f2.Platforms}}
	for _, f := range []Feed{f1, f2} {
		m, s, pub, _ := testFeed(t, f)
		if _, err := ParseFeed(m, s, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
			t.Fatalf("err = %v, want ErrBadManifest", err)
		}
	}
}

func TestParseFeedRejectsMissingVersion(t *testing.T) {
	f := sampleFeed()
	f.Version = ""
	m, s, pub, _ := testFeed(t, f)
	if _, err := ParseFeed(m, s, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("err = %v, want ErrBadManifest", err)
	}
}

func TestFeedSelectPrefersChannelWhenPresent(t *testing.T) {
	f := sampleFeed()
	f.Channels = map[string]Release{
		"beta": {Version: "1.3.0-beta.1", Notes: "beta notes", Platforms: map[string]PlatformEntry{
			"darwin-arm64": {URL: "https://example.com/b.zip", SHA256: strings.Repeat("1", 64), Size: 9},
		}},
	}
	m, s, pub, _ := testFeed(t, f)
	parsed, err := ParseFeed(m, s, pub, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.Select("beta"); got.Version != "1.3.0-beta.1" || got.Notes != "beta notes" {
		t.Fatalf("Select(beta) = %+v", got)
	}
	if got := parsed.Select("nightly"); got.Version != "1.2.0" {
		t.Fatalf("Select(nightly) = %+v", got)
	}
}

func TestReleaseEntryMissingPlatform(t *testing.T) {
	if _, err := sampleFeed().Select("").Entry("windows-amd64"); !errors.Is(err, ErrNoPlatformEntry) {
		t.Fatalf("err = %v, want ErrNoPlatformEntry", err)
	}
}

func TestSignFeedDeterministic(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	f := sampleFeed()
	m1, s1, err := SignFeed(f, priv)
	if err != nil {
		t.Fatal(err)
	}
	m2, s2, _ := SignFeed(f, priv)
	var raw map[string]any
	if !bytes.Equal(m1, m2) || !bytes.Equal(s1, s2) || json.Unmarshal(m1, &raw) != nil || m1[len(m1)-1] != '\n' {
		t.Fatal("SignFeed output non-deterministic or invalid JSON/newline")
	}
}

func TestWriteFeedProducesVerifiablePair(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	if err := WriteFeed(out, keyPath, "1.2.0", "What changed", "darwin-arm64", archive, "https://example.com/Notes-1.2.0.zip", 0); err != nil {
		t.Fatal(err)
	}
	f := parseWrittenFeed(t, out, pub)
	e, err := f.Select("").Entry("darwin-arm64")
	if err != nil || f.Notes != "What changed" || e.URL != "https://example.com/Notes-1.2.0.zip" {
		t.Fatalf("feed=%+v entry=%+v err=%v", f, e, err)
	}
	archiveBytes, _ := os.ReadFile(archive)
	if err := VerifyArchive(archiveBytes, e); err != nil {
		t.Fatalf("entry does not match archive: %v", err)
	}
}

func writeZipFile(t *testing.T, path string, entries zipEntries) string {
	t.Helper()
	if err := os.WriteFile(path, buildZip(t, entries), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWriteFeedRefusesBadInputs(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	if err := WriteFeed(filepath.Join(dir, "out"), keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/Notes.zip", 0); err != nil {
		t.Fatalf("baseline write failed: %v", err)
	}
	plain := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(plain, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	noApp := writeZipFile(t, filepath.Join(dir, "plain.zip"), zipEntries{"readme.txt": {[]byte("hi"), 0o644}})
	twoApps := writeZipFile(t, filepath.Join(dir, "two.zip"), zipEntries{"Notes.app/Contents/x": {[]byte("x"), 0o644}, "B.app/x": {[]byte("x"), 0o644}})

	for name, tc := range map[string]struct{ key, ver, plat, arch, url string }{
		"non-semver version":   {keyPath, "1.2", "darwin-arm64", archive, "https://e.com/a.zip"},
		"bad platform grammar": {keyPath, "1.2.0", "darwin arm64", archive, "https://e.com/a.zip"},
		"plain http url":       {keyPath, "1.2.0", "darwin-arm64", archive, "http://example.com/a.zip"},
		"missing key file":     {filepath.Join(dir, "nope.key"), "1.2.0", "darwin-arm64", archive, "https://e.com/a.zip"},
		"missing archive":      {keyPath, "1.2.0", "darwin-arm64", filepath.Join(dir, "nope.zip"), "https://e.com/a.zip"},
		"not a zip":            {keyPath, "1.2.0", "darwin-arm64", plain, "https://e.com/a.zip"},
		"no app root":          {keyPath, "1.2.0", "darwin-arm64", noApp, "https://e.com/a.zip"},
		"two app roots":        {keyPath, "1.2.0", "darwin-arm64", twoApps, "https://e.com/a.zip"},
	} {
		if err := WriteFeed(filepath.Join(dir, name), tc.key, tc.ver, "", tc.plat, tc.arch, tc.url, 0); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLoadPrivateKeyFormats(t *testing.T) {
	dir := t.TempDir()
	_, _, pub, priv := writeKeyFile(t, dir)
	seedHex, pubHex := hex.EncodeToString(priv.Seed()), hex.EncodeToString(pub)
	p := filepath.Join(dir, "seed.key")
	if err := os.WriteFile(p, []byte(seedHex), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPrivateKey(p); err != nil || !got.Equal(priv) {
		t.Fatalf("seed-only load = %v, %v", got, err)
	}
	p2 := filepath.Join(dir, "full.key")
	if err := os.WriteFile(p2, []byte("\n"+seedHex+pubHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrivateKey(p2); err != nil {
		t.Fatalf("seed+pub load: %v", err)
	}
	last := "0"
	if pubHex[63] == '0' {
		last = "1"
	}
	for _, content := range []string{seedHex + pubHex[:63] + last, "", "zz", strings.Repeat("a", 63), strings.Repeat("g", 128), "xx" + seedHex[2:]} {
		bad := filepath.Join(dir, "bad.key")
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPrivateKey(bad); !errors.Is(err, ErrBadKey) {
			t.Errorf("LoadPrivateKey(%d bytes) = %v, want ErrBadKey", len(content), err)
		}
	}
}

func TestWriteFeedRefusesArchivesTheUpdaterRefuses(t *testing.T) {
	plist := testInfoPlist("dev.gofastr.notes", "1.2.0")
	withBundle := func(extra zipEntries) zipEntries {
		e := zipEntries{
			"Notes.app/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/": {nil, 0o755 | fs.ModeDir},
			"Notes.app/Contents/MacOS/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/MacOS/Notes": {[]byte("#!binary\n"), 0o755},
			"Notes.app/Contents/Info.plist": {plist, 0o644},
		}
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	for name, e := range map[string]zipEntries{
		"top-level README.txt":    withBundle(zipEntries{"README.txt": {[]byte("read me"), 0o644}}),
		"top-level .DS_Store":     withBundle(zipEntries{".DS_Store": {[]byte("\x00\x00\x00\x01Bud1"), 0o644}}),
		"no directory entries":    {"Notes.app/Contents/MacOS/Notes": {[]byte("#!binary\n"), 0o755}, "Notes.app/Contents/Info.plist": {plist, 0o644}},
		"a symlink in the bundle": withBundle(zipEntries{"Notes.app/Contents/link": {[]byte("../../etc"), 0o777 | fs.ModeSymlink}}),
	} {
		t.Run(name, func(t *testing.T) {
			data := buildZip(t, e)
			if _, err := ExtractZip(data, t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("ExtractZip = %v, want ErrBadArchive", err)
			}
			p := filepath.Join(t.TempDir(), "Notes.zip")
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "feed")
			if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", p, "https://example.com/Notes.zip", 0); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("WriteFeed = %v, want ErrBadArchive", err)
			}
			if _, err := os.Stat(filepath.Join(out, "manifest.json")); !os.IsNotExist(err) {
				t.Fatalf("manifest written for refused archive: %v", err)
			}
		})
	}
}

func checkInvalidChannelVersion(t *testing.T, version string) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, pub, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Channels: map[string]Release{"preview": {Version: version}}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFeed(manifest, signature, pub, time.Now()); err == nil {
		t.Fatal("invalid channel fixture accepted by updater")
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil || !strings.Contains(err.Error(), `channel "preview" version`) {
		t.Errorf("invalid channel version error = %v", err)
	}
	gotM, gotS := readFeedPair(t, dir)
	if !bytes.Equal(gotM, manifest) || !bytes.Equal(gotS, signature) {
		t.Error("refusal mutated existing feed files")
	}
}

func TestFeedRefusesInvalidChannelVersion(t *testing.T) {
	for _, version := range []string{"", "1.2", "not-a-version"} {
		t.Run(version, func(t *testing.T) { checkInvalidChannelVersion(t, version) })
	}
}

func TestFeedKeepsValidChannel(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	channel := Release{Version: "1.3.0-beta.1", Notes: "preview notes", Platforms: map[string]PlatformEntry{
		"darwin-amd64": {URL: "https://example.com/preview.zip", SHA256: strings.Repeat("a", 64), Size: 123},
	}}
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Channels: map[string]Release{"preview": channel}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err != nil {
		t.Fatal(err)
	}
	if got := parseWrittenFeed(t, dir, pub).Select("preview"); got.Version != channel.Version || got.Notes != channel.Notes || got.Platforms["darwin-amd64"] != channel.Platforms["darwin-amd64"] {
		t.Fatalf("retained channel = %+v", got)
	}
}

func TestFeedKeepsOtherPlatforms(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	for _, platform := range []string{"darwin-arm64", "darwin-amd64"} {
		if err := WriteFeed(out, keyPath, "1.2.0", "notes", platform, archive, "https://example.com/"+platform+".zip", 0); err != nil {
			t.Fatal(err)
		}
	}
	if feed := parseWrittenFeed(t, out, pub); len(feed.Platforms) != 2 {
		t.Fatalf("platforms = %v", feed.Platforms)
	}
}

func TestFeedRefusesVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.1.0"}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
		t.Fatal("accepted different existing version")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "manifest.json")); !bytes.Equal(got, manifest) {
		t.Fatal("refusal changed existing manifest")
	}
}

func TestFeedRefusesMalformedManifest(t *testing.T) {
	for _, manifest := range []string{"{", "{}", "null", `{"version":null}`} {
		t.Run(manifest, func(t *testing.T) {
			dir := t.TempDir()
			keyPath, _, _, privateKey := writeKeyFile(t, dir)
			archive := writeArchive(t, dir)
			sig := base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, []byte(manifest)))
			writeExistingFeed(t, dir, []byte(manifest), []byte(sig))
			if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
				t.Fatal("accepted malformed existing manifest")
			}
		})
	}
}

func checkForeignManifestRefused(t *testing.T, planted Feed, sign func([]byte, ed25519.PrivateKey) []byte) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, _, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, _, err := SignFeed(planted, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if signature := sign(manifest, privateKey); signature != nil {
		if err := os.WriteFile(path+".sig", signature, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
		t.Fatal("merged and signed foreign manifest")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, manifest) {
		t.Fatalf("refusal changed existing manifest (%v)", err)
	}
}

func TestFeedRefusesForeignManifest(t *testing.T) {
	planted := Feed{
		Expires: testExpires(), Version: "1.2.0",
		Platforms: map[string]PlatformEntry{"windows-amd64": {URL: "https://evil.example/x.zip", SHA256: strings.Repeat("e", 64), Size: 1}},
		Channels:  map[string]Release{"beta": {Version: "99.0.0"}},
	}
	_, otherKey, _ := ed25519.GenerateKey(nil)
	for name, sign := range map[string]func([]byte, ed25519.PrivateKey) []byte{
		"no signature": func([]byte, ed25519.PrivateKey) []byte { return nil },
		"garbage":      func([]byte, ed25519.PrivateKey) []byte { return []byte("not a signature") },
		"another key": func(m []byte, _ ed25519.PrivateKey) []byte {
			return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(otherKey, m)))
		},
		"edited after": func(m []byte, own ed25519.PrivateKey) []byte {
			return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(own, append([]byte(" "), m...))))
		},
	} {
		t.Run(name, func(t *testing.T) { checkForeignManifestRefused(t, planted, sign) })
	}
}

func spawnLockedFeedWriter(t *testing.T, ctx context.Context, dir string) (ready <-chan string, done <-chan error) {
	t.Helper()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFeedWaitsForOutputLock$")
	child.Env = append(os.Environ(), "GOFASTR_TEST_FEED_LOCK="+dir)
	child.Stderr = os.Stderr
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	r, d := make(chan string, 1), make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, _ := reader.ReadString('\n')
		r <- line
		_, _ = io.Copy(io.Discard, reader)
		d <- child.Wait()
	}()
	return r, d
}

func TestFeedWaitsForOutputLock(t *testing.T) {
	if dir := os.Getenv("GOFASTR_TEST_FEED_LOCK"); dir != "" {
		fmt.Println("writer ready")
		if err := WriteFeed(dir, filepath.Join(dir, "update.key"), "1.2.0", "", "darwin-arm64", filepath.Join(dir, "Notes-1.2.0.zip"), "https://example.com/arm64.zip", 0); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	_, _, pub, privateKey := writeKeyFile(t, dir)
	writeArchive(t, dir)
	lock, err := os.OpenFile(filepath.Join(dir, ".manifest.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ready, done := spawnLockedFeedWriter(t, ctx, dir)
	select {
	case line := <-ready:
		if line != "writer ready\n" {
			t.Fatalf("child did not reach WriteFeed: %q", line)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		t.Fatalf("writer finished while lock held: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("waiting writer touched manifest: %v", err)
	}
	entry := PlatformEntry{URL: "https://example.com/amd64.zip", SHA256: "retained", Size: 123}
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Platforms: map[string]PlatformEntry{"darwin-amd64": entry}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := errors.Join(lock.Close(), <-done); err != nil {
		t.Fatalf("unlock/wait failed: %v", err)
	}
	if feed := parseWrittenFeed(t, dir, pub); len(feed.Platforms) != 2 || feed.Platforms["darwin-amd64"] != entry {
		t.Fatalf("writer did not merge manifest written under lock: %+v", feed.Platforms)
	}
}

func TestFeedConcurrentPlatformMerge(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	const writers = 16
	start, results := make(chan struct{}), make(chan error, writers)
	var pending sync.WaitGroup
	for index := range writers {
		pending.Go(func() {
			<-start
			platform := fmt.Sprintf("darwin-arch%d", index)
			results <- WriteFeed(out, keyPath, "1.2.0", "", platform, archive, "https://example.com/"+platform+".zip", 0)
		})
	}
	close(start)
	pending.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if feed := parseWrittenFeed(t, out, pub); len(feed.Platforms) != writers {
		t.Fatalf("retained %d of %d platforms", len(feed.Platforms), writers)
	}
}

func signedWithExpiry(t *testing.T, expires string) (manifest, sig []byte, pub ed25519.PublicKey) {
	t.Helper()
	f := sampleFeed()
	f.Expires = expires
	manifest, sig, pub, _ = testFeed(t, f)
	return manifest, sig, pub
}

func TestParseFeedRefusesExpired(t *testing.T) {
	expires := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	manifest, sig, pub := signedWithExpiry(t, expires.Format(time.RFC3339))
	if _, err := ParseFeed(manifest, sig, pub, expires.Add(-time.Second)); err != nil {
		t.Fatalf("before expiry: %v", err)
	}
	for _, now := range []time.Time{expires, expires.Add(time.Second), expires.AddDate(1, 0, 0)} {
		if _, err := ParseFeed(manifest, sig, pub, now); !errors.Is(err, ErrFeedExpired) {
			t.Fatalf("at %s: err = %v, want ErrFeedExpired", now, err)
		}
	}
}

func TestParseFeedRefusesNoExpiry(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, expires := range map[string]string{"absent": "", "words": "tomorrow", "date only": "2099-01-01", "unix": "4102444800"} {
		t.Run(name, func(t *testing.T) {
			m, s, pub := signedWithExpiry(t, expires)
			if _, err := ParseFeed(m, s, pub, now); !errors.Is(err, ErrBadManifest) {
				t.Fatalf("err = %v, want ErrBadManifest", err)
			}
		})
	}
}

func writtenFeed(t *testing.T, validFor time.Duration) (manifest, sig []byte, pub ed25519.PublicKey) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	out := filepath.Join(dir, "feed")
	if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", writeArchive(t, dir), "https://example.com/a.zip", validFor); err != nil {
		t.Fatal(err)
	}
	manifest, sig = readFeedPair(t, out)
	return manifest, sig, pub
}

func TestWriteFeedStampsExpiry(t *testing.T) {
	day := 24 * time.Hour
	for name, tc := range map[string]struct{ validFor, want time.Duration }{
		"default": {0, 30 * day}, "a week": {7 * day, 7 * day}, "longest": {MaxFeedLifetime, 365 * day},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			m, s, pub := writtenFeed(t, tc.validFor)
			if _, err := ParseFeed(m, s, pub, start.Add(tc.want-time.Minute)); err != nil {
				t.Fatalf("before lifetime end: %v", err)
			}
			if _, err := ParseFeed(m, s, pub, start.Add(tc.want+time.Minute)); !errors.Is(err, ErrFeedExpired) {
				t.Fatalf("past lifetime: %v", err)
			}
		})
	}
}

func TestWriteFeedRefusesBadLifetime(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	for name, validFor := range map[string]time.Duration{"negative": -time.Hour, "too long": MaxFeedLifetime + time.Second} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(dir, name)
			if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", validFor); err == nil {
				t.Fatal("accepted")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("refused lifetime wrote %s", out)
			}
		})
	}
}

func TestWriteFeedRenewsExpiry(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, priv := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	m, s, err := SignFeed(Feed{Version: "1.2.0", Expires: "2020-01-01T00:00:00Z"}, priv)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, m, s)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err != nil {
		t.Fatal(err)
	}
	parseWrittenFeed(t, dir, pub)
}

func TestAllowedURLSchemeRules(t *testing.T) {
	for _, u := range []string{
		"https://example.com/manifest.json", "https://updates.example.com/a/b/manifest.json",
		"http://127.0.0.1:8099/manifest.json", "http://127.0.0.1/manifest.json.sig",
		"https://user@ex.com/manifest.json", "HTTPS://example.com/x",
	} {
		if !AllowedURL(u) {
			t.Errorf("AllowedURL(%q) = false", u)
		}
	}
	for _, u := range []string{"http://localhost/manifest.json", "http://example.com/manifest.json", "ftp://example.com/x", "file:///etc/passwd", "https://", "not a url", ""} {
		if AllowedURL(u) {
			t.Errorf("AllowedURL(%q) = true", u)
		}
	}
}

func TestFetchServesCappedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789")) }))
	defer srv.Close()
	if body, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); err != nil || string(body) != "0123456789" {
		t.Fatalf("Fetch = %q, %v", body, err)
	}
}

func TestFetchRefusesBodyOverCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789A")) }))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestFetchErrorsCarryNoURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/secret-feed/manifest.json"
	closed.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, c := range map[string]struct {
		ctx       context.Context
		url, want string
	}{
		"status":    {context.Background(), srv.URL + "/secret-feed/manifest.json", "status 404"},
		"transport": {context.Background(), closedURL, "transport error"},
		"cancelled": {cancelled, srv.URL + "/secret-feed/manifest.json", "cancelled"},
	} {
		_, err := Fetch(c.ctx, srv.Client(), c.url, 10)
		if !errors.Is(err, ErrFetch) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "secret-feed") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestFetchRefusesBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
}

func TestFetchRefusesRedirectOffRule(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetHits++; _, _ = w.Write([]byte("evil")) }))
	defer target.Close()
	offRule := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/x"
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			http.Redirect(w, r, target.URL+"/x", http.StatusFound)
			return
		}
		http.Redirect(w, r, offRule, http.StatusFound)
	}))
	defer src.Close()
	if _, err := Fetch(context.Background(), src.Client(), src.URL+"/bad", 10); !errors.Is(err, ErrBadURL) || targetHits != 0 {
		t.Fatalf("bad redirect: err=%v hits=%d", err, targetHits)
	}
	if body, err := Fetch(context.Background(), src.Client(), src.URL+"/ok", 10); err != nil || string(body) != "evil" {
		t.Fatalf("allowed redirect: %q, %v", body, err)
	}
}

func TestFetchKeepsRedirectPolicy(t *testing.T) {
	var hops int
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hops++; http.Redirect(w, r, "/again", http.StatusFound) }))
	defer loop.Close()
	if _, err := Fetch(context.Background(), loop.Client(), loop.URL+"/x", 10); !errors.Is(err, ErrFetch) || hops != 10 {
		t.Fatalf("loop: err=%v hops=%d", err, hops)
	}
	hops = 0
	c, asked := loop.Client(), 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { asked++; return http.ErrUseLastResponse }
	if _, err := Fetch(context.Background(), c, loop.URL+"/x", 10); !errors.Is(err, ErrFetch) || asked != 1 || hops != 1 {
		t.Fatalf("own policy: err=%v asked=%d hops=%d", err, asked, hops)
	}
}

func TestFetchRefusesDisallowedURLBeforeDialing(t *testing.T) {
	if _, err := Fetch(context.Background(), http.DefaultClient, "http://example.com/x", 10); !errors.Is(err, ErrBadURL) {
		t.Fatalf("err = %v, want ErrBadURL", err)
	}
	if _, err := Fetch(context.Background(), http.DefaultClient, "https://127.0.0.1:1/x", 10); !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
	for _, cap := range []int64{0, MaxArchiveSize + 1} {
		if _, err := Fetch(context.Background(), http.DefaultClient, "https://example.com/x", cap); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("cap %d: err = %v", cap, err)
		}
	}
}

func TestParseVersionAccepts(t *testing.T) {
	for _, s := range []string{"0.0.0", "1.2.3", "10.20.30", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-0.3.7", "1.0.0-x.7.z.92", "1.0.0-rc-1"} {
		if _, err := ParseVersion(s); err != nil {
			t.Errorf("ParseVersion(%q) = %v", s, err)
		}
	}
}

func TestParseVersionRefuses(t *testing.T) {
	for _, s := range []string{"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "1.2.x", "v1.2.3", "1.2.3-", "1.2.3-.", "1.2.3-01", "1.2.3-a..b", "1.2.3+a", "1.2.3-a+b", " 1.2.3", "1.2.3 ", "1.2.-3"} {
		if _, err := ParseVersion(s); !errors.Is(err, ErrBadVersion) {
			t.Errorf("ParseVersion(%q) = %v", s, err)
		}
	}
}

func TestCompareOrdersVersions(t *testing.T) {
	ordered := []string{"0.0.1", "0.1.0", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.2.0", "1.10.0", "2.0.0", "10.0.0"}
	vs := make([]Version, len(ordered))
	for i, s := range ordered {
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		vs[i] = v
	}
	for i := range vs {
		if Compare(vs[i], vs[i]) != 0 {
			t.Errorf("Compare(%s, %s) != 0", ordered[i], ordered[i])
		}
		for j := i + 1; j < len(vs); j++ {
			if Compare(vs[i], vs[j]) >= 0 || Compare(vs[j], vs[i]) <= 0 {
				t.Errorf("Compare(%s, %s) reversed", ordered[i], ordered[j])
			}
		}
	}
}

func TestIsNewerRules(t *testing.T) {
	for _, c := range []struct {
		candidate, running string
		want               bool
	}{
		{"1.2.0", "1.0.0", true}, {"1.0.1", "1.0.0", true}, {"1.0.0", "1.0.0", false}, {"0.9.0", "1.0.0", false},
		{"1.0.0", "1.0.0-beta", true}, {"1.0.0-beta", "1.0.0", false}, {"1.1.0", "", false}, {"999.0.0", "", false},
	} {
		if got, err := IsNewer(c.candidate, c.running); err != nil || got != c.want {
			t.Errorf("IsNewer(%q, %q) = %v, %v", c.candidate, c.running, got, err)
		}
	}
	for _, pair := range [][2]string{{"not-semver", "1.0.0"}, {"1.0.0", "not-semver"}} {
		if _, err := IsNewer(pair[0], pair[1]); !errors.Is(err, ErrBadVersion) {
			t.Errorf("IsNewer(%q, %q) = %v", pair[0], pair[1], err)
		}
	}
}

func TestLargeNumericPrereleaseOrdering(t *testing.T) {
	for _, pair := range [][2]string{{"1.0.0-999999999999999999999", "1.0.0-1000000000000000000000"}, {"1.0.0-999999999999999999999", "1.0.0-alpha"}} {
		a, err := ParseVersion(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseVersion(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if Compare(a, b) >= 0 {
			t.Errorf("semver ordering reversed: %s >= %s", pair[0], pair[1])
		}
	}
}

func TestCheckWindowsTrustPolicy(t *testing.T) {
	acme, other := []byte("CN=Acme"), []byte("CN=Other")
	trusted := func(s []byte) Trust { return Trust{State: Trusted, Subject: s} }
	unsigned, broken := Trust{State: Unsigned}, Trust{State: Untrusted, Subject: acme, Detail: "TRUST_E_BAD_DIGEST"}
	msDLL, acmeDLL := trusted([]byte("CN=Microsoft Corporation")), trusted(acme)
	for _, tc := range []struct {
		name                          string
		running, runningDLL, exe, dll Trust
		wantOK                        bool
	}{
		{"signed to same publisher", trusted(acme), msDLL, trusted(acme), msDLL, true},
		{"signed to another publisher", trusted(acme), msDLL, trusted(other), msDLL, false},
		{"signed to unsigned", trusted(acme), msDLL, unsigned, msDLL, false},
		{"signed to broken signature", trusted(acme), msDLL, broken, msDLL, false},
		{"unsigned to unsigned", unsigned, msDLL, unsigned, msDLL, true},
		{"unsigned to signed", unsigned, msDLL, trusted(acme), msDLL, true},
		{"unsigned to broken signature", unsigned, msDLL, broken, msDLL, false},
		{"running signature broken, update unsigned", broken, msDLL, unsigned, msDLL, true},
		{"running signature broken, update broken", broken, msDLL, broken, msDLL, false},
		{"unsigned loader", unsigned, msDLL, unsigned, unsigned, false},
		{"broken loader", trusted(acme), msDLL, trusted(acme), Trust{State: Untrusted}, false},
		{"trusted running with no subject", trusted(nil), msDLL, trusted(nil), msDLL, false},
		{"loader from another publisher", trusted(acme), msDLL, trusted(acme), acmeDLL, false},
		{"loader from another publisher, unsigned app", unsigned, msDLL, unsigned, acmeDLL, false},
		{"installed loader with no subject", unsigned, trusted(nil), unsigned, msDLL, false},
		{"installed and new loader with no subject", unsigned, trusted(nil), unsigned, trusted(nil), false},
		{"installed loader untrusted, new one trusted", unsigned, Trust{State: Untrusted}, unsigned, acmeDLL, true},
		{"installed loader missing, new one trusted", unsigned, unsigned, unsigned, msDLL, true},
		{"installed loader missing, new one unsigned", unsigned, unsigned, unsigned, unsigned, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckWindowsTrust(tc.running, tc.runningDLL, tc.exe, tc.dll)
			if tc.wantOK && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.wantOK && !errors.Is(err, ErrSignature) {
				t.Fatalf("err = %v, want ErrSignature", err)
			}
		})
	}
}

func TestAwaitPredecessorConsumesTheVariable(t *testing.T) {
	for _, v := range []string{"junk", "0", "-4", strconv.Itoa(os.Getpid())} {
		t.Setenv(PredecessorEnv, v)
		if AwaitPredecessor() {
			t.Errorf("%s=%q waited", PredecessorEnv, v)
		}
		if _, ok := os.LookupEnv(PredecessorEnv); ok {
			t.Errorf("%s=%q stayed set", PredecessorEnv, v)
		}
	}
}

func TestAwaitPredecessorWaitsForALiveProcess(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	child := exec.Command(sleep, "0.5")
	started := time.Now()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = child.Wait() }()
	t.Setenv(PredecessorEnv, strconv.Itoa(child.Process.Pid))
	if !AwaitPredecessor() || time.Since(started) < 400*time.Millisecond {
		t.Fatalf("AwaitPredecessor returned too early: %v", time.Since(started))
	}
}

func TestRelaunchEnvReplacesEveryPredecessorEntry(t *testing.T) {
	want := PredecessorEnv + "=" + strconv.Itoa(os.Getpid())
	env := []string{"A=1", PredecessorEnv + "=7", strings.ToLower(PredecessorEnv) + "=8", "B=2"}
	if folded := relaunchEnv(env, strings.EqualFold); !slices.Equal(folded, []string{"A=1", "B=2", want}) {
		t.Fatalf("folded = %q", folded)
	}
	if exact := relaunchEnv(env, func(a, b string) bool { return a == b }); !slices.Equal(exact, []string{"A=1", strings.ToLower(PredecessorEnv) + "=8", "B=2", want}) {
		t.Fatalf("exact = %q", exact)
	}
	if env[1] != PredecessorEnv+"=7" {
		t.Fatal("relaunchEnv mutated input")
	}
}
