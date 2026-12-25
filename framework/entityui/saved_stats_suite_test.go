package entityui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

type memSavedViews struct {
	mu    sync.Mutex
	next  int
	views map[string]memSavedView
}

type memSavedView struct {
	owner string
	v     SavedView
}

func newMemSavedViews() *memSavedViews { return &memSavedViews{views: map[string]memSavedView{}} }

func ownerOf(ctx context.Context) (string, error) {
	u, ok := handler.GetUser(ctx)
	if !ok || u == nil {
		return "", errors.New("no user")
	}
	id, ok := u.(interface{ GetID() string })
	if !ok {
		return "", errors.New("no user id")
	}
	return id.GetID(), nil
}

func (m *memSavedViews) List(ctx context.Context, entityName string) ([]SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SavedView
	for _, mv := range m.views {
		if mv.owner == owner && mv.v.Entity == entityName {
			out = append(out, mv.v)
		}
	}
	slices.SortFunc(out, func(a, b SavedView) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *memSavedViews) Get(ctx context.Context, entityName, id string) (SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return SavedView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.views[id]
	if !ok || mv.owner != owner || mv.v.Entity != entityName {
		return SavedView{}, ErrSavedViewNotFound
	}
	return mv.v, nil
}

func (m *memSavedViews) Create(ctx context.Context, v SavedView) (SavedView, error) {
	owner, err := ownerOf(ctx)
	if err != nil {
		return SavedView{}, err
	}
	if strings.TrimSpace(v.Name) == "" {
		return SavedView{}, ErrSavedViewBlank
	}
	if len(v.Name) > SavedViewNameMax || len(v.Filter) > SavedViewFilterMax || len(v.Columns) > SavedViewColumnsMax {
		return SavedView{}, ErrSavedViewTooLong
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, mv := range m.views {
		if mv.owner != owner || mv.v.Entity != v.Entity {
			continue
		}
		if mv.v.Name == v.Name {
			return SavedView{}, ErrSavedViewExists
		}
		n++
	}
	if n >= SavedViewCap {
		return SavedView{}, ErrSavedViewCap
	}
	m.next++
	v.ID = fmt.Sprintf("sv-%d", m.next)
	m.views[v.ID] = memSavedView{owner: owner, v: v}
	return v, nil
}

func (m *memSavedViews) Delete(ctx context.Context, entityName, id string) error {
	owner, err := ownerOf(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.views[id]
	if !ok || mv.owner != owner || mv.v.Entity != entityName {
		return ErrSavedViewNotFound
	}
	delete(m.views, id)
	return nil
}

func (m *memSavedViews) put(owner string, v SavedView) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	if v.ID == "" {
		v.ID = fmt.Sprintf("sv-%d", m.next)
	}
	m.views[v.ID] = memSavedView{owner: owner, v: v}
}

func savedUI(t *testing.T) (*testUI, *memSavedViews) {
	t.Helper()
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	store := newMemSavedViews()
	installOwnerExtractor(t)
	x.ui = x.ui.WithSavedViews(store)
	return x, store
}

func mustCreateView(t *testing.T, x *testUI, store *memSavedViews, user string, v SavedView) SavedView {
	t.Helper()
	saved, err := store.Create(asUser(x.ctx("/orders", ""), user), v)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func savedViewsMux(x *testUI) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("POST /api/orders/_views", x.ui.SavedViewsHandler("orders"))
	mux.Handle("POST /api/orders/_views/_delete", x.ui.SavedViewsHandler("orders"))
	return mux
}

func postSavedViews(t *testing.T, x *testUI, user, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return sendSavedViews(t, x, user, path, "application/x-www-form-urlencoded", form.Encode(), nil)
}

func sendSavedViews(t *testing.T, x *testUI, user, path, ctype, body string, mutate func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", ctype)
	r = withUserRequest(r, user)
	if mutate != nil {
		r = mutate(r)
	}
	w := httptest.NewRecorder()
	savedViewsMux(x).ServeHTTP(w, r)
	return w
}

func TestSavedViewOpensAndNarrows(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if strings.Contains(html, "zeta") || !strings.Contains(html, "alpha") {
		t.Errorf("saved view did not narrow properly:\n%s", html)
	}
	if !regexp.MustCompile(`<a[^>]*aria-current="page"[^>]*>Open only`).MatchString(html) || !strings.Contains(html, `status = &quot;open&quot;`) {
		t.Errorf("saved view tab/chips missing:\n%s", html)
	}
	if !strings.Contains(html, `action="/api/orders/_views/_delete?id=`+saved.ID+`"`) || strings.Contains(html, `action="/api/orders/_views"`) {
		t.Errorf("unexpected save/delete forms:\n%s", html)
	}
	delForm := regexp.MustCompile(`<form[^>]*_views/_delete[^>]*>`).FindString(html)
	if strings.Contains(delForm, "data-cui-rpc-success-toast") || !strings.Contains(delForm, `data-cui-rpc-navigate="/orders"`) {
		t.Errorf("bad delete form attributes: %s", delForm)
	}
	html = listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=name+%3D+%22alpha%22", "u1"))
	if !strings.Contains(html, `action="/api/orders/_views"`) {
		t.Errorf("changed saved view does not offer save form:\n%s", html)
	}
}

func TestSavedViewColumnsApply(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Two cols", Columns: []string{"status", "name"}})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if colOrder(html, "Status", "Name") < 0 || colOrder(html, "Amount") >= 0 {
		t.Errorf("saved view columns did not apply:\n%s", html)
	}
}

func TestSavedViewExplicitParamsWin(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=status+%3D+%22paid%22", "u1"))
	if strings.Contains(html, "alpha") || !strings.Contains(html, "zeta") {
		t.Errorf("explicit filter did not win over saved one:\n%s", html)
	}
}

func checkHrefFilterParam(t *testing.T, html string, re *regexp.Regexp, savedID string, requireEmpty bool) {
	t.Helper()
	links := re.FindAllStringSubmatch(html, -1)
	if len(links) == 0 {
		t.Fatalf("no links matched %s in:\n%s", re, html)
	}
	for _, l := range links {
		q, err := url.ParseQuery(strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(l[1], "&amp;", "&"), "/orders"), "?"))
		if err != nil {
			t.Fatal(err)
		}
		if q.Get("saved") != savedID {
			continue
		}
		if !q.Has("filter") || (requireEmpty && q.Get("filter") != "") {
			t.Errorf("link %s dropped cleared filter", l[1])
		}
	}
}

func TestSavedViewClearedFilterStays(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Open only", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=", "u1"))
	if !strings.Contains(html, "zeta") {
		t.Fatalf("cleared filter still narrows:\n%s", html)
	}
	checkHrefFilterParam(t, html, regexp.MustCompile(`href="(/orders\?[^"]*sort=[^"]*)"`), saved.ID, true)
	html = listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID+"&filter=status+%3D+%22paid%22", "u1"))
	checkHrefFilterParam(t, html, regexp.MustCompile(`<a aria-label="Remove[^>]*href="(/orders[^"]*)"`), saved.ID, false)
}

func assertStaleViewCallout(t *testing.T, html string) {
	t.Helper()
	if !strings.Contains(html, "This view no longer applies") {
		t.Errorf("expected stale view callout:\n%s", html)
	}
	if !strings.Contains(html, "alpha") || !strings.Contains(html, "zeta") {
		t.Errorf("stale view altered rows:\n%s", html)
	}
}

func TestSavedViewUnknownIDShowsCallout(t *testing.T) {
	x, _ := savedUI(t)
	assertStaleViewCallout(t, listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=nope", "u1")))
}

func TestSavedViewStaleFilterShowsCallout(t *testing.T) {
	x, store := savedUI(t)
	store.put("u1", SavedView{Entity: "orders", Name: "Stale", Filter: "nosuchfield = 1"})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	assertStaleViewCallout(t, html)
	if strings.Contains(html, `aria-current="true"`) {
		t.Errorf("stale view marked current:\n%s", html)
	}
}

func TestSavedViewBadColumnShowsCallout(t *testing.T) {
	x, store := savedUI(t)
	store.put("u1", SavedView{Entity: "orders", Name: "Bad cols", Columns: []string{"name", "nosuchfield"}})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	if !strings.Contains(html, "This view no longer applies") || colOrder(html, "Name", "Status", "Amount") < 0 {
		t.Errorf("stale columns did not fall back with callout:\n%s", html)
	}
}

func TestSavedViewColumnsStayInOfferedSet(t *testing.T) {
	x, store := savedUI(t)
	wide := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Wide", Columns: []string{"status", "memo", "name"}})
	html := listHTML(t, x.ui.List("orders").Columns("name", "status").SavedViews(), x.userCtx("/orders", "?saved="+wide.ID, "u1"))
	if colOrder(html, "Memo") >= 0 || colOrder(html, "Status", "Name") < 0 || strings.Contains(html, "This view no longer applies") {
		t.Errorf("wide saved view did not narrow cleanly:\n%s", html)
	}
	memoOnly := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Memo only", Columns: []string{"memo"}})
	html = listHTML(t, x.ui.List("orders").Columns("name", "status").SavedViews(), x.userCtx("/orders", "?saved="+memoOnly.ID, "u1"))
	if colOrder(html, "Name", "Status") < 0 || colOrder(html, "Memo") >= 0 {
		t.Errorf("unoffered-only view did not preserve list columns:\n%s", html)
	}
}

func TestSavedViewsNoopWithoutStore(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}),
	)
	installOwnerExtractor(t)
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=any", "u1"))
	if strings.Contains(html, "Save view") || strings.Contains(html, "This view no longer applies") {
		t.Errorf("saved views acted without a store:\n%s", html)
	}
}

func TestSaveViewStoresAndRedirects(t *testing.T) {
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{
		"name": {"Open only"}, "filter": {`status = "open"`}, "cols": {"name,status"}, "back": {"/orders"}, "key": {""},
	})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/orders?saved=") {
		t.Fatalf("save = %d %q (%s)", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	views, err := store.List(asUser(context.Background(), "u1"), "orders")
	if err != nil || len(views) != 1 || views[0].Filter != `status = "open"` || strings.Join(views[0].Columns, ",") != "name,status" {
		t.Fatalf("stored views = %+v (%v)", views, err)
	}
	loc := w.Header().Get("Location")
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?"+strings.TrimPrefix(loc, "/orders?"), "u1"))
	if strings.Contains(html, "zeta") || !regexp.MustCompile(`<a[^>]*aria-current="page"[^>]*>Open only`).MatchString(html) {
		t.Errorf("redirect did not open saved view:\n%s", html)
	}
}

func TestSavedViewLongRedirectFallsBack(t *testing.T) {
	x, store := savedUI(t)
	ctx := asUser(context.Background(), "u1")
	back := "/orders?q=" + strings.Repeat("x", 2048-len("/orders?q="))
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{"name": {"Long return"}, "back": {back}})
	views, err := store.List(ctx, "orders")
	if err != nil || len(views) != 1 || w.Code != http.StatusSeeOther || w.Header().Get("Location") != back {
		t.Fatalf("long save = %d loc=%q views=%+v err=%v", w.Code, w.Header().Get("Location"), views, err)
	}
	back = "/orders?q=" + strings.Repeat(":", 800)
	w = postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+views[0].ID, url.Values{"back": {back}})
	if _, err := store.Get(ctx, "orders", views[0].ID); !errors.Is(err, ErrSavedViewNotFound) {
		t.Fatalf("deleted view lookup = %v, want not found", err)
	}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != back {
		t.Errorf("long delete = %d loc=%q, want 303 to back", w.Code, w.Header().Get("Location"))
	}
}

func assertSaveViewRefused(t *testing.T, x *testUI, store *memSavedViews, form url.Values, desc string) {
	t.Helper()
	if w := postSavedViews(t, x, "u1", "/api/orders/_views", form); w.Code != http.StatusBadRequest {
		t.Fatalf("%s answered %d, want 400", desc, w.Code)
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Errorf("%s was stored: %+v", desc, views)
	}
}

func TestSaveViewRefusesInvalidFilter(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Bad"}, "filter": {"status ="}, "back": {"/orders"}}, "invalid filter")
}

func TestSaveViewRefusesInvalidColumns(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Bad cols"}, "cols": {"name,nosuchfield"}, "back": {"/orders"}}, "invalid columns")
}

func TestSaveViewMapsStoreRefusals(t *testing.T) {
	x, _ := savedUI(t)
	base := url.Values{"name": {"Mine"}, "filter": {`status = "open"`}, "back": {"/orders"}}
	for _, tc := range []struct {
		name string
		form url.Values
		want int
	}{
		{"blank", url.Values{"name": {"  "}, "back": {"/orders"}}, http.StatusBadRequest},
		{"first", base, http.StatusSeeOther},
		{"dupe", base, http.StatusConflict},
		{"long", url.Values{"name": {strings.Repeat("x", SavedViewNameMax+1)}, "back": {"/orders"}}, http.StatusBadRequest},
	} {
		if w := postSavedViews(t, x, "u1", "/api/orders/_views", tc.form); w.Code != tc.want {
			t.Errorf("%s answered %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestDeleteViewRemovesAndRedirects(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Mine", Filter: `status = "open"`})
	w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders?saved=" + saved.ID}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/orders" {
		t.Fatalf("delete = %d loc=%q (%s)", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if _, err := store.Get(asUser(context.Background(), "u1"), "orders", saved.ID); !errors.Is(err, ErrSavedViewNotFound) {
		t.Errorf("view survived delete: %v", err)
	}
	if w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", w.Code)
	}
}

func TestSavedViewJSONAnswer(t *testing.T) {
	x, store := savedUI(t)
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", "application/json", `{"name":"Open only","filter":"status = \"open\""}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"sv-`) {
		t.Fatalf("JSON save = %d %s", w.Code, w.Body.String())
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 1 {
		t.Errorf("JSON save did not store: %+v", views)
	}
}

func TestSaveViewBodyCapped(t *testing.T) {
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{
		"name": {"Mine"}, "filter": {`status = "open"`}, "back": {"/orders?x=" + strings.Repeat("a", 64<<10)},
	})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", w.Code)
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Errorf("oversized body saved: %+v", views)
	}
}

func checkSavedViewCreateRedirect(t *testing.T, back string, wantFn func(string) string) {
	t.Helper()
	x, store := savedUI(t)
	w := postSavedViews(t, x, "u1", "/api/orders/_views", url.Values{"name": {"Open only"}, "filter": {`status = "open"`}, "back": {back}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save = %d (%s), want 303", w.Code, w.Body.String())
	}
	views, err := store.List(asUser(context.Background(), "u1"), "orders")
	if err != nil || len(views) != 1 {
		t.Fatalf("views = %+v (%v)", views, err)
	}
	if got, want := w.Header().Get("Location"), wantFn(views[0].ID); got != want {
		t.Errorf("save Location = %q, want %q", got, want)
	}
}

func checkSavedViewDeleteRedirect(t *testing.T, backFn func(string) string, want string) {
	t.Helper()
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Mine", Filter: `status = "open"`})
	w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {backFn(saved.ID)}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Errorf("delete = %d loc=%q, want 303 %q", w.Code, w.Header().Get("Location"), want)
	}
}

func TestSavedViewRedirectKeepsQueryBeforeFragment(t *testing.T) {
	for _, tc := range []struct {
		name, back string
		want       func(string) string
	}{
		{"fragment only", "/orders#list", func(id string) string { return "/orders?saved=" + id + "#list" }},
		{"query and fragment", "/orders?sort=name#list", func(id string) string { return "/orders?saved=" + id + "&sort=name#list" }},
		{"question mark inside fragment", "/orders#list?sort=name", func(id string) string { return "/orders?saved=" + id + "#list?sort=name" }},
	} {
		t.Run("create/"+tc.name, func(t *testing.T) { checkSavedViewCreateRedirect(t, tc.back, tc.want) })
	}
	for _, tc := range []struct {
		name string
		back func(string) string
		want string
	}{
		{"saved param and fragment", func(id string) string { return "/orders?saved=" + id + "#list" }, "/orders#list"},
		{"saved param, sort and fragment", func(id string) string { return "/orders?saved=" + id + "&sort=name#list" }, "/orders?sort=name#list"},
	} {
		t.Run("delete/"+tc.name, func(t *testing.T) { checkSavedViewDeleteRedirect(t, tc.back, tc.want) })
	}
}

// --- Saved Views Security ---

func TestSavedViewForeignIDDoesNotApply(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "u1 secret open", Filter: `status = "open"`})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved="+saved.ID, "u2"))
	if !strings.Contains(html, "This view no longer applies") || !strings.Contains(html, "zeta") || strings.Contains(html, "u1 secret open") {
		t.Errorf("SECURITY: foreign saved id leaked or applied:\n%s", html)
	}
}

func TestSavedViewDeleteForeignRefused(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "u1 mine", Filter: `status = "open"`})
	if w := postSavedViews(t, x, "u2", "/api/orders/_views/_delete?id="+saved.ID, url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: u2 deleting u1 view = %d, want 404", w.Code)
	}
	if _, err := store.Get(asUser(context.Background(), "u1"), "orders", saved.ID); err != nil {
		t.Errorf("SECURITY: u2 refused delete removed u1 view: %v", err)
	}
}

func TestSavedViewHiddenFieldRefusedAtSaveAndGoneAtOpen(t *testing.T) {
	x, store := savedUI(t)
	assertSaveViewRefused(t, x, store, url.Values{"name": {"Nope"}, "filter": {"nosuchfield = 1"}, "back": {"/orders"}}, "unknown field filter")
	store.put("u1", SavedView{Entity: "orders", Name: "Old", Filter: "nosuchfield = 1"})
	html := listHTML(t, x.ui.List("orders").SavedViews(), x.userCtx("/orders", "?saved=sv-1", "u1"))
	if !strings.Contains(html, "This view no longer applies") || !strings.Contains(html, "zeta") {
		t.Errorf("store-side stale filter did not fail closed:\n%s", html)
	}
}

func TestSavedViewAnonymousCallerNoViews(t *testing.T) {
	x, _ := savedUI(t)
	if html := listHTML(t, x.ui.List("orders").SavedViews(), x.ctx("/orders", "")); strings.Contains(html, "Save view") {
		t.Errorf("anonymous caller drew save form:\n%s", html)
	}
}

func TestSavedViewsNeedTheReadGate(t *testing.T) {
	cfg := ordersConfig()
	cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": ordersRows()},
		withAPI(map[string]string{"orders": "/api/orders"}))
	store := newMemSavedViews()
	installOwnerExtractor(t)
	x.ui = x.ui.WithSavedViews(store)
	policy := access.NewRolePolicy()
	policy.Register("orders:read")
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", "application/x-www-form-urlencoded",
		url.Values{"name": {"Peek"}, "filter": {`status = "open"`}, "back": {"/orders"}}.Encode(),
		func(r *http.Request) *http.Request {
			return r.WithContext(access.WithRoles(access.WithPolicy(r.Context(), policy), []string{"clerk"}))
		})
	if w.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: caller without orders:read saved a view: %d %s", w.Code, w.Body.String())
	}
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Fatalf("SECURITY: store holds %v", views)
	}
}

func assertCrossSiteRefused(t *testing.T, x *testUI, ctype, body string) {
	t.Helper()
	w := sendSavedViews(t, x, "u1", "/api/orders/_views", ctype, body, func(r *http.Request) *http.Request {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		return r
	})
	want := `{"code":403,"error":"forbidden","reason":"forbidden","success":false}`
	if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("cross-site %s = %d %s, want 403 %s", ctype, w.Code, w.Body.String(), want)
	}
}

func TestSavedViewsCrossSiteRefused(t *testing.T) {
	x, _ := savedUI(t)
	assertCrossSiteRefused(t, x, "application/x-www-form-urlencoded",
		url.Values{"name": {"Evil"}, "filter": {`status = "open"`}, "back": {"/orders"}}.Encode())
}

func TestSavedViewsCrossSiteJSONRefused(t *testing.T) {
	x, store := savedUI(t)
	assertCrossSiteRefused(t, x, "application/json", `{"name":"Evil","filter":"status = \"open\"","back":"/orders"}`)
	if views, _ := store.List(asUser(context.Background(), "u1"), "orders"); len(views) != 0 {
		t.Fatalf("cross-site JSON save stored %v", views)
	}
}

func TestSavedViewOffersNoExportOrEveryMatch(t *testing.T) {
	x, store := savedUI(t)
	saved := mustCreateView(t, x, store, "u1", SavedView{Entity: "orders", Name: "Any amount", Filter: "amount > 0"})
	list := func() *ListBuilder { return x.ui.List("orders").SavedViews().Bulk().PageSize(1) }
	plain := listHTML(t, list(), x.userCtx("/orders", "", "u1"))
	if !strings.Contains(plain, "_export.csv") || !strings.Contains(plain, `value="every"`) {
		t.Fatalf("plain list missing export or every-match:\n%s", plain)
	}
	open := listHTML(t, list(), x.userCtx("/orders", "?saved="+saved.ID, "u1"))
	if strings.Contains(open, "_export.csv") || strings.Contains(open, `value="every"`) {
		t.Errorf("SECURITY: open saved view drew export or every-match:\n%s", open)
	}
}

func gatedSavedViewWorld(t *testing.T) (*testUI, *memSavedViews, *access.RolePolicy) {
	t.Helper()
	installOwnerExtractor(t)
	posts := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Access: entity.AccessControl{Read: "posts:read"}},
	}.WithTimestamps(false)
	users := entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "name", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "users:read"}},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "posts": posts},
		map[string][]map[string]any{
			"users": {{"id": "usr-a", "name": "Alice"}, {"id": "usr-z", "name": "Zed"}},
			"posts": {{"id": "p1", "title": "FirstPost", "author_id": "usr-a"}, {"id": "p2", "title": "SecondPost", "author_id": "usr-z"}},
		},
		withAPI(map[string]string{"posts": "/api/posts", "users": "/api/users"}),
	)
	store := newMemSavedViews()
	x.ui = x.ui.WithSavedViews(store)
	policy := access.NewRolePolicy()
	policy.Register("posts:read", "users:read")
	if err := policy.Grant("posts_only", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("both", "posts:read", "users:read"); err != nil {
		t.Fatal(err)
	}
	return x, store, policy
}

func TestSavedViewsRefuseGatedRelation(t *testing.T) {
	x, store, policy := gatedSavedViewWorld(t)
	roleCtx := func(path, q, role string) context.Context {
		return access.WithRoles(access.WithPolicy(x.userCtx(path, q, "u1"), policy), []string{role})
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/posts/_views", x.ui.SavedViewsHandler("posts"))
	req := httptest.NewRequest(http.MethodPost, "/api/posts/_views", strings.NewReader(`{"name":"Probe","filter":"author_id < \"usr-m\""}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(roleCtx("/api/posts/_views", "", "posts_only"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("createSavedView accepted refused-relation filter: %d %s", rec.Code, rec.Body.String())
	}
	saved, err := store.Create(roleCtx("/posts", "", "both"), SavedView{Entity: "posts", Name: "ProbeTab", Filter: `author_id < "usr-m"`})
	if err != nil {
		t.Fatal(err)
	}
	openHTML := listHTML(t, x.ui.List("posts").SavedViews(), roleCtx("/posts", "?saved="+saved.ID, "posts_only"))
	if !strings.Contains(openHTML, "This view no longer applies") || !strings.Contains(openHTML, "SecondPost") {
		t.Errorf("openSaved did not refuse gated relation:\n%s", openHTML)
	}
	tabsHTML := listHTML(t, x.ui.List("posts").SavedViews().TabCounts(), roleCtx("/posts", "", "posts_only"))
	if badges := tabBadges(tabsHTML); badges["ProbeTab"] != "" {
		t.Errorf("viewTabs leaked tab count %q for refused relation", badges["ProbeTab"])
	}
	okHTML := listHTML(t, x.ui.List("posts").SavedViews().TabCounts(), roleCtx("/posts", "?saved="+saved.ID, "both"))
	if badges := tabBadges(okHTML); badges["ProbeTab"] != "1" || !strings.Contains(okHTML, "FirstPost") || strings.Contains(okHTML, "SecondPost") {
		t.Errorf("allowed reader lost saved-view tab/filter: badges=%v", badges)
	}
}

type pgTextViews struct{ *memSavedViews }

var errPG22021 = errors.New("pq: invalid byte sequence for encoding \"UTF8\" (22021)")

func unstorable(s string) bool { return !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 }

func (p pgTextViews) Create(ctx context.Context, v SavedView) (SavedView, error) {
	if unstorable(v.Name) || unstorable(v.Filter) {
		return SavedView{}, errPG22021
	}
	return p.memSavedViews.Create(ctx, v)
}

func (p pgTextViews) Delete(ctx context.Context, entity, id string) error {
	if unstorable(id) {
		return errPG22021
	}
	return p.memSavedViews.Delete(ctx, entity, id)
}

func TestSavedViewUnstorableTextIs400(t *testing.T) {
	x, store := savedUI(t)
	x.ui = x.ui.WithSavedViews(pgTextViews{store})
	for _, form := range []url.Values{
		{"name": {"a\x00b"}, "back": {"/orders"}},
		{"name": {"bad \xff"}, "back": {"/orders"}},
		{"name": {"ok"}, "filter": {"status = \"a\x00b\""}, "back": {"/orders"}},
	} {
		if w := postSavedViews(t, x, "u1", "/api/orders/_views", form); w.Code != http.StatusBadRequest {
			t.Errorf("save %q = %d, want 400", form.Encode(), w.Code)
		}
	}
	if w := postSavedViews(t, x, "u1", "/api/orders/_views/_delete?id=a%00b", url.Values{"back": {"/orders"}}); w.Code != http.StatusNotFound {
		t.Errorf("delete unstorable id = %d, want 404", w.Code)
	}
}

// --- Stats, Charts & LastUpdated ---

func seedInvoiceRows(t *testing.T, x *testUI, prefix string, n int, amount string) {
	t.Helper()
	stmt := fmt.Sprintf(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < %d)
		INSERT INTO invoices (id, number, amount, status) SELECT ? || x, ? || x, ?, 'open' FROM c`, n)
	if _, err := x.db.Exec(stmt, prefix, prefix, amount); err != nil {
		t.Fatal(err)
	}
}

func TestStatSumIsWholeAndExact(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "g", 100005, "0.10")
	ctx := x.userCtx("/dash", "", "u1")
	for _, tc := range [][5]string{
		{"sum", "amount", "", "money", "$10,120.50"},
		{"sum", "amount", `status = "draft"`, "", "120"},
		{"sum", "amount", `status = "draft"`, "money", "$120.00"},
		{"count", "", "", "", "100,006"},
	} {
		if got := x.ui.StatValue(ctx, "invoices", tc[0], tc[1], tc[2], tc[3]); got != tc[4] {
			t.Fatalf("StatValue(%v) = %q, want %q", tc[:4], got, tc[4])
		}
	}
}

func TestStatUnknownAggIsRefused(t *testing.T) {
	x := newInvoiceUI(t)
	ctx := x.userCtx("/dash", "", "u1")
	for _, agg := range []string{"SUM", "avg", " sum"} {
		if got := x.ui.StatValue(ctx, "invoices", agg, "amount", "", ""); got != "—" {
			t.Errorf("agg %q = %q, want —", agg, got)
		}
	}
	if got := x.ui.StatValue(ctx, "invoices", "", "", "", ""); got != "1" {
		t.Errorf("empty agg = %q, want 1", got)
	}
	if got := x.ui.StatValue(ctx, "invoices", "sum", "memo", "", ""); got != "—" {
		t.Errorf("sum of text = %q, want —", got)
	}
}

func TestCheckStatRefusesWhatCannotCompute(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(slices.Clone(inv.Fields), schema.Field{Name: "cost", Type: schema.Decimal, NoQuery: true})
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows())
	for _, ok := range [][5]string{
		{"invoices", "", "", "", ""},
		{"invoices", "count", "", `status = "draft"`, ""},
		{"invoices", "sum", "amount", `status = "draft"`, "money"},
		{"invoices", "count", "", `status in ["open", "paid"]`, ""},
		{"invoices", "count", "", `status != "draft"`, ""},
		{"invoices", "count", "", `status contains "ai"`, ""},
	} {
		if err := x.ui.CheckStat(ok[0], ok[1], ok[2], ok[3], ok[4]); err != nil {
			t.Errorf("CheckStat%q: %v", ok, err)
		}
	}
	for name, bad := range map[string][5]string{
		"unknown entity":     {"ghosts", "count", "", "", ""},
		"unknown agg":        {"invoices", "avg", "amount", "", ""},
		"sum with no field":  {"invoices", "sum", "", "", ""},
		"sum of text":        {"invoices", "sum", "memo", "", ""},
		"sum of no field":    {"invoices", "sum", "nope", "", ""},
		"sum of no-query":    {"invoices", "sum", "cost", "", ""},
		"count with a field": {"invoices", "count", "amount", "", ""},
		"bad filter":         {"invoices", "count", "", `nope = 1`, ""},
		"enum value":         {"invoices", "count", "", `status = "closed"`, ""},
		"enum not-equal":     {"invoices", "count", "", `status != "closed"`, ""},
		"enum in list":       {"invoices", "count", "", `status in ["open", "closed"]`, ""},
		"enum in a group":    {"invoices", "count", "", `memo = "x" or status = "closed"`, ""},
		"unknown format":     {"invoices", "sum", "amount", "", "euros"},
		"money on a count":   {"invoices", "count", "", "", "money"},
	} {
		if err := x.ui.CheckStat(bad[0], bad[1], bad[2], bad[3], bad[4]); err == nil {
			t.Errorf("%s: CheckStat%q passed", name, bad)
		}
	}
}

func TestCheckChartRefusesWhatCannotGroup(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(slices.Clone(inv.Fields),
		schema.Field{Name: "secret", Type: schema.String, Hidden: true},
		schema.Field{Name: "meta", Type: schema.JSON},
	)
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows())
	ctx := x.userCtx("/dash", "", "u1")
	for _, ok := range []string{"status", "number", "issued_on", "customer_id"} {
		if err := x.ui.CheckChart("invoices", ok); err != nil {
			t.Errorf("CheckChart(invoices, %q): %v", ok, err)
		}
	}
	for name, bad := range map[string][2]string{
		"unknown entity": {"ghosts", "status"},
		"no group_by":    {"invoices", ""},
		"unknown field":  {"invoices", "nope"},
		"hidden field":   {"invoices", "secret"},
		"no-query field": {"invoices", "token"},
		"json field":     {"invoices", "meta"},
	} {
		if err := x.ui.CheckChart(bad[0], bad[1]); err == nil {
			t.Errorf("%s: CheckChart%q passed", name, bad)
		} else if name != "no-query field" {
			if bars := x.ui.GroupBars(ctx, bad[0], bad[1]); len(bars) != 0 {
				t.Errorf("%s: GroupBars drew %v", name, bars)
			}
		}
	}
}

func TestCountReportsWhatItCannotRead(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "c", 1233, "1.00")
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", ""); !ok || got != "1,234" {
		t.Fatalf("count = %q %v, want 1,234", got, ok)
	}
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", `status = "draft"`); !ok || got != "1" {
		t.Fatalf("draft count = %q %v, want 1", got, ok)
	}
	if got, ok := x.ui.Count(x.userCtx("/dash", "", "u1"), "invoices", `nope = 1`); ok {
		t.Fatalf("bad filter counted %q", got)
	}
	if got, ok := x.ui.Count(x.ctx("/dash", ""), "invoices", ""); ok {
		t.Fatalf("SECURITY: anonymous count = %q", got)
	}
}

func TestCountIntMatchesCount(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "n", 1233, "1.00")
	if n, ok := x.ui.CountInt(x.userCtx("/dash", "", "u1"), "invoices", ""); !ok || n != 1234 {
		t.Fatalf("count = %d %v, want 1234", n, ok)
	}
	if n, ok := x.ui.CountInt(x.userCtx("/dash", "", "u1"), "invoices", `nope = 1`); ok {
		t.Fatalf("bad filter counted %d", n)
	}
	if n, ok := x.ui.CountInt(x.ctx("/dash", ""), "invoices", ""); ok {
		t.Fatalf("SECURITY: anonymous count = %d", n)
	}
}

func TestStatSumPassesAfterListHooks(t *testing.T) {
	x := newInvoiceUI(t)
	seedInvoiceRows(t, x, "g", 3, "50.00")
	ch, err := x.host.Crud(mustEntity(t, x, "invoices"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			if r["id"] == "inv-1" {
				r["amount"] = "****"
			}
		}
		return nil
	})
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "amount", "", ""); got != "150" {
		t.Fatalf("SECURITY: sum under AfterList mask = %q, want 150", got)
	}
	if bars := x.ui.GroupBars(ctx, "invoices", "status"); len(bars) != 2 {
		t.Fatalf("groups under AfterList = %v, want 2", bars)
	}
	seedInvoiceRows(t, x, "h", statRowCap, "1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "amount", "", ""); got != "—" {
		t.Fatalf("masked sum past row cap = %q, want —", got)
	}
}

func TestStatGroupsOrderAndCap(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = slices.Clone(inv.Fields)
	for i := range inv.Fields {
		if inv.Fields[i].Name == "status" {
			inv.Fields[i].Values = []string{"open", "draft", "paid"}
		}
	}
	ents["invoices"] = inv
	x := newTestUI(t, ents, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices"}))
	if _, err := x.db.Exec(`INSERT INTO invoices (id, number, amount, status) VALUES ('p1', 'P-1', '1', 'paid'), ('o1', 'O-1', '1', 'open'), ('o2', 'O-2', '1', 'open')`); err != nil {
		t.Fatal(err)
	}
	ctx := x.userCtx("/dash", "", "u1")
	var got []string
	for _, b := range x.ui.GroupBars(ctx, "invoices", "status") {
		got = append(got, fmt.Sprintf("%s=%v", b.Label, b.Value))
	}
	if fmt.Sprint(got) != "[Open=2 Draft=1 Paid=1]" {
		t.Fatalf("bars = %v, want enum declared order", got)
	}
	seedInvoiceRows(t, x, "g", statGroupCap, "1")
	if bars := x.ui.GroupBars(ctx, "invoices", "number"); len(bars) != 0 {
		t.Fatalf("field with %d+ values drew %d bars", statGroupCap, len(bars))
	}
}

func TestCountUpTo(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": ordersRows()})
	ctx := x.ctx("/", "")
	if n, more, ok := x.ui.CountUpTo(ctx, "orders", "", 5); !ok || more || n != 2 {
		t.Errorf("CountUpTo(5) = %d, %v, %v", n, more, ok)
	}
	if n, more, ok := x.ui.CountUpTo(ctx, "orders", "", 1); !ok || !more || n != 1 {
		t.Errorf("CountUpTo(1) = %d, %v, %v", n, more, ok)
	}
	if _, _, ok := x.ui.CountUpTo(ctx, "nope", "", 5); ok {
		t.Errorf("unknown entity counted")
	}
}

func TestStatsRefuseNoQueryAndGatedRel(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "secret_cost", Type: schema.Decimal, NoQuery: true})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["secret_cost"] = "99.50"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "invoices", "sum", "secret_cost", "", ""); got != "—" {
		t.Errorf("StatValue(NoQuery) = %q, want —", got)
	}
	if len(x.ui.GroupBars(ctx, "invoices", "token")) != 0 || len(x.ui.GroupSlices(ctx, "invoices", "token")) != 0 {
		t.Errorf("GroupBars/Slices leaked NoQuery token")
	}
	y := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	anon := y.ctx("/dash", "")
	if len(y.ui.GroupBars(anon, "posts", "author_id")) != 0 {
		t.Errorf("GroupBars leaked refused relation")
	}
	if _, ok := y.ui.Count(anon, "posts", `author_id = "usr-7k2"`); ok {
		t.Errorf("Count allowed probing refused relation")
	}
	if _, _, ok := y.ui.CountUpTo(anon, "posts", `author_id = "usr-7k2"`, 5); ok {
		t.Errorf("CountUpTo allowed probing refused relation")
	}
	if bars := y.ui.GroupBars(y.userCtx("/dash", "", "u1"), "posts", "author_id"); len(bars) != 1 {
		t.Errorf("allowed reader lost GroupBars: %+v", bars)
	}
}

func ownedCustomersUI(t *testing.T) *testUI {
	t.Helper()
	installOwnerExtractor(t)
	customers := entity.EntityConfig{
		Fields: fields(schema.Field{Name: "name", Type: schema.String}, schema.Field{Name: "owner_id", Type: schema.String}),
		Scope:  &entity.ScopeConfig{OwnerField: "owner_id"},
	}.WithTimestamps(false)
	orders := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "customer_id", Type: schema.Relation, To: "customers"}),
		Relations: []entity.Relation{entity.BelongsTo("customer", "customers", "customer_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"customers": customers, "orders": orders},
		map[string][]map[string]any{
			"customers": {{"id": "cus-1", "name": "Acme_Ltd", "owner_id": "u1"}, {"id": "cus-2", "name": "Rival plc", "owner_id": "u2"}},
			"orders": {
				{"id": "o1", "customer_id": "cus-1"}, {"id": "o2", "customer_id": "cus-1"},
				{"id": "o3", "customer_id": "cus-2"}, {"id": "o4", "customer_id": nil},
			},
		},
	)
}

func barLabels(ctx context.Context, x *testUI, name, groupBy string) []string {
	var out []string
	for _, b := range x.ui.GroupBars(ctx, name, groupBy) {
		out = append(out, b.Label)
	}
	slices.Sort(out)
	return out
}

func TestRelationChartsShowTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ctx := x.userCtx("/dash", "", "u1")
	want := []string{"Acme_Ltd", "cus-2", "—"}
	if got := barLabels(ctx, x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q", got, want)
	}
	var slicesGot []string
	for _, s := range x.ui.GroupSlices(ctx, "orders", "customer_id") {
		slicesGot = append(slicesGot, s.Label)
	}
	if slices.Sort(slicesGot); !slices.Equal(slicesGot, want) {
		t.Errorf("slices = %q, want %q", slicesGot, want)
	}
	if line := string(x.ui.LineChart(ctx, "orders", "customer_id")); !strings.Contains(line, "Acme_Ltd") || strings.Contains(line, "Rival") {
		t.Errorf("line chart leaked or dropped title:\n%s", line)
	}
}

func TestRelationChartsKeepMaskedTitles(t *testing.T) {
	x := ownedCustomersUI(t)
	ch, err := x.host.Crud(mustEntity(t, x, "customers"))
	if err != nil {
		t.Fatal(err)
	}
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			r["name"] = "****"
		}
		return nil
	})
	want := []string{"****", "cus-2", "—"}
	if got := barLabels(x.userCtx("/dash", "", "u1"), x, "orders", "customer_id"); !slices.Equal(got, want) {
		t.Errorf("bars = %q, want %q", got, want)
	}
}

func TestChartLabelsReadLikeTheList(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"things": {
			Fields: fields(
				schema.Field{Name: "stage", Type: schema.Enum, Values: []string{"past_due"}},
				schema.Field{Name: "ok", Type: schema.Bool},
				schema.Field{Name: "day", Type: schema.Date},
				schema.Field{Name: "n", Type: schema.Int},
				schema.Field{Name: "price", Type: schema.Decimal},
			),
			Exposure: &entity.ExposureConfig{Public: true},
			Display:  &entity.DisplayConfig{Fields: map[string]entity.FieldDisplay{"price": {Input: "money"}}},
		}},
		map[string][]map[string]any{"things": {{"id": "t1", "stage": "past_due", "ok": true, "day": "2026-01-02", "n": -3, "price": "-5"}}})
	ctx := x.userCtx("/dash", "", "u1")
	list := listHTML(t, x.ui.List("things"), ctx)
	for field, want := range map[string]string{"stage": "Past due", "ok": "Yes", "day": "Jan 2, 2026", "n": "-3", "price": "-$5.00"} {
		if !strings.Contains(list, want) {
			t.Fatalf("list missing %s=%q:\n%s", field, want, list)
		}
		if got := barLabels(ctx, x, "things", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}

func newPGTestUI(t *testing.T, ents map[string]entity.EntityConfig, stmts []string) *testUI {
	t.Helper()
	db := pgtest.DB(t)
	reg := &testRegistry{ents: map[string]*entity.Entity{}}
	for name, cfg := range ents {
		cfg.Name = name
		e := entity.Define(name, cfg)
		e.SetDB(db)
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		reg.ents[name] = e
	}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	x := &testUI{tb: t, db: db, host: &testHost{reg: reg, db: db, cruds: map[string]*crud.CrudHandler{}, apis: map[string]string{}}}
	ui, err := New(x.host, Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	x.ui = ui
	return x
}

func TestChartLabelsOnPostgres(t *testing.T) {
	public := &entity.ExposureConfig{Public: true}
	x := newPGTestUI(t, map[string]entity.EntityConfig{
		"teams": entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public}.WithTimestamps(false),
		"tasks": entity.EntityConfig{Exposure: public, Fields: fields(
			schema.Field{Name: "team_id", Type: schema.Relation, To: "teams"},
			schema.Field{Name: "ok", Type: schema.Bool},
			schema.Field{Name: "day", Type: schema.Date},
			schema.Field{Name: "cost", Type: schema.Decimal},
		)}.WithTimestamps(false),
	}, []string{
		`INSERT INTO teams (id, name) VALUES ('t1', 'Core_team')`,
		`INSERT INTO tasks (id, team_id, ok, day, cost) VALUES ('k1', 't1', true, '2026-01-02', -1.5)`,
	})
	for field, want := range map[string]string{"team_id": "Core_team", "ok": "Yes", "day": "Jan 2, 2026", "cost": "-1.50"} {
		if got := barLabels(x.userCtx("/dash", "", "u1"), x, "tasks", field); !slices.Equal(got, []string{want}) {
			t.Errorf("bars by %s = %q, want %q", field, got, want)
		}
	}
}

func TestLastUpdatedStaysInScope(t *testing.T) {
	installOwnerExtractor(t)
	x := newTestUI(t, map[string]entity.EntityConfig{
		"notes": {
			Table:  "notes",
			Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "user_id", Type: schema.String, Hidden: true}},
			Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
		},
		"tags":   entity.EntityConfig{Table: "tags", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false),
		"drafts": {Table: "drafts", Fields: []schema.Field{{Name: "name", Type: schema.String}}},
	}, map[string][]map[string]any{
		"notes": {
			{"id": "n1", "title": "mine", "user_id": "u1", "updated_at": "2026-01-02 10:00:00"},
			{"id": "n2", "title": "older", "user_id": "u1", "updated_at": "2025-12-01 10:00:00"},
			{"id": "n3", "title": "theirs", "user_id": "u2", "updated_at": "2026-06-01 10:00:00"},
		},
		"tags": {{"id": "t1", "name": "a"}},
	})
	got, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "notes")
	if want := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC); !ok || !got.Equal(want) {
		t.Fatalf("SECURITY: u1 last update = %v %v, want %v", got, ok, want)
	}
	if _, ok := x.ui.LastUpdated(x.ctx("/dash", ""), "notes"); ok {
		t.Fatal("SECURITY: anonymous caller read last update")
	}
	if _, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "tags"); ok {
		t.Fatal("entity without timestamps reported last update")
	}
	if _, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "drafts"); ok {
		t.Fatal("empty entity reported last update")
	}
}

func TestSweepPGLastUpdatedSkipsNullTimestamps(t *testing.T) {
	x := newPGTestUI(t, map[string]entity.EntityConfig{
		"notes": {Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String}}},
	}, []string{
		`ALTER TABLE notes ALTER COLUMN updated_at DROP NOT NULL`,
		`INSERT INTO notes (id, title, updated_at) VALUES ('n1', 'dated', '2026-01-02 10:00:00')`,
		`INSERT INTO notes (id, title, updated_at) VALUES ('n2', 'undated', NULL)`,
	})
	got, ok := x.ui.LastUpdated(x.userCtx("/dash", "", "u1"), "notes")
	if want := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC); !ok || !got.Equal(want) {
		t.Fatalf("last update = %v %v, want %v", got, ok, want)
	}
}
