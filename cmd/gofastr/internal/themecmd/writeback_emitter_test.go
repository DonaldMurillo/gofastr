package themecmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func TestThemeEditWritebackProducesParseableGo(t *testing.T) {
	srv := newTestServer(t)
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors)
	if err != nil {
		t.Fatalf("emitted theme.go does not parse: %v\n%s", err, src)
	}
	if file.Name.Name != "theme" || !strings.Contains(string(src), "style.AutoFillNames(&App)") {
		t.Errorf("pkg=%q or missing AutoFillNames", file.Name.Name)
	}
}

func TestThemeEditWritebackIsByteStable(t *testing.T) {
	th := uitheme.Default()
	th.DarkCode, th.Components, th.Knobs = map[string]string{}, map[string]string{}, map[string]string{}
	for i := range 16 {
		k := "key" + strconv.Itoa(i)
		th.DarkCode[k], th.Components[k], th.Knobs[k] = "a", "b", "c"
	}
	first, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	for range 8 {
		if again, _ := emitThemeGoSource(th, "theme"); string(again) != string(first) {
			t.Fatal("two emissions of one theme differ")
		}
	}
}

func extractDarkColorsMap(t *testing.T, cl *ast.CompositeLit) map[string]string {
	t.Helper()
	emitted := map[string]string{}
	for _, elt := range cl.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok1 := pair.Key.(*ast.BasicLit)
		v, ok2 := pair.Value.(*ast.BasicLit)
		if !ok1 || !ok2 {
			continue
		}
		key, err1 := strconv.Unquote(k.Value)
		val, err2 := strconv.Unquote(v.Value)
		if err1 != nil || err2 != nil {
			t.Errorf("unquote %s:%s failed: %v %v", k.Value, v.Value, err1, err2)
			continue
		}
		emitted[key] = val
	}
	return emitted
}

func findDarkColorsMap(t *testing.T, file *ast.File) map[string]string {
	t.Helper()
	var emitted map[string]string
	ast.Inspect(file, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "DarkColors" {
			if cl, ok := kv.Value.(*ast.CompositeLit); ok {
				emitted = extractDarkColorsMap(t, cl)
				return false
			}
		}
		return true
	})
	return emitted
}

func TestThemeEditWritebackRoundTripsDarkPalette(t *testing.T) {
	th := uitheme.Default(uitheme.Overrides{
		Primary: "#0F766E",
		Dark:    &uitheme.Overrides{Primary: "#5EEAD4", Surface: "#10201E"},
	})
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatalf("emitThemeGoSource: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, 0)
	if err != nil {
		t.Fatalf("parse theme.go: %v", err)
	}
	emitted := findDarkColorsMap(t, file)
	if emitted == nil || len(emitted) != len(th.DarkColors) {
		t.Fatalf("DarkColors emitted %d entries, want %d", len(emitted), len(th.DarkColors))
	}
	for k, v := range th.DarkColors {
		if emitted[k] != v {
			t.Errorf("dark token %q: emitted %q, want %q", k, emitted[k], v)
		}
	}
	if emitted["primary"] != "#5EEAD4" || emitted["surface"] != "#10201E" {
		t.Errorf("typed Dark override mismatch: primary=%q surface=%q", emitted["primary"], emitted["surface"])
	}
}

func TestThemeEditWritebackReflectsEditedValue(t *testing.T) {
	srv := newTestServer(t)
	if _, err := srv.applyToken("color-primary", "#166534"); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil || !strings.Contains(string(src), `"#166534"`) {
		t.Fatalf("edited value not in written file (%v):\n%s", err, clitest.Truncate(string(src), 400))
	}
}

func TestThemeEditWritebackKeepsComponentOptions(t *testing.T) {
	srv := newTestServer(t)
	for _, kv := range [][2]string{{"component.density", "compact"}, {"component.button.treatment", "outline"}} {
		if _, err := srv.applyToken(kv[0], kv[1]); err != nil {
			t.Fatalf("applyToken(%s): %v", kv[0], err)
		}
	}
	if err := srv.writeBack(); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, "Components: map[string]string{") ||
		!regexp.MustCompile(`"button\.treatment":\s+"outline",`).MatchString(s) ||
		!regexp.MustCompile(`"density":\s+"compact",`).MatchString(s) ||
		strings.Index(s, `"button.treatment"`) > strings.Index(s, `"density"`) {
		t.Errorf("Components emission invalid:\n%s", clitest.Truncate(s, 400))
	}
	if _, err := srv.applyToken("component.density", "Compact"); err == nil {
		t.Error("applyToken accepted an uppercase component value")
	}
}

var themeEditLiteralBreakers = []string{
	"x`+PWN()+`y",
	`x"+PWN()+"y`,
	"x\nfunc PWN() {}\nvar y = \"",
	"x\r\nPWN()",
}

func assertThemePayloadStayedData(t *testing.T, src []byte) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors)
	if err != nil {
		t.Fatalf("SECURITY: [injection] emitted theme.go does not parse: %v", err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.Contains(id.Name, "PWN") {
			t.Fatalf("SECURITY: [injection] payload left literal and became identifier %q", id.Name)
			return false
		}
		return true
	})
}

func TestThemeEditWritebackInjectionSafety(t *testing.T) {
	for _, payload := range themeEditLiteralBreakers {
		label := strings.NewReplacer("\n", "N", "\r", "R", "`", "BT", `"`, "Q").Replace(payload)
		t.Run(label, func(t *testing.T) {
			th := uitheme.Default()
			clitest.InjectEveryThemeString(reflect.ValueOf(&th).Elem(), payload)
			th.Name = payload
			th.DarkColors = map[string]string{"primary": payload, payload: payload}
			th.DarkCode = map[string]string{"kw": payload, payload: payload}
			src, err := emitThemeGoSource(th, "theme")
			if err != nil {
				t.Fatalf("emitter rejected payload: %v", err)
			}
			assertThemePayloadStayedData(t, src)
		})
	}
}

func TestPackageNameForPath(t *testing.T) {
	root := t.TempDir()
	for _, c := range []struct{ path, want string }{
		{"theme/theme.go", "theme"},
		{"design-system/tokens.go", "design_system"},
	} {
		path := filepath.Join(root, c.path)
		if got := packageNameForPath(path); got != c.want {
			t.Errorf("packageNameForPath(%q) = %q, want %q", path, got, c.want)
		}
	}
}

func TestPackageNameForPathIsAlwaysALegalIdentifier(t *testing.T) {
	root := t.TempDir()
	for path, want := range map[string]string{
		"design-system/theme.go": "design_system",
		"my.theme/theme.go":      "my_theme",
		"2tokens/theme.go":       "_2tokens",
		"type/theme.go":          "type_",
		"theme/theme.go":         "theme",
		"---/theme.go":           "theme",
		"my theme/theme.go":      "my_theme",
	} {
		full := filepath.Join(root, path)
		got := packageNameForPath(full)
		if got != want {
			t.Errorf("packageNameForPath(%q) = %q, want %q", full, got, want)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "x.go", "package "+got+"\n", 0); err != nil {
			t.Errorf("packageNameForPath(%q) = %q does not parse: %v", full, got, err)
		}
	}
}

func TestDurationLiteral(t *testing.T) {
	for _, c := range []struct{ d, want string }{
		{"150ms", "150 * time.Millisecond"},
		{"1s", "1000 * time.Millisecond"},
		{"2.5ms", "2500 * time.Microsecond"},
	} {
		d, err := time.ParseDuration(c.d)
		if err != nil {
			t.Fatalf("parse %s: %v", c.d, err)
		}
		if got := durationLiteral(d); got != c.want {
			t.Errorf("durationLiteral(%s) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestWriteBackRefusesLateFile(t *testing.T) {
	srv := newTestServer(t)
	const existing = "package palette\n"
	if err := os.WriteFile(srv.OutPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err == nil {
		t.Fatal("writeBack replaced a late-created file without --force")
	}
	if got, err := os.ReadFile(srv.OutPath); err != nil || string(got) != existing {
		t.Fatalf("late-created file changed: %q (%v)", got, err)
	}
}

func TestWriteBackReplacesAtomically(t *testing.T) {
	srv := newTestServer(t)
	srv.force = true
	if err := os.WriteFile(srv.OutPath, []byte("package old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	if got, err := os.ReadFile(srv.OutPath); err != nil || string(got) == "package old\n" {
		t.Fatalf("writeBack did not replace contents (%v)", err)
	}
	after, err := os.Stat(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && os.SameFile(before, after) {
		t.Fatal("writeBack truncated in place instead of replacing atomically")
	}
}

func TestWriteBackUsesSiblingPackage(t *testing.T) {
	srv := newTestServer(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(srv.OutPath), "palette.go"), []byte("package palette\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), srv.OutPath, src, parser.PackageClauseOnly)
	if err != nil || file.Name.Name != "palette" {
		t.Fatalf("generated package = %v (%v), want palette", file, err)
	}
}

func TestWritebackEmitsEveryTokenSet(t *testing.T) {
	src, err := emitThemeGoSource(uitheme.Default(), "theme")
	if err != nil {
		t.Fatal(err)
	}
	typ := reflect.TypeFor[style.Theme]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Type.Kind() == reflect.Struct && !strings.Contains(string(src), "\t"+f.Name+": style."+f.Type.Name()+"{") {
			t.Errorf("write-back drops Theme.%s (%s)", f.Name, f.Type.Name())
		}
	}
}

func TestWritebackKeepsTypeScaleAndKnobs(t *testing.T) {
	th := uitheme.Default()
	th.Leading.Tight.Value = "1.05"
	th.Tracking.Wider.Value = "0.14em"
	th.Opacities.Muted.Value = "0.8"
	th.Knobs = map[string]string{
		"ui-checkbox-box-size": "20px",
		"ui-button-edge":       "var(--color-border-strong)",
	}
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors); err != nil {
		t.Fatalf("emitted theme.go does not parse: %v", err)
	}
	flat := strings.Join(strings.Fields(string(src)), " ")
	for _, want := range []string{
		`Tight: style.LineHeight{Value: "1.05"},`,
		`Wider: style.LetterSpacing{Value: "0.14em"},`,
		`Muted: style.Opacity{Value: "0.8"},`,
		`Knobs: map[string]string{ "ui-button-edge": "var(--color-border-strong)", "ui-checkbox-box-size": "20px", },`,
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("emitted theme.go lacks %q:\n%s", want, src)
		}
	}
}

func checkEmittedTokenSetFields(t *testing.T, setName string, set reflect.Value, flat string, optional map[reflect.Type]bool) {
	t.Helper()
	for j := range set.NumField() {
		field, typ := set.Type().Field(j).Name, set.Field(j).Type().Name()
		has := strings.Contains(flat, field+": style."+typ+"{Value: ")
		unset := set.Field(j).FieldByName("Value").IsZero() && optional[set.Field(j).Type()]
		if has == unset {
			t.Errorf("%s.%s: emitted %v, unset optional %v", setName, field, has, unset)
		}
	}
}

func TestWritebackEmitsEveryToken(t *testing.T) {
	t.Parallel()
	th := uitheme.Default()
	style.AutoFillNames(&th)
	th.Strokes.Focus = style.Stroke{}
	th.Leading.Tight = style.LineHeight{}
	th.Tracking.Wider = style.LetterSpacing{}
	th.Opacities.Muted = style.Opacity{}
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(src)), " ")
	optional := map[reflect.Type]bool{
		reflect.TypeFor[style.Stroke]():        true,
		reflect.TypeFor[style.LineHeight]():    true,
		reflect.TypeFor[style.LetterSpacing](): true,
		reflect.TypeFor[style.Opacity]():       true,
	}
	tv := reflect.ValueOf(th)
	for i := range tv.NumField() {
		if set := tv.Field(i); set.Kind() == reflect.Struct {
			checkEmittedTokenSetFields(t, tv.Type().Field(i).Name, set, flat, optional)
		}
	}
	if strings.Contains(flat, "{Name: ") {
		t.Errorf("emitted file sets a token Name:\n%s", src)
	}
}
