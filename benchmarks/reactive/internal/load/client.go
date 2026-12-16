// Package load is the reactive benchmark's load generator. It runs in its
// own process, starts the SUT as a child with the resource limits applied,
// drives headless clients that speak the SUT's real protocol (page load,
// the one SSE bus, JSON actions) and checks what every client ends up
// seeing against the database.
package load

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// rowView is what a client shows for one issue.
type rowView struct {
	Version, Blocked, Assignee int
	Seq                        uint64
	Status, Priority           string
}

// receipt is one pushed fragment as it arrived.
type receipt struct {
	at      time.Time
	island  string
	causeID int
	causeV  int
	// version is what the fragment shows: the row's version, the doc's
	// revision or the cursor's sequence, whatever write caused the push.
	version int
	attrs   map[string]string
	// sent is when the live sync that brought it started; dependent marks
	// a row a sync re-sent at the same version because its blocker count
	// moved. Both are unset on the baseline's pushes.
	sent      time.Time
	dependent bool
}

type client struct {
	user    int
	kind    string // "list", "doc", or "issue" (one issue's live fields)
	screen  string
	project int
	doc     int
	issue   int // the issue an "issue" client shows
	root    string
	http    *http.Client
	session string
	token   string // bench principal, sent as Authorization
	sseURL  string
	slow    bool // reads its stream at slowBytesPerSecond

	mu        sync.Mutex
	rows      map[int]rowView
	state     string
	stateSeq  uint64
	docRev    int
	docSeq    uint64
	receipts  []receipt
	stream    io.Closer
	streamErr error
	streamGen int
	lastEvent time.Time
	// gaps are the windows in which this client had no stream, for
	// reconnect accounting: [closed, resynced).
	gaps [][2]time.Time
	// fetching is the doc snapshot fetch in flight; refetch is set when a
	// newer notice arrived meanwhile.
	fetching, refetch bool
	docReads          []span
	docVisible        []stamp // revision visible after a snapshot read
	live              liveState
	onScreen          func(*client, string)
	pageReads         []span
	refreshVisible    []stamp // state ok again after a grant
	revokeVisible     []stamp // revoked marker arrived
	errs              []string
}

type span struct{ start, end time.Time }
type stamp struct {
	id int
	at time.Time
}

const slowBytesPerSecond = 2048

var sseMeta = regexp.MustCompile(`<meta name="gofastr-sse" content="([^"]+)"`)

func newClient(root string, transport http.RoundTripper, user int, kind string) (*client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	c := &client{user: user, kind: kind, root: root, rows: map[int]rowView{},
		http: &http.Client{Transport: transport, Jar: jar, Timeout: 0}}
	c.project = fixture.ViewProject(user)
	c.doc = fixture.DocOfProject(c.project)
	switch kind {
	case "doc":
		c.screen = "/d/" + strconv.Itoa(c.doc)
	case "issue":
		c.issue = fixture.ContendedIssue(c.project)
		c.screen = "/i/" + strconv.Itoa(c.issue)
	default:
		c.screen = "/p/" + strconv.Itoa(c.project)
	}
	return c, nil
}

func (c *client) fail(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.errs) < 20 {
		c.errs = append(c.errs, fmt.Sprintf(format, args...))
	}
}

func (c *client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.root+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.session != "" {
		req.Header.Set(wire.SessionHeader, c.session)
	}
	c.authorize(req)
	return c.http.Do(req)
}

// call runs a request and reads the whole body.
func (c *client) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	res, err := c.do(ctx, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	return res.StatusCode, b, err
}

func (c *client) login(ctx context.Context) error {
	code, b, err := c.call(ctx, "POST", "/__bench/login?user="+strconv.Itoa(c.user), nil)
	if err == nil && code != http.StatusOK {
		err = fmt.Errorf("login %d: status %d", c.user, code)
	}
	var resp struct{ Token string }
	if err == nil {
		err = json.Unmarshal(b, &resp)
	}
	c.token = resp.Token
	return err
}

func (c *client) authorize(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", wire.AuthScheme+" "+c.token)
	}
}

// loadPage reads the screen and applies it as the newest state it has.
func (c *client) loadPage(ctx context.Context) error {
	start := time.Now()
	code, b, err := c.call(ctx, "GET", c.screen, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("page %s: status %d", c.screen, code)
	}
	page := string(b)
	m := sseMeta.FindStringSubmatch(page)
	if m == nil {
		return fmt.Errorf("page %s: no gofastr-sse meta", c.screen)
	}
	sse := html.UnescapeString(m[1])
	u, err := url.Parse(sse)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pageReads = append(c.pageReads, span{start, time.Now()})
	c.sseURL, c.session = sse, u.Query().Get("session")
	c.livePage(page)
	for _, st := range wire.Elements(page, "screen") {
		seq := uint64(wire.Int(st, "seq"))
		if seq >= c.stateSeq {
			c.state, c.stateSeq = st["state"], seq
		}
	}
	if c.kind == "doc" {
		for _, d := range wire.Elements(page, "rev") {
			c.applyDoc(d)
		}
		return nil
	}
	for _, r := range wire.Elements(page, "issue") {
		c.applyRow(r)
	}
	return nil
}

func (c *client) applyRow(a map[string]string) {
	id := wire.Int(a, "issue")
	seq := uint64(wire.Int(a, "seq"))
	if cur, ok := c.rows[id]; ok && seq < cur.Seq {
		return
	}
	c.rows[id] = rowView{Version: wire.Int(a, "v"), Blocked: wire.Int(a, "blocked"), Assignee: wire.Int(a, "assignee"),
		Seq: seq, Status: a["status"], Priority: a["priority"]}
}

func (c *client) applyDoc(a map[string]string) {
	seq := uint64(wire.Int(a, "seq"))
	if rev := wire.Int(a, "rev"); rev > c.docRev || seq > c.docSeq && rev >= c.docRev {
		c.docRev, c.docSeq = rev, seq
	}
}

// connect opens the SSE stream and starts its reader.
func (c *client) connect(ctx context.Context, onScreen func(*client, string)) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.root+c.sseURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	c.authorize(req)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return fmt.Errorf("sse %d: status %d", c.user, res.StatusCode)
	}
	c.mu.Lock()
	c.onScreen = onScreen
	c.stream = res.Body
	c.streamGen++
	gen := c.streamGen
	c.mu.Unlock()
	var body io.Reader = res.Body
	if c.slow {
		body = &throttled{r: res.Body, rate: slowBytesPerSecond}
	}
	ready := make(chan struct{})
	go c.read(ctx, body, gen, ready, onScreen)
	select {
	case <-ready:
		return nil
	case <-time.After(10 * time.Second):
		return fmt.Errorf("sse %d: no connected comment", c.user)
	}
}

// disconnect closes the stream, as a tab losing its network would.
func (c *client) disconnect() {
	c.mu.Lock()
	s := c.stream
	c.stream = nil
	c.live.conn = "" // no sync until the next stream names its connection
	c.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (c *client) read(ctx context.Context, body io.Reader, gen int, ready chan struct{}, onScreen func(*client, string)) {
	br := bufio.NewReaderSize(body, 32<<10)
	signal := sync.OnceFunc(func() { close(ready) })
	defer signal()
	var event string
	var id uint64
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			c.mu.Lock()
			if c.streamGen == gen && ctx.Err() == nil && c.stream != nil {
				c.streamErr = err
			}
			c.mu.Unlock()
			return
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "id:"):
			id, _ = strconv.ParseUint(strings.TrimSpace(line[len("id:"):]), 10, 64)
			continue
		case strings.HasPrefix(line, "data:") && event == "live":
			c.liveFrame(ctx, strings.TrimSpace(line[len("data:"):]), id)
			continue
		case strings.HasPrefix(line, "data:"):
			c.liveIDFrame(id)
		case line == "":
			id = 0
		}
		event = c.line(line, event, signal, onScreen)
	}
}

// line handles one line of the event stream and returns the event name in
// force after it. The first comment line means the stream is connected.
func (c *client) line(line, event string, connected func(), onScreen func(*client, string)) string {
	switch {
	case strings.HasPrefix(line, ":"):
		connected()
	case strings.HasPrefix(line, "event:"):
		return strings.TrimSpace(line[len("event:"):])
	case strings.HasPrefix(line, "data:") && event == "island":
		var p struct{ Island, HTML string }
		if err := json.Unmarshal([]byte(strings.TrimSpace(line[len("data:"):])), &p); err != nil {
			c.fail("bad island payload: %v", err)
			return event
		}
		c.receive(p.Island, p.HTML, onScreen)
	case line == "":
		return ""
	}
	return event
}

func (c *client) receive(island, fragment string, onScreen func(*client, string)) {
	now := time.Now()
	a := wire.Attrs(fragment)
	id, v := wire.Cause(a)
	shown := wire.Int(a, "v")
	switch {
	case strings.HasPrefix(island, wire.CursorIsland):
		id, v = wire.Int(a, "cursor"), wire.Int(a, "cseq")
		shown = v
	case strings.HasPrefix(island, wire.DocIsland):
		shown = wire.Int(a, "rev")
	}
	c.mu.Lock()
	c.lastEvent = now
	c.receipts = append(c.receipts, receipt{at: now, island: island, causeID: id, causeV: v, version: shown, attrs: a})
	var screenState string
	switch {
	case strings.HasPrefix(island, wire.IssueIsland):
		if c.kind == "list" && c.state != wire.ScreenRevoked {
			c.applyRow(a)
		}
	case strings.HasPrefix(island, wire.DocIsland):
		// A notice only says a newer revision exists; the tab reads the
		// snapshot to show it.
		if wire.Int(a, "rev") > c.docRev {
			screenState = "doc"
		}
	case island == wire.ScreenIsland:
		seq := uint64(wire.Int(a, "seq"))
		if seq >= c.stateSeq {
			c.state, c.stateSeq = a["state"], seq
			if c.state == wire.ScreenRevoked {
				clear(c.rows)
				c.revokeVisible = append(c.revokeVisible, stamp{0, now})
			}
			screenState = c.state
		}
	}
	c.mu.Unlock()
	if screenState != "" && onScreen != nil {
		onScreen(c, screenState)
	}
}

// fetchDoc reads the snapshot after a notice, keeping one read in flight
// and reading again when a newer notice arrived meanwhile.
func (c *client) fetchDoc(ctx context.Context) {
	c.mu.Lock()
	if c.fetching {
		c.refetch = true
		c.mu.Unlock()
		return
	}
	c.fetching = true
	c.mu.Unlock()
	for {
		start := time.Now()
		rev, err := c.readDoc(ctx)
		end := time.Now()
		c.mu.Lock()
		switch {
		case err != nil && ctx.Err() == nil:
			c.errs = append(c.errs, "doc read: "+err.Error())
		case err == nil:
			c.docReads = append(c.docReads, span{start, end})
			c.docRev = max(c.docRev, rev)
			c.docVisible = append(c.docVisible, stamp{rev, end})
		}
		again := c.refetch && ctx.Err() == nil
		c.refetch = false
		if !again {
			c.fetching = false
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
}

// readDoc reads the document snapshot and returns its revision.
func (c *client) readDoc(ctx context.Context) (int, error) {
	code, b, err := c.call(ctx, "GET", "/api/documents/"+strconv.Itoa(c.doc), nil)
	if err != nil {
		return 0, err
	}
	if code != http.StatusOK {
		return 0, fmt.Errorf("status %d", code)
	}
	var snap struct{ Revision int }
	err = json.Unmarshal(b, &snap)
	return snap.Revision, err
}

// throttled reads at most rate bytes per second, the way a client on a
// congested link drains its stream.
type throttled struct {
	r    io.Reader
	rate int
}

func (t *throttled) Read(p []byte) (int, error) {
	const tick = 125 * time.Millisecond
	chunk := t.rate / 8
	if len(p) > chunk {
		p = p[:chunk]
	}
	time.Sleep(tick)
	return t.r.Read(p)
}

var (
	errStopped   = errors.New("stopped")
	errNoTrigger = errors.New("the page has no write trigger for that value")
)
