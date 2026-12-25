package verifycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyAuditFlagTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/verifyaudit\n\ngo 1.26\n",
		"main.go": `package main

import (
	"fmt"
	"net/http"
)

func handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, "<!doctype html><html><body>Hi</body></html>")
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestHandler(t *testing.T) {}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Text mode: advisory GOFASTR2007 stays exit 0 while printing the code audit summary.
	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--root", dir})
	if code != 0 {
		t.Fatalf("verify --audit exited %d, want 0 for advisory-only finding:\n%s", code, out)
	}
	if !strings.Contains(out, "GoFastr Code & Recipe Audit") || !strings.Contains(out, "GOFASTR2007") {
		t.Fatalf("expected code audit report with GOFASTR2007 in text output:\n%s", out)
	}

	// JSON mode: attaches "code_audit" object alongside verify diagnostics.
	jout, jcode := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--root", dir})
	if jcode != 0 {
		t.Fatalf("verify --audit --json exited %d, want 0:\n%s", jcode, jout)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jout), &parsed); err != nil {
		t.Fatalf("invalid JSON from verify --audit --json: %v\n%s", err, jout)
	}
	ca, ok := parsed["code_audit"].(map[string]any)
	if !ok {
		t.Fatalf("expected code_audit object in JSON output, got keys: %v", parsed)
	}
	if _, ok := ca["audit_findings"]; !ok {
		t.Fatalf("expected audit_findings inside code_audit JSON: %v", ca)
	}
}
