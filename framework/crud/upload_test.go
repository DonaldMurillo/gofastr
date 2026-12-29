package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// --- Shared Cross-Worker & Multipart/Storage Helpers ---

type mpFile struct {
	field, name string
	data        []byte
}

func buildMultipartReq(t *testing.T, method, path string, fields [][2]string, files []mpFile, opts ...reqOpt) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		mustNoErr(t, mw.WriteField(f[0], f[1]))
	}
	for _, fl := range files {
		if fl.name == "" && fl.data == nil {
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=""`, fl.field))
			h.Set("Content-Type", "application/octet-stream")
			mustVal(mw.CreatePart(h))(t)
			continue
		}
		fw := mustVal(mw.CreateFormFile(fl.field, fl.name))(t)
		mustVal(fw.Write(fl.data))(t)
	}
	mustNoErr(t, mw.Close())
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, o := range opts {
		o(req)
	}
	return req
}

func doMultipart(t *testing.T, h http.HandlerFunc, method, path string, fields [][2]string, files []mpFile, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, buildMultipartReq(t, method, path, fields, files, opts...))
	return rec
}

func multipartCreate(t *testing.T, number string, headers map[string]string) *http.Request {
	t.Helper()
	opts := make([]reqOpt, 0, len(headers))
	for k, v := range headers {
		opts = append(opts, withHeader(k, v))
	}
	return buildMultipartReq(t, http.MethodPost, "/invoices", [][2]string{{"number", number}}, nil, opts...)
}

const (
	provForeignKey     = "uploads/prov_media/photo/victim_1_aa.png"
	provForeignVariant = "uploads/prov_media/photo/victim_1_aa_w320.png"
	provOwnKey         = "uploads/prov_media/photo/own_1_bb.png"
	provOwnVariants    = `[{"storage_ref":"uploads/prov_media/photo/own_1_bb_w320.png"}]`
	clnKey             = "uploads/cln/photo/a_1.png"
	clnVariant         = "uploads/cln/photo/a_1_w320.png"
	clnShared          = "uploads/cln/photo/default.png"
	clnNew             = "uploads/cln/photo/b_2.png"
)

func newStorageHandler(t *testing.T, cfg entity.EntityConfig, ddl string) (*CrudHandler, *sql.DB, string) {
	t.Helper()
	ch, conn := newTestHandler(t, cfg, ddl)
	dir := t.TempDir()
	ch.Storage = teststorage.New(t, dir)
	return ch, conn, dir
}

func provWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn, _ := newStorageHandler(t, makeEntityConfig("prov_media", "prov_media", "owner_id", []schema.Field{
		strField("id"), strField("owner_id"), strField("caption"),
		{Name: "photo", Type: schema.Image}, {Name: "photo_variants", Type: schema.JSON},
	}), `CREATE TABLE prov_media (id TEXT PRIMARY KEY, owner_id TEXT, caption TEXT, photo TEXT, photo_variants TEXT)`)
	seedRows(t, conn, "prov_media", []map[string]any{
		{"id": "v1", "owner_id": "u2", "photo": provForeignKey, "photo_variants": `[{"storage_ref":"` + provForeignVariant + `"}]`},
		{"id": "a1", "owner_id": "u1", "photo": provOwnKey, "photo_variants": provOwnVariants},
	})
	return ch, conn
}

func provCol(t *testing.T, conn *sql.DB, id, col string) string {
	t.Helper()
	var v sql.NullString
	err := conn.QueryRow("SELECT "+col+" FROM prov_media WHERE id = ?", id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "<no row>"
	}
	mustNoErr(t, err)
	return v.String
}

func dupFormHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn, _ := newStorageHandler(t, entity.EntityConfig{
		Name: "dupmp_notes", Table: "dupmp_notes", Fields: []schema.Field{strField("title")},
	}.WithTimestamps(false), `CREATE TABLE dupmp_notes (id TEXT PRIMARY KEY, title TEXT)`)
	return ch, conn
}

func clnWorld(t *testing.T, muts ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn, _ := newStorageHandler(t, makeEntityConfig("cln", "cln", "", []schema.Field{
		strField("id"), {Name: "photo", Type: schema.Image}, {Name: "photo_variants", Type: schema.JSON},
	}, muts...), `CREATE TABLE cln (id TEXT PRIMARY KEY, photo TEXT, photo_variants TEXT, deleted_at TEXT)`)
	for _, k := range []string{clnKey, clnVariant, clnShared, clnNew} {
		mustNoErr(t, ch.Storage.Save(context.Background(), k, strings.NewReader("x")))
	}
	seedRows(t, conn, "cln", []map[string]any{
		{"id": "a", "photo": clnKey, "photo_variants": `[{"storage_ref":"` + clnVariant + `"}]`},
		{"id": "s1", "photo": clnShared}, {"id": "s2", "photo": clnShared},
	})
	return ch, conn
}

func withSoftDelete(c *entity.EntityConfig) { c.Scope.SoftDelete = true }

func clnExists(t *testing.T, ch *CrudHandler, key string) bool {
	t.Helper()
	return mustVal(ch.Storage.Exists(context.Background(), key))(t)
}

func walkFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	mustNoErr(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			files = append(files, p)
		}
		return nil
	}))
	return files
}

// --- Audit Pre-Image Casing ---

func runUpdateCapturingPre(t *testing.T) map[string]any {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE tickets (id TEXT PRIMARY KEY, status_id TEXT, version INTEGER)`)
	ent := entity.Define("tickets", entity.EntityConfig{Name: "tickets", Table: "tickets", Fields: []schema.Field{strField("status_id"), intField("version")}}.WithTimestamps(false))
	ent.SetDB(conn)
	ch := NewCrudHandler(ent, conn)
	created := mustVal(ch.CreateOne(context.Background(), map[string]any{"status_id": "open", "version": float64(1)}))(t)
	var pre map[string]any
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error { pre = AuditPreImageFromContext(ctx); return nil })
	mustVal(ch.UpdateOne(context.Background(), created["id"].(string), map[string]any{"status_id": "closed"}))(t)
	if pre == nil {
		t.Fatal("expected captured pre-image")
	}
	return pre
}

func TestPreImage_RawMapIsCamelCased(t *testing.T) {
	pre := runUpdateCapturingPre(t)
	_, hasCamel := pre["statusId"]
	_, hasSnake := pre["status_id"]
	mustEq(t, "camel key", hasCamel, true)
	mustEq(t, "snake key", hasSnake, false)
}

func TestPreImage_SnakeAccessorFixesNaiveRead(t *testing.T) {
	snake := AuditPreImageSnakeFromContext(WithAuditPreImage(context.Background(), runUpdateCapturingPre(t)))
	mustEq(t, "status_id", snake["status_id"], any("open"))
}

func TestPreImage_TypedAccessorDecodesField(t *testing.T) {
	type ticket struct {
		StatusID string `json:"statusId"`
		Version  int    `json:"version"`
	}
	got, ok := AuditPreImageAs[ticket](WithAuditPreImage(context.Background(), runUpdateCapturingPre(t)))
	mustEq(t, "ok", ok, true)
	mustEq(t, "StatusID", got.StatusID, "open")
	mustEq(t, "Version", got.Version, 1)
}

func TestPreImage_TypedAccessorNoPreImage(t *testing.T) {
	type ticket struct {
		StatusID string `json:"statusId"`
	}
	got, ok := AuditPreImageAs[ticket](context.Background())
	mustEq(t, "ok", ok, false)
	mustEq(t, "StatusID", got.StatusID, "")
}

// --- Bulk Media & Cleanup Security ---

func TestBulkUpdateReleasesStoredFiles(t *testing.T) {
	ch, _ := clnWorld(t)
	n := mustVal(NewTypedQuery[struct{ ID string }](ch).UpdateAll(context.Background(), map[string]any{"photo": "https://cdn.example.com/new.png", "photo_variants": "[]"}))(t)
	mustEq(t, "UpdateAll count", n, 3)
	for _, key := range []string{clnKey, clnVariant, clnShared} {
		mustEq(t, key+" exists", clnExists(t, ch, key), false)
	}
}

func runBulkCleanupTx(t *testing.T, finish func(*sql.Tx, *db.CommitQueue)) *CrudHandler {
	t.Helper()
	ch, conn := clnWorld(t)
	tx := mustBeginTx(t, conn)
	ctx, q := db.WithTxQueue(context.Background(), tx)
	n := mustVal(NewTypedQuery[struct{ ID string }](ch).Where(entity.NewStringColumn("photo").Eq(clnKey)).UpdateAll(ctx, map[string]any{"photo": "https://cdn.example.com/new.png", "photo_variants": "[]"}))(t)
	mustEq(t, "UpdateAll count", n, 1)
	mustEq(t, "pre-commit clnKey", clnExists(t, ch, clnKey), true)
	mustEq(t, "pre-commit clnVariant", clnExists(t, ch, clnVariant), true)
	finish(tx, q)
	return ch
}

func TestBulkCleanupWaitsForCommit(t *testing.T) {
	t.Run("rollback", func(t *testing.T) {
		ch := runBulkCleanupTx(t, func(tx *sql.Tx, _ *db.CommitQueue) { mustNoErr(t, tx.Rollback()) })
		for _, k := range []string{clnKey, clnVariant} {
			mustEq(t, k+" after rollback", clnExists(t, ch, k), true)
		}
	})
	t.Run("commit", func(t *testing.T) {
		ch := runBulkCleanupTx(t, func(tx *sql.Tx, q *db.CommitQueue) { mustNoErr(t, tx.Commit()); q.RunAfterCommit() })
		for _, k := range []string{clnKey, clnVariant} {
			mustEq(t, k+" after commit", clnExists(t, ch, k), false)
		}
	})
}

func TestBulkCleanupKeepsReferencedFiles(t *testing.T) {
	ch, conn := clnWorld(t, withSoftDelete)
	mustExec(t, conn, "UPDATE cln SET deleted_at = '2026-11-05' WHERE id = 's2'")
	mustEq(t, "UpdateAll count", mustVal(NewTypedQuery[struct{ ID string }](ch).UpdateAll(context.Background(), map[string]any{"photo": "https://cdn.example.com/new.png"}))(t), 2)
	mustEq(t, "clnKey exists", clnExists(t, ch, clnKey), false)
	for _, k := range []string{clnVariant, clnShared} {
		mustEq(t, k+" exists", clnExists(t, ch, k), true)
	}
}

// --- Cross-Site Multipart Guards ---

func TestCrossSiteMultipartCreateRefused(t *testing.T) {
	ch, conn := statesWorld(t)
	for name, h := range map[string]map[string]string{
		"fetch metadata": {"Sec-Fetch-Site": "cross-site"},
		"sibling origin": {"Sec-Fetch-Site": "same-site", "Origin": "https://evil.example.com"},
		"origin only":    {"Origin": "https://evil.example.com"},
	} {
		rr := httptest.NewRecorder()
		ch.Create()(rr, multipartCreate(t, "forged "+name, h))
		wantStatus(t, rr, http.StatusForbidden)
	}
	mustEq(t, "invoice count", countInvoices(t, conn), 0)
	rr := httptest.NewRecorder()
	ch.Create()(rr, multipartCreate(t, "mine", map[string]string{"Sec-Fetch-Site": "same-origin"}))
	wantStatus(t, rr, http.StatusCreated)
}

func TestBatchRefusesMultipartLabel(t *testing.T) {
	ch, conn := statesWorld(t)
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/invoices/_batch", `{"items":[{"number":"forged"}]}`, withHeader("Content-Type", "multipart/form-data; boundary=x"))
	wantStatus(t, rr, http.StatusUnsupportedMediaType)
	mustEq(t, "invoice count", countInvoices(t, conn), 0)
}

func TestTransitionRefusesMultipart(t *testing.T) {
	ch, conn := statesWorld(t)
	seedStateInvoice(t, conn, "i1", "draft", nil)
	wantStatus(t, doHTTP(t, ch.Transition(), http.MethodPost, "/invoices/i1/transitions/issue", nil, withHeader("Content-Type", "multipart/form-data; boundary=x"), withPathID("i1"), withPathVal("key", "issue")), http.StatusUnsupportedMediaType)
	wantInvoiceStatus(t, conn, "i1", "draft")
	wantStatus(t, doHTTP(t, ch.Transition(), http.MethodPost, "/invoices/i1/transitions/issue", nil, withHeader("Content-Type", "application/json"), withPathID("i1"), withPathVal("key", "issue")), http.StatusOK)
}

// --- Image Derivatives & Source Guards ---

func runImageChangeCase(t *testing.T, cfgMod func(*entity.EntityConfig), chMod func(*CrudHandler), write func(*CrudHandler, map[string]any) error, replacement any) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig("cln", "cln", "", []schema.Field{
		strField("id"), {Name: "photo", Type: schema.Image},
		{Name: "photo_variants", Type: schema.JSON}, strField("photo_blurhash"), strField("photo_placeholder"),
	})
	if cfgMod != nil {
		cfgMod(&cfg)
	}
	ch, conn, _ := newStorageHandler(t, cfg, `CREATE TABLE cln (id TEXT PRIMARY KEY, photo TEXT, photo_variants TEXT, photo_blurhash TEXT, photo_placeholder TEXT)`)
	for _, k := range []string{clnKey, clnVariant} {
		mustNoErr(t, ch.Storage.Save(context.Background(), k, strings.NewReader("x")))
	}
	seedRows(t, conn, "cln", []map[string]any{{"id": "a", "photo": clnKey, "photo_variants": `[{"storage_ref":"` + clnVariant + `"}]`, "photo_blurhash": "old-hash", "photo_placeholder": "old-placeholder"}})
	if chMod != nil {
		chMod(ch)
	}
	mustNoErr(t, write(ch, map[string]any{"photo": replacement}))
	return ch, conn
}

func readClnDerived(t *testing.T, conn *sql.DB) (variants, blurhash, placeholder sql.NullString) {
	t.Helper()
	mustNoErr(t, conn.QueryRow(`SELECT photo_variants, photo_blurhash, photo_placeholder FROM cln WHERE id = 'a'`).Scan(&variants, &blurhash, &placeholder))
	return
}

func checkClnKept(t *testing.T, ch *CrudHandler, conn *sql.DB) {
	t.Helper()
	v, b, p := readClnDerived(t, conn)
	var decoded []struct {
		StorageRef string `json:"storage_ref"`
	}
	if json.Unmarshal([]byte(v.String), &decoded) != nil || len(decoded) != 1 || decoded[0].StorageRef != clnVariant || b.String != "old-hash" || p.String != "old-placeholder" {
		t.Errorf("unchanged image lost derivatives: %v %v %v", v, b, p)
	}
	if ch.Storage != nil {
		for _, k := range []string{clnKey, clnVariant} {
			mustEq(t, k+" exists", clnExists(t, ch, k), true)
		}
	}
}

func checkClnCleared(t *testing.T, ch *CrudHandler, conn *sql.DB) {
	t.Helper()
	v, b, p := readClnDerived(t, conn)
	if v.Valid || b.Valid || p.Valid {
		t.Errorf("changed image kept derivatives: %v %v %v", v, b, p)
	}
	if ch.Storage != nil {
		for _, k := range []string{clnKey, clnVariant} {
			mustEq(t, k+" exists", clnExists(t, ch, k), false)
		}
	}
}

func TestImageChangeClearsDerivedColumns(t *testing.T) {
	upd := func(ch *CrudHandler, b map[string]any) error {
		return errOnly(ch.UpdateOne(context.Background(), "a", b))
	}
	ups := func(ch *CrudHandler, b map[string]any) error {
		b["id"] = "a"
		return errOnly(ch.UpsertOne(context.Background(), b))
	}
	ro := func(c *entity.EntityConfig) {
		c.Fields[2].ReadOnly, c.Fields[3].ReadOnly, c.Fields[4].Hidden = true, true, true
	}
	noSt := func(ch *CrudHandler) { ch.Storage = nil }
	modes := []struct {
		name   string
		cfgMod func(*entity.EntityConfig)
		chMod  func(*CrudHandler)
		write  func(*CrudHandler, map[string]any) error
	}{
		{"update", nil, nil, upd}, {"upsert", nil, nil, ups},
		{"update-readonly", ro, nil, upd}, {"upsert-readonly", ro, nil, ups},
		{"update-no-storage", nil, noSt, upd}, {"upsert-no-storage", nil, noSt, ups},
	}
	reps := []struct {
		val   any
		check func(*testing.T, *CrudHandler, *sql.DB)
	}{{"https://cdn.example.com/new.png", checkClnCleared}, {nil, checkClnCleared}, {clnKey, checkClnKept}}
	for _, m := range modes {
		for _, rep := range reps {
			t.Run(m.name+"/"+fmt.Sprint(rep.val), func(t *testing.T) {
				ch, conn := runImageChangeCase(t, m.cfgMod, m.chMod, m.write, rep.val)
				rep.check(t, ch, conn)
			})
		}
	}
}

type imageRaceExecutor struct {
	DBExecutor
	beforeWrite  func()
	beforeSelect func()
	writes       []string
}

func (e *imageRaceExecutor) QueryRowContext(ctx context.Context, stmt string, args ...any) *sql.Row {
	if strings.HasPrefix(stmt, "UPDATE cln SET") || strings.HasPrefix(stmt, "INSERT INTO cln ") {
		e.writes = append(e.writes, stmt)
		if cb := e.beforeWrite; cb != nil {
			e.beforeWrite = nil
			cb()
		}
	} else if len(e.writes) > 0 && strings.HasPrefix(stmt, "SELECT ") {
		if cb := e.beforeSelect; cb != nil {
			e.beforeSelect = nil
			cb()
		}
	}
	return e.DBExecutor.QueryRowContext(ctx, stmt, args...)
}

func runPortableSQLGuardCase(t *testing.T, write func(*CrudHandler, map[string]any) (map[string]any, error), initial any) {
	ch, conn := newTestHandler(t, makeEntityConfig("cln", "cln", "", []schema.Field{
		strField("id"), {Name: "photo", Type: schema.Image}, {Name: "banner", Type: schema.Image},
		{Name: "photo_variants", Type: schema.JSON}, {Name: "banner_variants", Type: schema.JSON},
	}), `CREATE TABLE cln (id TEXT PRIMARY KEY, photo TEXT, banner TEXT, photo_variants TEXT, banner_variants TEXT)`)
	banner := any("https://cdn.example.com/old-banner.png")
	if initial != nil {
		banner = nil
	}
	seedRows(t, conn, "cln", []map[string]any{{"id": "a", "photo": initial, "banner": banner, "photo_variants": `[{"storage_ref":"old-photo"}]`, "banner_variants": `[{"storage_ref":"old-banner"}]`}})
	exec := &imageRaceExecutor{DBExecutor: conn}
	ch.DB = exec
	body := map[string]any{"photo": "https://cdn.example.com/new-photo.png", "banner": "https://cdn.example.com/new-banner.png"}
	row := mustVal(write(ch, body))(t)
	if row["photo"] != body["photo"] || row["banner"] != body["banner"] || row["photo_variants"] != nil || row["banner_variants"] != nil {
		t.Errorf("image guards failed: %v", row)
	}
	mustEq(t, "captured writes", len(exec.writes), 1)
	wantNotContains(t, exec.writes[0], "IS NOT DISTINCT FROM")
	wantContains(t, exec.writes[0], " IS NULL")
}

func TestImageSourceGuardsUsePortableSQL(t *testing.T) {
	writers := map[string]func(*CrudHandler, map[string]any) (map[string]any, error){
		"update": func(ch *CrudHandler, b map[string]any) (map[string]any, error) {
			return ch.UpdateOne(context.Background(), "a", b)
		},
		"upsert": func(ch *CrudHandler, b map[string]any) (map[string]any, error) {
			b["id"] = "a"
			return ch.UpsertOne(context.Background(), b)
		},
	}
	for name, w := range writers {
		for _, initial := range []any{nil, "https://cdn.example.com/old.png"} {
			t.Run(name+"/"+fmt.Sprint(initial), func(t *testing.T) { runPortableSQLGuardCase(t, w, initial) })
		}
	}
}

func runImageRaceCase(t *testing.T, ctx context.Context, initial any, raceSQL string, write func(*CrudHandler) error, check func(*testing.T, error)) {
	ch, conn := newTestHandler(t, makeEntityConfig("cln", "cln", "owner_id", []schema.Field{
		strField("id"), strField("owner_id"), {Name: "photo", Type: schema.Image}, {Name: "photo_variants", Type: schema.JSON},
	}, withSoftDelete), `CREATE TABLE cln (id TEXT PRIMARY KEY, owner_id TEXT, photo TEXT, photo_variants TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "cln", []map[string]any{{"id": "a", "owner_id": "alice", "photo": initial, "photo_variants": `[{"storage_ref":"old"}]`}})
	ch.DB = &imageRaceExecutor{DBExecutor: conn, beforeWrite: func() {
		mustExec(t, conn, `UPDATE cln SET photo = 'https://cdn.example.com/y.png', photo_variants = '[{"storage_ref":"y"}]' WHERE id = 'a'`)
		if raceSQL != "" {
			mustExec(t, conn, raceSQL)
		}
	}}
	err := write(ch)
	mustErr(t, err)
	if check != nil {
		check(t, err)
	}
	var photo, variants string
	mustNoErr(t, conn.QueryRow(`SELECT photo, photo_variants FROM cln WHERE id = 'a'`).Scan(&photo, &variants))
	mustEq(t, "photo", photo, "https://cdn.example.com/y.png")
	mustEq(t, "variants", variants, `[{"storage_ref":"y"}]`)
}

func TestImageDerivedSourceRaceRefused(t *testing.T) {
	installSecurityOwnerExtractor(t)
	ctx := upsertSecurityContext("alice", "")
	for _, initial := range []any{clnKey, nil} {
		upd := func(ch *CrudHandler) error {
			_, err := ch.UpdateOne(ctx, "a", map[string]any{"photo": initial})
			return err
		}
		ups := func(ch *CrudHandler) error {
			_, err := ch.UpsertOne(ctx, map[string]any{"id": "a", "photo": initial})
			return err
		}
		cases := []struct {
			name, sql string
			write     func(*CrudHandler) error
			check     func(*testing.T, error)
		}{
			{"update", "", upd, nil},
			{"upsert", "", ups, func(t *testing.T, err error) {
				if crudRefusal(ctx, err).code != http.StatusConflict || errors.Is(err, errUpsertForeignRow) {
					t.Errorf("owned stale refusal = %v, want 409 conflict", err)
				}
			}},
			{"upsert-foreign", `UPDATE cln SET owner_id = 'bob' WHERE id = 'a'`, ups, func(t *testing.T, err error) {
				if wantErrIs(t, err, errUpsertForeignRow); err.Error() != errUpsertForeignRow.Error() {
					t.Errorf("refusal reads %q, want %q", err, errUpsertForeignRow)
				}
			}},
			{"upsert-deleted", `UPDATE cln SET deleted_at = '2026-11-04' WHERE id = 'a'`, ups, func(t *testing.T, err error) { wantErrIs(t, err, errSoftDeletedResurrection) }},
		}
		for _, tc := range cases {
			t.Run(tc.name+"/"+fmt.Sprint(initial), func(t *testing.T) { runImageRaceCase(t, ctx, initial, tc.sql, tc.write, tc.check) })
		}
	}
}

func TestUpsertDoNothingConcurrentConflict(t *testing.T) {
	installSecurityOwnerExtractor(t)
	ctx := upsertSecurityContext("alice", "")
	cases := []struct {
		name       string
		ownerField string
		pk         []string
		raceSQL    string
		afterWrite string
		wantErr    error
		wantRow    string
	}{
		{
			name:    "soft-deleted",
			pk:      []string{"id"},
			raceSQL: `INSERT INTO cln (id, title, deleted_at) VALUES ('a', 'deleted row', '2026-11-04')`,
			wantErr: errSoftDeletedResurrection,
		},
		{
			name:       "owner-composite-pk-soft-deleted",
			ownerField: "owner_id",
			pk:         []string{"id", "owner_id"},
			raceSQL:    `INSERT INTO cln (id, owner_id, title, deleted_at) VALUES ('a', 'alice', 'deleted row', '2026-11-04')`,
			wantErr:    errSoftDeletedResurrection,
		},
		{
			name:       "vanished-after-conflict",
			pk:         []string{"id"},
			raceSQL:    `INSERT INTO cln (id, title, deleted_at) VALUES ('a', 'gone row', NULL)`,
			afterWrite: `DELETE FROM cln WHERE id = 'a'`,
			wantErr:    errUpsertForeignRow,
		},
		{
			name:    "same-visible",
			pk:      []string{"id"},
			raceSQL: `INSERT INTO cln (id, title, deleted_at) VALUES ('a', 'live row', NULL)`,
			wantRow: "live row",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := []schema.Field{strField("id"), strField("title")}
			ddl := `CREATE TABLE cln (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT, deleted_at TEXT)`
			if tc.ownerField != "" {
				fields = append(fields, strField(tc.ownerField))
				ddl = `CREATE TABLE cln (id TEXT, owner_id TEXT, title TEXT, deleted_at TEXT, PRIMARY KEY (id, owner_id))`
			}
			cfg := entity.EntityConfig{
				Name: "cln", Table: "cln", PrimaryKey: tc.pk,
				Fields:   fields,
				Scope:    &entity.ScopeConfig{OwnerField: tc.ownerField, SoftDelete: true},
				Exposure: &entity.ExposureConfig{Public: true},
			}.WithTimestamps(false)
			ch, conn := newTestHandler(t, cfg, ddl)
			exec := &imageRaceExecutor{DBExecutor: conn, beforeWrite: func() {
				mustExec(t, conn, tc.raceSQL)
			}, beforeSelect: func() {
				if tc.afterWrite != "" {
					mustExec(t, conn, tc.afterWrite)
				}
			}}
			ch.DB = exec
			row, err := ch.UpsertOne(ctx, map[string]any{"id": "a"})
			mustEq(t, "captured writes", len(exec.writes), 1)
			wantContains(t, exec.writes[0], "DO NOTHING")
			if tc.wantErr != nil {
				wantErrIs(t, err, tc.wantErr)
				if err.Error() != tc.wantErr.Error() {
					t.Errorf("err = %q, want unwrapped %q", err.Error(), tc.wantErr.Error())
				}
				return
			}
			mustNoErr(t, err)
			mustEq(t, "title", row["title"], any(tc.wantRow))
		})
	}
}

func TestImageDerivativesKeepNewValues(t *testing.T) {
	writers := map[string]func(*CrudHandler, map[string]any) error{
		"update": func(ch *CrudHandler, b map[string]any) error {
			_, err := ch.UpdateOne(context.Background(), "a", b)
			return err
		},
		"upsert": func(ch *CrudHandler, b map[string]any) error {
			b["id"] = "a"
			_, err := ch.UpsertOne(context.Background(), b)
			return err
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			ch, conn := newTestHandler(t, makeEntityConfig("photos", "photos", "", []schema.Field{
				strField("id"), {Name: "photo", Type: schema.Image}, {Name: "photo_variants", Type: schema.JSON},
				strField("photo_blurhash"), strField("photo_placeholder"),
			}), `CREATE TABLE photos (id TEXT PRIMARY KEY, photo TEXT, photo_variants TEXT, photo_blurhash TEXT, photo_placeholder TEXT)`)
			seedRows(t, conn, "photos", []map[string]any{{"id": "a", "photo": "https://cdn.example.com/old.png", "photo_placeholder": "old"}})
			mustNoErr(t, write(ch, map[string]any{"photo": "https://cdn.example.com/new.png", "photo_variants": `[]`, "photo_blurhash": "new-hash"}))
			var variants, blurhash, placeholder sql.NullString
			mustNoErr(t, conn.QueryRow(`SELECT photo_variants, photo_blurhash, photo_placeholder FROM photos WHERE id = 'a'`).Scan(&variants, &blurhash, &placeholder))
			mustEq(t, "variants", variants.String, "[]")
			mustEq(t, "blurhash", blurhash.String, "new-hash")
			mustEq(t, "placeholder valid", placeholder.Valid, false)
		})
	}
}

func TestDeleteRemovesStoredFile(t *testing.T) {
	ch, _ := clnWorld(t)
	mustNoErr(t, ch.DeleteOne(context.Background(), "a"))
	for _, k := range []string{clnKey, clnVariant} {
		mustEq(t, k+" exists", clnExists(t, ch, k), false)
	}
}

func TestDeleteKeepsFileAnotherRowNames(t *testing.T) {
	ch, _ := clnWorld(t)
	mustNoErr(t, ch.DeleteOne(context.Background(), "s1"))
	mustEq(t, "shared after s1", clnExists(t, ch, clnShared), true)
	mustNoErr(t, ch.DeleteOne(context.Background(), "s2"))
	mustEq(t, "shared after s2", clnExists(t, ch, clnShared), false)
}

func TestUpdateRemovesReplacedFile(t *testing.T) {
	ch, _ := clnWorld(t)
	mustVal(ch.UpdateOne(WithUploadedKeys(context.Background(), clnNew), "a", map[string]any{"photo": clnNew, "photo_variants": "[]"}))(t)
	for _, k := range []string{clnKey, clnVariant} {
		mustEq(t, k+" exists", clnExists(t, ch, k), false)
	}
	mustEq(t, "clnNew exists", clnExists(t, ch, clnNew), true)
}

func TestUpdateKeepsUnchangedFile(t *testing.T) {
	ch, _ := clnWorld(t)
	mustVal(ch.UpdateOne(context.Background(), "a", map[string]any{"photo": clnKey}))(t)
	mustEq(t, "clnKey exists", clnExists(t, ch, clnKey), true)
}

func TestUpsertRemovesReplacedFile(t *testing.T) {
	ch, _ := clnWorld(t)
	mustVal(ch.UpsertOne(WithUploadedKeys(context.Background(), clnNew), map[string]any{"id": "a", "photo": clnNew}))(t)
	mustEq(t, "clnKey exists", clnExists(t, ch, clnKey), false)
}

func TestPurgeRemovesStoredFile(t *testing.T) {
	ch, _ := clnWorld(t, withSoftDelete)
	mustNoErr(t, ch.DeleteOne(context.Background(), "a"))
	mustEq(t, "after soft delete", clnExists(t, ch, clnKey), true)
	mustNoErr(t, ch.PurgeOne(context.Background(), "a"))
	for _, k := range []string{clnKey, clnVariant} {
		mustEq(t, k+" after purge", clnExists(t, ch, k), false)
	}
}

func TestDeleteAllRemovesStoredFiles(t *testing.T) {
	ch, _ := clnWorld(t)
	mustEq(t, "DeleteAll", mustVal(NewTypedQuery[struct{ ID string }](ch).Where(entity.NewStringColumn("id").Eq("a")).DeleteAll(context.Background()))(t), 1)
	for _, k := range []string{clnKey, clnVariant} {
		mustEq(t, k+" exists", clnExists(t, ch, k), false)
	}
	mustEq(t, "shared exists", clnExists(t, ch, clnShared), true)
}

type deleteLog struct {
	upload.Storage
	deleted []string
}

func (d *deleteLog) Delete(ctx context.Context, key string) error {
	d.deleted = append(d.deleted, key)
	return d.Storage.Delete(ctx, key)
}

func TestDeleteLeavesExternalURL(t *testing.T) {
	ch, conn := clnWorld(t)
	seedRows(t, conn, "cln", []map[string]any{{"id": "ext", "photo": "https://cdn.example.com/x.png"}})
	dl := &deleteLog{Storage: ch.Storage}
	ch.Storage = dl
	mustNoErr(t, ch.DeleteOne(context.Background(), "ext"))
	mustEq(t, "deleted len", len(dl.deleted), 0)
}

func TestRolledBackDeleteKeepsFile(t *testing.T) {
	ch, _ := clnWorld(t)
	ch.Hooks = errHook(hook.AfterDelete, "refuse")
	mustErr(t, ch.DeleteOne(context.Background(), "a"))
	mustEq(t, "clnKey exists", clnExists(t, ch, clnKey), true)
}

// --- Media Provenance ---

func provRefused(t *testing.T, rr *httptest.ResponseRecorder, field string) {
	t.Helper()
	wantStatus(t, rr, http.StatusBadRequest)
	out := decodeJSON[struct {
		Fields map[string][]string `json:"fields"`
	}](t, rr)
	if len(out.Fields[field]) == 0 {
		t.Fatalf("400 does not name %q: %s", field, rr.Body.String())
	}
}

func provIsValidation(t *testing.T, err error, field string) {
	t.Helper()
	if ve := mustErrAs[*ValidationError](t, err); len(ve.Fields()[field]) == 0 {
		t.Fatalf("ValidationError does not name %q: %v", field, ve.Fields())
	}
}

func TestJSONCreateRefusesForeignKey(t *testing.T) {
	ch, conn := provWorld(t)
	provRefused(t, doHTTP(t, ch.Create(), http.MethodPost, "/prov_media", M{"id": "x", "photo": provForeignKey}, asUser("u1")), "photo")
	mustEq(t, "x photo", provCol(t, conn, "x", "photo"), "<no row>")
}

func TestJSONCreateRefusesForeignVariant(t *testing.T) {
	for name, v := range (M{"string": `[{"storage_ref":"` + provForeignVariant + `"}]`, "array": []any{M{"storage_ref": provForeignVariant}}}) {
		t.Run(name, func(t *testing.T) {
			ch, conn := provWorld(t)
			provRefused(t, doHTTP(t, ch.Create(), http.MethodPost, "/prov_media", M{"id": "x", "photo_variants": v}, asUser("u1")), "photo_variants")
			mustEq(t, "x variants", provCol(t, conn, "x", "photo_variants"), "<no row>")
		})
	}
}

func TestJSONUpdateRefusesForeignKey(t *testing.T) {
	ch, conn := provWorld(t)
	provRefused(t, doHTTP(t, ch.Update(), http.MethodPatch, "/prov_media/a1", M{"photo": provForeignKey}, asUser("u1"), withPathID("a1")), "photo")
	mustEq(t, "a1 photo", provCol(t, conn, "a1", "photo"), provOwnKey)
}

func TestJSONUpdateKeepsCurrentKey(t *testing.T) {
	ch, conn := provWorld(t)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/prov_media/a1", M{"photo": provOwnKey, "photo_variants": provOwnVariants, "caption": "kept"}, asUser("u1"), withPathID("a1")), http.StatusOK)
	mustEq(t, "caption", provCol(t, conn, "a1", "caption"), "kept")
}

func TestJSONWriteAllowsExternalURL(t *testing.T) {
	ch, conn := provWorld(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/prov_media", M{"id": "x", "photo": "https://cdn.example.com/a.png", "photo_variants": `[{"storage_ref":"https://cdn.example.com/a_w320.png"}]`}, asUser("u1")), http.StatusCreated)
	mustEq(t, "photo", provCol(t, conn, "x", "photo"), "https://cdn.example.com/a.png")
}

func TestMultipartKeepsItsSavedKey(t *testing.T) {
	ch, conn := provWorld(t)
	wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/prov_media", [][2]string{{"id", "x"}}, []mpFile{{"photo", "pic.png", pngBytes()}}, asUser("u1")), http.StatusCreated)
	if got := provCol(t, conn, "x", "photo"); got == "<no row>" || got == "" {
		t.Fatalf("photo not stored: %q", got)
	}
}

func TestMultipartRefusesForeignVariant(t *testing.T) {
	ch, conn := provWorld(t)
	provRefused(t, doMultipart(t, ch.Create(), http.MethodPost, "/prov_media", [][2]string{{"id", "x"}, {"photo_variants", `[{"storage_ref":"` + provForeignVariant + `"}]`}}, []mpFile{{"photo", "pic.png", pngBytes()}}, asUser("u1")), "photo_variants")
	mustEq(t, "x photo", provCol(t, conn, "x", "photo"), "<no row>")
}

func TestInProcessCreateRefusesKey(t *testing.T) {
	ch, _ := provWorld(t)
	provIsValidation(t, errOnly(ch.CreateOne(ctxWithUser("u1"), M{"id": "x", "photo": provForeignKey})), "photo")
	fresh := "uploads/prov_media/photo/host_saved.png"
	mustVal(ch.CreateOne(WithUploadedKeys(ctxWithUser("u1"), fresh), M{"id": "y", "photo": fresh}))(t)
	mustVal(ch.CreateOne(WithServerWrites(ctxWithUser("u1")), M{"id": "z", "photo": "uploads/seed/logo.png"}))(t)
}

func TestInProcessUpdateRefusesKey(t *testing.T) {
	ch, conn := provWorld(t)
	provIsValidation(t, errOnly(ch.UpdateOne(ctxWithUser("u1"), "a1", M{"photo_variants": []any{M{"storage_ref": provForeignVariant}}})), "photo_variants")
	mustEq(t, "a1 variants", provCol(t, conn, "a1", "photo_variants"), provOwnVariants)
}

func TestUpsertRefusesForeignKey(t *testing.T) {
	ch, conn := provWorld(t)
	provIsValidation(t, errOnly(ch.UpsertOne(ctxWithUser("u1"), M{"id": "a1", "photo": provForeignKey})), "photo")
	provIsValidation(t, errOnly(ch.UpsertOne(ctxWithUser("u1"), M{"id": "new", "photo": provForeignKey})), "photo")
	mustVal(ch.UpsertOne(ctxWithUser("u1"), M{"id": "a1", "photo": provOwnKey, "caption": "upserted"}))(t)
	mustEq(t, "caption", provCol(t, conn, "a1", "caption"), "upserted")
}

func TestUpdateAllRefusesStorageKey(t *testing.T) {
	ch, conn := provWorld(t)
	provIsValidation(t, errOnly(NewTypedQuery[struct{}](ch).Where(entity.NewStringColumn("id").Eq("a1")).UpdateAll(ctxWithUser("u1"), M{"photo": provForeignKey})), "photo")
	mustEq(t, "a1 photo", provCol(t, conn, "a1", "photo"), provOwnKey)
}

func TestUpsertCurrentKeyIsCallerScoped(t *testing.T) {
	ch, conn := provWorld(t)
	ch.Hooks = regHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		if m := data.(M); m["caption"] != "" && m["caption"] != nil {
			m["id"] = m["caption"]
		}
		return nil
	})
	provIsValidation(t, errOnly(ch.UpsertOne(ctxWithUser("u1"), M{"id": "v1", "caption": "a1", "photo": provForeignKey})), "photo")
	mustEq(t, "a1 photo", provCol(t, conn, "a1", "photo"), provOwnKey)
}

func TestVariantsRefuseUnsafeScheme(t *testing.T) {
	ch, _ := provWorld(t)
	provIsValidation(t, errOnly(ch.CreateOne(WithServerWrites(ctxWithUser("u1")), M{"id": "x", "photo_variants": `[{"storage_ref":"javascript:alert(1)"}]`})), "photo_variants")
}

// --- Multipart Parsing, Limits, Shapes, Wire Names ---

func blankBoolHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "flags", Table: "flags", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{strField("id"), strField("name"), boolField("opt"), {Name: "dflt", Type: schema.Bool, Default: true}, {Name: "must", Type: schema.Bool, Required: true}},
	}.WithTimestamps(false), `CREATE TABLE flags (id TEXT PRIMARY KEY, name TEXT, opt BOOLEAN, dflt BOOLEAN, must BOOLEAN)`)
	seedRows(t, conn, "flags", []M{{"id": "f1", "name": "a", "opt": nil, "dflt": true, "must": true}, {"id": "f2", "name": "b", "opt": true, "dflt": true, "must": true}})
	return ch, conn
}

func runBlankBoolSuite(t *testing.T, send func(*testing.T, http.HandlerFunc, string, string, [][2]string, ...reqOpt) *httptest.ResponseRecorder) {
	assertFlag := func(t *testing.T, conn *sql.DB, col, id string, want sql.NullBool) {
		t.Helper()
		var got sql.NullBool
		mustNoErr(t, conn.QueryRow(`SELECT `+col+` FROM flags WHERE id = ?`, id).Scan(&got))
		mustEq(t, col+" of "+id, got, want)
	}
	t.Run("update keeps null", func(t *testing.T) {
		ch, conn := blankBoolHandler(t)
		wantStatus(t, send(t, ch.Update(), http.MethodPatch, "/flags/f1", [][2]string{{"name", "x"}, {"opt", ""}}, withPathID("f1")), http.StatusOK)
		assertFlag(t, conn, "opt", "f1", sql.NullBool{})
	})
	t.Run("update clears", func(t *testing.T) {
		ch, conn := blankBoolHandler(t)
		wantStatus(t, send(t, ch.Update(), http.MethodPatch, "/flags/f2", [][2]string{{"opt", ""}}, withPathID("f2")), http.StatusOK)
		assertFlag(t, conn, "opt", "f2", sql.NullBool{})
	})
	t.Run("create applies defaults", func(t *testing.T) {
		ch, conn := blankBoolHandler(t)
		wantStatus(t, send(t, ch.Create(), http.MethodPost, "/flags", [][2]string{{"id", "f3"}, {"opt", ""}, {"dflt", ""}, {"must", "true"}}), http.StatusCreated)
		assertFlag(t, conn, "opt", "f3", sql.NullBool{})
		assertFlag(t, conn, "dflt", "f3", sql.NullBool{Bool: true, Valid: true})
	})
	t.Run("create refuses blank required", func(t *testing.T) {
		ch, conn := blankBoolHandler(t)
		wantStatus(t, send(t, ch.Create(), http.MethodPost, "/flags", [][2]string{{"id", "f4"}, {"must", ""}}), http.StatusBadRequest)
		mustEq(t, "f4 count", rowCount(t, conn, "flags", "id = 'f4'"), 0)
	})
}

func TestMultipartBlankBoolIsNotFalse(t *testing.T) {
	t.Run("multipart", func(t *testing.T) {
		runBlankBoolSuite(t, func(t *testing.T, h http.HandlerFunc, m, p string, f [][2]string, opts ...reqOpt) *httptest.ResponseRecorder {
			return doMultipart(t, h, m, p, f, nil, opts...)
		})
	})
	t.Run("json", func(t *testing.T) {
		runBlankBoolSuite(t, func(t *testing.T, h http.HandlerFunc, m, p string, f [][2]string, opts ...reqOpt) *httptest.ResponseRecorder {
			body := make(map[string]string, len(f))
			for _, kv := range f {
				body[kv[0]] = kv[1]
			}
			return doHTTP(t, h, m, p, body, opts...)
		})
	})
}

func multipartLimitHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, _, _ := newStorageHandler(t, entity.EntityConfig{Name: "uploads", Table: "uploads", Fields: []schema.Field{strField("title"), {Name: "doc", Type: schema.File}}}.WithTimestamps(false), `CREATE TABLE uploads (id TEXT PRIMARY KEY, title TEXT, doc TEXT)`)
	return ch
}

func TestMultipartCreateAcceptsLargeFile(t *testing.T) {
	wantStatus(t, doMultipart(t, multipartLimitHandler(t).Create(), http.MethodPost, "/uploads", [][2]string{{"title", "has-file"}}, []mpFile{{"doc", "blob.bin", bytes.Repeat([]byte{0x42}, 2<<20)}}, asUser("u1")), http.StatusCreated)
}

func TestMultipartUpdateAcceptsLargeFile(t *testing.T) {
	ch := multipartLimitHandler(t)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/uploads", `{"title":"x"}`, asUser("u1"))
	wantStatus(t, rec, http.StatusCreated)
	id := decodeSingleResponse(t, rec.Body.Bytes())["id"].(string)
	wantStatus(t, doMultipart(t, ch.Update(), http.MethodPatch, "/uploads/"+id, [][2]string{{"title", "has-file"}}, []mpFile{{"doc", "blob.bin", bytes.Repeat([]byte{0x42}, 2560<<10)}}, asUser("u1"), withPathID(id)), http.StatusOK)
}

func TestMultipartCreateOverWireCapIs413(t *testing.T) {
	wantStatus(t, doMultipart(t, multipartLimitHandler(t).Create(), http.MethodPost, "/uploads", [][2]string{{"title", "has-file"}}, []mpFile{{"doc", "blob.bin", bytes.Repeat([]byte{0x42}, int(MaxMultipartBodyBytes)+(64<<10))}}, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestMultipartMixedCaseTypeLargeFile(t *testing.T) {
	ch := multipartLimitHandler(t)
	req := buildMultipartReq(t, http.MethodPost, "/uploads", [][2]string{{"title", "has-file"}}, []mpFile{{"doc", "blob.bin", bytes.Repeat([]byte{0x42}, 2<<20)}}, asUser("u1"))
	req.Header.Set("Content-Type", "Multipart/Form-Data"+strings.TrimPrefix(req.Header.Get("Content-Type"), "multipart/form-data"))
	rec := httptest.NewRecorder()
	ch.Create()(rec, req)
	wantStatus(t, rec, http.StatusCreated)
}

func TestMultipartPartLimitIsBodyTooLarge(t *testing.T) {
	t.Setenv("GODEBUG", "multipartmaxparts=1")
	part := "--boundary\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nx\r\n"
	req := httptest.NewRequest("POST", "/", strings.NewReader(part+part+"--boundary--\r\n"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
	_, _, err := new(CrudHandler).parseMultipartBody(req)
	wantErrIs(t, err, errBodyTooLarge)
}

func TestMultipartKeysFoldLikeJSON(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE mp_case (id TEXT PRIMARY KEY, avatar_url TEXT)`)
	ch := NewCrudHandler(entity.Define("mp_case", entity.EntityConfig{Name: "mp_case", Table: "mp_case", Fields: []schema.Field{strField("avatar_url")}}.WithTimestamps(false)), conn)
	for _, name := range []string{"avatarUrl", "avatar_url"} {
		body, _, err := ch.readRequestBody(buildMultipartReq(t, http.MethodPost, "/mp_case", [][2]string{{name, "x.png"}}, nil))
		mustNoErr(t, err)
		mustEq(t, name, body["avatar_url"], any("x.png"))
	}
	_, _, err := ch.readRequestBody(buildMultipartReq(t, http.MethodPost, "/mp_case", [][2]string{{"avatarUrl", "a"}, {"avatar_url", "b"}}, nil))
	mustErr(t, err)
	wantContains(t, err.Error(), "both name the field")
}

func TestMultipartDecimalStaysAString(t *testing.T) {
	ch, _, _ := newStorageHandler(t, entity.EntityConfig{Name: "prices", Table: "prices", Fields: []schema.Field{{Name: "amount", Type: schema.Decimal}, {Name: "logo", Type: schema.Image}}}.WithTimestamps(false), `CREATE TABLE prices (id TEXT PRIMARY KEY, amount TEXT, logo TEXT)`)
	rec := doMultipart(t, ch.Create(), http.MethodPost, "/prices", [][2]string{{"amount", "99.50"}}, nil, asUser("u1"))
	wantStatus(t, rec, http.StatusCreated)
	wantContains(t, rec.Body.String(), `"amount":"99.50"`)
}

func TestMultipartDuplicateKeysRefused(t *testing.T) {
	ch, conn := dupFormHandler(t)
	if rr := doMultipart(t, ch.Create(), http.MethodPost, "/dupmp_notes", [][2]string{{"title", "first"}, {"title", "second"}}, nil, asUser("alice")); rr.Code == http.StatusCreated {
		t.Fatal("multipart create accepted duplicate scalar keys")
	}
	mustEq(t, "dupmp_notes count", rowCount(t, conn, "dupmp_notes"), 0)
	chj, dbj, _ := newStorageHandler(t, entity.EntityConfig{Name: "dupmp_tags", Table: "dupmp_tags", Fields: []schema.Field{{Name: "tags", Type: schema.JSON}}}.WithTimestamps(false), `CREATE TABLE dupmp_tags (id TEXT PRIMARY KEY, tags TEXT)`)
	wantStatus(t, doMultipart(t, chj.Create(), http.MethodPost, "/dupmp_tags", [][2]string{{"tags", "red"}, {"tags", "blue"}}, nil, asUser("alice")), http.StatusCreated)
	mustEq(t, "collected tags", queryStr(t, dbj, "SELECT tags FROM dupmp_tags LIMIT 1"), `["red","blue"]`)
}

func TestMultipartBrowserFormShape(t *testing.T) {
	ch, conn, _ := newStorageHandler(t, entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title"), boolField("active"), {Name: "logo", Type: schema.Image}}}.WithTimestamps(false), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, active INTEGER, logo TEXT)`)
	mustExec(t, conn, `INSERT INTO posts (id, title, active, logo) VALUES ('p1', 'a', 0, 'https://cdn.example.com/a.png')`)
	rec := doMultipart(t, ch.Update(), http.MethodPut, "/posts/p1", [][2]string{{"title", "b"}, {"active", "false"}, {"active", "true"}}, []mpFile{{field: "logo"}}, asUser("u1"), withPathID("p1"))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), `"active":true`)
	wantContains(t, rec.Body.String(), `"logo":"https://cdn.example.com/a.png"`)
	var logo string
	mustNoErr(t, conn.QueryRow(`SELECT logo FROM posts WHERE id = 'p1'`).Scan(&logo))
	mustEq(t, "stored logo", logo, "https://cdn.example.com/a.png")
	wantStatus(t, doMultipart(t, ch.Update(), http.MethodPut, "/posts/p1", [][2]string{{"title", "x"}, {"title", "y"}}, nil, asUser("u1"), withPathID("p1")), http.StatusBadRequest)
	wantStatus(t, doMultipart(t, ch.Update(), http.MethodPut, "/posts/p1", [][2]string{{"active", "true"}, {"active", "false"}}, nil, asUser("u1"), withPathID("p1")), http.StatusBadRequest)
}

func wireMediaHandler(t *testing.T) (*CrudHandler, *sql.DB, string) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE media (id TEXT PRIMARY KEY, photo_raw TEXT, is_ready INTEGER, quantity INTEGER)`)
	ent := entity.Define("media", entity.EntityConfig{Table: "media", Fields: []schema.Field{
		{Name: "photo_raw", WireName: "photo", Type: schema.Image},
		{Name: "is_ready", WireName: "ready", Type: schema.Bool},
		{Name: "quantity", WireName: "qty", Type: schema.Int},
	}}.WithTimestamps(false))
	ent.SetDB(conn)
	ch, dir := NewCrudHandler(ent, conn), t.TempDir()
	ch.Storage = teststorage.New(t, dir)
	return ch, conn, dir
}

func TestMultipartWireNames(t *testing.T) {
	base := [][2]string{{"ready", "false"}, {"ready", "true"}, {"qty", "7"}}
	t.Run("", func(t *testing.T) {
		ch, conn, _ := wireMediaHandler(t)
		wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/media", base, []mpFile{{"photo", "picture.png", pngBytes()}}, asUser("user")), http.StatusCreated)
		var photo string
		var ready bool
		var qty int
		mustNoErr(t, conn.QueryRow("SELECT photo_raw, is_ready, quantity FROM media").Scan(&photo, &ready, &qty))
		if photo == "" || !ready || qty != 7 {
			t.Fatalf("stored photo=%q ready=%v qty=%d", photo, ready, qty)
		}
	})
	for _, tc := range []struct {
		name  string
		extra [][2]string
		files []mpFile
	}{
		{"value", [][2]string{{"quantity", "8"}}, []mpFile{{"photo", "picture.png", pngBytes()}}},
		{"file", nil, []mpFile{{"photo", "picture.png", pngBytes()}, {"photo_raw", "picture.png", pngBytes()}}},
		{"mixed", [][2]string{{"photo_raw", "old.png"}}, []mpFile{{"photo", "picture.png", pngBytes()}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, conn, dir := wireMediaHandler(t)
			wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/media", append(slices.Clone(base), tc.extra...), tc.files, asUser("user")), http.StatusBadRequest)
			mustEq(t, "rows", rowCount(t, conn, "media"), 0)
			mustEq(t, "storage entries", len(mustVal(os.ReadDir(dir))(t)), 0)
		})
	}
}

// --- Scope Sweep Upload, Ledger, Cancel, Panic Recovery ---

func TestServerWritesTakeReadOnlyFilePart(t *testing.T) {
	ch, _, _ := newStorageHandler(t, entity.EntityConfig{
		Name: "sw_media", Table: "sw_media", Fields: []schema.Field{strField("caption", true), {Name: "photo", Type: schema.Image, ReadOnly: true}},
	}.WithTimestamps(false), `CREATE TABLE sw_media (id TEXT PRIMARY KEY, caption TEXT NOT NULL, photo TEXT)`)
	req := buildMultipartReq(t, http.MethodPost, "/orph_media", [][2]string{{"caption", "ok"}}, []mpFile{{"photo", "pic.png", pngBytes()}}, asUser("u1"), withCtx(WithServerWrites))
	body, saved, err := ch.parseMultipartBody(req)
	mustNoErr(t, err)
	if body["photo"] == nil || len(saved) == 0 {
		t.Fatalf("server write dropped read-only file part: body=%v saved=%v", body, saved)
	}
}

func TestMultipartTwoFilePartsOneKeyRefused(t *testing.T) {
	ch, _, _ := newStorageHandler(t, entity.EntityConfig{
		Name: "dup_media", Table: "dup_media", Fields: []schema.Field{{Name: "photo", Type: schema.Image}},
	}.WithTimestamps(false), `CREATE TABLE dup_media (id TEXT PRIMARY KEY, photo TEXT)`)
	_, _, err := ch.parseMultipartBody(buildMultipartReq(t, http.MethodPost, "/dup_media", nil, []mpFile{{"photo", "a.png", pngBytes()}, {"photo", "b.png", pngBytes()}}, asUser("u1")))
	mustErr(t, err)
}

func TestMultipartFloatTakesCanonicalSpellingOnly(t *testing.T) {
	ent := entity.Define("fl", entity.EntityConfig{Table: "fl", Fields: []schema.Field{{Name: "f", Type: schema.Float}}})
	mustEq(t, "1.5", coerceFormValue(ent, "f", "1.5"), any(1.5))
	for _, raw := range []string{"NaN", "Inf", "0x1p-2"} {
		mustEq(t, raw, coerceFormValue(ent, "f", raw), any(raw))
	}
}

type failingDeleteStorage struct{ upload.Storage }

func (failingDeleteStorage) Delete(context.Context, string) error { return errors.New("backend down") }

func TestSavedKeyLedgerKeepsFailedDelete(t *testing.T) {
	ctx := context.Background()
	failing := &savedKeyLedger{Storage: failingDeleteStorage{teststorage.New(t, t.TempDir())}}
	mustNoErr(t, failing.Save(ctx, "k1", strings.NewReader("x")))
	_ = failing.Delete(ctx, "k1")
	mustEq(t, "failed delete stays", slices.Contains(failing.saved(), "k1"), true)
	ok := &savedKeyLedger{Storage: teststorage.New(t, t.TempDir())}
	mustNoErr(t, ok.Save(ctx, "k2", strings.NewReader("x")))
	mustNoErr(t, ok.Delete(ctx, "k2"))
	mustEq(t, "deleted ledger len", len(ok.saved()), 0)
}

func TestWithUploadedKeysAccumulates(t *testing.T) {
	got := uploadedKeys(WithUploadedKeys(WithUploadedKeys(context.Background(), "a"), "b"))
	mustEq(t, "a", got["a"], true)
	mustEq(t, "b", got["b"], true)
}

func TestTxBoundDeleteKeepsStoredFile(t *testing.T) {
	ch, conn := clnWorld(t)
	tx := mustBeginTx(t, conn)
	bound := *ch
	bound.DB = tx
	mustNoErr(t, bound.DeleteOne(context.Background(), "a"))
	mustNoErr(t, tx.Rollback())
	mustEq(t, "clnKey exists", clnExists(t, ch, clnKey), true)
}

func TestCurrentMediaKeysAreTenantScoped(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("tmedia", "tmedia", "", []schema.Field{{Name: "photo", Type: schema.Image}, strField("tenant_id")}, func(c *entity.EntityConfig) { c.Scope.MultiTenant = true }),
		`CREATE TABLE tmedia (id TEXT PRIMARY KEY, photo TEXT, tenant_id TEXT)`)
	seedRows(t, conn, "tmedia", []map[string]any{{"id": "b1", "photo": "media/b-key", "tenant_id": "tb"}})
	req := buildTestRequest(t, http.MethodPut, "/tmedia/b1", nil, inTenant("ta"))
	mustEq(t, "other tenant key", mustVal(ch.currentMediaKeys(req.Context(), req, "", []any{"b1"})())(t)["media/b-key"], false)
}

func TestReleasedObjectDeleteOutlivesCancel(t *testing.T) {
	ch, _ := clnWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch.deleteAfterCommit(ctx, []string{clnNew})
	mustEq(t, "clnNew exists", clnExists(t, ch, clnNew), false)
}

func TestSavedUploadDeleteOutlivesCancel(t *testing.T) {
	ch, _ := clnWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch.deleteSavedUploads(ctx, []string{clnNew})
	mustEq(t, "clnNew exists", clnExists(t, ch, clnNew), false)
}

type panickingDeleteStorage struct{ upload.Storage }

func (panickingDeleteStorage) Delete(context.Context, string) error { panic("backend bug") }

func TestReleasedObjectDeleteRecoversPanic(t *testing.T) {
	ch, _ := clnWorld(t)
	ch.Storage = panickingDeleteStorage{ch.Storage}
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("panic escaped deleteAfterCommit: %v", rec)
		}
	}()
	ch.deleteAfterCommit(context.Background(), []string{clnNew})
}

// --- Image Derivation Pipeline ---

type fakeDeriver struct {
	out     *file.ImageDerivatives
	err     error
	calls   int
	lastRef string
}

func (f *fakeDeriver) DeriveImage(ctx context.Context, st upload.Storage, _ []byte, primaryRef string) (*file.ImageDerivatives, error) {
	f.calls++
	f.lastRef = primaryRef
	if f.err != nil {
		return nil, f.err
	}
	if f.out != nil {
		for _, v := range f.out.Variants {
			if err := st.Save(ctx, v.StorageRef, bytes.NewReader([]byte("rendition"))); err != nil {
				return nil, err
			}
		}
	}
	return f.out, nil
}

func fullDerivatives() *file.ImageDerivatives {
	return &file.ImageDerivatives{
		BlurHash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj", Placeholder: "data:image/jpeg;base64,/9j/4AAQ",
		Variants: []file.DerivedVariant{
			{StorageRef: "media/photo/x-sm.webp", MIME: "image/webp", Width: 320, Height: 240},
			{StorageRef: "media/photo/x-md.webp", MIME: "image/webp", Width: 640, Height: 480},
		},
	}
}

func deriveHandler(t *testing.T, extra ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	ddl, fields := `CREATE TABLE media (id TEXT PRIMARY KEY, caption TEXT, photo TEXT, doc TEXT`, []schema.Field{strField("caption"), {Name: "photo", Type: schema.Image}, {Name: "doc", Type: schema.File}}
	for _, f := range extra {
		fields, ddl = append(fields, f), ddl+`, `+f.Name+` TEXT`
	}
	ch, conn, _ := newStorageHandler(t, entity.EntityConfig{Name: "media", Table: "media", Fields: fields}.WithTimestamps(false), ddl+`)`)
	return ch, conn
}

func deriveSiblingFields() []schema.Field {
	return []schema.Field{strField("photo_blurhash"), strField("photo_placeholder"), {Name: "photo_variants", Type: schema.JSON}}
}

func postMediaPart(t *testing.T, ch *CrudHandler, field, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	return doMultipart(t, ch.Create(), http.MethodPost, "/media", [][2]string{{"caption", "a pic"}}, []mpFile{{field, filename, data}}, asUser("u1"))
}

func TestDerive_PopulatesDeclaredSiblingColumns(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	d := &fakeDeriver{out: fullDerivatives()}
	ch.ImageDeriver = d
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "calls", d.calls, 1)
	mustEq(t, "lastRef non-empty", d.lastRef != "", true)
	var hash, placeholder, variants string
	mustNoErr(t, conn.QueryRow(`SELECT photo_blurhash, photo_placeholder, photo_variants FROM media`).Scan(&hash, &placeholder, &variants))
	mustEq(t, "blurhash", hash, "LEHV6nWB2yk8pyo0adR*.7kCMdnj")
	mustEq(t, "placeholder non-empty", placeholder != "", true)
	refs := decodeBodyJSON[[]file.DerivedVariant](t, variants)
	if len(refs) != 2 || refs[0].Width != 320 {
		t.Errorf("photo_variants = %s", variants)
	}
}

func TestDerive_SkipsUndeclaredSiblingColumns(t *testing.T) {
	ch, conn := deriveHandler(t)
	ch.ImageDeriver = &fakeDeriver{out: fullDerivatives()}
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "photo non-empty", queryStr(t, conn, `SELECT photo FROM media`) != "", true)
}

func TestDerive_NotRunForFileFields(t *testing.T) {
	ch, _ := deriveHandler(t, deriveSiblingFields()...)
	d := &fakeDeriver{out: fullDerivatives()}
	ch.ImageDeriver = d
	wantStatus(t, postMediaPart(t, ch, "doc", "spec.pdf", append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte{'a'}, 32)...)), http.StatusCreated)
	mustEq(t, "deriver calls on File", d.calls, 0)
}

func TestDerive_NoDeriverLeavesSiblingsNull(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "blurhash", queryStr(t, conn, `SELECT COALESCE(photo_blurhash,'') FROM media`), "")
}

func TestDerive_FailureFailsTheRequest(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	ch.ImageDeriver = &fakeDeriver{err: errors.New("not a decodable image")}
	if rec := postMediaPart(t, ch, "photo", "pic.png", pngBytes()); rec.Code == http.StatusCreated {
		t.Fatalf("failed derive accepted: %s", rec.Body.String())
	}
	mustEq(t, "rows", rowCount(t, conn, "media"), 0)
}

func TestDerive_RejectsUnsafeDerivedMetadata(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	ch.ImageDeriver = &fakeDeriver{out: &file.ImageDerivatives{Variants: []file.DerivedVariant{{StorageRef: "../../etc/passwd", MIME: "image/webp", Width: 1, Height: 1}}}}
	if rec := postMediaPart(t, ch, "photo", "pic.png", pngBytes()); rec.Code == http.StatusCreated {
		t.Fatalf("traversal accepted: %s", rec.Body.String())
	}
	mustEq(t, "rows", rowCount(t, conn, "media"), 0)
}

func TestDerive_EmptyValuesAreNotWritten(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	ch.ImageDeriver = &fakeDeriver{out: &file.ImageDerivatives{BlurHash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj"}}
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	var placeholder, variants any
	mustNoErr(t, conn.QueryRow(`SELECT photo_placeholder, photo_variants FROM media`).Scan(&placeholder, &variants))
	mustEq(t, "placeholder", placeholder, any(nil))
	mustEq(t, "variants", variants, any(nil))
}

func TestDerive_PerFieldOverrideWins(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	def, override := &fakeDeriver{out: fullDerivatives()}, &fakeDeriver{out: &file.ImageDerivatives{BlurHash: "OVERRIDDEN0000000000000000ab"}}
	ch.ImageDeriver, ch.FieldImageDerivers = def, map[string]file.ImageDeriver{"photo": override}
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "override calls", override.calls, 1)
	mustEq(t, "default calls", def.calls, 0)
	mustEq(t, "blurhash", queryStr(t, conn, `SELECT photo_blurhash FROM media`), "OVERRIDDEN0000000000000000ab")
}

func TestDerive_PerFieldNilOptsOut(t *testing.T) {
	ch, conn := deriveHandler(t, deriveSiblingFields()...)
	def := &fakeDeriver{out: fullDerivatives()}
	ch.ImageDeriver, ch.FieldImageDerivers = def, map[string]file.ImageDeriver{"photo": nil}
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "default calls", def.calls, 0)
	mustEq(t, "blurhash", queryStr(t, conn, `SELECT COALESCE(photo_blurhash,'') FROM media`), "")
}

func TestDerive_UnlistedFieldUsesDefault(t *testing.T) {
	ch, _ := deriveHandler(t, deriveSiblingFields()...)
	def := &fakeDeriver{out: fullDerivatives()}
	ch.ImageDeriver, ch.FieldImageDerivers = def, map[string]file.ImageDeriver{"other_field": nil}
	wantStatus(t, postMediaPart(t, ch, "photo", "pic.png", pngBytes()), http.StatusCreated)
	mustEq(t, "default calls", def.calls, 1)
}

// --- Error Leaks, Image Type Gate, Key Column, Orphans, EXIF Strip ---

type leakyStore struct{ upload.Storage }

func (leakyStore) Save(context.Context, string, io.Reader) error {
	return &os.PathError{Op: "open", Path: "/srv/private-bucket/uploads/doc.png", Err: syscall.ENAMETOOLONG}
}

func TestUploadSaveErrorIsFixed500(t *testing.T) {
	ch := multipartLimitHandler(t)
	ch.Storage = leakyStore{ch.Storage}
	rec := doMultipart(t, ch.Create(), http.MethodPost, "/uploads", nil, []mpFile{{"doc", "doc.png", []byte("B")}}, asUser("u1"))
	wantStatus(t, rec, http.StatusInternalServerError)
	wantNotContains(t, rec.Body.String(), "private-bucket")
}

func TestMultipartSaveErrorNoAbsPathLeak(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	ch, _, dir := newStorageHandler(t, entity.EntityConfig{Name: "uploads", Table: "uploads", Fields: []schema.Field{strField("title"), {Name: "doc", Type: schema.File}}}.WithTimestamps(false), `CREATE TABLE uploads (id TEXT PRIMARY KEY, title TEXT, doc TEXT)`)
	locked := filepath.Join(dir, "uploads")
	if runtime.GOOS == "windows" {
		mustNoErr(t, os.Mkdir(locked, 0o700))
		filepermtest.MakeUnwritable(t, locked)
	} else {
		mustNoErr(t, os.Mkdir(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	}
	rec := doMultipart(t, ch.Create(), http.MethodPost, "/uploads", [][2]string{{"title", "leak-probe"}}, []mpFile{{"doc", "doc.png", bytes.Repeat([]byte("B"), 64)}}, asUser("u1"))
	wantStatus(t, rec, http.StatusInternalServerError)
	wantNotContains(t, rec.Body.String(), dir)
}

func TestMultipartImageFieldRefusesOtherTypes(t *testing.T) {
	ch, _, dir := newStorageHandler(t, entity.EntityConfig{Name: "logos", Table: "logos", Fields: []schema.Field{{Name: "logo", Type: schema.Image}, {Name: "doc", Type: schema.File}}}.WithTimestamps(false), `CREATE TABLE logos (id TEXT PRIMARY KEY, logo TEXT, doc TEXT)`)
	pdf := []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<<>>\nendobj\n")
	wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/logos", nil, []mpFile{{"logo", "logo.png", pdf}}, asUser("u1")), http.StatusBadRequest)
	mustEq(t, "stored files after refused image", len(walkFiles(t, dir)), 0)
	wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/logos", nil, []mpFile{{"doc", "logo.png", pdf}}, asUser("u1")), http.StatusCreated)
}

func TestUploadColumnHoldsStorageKey(t *testing.T) {
	for _, name := range []string{"shot#1.png", "100%.png"} {
		ch, conn := covUploadHandler(t)
		rec := doMultipart(t, ch.Create(), http.MethodPost, "/media", nil, []mpFile{{"photo", name, pngBytes()}}, asUser("u1"))
		wantStatus(t, rec, http.StatusCreated)
		stored := queryStr(t, conn, "SELECT photo FROM media WHERE id = ?", decodeSingleResponse(t, rec.Body.Bytes())["id"])
		mustEq(t, name+" exists", clnExists(t, ch, stored), true)
	}
}

func orphanMediaHandler(t *testing.T) (*CrudHandler, *sql.DB, string) {
	t.Helper()
	return newStorageHandler(t, entity.EntityConfig{Name: "orph_media", Table: "orph_media", Fields: []schema.Field{strField("caption", true), {Name: "photo", Type: schema.Image}, intField("count")}}.WithTimestamps(false), `CREATE TABLE orph_media (id TEXT PRIMARY KEY, caption TEXT NOT NULL, photo TEXT, count INTEGER)`)
}

func assertOrphanCleaned(t *testing.T, ch *CrudHandler, conn *sql.DB, dir string, h http.HandlerFunc, fields [][2]string, wantCode int, opts ...reqOpt) {
	t.Helper()
	wantStatus(t, doMultipart(t, h, http.MethodPost, "/orph_media", fields, []mpFile{{"photo", "pic.png", pngBytes()}}, append([]reqOpt{asUser("u1")}, opts...)...), wantCode)
	mustEq(t, "persisted rows", rowCount(t, conn, "orph_media"), 0)
	mustEq(t, "orphan files", len(walkFiles(t, dir)), 0)
}

func TestFailedCreateLeavesNoOrphanUpload(t *testing.T) {
	t.Run("validation failure on another field", func(t *testing.T) {
		ch, conn, dir := orphanMediaHandler(t)
		assertOrphanCleaned(t, ch, conn, dir, ch.Create(), [][2]string{{"count", "not-a-number"}}, http.StatusBadRequest)
	})
	t.Run("before-create hook rejection", func(t *testing.T) {
		ch, conn, dir := orphanMediaHandler(t)
		ch.Hooks = errHook(hook.BeforeCreate, "rejected")
		assertOrphanCleaned(t, ch, conn, dir, ch.Create(), [][2]string{{"caption", "ok"}, {"count", "1"}}, http.StatusBadRequest)
	})
	t.Run("client gone before the rollback", func(t *testing.T) {
		ch, conn, dir := orphanMediaHandler(t)
		ctx, cancel := context.WithCancel(ctxWithUser("u1"))
		ch.Hooks = regHook(hook.BeforeCreate, func(context.Context, any) error { cancel(); return fmt.Errorf("rejected") })
		assertOrphanCleaned(t, ch, conn, dir, ch.Create(), [][2]string{{"caption", "ok"}, {"count", "1"}}, http.StatusBadRequest, withCtx(func(context.Context) context.Context { return ctx }))
	})
	t.Run("multipart update on missing id", func(t *testing.T) {
		ch, conn, dir := orphanMediaHandler(t)
		assertOrphanCleaned(t, ch, conn, dir, ch.Update(), [][2]string{{"caption", "ok"}, {"count", "1"}}, http.StatusNotFound, withPathID("does-not-exist"))
	})
}

func TestUnwritableFilePartIsNotStored(t *testing.T) {
	for name, photo := range map[string]schema.Field{"read-only": {Name: "photo", Type: schema.Image, ReadOnly: true}, "hidden": {Name: "photo", Type: schema.Image, Hidden: true}} {
		t.Run(name, func(t *testing.T) {
			ch, _, dir := newStorageHandler(t, entity.EntityConfig{Name: "orph_media", Table: "orph_media", Fields: []schema.Field{strField("caption", true), photo}}.WithTimestamps(false), `CREATE TABLE orph_media (id TEXT PRIMARY KEY, caption TEXT NOT NULL, photo TEXT, count INTEGER)`)
			wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/orph_media", [][2]string{{"caption", "ok"}}, []mpFile{{"photo", "pic.png", pngBytes()}}, asUser("u1")), http.StatusCreated)
			mustEq(t, "unwritable stored files", len(walkFiles(t, dir)), 0)
		})
	}
}

func jpegWithExifMarker(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 10, G: 200, B: 30, A: 255})
	var enc bytes.Buffer
	mustNoErr(t, jpeg.Encode(&enc, img, nil))
	raw, payload := enc.Bytes(), append([]byte("Exif\x00\x00"), []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x00")...)
	seg := append([]byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
	return append(append(append([]byte{}, raw[:2]...), seg...), raw[2:]...)
}

func TestMultipartCreateStripsMetadataWhenOptedIn(t *testing.T) {
	uploadExif := func(mod func(*CrudHandler)) bool {
		ch, _ := covUploadHandler(t)
		dir := t.TempDir()
		ch.Storage = teststorage.New(t, dir)
		if mod != nil {
			mod(ch)
		}
		wantStatus(t, doMultipart(t, ch.Create(), http.MethodPost, "/media", [][2]string{{"caption", "exif"}}, []mpFile{{"photo", "pic.jpg", jpegWithExifMarker(t)}}, asUser("u1")), http.StatusCreated)
		files := walkFiles(t, dir)
		mustEq(t, "stored file count", len(files), 1)
		return bytes.Contains(mustVal(os.ReadFile(files[0]))(t), []byte("Exif\x00\x00"))
	}
	mustEq(t, "default preserves EXIF", uploadExif(nil), true)
	mustEq(t, "StripUploadMetadata removes EXIF", uploadExif(func(ch *CrudHandler) { ch.StripUploadMetadata = true }), false)
}

func upsertSecurityContext(userID, tenantID string) context.Context {
	ctx := context.Background()
	if userID != "" {
		ctx = handler.SetUser(ctx, &testUser{id: userID})
	}
	if tenantID != "" {
		ctx = tenant.SetTenantID(ctx, tenantID)
	}
	return ctx
}

func violationKeys(err error) map[string][]string {
	var validation *ValidationError
	if !errors.As(err, &validation) {
		return nil
	}
	out := map[string][]string{}
	for field, vs := range validation.Fields() {
		for _, v := range vs {
			out[field] = append(out[field], v.Reason.Key())
		}
	}
	return out
}

func queryLines(t testing.TB, conn *sql.DB, q string) []string {
	t.Helper()
	rows, err := conn.Query(q)
	mustNoErr(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		mustNoErr(t, rows.Scan(&s))
		out = append(out, s)
	}
	mustNoErr(t, rows.Err())
	return out
}

func mustUpsertOK(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any) map[string]any {
	t.Helper()
	row, err := ch.UpsertOne(ctx, body)
	mustNoErr(t, err)
	return row
}

func mustUpsertFail(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any) error {
	t.Helper()
	_, err := ch.UpsertOne(ctx, body)
	mustErr(t, err)
	return err
}

func mustUpsertErrIs(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any, target error) {
	t.Helper()
	if err := mustUpsertFail(t, ch, ctx, body); !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func upsertHookMock(t *testing.T) (*CrudHandler, sqlmock.Sqlmock) {
	t.Helper()
	conn, mock, err := sqlmock.New()
	mustNoErr(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return NewCrudHandler(entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{strField("id"), strField("title")}}.WithTimestamps(false)), conn).WithJSONCase(CaseSnake), mock
}

func expectMockConflict(mock sqlmock.Sqlmock, lock, newTitle string) {
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id, title FROM notes WHERE id = \$1` + lock).WithArgs("existing").WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("existing", "old"))
	mock.ExpectQuery(`INSERT INTO notes .* ON CONFLICT .* DO UPDATE SET`).WithArgs("existing", newTitle).WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("existing", newTitle))
	mock.ExpectCommit()
}

func TestUpsertBeforeUpdateConflictFailsClosed(t *testing.T) {
	for name, hk := range map[string]hook.HookFunc{
		"reject": func(context.Context, any) error { return errors.New("update rejected") },
		"stamp":  func(_ context.Context, d any) error { d.(map[string]any)["title"] = "stamped"; return nil },
	} {
		t.Run(name, func(t *testing.T) { checkUpsertBeforeUpdateConflict(t, hk) })
	}
}

func checkUpsertBeforeUpdateConflict(t *testing.T, hk hook.HookFunc) {
	t.Helper()
	ch, mock := upsertHookMock(t)
	expectMockConflict(mock, "", "first")
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "existing", "title": "first"})
	mustNoErr(t, mock.ExpectationsWereMet())
	calls := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, d any) error { calls++; return hk(ctx, d) })
	for _, p := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.AfterUpdate} {
		ch.Hooks.RegisterHook(p, func(context.Context, any) error { calls++; return nil })
	}
	body := map[string]any{"id": "existing", "title": "bypass"}
	res, err := ch.UpsertOne(context.Background(), body)
	if err == nil || !strings.Contains(err.Error(), "BeforeUpdate") || !strings.Contains(err.Error(), "UpdateOne") || res != nil || calls != 0 || !reflect.DeepEqual(body, map[string]any{"id": "existing", "title": "bypass"}) {
		t.Fatalf("refused upsert: res=%v err=%v hooks=%d body=%v", res, err, calls, body)
	}
}

func TestUpsertBeforeUpdateNewKeyFailsClosed(t *testing.T) {
	ch, _ := upsertHookMock(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return nil })
	if err := mustUpsertFail(t, ch, WithServerWrites(context.Background()), map[string]any{"id": "new", "title": "new"}); !strings.Contains(err.Error(), "BeforeUpdate") {
		t.Fatalf("new key bypassed BeforeUpdate guard: %v", err)
	}
}

func TestUpsertReadLocksTheRowOnPostgres(t *testing.T) {
	ch, mock := upsertHookMock(t)
	rememberDialect(ch.DB.(*sql.DB), true)
	expectMockConflict(mock, " FOR UPDATE", "new")
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "existing", "title": "new"})
	mustNoErr(t, mock.ExpectationsWereMet())
}

func upsertCascadeFixture(t *testing.T, arm string, jc JSONCase, extraFields ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := []schema.Field{strField("id"), strField("title"), strField("note_id")}
	for _, e := range extraFields {
		if i := slices.IndexFunc(fields, func(f schema.Field) bool { return f.Name == e.Name }); i >= 0 {
			fields[i] = e
		} else {
			fields = append(fields, e)
		}
	}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("post_id"), strField("body_text")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: fields, Relations: []entity.Relation{entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true), entity.HasOne("profile_row", "notes", "post_id").WithCascadeWrite(true), entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true), entity.ManyToMany("_tags", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true)}}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT, child_rows TEXT, profile_row TEXT, profileRow TEXT, tag_label TEXT)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body_text TEXT)`, `CREATE TABLE post_notes (post_id TEXT, note_id TEXT, PRIMARY KEY (post_id, note_id))`)
	hs["posts"].WithJSONCase(jc)
	seedRows(t, conn, "notes", []map[string]any{{"id": "child", "body_text": "before-child"}})
	if arm == "conflict" {
		seedRows(t, conn, "posts", []map[string]any{{"id": "parent", "title": "before"}})
		seedRows(t, conn, "notes", []map[string]any{{"id": "kid", "post_id": "parent", "body_text": "before-kid"}})
	}
	return hs["posts"], conn
}

func upsertCascadeState(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var out strings.Builder
	for _, q := range []string{`SELECT id || '|' || COALESCE(title, '') || '|' || COALESCE(note_id, '') FROM posts ORDER BY id`, `SELECT id || '|' || COALESCE(post_id, '') || '|' || COALESCE(body_text, '') FROM notes ORDER BY id`, `SELECT post_id || '|' || note_id FROM post_notes ORDER BY post_id, note_id`} {
		out.WriteString(strings.Join(queryLines(t, conn, q), "\n") + "\n--\n")
	}
	return out.String()
}

func checkUpsertMatchesControl(t *testing.T, arm string, jc JSONCase, fields []schema.Field, body, hookAdds map[string]any) map[string]any {
	t.Helper()
	control, controlDB := upsertCascadeFixture(t, arm, jc, fields...)
	cb := maps.Clone(body)
	maps.Copy(cb, hookAdds)
	want, wantErr := map[string]any(nil), error(nil)
	if arm == "insert" {
		want, wantErr = control.CreateOne(context.Background(), cb)
	} else {
		want, wantErr = control.UpdateOne(context.Background(), "parent", cb)
	}
	ch, conn := upsertCascadeFixture(t, arm, jc, fields...)
	afterHooks := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, d any) error { maps.Copy(d.(map[string]any), hookAdds); return nil })
	incAfter := func(context.Context, any) error { afterHooks++; return nil }
	ch.Hooks.RegisterHook(hook.AfterCreate, incAfter)
	ch.Hooks.RegisterHook(hook.AfterUpdate, incAfter)
	got, err := ch.UpsertOne(context.Background(), maps.Clone(body))
	if (err == nil) != (wantErr == nil) {
		t.Fatalf("%s upsert=%v,%v control=%v,%v", arm, got, err, want, wantErr)
	}
	if err != nil {
		if gk, wk := violationKeys(err), violationKeys(wantErr); !reflect.DeepEqual(gk, wk) || (gk == nil && err.Error() != wantErr.Error()) {
			t.Errorf("%s err=%v (%v) control=%v (%v)", arm, err, gk, wantErr, wk)
		}
	} else if !reflect.DeepEqual(got, want) || afterHooks != 1 {
		t.Errorf("%s upsert=%v (after=%d) control=%v", arm, got, afterHooks, want)
	}
	if gs, ws := upsertCascadeState(t, conn), upsertCascadeState(t, controlDB); gs != ws {
		t.Errorf("%s state\n%s\ncontrol\n%s", arm, gs, ws)
	}
	return got
}

func cascadeValues(rel entity.Relation) []any {
	nested := map[string]any{"id": "new-child", "body_text": "nested child"}
	switch rel.Type {
	case entity.RelHasMany:
		return []any{nil, []any{nested}, []any{}, []any{map[string]any{"id": "child", "body_text": "after-child"}}}
	case entity.RelManyToMany:
		return []any{nil, []any{"child"}, []any{}, []any{nested}}
	default:
		return []any{nil, nested, map[string]any{"id": "child", "body_text": "after-child"}, map[string]any{}, ""}
	}
}

func TestUpsertCascadesMatchCreateAndUpdate(t *testing.T) {
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		fx, _ := upsertCascadeFixture(t, "insert", jc)
		for _, rel := range fx.Entity.Config.Relations {
			checkUpsertRelCases(t, fx, jc, rel)
		}
	}
}

func checkUpsertRelCases(t *testing.T, fx *CrudHandler, jc JSONCase, rel entity.Relation) {
	t.Helper()
	keys := []string{rel.Name, fx.convertKey(rel.Name), casing.ToSnake(fx.convertKey(rel.Name))}
	for i, key := range keys {
		if slices.Contains(keys[:i], key) {
			continue
		}
		for vi, val := range cascadeValues(rel) {
			for _, arm := range []string{"insert", "conflict"} {
				t.Run(fmt.Sprintf("%s/%s/%d/%s", jc, key, vi, arm), func(t *testing.T) {
					checkUpsertMatchesControl(t, arm, jc, nil, map[string]any{"id": "parent", "title": "after", key: val}, nil)
				})
			}
		}
	}
}

func TestUpsertCascadeTakesItsArmsRules(t *testing.T) {
	body := map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "child", "body_text": "after-child"}}
	checkUpsertMatchesControl(t, "insert", CaseSnake, nil, body, nil)
	if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, nil, body, nil); got == nil || got["lead_row"] == nil {
		t.Fatalf("conflict upsert = %v, want updated lead_row", got)
	}
}

func TestUpsertCascadeFillsRequiredKey(t *testing.T) {
	fields := []schema.Field{strField("note_id", true)}
	existing := map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "child", "body_text": "lead"}}
	if got := checkUpsertMatchesControl(t, "insert", CaseSnake, fields, existing, nil); got != nil {
		t.Fatalf("insert existing child = %v", got)
	}
	if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, fields, existing, nil); got == nil || got["note_id"] != "child" {
		t.Fatalf("conflict = %v, want note_id child", got)
	}
	if got := checkUpsertMatchesControl(t, "insert", CaseSnake, fields, map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "fresh", "body_text": "lead"}}, nil); got == nil || got["note_id"] != "fresh" {
		t.Fatalf("insert fresh = %v, want note_id fresh", got)
	}
}

func TestUpsertCascadeOnlyConflictIsAWrite(t *testing.T) {
	for rel, nested := range map[string]any{"child_rows": []any{map[string]any{"id": "kid", "body_text": "after-kid"}}, "_tags": []any{"child"}} {
		if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, nil, map[string]any{"id": "parent", rel: nested}, nil); got == nil || got[rel] == nil {
			t.Fatalf("conflict upsert %s = %v", rel, got)
		}
	}
}

func TestUpsertCascadesEveryRelationAtOnce(t *testing.T) {
	arms := map[string][3]string{"insert": {"many-child", "one-child", "lead-child"}, "conflict": {"kid", "kid", "child"}}
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		for arm, ids := range arms {
			t.Run(string(jc)+"/"+arm, func(t *testing.T) {
				ch, _ := upsertCascadeFixture(t, arm, jc)
				body := map[string]any{"id": "parent", "title": "after", ch.convertKey("child_rows"): []any{map[string]any{"id": ids[0], "body_text": "many"}}, ch.convertKey("profile_row"): map[string]any{"id": ids[1], "body_text": "one"}, ch.convertKey("lead_row"): map[string]any{"id": ids[2], "body_text": "lead"}, ch.convertKey("_tags"): []any{"child"}}
				got := checkUpsertMatchesControl(t, arm, jc, nil, body, nil)
				for _, rel := range ch.Entity.Config.Relations {
					if got[ch.convertKey(rel.Name)] == nil {
						t.Errorf("upsert result missing %s: %v", rel.Name, got)
					}
				}
			})
		}
	}
}

func TestUpsertCascadesHookValues(t *testing.T) {
	for _, arm := range []string{"insert", "conflict"} {
		fx, _ := upsertCascadeFixture(t, arm, CaseCamel)
		for _, rel := range fx.Entity.Config.Relations {
			checkUpsertMatchesControl(t, arm, CaseCamel, nil, map[string]any{"id": "parent", "title": "after"}, map[string]any{fx.convertKey(rel.Name): cascadeValues(rel)[1]})
		}
	}
}

func TestUpsertIgnoresNonCascadeKeys(t *testing.T) {
	for arm, want := range map[string]string{"insert": "parent|after|\n--\nchild||before-child\n--\n\n--\n", "conflict": "parent|after|\n--\nchild||before-child\nkid|parent|before-kid\n--\n\n--\n"} {
		ch, conn := upsertCascadeFixture(t, arm, CaseCamel)
		body := map[string]any{"id": "parent", "title": "after"}
		for i := range ch.Entity.Config.Relations {
			ch.Entity.Config.Relations[i].CascadeWrite = false
			body[ch.convertKey(ch.Entity.Config.Relations[i].Name)] = map[string]any{}
		}
		if res := mustUpsertOK(t, ch, context.Background(), body); res["title"] != "after" || upsertCascadeState(t, conn) != want {
			t.Errorf("%s non-cascade mismatch: res=%v state=%q", arm, res, upsertCascadeState(t, conn))
		}
	}
}

func checkUpsertCascadeAlias(t *testing.T, fields []schema.Field, body map[string]any, wantRels []string) {
	t.Helper()
	creator, _ := upsertCascadeFixture(t, "insert", CaseCamel, fields...)
	mustNoErr(t, creator.Entity.Validate())
	created, err := creator.CreateOne(context.Background(), maps.Clone(body))
	mustNoErr(t, err)
	var got []string
	for _, rel := range creator.Entity.Config.Relations {
		switch created[creator.convertKey(rel.Name)].(type) {
		case map[string]any, []map[string]any:
			got = append(got, rel.Name)
		}
	}
	if !slices.Equal(got, wantRels) {
		t.Fatalf("create cascades = %v, want %v", got, wantRels)
	}
	checkUpsertMatchesControl(t, "insert", CaseCamel, fields, body, nil)
	checkUpsertMatchesControl(t, "conflict", CaseCamel, fields, body, nil)
}

func TestUpsertNormalizesCascadeKeys(t *testing.T) {
	checkUpsertCascadeAlias(t, []schema.Field{{Name: casing.ToCamel("child_rows"), WireName: "nestedValue", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "nestedValue": []any{map[string]any{"id": "new-child", "body_text": "nested child"}}}, []string{"child_rows"})
	checkUpsertCascadeAlias(t, []schema.Field{{Name: casing.ToCamel("profile_row"), WireName: "nestedValue", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "nestedValue": map[string]any{"id": "new-child", "body_text": "nested child"}}, []string{"profile_row"})
	checkUpsertCascadeAlias(t, []schema.Field{{Name: "tag_label", WireName: "_tags", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "_tags": []any{"child"}}, []string{"_tags"})
}

func TestUpsertKeepsScalarAliases(t *testing.T) {
	for _, alias := range []string{"tags", "Tags"} {
		for _, key := range []string{alias, "tag_label"} {
			checkUpsertCascadeAlias(t, []schema.Field{{Name: "tag_label", WireName: alias, Type: schema.String}}, map[string]any{"id": "parent", "title": "after", key: "plain scalar"}, nil)
		}
	}
}

func TestUpsertGeneratedCascadeMatchesCreate(t *testing.T) {
	fields := []schema.Field{{Name: "profileRow", Type: schema.UUID, AutoGenerate: schema.AutoUUID, Hidden: true}}
	checkUpsertMatchesControl(t, "insert", CaseCamel, fields, map[string]any{"id": "parent", "title": "after"}, nil)
	ch, conn := upsertCascadeFixture(t, "conflict", CaseCamel, fields...)
	before := upsertCascadeState(t, conn)
	err := mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "parent", "title": "after"})
	if !reflect.DeepEqual(violationKeys(err), map[string][]string{"profile_row": {"validation.not_object"}}) || upsertCascadeState(t, conn) != before {
		t.Errorf("conflict upsert = %v", err)
	}
}

func TestUpsertRefusesCascadeFilledKey(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("id"), strField("name")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "profiles", Table: "profiles", PrimaryKey: []string{"user_id"}, Fields: []schema.Field{strField("user_id"), strField("bio")},
			Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id").WithCascadeWrite(true)}}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE profiles (user_id TEXT PRIMARY KEY, bio TEXT)`)
	seedRows(t, conn, "users", []map[string]any{{"id": "u1", "name": "Ada"}})
	seedRows(t, conn, "profiles", []map[string]any{{"user_id": "u1", "bio": "stored"}})
	ch := hs["profiles"]
	for _, nested := range []map[string]any{{"id": "u1", "name": "Ada"}, {"id": "u2", "name": "Bo"}} {
		if !hasViolation(mustUpsertFail(t, ch, context.Background(), map[string]any{"bio": "moved", "user": nested}), "user", "validation.cascade_upsert_key") {
			t.Errorf("want cascade_upsert_key on %v", nested["id"])
		}
	}
	if queryVal[string](t, conn, `SELECT GROUP_CONCAT(id) FROM users`) != "u1" || queryVal[string](t, conn, `SELECT bio FROM profiles WHERE user_id = 'u1'`) != "stored" {
		t.Errorf("refused upserts mutated rows")
	}
	mustUpsertOK(t, ch, context.Background(), map[string]any{"user_id": "u1", "bio": "kept"})
}

func TestUpsertValidatesCascadeForeignKey(t *testing.T) {
	for _, arm := range []string{"insert", "conflict create child", "conflict update child"} {
		for _, txMode := range []string{"owned", "context", "bound"} {
			t.Run(arm+"/"+txMode, func(t *testing.T) {
				eachDialect(t, func(t *testing.T, conn *sql.DB) { runUpsertFKValidationCase(t, conn, arm, txMode) })
			})
		}
	}
}

func runUpsertFKValidationCase(t *testing.T, conn *sql.DB, arm, txMode string) {
	t.Helper()
	mustExec(t, conn, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT)`)
	mustExec(t, conn, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`)
	notes := entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String, Default: "bad"}, strField("body")}}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("title"), {Name: "note_id", Type: schema.String, Required: true, Pattern: "^ok-"}}, Relations: []entity.Relation{entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true)}}.WithTimestamps(false))
	notes.SetDB(conn)
	posts.SetDB(conn)
	ch, ctx := cascadeHandler(conn, CaseSnake, posts, notes), context.Background()
	_, createErr := ch.CreateOne(ctx, map[string]any{"id": "control", "lead_row": map[string]any{"id": "bad", "body": "nested"}})
	want := violationKeys(createErr)
	if createErr == nil || crudRefusal(ctx, createErr).code != http.StatusBadRequest || !reflect.DeepEqual(want, map[string][]string{"note_id": {"validation.pattern"}}) || rowCount(t, conn, "notes") != 0 {
		t.Fatalf("create control = %v (%v)", createErr, want)
	}
	if arm != "insert" {
		mustExec(t, conn, `INSERT INTO posts (id,title,note_id) VALUES ('parent','before','ok-before')`)
	}
	if arm == "conflict update child" {
		mustExec(t, conn, `INSERT INTO notes (id,body) VALUES ('bad','before-child')`)
	}
	execUpsertFKTx(t, conn, ch, arm, txMode, want)
	verifyUpsertFKAfter(t, conn, ch, notes, arm)
}

func execUpsertFKTx(t *testing.T, conn *sql.DB, ch *CrudHandler, arm, txMode string, want map[string][]string) {
	t.Helper()
	ctx, child, tx := context.Background(), map[string]any{"body": "changed"}, (*sql.Tx)(nil)
	if arm != "conflict create child" {
		child["id"] = "bad"
	}
	if txMode != "owned" {
		tx = beginTestTx(t, conn)
		defer tx.Rollback()
		if txMode == "context" {
			ctx = db.WithTx(ctx, tx)
		} else {
			ch.DB = tx
		}
	}
	if err := mustUpsertFail(t, ch, ctx, map[string]any{"id": "parent", "title": "after", "lead_row": child}); crudRefusal(ctx, err).code != http.StatusBadRequest || !reflect.DeepEqual(violationKeys(err), want) {
		t.Errorf("upsert = %v, want 400 %v", err, want)
	}
	if tx != nil {
		_, err := tx.Exec(`INSERT INTO notes (id,body) VALUES ('ok-unrelated','keep')`)
		mustNoErr(t, err)
		mustNoErr(t, tx.Commit())
	}
}

func verifyUpsertFKAfter(t *testing.T, conn *sql.DB, ch *CrudHandler, notes *entity.Entity, arm string) {
	t.Helper()
	wantBad := map[string]int{"conflict update child": 1}[arm]
	if rowCount(t, conn, "notes", "id = 'bad'") != wantBad || (wantBad == 1 && queryVal[string](t, conn, `SELECT body FROM notes WHERE id = 'bad'`) != "before-child") {
		t.Errorf("bad child state mismatch")
	}
	if (arm == "insert" && rowCount(t, conn, "posts") != 0) || (arm != "insert" && (queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'parent'`) != "before" || queryVal[string](t, conn, `SELECT note_id FROM posts WHERE id = 'parent'`) != "ok-before")) {
		t.Errorf("parent state mismatch")
	}
	ch.DB = conn
	notes.Config.Fields[0].Default = "ok-child"
	if row := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "parent", "title": "valid", "lead_row": map[string]any{"body": "valid-child"}}); row["note_id"] != "ok-child" {
		t.Fatalf("valid cascade = %v, want ok-child", row)
	}
}

func eachMigratedEntity(t *testing.T, name string, cfg entity.EntityConfig, fn func(*testing.T, *CrudHandler, *sql.DB)) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := entity.Define(name, cfg)
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn).WithJSONCase(CaseSnake), conn)
	})
}

var defaultNotesCfg = entity.EntityConfig{Fields: []schema.Field{strField("title"), {Name: "status", Type: schema.String, Default: "published"}}}.WithTimestamps(false)

func TestUpsertConflictKeepsOmittedColumns(t *testing.T) {
	eachMigratedEntity(t, "dnotes", defaultNotesCfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO dnotes (id, title, status) VALUES ('n1', 'orig', 'draft')`)
		if got := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1", "title": "edited"}); queryVal[string](t, conn, `SELECT title FROM dnotes WHERE id = 'n1'`) != "edited" || queryVal[string](t, conn, `SELECT status FROM dnotes WHERE id = 'n1'`) != "draft" || got["status"] != "draft" {
			t.Errorf("conflict arm overwrote status: %v", got)
		}
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n2", "title": "new"})
		if queryVal[string](t, conn, `SELECT status FROM dnotes WHERE id = 'n2'`) != "published" {
			t.Errorf("inserted status != published")
		}
	})
}

func wantEventType(t *testing.T, got <-chan event.Event, want string) {
	t.Helper()
	select {
	case ev := <-got:
		if ev.Type != want {
			t.Errorf("announced %s, want %s", ev.Type, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("announced nothing, want %s", want)
	}
}

func TestUpsertRollbackAnnouncesNothing(t *testing.T) {
	eachMigratedEntity(t, "dnotes", defaultNotesCfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO dnotes (id, title, status) VALUES ('n1', 'before', 'draft')`)
		bus, got := event.NewEventBus(), make(chan event.Event, 8)
		ch.Events = bus
		sub := func(_ context.Context, ev event.Event) error { got <- ev; return nil }
		t.Cleanup(bus.Subscribe(event.EntityCreated, sub))
		t.Cleanup(bus.Subscribe(event.EntityUpdated, sub))
		runTx := func(title string, fin func(*sql.Tx) error) {
			tx := beginTestTx(t, conn)
			mustUpsertOK(t, ch, db.WithTx(context.Background(), tx), map[string]any{"id": "n1", "title": title})
			mustNoErr(t, fin(tx))
		}
		runTx("after", (*sql.Tx).Rollback)
		wantNoCascadeEvent(t, got, time.Second, "rolled-back upsert")
		runTx("kept", (*sql.Tx).Commit)
		wantEventType(t, got, event.EntityUpdated)
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n9", "title": "new"})
		wantEventType(t, got, event.EntityCreated)
	})
}

func TestUpsertEmptyBodyInsertsDefaults(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("counter_items", "counter_items", "", []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}), `CREATE TABLE counter_items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT)`)
	if row := mustUpsertOK(t, ch, context.Background(), map[string]any{}); rowCount(t, conn, "counter_items") != 1 || row["id"] == nil {
		t.Errorf("rows=%d row=%v", rowCount(t, conn, "counter_items"), row)
	}
}

func TestUpsertDoNothingSkipsSoftDeleted(t *testing.T) {
	ch, conn := newTestHandler(t, scopedEntity("tags", "", false, true, strField("id")), `CREATE TABLE tags (id TEXT PRIMARY KEY, deleted_at TEXT)`)
	seedRows(t, conn, "tags", []map[string]any{{"id": "t1", "deleted_at": "2024-01-01T00:00:00Z"}})
	mustUpsertErrIs(t, ch, context.Background(), map[string]any{"id": "t1"}, errSoftDeletedResurrection)
}

func TestUpsertFloatIDNamesTheRow(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, strField("label"), {Name: "photo", Type: schema.Image}, {Name: "pan", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}}}.WithTimestamps(false)
	eachMigratedEntity(t, "cards", cfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO cards (id, label, photo, pan) VALUES (3000000, 'old', 'up/a.png', '4111')`)
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, p any) error {
			if id := p.(*hook.GetPayload).ID; id != "3000000" {
				return fmt.Errorf("BeforeGet was asked for %q", id)
			}
			return nil
		})
		for i, id := range []any{float64(3000000), float32(3000000), json.Number("3e6"), json.Number("3000000.0")} {
			for field, val := range map[string]string{"pan": "****", "photo": "up/a.png"} {
				label := fmt.Sprint(field, i)
				mustUpsertOK(t, ch, WithReadHooks(context.Background()), map[string]any{"id": id, "label": label, field: val})
				if rowCount(t, conn, "cards") != 1 || queryVal[string](t, conn, `SELECT max(label) FROM cards`) != label || queryVal[string](t, conn, `SELECT max(pan) FROM cards`) != "4111" {
					t.Errorf("upsert id %T(%v) %s stored wrong state", id, id, field)
				}
			}
		}
	})
}

func TestCallerSuppliedIncrementShapes(t *testing.T) {
	for want, vals := range map[bool][]any{false: {nil, 0, int32(0), int64(0), float64(0), json.Number("0"), "", "0"}, true: {7, int32(7), int64(7), float64(7), json.Number("7"), "7", true}} {
		for _, v := range vals {
			if callerSuppliedIncrement(v) != want {
				t.Errorf("callerSuppliedIncrement(%#v) = %v, want %v", v, !want, want)
			}
		}
	}
}

func TestIncrementBindValueCoercion(t *testing.T) {
	for _, c := range []struct{ in, want any }{{7, int64(7)}, {int32(7), int64(7)}, {float64(7), int64(7)}, {json.Number("7"), int64(7)}, {json.Number("x"), json.Number("x")}, {"7", "7"}} {
		if got, err := incrementBindValue(c.in); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("incrementBindValue(%#v) = %#v, %v", c.in, got, err)
		}
	}
	for _, in := range []any{float64(9007199254740993), json.Number("9007199254740993.0")} {
		if _, err := incrementBindValue(in); err == nil {
			t.Errorf("incrementBindValue(%#v) accepted precision loss", in)
		}
	}
}

func TestToolParamValuesShapes(t *testing.T) {
	for _, c := range []struct {
		in   any
		want []string
	}{{[]any{"draft", 2, true}, []string{"draft", "2", "true"}}, {"draft", []string{"draft"}}, {3.5, []string{"3.5"}}, {1000000.0, []string{"1000000"}}, {json.Number("9007199254740993"), []string{"9007199254740993"}}} {
		if got := toolParamValues(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("toolParamValues(%#v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func pgPagesUpsert(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return pgCrudSetup(t, makeEntityConfig(table, table, "owner_id", []schema.Field{strField("id"), strField("owner_id"), strField("title"), strField("body")}), `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT, body TEXT)`)
}

func wantPageRow(t *testing.T, conn *sql.DB, table, id, wantOwner, wantBody string) {
	t.Helper()
	var o, b string
	mustNoErr(t, conn.QueryRow("SELECT owner_id, body FROM "+table+" WHERE id = $1", id).Scan(&o, &b))
	if o != wantOwner || b != wantBody {
		t.Fatalf("row %s/%s = %q %q, want %q %q", table, id, o, b, wantOwner, wantBody)
	}
}

func TestPGUpsertNormalizedPKCannotHijack(t *testing.T) {
	ch, conn := pgPagesUpsert(t, "upsert_hook_pages")
	pgSeed(t, conn, "upsert_hook_pages", []map[string]any{{"id": "pricing", "owner_id": "alice", "title": "Pricing", "body": "alice original"}})
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, lowerPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "PRICING", "title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "upsert_hook_pages", "pricing", "alice", "alice original")
}

func waitForPGInsertLock(t *testing.T, conn *sql.DB, done <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if queryVal[int](t, conn, `SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE 'INSERT INTO upsert_race_pages%' AND datname = current_database()`) > 0 {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("upsert finished before commit: %v", err)
		default:
		}
	}
	t.Fatal("bob's upsert never blocked")
}

func TestPGUpsertRaceCannotHijack(t *testing.T) {
	ch, conn := pgPagesUpsert(t, "upsert_race_pages")
	conn.SetMaxOpenConns(4)
	other := beginTestTx(t, conn)
	defer other.Rollback()
	_, err := other.Exec("INSERT INTO upsert_race_pages (id, owner_id, title, body) VALUES ('race-1','alice','A','alice concurrent')")
	mustNoErr(t, err)
	done := make(chan error, 1)
	go func() {
		_, e := ch.UpsertOne(upsertSecurityContext("bob", ""), map[string]any{"id": "race-1", "title": "B", "body": "bob overwrote"})
		done <- e
	}()
	waitForPGInsertLock(t, conn, done)
	mustNoErr(t, other.Commit())
	select {
	case err := <-done:
		if !errors.Is(err, errUpsertForeignRow) {
			t.Fatalf("err = %v, want errUpsertForeignRow", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("upsert timed out")
	}
	wantPageRow(t, conn, "upsert_race_pages", "race-1", "alice", "alice concurrent")
}

func stampedItems(t *testing.T, hooks *hook.HookRegistry) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := newTestHandler(t, entity.EntityConfig{Table: "items", Fields: []schema.Field{strField("id"), strField("title")}, Exposure: &entity.ExposureConfig{Public: true}}, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT)`)
	ch.Hooks = hooks
	return ch, conn
}

func TestUpsertBindsStoredTimestamp(t *testing.T) {
	ch, conn := stampedItems(t, nil)
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "a", "title": "x", "created_at": "2026-01-01T00:00:00Z"})
	if queryVal[string](t, conn, `SELECT created_at FROM items WHERE id = 'a'`) != "2026-01-01T00:00:00.000000Z" || len(decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/items?created_at=2026-01-01T00:00:00Z", nil).Body.String()).Data) != 1 {
		t.Fatalf("stored timestamp or filter mismatch")
	}
}

func TestCreateHookTimeBindsStoredLayout(t *testing.T) {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeCreate, func(_ context.Context, d any) error {
		d.(map[string]any)["created_at"] = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		return nil
	})
	ch, conn := stampedItems(t, reg)
	_, err := ch.CreateOne(context.Background(), map[string]any{"id": "b", "title": "y"})
	mustNoErr(t, err)
	if got := queryVal[string](t, conn, `SELECT created_at FROM items WHERE id = 'b'`); got != "2026-01-01T00:00:00.000000Z" {
		t.Fatalf("stored created_at = %q", got)
	}
}

func TestUpsertNothingHiddenReturnsID(t *testing.T) {
	ch := readBackNotes(t, nil)
	assertIDOnly(t, "DO NOTHING on a draft", mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n2"}), "n2")
	if got := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1"}); got["body"] != "pub" {
		t.Fatalf("DO NOTHING on published row = %v", got)
	}
}

func pagesUpsertWorld(t *testing.T, hk hook.HookFunc, mutate ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := newTestHandler(t, makeEntityConfig("pages", "pages", "owner_id", []schema.Field{strField("id"), strField("owner_id"), strField("title"), strField("body")}, mutate...), `CREATE TABLE pages (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT, body TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "pages", []map[string]any{{"id": "pricing", "owner_id": "alice", "title": "Pricing", "body": "alice original"}})
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, hk)
	return ch, conn
}

func lowerPKHook(_ context.Context, data any) error {
	if s, ok := data.(map[string]any)["id"].(string); ok {
		data.(map[string]any)["id"] = strings.ToLower(s)
	}
	return nil
}

func slugPKHook(_ context.Context, data any) error {
	m := data.(map[string]any)
	if s, ok := m["title"].(string); m["id"] == nil && ok {
		m["id"] = strings.ToLower(s)
	}
	return nil
}

func TestUpsertNormalizedPKCannotHijack(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, lowerPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "PRICING", "title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "pages", "pricing", "alice", "alice original")
}

func TestUpsertDerivedPKCannotHijack(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, slugPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "pages", "pricing", "alice", "alice original")
	if row := mustUpsertOK(t, ch, upsertSecurityContext("alice", ""), map[string]any{"title": "Pricing", "body": "alice edited"}); row["body"] != "alice edited" {
		t.Fatalf("owner upsert = %v", row)
	}
}

func TestUpsertNormalizedPKKeepsSoftDelete(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, lowerPKHook, func(c *entity.EntityConfig) { c.Scope.SoftDelete = true })
	mustExec(t, conn, `INSERT INTO pages (id, owner_id, title, body, deleted_at) VALUES ('gone','bob','Gone','bob old','2024-01-01T00:00:00Z')`)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "GONE", "title": "Gone", "body": "revived"}, errSoftDeletedResurrection)
	wantPageRow(t, conn, "pages", "gone", "bob", "bob old")
}

func TestUpsertChecksBelongsToScope(t *testing.T) {
	ch := relwriteWorld(t)
	conn, alice := ch.DB.(*sql.DB), upsertSecurityContext("alice", "")
	if !errors.Is(mustUpsertFail(t, ch, alice, map[string]any{"id": "i2", "label": "x", "order_id": "o-bob"}), errNotFound) || rowCount(t, conn, "items", "id = 'i2'") != 0 {
		t.Fatalf("insert arm onto bob's order failed guard")
	}
	mustUpsertOK(t, ch, alice, map[string]any{"id": "i3", "label": "x", "order_id": "o-alice"})
	if !errors.Is(mustUpsertFail(t, ch, alice, map[string]any{"id": "i3", "label": "y", "order_id": "o-bob"}), errNotFound) || queryVal[string](t, conn, `SELECT order_id FROM items WHERE id = 'i3'`) != "o-alice" {
		t.Fatalf("update arm onto bob's order failed guard")
	}
}

func ownerPostsUpsert(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, scopedEntity("posts", "owner_id", false, false, strField("id"), strField("title")), `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT)`)
}

func tenantPostsUpsert(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, scopedEntity("posts", "", true, false, strField("id"), strField("tenant_id"), strField("title")), `CREATE TABLE posts (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT)`)
}

func assertUpsertScopeHijackRefused(t *testing.T, ch *CrudHandler, conn *sql.DB, col, victim, title string, attackerCtx context.Context) {
	t.Helper()
	seedRows(t, conn, "posts", []map[string]any{{"id": "post-1", col: victim, "title": title}})
	mustUpsertFail(t, ch, attackerCtx, map[string]any{"id": "post-1", "title": "pwned"})
	if queryVal[string](t, conn, `SELECT `+col+` FROM posts WHERE id = 'post-1'`) != victim || queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'post-1'`) != title {
		t.Fatalf("SECURITY: %s=%s row hijacked", col, victim)
	}
}

func TestUpsert_RefusesSoftDeletedResurrection(t *testing.T) {
	ch, conn := newTestHandler(t, scopedEntity("posts", "", false, true, strField("id"), strField("title", true), schema.Field{Name: "body", Type: schema.Text}), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, body TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "post-1", "title": "deleted", "body": "legacy", "deleted_at": "2024-01-01T00:00:00Z"}})
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "mutated", "body": "tampered"})
	if queryVal[string](t, conn, `SELECT body FROM posts WHERE id = 'post-1'`) != "legacy" {
		t.Fatalf("rejected upsert mutated body")
	}
}

func TestUpsert_OwnerFieldStampedFromContext(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	if row := mustUpsertOK(t, ch, upsertSecurityContext("alice", ""), map[string]any{"id": "post-1", "title": "hello"}); row["owner_id"] != "alice" {
		t.Fatalf("owner_id = %v, want alice", row["owner_id"])
	}
}

func TestUpsert_BodyOwnerFieldCannotOverrideContext(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	if row := mustUpsertOK(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "post-1", "owner_id": "alice", "title": "tampered"}); row["owner_id"] != "bob" {
		t.Fatalf("owner_id = %v, want bob", row["owner_id"])
	}
}

func TestUpsert_AnonymousCallerRejectedOnOwnerScopedEntity(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "anonymous"})
}

func TestUpsert_AnonymousBodyOwnerFieldRejected(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "owner_id": "alice", "title": "forged"})
}

func TestUpsert_CannotHijackOtherOwnersRow(t *testing.T) {
	ch, conn := ownerPostsUpsert(t)
	assertUpsertScopeHijackRefused(t, ch, conn, "owner_id", "alice", "alice secret", upsertSecurityContext("bob", ""))
}

func TestUpsert_CannotHijackOtherTenantsRow(t *testing.T) {
	ch, conn := tenantPostsUpsert(t)
	assertUpsertScopeHijackRefused(t, ch, conn, "tenant_id", "tenant-a", "a secret", upsertSecurityContext("", "tenant-b"))
}

func TestUpsert_RejectsDangerousMediaURL(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("profiles", "profiles", "", []schema.Field{strField("id"), {Name: "avatar", Type: schema.Image}}), `CREATE TABLE profiles (id TEXT PRIMARY KEY, avatar TEXT)`)
	for _, bad := range []string{"javascript:alert(document.cookie)", "data:text/html,<script>alert(1)</script>", "../../../etc/passwd"} {
		mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "p1", "avatar": bad})
	}
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "p2", "avatar": "https://cdn.example.com/a.png"})
	if rowCount(t, conn, "profiles", "id = 'p1'") != 0 {
		t.Errorf("dangerous avatar URL persisted")
	}
}

func TestUpsert_MissingTenantContextRejected(t *testing.T) {
	ch, _ := tenantPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "orphan"})
}

func TestUpsert_BodyTenantFieldWithoutContextRejected(t *testing.T) {
	ch, _ := tenantPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "tenant_id": "victim-tenant", "title": "forged"})
}

func TestUpsertAutoIncrementPKHonored(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("counter_items", "counter_items", "", []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}), `CREATE TABLE counter_items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT)`)
	seedRows(t, conn, "counter_items", []map[string]any{{"id": 1, "title": "original"}})
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": 1, "title": "updated"})
	if rowCount(t, conn, "counter_items") != 1 || queryVal[string](t, conn, `SELECT title FROM counter_items WHERE id = 1`) != "updated" {
		t.Fatalf("autoinc upsert did not overwrite row 1")
	}
}

const staleStamp = "2000-01-01T00:00:00.000000Z"

func forStampedNotes(t *testing.T, fn func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB)) {
	eachMigratedEntity(t, "tsnotes", entity.EntityConfig{Fields: []schema.Field{strField("title")}}.WithTimestamps(true), func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO tsnotes (id, title, created_at, updated_at) VALUES ('n1', 'orig', $1, $1)`, staleStamp)
		rec := &insertRecorder{db: conn}
		ch.DB = rec
		fn(t, ch, rec, conn)
	})
}

func stampMoved(t *testing.T, conn *sql.DB, col string) bool {
	t.Helper()
	return queryVal[int](t, conn, `SELECT COUNT(*) FROM tsnotes WHERE id = 'n1' AND `+col+` > $1`, staleStamp) == 1
}

func TestUpsertConflictRestampsUpdatedAt(t *testing.T) {
	forStampedNotes(t, func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB) {
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1", "title": "edited", "updated_at": "1999-01-01T00:00:00.000000Z"})
		_, set, ok := strings.Cut(rec.inserts[0], "DO UPDATE SET ")
		set, _, _ = strings.Cut(set, " RETURNING ")
		if len(rec.inserts) != 1 || !ok || !strings.Contains(set, "updated_at = $") || strings.Contains(set, "created_at") || !stampMoved(t, conn, "updated_at") || stampMoved(t, conn, "created_at") {
			t.Errorf("bad conflict timestamp behavior: inserts=%q", rec.inserts)
		}
	})
}

func TestUpsertNoopKeepsUpdatedAt(t *testing.T) {
	forStampedNotes(t, func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB) {
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1"})
		if len(rec.inserts) != 1 || !strings.Contains(rec.inserts[0], "DO NOTHING") || stampMoved(t, conn, "updated_at") {
			t.Errorf("noop upsert mutated updated_at or SQL: %q", rec.inserts)
		}
	})
}

func TestUpsertScopedNoopKeepsUpdatedAt(t *testing.T) {
	run := func(t *testing.T, cfg entity.EntityConfig, ctx context.Context) {
		ch, conn := newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, tenant_id TEXT, title TEXT, created_at TEXT, updated_at TEXT)`)
		mustExec(t, conn, `INSERT INTO posts (id, owner_id, tenant_id, title, created_at, updated_at) VALUES ('p1', 'alice', 'tenant-a', 'orig', $1, $1)`, staleStamp)
		mustUpsertOK(t, ch, ctx, map[string]any{"id": "p1"})
		noop := queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`)
		mustUpsertOK(t, ch, ctx, map[string]any{"id": "p1", "title": "new"})
		if noop != staleStamp || queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`) == staleStamp {
			t.Errorf("updated_at noop=%q after=%q", noop, queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`))
		}
	}
	t.Run("owner", func(t *testing.T) {
		run(t, scopedEntity("posts", "owner_id", false, false, strField("id"), strField("title")).WithTimestamps(true), upsertSecurityContext("alice", ""))
	})
	t.Run("tenant", func(t *testing.T) {
		run(t, scopedEntity("posts", "", true, false, strField("id"), strField("tenant_id"), strField("owner_id"), strField("title")).WithTimestamps(true), upsertSecurityContext("", "tenant-a"))
	})
}
