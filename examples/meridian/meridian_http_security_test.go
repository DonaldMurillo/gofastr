package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
)

func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("-short: builds and boots the binary")
	}
}

// e2eAnyPort has the server take a free port itself. A port picked here and
// handed over can go to another process in between.
const e2eAnyPort = "127.0.0.1:0"

// e2eListening is the base URL srv prints below its own PID once it listens,
// or "" before that.
func e2eListening(srv *exec.Cmd) string {
	data, _ := os.ReadFile(srv.Stdout.(*os.File).Name())
	_, own, _ := strings.Cut(string(data), "PID: "+strconv.Itoa(srv.Process.Pid)+"\n")
	_, rest, _ := strings.Cut(own, "Listening: ")
	base, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(base)
}

// e2eWaitReady waits until srv answers and returns its base URL.
func e2eWaitReady(t *testing.T, srv *exec.Cmd) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if base := e2eListening(srv); base != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if r, err := http.DefaultClient.Do(req); err == nil {
				r.Body.Close()
				return base
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("server did not become ready")
	return ""
}

func e2eDo(t *testing.T, client *http.Client, method, u, body string) (int, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer r.Body.Close()
	bb, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(bb)
}

var e2eIDRe = regexp.MustCompile(`"id"\s*:\s*"([^"]+)"`)

func e2eExtractID(body string) string {
	if m := e2eIDRe.FindStringSubmatch(body); len(m) == 2 {
		return m[1]
	}
	return ""
}

func checkE2EPublicScreens(t *testing.T, base string) {
	t.Helper()
	if code, body := e2eDo(t, http.DefaultClient, "GET", base+"/", ""); code != http.StatusOK || !strings.Contains(body, "Meridian") {
		t.Errorf("home page = %d, missing brand", code)
	}
	for _, p := range []string{"/", "/pricing", "/about", "/terms", "/privacy", "/login", "/signup"} {
		if code, body := e2eDo(t, http.DefaultClient, "GET", base+p, ""); code != http.StatusOK || len(body) < 120 {
			t.Errorf("public screen %s = %d (%d bytes)", p, code, len(body))
		}
	}
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, p := range []string{"/app", "/app/customers", "/app/invoices", "/app/subscriptions", "/app/customers/create", "/app/invoices/create", "/app/subscriptions/create"} {
		if r, err := noRedir.Get(base + p); err == nil {
			r.Body.Close()
			if r.StatusCode != http.StatusSeeOther {
				t.Errorf("gated %s anon = %d, want 303", p, r.StatusCode)
			}
		}
	}
}

func assertContainsAll(t *testing.T, label, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %s", label, want)
		}
	}
}

func checkE2ERedirect(t *testing.T, noRedir *http.Client, url string, wantCode int, wantLoc string, exact bool) {
	t.Helper()
	r, err := noRedir.Get(url)
	if err != nil {
		return
	}
	r.Body.Close()
	loc := r.Header.Get("Location")
	locOK := (exact && loc == wantLoc) || (!exact && strings.HasPrefix(loc, wantLoc))
	if r.StatusCode != wantCode || !locOK {
		t.Errorf("GET %s = %d -> %q, want %d -> %q", url, r.StatusCode, loc, wantCode, wantLoc)
	}
}

func checkE2ELocaleScreens(t *testing.T, base string) {
	t.Helper()
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if code, body := e2eDo(t, http.DefaultClient, "GET", base+"/es/pricing", ""); code != http.StatusOK {
		t.Errorf("/es/pricing = %d, want 200", code)
	} else {
		assertContainsAll(t, "/es/pricing", body,
			"Contactar con ventas", `href="/es/about"`, `hreflang="es"`, `hreflang="x-default"`,
			`href="/pricing" hreflang="en" lang="en" rel="alternate"`, ">Idioma<", ">Español<")
	}
	checkE2ERedirect(t, noRedir, base+"/en/pricing", http.StatusPermanentRedirect, "/pricing", true)
	checkE2ERedirect(t, noRedir, base+"/es/app", http.StatusSeeOther, "/es/login", false)
	if _, body := e2eDo(t, http.DefaultClient, "GET", base+"/sitemap.xml", ""); !strings.Contains(body, "/es/pricing</loc>") {
		t.Errorf("sitemap lacks /es/pricing")
	}
	if _, body := e2eDo(t, http.DefaultClient, "GET", base+"/robots.txt", ""); !strings.Contains(body, "Disallow: /es/app\n") {
		t.Errorf("robots.txt lacks Disallow: /es/app")
	}
}

func checkE2ECustomerCRUD(t *testing.T, client *http.Client, base string) {
	t.Helper()
	code, body := e2eDo(t, client, "POST", base+"/api/customers", `{"name": "e2e-name", "email": "e2e-email@example.com"}`)
	if code != http.StatusCreated {
		t.Fatalf("create customers = %d: %s", code, body)
	}
	id := e2eExtractID(body)
	if id == "" {
		t.Fatalf("no id in create response: %s", body)
	}
	if code, body := e2eDo(t, client, "GET", base+"/app/customers/create", ""); code != http.StatusOK || !strings.Contains(body, "<form") {
		t.Errorf("create form = %d", code)
	}
	if code, body := e2eDo(t, client, "GET", base+"/app/customers/"+id, ""); code != http.StatusOK || !strings.Contains(body, "e2e-name") || !strings.Contains(body, "<form") || !strings.Contains(body, `value="e2e-name"`) {
		t.Errorf("record page = %d", code)
	}
	if code, _ := e2eDo(t, client, "GET", base+"/app/customers/"+id+"/edit", ""); code != http.StatusNotFound {
		t.Errorf("GET /edit = %d, want 404", code)
	}
	if code, body := e2eDo(t, client, "PUT", base+"/api/customers/"+id, `{"name": "e2e-updated"}`); code/100 != 2 {
		t.Errorf("update = %d: %s", code, body)
	}
	if code, _ := e2eDo(t, client, "DELETE", base+"/api/customers/"+id, ""); code/100 != 2 {
		t.Errorf("delete = %d", code)
	}
	if code, _ := e2eDo(t, client, "GET", base+"/api/customers/"+id, ""); code != http.StatusNotFound {
		t.Errorf("get deleted = %d, want 404", code)
	}
	if code, _ := e2eDo(t, http.DefaultClient, "POST", base+"/api/customers", `{"name": "e2e-name", "email": "e2e-email@example.com"}`); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("anonymous write = %d, want 401/403", code)
	}
}

func checkE2EAuthedCRUD(t *testing.T, base, adminPass string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Path == "/login" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	if _, err := client.PostForm(base+"/auth/login", url.Values{"email": {"admin@meridian.dev"}, "password": {adminPass}}); err != nil {
		t.Fatalf("login: %v", err)
	}
	for _, p := range []string{"/app", "/app/customers", "/app/invoices", "/app/subscriptions", "/app/customers/create", "/app/invoices/create", "/app/subscriptions/create"} {
		if code, body := e2eDo(t, client, "GET", base+p, ""); code != http.StatusOK || len(body) < 120 {
			t.Errorf("authed screen %s = %d (%d bytes)", p, code, len(body))
		}
	}
	checkE2ECustomerCRUD(t, client, base)
}

func TestE2E(t *testing.T) {
	skipShort(t)
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	adminPass := os.Getenv("ADMIN_SEED_PASSWORD")
	if adminPass == "" {
		adminPass = "e2e-seed-admin-pw"
		t.Setenv("ADMIN_SEED_PASSWORD", adminPass)
	}
	base := e2eBootApp(t)
	checkE2EPublicScreens(t, base)
	checkE2ELocaleScreens(t, base)
	checkE2EAuthedCRUD(t, base, adminPass)
}

func bearerDo(t *testing.T, base, token, method, path, payload string) (int, string) {
	t.Helper()
	var rdr io.Reader
	if payload != "" {
		rdr = strings.NewReader(payload)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMeridianTokenAuth(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	session := plansGateAdmin(t, base)
	code, body := e2eDo(t, session, "POST", base+"/auth/tokens", `{"name":"cli-e2e","scopes":["customers:*"]}`)
	if code < 200 || code >= 300 {
		t.Fatalf("mint token = %d: %s", code, body)
	}
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &minted); err != nil || !strings.HasPrefix(minted.Token, "gfsk_") {
		t.Fatalf("mint response missing token: %v %s", err, body)
	}
	if code, body = bearerDo(t, base, minted.Token, "POST", "/api/customers", `{"name":"token-made","email":"token@example.com"}`); code != http.StatusCreated {
		t.Fatalf("bearer create = %d: %s", code, body)
	}
	if code, body = bearerDo(t, base, minted.Token, "GET", "/api/customers", ""); code != http.StatusOK || !strings.Contains(body, "token-made") {
		t.Fatalf("bearer list = %d: %s", code, body)
	}
	if code, _ = bearerDo(t, base, minted.Token, "GET", "/api/invoices", ""); code != http.StatusForbidden {
		t.Fatalf("customers token on invoices = %d, want 403", code)
	}
	if code, _ = bearerDo(t, base, minted.Token, "POST", "/api/plans", `{"name":"evil"}`); code != http.StatusForbidden {
		t.Fatalf("customers token on plans = %d, want 403", code)
	}
	if code, _ := e2eDo(t, http.DefaultClient, "GET", base+"/api/customers", ""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous list = %d, want 401", code)
	}
	if code, _ = bearerDo(t, base, minted.Token, "POST", "/auth/tokens", `{"name":"evil","scopes":["*:*"]}`); code != http.StatusUnauthorized {
		t.Fatalf("token-auth mint = %d, want 401", code)
	}
}

func plansGateUser(t *testing.T, base, email string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	if code, body := e2eDo(t, client, "POST", base+"/auth/register", `{"email":"`+email+`","password":"plans-gate-pass-123"}`); code >= 400 {
		t.Fatalf("register %s = %d: %s", email, code, body)
	}
	if _, err := client.PostForm(base+"/auth/login", url.Values{"email": {email}, "password": {"plans-gate-pass-123"}}); err != nil {
		t.Fatalf("login: %v", err)
	}
	return client
}

func plansGateAdmin(t *testing.T, base string) *http.Client {
	t.Helper()
	adminPass := os.Getenv("ADMIN_SEED_PASSWORD")
	if adminPass == "" {
		t.Fatal("ADMIN_SEED_PASSWORD not set")
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	if _, err := client.PostForm(base+"/auth/login", url.Values{"email": {"admin@meridian.dev"}, "password": {adminPass}}); err != nil {
		t.Fatalf("admin login: %v", err)
	}
	return client
}

func plansGatePro(t *testing.T, client *http.Client, base string) map[string]any {
	t.Helper()
	code, body := e2eDo(t, client, "GET", base+"/api/plans", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/plans = %d: %s", code, body)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode plans: %v", err)
	}
	for _, row := range list.Data {
		if row["slug"] == "pro" {
			return row
		}
	}
	t.Fatalf("seeded pro plan not found")
	return nil
}

func ownerUniqueCreate(t *testing.T, who string, client *http.Client, base, path, body string) string {
	t.Helper()
	code, resp := e2eDo(t, client, "POST", base+path, body)
	if code != http.StatusCreated {
		t.Errorf("SECURITY: [meridian-owner-unique-global] %s POST %s = %d: %s", who, path, code, resp)
		return ""
	}
	return e2eExtractID(resp)
}

func ownerUniqueCount(t *testing.T, client *http.Client, base, path string) int {
	t.Helper()
	code, body := e2eDo(t, client, "GET", base+path, "")
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, code, body)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return len(list.Data)
}

func TestOwnersShareUniqueValues(t *testing.T) {
	skipShort(t)
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	base := e2eBootApp(t)
	alice, bob := plansGateUser(t, base, "alice@ownerunique.example"), plansGateUser(t, base, "bob@ownerunique.example")
	const customer = `{"name":"Shared Dup","email":"shared-dup@corp.test"}`
	aliceCust := ownerUniqueCreate(t, "alice", alice, base, "/api/customers", customer)
	bobCust := ownerUniqueCreate(t, "bob", bob, base, "/api/customers", customer)
	if code, _ := e2eDo(t, alice, "POST", base+"/api/customers", customer); code != http.StatusConflict {
		t.Errorf("alice duplicate email = %d, want 409", code)
	}
	if aliceCust == "" || bobCust == "" {
		return
	}
	for who, c := range map[string]*http.Client{"alice": alice, "bob": bob} {
		if n := ownerUniqueCount(t, c, base, "/api/customers"); n != 1 {
			t.Errorf("%s sees %d customers, want 1", who, n)
		}
	}
	inv := func(cid string) string { return `{"customer_id":"` + cid + `","number":"INV-SHARED-1","amount":"10"}` }
	ownerUniqueCreate(t, "alice", alice, base, "/api/invoices", inv(aliceCust))
	ownerUniqueCreate(t, "bob", bob, base, "/api/invoices", inv(bobCust))
	if code, _ := e2eDo(t, bob, "POST", base+"/api/invoices", inv(bobCust)); code != http.StatusConflict {
		t.Errorf("bob duplicate invoice = %d, want 409", code)
	}
}

func TestPlansGateSessionWriteRefused(t *testing.T) {
	skipShort(t)
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	base := e2eBootApp(t)
	pleb := plansGateUser(t, base, "pleb@plansgate.example")
	proID, _ := plansGatePro(t, pleb, base)["id"].(string)
	if proID == "" {
		t.Fatal("pro plan missing id")
	}
	if code, body := e2eDo(t, pleb, "PUT", base+"/api/plans/"+proID, `{"name":"tampered"}`); code < http.StatusForbidden {
		t.Errorf("SECURITY: plain-session PUT /api/plans/%s = %d: %s", proID, code, body)
	}
	code, body := e2eDo(t, pleb, "GET", base+"/api/plans/"+proID, "")
	var after struct {
		Data struct {
			Name  string `json:"name"`
			Price any    `json:"price"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &after) != nil || after.Data.Name != "Pro" || !strings.Contains(fmt.Sprint(after.Data.Price), "99") {
		t.Fatalf("plan mutated or unreadable (%d): %s", code, body)
	}
	if code, _ := e2eDo(t, pleb, "POST", base+"/api/plans", `{"name":"evil","slug":"evil-plan","price":"1"}`); code < http.StatusForbidden {
		t.Errorf("SECURITY: plain-session POST /api/plans = %d", code)
	}
	admin := plansGateAdmin(t, base)
	code, body = e2eDo(t, admin, "POST", base+"/api/plans", `{"name":"doomed","slug":"doomed-plan","price":"1"}`)
	doomedID := e2eExtractID(body)
	if code != http.StatusCreated || doomedID == "" {
		t.Fatalf("admin create doomed = %d: %s", code, body)
	}
	if code, _ := e2eDo(t, pleb, "DELETE", base+"/api/plans/"+doomedID, ""); code < http.StatusForbidden {
		t.Errorf("SECURITY: plain-session DELETE /api/plans/%s = %d", doomedID, code)
	}
	if code, body := e2eDo(t, admin, "PUT", base+"/api/plans/"+proID, `{"name":"admin-contrast"}`); code/100 != 2 {
		t.Errorf("admin PUT = %d: %s", code, body)
	}
}

func TestPlansGateMCPWriteRefused(t *testing.T) {
	skipShort(t)
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	base := e2eBootApp(t)
	pleb := plansGateUser(t, base, "mcppleb@plansgate.example")
	proID, _ := plansGatePro(t, pleb, base)["id"].(string)
	payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"plans_update","arguments":{"id":%q,"name":"tampered"}}}`, proID)
	code, body := e2eDo(t, pleb, "POST", base+"/mcp", payload)
	var resp struct {
		Error  *struct{ Message string } `json:"error"`
		Result *struct{ IsError bool }   `json:"result"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	if code < http.StatusBadRequest && resp.Error == nil && (resp.Result == nil || !resp.Result.IsError) {
		t.Errorf("SECURITY: MCP plans_update by plain session succeeded (%d): %s", code, body)
	}
	code, body = e2eDo(t, pleb, "GET", base+"/api/plans/"+proID, "")
	var after struct {
		Data struct{ Name string } `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &after) != nil || after.Data.Name != "Pro" {
		t.Errorf("SECURITY: MCP plans_update mutated plan (%d): %s", code, body)
	}
}

func webhookScreenDo(t *testing.T, c *http.Client, method, u, body string, form bool, header ...string) (*http.Response, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if form {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	noFollow := *c
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var (
	webhookSecretRe = regexp.MustCompile(`whsec_[A-Za-z0-9_-]+`)
	webhookIDRe     = regexp.MustCompile(`/app/webhooks\?webhook=([^"&]+)`)
)

func webhookCreated(t *testing.T, who, body string) (secret, id string) {
	t.Helper()
	secret, m := webhookSecretRe.FindString(body), webhookIDRe.FindStringSubmatch(body)
	if secret == "" || len(m) != 2 {
		t.Fatalf("%s create missing secret/id:\n%s", who, body)
	}
	id, err := url.QueryUnescape(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return secret, id
}

type webhookState struct {
	found, paused  bool
	oldSecretUntil string
	deliveries     []string
}

func (s webhookState) same(o webhookState) bool {
	return s.found == o.found && s.paused == o.paused && s.oldSecretUntil == o.oldSecretUntil &&
		strings.Join(s.deliveries, ",") == strings.Join(o.deliveries, ",")
}

func webhookStateOf(t *testing.T, c *http.Client, base, id string) webhookState {
	t.Helper()
	resp, body := webhookScreenDo(t, c, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false)
	if resp.StatusCode == http.StatusNotFound {
		return webhookState{}
	}
	var sub struct {
		Data struct {
			Paused         bool    `json:"paused"`
			OldSecretUntil *string `json:"oldSecretUntil"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &sub); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET webhook %s = %d (%v)", id, resp.StatusCode, err)
	}
	st := webhookState{found: true, paused: sub.Data.Paused}
	if sub.Data.OldSecretUntil != nil {
		st.oldSecretUntil = *sub.Data.OldSecretUntil
	}
	resp, body = webhookScreenDo(t, c, "GET", base+"/api/webhooks/"+url.PathEscape(id)+"/deliveries", "", false)
	var ds struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &ds); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET deliveries %s = %d (%v)", id, resp.StatusCode, err)
	}
	for _, d := range ds.Data {
		st.deliveries = append(st.deliveries, d.ID)
	}
	return st
}

func checkWebhooksScreenIsolation(t *testing.T, base, id string, alice, bob *http.Client) {
	t.Helper()
	resp, body := webhookScreenDo(t, bob, "GET", base+"/app/webhooks", "", false)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "hooks.example.com/alice") {
		t.Errorf("SECURITY: bob screen (%d) lists alice's webhook", resp.StatusCode)
	}
	resp, body = webhookScreenDo(t, bob, "GET", base+"/app/webhooks?webhook="+url.QueryEscape(id), "", false)
	if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "hooks.example.com/alice") {
		t.Errorf("SECURITY: bob detail = %d, want 404", resp.StatusCode)
	}
	for _, op := range []string{"pause", "resume", "test", "rotate", "delete", "deliveries/nope/replay"} {
		resp, body := webhookScreenDo(t, bob, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "{}", false)
		if resp.StatusCode != http.StatusNotFound || webhookSecretRe.MatchString(body) {
			t.Errorf("SECURITY: bob %s = %d, want 404", op, resp.StatusCode)
		}
	}
	if resp, body := webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"paused":false`) {
		t.Errorf("alice webhook after bob = %d: %s", resp.StatusCode, body)
	}
}

func checkWebhooksScreenNoJS(t *testing.T, base string, alice *http.Client) {
	t.Helper()
	for _, tc := range []struct{ rawURL, want string }{
		{"https://localhost/hook", "cannot take webhooks"},
		{"http://hooks.example.com/plain", "Use an https:// URL"},
	} {
		form := url.Values{"url": {tc.rawURL}, "events": {"entity.deleted"}}.Encode()
		if resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, tc.want) {
			t.Errorf("refused native create (%s) = %d, want 400 with %q", tc.rawURL, resp.StatusCode, tc.want)
		}
	}
	form := url.Values{"url": {"https://hooks.example.com/alice-nojs"}, "events": {"entity.deleted"}}.Encode()
	resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true)
	if resp.StatusCode != http.StatusCreated || !strings.Contains(body, "<html") {
		t.Fatalf("native create = %d", resp.StatusCode)
	}
	_, nojsID := webhookCreated(t, "alice (script off)", body)
	resp, _ = webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(nojsID)+"/pause", "", true)
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "result=paused") {
		t.Errorf("native pause = %d -> %q", resp.StatusCode, loc)
	}
}

func checkWebhooksScreenCSRF(t *testing.T, base, id string, alice *http.Client) {
	t.Helper()
	forged := []string{"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example.com"}
	form := url.Values{"url": {"https://evil.example.com/steal"}, "events": {"entity.created"}}.Encode()
	if resp, _ := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new", form, true, forged...); resp.StatusCode != http.StatusForbidden {
		t.Errorf("SECURITY: cross-site create = %d, want 403", resp.StatusCode)
	}
	if _, body := webhookScreenDo(t, alice, "GET", base+"/app/webhooks", "", false); strings.Contains(body, "evil.example.com") {
		t.Error("SECURITY: cross-site form post registered a webhook")
	}
	before := webhookStateOf(t, alice, base, id)
	if len(before.deliveries) == 0 {
		t.Fatal("alice webhook has no delivery to replay")
	}
	for _, op := range []string{"pause", "resume", "test", "rotate", "delete", "deliveries/" + url.PathEscape(before.deliveries[0]) + "/replay"} {
		if resp, _ := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "", true, forged...); resp.StatusCode != http.StatusForbidden {
			t.Errorf("SECURITY: cross-site %s = %d, want 403", op, resp.StatusCode)
		}
	}
	if after := webhookStateOf(t, alice, base, id); !after.same(before) {
		t.Errorf("SECURITY: refused cross-site posts mutated webhook: %+v vs %+v", after, before)
	}
}

func checkWebhooksScreenAnon(t *testing.T, base string) {
	t.Helper()
	resp, _ := webhookScreenDo(t, &http.Client{}, "GET", base+"/app/webhooks", "", false)
	if loc := resp.Header.Get("Location"); resp.StatusCode/100 != 3 || !strings.HasPrefix(loc, "/login") {
		t.Errorf("anon GET = %d -> %q", resp.StatusCode, loc)
	}
	if resp, _ := webhookScreenDo(t, &http.Client{}, "POST", base+"/app/webhooks/new", `{"url":"https://hooks.example.com/anon","events":["entity.created"]}`, false); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anon create = %d, want 401", resp.StatusCode)
	}
}

func checkWebhooksScreenSecretOnce(t *testing.T, base, id, secret string, alice *http.Client) {
	t.Helper()
	for _, p := range []string{"/app/webhooks", "/app/webhooks?webhook=" + url.QueryEscape(id)} {
		resp, body := webhookScreenDo(t, alice, "GET", base+p, "", false)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "https://hooks.example.com/alice") || strings.Contains(body, secret) || webhookSecretRe.MatchString(body) {
			t.Errorf("GET %s = %d (secret leaked or webhook missing)", p, resp.StatusCode)
		}
	}
}

func checkWebhooksScreenOps(t *testing.T, base, id, secret string, alice *http.Client) {
	t.Helper()
	do := func(op string, want int) string {
		resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/"+op, "{}", false)
		if resp.StatusCode != want {
			t.Fatalf("alice %s = %d, want %d: %s", op, resp.StatusCode, want, body)
		}
		return body
	}
	do("pause", http.StatusNoContent)
	if _, body := webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false); !strings.Contains(body, `"paused":true`) {
		t.Errorf("after pause: %s", body)
	}
	do("test", http.StatusConflict)
	do("resume", http.StatusNoContent)
	do("test", http.StatusNoContent)
	do("test", http.StatusTooManyRequests)
	if rotated := webhookSecretRe.FindString(do("rotate", http.StatusOK)); rotated == "" || rotated == secret {
		t.Errorf("rotate secret = %q", rotated)
	}
}

func TestWebhooksScreen(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	alice, bob := plansGateUser(t, base, "alice@webhooks.example"), plansGateUser(t, base, "bob@webhooks.example")
	t.Run("anonymous is sent to sign in", func(t *testing.T) { checkWebhooksScreenAnon(t, base) })

	if resp, body := webhookScreenDo(t, alice, "GET", base+"/app/webhooks", "", false); resp.StatusCode != http.StatusOK || !strings.Contains(body, "No webhooks yet") {
		t.Fatalf("empty Webhooks screen = %d", resp.StatusCode)
	}
	resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/new",
		`{"url":"https://hooks.example.com/alice","events":["entity.created","entity.updated"],"owner":"someone-else"}`, false)
	if resp.StatusCode != http.StatusCreated || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("alice create = %d ct=%s cc=%s", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
	}
	secret, id := webhookCreated(t, "alice", body)

	t.Run("the secret is shown once", func(t *testing.T) { checkWebhooksScreenSecretOnce(t, base, id, secret, alice) })
	t.Run("another user cannot see or act on it", func(t *testing.T) { checkWebhooksScreenIsolation(t, base, id, alice, bob) })
	t.Run("pause, resume, test and rotate", func(t *testing.T) { checkWebhooksScreenOps(t, base, id, secret, alice) })
	t.Run("script off", func(t *testing.T) { checkWebhooksScreenNoJS(t, base, alice) })
	t.Run("a cross-site form post is refused", func(t *testing.T) { checkWebhooksScreenCSRF(t, base, id, alice) })
	t.Run("delete", func(t *testing.T) {
		if resp, body := webhookScreenDo(t, alice, "POST", base+"/app/webhooks/"+url.PathEscape(id)+"/delete", "{}", false); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete = %d: %s", resp.StatusCode, body)
		}
		if resp, _ := webhookScreenDo(t, alice, "GET", base+"/api/webhooks/"+url.PathEscape(id), "", false); resp.StatusCode != http.StatusNotFound {
			t.Errorf("after delete = %d, want 404", resp.StatusCode)
		}
	})
}
