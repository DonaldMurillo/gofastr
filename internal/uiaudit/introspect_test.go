package uiaudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeRoutePathPreservesQueryString(t *testing.T) {
	cases := map[string]string{
		"":                                   "/",
		"orders?status=open&sort=total":      "/orders?status=open&sort=total",
		"/orders?page=2":                     "/orders?page=2",
		"http://127.0.0.1:8080/items?q=shoe": "/items?q=shoe",
		"/?tab=billing":                      "/?tab=billing",
	}
	for in, want := range cases {
		if got := normalizeRoutePath(in); got != want {
			t.Errorf("normalizeRoutePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchEntityForRouteIsDeterministicAndIgnoresQuery(t *testing.T) {
	entities := map[string][]FieldSchema{
		"order":      {{Name: "id"}},
		"order_item": {{Name: "sku"}},
		"item":       {{Name: "title"}},
	}
	for i := 0; i < 32; i++ {
		name, _ := matchEntityForRoute("/order_items?status=open", entities)
		if name != "order_item" {
			t.Fatalf("iteration %d: got entity %q, want order_item", i, name)
		}
	}
}

func TestCheckRedirectGuardAllowsQueryStringsOnSamePath(t *testing.T) {
	s := &ProbeSession{}
	vp := ViewportSpec{Name: "desktop", Width: 1440, Height: 900}
	pctx := PageContext{Path: "/orders?status=open&page=2"}
	if _, err := s.checkRedirectGuard(pctx, vp, "light", "http://127.0.0.1:8080/orders?status=open&page=2", 200); err != nil {
		t.Fatalf("expected query-string navigation to same path to pass redirect guard, got %v", err)
	}
	if _, err := s.checkRedirectGuard(pctx, vp, "light", "http://127.0.0.1:8080/login", 200); err == nil {
		t.Fatal("expected redirect to /login to be flagged")
	}
	if !matchesAnyRoutePattern("/orders?status=open", []string{"/orders"}) {
		t.Fatal("expected custom rule route pattern /orders to match /orders?status=open")
	}
	if !matchesAnyRoutePattern("/orders", []string{"/orders?status=open"}) {
		t.Fatal("expected query-bearing custom route pattern /orders?status=open to match /orders")
	}
}

func TestBuildExplicitPagesReusesDiscoveredMetadataForQueryRoutes(t *testing.T) {
	discovered := []PageContext{{
		Path:       "/orders",
		PageKind:   "entity_list",
		EntityName: "order",
		Title:      "Orders",
	}}
	got := buildExplicitPages([]string{"/orders?page=2&sort=total"}, discovered)
	if len(got) != 1 {
		t.Fatalf("got %d pages, want 1", len(got))
	}
	if got[0].Path != "/orders?page=2&sort=total" || got[0].EntityName != "order" || got[0].Title != "Orders" {
		t.Fatalf("expected discovered metadata preserved with query path, got %+v", got[0])
	}
}

func TestSitemapDiscoveryFindsEveryPage(t *testing.T) {
	const index = `<sitemapindex><sitemap><loc>/sitemap/1.xml</loc></sitemap><sitemap><loc>/sitemap/2.xml</loc></sitemap></sitemapindex>`
	large := "<urlset>" + strings.Repeat("<url><loc>https://shop.example/products/a-product-with-a-typical-long-name</loc></url>", 40000) + "<url><loc>/last</loc></url></urlset>"
	for name, tc := range map[string]struct {
		status  int
		sitemap string
		want    string // the pages, or empty when discovery must fail
	}{
		"url set":           {200, "<urlset><url><loc>https://shop.example/a</loc></url><url><loc>/b</loc></url></urlset>", "/a /b"},
		"index":             {200, index, "/one /two"},
		"query strings":     {200, "<urlset><url><loc>/search?q=shoes</loc></url><url><loc>https://shop.example/search?q=hats</loc></url><url><loc>/search?q=shoes</loc></url></urlset>", "/search?q=shoes /search?q=hats"},
		"over 2 MiB":        {200, large, "/products/a-product-with-a-typical-long-name /last"},
		"percent-encoded":   {200, "<urlset><url><loc>/tags/c%23</loc></url><url><loc>/q/what%3Fx</loc></url><url><loc>/p/50%25</loc></url></urlset>", "/tags/c%23 /q/what%3Fx /p/50%25"},
		"missing":           {404, "", "/"},
		"gone":              {410, "", "/"},
		"server error":      {500, "boom", ""},
		"not XML":           {200, "<urlset><url><loc>/a", ""},
		"no page":           {200, "<urlset></urlset>", ""},
		"missing part":      {200, strings.Replace(index, "2.xml", "3.xml", 1), ""},
		"redirected":        {302, "", ""},
		"past the protocol": {200, "<urlset>" + strings.Repeat(" ", 50<<20) + "</urlset>", ""},
	} {
		got, err := discoverFromSitemap(t, tc.status, tc.sitemap)
		if tc.want == "" && (err == nil || !strings.Contains(err.Error(), "sitemap")) {
			t.Errorf("%s: pages %s, err %v; want discovery to fail on the sitemap", name, got, err)
		}
		if tc.want != "" && (err != nil || got != tc.want) {
			t.Errorf("%s: pages %s, err %v; want %s", name, got, err, tc.want)
		}
	}
}

// discoverFromSitemap returns the pages found in an app that serves sitemap
// with status, and two parts for an index to name.
func discoverFromSitemap(t *testing.T, status int, sitemap string) (string, error) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/sitemap/1.xml") // read only on a 302
		w.WriteHeader(status)
		fmt.Fprint(w, sitemap)
	})
	for part, page := range map[string]string{"/sitemap/1.xml": "/one", "/sitemap/2.xml": "/two"} {
		mux.HandleFunc(part, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, "<urlset><url><loc>%s</loc></url></urlset>", page)
		})
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	res, err := DiscoverApp(context.Background(), IntrospectionOptions{BaseURL: srv.URL})
	var pages []string
	for _, p := range res.Pages {
		pages = append(pages, p.Path)
	}
	return strings.Join(pages, " "), err
}

func TestRedirectGuardComparesEscapedPaths(t *testing.T) {
	s := &ProbeSession{}
	for _, tc := range []struct {
		page, final string
		ok          bool
	}{
		{"/tags/c%23", "/tags/c%23", true},
		{"/tags/c%23", "/tags/c", false},
		{"/a%2Fb", "/a/b", false},
		{"/a%2fb", "/a%2Fb", true},
		{"/caf\u00e9", "/caf%C3%A9/", true},
		{"/50%25", "/50%25", true},
	} {
		_, err := s.checkRedirectGuard(PageContext{Path: tc.page}, ViewportSpec{}, "light", "http://127.0.0.1:8080"+tc.final, 200)
		if (err == nil) != tc.ok {
			t.Errorf("page %s ending at %s: err %v, want accepted=%t", tc.page, tc.final, err, tc.ok)
		}
	}
	for _, p := range []string{"/tags/c%23", "/q/what%3Fx", "/p/50%25", "/a%2Fb?tab=1"} {
		if got := normalizeRoutePath(p); got != p {
			t.Errorf("normalizeRoutePath(%q) = %q, want it unchanged", p, got)
		}
	}
	for _, pat := range []string{"/caf\u00e9", "/caf\u00e9/*", "/caf%C3%A9", "/caf*"} {
		if !matchesAnyRoutePattern("/caf%C3%A9", []string{pat}) {
			t.Errorf("rule route %s does not match /caf%%C3%%A9", pat)
		}
	}
}

func TestRuleRoutesTrailingDoubleStar(t *testing.T) {
	for route, want := range map[string]bool{
		"/admin": true, "/admin/users": true, "/admin/users/1/edit": true, "/admin?tab=1": true,
		"/administrators": false, "/": false,
	} {
		if got := matchesAnyRoutePattern(route, []string{"/admin/**"}); got != want {
			t.Errorf("/admin/** matches %s = %t, want %t", route, got, want)
		}
	}
}

var errDenied = errors.New("status 401: bad key")

type fakeAuditor struct {
	reply string
	err   error
}

func (a fakeAuditor) AuditLayout(context.Context, string, *PageSnapshot) (NeuralAuditResult, error) {
	return NeuralAuditResult{RawText: a.reply, Confidence: 0.9, ModelName: "fake"}, a.err
}

func (a fakeAuditor) AuditTasteContactSheet(context.Context, []byte, []string, *TasteProfile, *PageSnapshot, *NodeMask) ([]AuditFinding, []CritiqueNote, AuditTrace, error) {
	return nil, nil, AuditTrace{Stage: StageBYOLLM, Decision: "ERROR"}, a.err
}

type fakeEmbedder struct{ err error }

func (e fakeEmbedder) EmbedImage(context.Context, []byte) ([]float64, error) {
	return []float64{1, 2}, e.err
}

func cleanSnapshot() *PageSnapshot {
	return &PageSnapshot{
		Context:   PageContext{Path: "/pricing"},
		Viewport:  ViewportSpec{Name: "desktop", Width: 1440, Height: 900},
		Scheme:    "light",
		Nodes:     []LayoutNode{{Selector: "main", Tag: "main", Kind: "main", Rect: DOMRect{Width: 1440, Height: 900}, ParentIndex: -1}},
		Overflow:  OverflowMeasurement{OffenderIdx: -1},
		Sidebar:   SidebarMeasurement{NodeIdx: -1},
		Hierarchy: HierarchyMeasurement{ViewportHeight: 900, FilterContainerIdx: -1},
	}
}

func graphOf(nodes ...AuditNode) *AuditGraph {
	g := &AuditGraph{Pages: []PageContext{{Path: "/pricing"}}, Nodes: nodes}
	for _, n := range nodes {
		g.Findings = append(g.Findings, n.Findings...)
		if n.Status == AuditEscalate {
			g.Escalations++
		}
	}
	return g
}

func TestPromptRuleThatCannotRunIsReported(t *testing.T) {
	const passLine = "All checked pages passed"
	for _, tc := range []struct {
		byo      NeuralAuditor
		blocking bool
		fails    bool
		want     string
	}{
		{nil, true, true, "--llm-url"},
		{nil, false, false, "--llm-url"},
		{fakeAuditor{err: errDenied}, true, true, errDenied.Error()},
		{fakeAuditor{err: errDenied}, false, false, errDenied.Error()},
		{fakeAuditor{reply: "I think it is fine"}, true, true, "unrecognized output"},
		{fakeAuditor{reply: "ISSUE:\nrule=team.copy node=$NODE99 severity=high reason=lorem ipsum"}, true, true, "$NODE99"},
		{fakeAuditor{reply: "PASS: clear copy"}, true, false, passLine},
	} {
		rs := &RuleSetConfig{Rules: []DeclarativeRule{{ID: "team.copy", Kind: "defect", Blocking: &tc.blocking, Severity: SeverityHigh, Prompt: "Flag lorem ipsum"}}}
		g := graphOf(EvaluateSnapshot(context.Background(), cleanSnapshot(), nil, RunConfig{RuleSet: rs, BYOLLM: tc.byo, DisableS1: true}))
		report := FormatReport(g)
		if g.HasBlockingFailures() != tc.fails || !strings.Contains(report, tc.want) || (tc.fails && strings.Contains(report, passLine)) {
			t.Errorf("%+v, blocking=%t: run fails=%t, want %t and %q in:\n%s", tc.byo, tc.blocking, g.HasBlockingFailures(), tc.fails, tc.want, report)
		}
	}
}

func TestFailedReviewsAreReported(t *testing.T) {
	layout := func(a fakeAuditor) *AuditGraph {
		s := cleanSnapshot()
		s.Context.PageKind = "entity_list"
		s.Hierarchy = HierarchyMeasurement{ViewportHeight: 900, ControlBandsAbove: 2, ControlsHeightPx: 252, ControlsFoldRatio: 0.28, HasDataDisplay: true}
		return graphOf(EvaluateSnapshot(context.Background(), s, nil, RunConfig{BYOLLM: a}))
	}
	screenshot := makeTestPNG(t, 8, 8, color.RGBA{A: 255}, nil)
	vision := func(err error, weights ...float64) *AuditGraph {
		s := cleanSnapshot()
		s.Taste, s.ScreenshotPNG = &TasteVector{}, screenshot
		return graphOf(EvaluateSnapshot(context.Background(), s, nil, RunConfig{DisableS1: true, VisionEmbedder: fakeEmbedder{err}, VisionProbe: &VisionLinearProbe{Weights: weights}}))
	}
	taste := func(png []byte) *AuditGraph {
		s := cleanSnapshot()
		s.ScreenshotPNG = png
		g := graphOf(AuditNode{Route: "/pricing", Viewport: "desktop", Scheme: "light", Snapshot: s, Taste: &TasteAssessment{Escalate: true}})
		runRouteTasteCritic(context.Background(), RunConfig{BYOLLM: fakeAuditor{err: errDenied}}, g, 0, "/pricing")
		return g
	}
	for name, tc := range map[string]struct {
		graph *AuditGraph
		want  string
	}{
		"layout request":       {layout(fakeAuditor{err: errDenied}), errDenied.Error()},
		"layout empty reply":   {layout(fakeAuditor{}), "empty"},
		"layout unreadable":    {layout(fakeAuditor{reply: "looks fine to me"}), "parse"},
		"layout rejected":      {layout(fakeAuditor{reply: "ISSUE:\nrule=horizontal_overflow node=none severity=high reason=wide"}), "contradicted"},
		"vision request":       {vision(errDenied, 1, 1), errDenied.Error()},
		"vision head":          {vision(nil, 1), "dim mismatch"},
		"taste no screenshot":  {taste(nil), "no screenshots"},
		"taste critic request": {taste(screenshot), errDenied.Error()},
	} {
		if report := FormatReport(tc.graph); !strings.Contains(report, "Not checked:") || !strings.Contains(report, tc.want) {
			t.Errorf("%s: the report does not say the review failed (want %q):\n%s", name, tc.want, report)
		}
	}
}

func mcpApp(t *testing.T, replies map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if r.URL.Path != "/mcp" || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.NotFound(w, r)
			return
		}
		key := req.Params.Name
		if name, _ := req.Params.Arguments["name"].(string); name != "" {
			key += ":" + name
		}
		reply, ok := replies[key]
		if !ok || r.Header.Get("X-Gofastr-Dev-Key") != "k" {
			http.Error(w, "refused", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func structured(body string) string { return `{"result":{"structuredContent":` + body + `}}` }

func TestDiscoverAppReadsPagesSchemasAndSessionFromMCP(t *testing.T) {
	base := mcpApp(t, map[string]string{
		"app_entities":       structured(`{"entities":[{"name":"Order"},{"name":"Ghost"},{"name":""},"junk"]}`),
		"app_entities:Order": `{"result":{"content":[{"type":"image","text":"{}"},{"type":"text","text":"plain"},{"type":"text","text":"{\"fields\":[{\"name\":\"total\",\"type\":\"int\",\"required\":true},{\"type\":\"orphan\"},7]}"}]}}`,
		"app_pages":          structured(`{"pages":[{"path":"/orders","title":"Orders","source":"orders.go","policies":1,"layouts":["admin",3]},{"path":"/orders/{id}"},{"path":"/old","redirect_to":"/orders"},{"path":"/orders"},{"path":""},"junk",{"path":"/ghosts"}]}`),
		"dev_session":        structured(`{"name":"sid","value":"v1","secure":true}`),
	})
	res, err := DiscoverApp(context.Background(), IntrospectionOptions{BaseURL: base + "/", MCPKey: "k", AsUser: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	want := `mcp_introspection [{Path:/orders Title:Orders PageKind:dashboard EntityName:order SourceFile:orders.go AuthScoped:true Schema:[{Name:total Type:int Required:true}] Layouts:[admin]} ` +
		`{Path:/ghosts Title: PageKind:custom EntityName:ghost SourceFile: AuthScoped:false Schema:[] Layouts:[]}]`
	if got := fmt.Sprintf("%s %+v", res.Source, res.Pages); got != want {
		t.Errorf("discovery:\n got %s\nwant %s", got, want)
	}
	if res.Cookie == nil || res.Cookie.Name != "sid" || res.Cookie.Value != "v1" || !res.Cookie.Secure || res.BaseURL != base {
		t.Errorf("cookie %+v for base %q, want the secure sid=v1 session of %q", res.Cookie, res.BaseURL, base)
	}
}

func TestDiscoverAppMCPSessionFailures(t *testing.T) {
	for name, tc := range map[string]struct{ key, session, want string }{
		"no key":          {"", structured(`{"name":"sid","value":"v1"}`), `--as "ana" requires a dev MCP key`},
		"no cookie value": {"k", structured(`{"name":"sid"}`), "dev_session returned no cookie"},
		"rpc error":       {"k", `{"error":{"message":"denied"}}`, "denied"},
		"tool error":      {"k", `{"result":{"isError":true}}`, "mcp tool dev_session returned error"},
		"unstructured":    {"k", `{"result":{"content":[{"type":"text","text":"plain"}]}}`, "returned no structured content"},
		"not JSON":        {"k", `nope`, "establish session"},
	} {
		base := mcpApp(t, map[string]string{"dev_session": tc.session})
		_, err := DiscoverApp(context.Background(), IntrospectionOptions{BaseURL: base, MCPKey: tc.key, AsUser: "ana"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want it to contain %q", name, err, tc.want)
		}
	}
	base := mcpApp(t, nil)
	if _, err := DiscoverApp(context.Background(), IntrospectionOptions{BaseURL: base, MCPKey: "k", AsUser: "ana"}); err == nil || !strings.Contains(err.Error(), "mcp dev_session status 500") {
		t.Errorf("a refused session call: err %v, want the status named", err)
	}
}

func TestDiscoverAppIgnoresUnusableMCPAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		replies map[string]string
		want    string
	}{
		"pages not a list":    {map[string]string{"app_pages": structured(`{"pages":"none"}`)}, "sitemap [{Path:/ PageKind:custom}]"},
		"entities not a list": {map[string]string{"app_entities": structured(`{"entities":"none"}`), "app_pages": structured(`{"pages":[{"path":"/orders"}]}`)}, "mcp_introspection [{Path:/orders PageKind:entity_list}]"},
		"entities null":       {map[string]string{"app_entities": structured(`{"entities":null}`), "app_pages": structured(`{"pages":[{"path":"/docs/intro"}]}`)}, "mcp_introspection [{Path:/docs/intro PageKind:docs}]"},
		"entity detail fails": {map[string]string{"app_entities": structured(`{"entities":[{"name":"Order"}]}`), "app_pages": structured(`{"pages":[{"path":"/orders"}]}`)}, "mcp_introspection [{Path:/orders PageKind:entity_list EntityName:order}]"},
		"fields not a list":   {map[string]string{"app_entities": structured(`{"entities":[{"name":"Order"}]}`), "app_entities:Order": structured(`{"fields":{}}`), "app_pages": structured(`{"pages":[{"path":"/orders"}]}`)}, "mcp_introspection [{Path:/orders PageKind:entity_list EntityName:order}]"},
	} {
		res, err := DiscoverApp(context.Background(), IntrospectionOptions{BaseURL: mcpApp(t, tc.replies), MCPKey: "k"})
		var pages []string
		for _, p := range res.Pages {
			page := "{Path:" + p.Path + " PageKind:" + p.PageKind
			if p.EntityName != "" {
				page += " EntityName:" + p.EntityName
			}
			pages = append(pages, page+"}")
		}
		if got := fmt.Sprintf("%s %v", res.Source, pages); err != nil || got != tc.want {
			t.Errorf("%s: got %s, err %v; want %s", name, got, err, tc.want)
		}
	}
}

func TestOriginPageKindAndFilenameRules(t *testing.T) {
	for in, want := range map[string]string{"/": "root", "/orders/new": "orders_new", "a b?c=1": "a_b_c_1", "Ok-1_2": "Ok-1_2"} {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"http://a.test", "http://A.TEST:80", true},
		{"https://a.test/x", " https://a.test:443 ", true},
		{"ws://a.test", "ws://a.test", true},
		{"http://a.test", "https://a.test", false},
		{"http://a.test:81", "http://a.test", false},
		{"http://a.test", "http://b.test", false},
		{"a.test", "http://a.test", false},
		{"http://[::1", "http://a.test", false},
	} {
		if got := sameOriginStr(tc.a, tc.b); got != tc.want {
			t.Errorf("sameOriginStr(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
	for _, tc := range []struct {
		path, title string
		layouts     []string
		want        string
	}{
		{"/orders/new", "", []string{"AppShell"}, "form"},
		{"/orders", "", []string{"marketing", "Sidebar"}, "dashboard"},
		{"/orders", "", []string{"marketing"}, "entity_list"},
		{"/signup?plan=pro", "", nil, "form"},
		{"/admin", "", nil, "dashboard"},
		{"/home", "Sales Dashboard", nil, "dashboard"},
		{"/guide/start", "", nil, "docs"},
		{"/about", "", nil, "custom"},
	} {
		if got := inferPageKind(tc.path, tc.title, tc.layouts); got != tc.want {
			t.Errorf("inferPageKind(%q, %q, %v) = %q, want %q", tc.path, tc.title, tc.layouts, got, tc.want)
		}
	}
}
