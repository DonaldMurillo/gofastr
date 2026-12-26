package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/chat"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

// turnSummary is the one-line system note appended at the end of every
// agent turn. Verifies the user-facing format that lands in the chat
// log so future tweaks don't silently break the closure UX.
func TestTurnSummary(t *testing.T) {
	cases := []struct {
		name      string
		tools     int
		errors    int
		dur       time.Duration
		wantParts []string
	}{
		{"happy path many tools", 5, 0, 23 * time.Second, []string{"✓", "turn complete", "5 tools", "23s"}},
		{"single tool singularizes", 1, 0, 800 * time.Millisecond, []string{"1 tool", "800ms"}},
		{"errors flip prefix and add count", 11, 2, 47 * time.Second, []string{"⚠", "11 tools", "2 errors", "47s"}},
		{"single error singularizes", 3, 1, 5 * time.Second, []string{"⚠", "1 error", "5.0s"}},
		{"chat-only reply mentions no tools", 0, 0, 1200 * time.Millisecond, []string{"no tools used", "1.2s"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := turnSummary(tc.tools, tc.errors, tc.dur)
			if !strings.HasPrefix(got, "[") || !strings.HasSuffix(got, "]") {
				t.Errorf("summary not bracketed: %q", got)
			}
			for _, p := range tc.wantParts {
				if !strings.Contains(got, p) {
					t.Errorf("summary %q missing %q", got, p)
				}
			}
		})
	}
}

// The count was the difference of the session before and after the turn, so a
// turn that reset the session ended with "-2 tools".
func TestTurnCountsItsToolsAcrossAReset(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	chat.New(l, protocol.New(l)).Mount(l.Aux())
	call := func(tool string) {
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+tool, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		l.Aux().ServeHTTP(httptest.NewRecorder(), req)
	}
	for range 5 {
		call("add_page")
	}
	priorIDs := chatEntryIDs(l)
	if len(priorIDs) == 0 {
		t.Fatal("expected chat entry ids after prior tool calls")
	}
	if calls, errors := countToolsAndErrors(l, priorIDs); calls != 0 || errors != 0 {
		t.Errorf("counted %d tools and %d errors before the turn did anything", calls, errors)
	}
	call("add_page")
	if calls, errors := countToolsAndErrors(l, priorIDs); calls != 1 || errors != 1 {
		t.Errorf("counted %d tools and %d errors after one call, want 1 and 1", calls, errors)
	}
	priorIDs = chatEntryIDs(l)
	for _, tool := range []string{"reset_session", "add_page", "add_page"} {
		call(tool)
	}
	if calls, errors := countToolsAndErrors(l, priorIDs); calls != 2 || errors != 2 {
		t.Errorf("counted %d tools and %d errors, want the 2 failed ones since the reset", calls, errors)
	}
}

func TestTurnCountsItsToolsAcrossUndo(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	chat.New(l, protocol.New(l)).Mount(l.Aux())
	call := func(tool, body string) protocol.Result {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+tool, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		l.Aux().ServeHTTP(rec, req)
		var res protocol.Result
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("POST /kiln/tool/%s: decode %v: %s", tool, err, rec.Body.String())
		}
		return res
	}
	// Earlier history retained across undo, followed by a world edit and a
	// trailing entry that undo truncates.
	call("add_page", `{}`)
	call("add_page", `{}`)
	if res := call("add_entity", `{"entity":{"name":"posts","fields":[{"name":"title","type":"string"}]}}`); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	call("add_page", `{}`)

	priorIDs := chatEntryIDs(l)
	if res := call("undo", `{}`); !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	var retained int
	l.ReadSession(func(sess *journal.Session) { retained = len(sess.Chat) })
	if retained == 0 || retained >= len(priorIDs) {
		t.Fatalf("retained chat entries = %d (prior %d), want partial truncation", retained, len(priorIDs))
	}
	if calls, errors := countToolsAndErrors(l, priorIDs); calls != 0 || errors != 0 {
		t.Errorf("counted %d tools and %d errors after undo, want 0 and 0", calls, errors)
	}
	call("add_page", `{}`)
	if calls, errors := countToolsAndErrors(l, priorIDs); calls != 1 || errors != 1 {
		t.Errorf("counted %d tools and %d errors after post-undo call, want 1 and 1", calls, errors)
	}
}
