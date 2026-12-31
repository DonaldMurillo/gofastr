package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestColors_NoANSIWhenNotTTY pins the operator-quality fix: when
// stdout isn't a terminal (the typical CI / piped / `go test`
// scenario), ANSI escape codes must NOT be emitted; piping
// `gofastr docs` through `less` or `wc -l` should not see
// `\033[32m...` garbage.
//
// Under `go test`, stdout is a pipe to the test runner, so colorize
// helpers MUST return the input unchanged.
func TestColors_NoANSIWhenNotTTY(t *testing.T) {
	cases := []struct {
		name string
		got  string
	}{
		{"green", Green("hello")},
		{"red", Red("hello")},
		{"bold", Bold("hello")},
		{"dim", Dim("hello")},
		{"yellow", Yellow("hello")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.got, "\x1b[") {
				t.Errorf("%s(): emitted ANSI escape when not on a TTY: %q", tc.name, tc.got)
			}
			if tc.got != "hello" {
				t.Errorf("%s(): expected raw passthrough, got %q", tc.name, tc.got)
			}
		})
	}
}

// Edit distance now lives in core/fuzzy (shared with framework/filter) and is
// tested there; here we only cover the CLI-local variadic min helper.
func TestShellWordQuoting(t *testing.T) {
	for _, tc := range []struct{ in, posix, windows string }{
		{"a/b.yml", "a/b.yml", "a/b.yml"},
		{"", "''", `""`},
		{"it's here", `'it'\''s here'`, `"it's here"`},
		{`C:\src\my app`, `'C:\src\my app'`, `"C:\src\my app"`},
		{`C:\a$HOME b`, `'C:\a$HOME b'`, `'C:\a$HOME b'`},
		{"C:\\a`b", "'C:\\a`b'", "'C:\\a`b'"},
		{`C:\it's $x`, `'C:\it'\''s $x'`, `'C:\it''s $x'`},
	} {
		if got := shellWord(tc.in, false); got != tc.posix {
			t.Errorf("POSIX word for %q = %s, want %s", tc.in, got, tc.posix)
		}
		if got := shellWord(tc.in, true); got != tc.windows {
			t.Errorf("Windows word for %q = %s, want %s", tc.in, got, tc.windows)
		}
	}
}

func TestMin(t *testing.T) {
	if Min(3, 1, 2) != 1 {
		t.Fatalf("min broken")
	}
	if Min(5) != 5 {
		t.Fatalf("min single-arg broken")
	}
}

func TestParseFlagsBothForms(t *testing.T) {
	var addr, sign string
	var quiet bool
	seen, err := ParseFlags([]string{"--addr", ":9000", "--sign=-x", "--quiet"},
		map[string]*string{"--addr": &addr, "--sign": &sign}, map[string]*bool{"--quiet": &quiet})
	if err != nil || addr != ":9000" || sign != "-x" || !quiet || !seen["--addr"] || !seen["--quiet"] {
		t.Fatalf("addr %q sign %q quiet %v seen %v err %v", addr, sign, quiet, seen, err)
	}
	if _, err := ParseFlags([]string{"--sign", "-"}, map[string]*string{"--sign": &sign}, nil); err != nil || sign != "-" {
		t.Fatalf("lone dash: sign %q err %v, want the ad-hoc identity kept", sign, err)
	}
}

func TestParseFlagsRefusals(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--addr", "--quiet"}, "--addr needs a value"},
		{[]string{"--addr", "-p"}, "--addr needs a value"},
		{[]string{"--addr"}, "--addr needs a value"},
		{[]string{"--adr=:1"}, "unknown flag --adr"},
		{[]string{"app"}, `unexpected argument "app"`},
		{[]string{"-"}, `unexpected argument "-"`},
		{[]string{"--quiet=false"}, "--quiet takes no value"},
	}
	for _, tc := range cases {
		var addr string
		var quiet bool
		_, err := ParseFlags(tc.args, map[string]*string{"--addr": &addr}, map[string]*bool{"--quiet": &quiet})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseFlags(%q) = %v, want %q", tc.args, err, tc.want)
		}
		if quiet {
			t.Errorf("ParseFlags(%q) set --quiet", tc.args)
		}
	}
}

func TestParseFlagsValidatesBeforeStoring(t *testing.T) {
	addr := "default"
	refuse := func(name, value string) error {
		if value == "bad" {
			return errors.New(name + " refused")
		}
		return nil
	}
	for _, args := range [][]string{{"--addr=bad"}, {"--addr", "bad"}} {
		if _, err := ParseFlags(args, map[string]*string{"--addr": &addr}, nil, refuse); err == nil || addr != "default" {
			t.Fatalf("ParseFlags(%q) = %v and stored %q, want the refusal and the default kept", args, err, addr)
		}
	}
}

func TestParsePositionalsAroundFlags(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "")
	got, err := ParsePositionals(fs, []string{"first", "--dir", "d", "second", "third"})
	if err != nil || !slices.Equal(got, []string{"first", "second", "third"}) || *dir != "d" {
		t.Fatalf("positionals %q, dir %q, err %v", got, *dir, err)
	}
	if _, err := ParsePositionals(fs, []string{"x", "-h"}); err != flag.ErrHelp {
		t.Fatalf("help: err %v, want flag.ErrHelp unwrapped", err)
	}
}

// The probe is laid over the package with go vet -overlay, so it never lands on disk here.
func TestVetChecksHelperFormats(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.go")
	helpers := []string{"Success", "Fail", "UsageFail", "Info", "InfoString", "Warn", "Printf"}
	var src strings.Builder
	src.WriteString("package cli\n\nfunc vetProbe() {\n")
	for _, h := range helpers {
		src.WriteString("\t" + h + `("%d", "text")` + "\n")
	}
	src.WriteString("\tFprintf(nil, `%d`, \"text\")\n}\n")
	if err := os.WriteFile(probe, []byte(src.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(wd, "zz_vetprobe.go"): probe}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("go", "vet", "-overlay", overlayPath, ".").CombinedOutput()
	for _, h := range append(helpers, "Fprintf") {
		if !strings.Contains(string(out), "cli."+h+" format %d has arg") {
			t.Errorf("go vet does not check %s's format against its arguments:\n%s", h, out)
		}
	}
}
