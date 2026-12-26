package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestAssuranceCommand(t *testing.T) {
	root := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", "module example.com/test\n")
	writeFile("pkg/x/x.go", "package x\n")
	writeFile("pkg/x/x_test.go", `package x
import "testing"
func TestEx(t *testing.T) {}
func TestAll(t *testing.T) {}
func FuzzProp(f *testing.F) {}
`)
	writeFile("primitives/x/primitive.yml", `primitive: x
summary: Example.
code:
  - pkg/x/
invariants:
  - id: ex
    rule: Holds on examples.
    enforced_by:
      - test: pkg/x.TestEx
  - id: prop
    rule: Holds on properties.
    enforced_by:
      - property: pkg/x.FuzzProp
  - id: full
    rule: Holds exhaustively.
    enforced_by:
      - exhaustive: pkg/x.TestAll
`)

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"assurance"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("assurance exit %d: %s", code, errBuf.String())
	}
	for _, want := range []string{
		"assurance (all): 3 invariants",
		"formal:   1",
		"property: 1",
		"example:  1",
		"invariants with kind: exhaustive=1, analyzer=0, contract=0, check=0, property=1, model=0, test=1",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in output:\n%s", want, out.String())
		}
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"assurance", "x", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("assurance --json exit %d: %s", code, errBuf.String())
	}
	var rep primitives.AssuranceReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal json: %v\n%s", err, out.String())
	}
	if rep.Target != "x" || rep.Total != 3 || rep.Formal != 1 || rep.Property != 1 || rep.Example != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"assurance", "nope"}, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("unknown target exit = %d, want 2", code)
	}
}
