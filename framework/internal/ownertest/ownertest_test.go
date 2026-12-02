package ownertest

import (
	"context"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

type user struct{ id string }

func (u *user) GetID() string { return u.id }

type otherUser struct{ id string }

func (u *otherUser) GetID() string { return u.id }

func TestInstallOwnsOnlyItsUserTypeAndRestores(t *testing.T) {
	prev := owner.GetExtractor()
	t.Run("installed", func(t *testing.T) {
		Install[*user](t)
		if id, ok := owner.Get(handler.SetUser(context.Background(), &user{id: "u1"})); !ok || id != "u1" {
			t.Fatalf("owner of *user = %v, %v; want u1", id, ok)
		}
		if id, ok := owner.Get(handler.SetUser(context.Background(), &otherUser{id: "u2"})); ok {
			t.Fatalf("another user type resolved to owner %v", id)
		}
		if id, ok := owner.Get(context.Background()); ok {
			t.Fatalf("no user resolved to owner %v", id)
		}
	})
	if got := owner.GetExtractor(); (got == nil) != (prev == nil) {
		t.Fatal("the extractor in place before the test was not restored")
	}
}

//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/framework/internal/ownertest
func TestSweepOnlyTestCodeImportsOwnertest(t *testing.T) {
	const self = "github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	root := filepath.Join("..", "..", "..")
	kit := filepath.Join(root, "framework", "internal", "pmtestkit") + string(filepath.Separator)
	err := filepath.WalkDir(filepath.Join(root, "framework"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, kit) {
			return err
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if perr != nil {
			return nil
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == self {
				t.Errorf("%s imports ownertest outside test code", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
