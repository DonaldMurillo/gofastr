package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

func newDevPeople(t *testing.T) devPeople {
	t.Helper()
	return devPeople{New(AuthConfig{DevMode: true, JWTSecret: "s", UserStore: NewEntityUserStore(setupTestDB(t), "users"), SessionStore: NewMemorySessionStore()})}
}

func TestDevSessionSignsInByEmailOrID(t *testing.T) {
	p := newDevPeople(t)
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "Ada@Example.com", "", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := p.DevCreateUser(ctx, "bob@example.com", "a long password", nil)
	if err != nil || !slices.Equal(bob.Roles, p.m.DefaultRoles()) || !slices.Equal(ada.Roles, []string{"admin"}) {
		t.Fatalf("bob = %+v, ada = %+v, %v", bob, ada, err)
	}
	if _, hash, err := p.m.UserStore().FindByEmail(ctx, "bob@example.com"); err != nil || !CheckPassword("a long password", hash) {
		t.Errorf("bob's password does not sign in: %v", err)
	}
	var seen User
	h := SessionMiddleware(p.m)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = GetCurrentUser(r.Context()) }))
	for _, who := range []string{"ada@example.com", "ADA@example.com", ada.ID} {
		cookie, err := p.DevSession(ctx, who)
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(cookie)
		seen = nil
		h.ServeHTTP(httptest.NewRecorder(), r)
		if seen == nil || seen.GetID() != ada.ID {
			t.Errorf("%s signed in as %v", who, seen)
		}
	}
	if _, err := p.DevSession(ctx, "eve@example.com"); err == nil || !strings.Contains(err.Error(), "dev_users") {
		t.Errorf("no such user: %v", err)
	}
	users, total, err := p.DevUsers(ctx, 10)
	if err != nil || total != 2 || len(users) != 2 {
		t.Errorf("users = %+v, %d, %v", users, total, err)
	}
}

func TestDevAccountWithNoRoles(t *testing.T) {
	p := newDevPeople(t)
	made, err := p.DevCreateUser(t.Context(), "none@example.com", "", []string{})
	if err != nil || len(made.Roles) != 0 {
		t.Fatalf("made = %+v, %v", made, err)
	}
	if stored, _, err := p.m.UserStore().FindByEmail(t.Context(), "none@example.com"); err != nil || len(stored.GetRoles()) != 0 {
		t.Errorf("stored = %+v, %v", stored, err)
	}
}

func TestDevAccountWithNoRolesIsOneWrite(t *testing.T) {
	p := newDevPeople(t)
	store, ok := p.m.UserStore().(*EntityUserStore)
	if !ok {
		t.Fatalf("store = %T", p.m.UserStore())
	}
	for email, tc := range map[string]struct{ give, want []string }{
		"nil@example.com":   {nil, []string{"user"}},
		"empty@example.com": {[]string{}, []string{}},
	} {
		if _, err := store.CreateUser(t.Context(), email, "hash", tc.give); err != nil {
			t.Fatal(err)
		}
		if u, _, err := store.FindByEmail(t.Context(), email); err != nil || !slices.Equal(u.GetRoles(), tc.want) {
			t.Errorf("SECURITY: [privilege] %s has %v, %v; want %v", email, u.GetRoles(), err, tc.want)
		}
	}
}

func TestDevSessionDoesNotSkipASecondFactor(t *testing.T) {
	p := newDevPeople(t)
	p.m.Use(enrolledCheckerPlugin{})
	ctx := context.Background()
	ada, err := p.DevCreateUser(ctx, "ada@example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie, err := p.DevSession(ctx, ada.ID); err == nil || !strings.Contains(err.Error(), "second factor") {
		t.Errorf("SECURITY: [2fa] a dev session was made for a user with a second factor: %v, %v", cookie, err)
	}
	if n := len(p.m.SessionStore().(*MemorySessionStore).sessions); n != 0 {
		t.Errorf("%d pending sessions left behind", n)
	}
}

func TestDevPeopleWithoutAUserStore(t *testing.T) {
	p := devPeople{New(AuthConfig{})}
	if _, err := p.DevCreateUser(t.Context(), "ada@example.com", "", nil); !errors.Is(err, errNoDevStore) {
		t.Errorf("create: %v", err)
	}
	if _, err := p.DevSession(t.Context(), "ada@example.com"); !errors.Is(err, errNoDevStore) {
		t.Errorf("session: %v", err)
	}
}

func TestAttachLeavesTheAppsOwnDevPeople(t *testing.T) {
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	m := newDevPeople(t).m

	app := framework.NewApp()
	m.attach(app)
	if _, ok := app.DevPeople().(devPeople); !ok {
		t.Errorf("without its own, the app has %T", app.DevPeople())
	}
	type ownPeople struct{ framework.DevPeople }
	app = framework.NewApp()
	app.SetDevPeople(ownPeople{})
	m.attach(app)
	if _, ok := app.DevPeople().(ownPeople); !ok {
		t.Errorf("the app's own accounts became %T", app.DevPeople())
	}
}
