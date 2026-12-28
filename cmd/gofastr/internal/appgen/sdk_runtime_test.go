package appgen

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestSDKCursorTotalIsOptional(t *testing.T) {
	t.Parallel()
	_, block, ok := strings.Cut(dtsRuntimePrelude, "export interface CursorPage<T> {")
	if !ok {
		t.Fatal("client.d.ts declares no CursorPage")
	}
	block, _, _ = strings.Cut(block, "}")
	assertContains(t, block, "total?: number;")
	assertNotContains(t, block, "total: number;")
}

func TestSDKRefusesEntityTypeClash(t *testing.T) {
	t.Parallel()
	for _, tables := range [][]string{{"resource"}, {"client"}, {"cursor_page"}, {"order", "order_input"}} {
		decls := statesFixtureDecls()
		for _, table := range tables {
			decls = append(decls, framework.EntityDeclaration{
				Name: table, Table: table,
				Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}},
			})
		}
		_, err := buildSDKSpec(decls, &SdkOptions{})
		assertErrContains(t, err, strings.Join(tables, ","), "already declared by")
	}
	decls := statesFixtureDecls()
	for _, table := range []string{"order", "order_moves", "order_endpoints"} {
		decls = append(decls, framework.EntityDeclaration{
			Name: table, Table: table,
			Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}},
		})
	}
	if _, err := buildSDKSpec(decls, &SdkOptions{}); err != nil {
		t.Errorf("an order with no moves beside order_moves: %v", err)
	}
}

func bodyCapFixtureDecls() []framework.EntityDeclaration {
	crudOn, tsOff := true, false
	return []framework.EntityDeclaration{{
		Scope:      &framework.ScopeDeclaration{},
		Pagination: &framework.PaginationDeclaration{},
		Name:       "posts",
		Table:      "posts",
		Exposure:   &framework.ExposureDeclaration{CRUD: &crudOn},
		Timestamps: &tsOff,
		Fields:     []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
	}}
}

func TestEmittedClientBoundsEveryBodyDecode(t *testing.T) {
	t.Parallel()
	out := renderClient(bodyCapFixtureDecls())
	for i, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "resp.Body") {
			continue
		}
		if !strings.Contains(line, "io.LimitReader(resp.Body,") &&
			!strings.Contains(line, "bufio.NewScanner(resp.Body)") &&
			!strings.Contains(line, "resp.Body.Close()") {
			t.Errorf("emitted client touches resp.Body with no size bound (line %d):\n%s", i+1, strings.TrimSpace(line))
		}
	}
	assertNotContains(t, out, "io.ReadAll(resp.Body)", "json.NewDecoder(resp.Body)")
}

func TestEmittedClientDefaultRefusesRedirect(t *testing.T) {
	t.Parallel()
	assertContains(t, renderClient(bodyCapFixtureDecls()), "http.ErrUseLastResponse")
}

func writeSDKJSTempDir(t *testing.T, decls []framework.EntityDeclaration) string {
	t.Helper()
	spec := sdkSpec{
		App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
		Decls: decls, Entities: []cliEntity{buildEntityModel(decls[0], cliVerbs)},
	}
	dir := t.TempDir()
	for _, f := range renderSDKJSFiles(spec) {
		mustWriteFile(t, filepath.Join(dir, f.Name), f.Content)
	}
	return dir
}

const clientSSECapTest = `package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWatchBoundsEventData(t *testing.T) {
	const lines = 16
	piece := strings.Repeat("A", maxBodyBytes/lines-1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var b strings.Builder
		for _, tail := range []string{"A", "AA"} {
			for i := 0; i < lines-1; i++ {
				b.WriteString("data: " + piece + "\n")
			}
			b.WriteString("data: " + piece + tail + "\n\n")
		}
		w.Write([]byte(b.String()))
	}))
	defer srv.Close()
	var got []int
	err := NewClient(srv.URL, nil).WatchPosts(context.Background(), func(_ string, data []byte) error {
		got = append(got, len(data))
		return nil
	})
	if len(got) != 1 || got[0] != maxBodyBytes {
		t.Errorf("delivered events of %v bytes, want one of exactly %d", got, maxBodyBytes)
	}
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("an event a byte past the cap ended with %v", err)
	}
}

func TestWatchBoundsSingleDataLine(t *testing.T) {
	const dataPrefix = "\ufeffdata: "
	piece := strings.Repeat("é", maxBodyBytes/2-1)
	for _, tc := range []struct {
		name, line string
		wantSize   int
		wantErr    string
	}{
		{"near-cap", dataPrefix + piece, maxBodyBytes - 2, ""},
		{"at-cap", dataPrefix + piece + "é", maxBodyBytes, ""},
		{"over-cap", dataPrefix + piece + "éA", 0, "event data exceeds"},
		{"way-over-cap", dataPrefix + piece + strings.Repeat("A", maxBodyBytes), 0, "event data exceeds"},
		{"line-over-cap", "x" + piece + "xx", 0, "event stream line exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Write([]byte(tc.line + "\r\n\r\n"))
			}))
			defer srv.Close()
			var got []int
			err := NewClient(srv.URL, nil).WatchPosts(context.Background(), func(_ string, data []byte) error {
				got = append(got, len(data))
				return nil
			})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(got) != 0 {
					t.Fatalf("watch delivered %v / %v, want %q", got, err, tc.wantErr)
				}
			} else if err != nil || len(got) != 1 || got[0] != tc.wantSize {
				t.Fatalf("watch delivered %v / %v, want [%d]", got, err, tc.wantSize)
			}
		})
	}
}
`

const clientJSSSECapScript = `
import { Client } from "./client.js";
const enc = new TextEncoder();
function endless(piece) {
  let sent = 0;
  return new ReadableStream({
    pull(c) {
      sent += piece.length;
      if (sent > (64 << 20)) { c.close(); return; }
      c.enqueue(enc.encode(piece));
    },
  });
}
function finite(text, splitBeforeCR = false) { return finiteBytes(enc.encode(text), splitBeforeCR); }
function finiteBytes(bytes, splitBeforeCR = false) {
  const split = splitBeforeCR ? bytes.indexOf(13) : bytes.length;
  let at = 0;
  return new ReadableStream({
    pull(c) {
      if (at >= bytes.length) { c.close(); return; }
      const end = Math.min(at + (64 << 10), at < split ? split : bytes.length);
      c.enqueue(bytes.subarray(at, end));
      at = end;
    },
  });
}
const cap = 1 << 20;
const e = (n) => "é".repeat(n);
const lines = 16;
const piece = e(cap / (2 * lines) - 1);
const dataLines = (tail) => ("data: " + piece + "A\n").repeat(lines - 1) + "data: " + piece + tail + "\n\n";
const big = "A".repeat(64 << 10);
const incomplete = enc.encode("data: " + "A".repeat(cap) + "\r\n\r\n");
incomplete["data: ".length + cap - 1] = 0xc2;
const cases = [
  ["endless-line", () => endless(big)],
  ["endless-data-line", () => endless("data: " + big)],
  ["endless-event", () => endless("data: " + big + "\n")],
  ["line-at-cap", () => finite("x" + e(cap / 2 - 1) + "x")],
  ["line-over-cap", () => finite("x" + e(cap / 2 - 1) + "xx")],
  ["data-at-cap", () => finite(dataLines("AA"))],
  ["data-over-cap", () => finite(dataLines("AAA"))],
  ["single-near-cap", () => finite("\ufeffdata: " + e(cap / 2 - 1) + "\r\n\r\n", true)],
  ["single-at-cap", () => finite("\ufeffdata: " + e(cap / 2) + "\r\n\r\n", true)],
  ["single-incomplete-at-cap", () => finiteBytes(incomplete, true)],
  ["single-over-cap", () => finite("\ufeffdata: " + e(cap / 2) + "A\r\n\r\n", true)],
  ["single-way-over-cap", () => finite("\ufeffdata: " + e(cap / 2 - 1) + "A".repeat(cap) + "\r\n\r\n", true)],
];
for (const [name, body] of cases) {
  const api = new Client({ baseURL: "http://x", fetch: async () => new Response(body(), { status: 200 }) });
  const sizes = [];
  let outcome = "ended";
  try {
    await api.posts.watch((_, data) => { sizes.push(enc.encode(data).length); });
  } catch (err) {
    outcome = name.startsWith("single-") || name === "line-over-cap" ? String(err.body).replaceAll(" ", "_") : "refused";
  }
  console.log(name + ":" + outcome + (sizes.length ? "/" + sizes.join(",") : ""));
}
`

func TestSDKClientsBoundSSEEventData(t *testing.T) {
	t.Parallel()
	t.Run("go", func(t *testing.T) {
		runGeneratedClientTest(t, bodyCapFixtureDecls(), "sse_test.go", clientSSECapTest)
	})
	t.Run("js", func(t *testing.T) {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node is not installed")
		}
		dir := writeSDKJSTempDir(t, bodyCapFixtureDecls())
		mustWriteFile(t, filepath.Join(dir, "sse.mjs"), clientJSSSECapScript)
		cmd := exec.Command(node, "sse.mjs")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, out)
		}
		want := "endless-line:refused endless-data-line:refused endless-event:refused line-at-cap:ended line-over-cap:event_stream_line_exceeded_1048576_bytes data-at-cap:ended/1048576 data-over-cap:refused " +
			"single-near-cap:ended/1048574 single-at-cap:ended/1048576 single-incomplete-at-cap:ended/1048578 single-over-cap:event_stream_event_data_exceeded_1048576_bytes " +
			"single-way-over-cap:event_stream_event_data_exceeded_1048576_bytes"
		if got := strings.Join(strings.Fields(string(out)), " "); got != want {
			t.Errorf("JS watch() outcomes =\n  %s\nwant\n  %s", got, want)
		}
	})
}

func TestSDKWatchPreservesSSEData(t *testing.T) {
	t.Parallel()
	const stream = "\ufeffevent: bom\ndata: first\n\n" +
		": heartbeat\n\n" +
		"event: no-data\n\n" +
		"event: whitespace\ndata:   first  \ndata:\tsecond\t\n\n" +
		"event: multiline\ndata: first\ndata: second\n\n" +
		"event: empty\ndata:\n\n" +
		"event: blank-lines\ndata:\ndata: middle\ndata:\n\n" +
		"event: no-space\r\ndata:single\r\n\r\n" +
		"event: bare\ndata\n\n" +
		"event:  two \t\ndata: \ufeffkeep\n\n" +
		"event: ignored\nevent\ndata: reset\n\n" +
		"event: cr\rdata: left\rdata: right\r\revent: after\r\ndata: ok\n\n"
	want, err := json.Marshal([][2]string{
		{"bom", "first"}, {"whitespace", "  first  \n\tsecond\t"}, {"multiline", "first\nsecond"},
		{"empty", ""}, {"blank-lines", "\nmiddle\n"}, {"no-space", "single"},
		{"bare", ""}, {" two \t", "\ufeffkeep"}, {"", "reset"}, {"cr", "left\nright"}, {"after", "ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/posts/_events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(stream))
	}))
	defer srv.Close()
	env := append(os.Environ(), "SSE_URL="+srv.URL, "SSE_WANT="+string(want))
	decls := bodyCapFixtureDecls()
	t.Run("go", func(t *testing.T) {
		runGeneratedClientTest(t, decls, "sse_test.go", clientSSEFramingTest, env...)
	})
	t.Run("js", func(t *testing.T) {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node is not installed")
		}
		dir := writeSDKJSTempDir(t, decls)
		mustWriteFile(t, filepath.Join(dir, "sse.mjs"), clientJSSSEFramingTest)
		cmd := exec.Command(node, "sse.mjs")
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated client: %v\n%s", err, out)
		}
	})
}

const clientSSEFramingTest = `package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestWatchPreservesSSEData(t *testing.T) {
	var want, got [][2]string
	if err := json.Unmarshal([]byte(os.Getenv("SSE_WANT")), &want); err != nil {
		t.Fatal(err)
	}
	if err := NewClient(os.Getenv("SSE_URL"), nil).WatchPosts(context.Background(), func(event string, data []byte) error {
		got = append(got, [2]string{event, string(data)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("watch delivered %q, want %q", got, want)
	}
}

type sseResponse string

func (body sseResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func TestWatchDiscardsIncompleteSSEEvent(t *testing.T) {
	const complete = "event: done\ndata: complete\n\n"
	for _, tc := range []struct{ name, stream string }{
		{"partial-field", complete + "event: unfinished"},
		{"partial-data", complete + "data: received\ndata: partial"},
		{"no-blank-line", complete + "data: unfinished\r"},
		{"final-lone-cr", "event: done\rdata: complete\r\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("http://example.test", &http.Client{Transport: sseResponse(tc.stream)})
			var got [][2]string
			err := client.WatchPosts(context.Background(), func(event string, data []byte) error {
				got = append(got, [2]string{event, string(data)})
				return nil
			})
			want := [][2]string{{"done", "complete"}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("watch delivered %q / %v, want %q", got, err, want)
			}
		})
	}
}
`

const clientJSSSEFramingTest = `
import assert from "node:assert/strict";
import { Client } from "./client.js";
const client = new Client({ baseURL: process.env.SSE_URL });
const got = [];
await client.posts.watch((event, data) => { got.push([event, data]); });
const want = JSON.parse(process.env.SSE_WANT);
assert.deepEqual(got, want);

const bytes = new Uint8Array(await (await fetch(process.env.SSE_URL + "/posts/_events")).arrayBuffer());
let at = 0;
const body = new ReadableStream({
  pull(controller) {
    if (at === bytes.length) controller.close();
    else controller.enqueue(bytes.subarray(at, ++at));
  },
});
const fragmented = new Client({ baseURL: process.env.SSE_URL, fetch: async () => new Response(body) });
const fragmentedEvents = [];
await fragmented.posts.watch((event, data) => { fragmentedEvents.push([event, data]); });
assert.deepEqual(fragmentedEvents, want);
`

func TestJSWatchRefusesRedirects(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/_events") {
			http.Redirect(w, r, "/followed", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(srv.Close)

	dir := writeSDKJSTempDir(t, bodyCapFixtureDecls())
	mustWriteFile(t, filepath.Join(dir, "watch.mjs"), `
import { Client, ApiError } from "./client.js";
const api = new Client({ baseURL: process.argv[2], token: "tok-1" });
try {
  await api.posts.watch(() => {});
  console.log("resolved");
} catch (err) {
  console.log(err instanceof ApiError ? "ApiError " + err.status : "other " + err);
}
`)
	cmd := exec.Command(node, "watch.mjs", srv.URL)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "ApiError 307" {
		t.Errorf("watch() over a redirect = %q, want ApiError 307", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !strings.HasSuffix(seen[0], "/_events Bearer tok-1") {
		t.Errorf("requests = %q, want only the event stream carrying the token", seen)
	}
}

func wireShapeDecls() []framework.EntityDeclaration {
	stampsOff, crudOn := false, true
	declarations := []framework.EntityDeclaration{
		{Name: "tickets", Fields: []framework.FieldDeclaration{{Name: "id", Type: "int", AutoGenerate: "increment"}, {Name: "subject", Type: "string", Required: true}}},
		{Name: "accounts", Fields: []framework.FieldDeclaration{{Name: "label", Type: "string", Required: true}}},
		{Name: "gadgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string", Required: true}, {Name: "ticket_id", Type: "relation", To: "tickets"}, {Name: "account_id", Type: "relation", To: "accounts"}}},
		{Name: "archives", Timestamps: &stampsOff, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}},
		{Name: "journals", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}, {Name: "created_at", Type: "timestamp"}}},
	}
	for i := range declarations {
		declarations[i].Exposure = &framework.ExposureDeclaration{Public: true, CRUD: &crudOn}
	}
	return declarations
}

func wireShapeRecords(t *testing.T, declarations []framework.EntityDeclaration) map[string]map[string]any {
	t.Helper()
	database := sqltest.OpenMemory(t)
	registry := framework.NewRegistry()
	for _, declaration := range declarations {
		configuration, err := declaration.Config()
		if err != nil {
			t.Fatal(err)
		}
		model := entity.Define(declaration.Name, configuration)
		model.SetDB(database)
		if err := registry.Register(model); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate.AutoMigrate(database, registry); err != nil {
		t.Fatal(err)
	}
	create := func(name, body string) map[string]any {
		model, err := registry.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		handler := crud.NewCrudHandler(model, database).WithJSONCase(crud.CaseCamel)
		handler.Registry = registry
		request := httptest.NewRequest(http.MethodPost, "/"+name, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.Create()(response, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, response.Code, response.Body.String())
		}
		var record map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		if nested, ok := record["data"].(map[string]any); ok {
			record = nested
		}
		return record
	}
	records := map[string]map[string]any{
		"tickets":  create("tickets", `{"subject":"Example"}`),
		"accounts": create("accounts", `{"label":"Main"}`),
		"archives": create("archives", `{"title":"Old"}`),
		"journals": create("journals", `{"title":"Day","createdAt":"2026-11-07T00:00:00Z"}`),
	}
	account, _ := records["accounts"]["id"].(string)
	records["gadgets"] = create("gadgets", `{"name":"Gadget","ticketId":1,"accountId":"`+account+`"}`)
	return records
}

func goStructTags(t *testing.T, source, name string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), "client.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var st *ast.StructType
	ast.Inspect(parsed, func(node ast.Node) bool {
		if spec, ok := node.(*ast.TypeSpec); ok && spec.Name.Name == name {
			st = spec.Type.(*ast.StructType)
			return false
		}
		return true
	})
	if st == nil {
		t.Fatalf("client.go declares no %s", name)
	}
	var tags []string
	for _, field := range st.Fields.List {
		if field.Tag == nil {
			continue
		}
		key, _, _ := strings.Cut(reflect.StructTag(strings.Trim(field.Tag.Value, "`")).Get("json"), ",")
		if slices.Contains(tags, key) {
			t.Fatalf("struct %s tags %s twice", name, key)
		}
		if key != "-" {
			tags = append(tags, key)
		}
	}
	return tags
}

func dtsMembers(t *testing.T, declarations, name string) map[string]string {
	t.Helper()
	start := strings.Index(declarations, "export interface "+name+" {\n")
	if start < 0 {
		t.Fatalf("client.d.ts declares no interface %s", name)
	}
	body := declarations[start+len("export interface "+name+" {\n"):]
	body = body[:strings.Index(body, "\n}")]
	members := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		key, typ, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		key = strings.TrimSuffix(key, "?")
		if _, dup := members[key]; dup {
			t.Fatalf("interface %s declares %s twice", name, key)
		}
		members[key] = strings.TrimSuffix(typ, ";")
	}
	return members
}

func jsFieldConstants(t *testing.T, source, prop string) map[string]string {
	t.Helper()
	open := "export const " + prop + "Fields = Object.freeze({\n"
	start := strings.Index(source, open)
	if start < 0 {
		t.Fatalf("client.js declares no %sFields", prop)
	}
	body := source[start+len(open):]
	body = body[:strings.Index(body, "});")]
	constants := map[string]string{}
	for _, match := range regexp.MustCompile(`"([^"]+)": "([^"]+)"`).FindAllStringSubmatch(body, -1) {
		constants[match[1]] = match[2]
	}
	return constants
}

func TestSDKShapesMatchCRUDResponse(t *testing.T) {
	declarations := wireShapeDecls()
	spec, err := buildSDKSpec(declarations, &SdkOptions{name: "wireshape", module: "example.com/wireshape-sdk"})
	if err != nil {
		t.Fatal(err)
	}
	generated, err := renderSDKFiles(spec, []string{"go", "js"}, false)
	if err != nil {
		t.Fatal(err)
	}
	artifacts := filesByName(generated)
	records := wireShapeRecords(t, declarations)
	if _, ok := records["archives"]["createdAt"]; ok {
		t.Fatalf("timestamps-off control carries createdAt: %v", records["archives"])
	}
	for _, key := range []string{"createdAt", "updatedAt"} {
		if _, ok := records["gadgets"][key]; !ok {
			t.Fatalf("gadget response has no %s: %v", key, records["gadgets"])
		}
	}
	goSource, declarationsTS, clientJS := artifacts["go/client.go"], artifacts["js/client.d.ts"], artifacts["js/client.js"]
	for name, record := range records {
		assertWireEntityMatchesShapes(t, name, record, goSource, declarationsTS)
	}
	assertWireRelationAndJSConstants(t, declarationsTS, clientJS)
	verifyClientJSWireRuntime(t, clientJS, records["gadgets"], dtsMembers(t, declarationsTS, "Gadgets"))
}

func assertWireEntityMatchesShapes(t *testing.T, name string, record map[string]any, goSource, declarationsTS string) {
	t.Helper()
	structName := strings.ToUpper(name[:1]) + name[1:]
	tags := goStructTags(t, goSource, structName)
	members := dtsMembers(t, declarationsTS, structName)
	for key := range record {
		if !slices.Contains(tags, key) {
			t.Errorf("Go %s has no field for response key %s (tags %v)", structName, key, tags)
		}
		if _, ok := members[key]; !ok {
			t.Errorf("TS %s has no member for response key %s", structName, key)
		}
	}
	if name == "journals" {
		return
	}
	for _, write := range []string{structName + "Input", structName + "Patch"} {
		if slices.Contains(goStructTags(t, goSource, write), "createdAt") {
			t.Errorf("Go %s carries read-only createdAt", write)
		}
	}
	if _, ok := dtsMembers(t, declarationsTS, structName+"Input")["createdAt"]; ok {
		t.Errorf("TS %sInput carries read-only createdAt", structName)
	}
}

func assertWireRelationAndJSConstants(t *testing.T, declarationsTS, clientJS string) {
	t.Helper()
	if members := dtsMembers(t, declarationsTS, "Archives"); members["createdAt"] != "" {
		t.Errorf("Archives declares createdAt with timestamps off")
	}
	gadgets := jsFieldConstants(t, clientJS, "gadgets")
	for wire, column := range map[string]string{"createdAt": "created_at", "updatedAt": "updated_at", "ticketId": "ticket_id"} {
		if gadgets[wire] != column {
			t.Errorf("gadgetsFields[%s] = %q; want %q", wire, gadgets[wire], column)
		}
	}
	if _, ok := jsFieldConstants(t, clientJS, "archives")["createdAt"]; ok {
		t.Errorf("archivesFields names createdAt with timestamps off")
	}
	gadgetMembers := dtsMembers(t, declarationsTS, "Gadgets")
	ticketKey := dtsMembers(t, declarationsTS, "Tickets")["id"]
	accountKey := dtsMembers(t, declarationsTS, "Accounts")["id"]
	if gadgetMembers["ticketId"] != ticketKey+" | null" {
		t.Errorf("Gadgets.ticketId = %q; want %q | null", gadgetMembers["ticketId"], ticketKey)
	}
	if gadgetMembers["accountId"] != accountKey+" | null" || accountKey != "string" {
		t.Errorf("Gadgets.accountId = %q; want %q | null", gadgetMembers["accountId"], accountKey)
	}
	if input := dtsMembers(t, declarationsTS, "GadgetsInput")["ticketId"]; input != ticketKey+" | null" {
		t.Errorf("GadgetsInput.ticketId = %q; want %q | null", input, ticketKey)
	}
}

func verifyClientJSWireRuntime(t *testing.T, clientJS string, gadgetRecord map[string]any, gadgetMembers map[string]string) {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Log("node is not installed; client.js runtime check skipped")
		return
	}
	directory := t.TempDir()
	wire, err := json.Marshal(gadgetRecord)
	if err != nil {
		t.Fatal(err)
	}
	probe := `const { Client } = await import("./client.js");
const client = new Client({ baseURL: "https://fixture.invalid", fetch: async () =>
  new Response(` + "`" + string(wire) + "`" + `, { status: 201, headers: { "Content-Type": "application/json" } }) });
const result = await client.gadgets.create({ name: "Gadget", ticketId: 1 });
console.log(JSON.stringify({ ticketId: typeof result.ticketId, createdAt: typeof result.createdAt }));
`
	mustWriteFile(t, filepath.Join(directory, "client.js"), clientJS)
	mustWriteFile(t, filepath.Join(directory, "probe.mjs"), probe)
	command := exec.Command(nodePath, "probe.mjs")
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, output)
	}
	var rt map[string]string
	if err := json.Unmarshal(output, &rt); err != nil {
		t.Fatalf("node output %q: %v", output, err)
	}
	if rt["ticketId"] != "number" || !strings.Contains(gadgetMembers["ticketId"], "number") {
		t.Errorf("client.js returns ticketId as %s; Gadgets.ticketId is %q", rt["ticketId"], gadgetMembers["ticketId"])
	}
	if rt["createdAt"] != "string" || gadgetMembers["createdAt"] != "string" {
		t.Errorf("client.js returns createdAt as %s; Gadgets.createdAt is %q", rt["createdAt"], gadgetMembers["createdAt"])
	}
}

func runClientJS(t *testing.T, clientJS, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "client.mjs"), clientJS)
	mustWriteFile(t, filepath.Join(dir, "probe.mjs"), `
import assert from "node:assert/strict";
import { Client } from "./client.mjs";
const sent = [];
const api = new Client({ baseURL: "https://fixture.invalid/api", fetch: async (url, { method }) => {
  sent.push(method + " " + new URL(url).pathname);
  return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
}});
const refused = async (call) => { await assert.rejects(async () => call(), /a path value may not be/, String(call)); };
`+script)
	cmd := exec.CommandContext(t.Context(), node, "probe.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

func TestOpenAPIClientJSKeepsItsAddress(t *testing.T) {
	out := oaSDKGenerate(t, oaSDKDoc(`{
		"/orgs/{org}/members/{id}": {"delete": {"operationId": "removeMember",
			"parameters": [{"name": "org", "in": "path", "required": true, "schema": {"type": "string"}},
				{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
			"responses": {"200": {"description": "done"}}}},
		"/files/{name}.{ext}/": {"get": {"operationId": "getFile",
			"parameters": [{"name": "name", "in": "path", "required": true, "schema": {"type": "string"}},
				{"name": "ext", "in": "path", "required": true, "schema": {"type": "string"}}],
			"responses": {"200": {"description": "done"}}}}
	}`), "--target=js")
	runClientJS(t, mustReadFile(t, filepath.Join(out, "js", "client.js")), `
for (const id of ["..", ".", ""]) {
  await refused(() => api.removeMember({ org: "a", id }));
  await refused(() => api.removeMember({ org: id, id: "b" }));
}
await refused(() => api.getFile({ name: "", ext: "" }));
await refused(() => api.getFile({ name: "", ext: "." }));
assert.deepEqual(sent, []);
await api.removeMember({ org: "a", id: "../b" });
await api.removeMember({ org: "...", id: ".b" });
await api.getFile({ name: "a", ext: "" });
assert.deepEqual(sent, ["DELETE /api/orgs/a/members/..%2Fb", "DELETE /api/orgs/.../members/.b", "GET /api/files/a./"]);
`)
}

func TestEntityClientJSKeepsItsAddress(t *testing.T) {
	decls := wireShapeDecls()
	decls[1].Endpoints = []framework.Endpoint{{Name: "seal", SDK: true, Method: "POST", Path: "{id}/seal/{keep_segments}", InputSchema: []schema.Field{
		{Name: "id", Type: schema.String, Required: true}, {Name: "keep_segments", Type: schema.String, Required: true}}}}
	spec, err := buildSDKSpec(decls, &SdkOptions{name: "x", module: "example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	runClientJS(t, filesByName(renderSDKJSFiles(spec))["client.js"], `
for (const id of ["..", ".", "", ["a", ".."], ["", "b"], []]) {
  await refused(() => api.accounts.get(id));
  await refused(() => api.accounts.remove(id));
  await refused(() => api.accounts.transition(id, "pay"));
}
await refused(() => api.accounts.transition("a", ".."));
await refused(() => api.accounts.seal("..", "k"));
await refused(() => api.accounts.seal("a", ".."));
assert.deepEqual(sent, []);
await api.accounts.get("a/..");
await api.accounts.get(["a", "b/."]);
await api.tickets.get(7);
await api.accounts.seal("a", "...");
assert.deepEqual(sent, ["GET /api/accounts/a%2F..", "GET /api/accounts/a/b%2F.", "GET /api/tickets/7", "POST /api/accounts/a/seal/..."]);
`)
}
