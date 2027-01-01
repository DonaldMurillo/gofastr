package radioadmin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type testOperator struct{ roles []string }

func (u testOperator) GetID() string      { return "operator" }
func (u testOperator) GetRoles() []string { return u.roles }

func setupAdmin(t *testing.T) (*framework.App, *siteradio.MediaStore) {
	t.Helper()
	store, err := siteradio.NewMediaStore(filepath.Join(t.TempDir(), "radio-playlist.json"))
	if err != nil {
		t.Fatalf("NewMediaStore: %v", err)
	}
	fw := framework.NewUIHostApp(
		uihost.New(app.NewApp("GoFastr Operations").WithTheme(theme.Default(theme.Overrides{}))),
		framework.WithConfig(framework.AppConfig{Name: "site-ops-test", DisableSignalHandling: true}),
	)
	fw.RegisterBattery(admin.New(admin.Config{
		PathPrefix: "/admin",
		Title:      "GoFastr",
		AdminRole:  "admin",
		Pages:      []admin.Page{Page(store, "/admin")},
	}))
	if err := fw.Batteries.InitAll(fw); err != nil {
		t.Fatalf("InitAll: %v", err)
	}
	t.Cleanup(func() { _ = fw.Shutdown(context.Background()) })
	return fw, store
}

func doReq(fw *framework.App, req *http.Request, roles []string) *httptest.ResponseRecorder {
	if roles != nil {
		req = req.WithContext(handler.SetUser(req.Context(), testOperator{roles: roles}))
	}
	rec := httptest.NewRecorder()
	fw.Router().ServeHTTP(rec, req)
	return rec
}

func postForm(fw *framework.App, vals url.Values, roles []string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://ops.example/admin/_action/radio", strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return doReq(fw, req, roles)
}

func TestRadioAdminRenderAndMutations(t *testing.T) {
	fw, store := setupAdmin(t)

	// Unauthenticated or non-admin callers are blocked.
	if rec := doReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET = %d; want 401", rec.Code)
	}
	if rec := doReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), []string{"viewer"}); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer GET = %d; want 403", rec.Code)
	}
	// Tenant-scoped callers are refused by platformOnly Access.
	tenantReq := httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil)
	tenantReq = tenantReq.WithContext(tenant.SetTenantID(tenantReq.Context(), "tenant-a"))
	if rec := doReq(fw, tenantReq, []string{"admin"}); rec.Code != http.StatusForbidden {
		t.Fatalf("tenant admin GET = %d; want 403", rec.Code)
	}

	// Admin GET renders the playlist and quick seasonal tag controls.
	rec := doReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio", nil), []string{"admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"<title>Radio Playlist — GoFastr Operations</title>", "GoFastr FM Playlist", "21 / 21 live on site", "Hide christmas (2)", "Trimming the Evergreen", "A Gentle December", `name="order"`, `name="visible"`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /admin/radio missing %q", want)
		}
	}

	// Hide christmas tracks via quick action.
	rec = postForm(fw, url.Values{"op": {"hide-tag"}, "tag": {"christmas"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/radio?status=tag-hidden" {
		t.Fatalf("hide-tag = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	visible := store.VisibleTracks()
	if len(visible) != 19 {
		t.Fatalf("visible after hiding christmas = %d; want 19", len(visible))
	}
	for _, tr := range visible {
		if tr.ID == "trimming-the-evergreen" || tr.ID == "a-gentle-december" {
			t.Errorf("christmas track %q should be hidden", tr.ID)
		}
	}

	// Save custom order + visibility.
	all := siteradio.MediaCatalog()
	order := make([]string, len(all))
	order[0] = "renset-for-alt"
	order[1] = "jagged-teeth"
	idx := 2
	for _, tr := range all {
		if tr.ID == "renset-for-alt" || tr.ID == "jagged-teeth" {
			continue
		}
		order[idx] = tr.ID
		idx++
	}
	vals := url.Values{"op": {"save"}, "order": order, "visible": {"renset-for-alt", "jagged-teeth"}}
	rec = postForm(fw, vals, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/radio?status=saved" {
		t.Fatalf("save = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var manifest struct {
		Tracks []struct{ ID string }
	}
	if err := json.Unmarshal(store.ManifestJSON(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tracks) != 2 || manifest.Tracks[0].ID != "renset-for-alt" || manifest.Tracks[1].ID != "jagged-teeth" {
		t.Fatalf("manifest tracks = %+v; want [renset-for-alt jagged-teeth]", manifest.Tracks)
	}

	// Hiding every track succeeds and renders the all-hidden warning banner.
	rec = postForm(fw, url.Values{"op": {"save"}, "order": order}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save all hidden = %d", rec.Code)
	}
	if store.HasVisibleTracks() {
		t.Fatal("expected HasVisibleTracks == false")
	}
	rec = doReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio?status=saved", nil), []string{"admin"})
	if !strings.Contains(rec.Body.String(), "All tracks are hidden") || !strings.Contains(rec.Body.String(), "Playlist order and visibility saved.") {
		t.Error("missing all-hidden warning or saved banner")
	}

	// Show-all and reset restore full catalog in default order.
	rec = postForm(fw, url.Values{"op": {"show-all"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || len(store.VisibleTracks()) != 21 || store.VisibleTracks()[0].ID != "renset-for-alt" {
		t.Fatalf("show-all = %d count=%d first=%q", rec.Code, len(store.VisibleTracks()), store.VisibleTracks()[0].ID)
	}
	rec = postForm(fw, url.Values{"op": {"reset"}}, []string{"admin"}, nil)
	if rec.Code != http.StatusSeeOther || store.VisibleTracks()[0].ID != "full-control" {
		t.Fatalf("reset = %d first=%q", rec.Code, store.VisibleTracks()[0].ID)
	}
}

func TestRadioAdminRejectsMaliciousOrInvalidRequests(t *testing.T) {
	fw, _ := setupAdmin(t)

	// Cross-site form POST refused by battery/admin gate.
	rec := postForm(fw, url.Values{"op": {"reset"}}, []string{"admin"}, map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d; want 403", rec.Code)
	}

	// text/plain Content-Type refused with 415.
	req := httptest.NewRequest(http.MethodPost, "https://ops.example/admin/_action/radio", strings.NewReader("op=reset"))
	req.Header.Set("Content-Type", "text/plain")
	if rec := doReq(fw, req, []string{"admin"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain POST = %d; want 415", rec.Code)
	}

	// Oversize body refused with 413.
	huge := url.Values{"op": {"save"}, "order": {strings.Repeat("a", maxActionBodySize+1024)}}
	if rec := postForm(fw, huge, []string{"admin"}, nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize POST = %d; want 413", rec.Code)
	}

	// Unknown op, unknown track, duplicate track, empty order, unknown tag -> 400.
	badCases := []url.Values{
		{"op": {"drop-table"}},
		{"op": {"save"}},
		{"op": {"save"}, "order": {"../etc/passwd"}},
		{"op": {"save"}, "order": {"full-control", "full-control"}},
		{"op": {"hide-tag"}, "tag": {"does-not-exist"}},
	}
	for _, vals := range badCases {
		if rec := postForm(fw, vals, []string{"admin"}, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("bad POST %v = %d; want 400", vals, rec.Code)
		}
	}

	// Unknown status query never echoes into HTML.
	rec = doReq(fw, httptest.NewRequest(http.MethodGet, "https://ops.example/admin/radio?status=<script>alert(1)</script>", nil), []string{"admin"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Fatalf("status query reflected or failed: code=%d", rec.Code)
	}
}
