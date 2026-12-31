package analyzers_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// --- GOFASTR1407: raw-json-body-decode ---

func TestRawJSONBodyDecodeIsReported(t *testing.T) {
	ds := fixture1(t, "json_limit.go", "package auth\nimport (\"encoding/json\"; \"errors\"; \"net/http\")\n"+
		"func decodeJSONLimited(w http.ResponseWriter, r *http.Request, dst any) bool {\n"+
		"\tr.Body = http.MaxBytesReader(w, r.Body, 1<<20)\n\tif err := json.NewDecoder(r.Body).Decode(dst); err != nil { _, _ = errors.AsType[*http.MaxBytesError](err); return false }\n\treturn true\n}\n")
	if d := assertHas(t, ds, contracts.RuleRawJSONBodyDecode); d.Line == 0 {
		t.Errorf("finding not positioned: %+v", d)
	}
}

func TestStrictDecodeCallSiteIsQuiet(t *testing.T) {
	ds := fixture1(t, "form_decode.go", "package auth\nimport \"net/http\"\n"+
		"func decodeAuthCredentials(w http.ResponseWriter, r *http.Request) (string, string, bool) {\n"+
		"\tvar body struct{ Email string `json:\"email\"`; Password string `json:\"password\"` }\n"+
		"\tif !decodeJSONLimitedStrict(w, r, &body, \"email\", \"password\") { return \"\", \"\", false }\n\treturn body.Email, body.Password, true\n}\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "strict walker")
}

func TestRawJSONBodyDecodeFiresOnUnrelatedSites(t *testing.T) {
	ds := fixture(t, map[string]string{
		"guestbook/handler.go": "package guestbook\nimport (\"encoding/json\"; \"io\"; \"net/http\")\nfunc signHandler(w http.ResponseWriter, r *http.Request) { body, _ := io.ReadAll(r.Body); var e struct{ Name string `json:\"name\"` }; json.Unmarshal(body, &e) }\n",
		"cart/update.go":       "package cart\nimport (\"encoding/json\"; \"io\"; \"net/http\")\nfunc update(req *http.Request) error { raw, _ := io.ReadAll(http.MaxBytesReader(nil, req.Body, 4096)); var c struct{ SKU string `json:\"sku\"` }; return json.Unmarshal(raw, &c) }\n",
	})
	assertCount(t, ds, contracts.RuleRawJSONBodyDecode, 2)
}

func TestRawJSONBodyDecodeThroughReaderConstructorsIsReported(t *testing.T) {
	ds := fixture1(t, "wrapped.go", "package wrapped\nimport (\"bufio\"; \"encoding/json\"; \"io\"; \"net/http\")\n"+
		"func decodeBuffered(r *http.Request) error { var v map[string]any; return json.NewDecoder(bufio.NewReader(r.Body)).Decode(&v) }\n"+
		"func decodeNopCloser(r *http.Request) error { var v map[string]any; return json.NewDecoder(io.NopCloser(r.Body)).Decode(&v) }\n"+
		"func decodeTee(r *http.Request, w io.Writer) error { var v map[string]any; return json.NewDecoder(io.TeeReader(r.Body, w)).Decode(&v) }\n")
	assertCount(t, ds, contracts.RuleRawJSONBodyDecode, 3)
}

func TestRawJSONBodyDecodeThroughPkgHelper(t *testing.T) {
	ds := fixture(t, map[string]string{
		"update.go": "package cart\nimport (\"encoding/json\"; \"io\"; \"net/http\")\nfunc readBody(r *http.Request) ([]byte, error) { return io.ReadAll(r.Body) }\nfunc updateViaHelper(w http.ResponseWriter, r *http.Request) { raw, _ := readBody(r); var c struct{ SKU string `json:\"sku\"` }; json.Unmarshal(raw, &c) }\n",
		"caller.go": "package cart\nimport (\"encoding/json\"; \"net/http\")\nfunc updateViaCrossFile(w http.ResponseWriter, r *http.Request) { raw, _ := readBodyCrossFile(r); var n struct{ ID int `json:\"id\"` }; json.Unmarshal(raw, &n) }\n",
		"helper.go": "package cart\nimport (\"io\"; \"net/http\")\nfunc readBodyCrossFile(r *http.Request) ([]byte, error) { return io.ReadAll(r.Body) }\n",
	})
	assertCount(t, ds, contracts.RuleRawJSONBodyDecode, 2)
}

func TestRawJSONBodyDecodeThroughReplayFerry(t *testing.T) {
	ds := fixture(t, map[string]string{
		"httpside.go": "package mcp\nimport (\"bytes\"; \"io\"; \"net/http\")\nfunc handlePOST(w http.ResponseWriter, r *http.Request) { raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096)); s := &server{}; s.WithIO(bytes.NewReader(append(bytes.TrimSpace(raw), '\\n'))); _ = s.Serve() }\n",
		"server.go": "package mcp\nimport (\"bufio\"; \"context\"; \"encoding/json\"; \"io\")\ntype server struct{ in io.Reader }\nfunc (s *server) WithIO(in io.Reader) *server { s.in = in; return s }\n" +
			"func (s *server) Serve() error { sc := bufio.NewScanner(s.in); for sc.Scan() { s.handle(context.Background(), sc.Bytes()) }; return nil }\n" +
			"func (s *server) handle(_ context.Context, line []byte) { var req struct{ Method string `json:\"method\"` }; _ = json.Unmarshal(line, &req) }\n",
	})
	d := assertOne(t, ds, contracts.RuleRawJSONBodyDecode)
	if !strings.HasSuffix(d.File, "server.go") || d.Evidence["source"] != "request body" {
		t.Errorf("got %s source=%q", d.File, d.Evidence["source"])
	}
}

func TestRawJSONBodyDecodeOnWebsocketFrame(t *testing.T) {
	ds := fixture1(t, "frame.go", "package ws\nimport \"encoding/json\"\ntype frame struct{ Frame string `json:\"frame\"`; Body json.RawMessage `json:\"body\"` }\ntype conn struct{}\n"+
		"func (c *conn) readFrame() (byte, []byte, error) { return 1, make([]byte, 4), nil }\n"+
		"func (c *conn) run() { _, p, _ := c.readFrame(); c.handleText(p); c.handleTextAllowed(p) }\n"+
		"func (c *conn) handleText(p []byte) { var f frame; _ = json.Unmarshal(p, &f) }\n"+
		"func (c *conn) handleTextAllowed(p []byte) {\n\tvar f frame\n\t//gofastr:allow(GOFASTR1407) control-protocol envelope\n\t_ = json.Unmarshal(p, &f)\n}\n"+
		"func decodeStored(b []byte) error { var f frame; return json.Unmarshal(b, &f) }\n")
	if d := assertOne(t, ds, contracts.RuleRawJSONBodyDecode); d.Evidence["source"] != "websocket frame" {
		t.Errorf("source = %q, want websocket frame", d.Evidence["source"])
	}
}

func TestRawJSONBodyKeyWalkStaysQuiet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"walk.go": "package keys\nimport (\"encoding/json\"; \"io\"; \"net/http\")\ntype creds struct{ Email string `json:\"email\"`; Password string `json:\"password\"` }\n" +
			"func login(w http.ResponseWriter, r *http.Request) {\n\tbody, _ := io.ReadAll(io.LimitReader(r.Body, 4096))\n\tif rejectAmbiguous(body) != nil { return }\n\t//gofastr:allow(GOFASTR1407) vetted above\n\t_ = json.Unmarshal(body, &creds{})\n}\n" +
			"func loginUnvetted(w http.ResponseWriter, r *http.Request) { body, _ := io.ReadAll(io.LimitReader(r.Body, 4096)); var c creds; _ = json.Unmarshal(body, &c) }\n",
		"walker.go": "package keys\nimport (\"bytes\"; \"encoding/json\")\nfunc rejectAmbiguous(body []byte) error { dec := json.NewDecoder(bytes.NewReader(body)); dec.Token(); for dec.More() { dec.Token(); var skip json.RawMessage; dec.Decode(&skip) }; return nil }\n",
	})
	assertOne(t, ds, contracts.RuleRawJSONBodyDecode, "request body")
}

func TestRawJSONBodySwapDoesNotTaintRespBody(t *testing.T) {
	ds := fixture1(t, "exchange.go", "package oauth\nimport (\"encoding/json\"; \"io\"; \"net/http\")\n"+
		"func login(w http.ResponseWriter, r *http.Request) {\n\tr.Body = http.MaxBytesReader(w, r.Body, 4096); body, _ := io.ReadAll(r.Body)\n\tvar env struct{ Code string `json:\"code\"` }\n\t//gofastr:allow(GOFASTR1407) envelope transport\n\t_ = json.Unmarshal(body, &env)\n}\n"+
		"func fetchToken(client *http.Client, url string) error { resp, _ := client.Post(url, \"application/json\", nil); var tok struct{ AccessToken string `json:\"access_token\"` }; return json.NewDecoder(resp.Body).Decode(&tok) }\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "resp.Body is not r.Body")
}

func TestRawJSONBodyDecodeDoesNotTaintThroughArbitraryCalls(t *testing.T) {
	ds := fixture1(t, "proxy.go", "package proxy\nimport (\"encoding/json\"; \"io\"; \"net/http\")\n"+
		"func buildParams(r *http.Request) ([]byte, error) { return io.ReadAll(io.LimitReader(r.Body, 1<<20)) }\n"+
		"func serve(w http.ResponseWriter, r *http.Request) { params, _ := buildParams(r); raw, _ := peer.Call(r.Context(), params); var res struct{ Status int `json:\"status\"` }; json.Unmarshal(raw, &res) }\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "arbitrary call response")
}

func TestRawJSONBodyDecodeStaysQuiet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"core/handler/bind.go": "package handler\nimport (\"encoding/json\"; \"net/http\")\nfunc Bind(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }\n",
		"outbound.go":          "package main\nimport (\"encoding/json\"; \"net/http\")\nfunc callAPI(c *http.Client) error { resp, _ := c.Get(\"https://upstream.example/v1\"); var out struct{ Kind string `json:\"kind\"` }; return json.NewDecoder(resp.Body).Decode(&out) }\nfunc decodeStored(p []byte, v any) error { return json.Unmarshal(p, v) }\n",
		"envelope_test.go":     "package envelope\nimport (\"encoding/json\"; \"net/http\")\nfunc probe(w http.ResponseWriter, r *http.Request) { var b struct{ ID int `json:\"id\"` }; json.NewDecoder(r.Body).Decode(&b) }\n",
		"transport.go":         "package transport\nimport (\"encoding/json\"; \"io\"; \"net/http\")\nfunc handle(w http.ResponseWriter, r *http.Request) {\n\traw, _ := io.ReadAll(r.Body); var req struct{ Method string `json:\"method\"` }\n\t//gofastr:allow(GOFASTR1407) JSON-RPC envelope\n\tjson.Unmarshal(raw, &req)\n}\n",
	})
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "documented silences")
}

func TestRawJSONBodyOnStreamFrameReadIsReported(t *testing.T) {
	ds := fixture1(t, "room.go", "package rtc\nimport (\"encoding/json\"; \"net/http\"; stream \"example.com/app/core/stream\")\ntype conn struct{}\nfunc (c *conn) Read() ([]byte, error) { return nil, nil }\n"+
		"func (s *Signaler) Serve(w http.ResponseWriter, r *http.Request) { var c conn; data, _ := c.Read(); var in inboundMsg; _ = json.Unmarshal(data, &in) }\n")
	assertOne(t, ds, contracts.RuleRawJSONBodyDecode, "websocket frame")
}

func TestRawJSONBodyOnUnrelatedReadIsQuiet(t *testing.T) {
	ds := fixture1(t, "panel.go", "package panel\nimport \"encoding/json\"\ntype journal struct{}\nfunc (j *journal) Read() ([]entry, error) { return nil, nil }\n"+
		"func render(pe *panelEnv) { entries, _ := pe.live.Journal().Read(); var args map[string]any; _ = json.Unmarshal(entries[0].payload(), &args) }\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "unrelated Read")
}

func TestRawJSONBodyOnChildStdoutIsReported(t *testing.T) {
	ds := fixture(t, map[string]string{
		"spawn.go": "package mcpclient\nimport \"os/exec\"\ntype Client struct{ stdout io.ReadCloser }\nfunc Spawn() *Client { c := exec.Command(\"mcp-server\"); out, _ := c.StdoutPipe(); _ = c.Start(); cl := &Client{stdout: out}; go cl.readLoop(); return cl }\n",
		"client.go": "package mcpclient\nimport (\"bufio\"; \"encoding/json\")\nfunc (c *Client) readLoop() { sc := bufio.NewScanner(c.stdout); for sc.Scan() { var r response; _ = json.Unmarshal(sc.Bytes(), &r) } }\n" +
			"func (c *Client) Call(m string) (json.RawMessage, error) { return c.call(m) }\nfunc (c *Client) call(m string) (json.RawMessage, error) { return nil, nil }\n" +
			"func (c *Client) ListTools() ([]tool, error) { resp, _ := c.Call(\"tools/list\"); var p struct{ Tools []tool `json:\"tools\"` }; _ = json.Unmarshal(resp, &p); return p.Tools, nil }\n",
	})
	assertCount(t, ds, contracts.RuleRawJSONBodyDecode, 2)
}

func TestRawJSONBodyOnTransportScannerFieldIsReported(t *testing.T) {
	ds := fixture1(t, "codec.go", "package moduleproto\nimport (\"bufio\"; \"encoding/json\"; \"io\")\ntype Codec struct{ scan *bufio.Scanner }\n"+
		"func NewCodec(r io.Reader) (*Codec, error) { s := bufio.NewScanner(r); return &Codec{scan: s}, nil }\n"+
		"func (c *Codec) ReadFrame() (*Frame, error) { c.scan.Scan(); data := c.scan.Bytes(); var f Frame; return &f, json.Unmarshal(data, &f) }\n")
	assertOne(t, ds, contracts.RuleRawJSONBodyDecode, "frame")
}

func TestRawJSONBodyOnLocalScannerOverReaderParamIsQuiet(t *testing.T) {
	ds := fixture1(t, "transport.go", "package mcp\nimport (\"bufio\"; \"encoding/json\"; \"io\")\n"+
		"func (s *Server) ServeStdio(in io.Reader) error { sc := bufio.NewScanner(in); for sc.Scan() { var req map[string]json.RawMessage; _ = json.Unmarshal(sc.Bytes(), &req) }; return nil }\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "local scanner")
}

func TestJSONExactBodyDecodeIsReported(t *testing.T) {
	ds := fixture1(t, "hook/handler.go", "package hook\nimport (\"io\"; \"net/http\"; \"github.com/DonaldMurillo/gofastr/internal/jsonexact\")\n"+
		"func receive(w http.ResponseWriter, r *http.Request) {\n\tbody, _ := io.ReadAll(r.Body)\n\tvar e, a map[string]any\n\t_ = jsonexact.Unmarshal(body, &e)\n\t_ = jsonexact.Decode(body, &a, jsonexact.Lossless)\n}\n")
	assertCount(t, ds, contracts.RuleRawJSONBodyDecode, 2)
}

func TestJSONExactFileDecodeIsQuiet(t *testing.T) {
	ds := fixture1(t, "cfg/load.go", "package cfg\nimport (\"os\"; \"github.com/DonaldMurillo/gofastr/internal/jsonexact\")\n"+
		"func load(path string) (map[string]any, error) { b, _ := os.ReadFile(path); var m map[string]any; return m, jsonexact.Unmarshal(b, &m) }\n")
	assertNot(t, ds, contracts.RuleRawJSONBodyDecode, "file decode")
}

// --- GOFASTR1410: folded-key ---

func TestUnguardedLocalSaveIsReported(t *testing.T) {
	src := "package vault\nimport \"os\"\ntype boxStore struct{ BaseDir string }\nfunc (s *boxStore) Save(key string, p []byte) error {\n\ttmp, _ := os.CreateTemp(s.BaseDir, \".tmp-*\"); tmp.Write(p); tmp.Close()\n\treturn os.Rename(tmp.Name(), s.BaseDir+\"/\"+key)\n}\n"
	if d := assertOne(t, fixture1(t, "vault.go", src), contracts.RuleFoldedKey); d.Line != lineOf(src, "os.Rename") {
		t.Errorf("line %d, want %d", d.Line, lineOf(src, "os.Rename"))
	}
}

func TestFoldRefusalIsQuiet(t *testing.T) {
	ds := fixture1(t, "vault.go", "package vault\nimport \"os\"\ntype boxStore struct{ BaseDir string }\n"+
		"func (s *boxStore) Save(key string, p []byte) error { if err := s.refuseFoldedKey(key); err != nil { return err }; tmp, _ := os.CreateTemp(s.BaseDir, \".tmp-*\"); tmp.Write(p); tmp.Close(); return os.Rename(tmp.Name(), s.BaseDir+\"/\"+key) }\n"+
		"func (s *boxStore) refuseFoldedKey(key string) error { return nil }\n")
	assertNot(t, ds, contracts.RuleFoldedKey, "refuseFoldedKey")
}

func TestFoldedKeyFiresOnUnrelatedSites(t *testing.T) {
	src := "package crate\nimport \"os\"\ntype shelf struct{ root *os.Root }\nfunc (sh *shelf) Put(name string, p []byte) error {\n\tf, _ := os.Create(\"/nonexistent/\" + name)\n\tf.Write(p); return f.Close()\n}\n"
	if d := assertOne(t, fixture1(t, "crate.go", src), contracts.RuleFoldedKey); d.Line != lineOf(src, "os.Create") {
		t.Errorf("line %d, want %d", d.Line, lineOf(src, "os.Create"))
	}
}

func TestFoldedKeySilentPosturesAreQuiet(t *testing.T) {
	ds := fixture1(t, "quiet.go", "package quiet\nimport (\"database/sql\"; \"os\")\n"+
		"type rowKeeper struct{ dsn string }\nfunc (r *rowKeeper) Save(k string, p []byte) error { _, err := sql.Open(\"sqlite\", r.dsn); return err }\n"+
		"type memCache struct{ dir string }\nfunc (m *memCache) Save(k string, p []byte) error { _ = os.Getenv(\"HOME\"); return m.stash(k, p) }\nfunc (m *memCache) stash(string, []byte) error { return nil }\n"+
		"type counter struct{ dir int }\nfunc (c *counter) Save(k string, p []byte) error { _, err := os.Create(\"/tmp/fixed\"); return err }\n")
	assertNot(t, ds, contracts.RuleFoldedKey, "silent postures")
}

func TestSelfNamedWriterIsQuiet(t *testing.T) {
	ds := fixture1(t, "daily.go", "package daily\nimport (\"os\"; \"path/filepath\"; \"time\")\ntype dailyWriter struct{ dir string }\n"+
		"func (w *dailyWriter) Write(p []byte) (int, error) { path := filepath.Join(w.dir, \"harness-\"+time.Now().UTC().Format(\"20060102\")+\".log\"); f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); defer f.Close(); return f.Write(p) }\n")
	assertNot(t, ds, contracts.RuleFoldedKey, "self-named writer")
}

func TestFoldedKeyRootAndWriteFileSinks(t *testing.T) {
	ds := fixture1(t, "rooted.go", "package rooted\nimport \"os\"\ntype rootStore struct{ Root *os.Root }\n"+
		"func (s *rootStore) Save(key string, p []byte) error { f, _ := s.Root.Create(key); defer f.Close(); _, err := f.Write(p); return err }\n"+
		"func (s *rootStore) Put(key string, p []byte) error { return s.Root.WriteFile(key, p, 0o600) }\n"+
		"type dirStore struct{ Dir string }\nfunc (d *dirStore) Write(name string, p []byte) error { return os.WriteFile(d.Dir+\"/\"+name, p, 0o600) }\n")
	assertCount(t, ds, contracts.RuleFoldedKey, 3)
}

func TestFoldedKeyCrossFileAndEqualFold(t *testing.T) {
	ds := fixture(t, map[string]string{
		"store/types.go": "package store\ntype blobStore struct{ BaseDir string }\n",
		"store/save.go":  "package store\nimport (\"os\"; \"strings\")\nfunc sameTenant(a, b string) bool { return strings.EqualFold(a, b) }\nfunc (s *blobStore) Save(key string, p []byte) error { if sameTenant(key, \"reserved\") { return os.ErrExist }; return os.WriteFile(s.BaseDir+\"/\"+key, p, 0o600) }\n",
	})
	if d := assertOne(t, ds, contracts.RuleFoldedKey); d.File != "store/save.go" {
		t.Fatalf("want store/save.go, got %v", d)
	}
}

func TestFoldedKeyHelperRefusalReach(t *testing.T) {
	ds := fixture(t, map[string]string{
		"box/box.go":   "package box\nimport \"os\"\ntype boxStore struct{ BaseDir string }\nfunc (s *boxStore) Save(key string, p []byte) error { if err := s.check(key); err != nil { return err }; return os.WriteFile(s.BaseDir+\"/\"+key, p, 0o600) }\n",
		"box/check.go": "package box\nfunc (s *boxStore) check(key string) error { return refuseFoldedKey(s.BaseDir, key) }\nfunc refuseFoldedKey(root, key string) error { return nil }\n",
		"tin/tin.go":   "package tin\nimport \"os\"\ntype tinStore struct{ BaseDir string }\nfunc (s *tinStore) Save(key string, p []byte) error { return os.WriteFile(s.BaseDir+\"/\"+key, p, 0o600) }\nfunc (s *tinStore) Delete(key string) error { if err := refuseFoldedKey(s.BaseDir, key); err != nil { return err }; return os.Remove(s.BaseDir+\"/\"+key) }\nfunc refuseFoldedKey(root, key string) error { return nil }\n",
	})
	if d := assertOne(t, ds, contracts.RuleFoldedKey); d.File != "tin/tin.go" {
		t.Fatalf("want tin/tin.go, got %v", d)
	}
}

// --- GOFASTR1408: absolute-attempts ---

func TestAbsoluteAttemptsSettleIsReported(t *testing.T) {
	src := "package outbox\nimport \"database/sql\"\nfunc (o *Outbox) markDead(db *sql.DB, table string, n int, rowID, consumer string) error {\n\t_, err := db.Exec(`UPDATE %s\n\t\tSET status='dead', attempts=$1, last_error=$2, claimed_until=NULL\n\t\tWHERE row_id=$3 AND consumer=$4 AND status='pending'`, table, n, \"boom\", rowID, consumer)\n\treturn err\n}\n"
	if d := assertHas(t, fixture1(t, "settle.go", src), contracts.RuleAbsoluteAttempts); d.Line != lineOf(src, "attempts=$1") {
		t.Errorf("line %d, want %d", d.Line, lineOf(src, "attempts=$1"))
	}
}

func TestAbsoluteAttemptsBothDialectsAreReported(t *testing.T) {
	ds := fixture1(t, "store.go", "package webhook\nfunc (s *Store) deliveryUpdate(table string) string {\n\tif s.dialect == \"postgres\" { return \"UPDATE %s SET attempts = $1, status = $2 WHERE id = $4\" }\n\treturn \"UPDATE %s SET attempts = ?, status = ? WHERE id = ?\"\n}\n")
	assertCount(t, ds, contracts.RuleAbsoluteAttempts, 2)
}

func TestRelativeClaimCounterIsQuiet(t *testing.T) {
	ds := fixture1(t, "claim.go", "package queue\nimport \"database/sql\"\nfunc (q *DBQueue) claim(db *sql.DB, table, now, token string) { db.Exec(`UPDATE %s SET status='claimed', claimed_at=$1, claim_token=$2, attempts = attempts + 1 WHERE id = (SELECT id FROM %s WHERE status='pending' LIMIT 1)`, table, now, token, table) }\n")
	assertNot(t, ds, contracts.RuleAbsoluteAttempts, "relative counter")
}

func TestCounterSQLLikeTextIsNotFormatVerb(t *testing.T) {
	source, err := os.ReadFile("testdata/review/counter-like.go")
	if err != nil {
		t.Fatal(err)
	}
	assertNot(t, fixture1(t, "queue.go", string(source)), contracts.RuleAbsoluteAttempts, "LIKE text")
}

func TestNamedSprintfFormatCountsVerbs(t *testing.T) {
	ds := fixture1(t, "named.go", "package dispatch\nimport (\"database/sql\"; \"fmt\")\nconst bounceSQL = \"UPDATE dispatch SET retries = %d WHERE run_id = 1\"\n"+
		"func noteBounce(db *sql.DB, c int) { db.Exec(fmt.Sprintf(bounceSQL, c+1)) }\n"+
		"const (\n\tfirstSQL = \"UPDATE dispatch SET failures = %d WHERE run_id = 2\"\n\trepeatedSQL\n)\n"+
		"func noteRepeat(db *sql.DB, c int) { db.Exec(fmt.Sprintf(repeatedSQL, c)) }\n"+
		"func noteCrawl(db *sql.DB, c int) { query := \"UPDATE pages SET tries = %d WHERE page_id = 1\"; db.Exec(fmt.Sprintf(query, c)) }\n")
	assertCount(t, ds, contracts.RuleAbsoluteAttempts, 3)
}

func TestAbsoluteAttemptsFiresOnUnrelatedSites(t *testing.T) {
	ds := fixture(t, map[string]string{
		"dispatch.go": "package dispatch\nimport (\"database/sql\"; \"fmt\")\nfunc noteBounce(db *sql.DB, runID string, c int) { db.Exec(fmt.Sprintf(\"UPDATE dispatch SET retries = %d WHERE run_id = %s\", c+1, runID)) }\n",
		"crawl.go":    "package crawl\nimport \"database/sql\"\nfunc recordAttempt(db *sql.DB, pageID string) { db.Exec(\"UPDATE pages SET tries = ? WHERE page_id = ?\", nextPage(pageID)) }\n",
	})
	assertCount(t, ds, contracts.RuleAbsoluteAttempts, 2)
}

func TestAbsoluteAttemptsStaysSilent(t *testing.T) {
	ds := fixture1(t, "quiet.go", "package queue\nimport \"database/sql\"\n"+
		"func replay(db *sql.DB, t, id, now string) { db.Exec(\"UPDATE %s SET status='pending', attempts=0, scheduled_at=$1 WHERE id=$2 AND status='failed'\", t, now, id) }\n"+
		"func claimCount(db *sql.DB, t string) { db.Exec(\"SELECT id FROM %s WHERE attempts = $1 AND status='claimed'\", t, 3) }\n"+
		"func insert(db *sql.DB, t string) { db.Exec(\"INSERT INTO %s (id, attempts, status) VALUES ($1, $2, $3)\", t, \"j1\", 0, \"pending\") }\n"+
		"func giveBack(db *sql.DB, t, id string) { db.Exec(\"UPDATE %s SET attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END WHERE id = $1\", t, id) }\n")
	assertNot(t, ds, contracts.RuleAbsoluteAttempts, "documented silences")
}

func TestAbsoluteAttemptsIgnoresCommentedOutSQL(t *testing.T) {
	assertNot(t, fixture1(t, "notes.go", "package queue\n// UPDATE jobs SET attempts = $1 WHERE id = $2\nfunc migrate() {}\n"), contracts.RuleAbsoluteAttempts, "comment")
}

func TestAbsoluteAttemptsWrappedIsReported(t *testing.T) {
	ds := fixture1(t, "settle.go", "package outbox\nvar qs = []string{\n"+
		"\t\"UPDATE jobs SET attempts = CAST($1 AS INTEGER) WHERE id = $2\",\n"+
		"\t\"UPDATE jobs SET attempts = COALESCE($1, 0), status = $2 WHERE id = $3\",\n"+
		"\t\"UPDATE jobs SET status = $1, attempts = LEAST($2, max_attempts) WHERE id = $3\",\n"+
		"\t`UPDATE jobs SET \"attempts\" = $1 WHERE id = $2`,\n"+
		"\t\"UPDATE jobs SET attempts = $1::int WHERE id = $2\",\n"+
		"\t`UPDATE jobs SET attempts = $1 -- the worker's count\n, note = attempts WHERE id = $3`,\n"+
		"\t`UPDATE jobs SET status = $1, attempts = $2 -- reset, attempts start over\n WHERE id = $3`,\n"+
		"\t`WITH c AS (UPDATE jobs SET attempts = $1), d AS (SELECT attempts FROM jobs) SELECT 1`,\n}\n")
	assertCount(t, ds, contracts.RuleAbsoluteAttempts, 8)
}

func TestAbsoluteAttemptsWrappedRelativeQuiet(t *testing.T) {
	ds := fixture1(t, "claim.go", "package queue\nvar qs = []string{\n"+
		"\t\"UPDATE jobs SET attempts = LEAST(attempts + 1, $1) WHERE id = $2\",\n"+
		"\t\"UPDATE jobs SET attempts = COALESCE(attempts, 0) + 1, claimed_at = $1 WHERE id = $2\",\n"+
		"\t`UPDATE jobs SET \"attempts\" = \"attempts\" + 1, status = $1 WHERE id = $2`,\n"+
		"\t\"UPDATE jobs SET max_attempts = $1 WHERE id = $2\",\n}\n")
	assertNot(t, ds, contracts.RuleAbsoluteAttempts, "relative wrapped")
}

func TestAbsoluteAttemptsIndexedVerbIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "settle.go", "package outbox\nimport \"fmt\"\nfunc q(t string, n, id int) string { return fmt.Sprintf(\"UPDATE %[1]s SET status=%[3]v, attempts=%[2]d WHERE id=%[4]d\", t, n, \"dead\", id) }\n"), contracts.RuleAbsoluteAttempts)
	assertHas(t, fixture1(t, "settle.go", "package outbox\nimport \"fmt\"\nfunc q(n int) string { return fmt.Sprintf(\"UPDATE jobs SET attempts=%02d WHERE id=1\", n) }\n"), contracts.RuleAbsoluteAttempts)
}

func TestAbsoluteAttemptsMarkerCoversLiteral(t *testing.T) {
	ds := fixture1(t, "settle.go", "package outbox\nimport \"database/sql\"\nfunc markDead(db *sql.DB, table string, n int, rowID string) {\n"+
		"\t//gofastr:allow(GOFASTR1408) exclusive owner\n\tdb.Exec(`UPDATE %s\n\t\tSET status='dead', attempts=$1, claimed_until=NULL\n\t\tWHERE row_id=$2`, table, n, rowID)\n}\n")
	assertNot(t, ds, contracts.RuleAbsoluteAttempts, "waived")
	assertNot(t, ds, contracts.RuleSuppressionStale, "not stale")
}

// --- GOFASTR1412: url-attr-escape ---

func TestURLAttrEscapeFprintfHrefAndSrcAreReported(t *testing.T) {
	ds := fixture1(t, "shell.go", "package print\nimport (\"fmt\"; \"strings\"; \"example.com/app/core/render\")\ntype shellInput struct{ AppCSSHref, AutoPrintSrc string }\n"+
		"func renderShell(in shellInput) string {\n\tvar b strings.Builder\n\tfmt.Fprintf(&b, \"<link rel=\\\"stylesheet\\\" href=\\\"%s\\\">\", render.Escape(in.AppCSSHref))\n\tfmt.Fprintf(&b, \"<script src=\\\"%s\\\"></script>\", render.Escape(in.AutoPrintSrc))\n\treturn b.String()\n}\n")
	hs := assertCount(t, ds, contracts.RuleURLAttrEscape, 2)
	if !strings.Contains(hs[0].Message, "urlsafe") {
		t.Errorf("message missing urlsafe: %q", hs[0].Message)
	}
}

func TestURLAttrEscapeConcatAndStdlibEscapeAreReported(t *testing.T) {
	ds := fixture1(t, "menu.go", "package ui\nimport (\"html\"; \"strings\"; \"example.com/app/core/render\")\n"+
		"func writeMenuItem(b *strings.Builder, path, confirm string) {\n\tb.WriteString(\"<form method=\\\"post\\\" action=\\\"\" + render.Escape(path) + \"\\\">\")\n\tb.WriteString(\"<button formaction=\\\"\" + html.EscapeString(confirm) + \"\\\">go</button>\")\n}\n")
	assertCount(t, ds, contracts.RuleURLAttrEscape, 2)
}

func TestURLAttrEscapeCleanedGuardedAndRootedAreQuiet(t *testing.T) {
	ds := fixture1(t, "quiet.go", "package ui\nimport (\"fmt\"; \"html\"; \"strings\"; \"example.com/app/core/render\"; \"example.com/app/core/urlsafe\")\n"+
		"func menuHref(b *strings.Builder, raw string) { href := urlsafe.CleanAnchor(raw); if href == \"\" { href = \"#\" }; b.WriteString(\"<a class=\\\"x\\\" href=\\\"\" + render.Escape(href) + \"\\\">\") }\n"+
		"func directClean(b *strings.Builder, raw string) { b.WriteString(\"<a href=\\\"\" + render.Escape(urlsafe.CleanAnchor(raw)) + \"\\\">\") }\n"+
		"func headTag(href string) string { if !isSafeHeadURL(href) { return \"\" }; return fmt.Sprintf(\"<link rel=\\\"icon\\\" href=\\\"%s\\\">\", html.EscapeString(href)) }\n"+
		"func isSafeHeadURL(u string) bool { return urlsafe.OK(u, urlsafe.Resource) }\n"+
		"func embedHead(themeKey string) string { appCSS := \"/__gofastr/app.css\"; if themeKey != \"\" { appCSS += \"?t=\" + themeKey }; return fmt.Sprintf(\"<link rel=\\\"stylesheet\\\" href=\\\"%s\\\">\", html.EscapeString(appCSS)) }\n"+
		"func title(b *strings.Builder, name string) { b.WriteString(\"<span class=\\\"print-doc\\\" title=\\\"\" + render.Escape(name) + \"\\\">\") }\n")
	assertNot(t, ds, contracts.RuleURLAttrEscape, "cleaned/guarded/rooted/non-slot")
}

func TestURLAttrEscapeQuoteAndVarReported(t *testing.T) {
	ds := fixture1(t, "link.go", "package ui\nimport (\"fmt\"; \"html\"; \"strings\"; \"example.com/app/core/render\")\n"+
		"func single(b *strings.Builder, u string) { b.WriteString(\"<a href='\" + render.Escape(u) + \"'>\") }\n"+
		"func singleSprintf(u string) string { return fmt.Sprintf(\"<img src='%s'>\", html.EscapeString(u)) }\n"+
		"func viaVar(b *strings.Builder, u string) { esc := render.Escape(u); b.WriteString(\"<a href=\\\"\" + esc + \"\\\">\") }\n"+
		"func viaVarSprintf(u string) string { safe := html.EscapeString(u); return fmt.Sprintf(\"<form action=\\\"%s\\\">\", safe) }\n")
	assertCount(t, ds, contracts.RuleURLAttrEscape, 4)
	own := fixture1(t, "link.go", "package ui\nimport \"example.com/app/internal/safe\"\nfunc link(u string) string { x := safe.Escape(u); return \"<a href=\\\"\" + x + \"\\\">\" }\n")
	assertCount(t, own, contracts.RuleURLAttrEscape, 1)
}

func TestURLAttrEscapeCleanVarIsQuiet(t *testing.T) {
	ds := fixture1(t, "quiet.go", "package ui\nimport (\"strings\"; \"example.com/app/core/render\"; \"example.com/app/core/urlsafe\")\n"+
		"func cleaned(b *strings.Builder, raw string) { esc := render.Escape(urlsafe.CleanAnchor(raw)); b.WriteString(\"<a href=\\\"\" + esc + \"\\\">\") }\n"+
		"func titled(b *strings.Builder, name string) { esc := render.Escape(name); b.WriteString(\"<span title=\\\"\" + esc + \"\\\">\") }\n"+
		"func reassigned(b *strings.Builder, raw string) { v := render.Escape(raw); b.WriteString(\"<span title=\\\"\" + v + \"\\\">\"); v = \"/home\"; b.WriteString(\"<a href=\\\"\" + v + \"\\\">\") }\n")
	assertNot(t, ds, contracts.RuleURLAttrEscape, "clean/non-URL/reassigned var")
}

func TestURLAttrEscapeSafeRelativeIsQuiet(t *testing.T) {
	ds := fixture1(t, "skew.go", "package uihost\nimport (\"fmt\"; \"html\"; \"io\"; \"strings\"; \"example.com/app/core/handler\")\n"+
		"func skew(w io.Writer, target string) { if !handler.IsSafeRelativePath(target) { return }; esc := html.EscapeString(strings.ReplaceAll(target, \"'\", \"%27\")); fmt.Fprintf(w, `<a href=\"%s\">reload</a>`, esc) }\n")
	assertNot(t, ds, contracts.RuleURLAttrEscape, "IsSafeRelativePath + literal ReplaceAll")
}

func TestURLAttrEscapeComputedReplaceReported(t *testing.T) {
	ds := fixture1(t, "skew.go", "package uihost\nimport (\"fmt\"; \"html\"; \"io\"; \"strings\"; \"example.com/app/core/handler\")\n"+
		"func skew(w io.Writer, target, with string) { if !handler.IsSafeRelativePath(target) { return }; fmt.Fprintf(w, `<a href=\"%s\">reload</a>`, html.EscapeString(strings.ReplaceAll(target, \"/\", with))) }\n")
	assertHas(t, ds, contracts.RuleURLAttrEscape)
}

// --- GOFASTR1406: forwarded-proto-enum ---

func TestForwardedProtoWithoutEnumIsReported(t *testing.T) {
	ds := fixture1(t, "agentready.go", "package uihost\nimport (\"net/http\"; \"strings\")\ntype UIHost struct{ baseURL string }\n"+
		"func (ds *UIHost) resolveBaseURL(req *http.Request) string { if ds.baseURL != \"\" { return strings.TrimRight(ds.baseURL, \"/\") }; scheme := \"http\"; if req.TLS != nil { scheme = \"https\" }; if u := req.Header.Get(\"X-Forwarded-Proto\"); u != \"\" { scheme = u }; return scheme + \"://\" + req.Host }\n")
	assertOne(t, ds, contracts.RuleForwardedProtoEnum, "request-controlled")
}

func TestForwardedProtoEnumFixIsQuiet(t *testing.T) {
	ds := fixture1(t, "agentready.go", "package uihost\nimport (\"net/http\"; \"strings\")\ntype UIHost struct{ baseURL string }\n"+
		"func (ds *UIHost) resolveBaseURL(req *http.Request) string { if ds.baseURL != \"\" { return strings.TrimRight(ds.baseURL, \"/\") }; scheme := \"http\"; if req.TLS != nil { scheme = \"https\" }; if u := req.Header.Get(\"X-Forwarded-Proto\"); u == \"http\" || u == \"https\" { scheme = u }; return scheme + \"://\" + req.Host }\n")
	assertNot(t, ds, contracts.RuleForwardedProtoEnum, "http/https enum")
}

func TestForwardedProtoFiresOnUnrelatedSites(t *testing.T) {
	ds := fixture(t, map[string]string{
		"feed/feed.go":   "package feed\nimport \"net/http\"\nfunc absolute(r *http.Request) string { return r.Header.Get(\"X-Forwarded-Proto\") + \"://\" + r.Host + \"/feed.json\" }\n",
		"synd/origin.go": "package synd\nimport (\"net/http\"; \"net/url\")\nfunc origin(r *http.Request) *url.URL { proto := r.Header.Get(\"X-Forwarded-Proto\"); return &url.URL{Scheme: proto, Host: r.Host} }\n",
	})
	assertCount(t, ds, contracts.RuleForwardedProtoEnum, 2)
}

func TestForwardedProtoSprintfSpliceIsReported(t *testing.T) {
	ds := fixture1(t, "origin.go", "package origin\nimport (\"fmt\"; \"net/http\")\n"+
		"func sprintfOrigin(r *http.Request) string { u := r.Header.Get(\"X-Forwarded-Proto\"); return fmt.Sprintf(\"%s://%s\", u, r.Host) }\n"+
		"func concatOrigin(r *http.Request) string { u := r.Header.Get(\"X-Forwarded-Proto\"); return u + \"://\" + r.Host }\n")
	assertCount(t, ds, contracts.RuleForwardedProtoEnum, 2)
}

func TestForwardedProtoHeaderParameterIsReported(t *testing.T) {
	ds := fixture1(t, "header.go", "package header\nimport \"net/http\"\n"+
		"func originFromHeader(h http.Header, host string) string { return h.Get(\"X-Forwarded-Proto\") + \"://\" + host }\n"+
		"func isSecure(h http.Header) bool { return h.Get(\"X-Forwarded-Proto\") == \"https\" }\n")
	assertCount(t, ds, contracts.RuleForwardedProtoEnum, 1)
}

func TestForwardedProtoEnumOnUnrelatedValueDoesNotSilence(t *testing.T) {
	ds := fixture1(t, "resolve.go", "package resolve\nimport (\"net/http\"; \"net/url\")\n"+
		"func resolve(r *http.Request, target *url.URL) string { u := r.Header.Get(\"X-Forwarded-Proto\"); if target.Scheme == \"https\" { return u + \"://\" + r.Host + target.Path }; return u + \"://\" + r.Host }\n")
	assertHas(t, ds, contracts.RuleForwardedProtoEnum)
}

func TestForwardedProtoEnumCheckIsQuiet(t *testing.T) {
	ds := fixture1(t, "quiet.go", "package quiet\nimport (\"net/http\"; \"strings\")\n"+
		"func secureCookie(r *http.Request) bool { return r.TLS != nil || strings.EqualFold(r.Header.Get(\"X-Forwarded-Proto\"), \"https\") }\n"+
		"func origin(r *http.Request) string { scheme := \"http\"; if xf := r.Header.Get(\"X-Forwarded-Proto\"); xf != \"\" { switch xf { case \"http\", \"https\": scheme = xf; default: return \"http://\" + r.Host } }; return scheme + \"://\" + r.Host }\n"+
		"func forward(out *http.Request, tls bool) { if tls { out.Header.Set(\"X-Forwarded-Proto\", \"https\") } }\n")
	assertNot(t, ds, contracts.RuleForwardedProtoEnum, "EqualFold/switch/Set")
}

// --- GOFASTR1413: vary-set ---

func TestVarySetIsReported(t *testing.T) {
	ds := fixture1(t, "idempotency.go", "package middleware\nimport \"net/http\"\nfunc bypass(w http.ResponseWriter) { w.Header().Set(\"Vary\", \"Idempotency-Key\"); w.Header().Set(\"Idempotent-Bypass\", \"body-too-large\") }\n")
	assertOne(t, ds, contracts.RuleVarySet, "Add")
}

func TestVaryAddAndOtherHeaderSetsAreQuiet(t *testing.T) {
	ds := fixture1(t, "cors.go", "package middleware\nimport \"net/http\"\nfunc cors(w http.ResponseWriter, origin string) { w.Header().Add(\"Vary\", \"Origin\"); w.Header().Set(\"Access-Control-Allow-Origin\", origin) }\n")
	assertNot(t, ds, contracts.RuleVarySet, "Add and other headers")
}

func TestVarySetAnyCaseIsReported(t *testing.T) {
	ds := fixture1(t, "cache.go", "package middleware\nimport \"net/http\"\nfunc mark(w http.ResponseWriter, h http.Header) {\n\tw.Header().Set(\"vary\", \"Accept\")\n\th.Set(\"VARY\", \"Cookie\")\n}\n")
	assertCount(t, ds, contracts.RuleVarySet, 2)
}

func TestVaryMapWriteAndDelAreReported(t *testing.T) {
	ds := fixture1(t, "cache.go", "package middleware\nimport \"net/http\"\nfunc mark(w http.ResponseWriter, h http.Header) { w.Header()[\"Vary\"] = []string{\"Accept\"}; h.Del(\"vary\"); h.Add(\"Vary\", \"Cookie\"); h[\"vary\"] = []string{\"Cookie\"} }\n")
	assertCount(t, ds, contracts.RuleVarySet, 2)
}

func TestVaryMapAppendToItselfIsQuiet(t *testing.T) {
	src := "package middleware\nimport \"net/http\"\nfunc mark(w http.ResponseWriter, h http.Header, other []string) {\n\th[\"Vary\"] = append(h[\"Vary\"], \"Origin\")\n\tw.Header()[\"Vary\"] = append(w.Header()[\"Vary\"], \"Accept\", \"Cookie\")\n\th[\"Vary\"] = append(other, \"Origin\")\n\th[\"Vary\"] = append([]string(nil), \"Origin\")\n\th[\"Vary\"] = append(w.Header()[\"Vary\"], \"Origin\")\n}\n"
	for _, d := range assertCount(t, fixture1(t, "cache.go", src), contracts.RuleVarySet, 3) {
		if d.Line <= lineOf(src, "Cookie") {
			t.Errorf("self-append on line %d must stay quiet: %v", d.Line, d)
		}
	}
}

func TestVaryMapAssignIsReported(t *testing.T) {
	ds := fixture1(t, "cache.go", "package middleware\nimport \"net/http\"\nfunc mark(w http.ResponseWriter, h http.Header) {\n\tw.Header()[\"Vary\"] = []string{\"Accept\"}\n\th[\"Vary\"] = nil\n}\n")
	assertCount(t, ds, contracts.RuleVarySet, 2)
}

func TestVaryMapAppendAndReadAreQuiet(t *testing.T) {
	ds := fixture1(t, "cache.go", "package middleware\nimport \"net/http\"\nfunc mark(w http.ResponseWriter) []string { w.Header()[\"Vary\"] = append(w.Header()[\"Vary\"], \"Accept\"); w.Header()[\"Cache-Control\"] = []string{\"no-store\"}; return w.Header()[\"Vary\"] }\n")
	assertNot(t, ds, contracts.RuleVarySet, "append and read")
}

// --- GOFASTR1411: fetch-metadata ---

func TestFetchMetadataCopyIsReported(t *testing.T) {
	ds := fixture1(t, "token.go", "package setup\nimport \"net/http\"\nfunc rejectCrossSiteForm(w http.ResponseWriter, r *http.Request) bool { if sfs := r.Header.Get(\"Sec-Fetch-Site\"); sfs == \"cross-site\" { http.Error(w, \"forbidden\", 403); return true }; return false }\n")
	assertOne(t, ds, contracts.RuleFetchMetadata, "IsCrossSiteRequest")
}

func TestFetchMetadataMapAndHelperFormsAreReported(t *testing.T) {
	ds := fixture1(t, "csrf.go", "package csrf\nimport \"net/http\"\nfunc crossSite(h http.Header) bool { return h[\"Sec-Fetch-Site\"][0] == \"cross-site\" }\nfunc sameSite(h http.Header) bool { return h.Get(\"Sec-Fetch-Site\") == \"same-site\" }\n")
	assertCount(t, ds, contracts.RuleFetchMetadata, 2)
}

func TestFetchMetadataHandlerAndCallersAreQuiet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"core/handler/crosssite.go": "package handler\nimport \"net/http\"\nfunc IsCrossSiteRequest(r *http.Request) bool { return r.Header.Get(\"Sec-Fetch-Site\") == \"cross-site\" }\n",
		"route.go":                  "package app\nimport (\"net/http\"; \"example.com/app/core/handler\")\nfunc post(w http.ResponseWriter, r *http.Request) { if !handler.IsCrossSiteRequest(r) { http.Error(w, \"forbidden\", 403) } }\n",
	})
	assertNot(t, ds, contracts.RuleFetchMetadata, "core/handler and caller")
}

func TestFetchMetadataProseAndOtherHeadersAreQuiet(t *testing.T) {
	ds := fixture1(t, "screen.go", "package site\nimport \"net/http\"\ntype ticket struct{ Body string }\nvar tickets = []ticket{{Body: \"Suspecting the Sec-Fetch-Site cookie guard.\"}}\nfunc agent(r *http.Request) string { return r.Header.Get(\"User-Agent\") }\n")
	assertNot(t, ds, contracts.RuleFetchMetadata, "prose and other headers")
}

func TestFetchMetadataCaseAndValuesReported(t *testing.T) {
	ds := fixture1(t, "guard.go", "package guard\nimport \"net/http\"\nfunc lower(r *http.Request) bool { return r.Header.Get(\"sec-fetch-site\") == \"cross-site\" }\nfunc all(r *http.Request) []string { return r.Header.Values(\"Sec-Fetch-Site\") }\n")
	assertCount(t, ds, contracts.RuleFetchMetadata, 2)
}

// --- spellings, redaction, and sweep_security ---

func TestSecurityRulesFireOnEverySpelling(t *testing.T) {
	cases := []struct {
		name, rule, src string
		want            []int
	}{
		{"cookie under an import alias", contracts.RuleInsecureCookie, "package main\nimport nethttp \"net/http\"\nfunc f(w nethttp.ResponseWriter, v string) {\n\tnethttp.SetCookie(w, &nethttp.Cookie{Name: \"sid\", Value: v})\n}\n", []int{4}},
		{"a local package named http is not net/http", contracts.RuleInsecureCookie, "package main\nimport http \"example.com/app/myhttp\"\nfunc f(v string) any { return http.Cookie{Name: \"sid\", Value: v} }\n", nil},
		{"nor is a package named http whose path ends in another word", contracts.RuleInsecureCookie, "package main\nimport \"example.com/app/myhttp\"\nfunc f(v string) any { return http.Cookie{Name: \"sid\", Value: v} }\n", nil},
		{"render.HTML over Sprintf, Sprint, a split and a nested call", contracts.RuleHTMLConcat, "package main\nimport (\"fmt\"; r \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc f(name string, esc func(string) string) []r.HTML {\n\treturn []r.HTML{\n\t\tr.HTML(fmt.Sprintf(\"<p>%s</p>\", name)),\n\t\tr.HTML(fmt.Sprint(\"<p>\", name, \"</p>\")),\n\t\tr.HTML(\"<p>\" +\n\t\t\tname + \"</p>\"),\n\t\tr.HTML(esc(name) + \"</p>\"),\n\t}\n}\n", []int{5, 6, 7, 9}},
		{"render.HTML over a non-literal format, strings.Join and a built local", contracts.RuleHTMLConcat, "package main\nimport (\"fmt\"; \"strings\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc f(tmpl, name string, parts []string) []render.HTML {\n\ts := \"<p>\" + name + \"</p>\"\n\tvar t = fmt.Sprintf(\"<b>%s</b>\", name)\n\treturn []render.HTML{\n\t\trender.HTML(fmt.Sprintf(tmpl)),\n\t\trender.HTML(strings.Join(parts, \"\")),\n\t\trender.HTML(s),\n\t\trender.HTML(t),\n\t}\n}\n", []int{7, 8, 9, 10}},
		{"render.HTML over a constant local, Join of literals and a plain variable stays quiet", contracts.RuleHTMLConcat, "package main\nimport (\"strings\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc f(trusted string) []render.HTML {\n\ts := \"<p>\" + \"</p>\"\n\treturn []render.HTML{render.HTML(s), render.HTML(strings.Join([]string{\"<p>\", \"</p>\"}, \"\")), render.HTML(trusted)}\n}\n", nil},
		{"render.HTML over constants stays quiet", contracts.RuleHTMLConcat, "package main\nimport (\"fmt\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc f() []render.HTML { return []render.HTML{render.HTML(fmt.Sprintf(\"<p>%d</p>\", 3)), render.HTML(\"<p>\" +\n\"</p>\")} }\n", nil},
		{"a secret-named literal passes the entropy gate only with three character classes and a digit", contracts.RuleHardcodedSecret, "package main\nvar dbPassword = \"Xk9$mQ2vLp8#nR4tZ\"\nvar apiToken = \"abcdefghijklmnopqrstuvwx\"\nvar sessionSecret = \"aaaa bbbb cccc 1234 XY\"\nvar clientSecret = \"ABCDEFGH-12345678-90\"\nvar privateKey = \"9f3c2a1b8e7d6c5f!!aa\"\nvar passwd = \"ONLYUPPER!!!!!!!!nodigits\"\nvar shortToken = \"aB3$\"\nvar pageTitle = \"Xk9$mQ2vLp8#nR4tZ\"\n", []int{2, 6}},
		{"a forwarded proto reaches a scheme through a call, an index, a pointer hop and a URL builder", contracts.RuleForwardedProtoEnum, "package origin\nimport (\"net/http\"; \"net/url\"; \"strings\")\n" +
			"func lowered(r *http.Request) *url.URL { p := r.Header.Get(\"X-Forwarded-Proto\"); return &url.URL{Scheme: strings.ToLower(p), Host: r.Host} }\n" +
			"func indexed(r *http.Request) *url.URL { p := r.Header.Get(\"X-Forwarded-Proto\"); return &url.URL{Scheme: string(p[0]), Host: r.Host} }\n" +
			"func hopped(r *http.Request) *url.URL { p := r.Header.Get(\"X-Forwarded-Proto\"); return &url.URL{Scheme: *(&p), Host: r.Host} }\n" +
			"func built(r *http.Request) string { p := r.Header.Get(\"X-Forwarded-Proto\"); return buildURL(p, r.Host) }\n" +
			"func unrelated(r *http.Request) *url.URL { p := r.Header.Get(\"X-Forwarded-Proto\"); _ = p; return &url.URL{Scheme: strings.ToLower(r.Host), Path: p} }\n", []int{3, 4, 5, 6}},
		{"only an http/https enum over the header value quiets a reflected scheme", contracts.RuleForwardedProtoEnum, "package origin\nimport (\"net/http\"; \"strings\")\n" +
			"func switched(r *http.Request) string { p := r.Header.Get(\"x-forwarded-proto\"); switch p { case \"http\", \"https\": return p + \"://\" + r.Host }; return \"\" }\n" +
			"func folded(r *http.Request) string { p := r.Header.Get(\"X-Forwarded-Proto\"); if strings.EqualFold(p, \"https\") { return p + \"://\" + r.Host }; return \"\" }\n" +
			"func foldedOther(r *http.Request) string { p := r.Header.Get(\"X-Forwarded-Proto\"); if strings.EqualFold(p, \"wss\") { return p + \"://\" + r.Host }; return \"\" }\n" +
			"func otherTag(r *http.Request) string { p := r.Header.Get(\"X-Forwarded-Proto\"); switch r.Method { case \"https\": return p + \"://\" + r.Host }; return \"\" }\n" +
			"func otherCases(r *http.Request) string { p := r.Header.Get(\"X-Forwarded-Proto\"); switch p { case \"ws\": return p + \"://\" + r.Host }; return \"\" }\n", []int{5, 6, 7}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ruleLines(t, tc.rule, tc.src); !slices.Equal(got, tc.want) {
				t.Errorf("%s lines %v, want %v", tc.rule, got, tc.want)
			}
		})
	}
}

func TestHardcodedSecretIsRedactedInEveryFormat(t *testing.T) {
	const secret = "sk-live-QQ77zzWWvvUU11223344aabb"
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "cfg.go": "package main\nvar apiKey = \"" + secret + "\"\n"})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"security"}})
	if err != nil {
		t.Fatal(err)
	}
	d := assertHas(t, report.Diagnostics, contracts.RuleHardcodedSecret)
	if strings.Contains(d.Snippet, secret) || strings.Contains(d.Message, secret) {
		t.Errorf("secret leaked in diagnostic: %+v", d)
	}
	jsonOut, err := contracts.FormatJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	sarifOut, err := contracts.FormatSARIF(report, "test")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"--json": string(jsonOut), "--sarif": string(sarifOut), "text": contracts.FormatText(report, contracts.TextOptions{})} {
		if strings.Contains(body, secret) {
			t.Errorf("%s output echoes the secret", name)
		}
	}
}

func TestSweepSecuritySQLDynamicIdentifierStaysQuiet(t *testing.T) {
	src := "package main\nimport \"fmt\"\ntype request struct{ Table string }\nfunc f(table string, req request) []string {\n\treturn []string{\n\t\tfmt.Sprintf(\"SELECT * FROM %s WHERE id = $1\", table),\n\t\tfmt.Sprintf(\"SELECT * FROM %s WHERE id = $1\", req.Table),\n\t}\n}\n"
	if got := ruleLines(t, contracts.RuleSQLStringConcat, src); !slices.Equal(got, []int{7}) {
		t.Errorf("want [7], got %v", got)
	}
}

func TestSweepSecuritySQLInsertOrIgnoreIsAStatement(t *testing.T) {
	src := "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, name string) {\n\t_, _ = db.Exec(\"INSERT OR IGNORE INTO tags (name) VALUES ('\" + name + \"')\")\n}\n"
	if got := ruleLines(t, contracts.RuleSQLStringConcat, src); !slices.Equal(got, []int{4}) {
		t.Errorf("want [4], got %v", got)
	}
}

func TestSweepSecurityCSRFCountsEachForm(t *testing.T) {
	src := "package main\nvar CSRFInputFromCtx = func(any) string { return \"\" }\nfunc pages(ctx any) []string {\n\treturn []string{\n\t\t`<form method=\"POST\" action=\"/a\">` + CSRFInputFromCtx(ctx) + `</form>`,\n\t\t`<form method=\"POST\" action=\"/b\"></form>`,\n\t}\n}\n"
	if got := ruleLines(t, contracts.RuleFormWithoutCSRF, src); len(got) != 1 {
		t.Errorf("want 1 finding, got %v", got)
	}
	exempt := strings.Replace(src, "\treturn []string", "\t// csrf-exempt: /b is a public search form\n\treturn []string", 1)
	if got := ruleLines(t, contracts.RuleFormWithoutCSRF, exempt); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepSecurityCookieExplicitFalseIsNotProtection(t *testing.T) {
	src := "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, v string) {\n\thttp.SetCookie(w, &http.Cookie{Name: \"sid\", Value: v, HttpOnly: false, Secure: true, SameSite: http.SameSiteLaxMode})\n}\n"
	if got := ruleLines(t, contracts.RuleInsecureCookie, src); !slices.Equal(got, []int{4}) {
		t.Errorf("want [4], got %v", got)
	}
}

func TestSweepSecurityCookieFixAnchorsOnTheLiteralTail(t *testing.T) {
	ds := fixture1(t, "h.go", "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, v string) {\n\thttp.SetCookie(w, &http.Cookie{\n\t\tName:  \"sid\",\n\t\tValue: v,\n\t})\n}\n")
	d := assertHas(t, ds, contracts.RuleInsecureCookie)
	if d.Fix == nil || len(d.Fix.Edits) != 1 || d.Fix.Edits[0].Old != ",\n\t}" {
		t.Fatalf("unexpected fix: %+v", d.Fix)
	}
}

func TestSweepSecurityForwardedProtoUnreflectedReadStaysQuiet(t *testing.T) {
	src := "package main\nimport (\"log\"; \"net/http\")\nfunc f(w http.ResponseWriter, r, out *http.Request) { if r.Header.Get(\"X-Forwarded-Proto\") != \"\" { log.Print(\"behind\") }; out.Header.Set(\"X-Forwarded-Proto\", \"https\") }\n"
	if got := ruleLines(t, contracts.RuleForwardedProtoEnum, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepSecurityZeroArgReadNeedsCoreStream(t *testing.T) {
	src := "package main\nimport \"encoding/json\"\ntype journal struct{}\nfunc (j *journal) Read() ([]byte, error) { return nil, nil }\nfunc f(j *journal) { raw, _ := j.Read(); var v any; _ = json.Unmarshal(raw, &v) }\n"
	if got := ruleLines(t, contracts.RuleRawJSONBodyDecode, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepSecurityMethodResultReadsOnlySourceFields(t *testing.T) {
	src := "package main\nimport (\"encoding/json\"; \"io\"; \"net/http\"; \"os/exec\")\ntype client struct{ stdout io.ReadCloser }\nfunc start(cmd *exec.Cmd) *client { p, _ := cmd.StdoutPipe(); return &client{stdout: p} }\n" +
		"type rpcError struct{ Message []byte }\nfunc (e *rpcError) Text() []byte { return nil }\n" +
		"func handle(w http.ResponseWriter, r *http.Request) { raw, _ := io.ReadAll(r.Body); e := &rpcError{}; e.Message = raw }\n" +
		"func render(e *rpcError) { var v any; _ = json.Unmarshal(e.Text(), &v) }\n"
	if got := ruleLines(t, contracts.RuleRawJSONBodyDecode, src); got != nil {
		t.Errorf("want none, got %v", got)
	}
}

func TestSweepSecurityURLAttrSlotsAndVerbIndex(t *testing.T) {
	src := "package main\nimport (\"fmt\"; \"strings\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc f(b *strings.Builder, u string) string {\n\tb.WriteString(\"<div data-src=\\\"\" + render.Escape(u) + \"\\\">\")\n\treturn fmt.Sprintf(\"<p style=\\\"width:100%%\\\"><a href=\\\"%s\\\">\", render.Escape(u))\n}\n"
	if got := ruleLines(t, contracts.RuleURLAttrEscape, src); !slices.Equal(got, []int{5}) {
		t.Errorf("want [5], got %v", got)
	}
}

func TestSweepSecurityURLAttrGlueAndReassignedRoot(t *testing.T) {
	src := "package main\nimport (\"html\"; \"strings\")\nfunc f(b *strings.Builder, raw string) {\n\tb.WriteString(\"<a href=\\\"\" + \"/\" + html.EscapeString(raw) + \"\\\">\")\n\tu := \"/home\"\n\tu = raw\n\tb.WriteString(\"<a href=\\\"\" + html.EscapeString(u) + \"\\\">\")\n}\n"
	if got := ruleLines(t, contracts.RuleURLAttrEscape, src); !slices.Equal(got, []int{4, 7}) {
		t.Errorf("want [4 7], got %v", got)
	}
}
