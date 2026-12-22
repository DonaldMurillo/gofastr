package sync_test

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"localfirst/notes"
	"localfirst/sync"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func open(t *testing.T, name string) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func start(t *testing.T, app *framework.App, d *sql.DB, run func() error) *crud.CrudHandler {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case <-app.ServicesReady():
	case err := <-done:
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { app.Shutdown(context.Background()); <-done; d.Close() })
	return app.MustCrudHandler("notes")
}

// pair is a server and one replica holding the same synced note.
func pair(t *testing.T) (server, local *crud.CrudHandler, rep *sync.Replica, id string) {
	t.Helper()
	const secret = "0123456789abcdef0123456789abcdef"
	sd, ld := open(t, "server.db"), open(t, "local.db")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sa := notes.Build(sd, secret, "server")
	sync.Serve(sa, sd, "notes")
	server = start(t, sa, sd, func() error { return sa.Serve(ln) })
	la := notes.Build(ld, secret, "local")
	rep = sync.Follow(la, ld, "notes", []string{"title", "body"}, "http://"+ln.Addr().String())
	local = start(t, la, ld, func() error { return la.Run(context.Background(), framework.ServicesHost()) })
	row, err := local.CreateOne(ctx, map[string]any{"title": "Trip", "body": "pack"})
	if err != nil {
		t.Fatal(err)
	}
	id = row["id"].(string)
	mustSync(t, rep)
	if title(t, server, id) != "Trip" {
		t.Fatal("the note did not reach the server")
	}
	return server, local, rep, id
}

var ctx = notes.UserCtx(context.Background())

func mustSync(t *testing.T, rep *sync.Replica) {
	t.Helper()
	if _, _, bad, err := rep.Sync(ctx); err != nil || len(bad) != 0 {
		t.Fatalf("sync: rejected %v, err %v", bad, err)
	}
}

// title is the note's title, or "" when it is gone.
func title(t *testing.T, ch *crud.CrudHandler, id string) string {
	t.Helper()
	row, err := ch.GetOne(ctx, id, nil)
	if crud.IsNotFound(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return row["title"].(string)
}

type during struct{ fn func() }

func (d during) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	d.fn()
	return res, err
}

func TestFailedLocalReadIsNotADelete(t *testing.T) {
	server, local, rep, id := pair(t)
	if _, err := local.UpdateOne(ctx, id, map[string]any{"title": "Trip to Oslo"}); err != nil {
		t.Fatal(err)
	}
	fields := rep.Fields
	rep.Fields = []string{"no_such_column"}
	if _, _, _, err := rep.Sync(ctx); err == nil {
		t.Error("sync hid the failed read")
	}
	if title(t, server, id) == "" {
		t.Fatal("a failed read in the browser deleted the note on the server")
	}
	rep.Fields = fields
	mustSync(t, rep)
	if got := title(t, server, id); got != "Trip to Oslo" {
		t.Errorf("server title = %q after the read recovered", got)
	}
}

func TestDeleteWhileSyncingIsKept(t *testing.T) {
	server, local, rep, id := pair(t)
	if _, err := local.UpdateOne(ctx, id, map[string]any{"title": "Trip to Oslo"}); err != nil {
		t.Fatal(err)
	}
	rep.Client = &http.Client{Transport: during{func() {
		if err := local.DeleteOne(ctx, id); err != nil {
			t.Error(err)
		}
	}}}
	mustSync(t, rep)
	if title(t, local, id) != "" {
		t.Error("the server's answer brought back a note deleted here")
	}
	rep.Client = http.DefaultClient
	mustSync(t, rep)
	if title(t, server, id) != "" {
		t.Error("the delete never reached the server")
	}
}

func TestEditWhileSyncingIsKept(t *testing.T) {
	server, local, rep, id := pair(t)
	if _, err := local.UpdateOne(ctx, id, map[string]any{"body": "pack skis"}); err != nil {
		t.Fatal(err)
	}
	rep.Client = &http.Client{Transport: during{func() {
		if _, err := local.UpdateOne(ctx, id, map[string]any{"title": "Trip to Oslo"}); err != nil {
			t.Error(err)
		}
	}}}
	mustSync(t, rep)
	rep.Client = http.DefaultClient
	mustSync(t, rep)
	if s, l := title(t, server, id), title(t, local, id); s != "Trip to Oslo" || l != s {
		t.Errorf("server %q, local %q", s, l)
	}
}

func TestChangedBackSendsNothing(t *testing.T) {
	_, local, rep, id := pair(t)
	for _, v := range []string{"Trip to Oslo", "Trip"} {
		if _, err := local.UpdateOne(ctx, id, map[string]any{"title": v}); err != nil {
			t.Fatal(err)
		}
	}
	mustSync(t, rep)
}
