package generatecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestHashEntitiesDir_Stable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[{"name":"title","type":"string"}]}`)
	if first, second := hashEntitiesDir(dir), hashEntitiesDir(dir); first != second || first == "" {
		t.Fatalf("unstable/empty hash: %q vs %q", first, second)
	}
}

func TestHashEntitiesDir_DetectsContentChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "posts.json")
	writeFile(t, path, `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	writeFile(t, path, `{"name":"posts","fields":[{"name":"title","type":"string"}]}`)
	if h2 := hashEntitiesDir(dir); h1 == h2 {
		t.Fatalf("hash unchanged after edit: %q", h1)
	}
}

func TestHashEntitiesDir_DetectsFileLifecycle(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	users := filepath.Join(dir, "users.json")
	writeFile(t, users, `{"name":"users","fields":[]}`)
	if hashEntitiesDir(dir) == h1 {
		t.Fatal("hash unchanged after adding file")
	}
	noErr(t, os.Remove(users))
	if h3 := hashEntitiesDir(dir); h3 != h1 {
		t.Fatalf("hash did not restore: %q vs %q", h1, h3)
	}
}

func TestHashEntitiesDir_MissingDirIsStable(t *testing.T) {
	if h1, h2 := hashEntitiesDir("/does/not/exist"), hashEntitiesDir("/also/does/not/exist"); h1 != h2 {
		t.Fatalf("empty-state hash mismatch: %q vs %q", h1, h2)
	}
}

func TestHashEntitiesDir_IgnoresNonJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "posts.json"), `{"name":"posts","fields":[]}`)
	h1 := hashEntitiesDir(dir)
	writeFile(t, filepath.Join(dir, "README.md"), "hello")
	if h2 := hashEntitiesDir(dir); h1 != h2 {
		t.Fatalf("non-json file affected hash: %q vs %q", h1, h2)
	}
}

func TestHashGenerateInputsWithConfigDetectsExtensionCommandChange(t *testing.T) {
	dir := t.TempDir()
	tools := filepath.Join(dir, "tools")
	noErr(t, os.Mkdir(tools, 0o755))
	extPath := filepath.Join(tools, "ext.sh")
	noErr(t, os.WriteFile(extPath, []byte("#!/bin/sh\nprintf one\n"), 0o755))
	writeFile(t, filepath.Join(dir, "input.json"), `{"ok":true}`)
	configPath := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, configPath, `
version: 1
codegen:
  output: generated
  generators:
    - name: custom/report
      extension: report
      source:
        type: json_file
        path: input.json
  extensions:
    - name: report
      command: ["./tools/ext.sh"]
`)
	h1 := hashGenerateInputs(appgen.GenerateOptions{ConfigPath: configPath})
	noErr(t, os.WriteFile(extPath, []byte("#!/bin/sh\nprintf two\n"), 0o755))
	if h2 := hashGenerateInputs(appgen.GenerateOptions{ConfigPath: configPath}); h1 == h2 {
		t.Fatalf("hash unchanged after extension edit: %q", h1)
	}
}

func TestHashGenerateInputsWithInvalidConfigDetectsConfigFix(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, configPath, "version: nope\ncodegen:\n  output: generated\n")
	opts := appgen.GenerateOptions{ConfigPath: configPath}
	h1 := hashGenerateInputs(opts)
	writeFile(t, configPath, "version: still-nope\n")
	if hashGenerateInputs(opts) == h1 {
		t.Fatal("hash unchanged after editing invalid config")
	}
	writeFile(t, configPath, "version: 1\ncodegen:\n  output: generated\n  generators:\n    - name: go/entities\n")
	if hashGenerateInputs(opts) == h1 {
		t.Fatalf("hash unchanged after config fix: %q", h1)
	}
}

func TestWatchJSONFlagErrors(t *testing.T) {
	output, err := exec.Command(clitest.BuildGofastrBinary(t), "generate", "--watch", "--json", "--unknown").Output()
	if err == nil || !json.Valid(output) {
		t.Fatalf("invalid watch flags must produce one JSON error: %v\n%s", err, output)
	}
}

func TestWatchJSONCyclesStayReadable(t *testing.T) {
	binary, root := clitest.BuildGofastrBinary(t), t.TempDir()
	extension := clitest.WriteReportExtension(t, root, "")
	config := "version: 1\ncodegen:\n  output: gen\n  generators:\n    - name: custom/report\n      extension: report\n      source:\n        type: json_file\n        path: input.json\n  extensions:\n    - name: report\n      command: " + extension + "\n"
	clitest.WriteSettings(t, root, config)
	input := filepath.Join(root, "input.json")
	writeFile(t, input, `{"save":1}`)
	w := startJSONWatch(t, binary, root)
	for index, content := range []string{`{"save":1}`, `{"save":2}`, `invalid json`, `{"save":3}`} {
		if index > 0 {
			replaceFile(t, input, content)
		}
		w.expectCycle(t, index, index == 2)
		time.Sleep(350 * time.Millisecond)
	}
}

type watchCycle struct {
	Errors []json.RawMessage `json:"errors"`
	Files  []json.RawMessage `json:"files"`
}

type jsonWatch struct {
	ctx      context.Context
	stderr   *clitest.SyncBuffer
	results  chan watchCycle
	failures chan error
}

func startJSONWatch(t *testing.T, binary, root string) *jsonWatch {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	command := exec.CommandContext(ctx, binary, "generate", "--watch", "--json", "--config=gofastr.settings.yml")
	command.Dir = root
	w := &jsonWatch{ctx: ctx, stderr: &clitest.SyncBuffer{}, results: make(chan watchCycle), failures: make(chan error, 1)}
	command.Stderr = w.stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = command.Wait() })
	go w.read(stdout)
	return w
}

func (w *jsonWatch) read(stdout io.Reader) {
	decoder := json.NewDecoder(stdout)
	for {
		var result watchCycle
		if err := decoder.Decode(&result); err != nil {
			w.failures <- err
			return
		}
		select {
		case w.results <- result:
		case <-w.ctx.Done():
			return
		}
	}
}

func (w *jsonWatch) expectCycle(t *testing.T, index int, wantErrors bool) {
	t.Helper()
	select {
	case result := <-w.results:
		if (len(result.Errors) > 0) != wantErrors {
			t.Fatalf("cycle %d unexpected errors: %s", index, fmt.Sprint(result.Errors))
		}
		if !wantErrors && len(result.Files) == 0 {
			t.Fatalf("cycle %d produced no files", index)
		}
	case err := <-w.failures:
		t.Fatalf("cycle %d corrupted stdout: %v; stderr: %s", index, err, w.stderr.String())
	case <-w.ctx.Done():
		t.Fatalf("cycle %d did not finish: %s", index, w.stderr.String())
	}
}

func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	writeFile(t, tmp, content)
	noErr(t, os.Rename(tmp, path))
}

func assertHashShifts(t *testing.T, opts appgen.GenerateOptions, prev string, label string) string {
	t.Helper()
	cur := hashGenerateInputs(opts)
	if cur == prev {
		t.Fatalf("%s did not change watch hash", label)
	}
	return cur
}

func TestWatchTracksEnclosingModule(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "nested"}[nested], func(t *testing.T) {
			root := t.TempDir()
			dir := root
			if nested {
				dir = filepath.Join(root, "tools", "project")
				noErr(t, os.MkdirAll(dir, 0o755))
			}
			config := filepath.Join(dir, "gofastr.settings.yml")
			writeFile(t, config, "version: 1\ncodegen:\n  generators:\n    - name: cli\n")
			opts := appgen.GenerateOptions{ConfigPath: config}
			prev := hashGenerateInputs(opts)
			for _, mod := range []string{"example.com/first", "example.org/renamed"} {
				writeFile(t, filepath.Join(root, "go.mod"), "module "+mod+"\n\ngo 1.27\n")
				prev = assertHashShifts(t, opts, prev, "module "+mod)
			}
			noErr(t, os.Remove(filepath.Join(root, "go.mod")))
			assertHashShifts(t, opts, prev, "module removal")
		})
	}
}

func TestWatchTracksOwnedStyleInputs(t *testing.T) {
	dir := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(dir, "site"), 0o755))
	config := filepath.Join(dir, "gofastr.settings.yml")
	writeFile(t, config, "version: 1\ncodegen:\n  generators:\n    - name: styles\n      config:\n        patterns: [./site/...]\n")
	opts := appgen.GenerateOptions{ConfigPath: config}
	prev := hashGenerateInputs(opts)
	for _, name := range []string{"card.style.css", "brand.tokens.css"} {
		path := filepath.Join(dir, "site", name)
		for _, content := range []string{".a{color:inherit}", ".a{color:currentColor}"} {
			writeFile(t, path, content)
			prev = assertHashShifts(t, opts, prev, name)
		}
		noErr(t, os.Remove(path))
		prev = assertHashShifts(t, opts, prev, name+" removal")
	}
	writeFile(t, filepath.Join(dir, "outside.style.css"), "ignored")
	if hashGenerateInputs(opts) != prev {
		t.Fatal("style outside configured patterns changed watch hash")
	}
}

func TestWatchHashesCLIOpenAPIDoc(t *testing.T) {
	for _, entry := range []string{"cli", "sdk"} {
		t.Run(entry, func(t *testing.T) {
			dir := cliTempModule(t)
			clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: "+entry+"\n      config:\n        from_openapi: openapi.json\n")
			doc := filepath.Join(dir, "openapi.json")
			writeFile(t, doc, `{"a":1}`)
			before := hashGenerateInputs(appgen.GenerateOptions{})
			writeFile(t, doc, `{"a":2}`)
			assertHashShifts(t, appgen.GenerateOptions{}, before, entry+" OpenAPI doc")
		})
	}
}

func TestWatchHashFollowsEntitiesOnly(t *testing.T) {
	dir := cliTempModule(t)
	opts := appgen.GenerateOptions{}
	before := hashGenerateInputs(opts)
	client := filepath.Join(dir, "entities", "client", "client.go")
	writeFile(t, client, readFileT(t, client)+"\n// rebuilt\n")
	if hashGenerateInputs(opts) != before {
		t.Fatal("rewriting entities/client moved watch hash")
	}
	writeFile(t, filepath.Join(dir, "entities", "NOTES.md"), "notes\n")
	if hashGenerateInputs(opts) != before {
		t.Fatal("non-Go file in entities/ moved watch hash")
	}
	addPostsField(t, dir)
	assertHashShifts(t, opts, before, "entity edit")
}
