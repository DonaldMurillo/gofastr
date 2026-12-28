package textsafe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type cyclicStringer struct{ self *cyclicStringer }

func (c *cyclicStringer) String() string { return fmt.Sprint(c.self) }

type cyclicStateErr struct{ m map[string]any }

func (e *cyclicStateErr) Error() string { return "bad state: " + fmt.Sprint(e.m) }

type layerErr struct{ err error }

func (e *layerErr) Error() string { return "layer: " + e.err.Error() }
func (e *layerErr) Unwrap() error { return e.err }

type nestedPanicStringer struct{}

func (nestedPanicStringer) String() string { panic(nestedPanicStringer{}) }

type errString string

func (e errString) Error() string { return string(e) }

type sharedErr struct{ a, b *sharedErr }

func (*sharedErr) Error() string { return "boom" }

type rowsErr struct{ rows [][]byte }

func (*rowsErr) Error() string { return "ok" }

type deepFieldErr struct{ p *level }
type level struct {
	next *level
	m    map[string]int
}

func (*deepFieldErr) Error() string { return "ok" }

type loopErr struct{ next *loopErr }

func (e *loopErr) Error() string { return "loop: " + e.next.Error() }
func (e *loopErr) Unwrap() error { return e.next }

type innerErr struct{ msg string }

func (e *innerErr) Error() string { return e.msg }

type outer struct {
	inner innerErr
	m     map[string]any
}
type aliasErr struct{ o *outer }

func (e *aliasErr) Error() string { return fmt.Sprint(e.o.m) }
func (e *aliasErr) Unwrap() error { return &e.o.inner }

type multiErr []error

func (m multiErr) Error() string { return fmt.Sprint([]error(m)) }

type sliceErr struct{ all multiErr }

func (e *sliceErr) Error() string   { return e.all.Error() }
func (e *sliceErr) Unwrap() []error { return []error{e.all[:1]} }

type cycRowsErr struct {
	rows []struct{ m map[string]any }
	grid [][1]map[string]any
}

func (e *cycRowsErr) Error() string { return fmt.Sprint(e.rows, e.grid) }

type mapsErr struct{ maps []map[int]int }

func (*mapsErr) Error() string { return "ok" }

func TestRecoveredStripsControlBytes(t *testing.T) {
	got := Recovered("bad \x1b]0;pwned\x07 \u202e \u203a end")
	for _, r := range got {
		if IsUnsafe(r) {
			t.Fatalf("Recovered left %U in %q", r, got)
		}
	}
	if !strings.HasPrefix(got, "bad ") || !strings.HasSuffix(got, " end") {
		t.Fatalf("mangled visible text: %q", got)
	}
}

func TestRecoveredTruncates(t *testing.T) {
	got := Recovered(strings.Repeat("é", maxRecoveredLen))
	if len(got) > maxRecoveredLen || !strings.HasSuffix(got, truncateMarker) || !strings.HasPrefix(got, "éé") {
		t.Fatalf("Recovered = %d bytes (%q)", len(got), got[:min(len(got), 20)])
	}
}

func TestRecoveredCapsAtFourKiBOnARuneBoundary(t *testing.T) {
	got := Recovered("a" + strings.Repeat("é", 4096))
	body, ok := strings.CutSuffix(got, truncateMarker)
	if !ok || len(got) > 4096 || len(got) < 4090 || !utf8.ValidString(body) {
		t.Fatalf("Recovered = %d bytes (valid=%v marker=%v)", len(got), utf8.ValidString(body), ok)
	}
}

func TestRecoveredRendersErrors(t *testing.T) {
	if got := Recovered(errString("boom")); got != "boom" {
		t.Fatalf("got %q, want boom", got)
	}
}

func TestRecoveredHandlesCyclicAndDeepValues(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	s := make([]any, 1)
	s[0] = s
	type node struct{ next *node }
	n := &node{}
	n.next = n
	var deep *node
	for range maxRecoveredDepth + 2 {
		deep = &node{next: deep}
	}
	cs := &cyclicStringer{}
	cs.self = cs
	for _, tc := range []struct {
		v    any
		want string
	}{
		{m, "<map[string]interface {}>"}, {s, "<[]interface {}>"},
		{n, "<*textsafe.node>"}, {deep, "<*textsafe.node>"},
		{cs, "<*textsafe.cyclicStringer>"}, {map[string]int{"a": 1}, "map[a:1]"},
		{[1]int{7}, "[7]"}, {nil, "<nil>"},
	} {
		if got := Recovered(tc.v); got != tc.want {
			t.Fatalf("Recovered(%T) = %q, want %q", tc.v, got, tc.want)
		}
	}
	if Recovered(nestedPanicStringer{}) == "" {
		t.Fatal("panicking Stringer returned empty string")
	}
}

func TestRecoveredKeepsMessageOfDeepErrors(t *testing.T) {
	err, want := errors.New("root cause"), "root cause"
	for i := range 5 {
		err = fmt.Errorf("layer %d: %w", i, err)
		want = fmt.Sprintf("layer %d: %s", i, want)
	}
	if got := Recovered(err); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	resp, getErr := (&http.Client{Timeout: 2 * time.Second}).Get("http://127.0.0.1:1/x")
	if getErr == nil {
		resp.Body.Close()
		t.Skip("something listening on 127.0.0.1:1")
	}
	var ue *url.Error
	if !errors.As(getErr, &ue) || Recovered(getErr) != getErr.Error() {
		t.Fatalf("Recovered(*url.Error) = %q, err=%T", Recovered(getErr), getErr)
	}
}

func TestRecoveredDoesNotCallErrorOnCyclicData(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	e := &cyclicStateErr{m: m}
	if got := Recovered(e); got != "<*textsafe.cyclicStateErr>" {
		t.Fatalf("got %q", got)
	}
	var wrapped error = e
	for range 5 {
		wrapped = &layerErr{err: wrapped}
	}
	if got := Recovered(wrapped); got != "<*textsafe.layerErr>" {
		t.Fatalf("got %q", got)
	}
}

func TestRecoveredBoundsWorkOnSharedSubtrees(t *testing.T) {
	var n *sharedErr
	for range 28 {
		n = &sharedErr{a: n, b: n}
	}
	start := time.Now()
	if got := Recovered(n); got != "<*textsafe.sharedErr>" || time.Since(start) > time.Second {
		t.Fatalf("shared subtrees: %q (%v)", got, time.Since(start))
	}
	if got := Recovered(make([]*int, 2*maxRecoveredNodes)); got != "<[]*int>" {
		t.Fatalf("many ptrs: %.40q", got)
	}
	blob, rows := make([]byte, 1<<20), make([][]byte, 1024)
	for i := range rows {
		rows[i] = blob
	}
	start = time.Now()
	if got := Recovered(&rowsErr{rows: rows}); got != "ok" || time.Since(start) > time.Second {
		t.Fatalf("shared rows: %.40q (%v)", got, time.Since(start))
	}
	if got := Recovered(make([]int, 2*maxRecoveredNodes)); !strings.HasPrefix(got, "[0 0 ") {
		t.Fatalf("long []int: %.40q", got)
	}
}

func TestRecoveredWalksEachErrorLayer(t *testing.T) {
	l := &level{m: map[string]int{"a": 1}}
	for range 4 {
		l = &level{next: l}
	}
	if got := Recovered(&deepFieldErr{p: l}); got != "<*textsafe.deepFieldErr>" {
		t.Fatalf("deep map field: %q", got)
	}
	err := errors.New("root")
	for range 20 {
		err = fmt.Errorf("w: %w", err)
	}
	if got := Recovered(err); !strings.HasSuffix(got, "w: w: root") {
		t.Fatalf("20 wraps: %q", got)
	}
	for range 50 {
		err = fmt.Errorf("w: %w", err)
	}
	if got := Recovered(err); got != "<*fmt.wrapError>" {
		t.Fatalf("70 wraps: %q", got)
	}
	shared := errors.New("shared")
	if got := Recovered(errors.Join(shared, shared)); got != "sharedshared" {
		t.Fatalf("Join(e, e): %q", got)
	}
	a, b := &loopErr{}, &loopErr{}
	a.next, b.next = b, a
	if got := Recovered(a); got != "<*textsafe.loopErr>" {
		t.Fatalf("Unwrap cycle: %q", got)
	}
	cm := map[string]any{}
	cm["self"] = cm
	if got := Recovered(errors.Join(errors.New("fine"), &cyclicStateErr{m: cm})); got != "<*errors.joinError>" {
		t.Fatalf("Join cyclic: %q", got)
	}
}

func TestRecoveredSkipsOnlyTheUnwrappedError(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	for _, tc := range []struct {
		v    any
		want string
	}{
		{&aliasErr{o: &outer{inner: innerErr{msg: "inner"}, m: m}}, "<*textsafe.aliasErr>"},
		{&sliceErr{all: multiErr{errors.New("a"), errors.New("b"), &cyclicStateErr{m: m}}}, "<*textsafe.sliceErr>"},
		{&cycRowsErr{rows: []struct{ m map[string]any }{{m: m}}}, "<*textsafe.cycRowsErr>"},
		{&cycRowsErr{grid: [][1]map[string]any{{m}}}, "<*textsafe.cycRowsErr>"},
	} {
		if got := Recovered(tc.v); got != tc.want {
			t.Fatalf("Recovered(%T) = %q, want %q", tc.v, got, tc.want)
		}
	}
}

func TestRecoveredJoinsAreBoundedByBudgetNotLayers(t *testing.T) {
	errs := make([]error, 1000)
	for i := range errs {
		errs[i] = errors.New("e")
	}
	if got := Recovered(errors.Join(errs...)); got != strings.Repeat("e", 1000) {
		t.Fatalf("Join 1000 = %.40q", got)
	}
	w := fmt.Errorf("a: %w", fmt.Errorf("b: %w", fmt.Errorf("c: %w", errors.New("root"))))
	if got := Recovered(errors.Join(w, w)); got != "a: b: c: roota: b: c: root" {
		t.Fatalf("Join 3-wrap = %q", got)
	}
	wide := make([]error, 2*maxRecoveredNodes)
	for i := range wide {
		wide[i] = errors.New("e")
	}
	start := time.Now()
	if got := Recovered(errors.Join(wide...)); got != "<*errors.joinError>" || time.Since(start) > time.Second {
		t.Fatalf("wide Join = %.40q (%v)", got, time.Since(start))
	}
}

func TestRecoveredSkipsReferenceFreeMaps(t *testing.T) {
	big := make(map[int]int, 1<<16)
	for i := range 1 << 16 {
		big[i] = i
	}
	maps := make([]map[int]int, 1024)
	for i := range maps {
		maps[i] = big
	}
	start := time.Now()
	if got := Recovered(&mapsErr{maps: maps}); got != "ok" || time.Since(start) > time.Second {
		t.Fatalf("mapsErr = %q (%v)", got, time.Since(start))
	}
}

func TestRecoveredChargesUnwrappedErrorsToTheBudget(t *testing.T) {
	wide := make([]error, 2*maxRecoveredNodes)
	for i := range wide {
		wide[i] = errors.New("e")
	}
	w := &walk{budget: maxRecoveredNodes}
	if w.isSafeLayer(errors.Join(wide...), 0) || len(w.skip) > maxRecoveredNodes {
		t.Fatalf("budget exceeded: skip=%d", len(w.skip))
	}
}

func TestLogPanicRecoversAndScrubs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"unsafe characters", "boom\n\x1b[31m\u202e"},
		{"truncation", strings.Repeat("é", maxRecoveredLen)},
		{"nil panic", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })
			func() {
				defer LogPanic(context.Background(), "callback panicked")
				panic(tc.value)
			}()
			assertPanicLogRecord(t, output.Bytes(), tc.value)
		})
	}
}

func assertPanicLogRecord(t *testing.T, raw []byte, wantValue any) {
	t.Helper()
	if bytes.Count(raw, []byte{'\n'}) != 1 {
		t.Fatalf("want one record, got %q", string(raw))
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["level"] != "ERROR" || rec["msg"] != "callback panicked" {
		t.Fatalf("unexpected record: %v", rec)
	}
	logged, ok := rec["panic"].(string)
	if !ok || logged == "" || (wantValue != nil && logged != Recovered(wantValue)) {
		t.Fatalf("panic = %q, want %q", logged, Recovered(wantValue))
	}
	for _, r := range logged {
		if IsUnsafe(r) {
			t.Fatalf("panic contains unsafe %U", r)
		}
	}
	if stack, _ := rec["stack"].(string); !strings.Contains(stack, "TestLogPanicRecoversAndScrubs") {
		t.Fatalf("stack = %v", rec["stack"])
	}
	if pt, _ := rec["panic_type"].(string); pt == "" {
		t.Fatalf("panic_type empty")
	}
}

func TestLogPanicWithoutPanicIsSilent(t *testing.T) {
	var output bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	func() { defer LogPanic(context.Background(), "not panicked") }()
	if output.Len() != 0 {
		t.Fatalf("normal return logged %q", output.String())
	}
}

func TestPanicOrigin(t *testing.T) {
	const head = "goroutine 1 [running]:\nruntime/debug.Stack()\n\t/go/stack.go:1\n"
	const body = "app.boom()\n\t/app/boom.go:12\n"
	for name, tc := range map[string]struct{ in, want string }{
		"with panic frame": {head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n" + body, body},
		"no panic frame":   {head + body, head + body},
		"truncated panic":  {head + "panic({0x1, 0x2})", head + "panic({0x1, 0x2})"},
		"nothing after":    {head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n", head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n"},
	} {
		if got := PanicOrigin(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestLogRecoveredNilCtxAndExplicitStack(t *testing.T) {
	var output bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&output, nil))
	//nolint:staticcheck // intentionally testing nil ctx fallback
	LogRecovered(nil, log, "explicit stack", "kaboom", []byte("goroutine 1:\npanic(1)\n\tp.go:1\napp.fn()\n\tf.go:9\n"), "in", "test")
	var rec map[string]any
	if err := json.Unmarshal(output.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["panic"] != "kaboom" || rec["panic_type"] != "string" || rec["in"] != "test" || rec["stack"] != "app.fn()\n\tf.go:9\n" {
		t.Fatalf("unexpected log record: %v", rec)
	}
}
