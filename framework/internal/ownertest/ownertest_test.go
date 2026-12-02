package ownertest

import (
	"context"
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
