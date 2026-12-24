package protocol

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// staleEdit sends a page patch built from a page at version that no longer
// is the one at path.
func staleEdit(tools *Tools, path string, version int) Result {
	prev := &world.Page{Path: path, Version: version, Tree: world.Node{ID: "a", Kind: "div"}}
	next := world.ClonePage(prev)
	next.Version++
	return tools.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: path, Prev: prev, New: next})
}

// An agent on kiln mcp --no-http has the tools and no address, so a conflict
// has to send it to a tool.
func TestConflictHintsNameAReadThatAnswers(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	tools := New(l)
	page := &world.Page{Path: "/p", Tree: world.Node{ID: "a", Kind: "div"}}
	if r := tools.AddPage(t.Context(), AddPageArgs{Page: page}); !r.OK {
		t.Fatalf("AddPage: %+v", r)
	}
	other := 7
	byVersion := tools.UpdatePageElement(t.Context(), UpdatePageElementArgs{
		Path: "/p", ElementID: "a", IfMatch: &other, Patch: PageElementOp{Op: "remove"},
	})
	staleApp := tools.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Prev: &world.AppConfig{Name: "old"}})
	for _, tc := range []struct {
		answer    Result
		says      string
		path, how string
	}{
		{byVersion, "if_match=7", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/p", 7), "now version 1", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/p", 1), "deleted and added again", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/gone", 1), "was deleted while", "", "world_get without a path"},
		{staleApp, "app config changed", "", "world_get without a path"},
	} {
		if tc.answer.Kind != "conflict" || !strings.Contains(tc.answer.Error, tc.says) {
			t.Errorf("answered %+v, want a conflict saying %q", tc.answer, tc.says)
		}
		if hint := tc.answer.Hint; !strings.Contains(hint, tc.how) || strings.Contains(hint, "/kiln/world") {
			t.Errorf("%s: hint %q, want %s and no URL", tc.says, hint, tc.how)
		}
		if got := tools.WorldGet(t.Context(), WorldGetArgs{Path: tc.path}); !got.OK {
			t.Errorf("%s: world_get %q answers %+v", tc.says, tc.path, got)
		}
	}
}
