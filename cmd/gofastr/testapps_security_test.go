package main

//gofastr:test-reads internal/testapps/real-estate/gofastr.yml
//gofastr:test-reads internal/testapps/lms/gofastr.yml
//gofastr:test-reads internal/testapps/portfolio/gofastr.yml

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func realEstateApp(t *testing.T) (*framework.App, *sql.DB) {
	t.Helper()
	spec, err := appspec.LoadAppSpec("../../internal/testapps/real-estate/gofastr.yml")
	if err != nil {
		t.Fatal(err)
	}
	database := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(database))
	for _, declaration := range spec.Entities {
		config, err := declaration.Config()
		if err != nil {
			t.Fatal(err)
		}
		app.Entity(declaration.Name, config)
	}
	if err := framework.AutoMigrate(database, app.Registry); err != nil {
		t.Fatal(err)
	}
	return app, database
}

func listingID(index int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", index) }

func getAs(app *framework.App, caller context.Context, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(caller)
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

func postAs(app *framework.App, ctx context.Context, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

func TestStaffScreensRequireLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/real-estate/gofastr.yml")
	binary, directory := exampleTree(t, "../../internal/testapps/real-estate/gofastr.yml", "real-estate")
	base, _, _ := bootGeneratedApp(t, "real-estate", binary, directory)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/agents", "/tours", "/inquiries", "/properties"} {
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if path == "/properties" {
			if resp.StatusCode != http.StatusOK {
				t.Errorf("public catalog = %d; want 200", resp.StatusCode)
			}
			continue
		}
		loc, err := resp.Location()
		if err != nil || loc.Path != "/login" || (resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther) {
			t.Errorf("anonymous %s = %d, Location=%q, %v; want login redirect", path, resp.StatusCode, resp.Header.Get("Location"), err)
		}
		assertScreenServesNoRows(t, "real-estate", base, path[1:])
	}
}

type leadForm struct {
	path, base, staffState, move, moved string
}

func TestVisitorCannotSetLeadStatus(t *testing.T) {
	t.Parallel()
	app, database := realEstateApp(t)
	const property = "00000000-0000-4000-8000-000000000001"
	if _, err := database.Exec(`INSERT INTO properties (id, title, slug, property_type, listing_type, price, location, city, status) VALUES (?, 'Home', 'home', 'house', 'sale', 1, 'Test location', 'Test city', 'active')`, property); err != nil {
		t.Fatal(err)
	}
	leads := []leadForm{
		{"/tours", `"property_id":"` + property + `","visitor_name":"V","visitor_email":"v@x.dev","scheduled_at":"2026-12-03T10:00:00Z"`, "confirmed", "confirm", "confirmed"},
		{"/inquiries", `"property_id":"` + property + `","name":"V","email":"v@x.dev","message":"Hi"`, "converted", "contact", "contacted"},
	}
	policy := access.NewRolePolicy()
	for _, perm := range []access.Permission{"tours:read", "tours:write", "inquiries:read", "inquiries:write"} {
		if err := policy.Grant("staff", perm); err != nil {
			t.Fatal(err)
		}
	}
	staff := access.WithRoles(access.WithPolicy(handler.SetUser(context.Background(), map[string]any{"id": "agent"}), policy), []string{"staff"})
	for _, lead := range leads {
		t.Run(strings.TrimPrefix(lead.path, "/"), func(t *testing.T) {
			checkLeadStatusIsStaffOnly(t, app, staff, lead)
		})
	}
}

func checkLeadStatusIsStaffOnly(t *testing.T, app *framework.App, staff context.Context, lead leadForm) {
	t.Helper()
	if resp := postAs(app, context.Background(), lead.path, "{"+lead.base+`,"status":"`+lead.staffState+`"}`); resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("anonymous create with status %q = %d; want 422", lead.staffState, resp.Code)
	}
	resp := postAs(app, context.Background(), lead.path, "{"+lead.base+"}")
	if resp.Code != http.StatusCreated {
		t.Fatalf("anonymous create = %d; want 201: %s", resp.Code, resp.Body.String())
	}
	var created struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id, _ := created.Data["id"].(string)
	if id == "" {
		t.Fatalf("no id in %s", resp.Body.String())
	}
	moved := postAs(app, staff, lead.path+"/"+id+"/transitions/"+lead.move, "")
	if moved.Code != http.StatusOK || !strings.Contains(moved.Body.String(), `"`+lead.moved+`"`) {
		t.Fatalf("staff %s = %d: %s, want %q", lead.move, moved.Code, moved.Body.String(), lead.moved)
	}
}

func TestPublicListingsOnlyActive(t *testing.T) {
	t.Parallel()
	app, database := realEstateApp(t)
	statuses := []string{"draft", "active", "pending", "sold", "rented", "withdrawn"}
	for index, status := range statuses {
		if _, err := database.Exec(`INSERT INTO properties (id, title, slug, property_type, listing_type, price, location, city, status) VALUES (?, ?, ?, 'house', 'sale', 1, 'Test location', 'Test city', ?)`, listingID(index), status, status, status); err != nil {
			t.Fatal(err)
		}
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("staff", "properties:write"); err != nil {
		t.Fatal(err)
	}
	reader := handler.SetUser(context.Background(), map[string]any{"id": "reader"})
	staff := access.WithRoles(access.WithPolicy(reader, policy), []string{"staff"})
	for name, caller := range map[string]context.Context{"anonymous": context.Background(), "reader": reader, "staff": staff} {
		t.Run(name, func(t *testing.T) { checkListingVisibility(t, app, name, caller, statuses) })
	}
}

func checkListingVisibility(t *testing.T, app *framework.App, name string, caller context.Context, statuses []string) {
	t.Helper()
	resp := getAs(app, caller, "/properties")
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &env); err != nil || resp.Code != http.StatusOK {
		t.Fatalf("list = %d (%v)", resp.Code, err)
	}
	want := 1
	if name == "staff" {
		want = len(statuses)
	}
	if len(env.Data) != want {
		t.Errorf("%s sees %d listings; want %d", name, len(env.Data), want)
	}
	for index, status := range statuses {
		r := getAs(app, caller, "/properties/"+listingID(index))
		wantCode := http.StatusNotFound
		if name == "staff" || status == "active" {
			wantCode = http.StatusOK
		}
		if r.Code != wantCode {
			t.Errorf("%s reads %s = %d; want %d", name, status, r.Code, wantCode)
		}
	}
}

func registerAndLoginApp(t *testing.T, baseURL, email string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	creds := fmt.Sprintf(`{"email":%q,"password":"str0ng-passphrase"}`, email)
	for _, path := range []string{"/auth/register", "/auth/login"} {
		resp, err := client.Post(baseURL+path, "application/json", strings.NewReader(creds))
		if err != nil {
			t.Fatalf("%s %s: %v", path, email, err)
		}
		out, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s %s = %d: %s", path, email, resp.StatusCode, out)
		}
	}
	return client
}

func appAPIJSON(t *testing.T, client *http.Client, baseURL, method, path, body string) (int, map[string]any, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, baseURL+path, rd)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, string(raw)
}

func firstSeedID(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	var id string
	if err := db.QueryRow("SELECT id FROM " + table + " LIMIT 1").Scan(&id); err != nil {
		t.Fatalf("seed id for %s: %v", table, err)
	}
	return id
}

func extractRowID(row map[string]any) string {
	if row == nil {
		return ""
	}
	if data, ok := row["data"].(map[string]any); ok {
		row = data
	}
	switch id := row["id"].(type) {
	case float64:
		return fmt.Sprintf("%.0f", id)
	case string:
		return id
	}
	return ""
}

func lmsPostRecord(t *testing.T, client *http.Client, baseURL, path, body string, appOut *clitest.SyncBuffer) map[string]any {
	t.Helper()
	code, m, raw := appAPIJSON(t, client, baseURL, http.MethodPost, path, body)
	if code == http.StatusForbidden || code == http.StatusUnauthorized {
		return nil
	}
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("POST %s = %d: %s\n%s", path, code, raw, appOut.String())
	}
	return m
}

func TestLmsGatesStudentRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/lms/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/lms/gofastr.yml", "lms")
	baseURL, appOut, bootDBPath := bootGeneratedApp(t, "lms", bin, appDir)
	registrar := registerAndLoginApp(t, baseURL, "registrar@learnhub.test")
	bootDB, err := sql.Open("sqlite3", "file:"+bootDBPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bootDB.Close() })
	studentID, courseID, lessonID := firstSeedID(t, bootDB, "students"), firstSeedID(t, bootDB, "courses"), firstSeedID(t, bootDB, "lessons")

	enrollment := lmsPostRecord(t, registrar, baseURL, "/api/enrollments", fmt.Sprintf(`{"student_id":%q,"course_id":%q,"status":"active"}`, studentID, courseID), appOut)
	progress := lmsPostRecord(t, registrar, baseURL, "/api/progress", fmt.Sprintf(`{"student_id":%q,"lesson_id":%q,"status":"in_progress","score":95,"notes":"instructor notes"}`, studentID, lessonID), appOut)
	certificate := lmsPostRecord(t, registrar, baseURL, "/api/certificates", fmt.Sprintf(`{"student_id":%q,"course_id":%q,"enrollment_id":%q,"final_score":95}`, studentID, courseID, extractRowID(enrollment)), appOut)

	stranger := registerAndLoginApp(t, baseURL, "stranger@learnhub.test")
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodGet, "/api/enrollments", ""); code == http.StatusOK && (strings.Contains(raw, "studentId") || strings.Contains(raw, "student_id")) {
		t.Errorf("stranger GET /api/enrollments = 200 with rows: %s", clitest.Truncate(raw, 200))
	}
	if pid := extractRowID(progress); pid != "" {
		if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodPatch, "/api/progress/"+pid, `{"score":0,"notes":"rewritten"}`); code == http.StatusOK {
			t.Errorf("stranger PATCH /api/progress/%s = 200: %s", pid, clitest.Truncate(raw, 200))
		}
	}
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodGet, "/api/certificates", ""); code == http.StatusOK && (strings.Contains(raw, "code") || extractRowID(certificate) != "") {
		t.Errorf("stranger GET /api/certificates = 200 with rows: %s", clitest.Truncate(raw, 200))
	}
}

func checkLmsMCPCreateGated(t *testing.T, baseURL, moduleID string, appOut *clitest.SyncBuffer) {
	t.Helper()
	initPayload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"lessons-red","version":"0"}}}`
	if icode, ibody := postMCP(t, baseURL, initPayload); icode != http.StatusOK || !strings.Contains(ibody, `"result"`) {
		t.Fatalf("POST /mcp initialize = %d: %s\n%s", icode, ibody, appOut.String())
	}
	const mcpTitle = "red-mcp-lesson"
	callPayload := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lessons_create","arguments":{"title":%q,"module_id":%q,"lesson_type":"text","status":"published"}}}`, mcpTitle, moduleID)
	ccode, cbody := postMCP(t, baseURL, callPayload)
	if ccode != http.StatusOK {
		t.Fatalf("POST /mcp tools/call = %d: %s", ccode, cbody)
	}
	var env struct {
		Error  *struct{ Message string } `json:"error"`
		Result struct {
			Content []struct {
				Text    string `json:"text"`
				IsError bool   `json:"isError"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(cbody), &env); err != nil {
		t.Fatalf("decode tools/call: %v", err)
	}
	failure := ""
	if env.Error != nil {
		failure = env.Error.Message
	}
	for _, c := range env.Result.Content {
		if c.IsError {
			failure += " " + c.Text
		}
	}
	refused := isAuthRefusal(failure)
	if !refused && strings.Contains(failure, `tool "lessons_create" not found`) {
		if _, lbody := postMCP(t, baseURL, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{}}`); !strings.Contains(lbody, `"lessons_list"`) {
			t.Fatalf("tools/list missing lessons_list: %s", clitest.Truncate(lbody, 400))
		}
		refused = true
	}
	if !refused {
		t.Errorf("SECURITY: [lessons-create-ungated] MCP lessons_create not auth-refused (%q): %s", failure, clitest.Truncate(cbody, 200))
	}
	if gcode, _, grow := appAPIJSON(t, &http.Client{}, baseURL, http.MethodGet, "/api/lessons", ""); gcode == http.StatusOK && strings.Contains(grow, mcpTitle) {
		t.Errorf("SECURITY: [lessons-create-ungated] MCP lesson persisted")
	}
}

func isAuthRefusal(msg string) bool {
	for _, tok := range []string{"status 401", "status 403", "authentication required", "missing permission", "access denied"} {
		if strings.Contains(msg, tok) {
			return true
		}
	}
	return false
}

func TestLmsLessonsRedCreateGated(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/lms/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/lms/gofastr.yml", "lms")
	baseURL, appOut, bootDBPath := bootGeneratedApp(t, "lms", bin, appDir)
	bootDB, err := sql.Open("sqlite3", "file:"+bootDBPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bootDB.Close() })
	moduleID, lessonID := firstSeedID(t, bootDB, "modules"), firstSeedID(t, bootDB, "lessons")
	lessonBody := func(title string) string {
		return fmt.Sprintf(`{"title":%q,"module_id":%q,"lesson_type":"text","status":"published"}`, title, moduleID)
	}
	anon := &http.Client{}
	const anonTitle = "red-anon-lesson"
	if code, _, raw := appAPIJSON(t, anon, baseURL, http.MethodPost, "/api/lessons", lessonBody(anonTitle)); code < http.StatusUnauthorized {
		t.Errorf("SECURITY: [lessons-create-ungated] anon POST /api/lessons = %d: %s", code, clitest.Truncate(raw, 200))
	}
	if gcode, _, grow := appAPIJSON(t, anon, baseURL, http.MethodGet, "/api/lessons", ""); gcode == http.StatusOK && strings.Contains(grow, anonTitle) {
		t.Errorf("SECURITY: [lessons-create-ungated] anon lesson persisted")
	}
	stranger := registerAndLoginApp(t, baseURL, "stranger@learnhub.test")
	if code, _, raw := appAPIJSON(t, stranger, baseURL, http.MethodPost, "/api/lessons", lessonBody("red-stranger-lesson")); code < http.StatusUnauthorized {
		t.Errorf("SECURITY: [lessons-create-ungated] stranger POST /api/lessons = %d: %s", code, clitest.Truncate(raw, 200))
	}
	checkLmsMCPCreateGated(t, baseURL, moduleID, appOut)
	if code, _, _ := appAPIJSON(t, anon, baseURL, http.MethodPost, "/api/courses", `{"title":"red-contrast","topic":"x","level":"beginner","price":0,"status":"published"}`); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("contrast: anon POST /api/courses = %d", code)
	}
	for _, leg := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/lessons/" + lessonID, `{"title":"red-patch"}`},
		{http.MethodDelete, "/api/lessons/" + lessonID, ""},
	} {
		if code, _, _ := appAPIJSON(t, anon, baseURL, leg.method, leg.path, leg.body); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Fatalf("contrast: anon %s %s = %d", leg.method, leg.path, code)
		}
	}
	if code, _, _ := appAPIJSON(t, anon, baseURL, http.MethodGet, "/api/modules", ""); code != http.StatusOK {
		t.Fatalf("contrast: anon GET /api/modules = %d", code)
	}
}

func apiRows(t *testing.T, c *http.Client, baseURL, table string) []map[string]any {
	t.Helper()
	resp, err := c.Get(baseURL + "/api/" + table)
	if err != nil {
		t.Fatalf("GET /api/%s: %v", table, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/%s = %d, want 200", table, resp.StatusCode)
	}
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode /api/%s: %v", table, err)
	}
	return env.Data
}

func hasRowMatch(rows []map[string]any, key string, val any) bool {
	for _, r := range rows {
		if r[key] == val {
			return true
		}
	}
	return false
}

func TestExampleReadScopeBoots(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "internal/testapps/portfolio/gofastr.yml")
	bin, appDir := exampleTree(t, "../../internal/testapps/portfolio/gofastr.yml", "portfolio")
	baseURL, _, _ := bootGeneratedApp(t, "portfolio", bin, appDir)
	getPage := func(path string) string {
		code, _, body := appAPIJSON(t, http.DefaultClient, baseURL, http.MethodGet, path, "")
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, code)
		}
		return body
	}
	home := getPage("/")
	if strings.Contains(home, "Analytics Dashboard") || !strings.Contains(home, "Task Manager CLI") {
		t.Error("home featured list pin broken")
	}
	if !strings.Contains(getPage("/projects"), "Analytics Dashboard") {
		t.Error("/projects lost unfeatured project")
	}
	anonPosts := apiRows(t, http.DefaultClient, baseURL, "posts")
	if len(anonPosts) == 0 || hasRowMatch(anonPosts, "status", "draft") {
		t.Errorf("anon /api/posts invalid: %d rows", len(anonPosts))
	}
	anonTest := apiRows(t, http.DefaultClient, baseURL, "testimonials")
	if len(anonTest) == 0 || hasRowMatch(anonTest, "approved", false) {
		t.Errorf("anon /api/testimonials invalid: %d rows", len(anonTest))
	}
	client := registerAndLoginApp(t, baseURL, "readscope@example.com")
	if !hasRowMatch(apiRows(t, client, baseURL, "posts"), "status", "draft") {
		t.Error("signed-in /api/posts missing draft post")
	}
	if !hasRowMatch(apiRows(t, client, baseURL, "testimonials"), "approved", false) {
		t.Error("signed-in /api/testimonials missing unapproved testimonial")
	}
}
