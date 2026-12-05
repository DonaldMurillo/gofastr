package appgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

// clientZeroTest answers a record and a page whose last field does not
// decode. encoding/json fills the fields before it, so a method that
// returned what it had decoded would hand back half a record beside the
// error.
const clientZeroTest = `package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFailedDecodeReturnsZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/p1") {
			w.Write([]byte(` + "`" + `{"data":{"id":"p1","title":5}}` + "`" + `))
			return
		}
		w.Write([]byte(` + "`" + `{"data":[{"id":"p1"}],"total":"x"}` + "`" + `))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, nil)
	ctx := context.Background()
	got, err := c.GetPosts(ctx, "p1")
	if err == nil || got != (Posts{}) {
		t.Errorf("GetPosts = %+v, %v; want the zero Posts and a decode error", got, err)
	}
	list, err := c.ListPosts(ctx, nil)
	if err == nil || list.Data != nil || list.Total != 0 {
		t.Errorf("ListPosts = %+v, %v; want the zero page and a decode error", list, err)
	}
}
`

// A typed method that fails to decode returns its type's zero value with
// the error, not the fields decoded before the failure.
func TestClientFailedDecodeReturnsZero(t *testing.T) {
	decls := []framework.EntityDeclaration{
		{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}},
	}
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/client\n\ngo 1.21\n")
	clitest.WriteTestFile(t, filepath.Join(dir, "client.go"), renderClient(decls))
	clitest.WriteTestFile(t, filepath.Join(dir, "zero_test.go"), clientZeroTest)
	cmd := exec.Command("go", "test", "-count=1", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client: %v\n%s", err, out)
	}
}
