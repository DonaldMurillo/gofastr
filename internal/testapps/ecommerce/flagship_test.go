package ecommerce_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// The storefront's catalog reads open and gates every write behind a
// permission, and a generated app grants permissions to the admin role alone.
// A self-registered shopper can therefore browse but not write, which is the
// posture the app spec declares, so the write half of the thesis check signs
// in as the seeded admin. These two values mirror `admin:` in gofastr.yml.
const (
	shopAdminEmail    = "admin@shop.example"
	shopAdminPassword = "change-me-now-123" // not-a-secret: the example's seeded demo account
)

// startShopfront builds the storefront, boots it with an isolated SQLite
// database, and returns the base URL. Each caller gets its own server +
// database, so tests stay independent.
func startShopfront(t *testing.T) string {
	t.Helper()
	base, err := servingAt(t, shopfront(t, buildShopfront(t), "localhost:0"))
	if err != nil {
		t.Fatal(err)
	}
	return base
}

// buildShopfront generates the app from gofastr.yml with the in-tree CLI
// source and builds it into a temp dir.
func buildShopfront(t *testing.T) string {
	t.Helper()

	// Regenerate from the app spec with the current CLI source, this
	// exercises the full declaration → code pipeline against the in-tree
	// generator. It emits into a gitignored scratch package rather than over
	// the committed app/ (#176): running the suite used to rewrite tracked
	// files, which dirtied the tree before a commit and silently reverted if
	// anyone ran `git checkout -- examples/`. Same arrangement meridian's
	// app spec gate already uses, and for the same reason, the scratch
	// package lives INSIDE the repo module so the generated code's
	// self-imports resolve with no go.mod, replace directive, or network
	// fetch.
	dir, _ := generateShopfront(t)

	// Build the generated app (proves the app spec → buildable Go path).
	bin := filepath.Join(t.TempDir(), "shopfront")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("go build the generated app: %v", err)
	}
	return bin
}

// shopfront is the command that serves bin at addr with a new database.
func shopfront(t *testing.T, bin, addr string) *exec.Cmd {
	t.Helper()
	// Run from a clean dir so the app does not pick up this directory's
	// gofastr.yml (which is an app spec, not an isolation config).
	runDir := t.TempDir()
	srv := exec.Command(bin)
	srv.Dir = runDir
	srv.Env = append(os.Environ(),
		"PORT="+addr,
		"DATABASE_URL=file:"+filepath.Join(runDir, "shop.db"),
		// The app spec seeds an admin, and the seed reads its password from
		// the environment on a fresh database. Without it the app refuses to
		// boot rather than come up with an account nobody can log into.
		"ADMIN_SEED_PASSWORD="+shopAdminPassword,
	)
	return srv
}

// servingAt starts srv and returns the base URL it prints once it has bound
// its port, or an error with what it printed if it ends first.
func servingAt(t *testing.T, srv *exec.Cmd) (string, error) {
	t.Helper()
	out, in := io.Pipe()
	srv.Stdout, srv.Stderr = in, in
	if err := srv.Start(); err != nil {
		return "", err
	}
	go func() { _ = in.CloseWithError(srv.Wait()) }()

	var printed strings.Builder
	serving, ended := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(ended)
		for lines := bufio.NewReader(out); ; {
			line, err := lines.ReadString('\n')
			printed.WriteString(line)
			if base, ok := strings.CutPrefix(line, "Server running at "); ok {
				serving <- strings.TrimSpace(base)
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = srv.Process.Kill()
		<-ended
		if t.Failed() {
			t.Logf("the server printed:\n%s", printed.String())
		}
	})

	select {
	case base := <-serving:
		return base, nil
	case <-ended:
		return "", fmt.Errorf("the server ended before it served:\n%s", printed.String())
	case <-time.After(time.Minute):
		return "", errors.New("the server printed no address within a minute")
	}
}

// TestShopfrontIsTheServerThatAnswers holds a port with a server that says
// yes to everything, as another package's test can.
func TestShopfrontIsTheServerThatAnswers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + runs the generated binary; skipped under -short")
	}
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer other.Close()
	bin := buildShopfront(t)

	base, err := servingAt(t, shopfront(t, bin, other.Listener.Addr().String()))
	if err == nil || !strings.Contains(err.Error(), other.Listener.Addr().String()) {
		t.Errorf("on a port that is taken: base %q, error %v, want the bind error", base, err)
	}
	base, err = servingAt(t, shopfront(t, bin, "localhost:0"))
	if err != nil {
		t.Fatal(err)
	}
	if code := httpStatus(t, base+"/api/orders"); code != http.StatusUnauthorized {
		t.Errorf("anonymous GET %s/api/orders = %d, want 401", base, code)
	}
}

// TestFlagship_AllSurfacesFromAppSpec builds and runs the generated
// storefront binary and asserts that every surface the thesis promises.
// REST CRUD, OpenAPI, the MCP tool surface, and the server-rendered UI,
// is live, all from the single gofastr.yml app spec with zero hand-written
// application code. This is the proof-of-thesis check.
func TestFlagship_AllSurfacesFromAppSpec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + runs the generated binary; skipped under -short")
	}

	base := startShopfront(t)

	// The seeded admin, not a fresh registration: this test writes to the
	// catalog, and catalog writes need `catalog:write`.
	client := adminClient(t, base)

	// 1) OpenAPI is auth-gated and must describe the same prefixed entity
	// paths that the live router exposes.
	assertOpenAPIEntityRouteParity(t, client, base)

	// 2) REST CRUD round-trip. Entity JSON APIs mount under /api, leaving
	// the bare /products path for the HTML screen. Decimal values are JSON
	// strings under the framework contract.
	code, created := request(t, client, http.MethodPost, base+"/api/products",
		`{"name":"Test Widget","slug":"test-widget","price":"9.99","stock":5,"status":"active"}`)
	if code != http.StatusCreated {
		t.Fatalf("POST /api/products = %d, want 201; body=%s", code, created)
	}
	id := jsonField(t, created, "id")
	if code, got := request(t, client, http.MethodGet, base+"/api/products/"+id, ""); code != http.StatusOK {
		t.Fatalf("GET /api/products/%s = %d, want 200; body=%s", id, code, got)
	} else if !strings.Contains(got, `"slug":"test-widget"`) {
		t.Fatalf("GET /api/products/%s missing created data; body=%s", id, got)
	}
	if code, updated := request(t, client, http.MethodPut, base+"/api/products/"+id,
		`{"name":"Updated Widget","status":"archived"}`); code != http.StatusOK {
		t.Fatalf("PUT /api/products/%s = %d, want 200; body=%s", id, code, updated)
	}
	if code, got := request(t, client, http.MethodGet, base+"/api/products/"+id, ""); code != http.StatusOK {
		t.Fatalf("GET updated /api/products/%s = %d, want 200; body=%s", id, code, got)
	} else if !strings.Contains(got, `"name":"Updated Widget"`) {
		t.Fatalf("GET updated /api/products/%s missing update; body=%s", id, got)
	}

	// 3) MCP discovery and one real entity call use the authenticated session.
	code, tools := request(t, client, http.MethodPost, base+"/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if code != http.StatusOK {
		t.Fatalf("authenticated MCP tools/list = %d; body=%s", code, tools)
	}
	for _, want := range []string{"products_list", "products_create", "categories_list", "orders_list", "reviews_list"} {
		if !strings.Contains(tools, want) {
			t.Errorf("MCP tools/list missing %q", want)
		}
	}
	products := mcpCallToolText(t, client, base, 2, "products_list", map[string]any{"limit": 50})
	if !strings.Contains(products, "Updated Widget") {
		t.Fatalf("authenticated MCP products_list missed the REST-created product:\n%.500s", products)
	}

	if code, body := request(t, client, http.MethodDelete, base+"/api/products/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE /api/products/%s = %d, want 204; body=%s", id, code, body)
	}
	if code, body := request(t, client, http.MethodGet, base+"/api/products/"+id, ""); code != http.StatusNotFound {
		t.Fatalf("GET deleted /api/products/%s = %d, want 404; body=%s", id, code, body)
	}

	// 4) Server-rendered UI home page is live.
	if home := httpGet(t, base+"/"); !strings.Contains(home, "ShopFront") {
		t.Errorf("GET / did not render the storefront; got:\n%.400s", home)
	}
}

// TestOrdersOwnerScoped asserts the orders entity, which carries customer
// PII (name, email, phone, addresses), is owner-scoped: anonymous REST and
// MCP access is refused outright, while a logged-in customer can create and
// read their own orders. This is the AGENTS.md hard-rule-6 check; the
// app spec previously shipped with auth disabled and orders wide open.
func TestOrdersOwnerScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + runs the generated binary; skipped under -short")
	}

	base := startShopfront(t)

	// Anonymous REST reads and writes against orders are rejected.
	if code := httpStatus(t, base+"/api/orders"); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("anonymous GET /orders = %d, want 401/403", code)
	}
	orderJSON := `{"customer_name":"Ada Lovelace","customer_email":"ada@example.com",` +
		`"customer_phone":"555-0100","subtotal":"79.99","total":"79.99"}`
	if code, body := request(t, http.DefaultClient, "POST", base+"/api/orders", orderJSON); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("anonymous POST /orders = %d, want 401/403; body=%.300s", code, body)
	}

	// Anonymous order_items access is rejected too, items are the order's
	// contents (purchase history), the obvious sibling leak.
	if code := httpStatus(t, base+"/api/order_items"); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("anonymous GET /order_items = %d, want 401/403", code)
	}

	// The authorized path: register + login via the app-spec-enabled auth
	// battery, then prove the session is live end-to-end (/auth/me resolves
	// the logged-in customer from the cookie).
	client := authedClient(t, base, "ada@shop.example", "str0ng-passphrase")
	if code, me := request(t, client, "GET", base+"/auth/me", ""); code != http.StatusOK || !strings.Contains(me, "ada@shop.example") {
		t.Errorf("authorized GET /auth/me = %d, want 200 with the user; body=%.300s", code, me)
	}

	// The full customer flow: the generator now mounts
	// auth.SessionMiddleware, so the session cookie resolves to a user and
	// owner-scoped CRUD works for the logged-in customer.
	code, body := request(t, client, "POST", base+"/api/orders", orderJSON)
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("authorized POST /orders = %d, want 201; body=%.300s", code, body)
	}
	orderID := jsonField(t, body, "id")

	// The owner sees their own order in the list.
	if code, list := request(t, client, "GET", base+"/api/orders", ""); code != http.StatusOK || !strings.Contains(list, orderID) {
		t.Errorf("owner GET /orders = %d, want 200 listing order %s; body=%.300s", code, orderID, list)
	}

	// A second customer must not see the first customer's order, neither
	// in the list nor by direct id fetch.
	other := authedClient(t, base, "grace@shop.example", "0ther-passphrase")
	if code, list := request(t, other, "GET", base+"/api/orders", ""); code != http.StatusOK {
		t.Errorf("second user GET /orders = %d, want 200 (empty list)", code)
	} else if strings.Contains(list, orderID) {
		t.Errorf("second user's GET /orders leaked another customer's order:\n%.500s", list)
	}
	if code, leak := request(t, other, "GET", base+"/api/orders/"+orderID, ""); code == http.StatusOK {
		t.Errorf("second user read another customer's order by id; body=%.300s", leak)
	}

	// Anonymous MCP tool calls against orders are rejected, the per-entity
	// MCP tools re-dispatch through the same fail-closed CRUD pipeline.
	resp := httpPost(t, base+"/mcp",
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"orders_list","arguments":{}}}`)
	if !strings.Contains(resp, "401") && !strings.Contains(resp, "403") {
		t.Errorf("anonymous MCP orders_list not rejected; got:\n%.500s", resp)
	}
	if strings.Contains(resp, "customerEmail") {
		t.Errorf("anonymous MCP orders_list leaked order rows:\n%.500s", resp)
	}
}

// adminClient logs in as the app spec's seeded admin. It does not register:
// the account already exists, and registering would produce a shopper without
// the catalog permissions.
func adminClient(t *testing.T, base string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar}
	creds := fmt.Sprintf(`{"email":%q,"password":%q}`, shopAdminEmail, shopAdminPassword)
	if code, body := request(t, client, "POST", base+"/auth/login", creds); code >= 400 {
		t.Fatalf("POST /auth/login as the seeded admin = %d; body=%.300s", code, body)
	}
	return client
}

// authedClient registers a fresh user and logs in via the JSON auth API,
// returning an http.Client whose cookie jar carries the session.
func authedClient(t *testing.T, base, email, password string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar}
	creds := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	if code, body := request(t, client, "POST", base+"/auth/register", creds); code >= 400 {
		t.Fatalf("POST /auth/register = %d; body=%.300s", code, body)
	}
	if code, body := request(t, client, "POST", base+"/auth/login", creds); code >= 400 {
		t.Fatalf("POST /auth/login = %d; body=%.300s", code, body)
	}
	return client
}

// jsonField extracts a top-level string field from a JSON object body.
func jsonField(t *testing.T, body, field string) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("decode JSON body: %v\nbody=%.300s", err, body)
	}
	data, _ := obj["data"].(map[string]any)
	val, _ := data[field].(string)
	if val == "" {
		t.Fatalf("JSON body has no string field %q; body=%.300s", field, body)
	}
	return val
}

func assertOpenAPIEntityRouteParity(t *testing.T, client *http.Client, base string) {
	t.Helper()
	code, body := request(t, client, http.MethodGet, base+"/openapi.json", "")
	if code != http.StatusOK {
		t.Fatalf("authenticated GET /openapi.json = %d, want 200; body=%.500s", code, body)
	}
	var spec struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(body), &spec); err != nil {
		t.Fatalf("decode /openapi.json: %v\n%.500s", err, body)
	}
	if len(spec.Servers) != 1 {
		t.Fatalf("/openapi.json servers = %d, want one API-prefix server", len(spec.Servers))
	}

	var live struct {
		Routes []struct {
			Pattern string `json:"pattern"`
		} `json:"routes"`
	}
	routesJSON := mcpCallToolText(t, client, base, 3, "app_routes", map[string]any{})
	if err := json.Unmarshal([]byte(routesJSON), &live); err != nil {
		t.Fatalf("decode app_routes result: %v\n%.500s", err, routesJSON)
	}

	const apiPrefix = "/api"
	entities := []string{"categories", "products", "orders", "order_items", "reviews"}
	isEntityPath := func(path string) bool {
		for _, entityName := range entities {
			root := apiPrefix + "/" + entityName
			if path == root || strings.HasPrefix(path, root+"/") {
				return path != root+"/llm.md"
			}
		}
		return false
	}

	livePaths := make(map[string]struct{})
	for _, route := range live.Routes {
		path := normalizeRouteParams(route.Pattern)
		if isEntityPath(path) {
			livePaths[path] = struct{}{}
		}
	}
	specPaths := make(map[string]struct{}, len(spec.Paths))
	serverURL := strings.TrimRight(spec.Servers[0].URL, "/")
	// The router serves every state move through one transitions/{key}
	// route; the spec names each move as its own operation.
	moves := 0
	for path := range spec.Paths {
		fullPath := normalizeRouteParams(serverURL + "/" + strings.TrimLeft(path, "/"))
		if i := strings.LastIndex(fullPath, "/transitions/"); i >= 0 && !strings.Contains(fullPath[i+len("/transitions/"):], "/") {
			fullPath = fullPath[:i] + "/transitions/:key"
			moves++
		}
		specPaths[fullPath] = struct{}{}
	}
	if moves != 6 {
		t.Errorf("OpenAPI lists %d order state moves, want the 6 gofastr.yml declares", moves)
	}

	if missing, stale := routeSetDifference(livePaths, specPaths), routeSetDifference(specPaths, livePaths); len(missing) > 0 || len(stale) > 0 {
		t.Fatalf("OpenAPI paths do not match live prefixed entity routes\nmissing from spec: %v\nnot live: %v", missing, stale)
	}
}

func mcpCallToolText(t *testing.T, client *http.Client, base string, id int, name string, arguments map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	})
	if err != nil {
		t.Fatalf("encode MCP %s call: %v", name, err)
	}
	code, body := request(t, client, http.MethodPost, base+"/mcp", string(payload))
	if code != http.StatusOK {
		t.Fatalf("authenticated MCP %s = %d; body=%.500s", name, code, body)
	}
	var response struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode MCP %s response: %v\n%.500s", name, err, body)
	}
	if response.Error != nil {
		t.Fatalf("MCP %s error: %s", name, response.Error.Message)
	}
	if response.Result.IsError {
		t.Fatalf("MCP %s returned an error result: %.500s", name, body)
	}
	if len(response.Result.Content) == 0 || response.Result.Content[0].Text == "" {
		t.Fatalf("MCP %s returned no text content: %.500s", name, body)
	}
	return response.Result.Content[0].Text
}

func normalizeRouteParams(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if len(part) >= 2 && part[0] == '{' && part[len(part)-1] == '}' {
			parts[i] = ":" + part[1:len(part)-1]
		}
	}
	return strings.Join(parts, "/")
}

func routeSetDifference(left, right map[string]struct{}) []string {
	diff := make([]string, 0)
	for path := range left {
		if _, ok := right[path]; !ok {
			diff = append(diff, path)
		}
	}
	sort.Strings(diff)
	return diff
}

// request performs an HTTP call and returns status + body without failing
// the test on 4xx/5xx, callers assert on the status themselves.
func request(t *testing.T, client *http.Client, method, url, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func httpStatus(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func httpGet(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func httpPost(t *testing.T, url, body string) string {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		t.Fatalf("POST %s = %d; body=%s", url, resp.StatusCode, string(got))
	}
	return fmt.Sprintf("%s", got)
}
