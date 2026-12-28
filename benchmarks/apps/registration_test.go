package apps_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type invalidEntityFixture struct {
	app, receiver, entity string
	viaEntity             bool
}

//gofastr:test-reads benchmarks/apps/crud/main.go
//gofastr:test-reads benchmarks/apps/full/main.go
func TestBenchRejectsInvalidEntities(t *testing.T) {
	if testing.Short() {
		t.Skip("builds benchmark binaries")
	}
	fixtures := []invalidEntityFixture{
		{"crud", "app", "posts", true},
		{"full", "fwApp", "authors", false},
		{"full", "fwApp", "posts", false},
		{"full", "fwApp", "comments", false},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.app+"/"+fixture.entity, func(t *testing.T) {
			runInvalidEntityFixture(t, fixture)
		})
	}
}

func runInvalidEntityFixture(t *testing.T, fixture invalidEntityFixture) {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(fixture.app, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	text := injectBlankEntityName(t, string(source), fixture)
	binary := buildFixtureBinary(t, text)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary)
	command.Env = append(os.Environ(), "PORT=0", "GOFASTR_ISOLATION=off")
	output, err := command.CombinedOutput()
	if err == nil || ctx.Err() != nil || !strings.Contains(string(output), "name must not be empty") {
		t.Fatalf("benchmark did not fail at registration: %v\n%s", err, output)
	}
}

func injectBlankEntityName(t *testing.T, text string, fixture invalidEntityFixture) string {
	t.Helper()
	if fixture.viaEntity {
		call := fixture.receiver + `.Entity("` + fixture.entity + `",`
		if !strings.Contains(text, call) {
			t.Fatalf("registration missing: %s", call)
		}
		return strings.Replace(text, call, fixture.receiver+`.Entity("",`, 1)
	}
	call := fixture.receiver + ".Registry.Register(" + fixture.entity + ")"
	position := strings.Index(text, call)
	if position < 0 {
		t.Fatalf("registration missing: %s", call)
	}
	line := strings.LastIndex(text[:position], "\n") + 1
	return text[:line] + "\t" + fixture.entity + ".Config.Name = \"\"\n" + text[line:]
}

func buildFixtureBinary(t *testing.T, source string) string {
	t.Helper()
	directory := t.TempDir()
	mainFile := filepath.Join(directory, "main.go")
	if err := os.WriteFile(mainFile, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "benchmark")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", binary, mainFile).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, output)
	}
	return binary
}
