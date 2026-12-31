package agentpermissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

const (
	policy          = "/auth/agents/policy"
	permissionsPath = "/auth/agents/builder/permissions"
	activity        = "/auth/agents/builder/activity"
	read            = "builds:read"
	start           = "builds:start"
	rotate          = "credentials:rotate"
	deploy          = "release:deploy"
)

type testDirectory struct {
	admin string
	agent Agent
	found func() // runs when an agent is looked up
}

func (d *testDirectory) Viewer(ctx context.Context, tx *sql.Tx, user string) (Viewer, error) {
	return Viewer{Company: "Acme", Admin: user == d.admin}, nil
}
func (d *testDirectory) ActiveAgent(ctx context.Context, tx *sql.Tx, company, id string) (Agent, error) {
	if company != "Acme" || id != d.agent.ID {
		return Agent{}, sql.ErrNoRows
	}
	if d.found != nil {
		d.found()
	}
	return d.agent, nil
}

type browser struct {
	h             http.Handler
	session, csrf *http.Cookie
}
type rig struct {
	p                   *Plugin
	dir                 *testDirectory
	admin, owner, other *browser
	who                 Principal
}

// openDB is the database a test runs on. TestPostgres swaps it.
var openDB = func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }

func setup(t *testing.T) *rig {
	t.Helper()
	return setupWithAuth(t, nil)
}

func setupWithAuth(t *testing.T, initGenerated func(*Plugin, *auth.AuthManager) http.Handler) *rig {
	t.Helper()
	db := openDB(t)
	users := auth.NewEntityUserStore(db, "users")
	m := auth.New(auth.AuthConfig{DevMode: true, UserStore: users})
	d := &testDirectory{}
	p := &Plugin{DB: db, Host: uihost.New(app.NewApp("access")), Directory: d, Actions: []Action{
		{read, "Read build status"}, {start, "Start builds"}, {rotate, "Rotate own credentials"}, {deploy, "Deploy to production"},
	}}
	var h http.Handler
	if initGenerated != nil {
		h = initGenerated(p, m)
	} else {
		m.Use(p)
		if err := m.Init(nil); err != nil {
			t.Fatal(err)
		}
		r := router.New()
		r.Use(auth.SessionMiddleware(m), auth.CSRF())
		m.RegisterRoutes(r)
		h = r
	}
	makeBrowser := func(name string) (*browser, string) {
		u, err := users.CreateUser(t.Context(), name+"@example.com", "placeholder", nil)
		if err != nil {
			t.Fatal(err)
		}
		s, _, err := m.MintSession(t.Context(), u.GetID(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return &browser{h: h, session: &http.Cookie{Name: m.Config().SessionCookie, Value: s.Token}}, u.GetID()
	}
	admin, adminID := makeBrowser("admin")
	owner, ownerID := makeBrowser("alice")
	other, _ := makeBrowser("other")
	d.admin = adminID
	d.agent = Agent{ID: "builder", Owner: ownerID, Resource: "Atlas", Generation: 1, Name: "Atlas Builder", Eligible: []string{read, start, rotate}}
	return &rig{p, d, admin, owner, other, Principal{"Acme", "builder", "Atlas", 1}}
}

func (b *browser) request(t *testing.T, path string, payload any, jsonResponse bool, want int) string {
	t.Helper()
	r, typ := newRequest(t, path, payload)
	if jsonResponse {
		r.Header.Set("Accept", "application/json")
	}
	if b.session != nil {
		r.AddCookie(b.session)
	}
	if b.csrf != nil {
		r.AddCookie(b.csrf)
		if typ == "application/json" {
			r.Header.Set("X-CSRF-Token", b.csrf.Value)
		}
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s got %d want %d: %.350s", r.Method, path, w.Code, want, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if strings.HasSuffix(c.Name, auth.CSRFCookieName) {
			b.csrf = c
		}
	}
	return w.Body.String()
}
func (b *browser) view(t *testing.T, path string) View {
	t.Helper()
	var v View
	if err := json.Unmarshal([]byte(b.request(t, path, nil, true, 200)), &v); err != nil {
		t.Fatal(err)
	}
	return v
}
func (b *browser) choose(t *testing.T, path, mode string, actions ...string) {
	t.Helper()
	b.request(t, path, Choice{b.view(t, path).Version, mode, actions}, true, 200)
}
func (g *rig) check(t *testing.T, action string, want bool) {
	t.Helper()
	got, err := g.p.Check(t.Context(), g.who, action)
	if err != nil || got != want {
		t.Fatalf("action %s got %v want %v err %v", action, got, want, err)
	}
}

// Every test that keeps anything runs on Postgres too.
func TestPostgres(t *testing.T) {
	before := openDB
	t.Cleanup(func() { openDB = before })
	openDB = func(t *testing.T) *sql.DB {
		db := pgtest.DB(t)
		db.SetMaxOpenConns(8) // saves meet in the database, not in the pool
		return db
	}
	for name, test := range map[string]func(*testing.T){
		"caps": TestCompanyCapsAndAudit, "forms": TestAutomaticForms, "generation": TestControllerAndGeneration, "rollback": TestAuditFailureRollsBack,
		"concurrent": TestConcurrentChoices, "isolation": TestCompanyIsolationAndCurrentAuthority, "revoke": TestRevokeUnavailableGrants,
		"transaction": TestCheckInAppTransaction, "history": TestHistoryBound, "export": TestExportAndErasePermissions,
		"admin": TestAdminPolicyAndActivity, "record": TestAgentRecordTab, "saves wait": testSavesWait, "saves wait at repeatable read": testSavesWaitRepeatableRead,
	} {
		t.Run(name, test)
	}
}

// Two saves are held until both read the version they change, or one waits for the other. One is saved.
func testSavesWait(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	v := g.owner.view(t, permissionsPath)
	var arrived atomic.Int32
	both := make(chan struct{})
	g.dir.found = func() {
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(300 * time.Millisecond):
		}
	}
	errs := make(chan error, 2)
	for _, action := range []string{read, rotate} {
		go func() {
			_, err := g.p.apply(context.Background(), g.dir.agent.Owner, "builder", false, &Choice{v.Version, "custom", []string{action}})
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), stale) {
		t.Fatalf("both were made on one version: %v, %v", a, b)
	}
}

// A server may start every transaction at REPEATABLE READ, where a save that
// waited would still read the version from before the wait.
func testSavesWaitRepeatableRead(t *testing.T) {
	plain := openDB
	defer func() { openDB = plain }()
	openDB = func(t *testing.T) *sql.DB {
		db := plain(t)
		db.SetMaxIdleConns(8)
		held := make([]*sql.Conn, 8)
		for i := range held {
			c, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.ExecContext(t.Context(), "SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
				t.Fatal(err)
			}
			held[i] = c
		}
		for _, c := range held {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return db
	}
	testSavesWait(t)
}

func TestCompanyCapsAndAudit(t *testing.T) {
	g := setup(t)
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, read, false)
	g.admin.choose(t, policy, "custom", read, start, rotate)
	g.check(t, read, false)
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, read, true)
	g.check(t, rotate, true)
	g.check(t, deploy, false)
	g.admin.choose(t, policy, "all")
	g.check(t, deploy, false)
	g.dir.agent.Eligible = append(g.dir.agent.Eligible, deploy)
	g.check(t, deploy, false)
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, deploy, true)
	staleChoice := Choice{g.owner.view(t, permissionsPath).Version, "all", nil}
	g.admin.choose(t, policy, "custom", read)
	g.owner.request(t, permissionsPath, staleChoice, true, 409)
	g.check(t, rotate, false)
	g.check(t, read, true)
	g.admin.choose(t, policy, "all")
	g.check(t, rotate, false)
	g.owner.choose(t, permissionsPath, "revoke")
	g.check(t, read, false)
	var events []Event
	if err := json.Unmarshal([]byte(g.owner.request(t, activity, nil, true, 200)), &events); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ actor, decision string }{{g.dir.admin, "withdraw " + rotate}, {g.dir.agent.Owner, "all"}, {"agent/builder", "allow " + deploy}, {g.dir.agent.Owner, "revoke"}} {
		if !slices.ContainsFunc(events, func(e Event) bool { return e.Actor == want.actor && e.Decision == want.decision }) {
			t.Errorf("missing event %v", want)
		}
	}
}

func TestAutomaticForms(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "custom", read, rotate)
	for _, endpoint := range []string{policy, "/auth/agents/activity"} {
		g.admin.request(t, endpoint, nil, false, 200)
	}
	body := g.owner.request(t, permissionsPath, nil, false, 200)
	for _, s := range []string{"Atlas Builder", "Allow all available actions", "Blocked by company policy", "Rotate own credentials"} {
		if !strings.Contains(body, s) {
			t.Errorf("missing %q", s)
		}
	}
	field := func(name string) string {
		m := regexp.MustCompile(`name="` + name + `"[^>]*value="([^"]+)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("missing field %s", name)
		}
		return html.UnescapeString(m[1])
	}
	f := url.Values{"mode": {"custom"}, "actions": {start}, "version": {field("version")}, "_csrf": {field("_csrf")}}
	g.owner.request(t, permissionsPath, f, false, 400)
	f["actions"] = []string{read, rotate}
	g.owner.request(t, permissionsPath, f, false, 303)
	g.check(t, read, true)
	g.check(t, rotate, true)
	g.owner.request(t, activity, nil, false, 200)
}

func TestControllerAndGeneration(t *testing.T) {
	g := setup(t)
	g.owner.request(t, policy, nil, true, 404)
	g.other.request(t, permissionsPath, nil, true, 404)
	g.other.request(t, activity, nil, true, 404)
	g.admin.request(t, permissionsPath, nil, true, 404)
	noSession := &browser{h: g.owner.h}
	noSession.request(t, permissionsPath, nil, true, 401)
	g.admin.choose(t, policy, "all")
	v := g.owner.view(t, permissionsPath)
	g.owner.request(t, permissionsPath, Choice{v.Version, "custom", []string{deploy}}, true, 400)
	g.owner.csrf = nil
	g.owner.request(t, permissionsPath, Choice{v.Version, "all", nil}, true, 403)
	g.owner.choose(t, permissionsPath, "all")
	g.dir.agent.Generation++
	if ok, _ := g.p.Check(t.Context(), g.who, read); ok {
		t.Fatal("old generation approved")
	}
	g.who.Generation++
	g.check(t, read, false)
}

func TestAuditFailureRollsBack(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	v := g.owner.view(t, permissionsPath)
	offline := "CREATE TRIGGER reject_event BEFORE INSERT ON agent_events BEGIN SELECT RAISE(ABORT,'audit offline'); END"
	if g.p.postgres {
		offline = "CREATE FUNCTION offline() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'audit offline'; END $$; CREATE TRIGGER reject_event BEFORE INSERT ON agent_events EXECUTE FUNCTION offline()"
	}
	if _, err := g.p.DB.Exec(offline); err != nil {
		t.Fatal(err)
	}
	g.owner.request(t, permissionsPath, Choice{v.Version, "all", nil}, true, 503)
	if got := g.owner.view(t, permissionsPath); len(got.selected()) != 0 {
		t.Fatal("approval persisted without audit")
	}
}

func TestConcurrentChoices(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	v := g.owner.view(t, permissionsPath)
	ch := make(chan error, 2)
	for _, action := range []string{read, rotate} {
		go func() {
			_, err := g.p.apply(t.Context(), g.dir.agent.Owner, "builder", false, &Choice{v.Version, "custom", []string{action}})
			ch <- err
		}()
	}
	first, second := <-ch, <-ch
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, stale) {
		t.Fatalf("expected one save and one stale update, got %v, %v", first, second)
	}
	if len(g.owner.view(t, permissionsPath).selected()) != 1 {
		t.Fatal("concurrent choices combined")
	}
}

func TestCompanyIsolationAndCurrentAuthority(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	g.owner.choose(t, permissionsPath, "all")
	g.dir.agent.Eligible = []string{read}
	g.check(t, start, false)
	g.check(t, read, true)
	other := g.who
	other.Company = "Other"
	if ok, _ := g.p.Check(t.Context(), other, read); ok {
		t.Fatal("company mismatch permitted")
	}
	other = g.who
	other.Resource = "another-project"
	if ok, _ := g.p.Check(t.Context(), other, read); ok {
		t.Fatal("resource mismatch permitted")
	}
	g.admin.choose(t, policy, "revoke")
	g.check(t, read, false)
	g.admin.choose(t, policy, "all")
	g.check(t, read, false)
}

func newRequest(t *testing.T, path string, payload any) (*http.Request, string) {
	t.Helper()
	var body, typ string
	method := "GET"
	if payload != nil {
		method = "POST"
		switch v := payload.(type) {
		case url.Values:
			body = v.Encode()
			typ = "application/x-www-form-urlencoded"
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			body = string(raw)
			typ = "application/json"
		}
	}
	r := httptest.NewRequest(method, "https://app.example"+path, strings.NewReader(body))
	if typ != "" {
		r.Header.Set("Content-Type", typ)
	}
	return r, typ
}

func TestRevokeUnavailableGrants(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	g.owner.choose(t, permissionsPath, "custom", read)
	g.dir.agent.Eligible = nil
	g.check(t, read, false)
	if !strings.Contains(g.owner.request(t, permissionsPath, nil, false, 200), "Revoke all access") {
		t.Error("revoke missing for a stored approval")
	}
	g.owner.choose(t, permissionsPath, "revoke")
	var events []Event
	if err := json.Unmarshal([]byte(g.owner.request(t, activity, nil, true, 200)), &events); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || !slices.Equal(events[0].Before, []string{read}) || len(events[0].After) != 0 {
		t.Fatalf("incorrect consent history: %+v", events)
	}
	g.dir.agent.Eligible = []string{read}
	g.check(t, read, false)
}

func TestCheckInAppTransaction(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	g.owner.choose(t, permissionsPath, "all")
	fw := framework.NewApp(framework.WithDB(g.p.DB))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	rollback := errors.New("operation cancelled")
	err := fw.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		allowed, err := g.p.Check(ctx, g.who, read)
		if err != nil || !allowed {
			t.Fatalf("check %v, %v", allowed, err)
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_events WHERE decision=$1", "allow "+read).Scan(&count); err != nil || count != 1 {
			t.Fatalf("missing decision in transaction %v %d", err, count)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if strings.Contains(g.owner.request(t, activity, nil, true, 200), "allow "+read) {
		t.Error("decision survived rollback")
	}
}

func TestHistoryBound(t *testing.T) {
	g := setup(t)
	for range 51 {
		g.check(t, read, false)
	}
	var events []Event
	if err := json.Unmarshal([]byte(g.owner.request(t, activity, nil, true, 200)), &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 50 || events[0].ID != 51 || events[49].ID != 2 {
		t.Fatal("history must return latest 50 events first")
	}
}

func TestStrictChoiceJSON(t *testing.T) {
	for _, body := range []string{
		`{"mode":"revoke","mode":"all"}`,
		`{"mode":"revoke","MODE":"all"}`,
		`{"mode":"custom","unknown":true}`,
		`{"mode":"custom"} {}`,
	} {
		req := httptest.NewRequest(http.MethodPost, permissionsPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if _, err := readChoice(httptest.NewRecorder(), req); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestExportAndErasePermissions(t *testing.T) {
	g := setup(t)
	g.admin.choose(t, policy, "all")
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, read, true)
	app := framework.NewApp(framework.WithDB(g.p.DB))
	dir := t.TempDir()
	if err := app.ExportData(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"agent_allow.ndjson", "agent_events.ndjson"} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || !strings.Contains(string(data), g.dir.agent.Owner) {
			t.Errorf("missing owner in %s: %v", file, err)
		}
	}
	for _, table := range []string{"agent_allow", "agent_events", "users"} {
		if _, err := g.p.DB.Exec("DELETE FROM " + table); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.ImportData(t.Context(), dir); err != nil {
		t.Fatalf("restore: %v", err)
	}
	g.check(t, read, true)
	owner := g.dir.agent.Owner
	if _, err := app.EraseUserData(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	var events, remaining, policyRows int
	if err := g.p.DB.QueryRow("SELECT COUNT(*), COUNT(CASE WHEN owner=$1 OR actor=$1 THEN 1 END) FROM agent_events", owner).Scan(&events, &remaining); err != nil {
		t.Fatal(err)
	}
	if err := g.p.DB.QueryRow("SELECT COUNT(*) FROM agent_allow WHERE agent=''").Scan(&policyRows); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 || events != 4 || policyRows != len(g.p.Actions) {
		t.Fatalf("retained identifiers %d, events %d, policy rows %d", remaining, events, policyRows)
	}
	g.check(t, read, false)
}

func TestChoiceRefusalsAnswerTheRightStatus(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	for name, c := range map[string]struct {
		typ, body string
		status    int
	}{
		"plain text":       {"text/plain", "mode=all", 415},
		"no media type":    {"", "mode=all", 415},
		"two modes":        {form, "version=v1&mode=all&mode=revoke", 400},
		"no version":       {form, "mode=all", 400},
		"NUL in the mode":  {form, "version=v1&mode=a%00ll", 400},
		"malformed escape": {form, "version=v1&mode=%zz", 400},
		"oversized JSON":   {"application/json", `{"mode":"` + strings.Repeat("a", 2<<20) + `"}`, 413},
		"form choice":      {form, "version=v1&mode=custom&actions=" + url.QueryEscape(read) + "&actions=" + url.QueryEscape(start), 0},
	} {
		req := httptest.NewRequest(http.MethodPost, permissionsPath, strings.NewReader(c.body))
		req.Header.Set("Content-Type", c.typ)
		w := httptest.NewRecorder()
		got, err := readChoice(w, req)
		if err != nil {
			choiceError(w, req, err)
		}
		if (err == nil) != (c.status == 0) || err != nil && w.Code != c.status {
			t.Errorf("%s: %v answered %d, want %d", name, err, w.Code, c.status)
		}
		if err == nil && (got.Version != "v1" || got.Mode != "custom" || !slices.Equal(got.Actions, []string{read, start})) {
			t.Errorf("%s: decoded %+v", name, got)
		}
	}
}

func TestViewResolveRefusesWhatTheViewDoesNotOffer(t *testing.T) {
	v := View{Version: "v1", Options: []Option{{Action: Action{Key: read}, Allowed: true}, {Action: Action{Key: start}, Allowed: true}, {Action: Action{Key: deploy}}}}
	for name, c := range map[string]struct {
		choice Choice
		want   []string
		err    error
	}{
		"stale version":        {Choice{"v0", "all", nil}, nil, stale},
		"all with a list":      {Choice{"v1", "all", []string{read}}, nil, invalid},
		"revoke with a list":   {Choice{"v1", "revoke", []string{read}}, nil, invalid},
		"unknown mode":         {Choice{"v1", "everything", nil}, nil, invalid},
		"action not allowed":   {Choice{"v1", "custom", []string{read, deploy}}, nil, invalid},
		"action not offered":   {Choice{"v1", "custom", []string{"builds:delete"}}, nil, invalid},
		"all allowed actions":  {Choice{"v1", "all", nil}, []string{read, start}, nil},
		"one allowed action":   {Choice{"v1", "custom", []string{start}}, []string{start}, nil},
		"revoke":               {Choice{"v1", "revoke", nil}, []string{}, nil},
		"custom with no picks": {Choice{"v1", "custom", nil}, []string{}, nil},
	} {
		if got, err := v.resolve(c.choice); err != c.err || !slices.Equal(got, c.want) || (got == nil) != (c.err != nil) {
			t.Errorf("%s: resolve = %v, %v; want %v, %v", name, got, err, c.want, c.err)
		}
	}
}

func TestInitAndMountRefuseAnIncompleteSetup(t *testing.T) {
	g := setup(t)
	fresh := func(actions ...Action) *Plugin {
		return &Plugin{DB: g.p.DB, Host: g.p.Host, Directory: g.dir, Actions: actions}
	}
	missing := "permissions: missing manager, DB, directory, UI host or actions"
	for name, c := range map[string]struct {
		p    *Plugin
		mgr  *auth.AuthManager
		want string
	}{
		"no manager":      {fresh(Action{read, "Read"}), nil, missing},
		"no actions":      {fresh(), g.p.manager, missing},
		"no directory":    {&Plugin{DB: g.p.DB, Host: g.p.Host, Actions: g.p.Actions}, g.p.manager, missing},
		"repeated action": {fresh(Action{read, "Read"}, Action{read, "Read again"}), g.p.manager, `invalid or repeated action "builds:read"`},
		"malformed key":   {fresh(Action{"Builds.Read", "Read"}), g.p.manager, `invalid or repeated action "Builds.Read"`},
		"no label":        {fresh(Action{start, ""}), g.p.manager, `invalid or repeated action "builds:start"`},
	} {
		if err := c.p.Init(c.mgr); err == nil || err.Error() != c.want || c.p.manager != nil {
			t.Errorf("%s: Init = %v with manager %v, want %q", name, err, c.p.manager, c.want)
		}
	}
	fw, cfg := framework.NewApp(framework.WithDB(g.p.DB)), &admin.Config{DB: g.p.DB}
	generated := "permissions: generated integration requires an app, auth manager, admin database and fresh plugin"
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"no app":            {fresh(Action{read, "Read"}).MountGenerated(nil, g.p.manager, cfg), generated},
		"no admin DB":       {fresh(Action{read, "Read"}).MountGenerated(fw, g.p.manager, &admin.Config{}), generated},
		"used plugin":       {g.p.MountGenerated(fw, g.p.manager, cfg), generated},
		"already with auth": {fresh(Action{read, "Read"}).MountGenerated(fw, g.p.manager, cfg), "permissions: already registered with auth, use ConfigureAdmin"},
		"no UI host":        {(&Plugin{Directory: g.dir, Actions: g.p.Actions}).MountGenerated(fw, auth.New(auth.AuthConfig{DevMode: true}), cfg), "permissions: mount the UI host first"},
	} {
		if c.err == nil || c.err.Error() != c.want {
			t.Errorf("%s: MountGenerated = %v, want %q", name, c.err, c.want)
		}
	}
	if adminPrefix(&admin.Config{}) != "/admin" || adminPrefix(&admin.Config{PathPrefix: "/ops/"}) != "/ops" {
		t.Error("admin prefix is not defaulted and trimmed")
	}
}

type countingDirectory struct {
	Directory
	lookups *int
}

func (d countingDirectory) ActiveAgent(ctx context.Context, tx *sql.Tx, company, id string) (Agent, error) {
	*d.lookups++
	return d.Directory.ActiveAgent(ctx, tx, company, id)
}

func TestAgentRoutesRefuseMalformedIDsAndOtherCallers(t *testing.T) {
	g, lookups := setup(t), 0
	g.p.Directory = countingDirectory{g.dir, &lookups}
	g.owner.request(t, "/auth/agents/bad.id/permissions", nil, true, 404)
	g.owner.request(t, "/auth/agents/"+strings.Repeat("a", 129)+"/activity", nil, true, 404)
	if lookups != 0 {
		t.Fatalf("a malformed agent id reached the directory %d times", lookups)
	}
	(&browser{h: g.owner.h}).request(t, permissionsPath, nil, true, 401)
	r, _ := newRequest(t, permissionsPath, nil)
	r.AddCookie(g.owner.session)
	r.Header.Set("Authorization", "Bearer anything")
	w := httptest.NewRecorder()
	g.owner.h.ServeHTTP(w, r)
	if w.Code != 401 || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.Len() != 0 {
		t.Fatalf("session with an Authorization header: %d %q %q", w.Code, w.Header().Get("Cache-Control"), w.Body)
	}
	g.owner.view(t, permissionsPath)
	g.owner.request(t, permissionsPath, Choice{"stale", "all", nil}, true, 409)
	g.check(t, read, false)
}
