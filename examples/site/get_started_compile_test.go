package main

import (
	"bufio"
	"context"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

const gsGoFastrModule = "github.com/DonaldMurillo/gofastr"

func TestGetStartedGoBlocksCompile(t *testing.T) {
	page := string((&GetStartedScreen{}).Render())
	plain := html.UnescapeString(gsStripTags(page))
	for _, commands := range []string{
		"go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest",
		"gofastr init myapp --no-entity\ncd myapp\ngo mod tidy\ngofastr dev",
		"gofastr verify\ngofastr build",
	} {
		if !strings.Contains(plain, commands) {
			t.Fatalf("missing tutorial commands: %s", commands)
		}
	}
	blocks := extractGetStartedGoBlocks(t, page)
	next := func(file string) string {
		t.Helper()
		if len(blocks) == 0 || blocks[0].filename != file {
			t.Fatalf("expected next tutorial edit in %s, remaining blocks: %v", file, blocks)
		}
		source := blocks[0].source
		blocks = blocks[1:]
		return source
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
		cmd.Env = append(os.Environ(), "GOWORK=off")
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

	write := func(file string) {
		t.Helper()
		gsWriteFile(t, filepath.Join(project, file), next(file)+"\n")
	}
	edit := func(file, anchor, replacement string) {
		t.Helper()
		path := filepath.Join(project, file)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), anchor) != 1 {
			t.Fatalf("expected one %q in %s", anchor, file)
		}
		gsWriteFile(t, path, strings.Replace(string(data), anchor, replacement, 1))
	}
	check := func() { run(project, "go", "build", "-o", os.DevNull, ".") }
	edit("screens.go", `Title:    "myapp",`, next("screens.go"))
	check()
	write("screens.go")
	const home = `site.Register("/", &HomeScreen{}, nil)`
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
	const mount = "fwApp.Mount(uihost.New(site))"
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
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	server := exec.CommandContext(ctx, filepath.Join(project, "bin", "server"))
	server.Dir = project
	server.Env = append(os.Environ(), "PORT=127.0.0.1:0")
	server.WaitDelay = 5 * time.Second
	server.Stderr = os.Stderr
	stdout, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = server.Wait()
	}()
	var base string
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if _, addr, ok := strings.Cut(lines.Text(), "Server running at "); ok {
			base = addr
			break
		}
	}
	if base == "" {
		t.Fatalf("generated server did not report its address: %v", lines.Err())
	}
	if err := chromedp.Do(siteBrowserCtx(t),
		chromedp.Navigate(base+"/"), pageReady(),
		waitFor(`document.querySelector('h1').textContent === 'Writing room' && !window.__gofastr.loadedModules['headless-controls']`),
		chromedp.Evaluate[chromedp.Void](`window.writingNav = document.querySelector('nav[aria-label="Main"]')`),
		chromedp.Click(chromedp.CSS(`main a[href="/session"]`)),
		waitFor(`location.pathname === '/session' && window.__gofastr.loadedModules['headless-controls']`),
		waitFor(`window.writingNav.isConnected && document.querySelector('h1').textContent === 'Writing session'`),
		chromedp.Evaluate[chromedp.Void](`const minutes = document.querySelector('input[name="minutes"]'); minutes.value = 30; minutes.dispatchEvent(new Event('input', {bubbles:true}))`),
		chromedp.Click(chromedp.CSS(".fui-counter__inc")),
		chromedp.Click(chromedp.CSS(".fui-counter__inc")),
		waitFor(`document.querySelector('[data-cui-signal="rounds"]').textContent === '2'`),
		chromedp.Click(chromedp.CSS(`[data-cui-rpc="/islands/prompt"]`)),
		waitFor(`/^(A stranger|The last train|A postcard)/.test(document.querySelector('[data-cui-signal="prompt"]').textContent)`),
		waitFor(`document.querySelector('[data-hui-slider-output]').textContent === '30' && document.querySelector('[data-cui-signal="rounds"]').textContent === '2'`),
		chromedp.Click(chromedp.CSS(`nav[aria-label="Main"] a[href="/"]`)),
		waitFor(`location.pathname === '/' && window.writingNav.isConnected`),
		chromedp.Navigate(base+"/session"), pageReady(),
		waitFor(`document.querySelector('[data-cui-signal="rounds"]').textContent === '0'`),
	); err != nil {
		t.Fatal(err)
	}
}

type gsCodeBlock struct {
	filename string // from the CodeBlock chrome header
	label    string // subtest name (base filename)
	source   string // tag-stripped Go source, one line per rendered line
}

// extractGetStartedGoBlocks finds every framed ui.CodeBlock whose filename
// ends in .go and returns the tag-stripped source. Non-Go blocks (yaml,
// shell terminal output) are skipped. The CodeBlock chrome emits a stable
// pair, a <span class="fui-code-block__file">NAME</span> header and a
// <pre class="fui-code-block__body">…</pre> body, in document order; we pair
// them by count. If the framework reshapes that chrome the count check fails
// loudly, which is the intent: the gate must track what the page renders.
func extractGetStartedGoBlocks(t *testing.T, page string) []gsCodeBlock {
	t.Helper()
	fileRe := regexp.MustCompile(`<span class="fui-code-block__file">(.*?)</span>`)
	preRe := regexp.MustCompile(`(?s)<pre[^>]*class="fui-code-block__body"[^>]*>(.*?)</pre>`)
	files := fileRe.FindAllStringSubmatch(page, -1)
	pres := preRe.FindAllStringSubmatch(page, -1)
	if len(files) != len(pres) {
		t.Fatalf("code-block chrome shape changed: %d file headers vs %d body <pre> blocks", len(files), len(pres))
	}
	var out []gsCodeBlock
	for i := range files {
		name := html.UnescapeString(gsStripTags(files[i][1]))
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		lines := gsSplitLines(pres[i][1])
		out = append(out, gsCodeBlock{
			filename: name,
			label:    filepath.Base(name),
			source:   strings.Join(lines, "\n"),
		})
	}
	return out
}

var gsTagRe = regexp.MustCompile(`<[^>]*>`)

func gsStripTags(s string) string { return gsTagRe.ReplaceAllString(s, "") }

// gsSplitLines reverses the CodeBlock line wrapping back into source lines.
// Each rendered line is wrapped in <span class="fui-code-block__line">…</span>;
// tokens inside are further <span class="tk-*">text</span> spans (or escaped
// plain text). Splitting on the line-wrapper open tag, then stripping every
// remaining tag and unescaping entities, reconstructs the exact Go source,
// the token palette only adds styling, never alters text.
func gsSplitLines(body string) []string {
	const lineOpen = `<span class="fui-code-block__line">`
	parts := strings.Split(body, lineOpen)
	lines := make([]string, 0, len(parts))
	for _, p := range parts[1:] { // [0] is the preamble before the first line
		line := html.UnescapeString(gsStripTags(p))
		line = strings.ReplaceAll(line, "\u200b", "") // blank-line zero-width space
		line = strings.TrimSuffix(line, "\n")         // every line but the last ends in its own newline
		lines = append(lines, line)
	}
	return lines
}

// compileGetStartedSnippet writes the wrapped source into a throwaway module
// whose go.mod points the framework at the local working tree via a replace
// directive (plus a copied go.sum so transitive deps resolve offline), then
// builds it. Mirrors the mechanism in cmd/gofastr/readme_quickstart_test.go
// and init_reliability_test.go.
func compileGetStartedSnippet(t *testing.T, src, label string) {
	t.Helper()
	repoRoot := gsRepoRoot(t)
	goVer, err := gsGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module getstarted-gate\n\ngo " + goVer + "\n\nrequire " + gsGoFastrModule + " v0.0.0\n\nreplace " + gsGoFastrModule + " => " + repoRoot + "\n"
	gsWriteFile(t, filepath.Join(dir, "go.mod"), goMod)
	if err := gsCopyFile(filepath.Join(repoRoot, "go.sum"), filepath.Join(dir, "go.sum")); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	gsWriteFile(t, filepath.Join(dir, "main.go"), src)

	// The ambient build cache is shared on purpose: the module replaces the
	// framework with this working tree, so the cache already holds its
	// objects, and a fresh GOCACHE recompiled the framework from nothing
	// for every snippet (seconds each; cmd/gofastr dropped the same
	// override). -o os.DevNull type-checks and compiles without writing a
	// binary nobody runs.
	build := exec.Command("go", "build", "-mod=mod", "-o", os.DevNull, ".")
	build.Dir = dir
	out, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("/get-started code block %q did not compile against the local tree:\n%v\n--- source ---\n%s\n--- build output ---\n%s",
			label, err, src, out)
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

func gsGoVersion(repoRoot string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "go" {
			return f[1], nil
		}
	}
	return "", os.ErrNotExist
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
