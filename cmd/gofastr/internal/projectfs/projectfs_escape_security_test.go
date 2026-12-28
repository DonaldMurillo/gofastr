package projectfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// hostileName is a directory name a cloned repo can carry: an OSC 52
// clipboard write, a screen clear, the 8-bit CSI spelling and a bidi
// override. Every byte is legal in a Linux file name.
const hostileName = "d\x1b]52;c;cHduZWQ=\x07\x1b[2J\u009b31m\u202e"

// The refusal Resolve returns names the link, and the link's path is
// made of names from the checkout: a directory on the way, or a
// component Resolve took from another link's target text. The error
// is printed to the terminal by every command that hits it, so it must
// carry the name inert: quoted, never raw.
func TestOutOfProjectErrorCarriesNoLiveEscapes(t *testing.T) {
	proj := t.TempDir()
	evil := filepath.Join(proj, hostileName)
	if err := os.Mkdir(evil, 0o755); err != nil {
		t.Skipf("file system refuses the payload name: %v", err)
	}
	if err := os.Symlink("/nonexistent/elsewhere", filepath.Join(evil, "l")); err != nil {
		t.Fatal(err)
	}
	// t -> <hostile>/l: the hostile component comes from t's target text.
	if err := os.Symlink(hostileName+"/l", filepath.Join(proj, "t")); err != nil {
		t.Fatal(err)
	}
	// u -> <hostile>/../../x: the climb out is refused naming u.
	if err := os.Symlink(hostileName+"/../../x", filepath.Join(proj, "u")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{hostileName + "/l/f", "t/f", "u"} {
		err := Check(proj, name)
		if err == nil {
			t.Fatalf("Check(%q) passed a link out of the project", name)
		}
		msg := err.Error()
		if !strings.Contains(msg, "symlink out of the project") {
			t.Fatalf("Check(%q): unexpected error %q", name, msg)
		}
		for i, r := range msg {
			if r != '\n' && r != '\t' && textsafe.IsUnsafe(r) {
				t.Errorf("SECURITY: [projectfs-error-escape] Check(%q) error carries %U at byte %d live:\n%q", name, r, i, msg)
				break
			}
		}
	}
}

func TestReplaceWritesThroughAnInProjectLink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "real.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "real.txt", filepath.Join(dir, "link.txt"))
	if err := WriteFile(dir, "link.txt", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "real.txt")); string(b) != "new" {
		t.Errorf("the link's target holds %q, want the new content", b)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "link.txt")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced by a file: %v, %v", fi, err)
	}
}

func TestReplaceRefusesALinkOutOfTheProject(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, victim, filepath.Join(dir, "out.txt"))
	mustSymlink(t, outside, filepath.Join(dir, "outdir"))
	for _, name := range []string{"out.txt", "outdir/new.txt"} {
		if err := WriteFile(dir, name, []byte("x"), 0o644); err == nil {
			t.Errorf("WriteFile(%q) wrote through a link out of the project", name)
		}
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("the file outside the project was rewritten: %q", b)
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Error("a file was created outside the project")
	}
}

func TestReplaceKeepsAnExistingMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o751); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(dir, "run.sh", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o751 {
		t.Errorf("mode = %v (%v), want the file's own 0751", fi.Mode().Perm(), err)
	}
}

func TestReplaceFixedModeRefusesALeafLinkAndSetsTheMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "real"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "real", filepath.Join(dir, "link"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := ReplaceFixedMode(root, "link", []byte("x"), 0o644); err == nil {
		t.Error("ReplaceFixedMode wrote through a link at the leaf")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "real")); string(b) != "keep" {
		t.Errorf("the link's target was rewritten: %q", b)
	}
	if err := ReplaceFixedMode(root, "real", []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "real")); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v (%v), want the fixed 0640", fi.Mode().Perm(), err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, filepath.Join("a", "b"), filepath.Join(dir, "ab"))
	mustSymlink(t, filepath.Join("..", "x"), filepath.Join(dir, "a", "b", "up"))
	mustSymlink(t, filepath.Join(t.TempDir(), "abs"), filepath.Join(dir, "abs"))
	mustSymlink(t, "loop2", filepath.Join(dir, "loop1"))
	mustSymlink(t, "loop1", filepath.Join(dir, "loop2"))
	mustSymlink(t, filepath.Join("..", "..", "out"), filepath.Join(dir, "a", "climb"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, tc := range []struct {
		in, want, errHas string
	}{
		{in: "plain.txt", want: "plain.txt"},
		{in: "missing/deeper/file", want: "missing/deeper/file"},
		{in: "ab/file", want: "a/b/file"},
		{in: "ab/up", want: "a/x"},
		{in: "ab/../c", want: "a/c"}, // .. pops the real parent, as the kernel does
		{in: "abs", errHas: "out of the project"},
		{in: "loop1", errHas: "too many levels"},
		{in: "a/climb", errHas: "out of the project"},
		{in: "../escape", errHas: "leaves the project"},
	} {
		got, err := Resolve(root, tc.in)
		if tc.errHas != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errHas) {
				t.Errorf("Resolve(%q) = %q, %v; want an error containing %q", tc.in, got, err, tc.errHas)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

// Resolve follows a chain of 40 links, as Linux does, and refuses one of 41.
func TestResolveFollowsFortyLinks(t *testing.T) {
	dir := t.TempDir()
	mustSymlink(t, "target", filepath.Join(dir, "l0"))
	for i := 1; i <= 41; i++ {
		mustSymlink(t, "l"+strconv.Itoa(i-1), filepath.Join(dir, "l"+strconv.Itoa(i)))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if got, err := Resolve(root, "l39"); err != nil || got != "target" {
		t.Errorf("Resolve through 40 links = %q, %v; want target", got, err)
	}
	if got, err := Resolve(root, "l40"); err == nil || !strings.Contains(err.Error(), "too many levels") {
		t.Errorf("Resolve through 41 links = %q, %v; want too many levels of symbolic links", got, err)
	}
}

func TestReplaceOwnerOnlyTightensAnExistingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	if err := os.WriteFile(p, []byte("OLD=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwnerOnly(dir, ".env", []byte("NEW=1\n")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %#o, want 0600", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(p); string(b) != "NEW=1\n" {
		t.Errorf("content = %q", b)
	}
}

func TestRegularLeafResolvesLinkedParentLikeLstat(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, filepath.Join("a", "b"), filepath.Join(dir, "ab"))
	if err := os.WriteFile(filepath.Join(dir, "a", "secret"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	const name = "ab/../secret"
	ordinary, err := Lstat(root, name)
	if err != nil || !ordinary.Mode().IsRegular() {
		t.Fatalf("Lstat(%q) = %v, %v, want a regular file", name, ordinary, err)
	}
	got, err := RegularLeaf(root, name)
	if err != nil {
		t.Fatalf("RegularLeaf(%q): %v", name, err)
	}
	leaf, err := root.Lstat(filepath.FromSlash(got))
	if err != nil || !os.SameFile(ordinary, leaf) {
		t.Fatalf("RegularLeaf(%q) resolved to %q (%v, %v), want the file Lstat found", name, got, leaf, err)
	}
}

func TestReplaceRefusesAReadOnlyFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "ro")
	if err := os.WriteFile(p, []byte("keep"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(dir, "ro", []byte("new"), 0o644); err == nil {
		t.Error("a file without its owner write bit was replaced")
	}
}

func TestLstatSeesADanglingLink(t *testing.T) {
	dir := t.TempDir()
	mustSymlink(t, filepath.Join(t.TempDir(), "gone"), filepath.Join(dir, "x"))
	if _, err := LstatFile(dir, "x"); err != nil {
		t.Errorf("LstatFile on a dangling link: %v, want it reported as present", err)
	}
}

func TestSplit(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "theme.go")
	for _, tc := range []struct{ in, dir, name string }{
		{filepath.Join("theme", "theme.go"), ".", "theme/theme.go"},
		{"theme.go", ".", "theme.go"},
		{abs, filepath.Dir(abs), "theme.go"},
		{filepath.Join("..", "x", "theme.go"), filepath.Join("..", "x"), "theme.go"},
	} {
		dir, name := Split(tc.in)
		if dir != tc.dir || name != tc.name {
			t.Errorf("Split(%q) = %q, %q; want %q, %q", tc.in, dir, name, tc.dir, tc.name)
		}
	}
}

// An absolute path under the working directory names a file of the
// project, the same one its relative spelling names, so it is confined
// to the working directory too. Split read it as a path aimed elsewhere
// on purpose and confined only its last element, so `theme init
// --out=$PWD/theme/theme.go` wrote through a theme/ linked out of the
// project. The two 2026-11-02 bug-bash branches fixed theme init each
// their own way; this pins the case only one of them covered.
func TestSplitAbsoluteUnderTheWorkingDirectory(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, name := Split(filepath.Join(wd, "theme", "theme.go"))
	if dir != wd || name != "theme/theme.go" {
		t.Errorf("Split(<wd>/theme/theme.go) = %q, %q; want %q, %q", dir, name, wd, "theme/theme.go")
	}
}

// The working directory spelled another way is still the working
// directory: an absolute path through a link to it (macOS's /var ->
// /private/var under every t.TempDir, or a project reached through a
// symlinked home) is confined like $PWD/theme/theme.go. Split compared
// the two spellings lexically, read the path as aimed elsewhere, and
// theme init wrote through a theme/ linked out of the project.
func TestSplitThroughALinkToTheWorkingDirectory(t *testing.T) {
	base := t.TempDir()
	proj, alias := filepath.Join(base, "proj"), filepath.Join(base, "alias")
	if err := os.Mkdir(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(proj, alias); err != nil {
		t.Skipf("symlink: %v", err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, name := Split(filepath.Join(alias, "theme", "theme.go"))
	if dir != wd || name != "theme/theme.go" {
		t.Errorf("Split(<link to wd>/theme/theme.go) = %q, %q; want %q, %q", dir, name, wd, "theme/theme.go")
	}
}

// A path through an alias of a project subdirectory is a project path:
// /shortcut -> proj/assets makes /shortcut/theme/theme.go
// assets/theme/theme.go, so the theme/ link out of the project is in
// the confined remainder and Check refuses it instead of the write
// landing outside.
func TestSplitThroughALinkToAProjectSubdirectory(t *testing.T) {
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(proj, "assets"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shortcut := filepath.Join(base, "shortcut")
	if err := os.Symlink(filepath.Join(proj, "assets"), shortcut); err != nil {
		t.Skipf("symlink: %v", err)
	}
	mustSymlink(t, outside, filepath.Join(proj, "assets", "theme"))
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, name := Split(filepath.Join(shortcut, "theme", "theme.go"))
	if dir != wd || name != "assets/theme/theme.go" {
		t.Fatalf("Split(<link to proj/assets>/theme/theme.go) = %q, %q; want %q, %q", dir, name, wd, "assets/theme/theme.go")
	}
	if err := Check(dir, name); err == nil {
		t.Fatal("Check passed a write through theme/, which links out of the project")
	}
}

// Check refuses a name a link carries out of the directory, dangling or
// not, before anything is written; a missing name and a link that stays
// in the directory pass.
func TestCheck(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "real", filepath.Join(dir, "inside"))
	mustSymlink(t, t.TempDir(), filepath.Join(dir, "out"))
	mustSymlink(t, filepath.Join(t.TempDir(), "gone"), filepath.Join(dir, "dangling"))
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"missing", true},
		{"inside/x", true},
		{"out", false},
		{"out/x", false},
		{"dangling", false},
	} {
		if err := Check(dir, tc.name); (err == nil) != tc.ok {
			t.Errorf("Check(%q) = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}
