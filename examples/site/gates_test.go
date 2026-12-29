package main

import (
	"bytes"
	"compress/gzip"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/servertest"
)

const (
	firstRoundTripBytes = 10 * 1460
	gsGoFastrModule     = "github.com/DonaldMurillo/gofastr"
)

var (
	blockingSheet = regexp.MustCompile(`<link\b[^>]*\brel="stylesheet"[^>]*>`)
	inlineStyle   = regexp.MustCompile(`(?s)<style\b[^>]*>.*?</style>`)
	gsTagRe       = regexp.MustCompile(`<[^>]*>`)
)

func TestLandingPagesFitFirstRoundTrip(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/framework"} {
		doc := appBody(t, app, path)
		head, _, ok := strings.Cut(doc, "</head>")
		if !ok {
			t.Fatalf("GET %s: no </head>", path)
		}
		if l := blockingSheet.FindString(head); l != "" {
			t.Errorf("GET %s: head links a stylesheet: %s", path, l)
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte(inlineStyle.ReplaceAllString(doc, "")))
		_ = zw.Close()
		if buf.Len() > firstRoundTripBytes {
			t.Errorf("GET %s: %d compressed bytes less inline styles, budget %d", path, buf.Len(), firstRoundTripBytes)
		}
	}
}

func TestAppCSSReadsOnlyDeclaredProps(t *testing.T) {
	css := body(t, "/__gofastr/app.css")
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[a-zA-Z0-9_-]+)\s*:`).FindAllStringSubmatch(css, -1) {
		declared[m[1]] = true
	}
	if len(declared) < 20 {
		t.Fatalf("app.css declares only %d custom properties", len(declared))
	}
	var missing []string
	for _, m := range regexp.MustCompile(`var\(\s*(--[a-zA-Z0-9_-]+)\s*\)`).FindAllStringSubmatch(css, -1) {
		if !declared[m[1]] && !slices.Contains(missing, m[1]) {
			missing = append(missing, m[1])
		}
	}
	if len(missing) > 0 {
		t.Fatalf("app.css reads undeclared custom properties: %s", strings.Join(missing, ", "))
	}
}

//gofastr:test-reads examples/meridian/gofastr.yml
func TestEmbeddedAppSpecsMatchSource(t *testing.T) {
	for _, c := range []struct{ name, src, emb string }{
		{"meridian", "../meridian/gofastr.yml", meridianAppSpecYAML},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := os.ReadFile(c.src)
			if err != nil {
				t.Fatalf("read %s: %v", c.src, err)
			}
			if string(got) != c.emb {
				t.Errorf("embedded %q app spec drifted from %s", c.name, c.src)
			}
		})
	}
}

//gofastr:test-reads /README.md
func TestHeroTabsMatchReadmeQuickstart(t *testing.T) {
	raw, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, tc := range []struct{ heading, src string }{
		{"### Core only", heroCoreSrc}, {"### Framework", heroFrameworkSrc}, {"### Full stack", heroDonaldSrc},
	} {
		_, section, ok := strings.Cut(readme, tc.heading)
		if !ok {
			t.Fatalf("README heading %q missing", tc.heading)
		}
		section, _, _ = strings.Cut(section, "\n### ")
		if !strings.Contains(section, tc.src) {
			t.Errorf("hero tab %q drifted from README program", tc.heading)
		}
	}
}

func TestFrameworkHubGoBlocksCompile(t *testing.T) {
	t.Parallel()
	blocks := extractGetStartedGoBlocks(t, string(frameworkHub().Render()))
	if len(blocks) == 0 {
		t.Fatal("no Go code blocks found on /framework hub")
	}
	for _, b := range blocks {
		t.Run(b.label, func(t *testing.T) {
			src, ok := wrapHubFrameworkSnippet(b.source)
			if !ok {
				t.Fatalf("no compile harness for %q:\n%s", b.filename, b.source)
			}
			compileGetStartedSnippet(t, src, b.label)
		})
	}
}

func wrapHubFrameworkSnippet(source string) (string, bool) {
	wrap := func(imports, sig, body string) (string, bool) {
		return "package main\n\nimport (\n" + imports + ")\n\n" + sig + " {\n" + body + "\n}\n\nfunc main() {}\n", true
	}
	const mod = "\t\"github.com/DonaldMurillo/gofastr/"
	switch {
	case strings.Contains(source, "app.Entity("):
		imp := mod + "framework\"\n"
		if strings.Contains(source, "schema.") {
			imp = mod + "core/schema\"\n" + imp
		}
		return wrap(imp, "func registerSample(app *framework.App)", source)
	case strings.Contains(source, "authMgr"):
		return wrap("\t\"database/sql\"\n\t\"log\"\n\t\"os\"\n"+mod+"battery/auth\"\n"+mod+"framework\"\n"+mod+"framework/dev\"\n", "func setupAuth(db *sql.DB, app *framework.App)", source)
	case strings.Contains(source, "AutoMigrate"):
		return wrap("\t\"database/sql\"\n\t\"log\"\n"+mod+"framework\"\n", "func migrateAll(db *sql.DB, app *framework.App)", source)
	case strings.Contains(source, "ui.PageHeader"):
		return wrap(mod+"core/render\"\n"+mod+"framework/ui\"\n", "func pageHeaderSample() render.HTML", "\treturn "+source)
	case strings.Contains(source, "theme.Default"):
		return wrap(mod+"core-ui/app\"\n"+mod+"framework/ui/theme\"\n", "func applyTheme(site *app.App)", source)
	}
	return "", false
}

func TestGetStartedGoBlocksCompile(t *testing.T) {
	chromedptest.Parallel(t)
	page := string((&GetStartedScreen{}).Render())
	mustContain(t, "/get-started", html.UnescapeString(gsTagRe.ReplaceAllString(page, "")),
		"go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest",
		"gofastr init myapp --no-entity\ncd myapp\ngo mod tidy\ngofastr dev",
		"gofastr verify\ngofastr build")
	blocks := extractGetStartedGoBlocks(t, page)
	next := func(file string) string {
		t.Helper()
		if len(blocks) == 0 || blocks[0].filename != file {
			t.Fatalf("expected next tutorial edit in %s, remaining: %v", file, blocks)
		}
		src := blocks[0].source
		blocks = blocks[1:]
		return src
	}
	root, work := gsRepoRoot(t), t.TempDir()
	cli := filepath.Join(work, "gofastr")
	if runtime.GOOS == "windows" {
		cli += ".exe"
	}
	project := filepath.Join(work, "myapp")
	run := func(dir, name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.WaitDelay = 5 * time.Second
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "APP_BASE_URL=https://writing.example")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
	}
	run(root, "go", "build", "-o", cli, "./cmd/gofastr")
	run(work, cli, "init", "myapp", "--no-entity")
	if err := gsCopyFile(filepath.Join(root, "go.sum"), filepath.Join(project, "go.sum")); err != nil {
		t.Fatal(err)
	}
	run(project, "go", "mod", "edit", "-require="+gsGoFastrModule+"@v0.0.0", "-replace="+gsGoFastrModule+"="+root)
	run(project, "go", "mod", "tidy")

	write := func(file string) { t.Helper(); gsWriteFile(t, filepath.Join(project, file), next(file)+"\n") }
	edit := func(file, anchor, rep string) {
		t.Helper()
		path := filepath.Join(project, file)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), anchor) != 1 {
			t.Fatalf("expected one %q in %s", anchor, file)
		}
		gsWriteFile(t, path, strings.Replace(string(data), anchor, rep, 1))
	}
	check := func() { run(project, "go", "build", "-o", os.DevNull, ".") }
	edit("screens.go", `Title:    "myapp",`, next("screens.go"))
	check()
	write("screens.go")
	const home, mount = `site.Register("/", &HomeScreen{}, nil)`, "fwApp.Mount(uihost.New(site,"
	edit("main.go", home, home+"\n"+next("main.go"))
	check()
	write("layout.go")
	edit("main.go", home, next("main.go")+"\n"+home)
	check()
	insertAfter := `ui.PageHeader(ui.PageHeaderConfig{Title: "Writing session"}),`
	addChild := func() {
		t.Helper()
		child := next("screens.go")
		edit("screens.go", insertAfter, insertAfter+"\n"+child)
		insertAfter = child
		check()
	}
	addChild()
	addChild()
	write("prompt.go")
	edit("main.go", mount, next("main.go")+"\n"+mount)
	addChild()
	if len(blocks) != 0 {
		t.Fatalf("untested tutorial edits: %v", blocks)
	}
	if !testing.Short() {
		run(project, cli, "verify")
		run(project, cli, "build")
		t.Run("browser", func(t *testing.T) { gsTryApp(t, project) })
	}
}

func gsTryApp(t *testing.T, project string) {
	server := exec.Command(filepath.Join(project, "bin", "server"))
	server.Dir = project
	server.Env = append(os.Environ(), "PORT=127.0.0.1:0", "APP_BASE_URL=https://writing.example")
	base, err := servertest.Start(t, server)
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, siteBrowserCtx(t),
		chromedp.Navigate(base+"/"), pageReady(),
		waitFor(`document.querySelector('h1').textContent === 'Writing room' && !window.__gofastr.loadedModules['headless-controls']`),
		evalVoid(`window.writingNav = document.querySelector('nav[aria-label="Main"]')`),
		chromedp.Click(chromedp.CSS(`main a[href="/session"]`)),
		waitFor(`location.pathname === '/session' && window.__gofastr.loadedModules['headless-controls']`),
		waitFor(`window.writingNav.isConnected && document.querySelector('h1').textContent === 'Writing session'`),
		evalVoid(`const minutes = document.querySelector('input[name="minutes"]'); minutes.value = 30; minutes.dispatchEvent(new Event('input', {bubbles:true}))`),
		chromedp.Click(chromedp.CSS(".fui-counter__inc")), chromedp.Click(chromedp.CSS(".fui-counter__inc")),
		waitFor(`document.querySelector('[data-cui-signal="rounds"]').textContent === '2'`),
		chromedp.Click(chromedp.CSS(`[data-cui-rpc="/islands/prompt"]`)),
		waitFor(`/^(A stranger|The last train|A postcard)/.test(document.querySelector('[data-cui-signal="prompt"]').textContent)`),
		waitFor(`document.querySelector('[data-hui-slider-output]').textContent === '30' && document.querySelector('[data-cui-signal="rounds"]').textContent === '2'`),
		chromedp.Click(chromedp.CSS(`nav[aria-label="Main"] a[href="/"]`)),
		waitFor(`location.pathname === '/' && window.writingNav.isConnected`),
		chromedp.Navigate(base+"/session"), pageReady(),
		waitFor(`document.querySelector('[data-cui-signal="rounds"]').textContent === '0'`),
	)
}

type gsCodeBlock struct{ filename, label, source string }

func extractGetStartedGoBlocks(t *testing.T, page string) []gsCodeBlock {
	t.Helper()
	files := regexp.MustCompile(`<span class="fui-code-block__file">(.*?)</span>`).FindAllStringSubmatch(page, -1)
	pres := regexp.MustCompile(`(?s)<pre[^>]*class="fui-code-block__body"[^>]*>(.*?)</pre>`).FindAllStringSubmatch(page, -1)
	if len(files) != len(pres) {
		t.Fatalf("code-block chrome mismatch: %d file headers vs %d body <pre>", len(files), len(pres))
	}
	var out []gsCodeBlock
	for i := range files {
		name := html.UnescapeString(gsTagRe.ReplaceAllString(files[i][1], ""))
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		parts := strings.Split(pres[i][1], `<span class="fui-code-block__line">`)
		lines := make([]string, 0, len(parts))
		for _, p := range parts[1:] {
			line := strings.TrimSuffix(strings.ReplaceAll(html.UnescapeString(gsTagRe.ReplaceAllString(p, "")), "\u200b", ""), "\n")
			lines = append(lines, line)
		}
		out = append(out, gsCodeBlock{filename: name, label: filepath.Base(name), source: strings.Join(lines, "\n")})
	}
	return out
}

func compileGetStartedSnippet(t *testing.T, src, label string) {
	t.Helper()
	repoRoot := gsRepoRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var goVer string
	for line := range strings.SplitSeq(string(data), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "go" {
			goVer = f[1]
			break
		}
	}
	dir := t.TempDir()
	gsWriteFile(t, filepath.Join(dir, "go.mod"), "module getstarted-gate\n\ngo "+goVer+"\n\nrequire "+gsGoFastrModule+" v0.0.0\n\nreplace "+gsGoFastrModule+" => "+repoRoot+"\n")
	if err := gsCopyFile(filepath.Join(repoRoot, "go.sum"), filepath.Join(dir, "go.sum")); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	gsWriteFile(t, filepath.Join(dir, "main.go"), src)
	build := exec.Command("go", "build", "-mod=mod", "-o", os.DevNull, ".")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("code block %q did not compile:\n%v\n--- source ---\n%s\n--- output ---\n%s", label, err, src, out)
	}
}

func gsRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func gsWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gsCopyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
