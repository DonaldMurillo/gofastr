package localfirst

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// raw posts a sync as b's browser would, with a body a changed client could send.
func (b *browser) raw(req syncRequest) (int, syncResponse, string) {
	b.t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		b.t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodPost, b.server.base+Path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", b.serverToken())
	res, err := b.client().Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out syncResponse
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, string(raw)
}

func (b *browser) id() string { return b.copy.b.device.now().User.ID }

func empty() held { return held{Digests: []string{""}} }

func TestSecurity_SyncNeverShowsAnotherPersonsRows(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		ana, ben := signedUp(t, s, "ana@example.com"), signedUp(t, s, "ben@example.com")
		secret := ana.create("tasks", map[string]any{"title": "Ana's secret"})
		ana.sync()

		status, _, body := ben.raw(syncRequest{User: ben.id(), Have: map[string]held{"tasks": empty(), "lists": empty()}})
		if status != http.StatusOK || strings.Contains(body, secret) || strings.Contains(body, "secret") {
			t.Fatalf("ben was sent ana's row, or its id: %d %s", status, body)
		}
		set := map[string]json.RawMessage{"title": json.RawMessage(`"mine now"`), "userId": json.RawMessage(`"` + ben.id() + `"`)}
		for name, o := range map[string]op{
			"change": {Entity: "tasks", ID: secret, Set: set},
			"create": {Entity: "tasks", ID: secret, New: true, Set: set},
			"delete": {Entity: "tasks", ID: secret, Delete: true},
		} {
			status, _, body := ben.raw(syncRequest{User: ben.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
			if status != http.StatusOK || strings.Contains(body, "secret") {
				t.Errorf("%s: %d %s", name, status, body)
			}
		}
		wantRows(t, s, "tasks", "title", map[string]string{secret: "Ana's secret"})
		wantRows(t, s, "tasks", "user_id", map[string]string{secret: ana.id()})
	})
}

func TestSecurity_SyncRunsTheRoutesGates(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		tag := testID(1)
		if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag); err != nil {
			t.Fatal(err)
		}
		none, reader := signedUp(t, s, "none@example.com"), signedUp(t, s, "reader@example.com", "reader")
		staff := signedUp(t, s, "staff@example.com", "staff")
		wantRows(t, none.copy, "tags", "name", map[string]string{})
		wantRows(t, reader.copy, "tags", "name", map[string]string{tag: "red"})

		blue := map[string]json.RawMessage{"name": json.RawMessage(`"blue"`)}
		for _, b := range []*browser{none, reader} {
			for _, o := range []op{{ID: tag, Set: blue}, {ID: testID(2), New: true, Set: blue}, {ID: tag, Delete: true}} {
				o.Entity = "tags"
				_, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
				if len(out.Refused) != 1 || out.Refused[0].Status != http.StatusForbidden {
					t.Errorf("%+v was not refused: %s", o, body)
				}
			}
		}
		wantRows(t, s, "tags", "name", map[string]string{tag: "red"})

		staff.patch("tags", tag, map[string]any{"name": "blue"})
		staff.sync()
		wantRows(t, s, "tags", "name", map[string]string{tag: "blue"})

		// A role taken away takes the rows with it.
		s.setRoles(t, "reader@example.com")
		reader.sync()
		wantRows(t, reader.copy, "tags", "name", map[string]string{})
	})
}

func TestSecurity_ChangesAreNeverAppliedAsSomebodyElse(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	ana, ben := signedUp(t, s, "ana@example.com"), signedUp(t, s, "ben@example.com")
	o := op{Entity: "tasks", ID: testID(1), New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`"Ana's"`)}}
	status, out, _ := ben.raw(syncRequest{User: ana.id(), Ops: []op{o}, Have: map[string]held{"tasks": empty()}})
	if status != http.StatusConflict || len(out.Buckets) != 0 {
		t.Fatalf("status = %d with %d buckets, want 409 with none", status, len(out.Buckets))
	}
	wantRows(t, s, "tasks", "title", map[string]string{})
}

func TestSecurity_SyncNeedsASessionAndAToken(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := openBrowser(t, s)
	if status, _, _ := b.raw(syncRequest{}); status != http.StatusUnauthorized {
		t.Errorf("a sync with no session answered %d, want 401", status)
	}
	register(t, s, "ana@example.com")
	b.signIn("ana@example.com")
	res, err := b.client().Post(s.base+Path, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("a sync with no CSRF token answered %d, want 403", res.StatusCode)
	}
}

func TestMalformedSyncIsRefused(t *testing.T) {
	t.Parallel()
	onBoth(t, func(t *testing.T, s *half) {
		b := signedUp(t, s, "ana@example.com")
		for name, req := range map[string]syncRequest{
			"too many ops":      {Ops: make([]op, maxOps+1)},
			"no digests":        {Have: map[string]held{"tasks": {}}},
			"negative bits":     {Have: map[string]held{"tasks": {Bits: -1}}},
			"too many bits":     {Have: map[string]held{"tasks": {Bits: 40, Digests: []string{""}}}},
			"too few digests":   {Have: map[string]held{"tasks": {Bits: 2, Digests: []string{""}}}},
			"digests past bits": {Have: map[string]held{"tasks": {Digests: []string{"", ""}}}},
		} {
			req.User = b.id()
			if status, _, body := b.raw(req); status != http.StatusBadRequest {
				t.Errorf("%s: %d %s, want 400", name, status, body)
			}
		}
		for name, o := range map[string]op{
			"unknown entity": {Entity: "auth_users", ID: testID(1), Delete: true},
			"id not a uuid":  {Entity: "tasks", ID: "x", New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`"t"`)}},
			"NUL in the id":  {Entity: "tasks", ID: testID(1) + "\x00", Delete: true},
			"field not JSON": {Entity: "tasks", ID: testID(1), New: true, Set: map[string]json.RawMessage{"title": json.RawMessage(`{"a":1}`)}},
		} {
			status, out, body := b.raw(syncRequest{User: b.id(), Ops: []op{o}, Have: map[string]held{}})
			if status != http.StatusOK || len(out.Refused) != 1 || out.Refused[0].Status < 400 || out.Refused[0].Status > 499 {
				t.Errorf("%s: %d %s, want one refusal", name, status, body)
			}
		}
		wantRows(t, s, "tasks", "title", map[string]string{})
	})
}

func TestSyncTakesOnlyJSON(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	for name, c := range map[string]struct {
		media, body string
		want        int
	}{
		"a form":        {"application/x-www-form-urlencoded", "user=" + b.id(), http.StatusUnsupportedMediaType},
		"no media type": {"", `{}`, http.StatusUnsupportedMediaType},
		"not JSON":      {"application/json", `{`, http.StatusBadRequest},
		"two users":     {"application/json", `{"user":"` + b.id() + `","User":"x","have":{}}`, http.StatusBadRequest},
		"two ids":       {"application/json", `{"user":"` + b.id() + `","ops":[{"entity":"tasks","id":"1","ID":"2"}],"have":{}}`, http.StatusBadRequest},
		"over 1 MiB":    {"application/json", `{"user":"` + pad(1, 1<<20) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		r, _ := http.NewRequest(http.MethodPost, s.base+Path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", c.media)
		r.Header.Set("X-CSRF-Token", b.serverToken())
		res, err := b.client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, res.StatusCode, c.want)
		}
	}
}

func TestMoreRowsThanABrowserHoldsIsRefused(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{maxRows: 3})
	b := signedUp(t, s, "ana@example.com")
	for i := range 4 {
		if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, 't', 'todo')`, testID(i), b.id()); err != nil {
			t.Fatal(err)
		}
	}
	status, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{"tasks": empty()}})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "tasks") {
		t.Fatalf("status = %d %s, want 422 naming the entity", status, body)
	}
	if err := b.copy.b.Sync(t.Context()); err == nil || errors.Is(err, errOffline) {
		t.Fatalf("the browser's sync = %v, want the refusal", err)
	}
}

// A scoped token may do what its scopes name, and a sync reads and writes
// every entity at once.
func TestSecurity_ScopedTokenCannotSync(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{more: func(app *framework.App, browser bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("token") != "" {
					r = r.WithContext(access.WithHeldScopes(r.Context(), []string{"tasks:read"}))
				}
				next.ServeHTTP(w, r)
			})
		})
	}})
	b := signedUp(t, s, "ana@example.com")
	b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	for _, method := range []string{"GET", "POST"} {
		r, _ := http.NewRequest(method, s.base+Path+"?token=1", strings.NewReader(`{"user":"`+b.id()+`"}`))
		r.Header.Set("X-CSRF-Token", b.serverToken())
		res, err := b.client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden || strings.Contains(string(body), "ana@") {
			t.Errorf("%s with a scoped token: %d %s", method, res.StatusCode, body)
		}
	}
}
