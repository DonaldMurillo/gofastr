package protocol

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func newInternalTools(t *testing.T) (*live.Live, *Tools) {
	t.Helper()
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	return l, New(l)
}

func staleEdit(tools *Tools, path string, version int) Result {
	prev := &world.Page{Path: path, Version: version, Tree: world.Node{ID: "a", Kind: "div"}}
	next := world.ClonePage(prev)
	next.Version++
	return tools.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: path, Prev: prev, New: next})
}

func TestStaleThemeAnswersConflict(t *testing.T) {
	l, tools := newInternalTools(t)
	ctx := context.Background()
	if r := tools.SetAppConfig(ctx, SetAppConfigArgs{Config: world.AppConfig{Name: "shop"}}); !r.OK {
		t.Fatalf("SetAppConfig: %+v", r)
	}
	var read world.AppConfig
	l.ReadSession(func(s *journal.Session) { read = s.World.App })
	if r := tools.SetAppConfig(ctx, SetAppConfigArgs{Config: world.AppConfig{Name: "store"}}); !r.OK {
		t.Fatalf("rename: %+v", r)
	}
	themed := read
	themed.Theme = map[string]string{"primary": "#123456"}
	if r := tools.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: themed, Prev: &read}); r.OK || r.Kind != "conflict" {
		t.Fatalf("stale theme = %+v, want conflict", r)
	}
	var name string
	l.ReadSession(func(s *journal.Session) { name = s.World.App.Name })
	if name != "store" {
		t.Fatalf("name = %q, want store", name)
	}
	if r := tools.SetTheme(ctx, SetThemeArgs{Theme: map[string]string{"primary": "#123456"}}); !r.OK {
		t.Fatalf("fresh SetTheme: %+v", r)
	}
}

func TestConflictHintsNameAReadThatAnswers(t *testing.T) {
	_, tools := newInternalTools(t)
	page := &world.Page{Path: "/p", Tree: world.Node{ID: "a", Kind: "div"}}
	if r := tools.AddPage(t.Context(), AddPageArgs{Page: page}); !r.OK {
		t.Fatalf("AddPage: %+v", r)
	}
	other := 7
	byVersion := tools.UpdatePageElement(t.Context(), UpdatePageElementArgs{Path: "/p", ElementID: "a", IfMatch: &other, Patch: PageElementOp{Op: "remove"}})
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
			t.Errorf("answered %+v, want conflict saying %q", tc.answer, tc.says)
		}
		if hint := tc.answer.Hint; !strings.Contains(hint, tc.how) || strings.Contains(hint, "/kiln/world") {
			t.Errorf("%s: hint %q, want %s and no URL", tc.says, hint, tc.how)
		}
		if got := tools.WorldGet(t.Context(), WorldGetArgs{Path: tc.path}); !got.OK {
			t.Errorf("%s: world_get %q answers %+v", tc.says, tc.path, got)
		}
	}
}

func TestStalePatchAnswersConflict(t *testing.T) {
	l, tools := newInternalTools(t)
	page := &world.Page{Path: "/p", Tree: world.Node{Kind: "div", Children: []world.Node{{ID: "a", Kind: "paragraph", Props: map[string]any{"text": "x"}}}}}
	if r := tools.AddPage(context.Background(), AddPageArgs{Page: page}); !r.OK {
		t.Fatalf("AddPage: %+v", r)
	}
	var v1 *world.Page
	l.ReadSession(func(s *journal.Session) { v1 = world.ClonePage(s.World.Pages["/p"]) })
	if r := tools.UpdatePageElement(context.Background(), UpdatePageElementArgs{Path: "/p", ElementID: "a", Patch: PageElementOp{Op: "set_props", SetProps: map[string]any{"text": "first"}}}); !r.OK {
		t.Fatalf("first patch: %+v", r)
	}
	stale := world.ClonePage(v1)
	stale.Version = 2
	if r := tools.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: v1, New: stale}); r.OK || r.Kind != "conflict" || r.Hint != pageRefetchHint("/p") {
		t.Fatalf("stale patch = %+v, want conflict with refetch hint", r)
	}
	var text any
	l.ReadSession(func(s *journal.Session) { text = s.World.Pages["/p"].Tree.Children[0].Props["text"] })
	if text != "first" {
		t.Fatalf("text = %v, want first", text)
	}
}

var (
	randShape = regexp.MustCompile(`^e[0-9a-f]{32}$`)
	allDigits = regexp.MustCompile(`^e[0-9]{32}$`)
)

func TestNextEntryIDUnpredictable(t *testing.T) {
	_, tools := newInternalTools(t)
	for range 2 {
		id := tools.nextEntryID()
		if id == "" || allDigits.MatchString(id) || !randShape.MatchString(id) {
			t.Errorf("entry id %q is not random e<32 hex>", id)
		}
	}
}
