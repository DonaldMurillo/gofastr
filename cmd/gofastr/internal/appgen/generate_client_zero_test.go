package appgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

// clientZeroTest answers a record and a page whose last field does not
// decode, through each decode helper: a get and a state move (singleAs), a
// list, a create with a file (withFilesAs) and an endpoint (jsonAs).
// encoding/json fills the fields before the bad one, so a method that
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
		switch {
		case strings.HasSuffix(r.URL.Path, "/feature"):
			w.Write([]byte(` + "`" + `{"id":"p1","title":5}` + "`" + `))
		case r.Method == http.MethodGet && r.URL.Path == "/posts":
			w.Write([]byte(` + "`" + `{"data":[{"id":"p1"}],"total":"x"}` + "`" + `))
		default:
			w.Write([]byte(` + "`" + `{"data":{"id":"p1","title":5}}` + "`" + `))
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, nil)
	ctx := context.Background()
	records := map[string]func() (Posts, error){
		"GetPosts":     func() (Posts, error) { return c.GetPosts(ctx, "p1") },
		"PublishPosts": func() (Posts, error) { return c.PublishPosts(ctx, "p1") },
		"CreatePostsWithFiles": func() (Posts, error) {
			return c.CreatePostsWithFiles(ctx, PostsInput{Title: "t"}, PostsFiles{Cover: &FilePart{Name: "a.txt", Body: strings.NewReader("a")}})
		},
		"Feature": func() (Posts, error) { return c.Feature(ctx, "p1") },
	}
	for name, call := range records {
		if got, err := call(); err == nil || got != (Posts{}) {
			t.Errorf("%s = %+v, %v; want the zero Posts and a decode error", name, got, err)
		}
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
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/client\n\ngo 1.21\n")
	clitest.WriteTestFile(t, filepath.Join(dir, "client.go"), renderClient(clientZeroDecls()))
	clitest.WriteTestFile(t, filepath.Join(dir, "zero_test.go"), clientZeroTest)
	cmd := exec.Command("go", "test", "-count=1", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated client: %v\n%s", err, out)
	}
}

// clientZeroDecls is one entity with a file field, a state move and an
// endpoint that returns it, so its client has a method on each decode helper.
func clientZeroDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "cover", Type: "file"},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}, Default: "draft"},
		},
		States: &framework.StatesConfig{Field: "status", Initial: []string{"draft"}, Transitions: []framework.Transition{{Key: "publish", From: []string{"draft"}, To: "live"}}},
		Endpoints: []framework.Endpoint{{Name: "feature", Method: "POST", Path: "{id}/feature", SDK: true, Returns: "posts",
			InputSchema: []schema.Field{{Name: "id", Type: schema.String, Required: true}}}},
	}}
}
