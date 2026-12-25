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
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/framework/hook"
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
	beforeWrite func()
	writes      []string
}

func (e *imageRaceExecutor) QueryRowContext(ctx context.Context, stmt string, args ...any) *sql.Row {
	if strings.HasPrefix(stmt, "UPDATE cln SET") || strings.HasPrefix(stmt, "INSERT INTO cln ") {
		e.writes = append(e.writes, stmt)
		if cb := e.beforeWrite; cb != nil {
			e.beforeWrite = nil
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
			{"upsert-foreign", `UPDATE cln SET owner_id = 'bob' WHERE id = 'a'`, ups, func(t *testing.T, err error) { wantErrIs(t, err, errUpsertForeignRow) }},
			{"upsert-deleted", `UPDATE cln SET deleted_at = '2026-11-04' WHERE id = 'a'`, ups, func(t *testing.T, err error) { wantErrIs(t, err, errSoftDeletedResurrection) }},
		}
		for _, tc := range cases {
			t.Run(tc.name+"/"+fmt.Sprint(initial), func(t *testing.T) { runImageRaceCase(t, ctx, initial, tc.sql, tc.write, tc.check) })
		}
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
