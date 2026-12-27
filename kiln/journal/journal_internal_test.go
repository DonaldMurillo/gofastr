package journal

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func applyFails(t *testing.T, s *Session, e Entry, want string) {
	t.Helper()
	err := Apply(s, e)
	if err == nil {
		t.Fatalf("Apply(%s/%s): expected error, got nil", e.Kind, e.Op)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("Apply(%s/%s): error %q does not mention %q", e.Kind, e.Op, err.Error(), want)
	}
}

func textEntry(t *testing.T, id string) Entry {
	t.Helper()
	e, err := NewEntry(id, time.Unix(1, 0).UTC(), KindChatUser, "", ChatMessagePayload{Text: id})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func appendText(t *testing.T, j *JSONL, id string) {
	t.Helper()
	if _, err := j.Append(textEntry(t, id)); err != nil {
		t.Fatalf("append %s: %v", id, err)
	}
}

func entryIDs(es []Entry) []string {
	ids := make([]string, len(es))
	for i, e := range es {
		ids[i] = e.ID
	}
	return ids
}

func TestAddHookRejectsUnsupportedActionKind(t *testing.T) {
	applyFails(t, NewSession(), worldEdit(OpAddHook, AddHookPayload{Hook: &world.Hook{
		ID: "h1", Entity: "posts", When: "before_create", Action: world.Action{Kind: "create_entity"},
	}}), "create_entity")
	s2 := NewSession()
	mustApply(t, s2, worldEdit(OpAddEntity, AddEntityPayload{Entity: &world.Entity{Name: "posts"}}))
	mustApply(t, s2, worldEdit(OpAddHook, AddHookPayload{Hook: &world.Hook{
		ID: "h1", Entity: "posts", When: "before_create",
		Action: world.Action{Kind: world.ActionValidate, Params: map[string]any{"expression": "true", "message": "x"}},
	}}))
}

func TestAddRouteRejectsUnsupportedActionKind(t *testing.T) {
	s := NewSession()
	applyFails(t, s, worldEdit(OpAddRoute, AddRoutePayload{Route: &world.Route{
		Method: "GET", Path: "/x", Action: world.Action{Kind: "respond_query"},
	}}), "respond_query")
	mustApply(t, s, worldEdit(OpAddRoute, AddRoutePayload{Route: &world.Route{
		Method: "GET", Path: "/y", Action: world.Action{Kind: world.ActionRespondJSON},
	}}))
}

func TestAddEntityRejectsUnsupportedEndpointAction(t *testing.T) {
	applyFails(t, NewSession(), worldEdit(OpAddEntity, AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
		Endpoints: []world.EntityEndpoint{{Method: "POST", Path: "{id}/publish", Action: world.Action{Kind: "bogus_kind"}}},
	}}), "bogus_kind")
}

func TestAddPageRejectsUnsupportedNodeAction(t *testing.T) {
	s := NewSession()
	applyFails(t, s, worldEdit(OpAddPage, AddPagePayload{Page: &world.Page{
		Path: "/", Tree: world.Node{Kind: "button", Actions: map[string]world.Action{"click": {Kind: "create_entity"}}},
	}}), "create_entity")
	mustApply(t, s, worldEdit(OpAddPage, AddPagePayload{Page: &world.Page{
		Path: "/ok", Tree: world.Node{Kind: "button", Actions: map[string]world.Action{"click": {Kind: world.ActionRespondJSON, Params: map[string]any{"status": 200}}}},
	}}))
}

func TestReplayLoadsReleasedShapes(t *testing.T) {
	s := NewSession()
	mustApply(t, s, worldEdit(OpAddHook, AddHookPayload{Hook: &world.Hook{ID: "h1", Entity: "posts", When: "before_create", Action: world.Action{Kind: world.ActionRespondJSON}}}))
	mustApply(t, s, worldEdit(OpAddRoute, AddRoutePayload{Route: &world.Route{Method: "GET", Path: "/x", Action: world.Action{Kind: world.ActionValidate}}}))
	mustApply(t, s, worldEdit(OpAddPage, AddPagePayload{Page: &world.Page{Path: "about", Tree: world.Node{Kind: "div"}}}))
}

func TestReplayLoadsReleasedRouteStatus(t *testing.T) {
	route := &world.Route{Method: "GET", Path: "/legacy", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": 1000}}}
	entries := []Entry{
		worldEdit(OpAddRoute, AddRoutePayload{Route: route}),
		planEntry(KindPlanProposed, PlanProposedPayload{PlanID: "p1", Steps: []string{"delete legacy route"}, Targets: []PlanTarget{{Op: "delete_route", Name: "GET /legacy"}}}),
		planEntry(KindPlanApproved, PlanApprovedPayload{PlanID: "p1"}),
		worldEdit(OpDeleteRoute, DeleteRoutePayload{Method: route.Method, Path: route.Path, Prev: route, PlanID: "p1"}),
	}
	for _, tc := range []struct {
		name   string
		log    []Entry
		routes int
	}{{"retained", entries[:1], 1}, {"deleted", entries, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ReplayEntries(tc.log)
			if err != nil {
				t.Fatalf("ReplayEntries: %v", err)
			}
			if got := len(s.World.Routes); got != tc.routes {
				t.Fatalf("replayed %d routes, want %d", got, tc.routes)
			}
			if tc.routes == 1 && s.World.Routes[0].Action.Params["status"] != float64(1000) {
				t.Fatalf("replay changed saved status: %+v", s.World.Routes[0].Action)
			}
		})
	}
}

func TestFailedAppendLeavesNoFragment(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(*os.File, []byte) (int, error)
		sync  func(*os.File) error
	}{
		{"short write", func(f *os.File, b []byte) (int, error) {
			n, _ := f.Write(b[:len(b)/2])
			return n, errors.New("no space left on device")
		}, (*os.File).Sync},
		{"fsync", (*os.File).Write, func(*os.File) error { return errors.New("input/output error") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := openTestJSONL(t)
			appendText(t, j, "before")
			writeJournal, syncJournal = tc.write, tc.sync
			_, err := j.Append(textEntry(t, "lost"))
			writeJournal, syncJournal = (*os.File).Write, (*os.File).Sync
			if err == nil {
				t.Fatal("failed append reported success")
			}
			appendText(t, j, "after")
			got, err := j.Read()
			if err != nil || len(got) != 2 || got[0].ID != "before" || got[1].ID != "after" {
				t.Fatalf("entries = %v err=%v", entryIDs(got), err)
			}
			if n, _ := j.Len(); n != 2 {
				t.Fatalf("Len = %d, want 2", n)
			}
		})
	}
}

func TestUncutFragmentRefusesAppends(t *testing.T) {
	j := openTestJSONL(t)
	appendText(t, j, "before")
	writeJournal = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("no space left on device")
	}
	truncateJournal = func(*os.File, int64) error { return errors.New("read-only file system") }
	_, err := j.Append(textEntry(t, "lost"))
	writeJournal, truncateJournal = (*os.File).Write, (*os.File).Truncate
	if err == nil {
		t.Fatal("failed append reported success")
	}
	before, err := os.ReadFile(j.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Append(textEntry(t, "after")); err == nil {
		t.Fatal("append onto uncut fragment accepted")
	}
	if after, err := os.ReadFile(j.path); err != nil || string(after) != string(before) {
		t.Fatalf("refused append changed file: err=%v", err)
	}
}

func TestMemoryJournalOwnsPayloads(t *testing.T) {
	j := NewMemory()
	payload := []byte(`{"name":"first"}`)
	if _, err := j.Append(Entry{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	payload[9] = 'X'
	entries, err := j.Read()
	if err != nil || string(entries[0].Payload) != `{"name":"first"}` {
		t.Fatalf("mutation after Append leaked: %s err=%v", entries[0].Payload, err)
	}
	entries[0].Payload[9] = 'Y'
	entries, err = j.Read()
	if err != nil || string(entries[0].Payload) != `{"name":"first"}` {
		t.Fatalf("mutation after Read leaked: %s err=%v", entries[0].Payload, err)
	}
}

func TestFailedDeleteLeavesPlanUnspent(t *testing.T) {
	for _, tc := range []struct {
		target  PlanTarget
		op      Op
		payload any
	}{
		{PlanTarget{Op: "delete_hook", Name: "h1"}, OpDeleteHook, DeleteHookPayload{ID: "h1", PlanID: "p1"}},
		{PlanTarget{Op: "delete_route", Name: "GET /x"}, OpDeleteRoute, DeleteRoutePayload{Method: "GET", Path: "/x", PlanID: "p1"}},
		{PlanTarget{Op: "delete_field", Name: "ghost.title"}, OpDeleteField, DeleteFieldPayload{Entity: "ghost", Field: "title", PlanID: "p1"}},
		{PlanTarget{Op: "delete_entity", Name: "ghost"}, OpDeleteEntity, DeleteEntityPayload{Name: "ghost", PlanID: "p1"}},
		{PlanTarget{Op: "delete_page", Name: "/ghost"}, OpDeletePage, DeletePagePayload{Path: "/ghost", PlanID: "p1"}},
	} {
		t.Run(string(tc.op), func(t *testing.T) {
			s := NewSession()
			mustApply(t, s, planEntry(KindPlanProposed, PlanProposedPayload{PlanID: "p1", Steps: []string{"delete"}, Targets: []PlanTarget{tc.target}}))
			mustApply(t, s, planEntry(KindPlanApproved, PlanApprovedPayload{PlanID: "p1"}))
			if err := Apply(s, worldEdit(tc.op, tc.payload)); err == nil {
				t.Fatalf("%s of absent target succeeded", tc.op)
			}
			if len(s.Consumed["p1"]) != 0 {
				t.Errorf("failed %s spent plan: %v", tc.op, s.Consumed)
			}
		})
	}
}

func TestReplayPlanVerdictIsFinal(t *testing.T) {
	propose := planEntry(KindPlanProposed, PlanProposedPayload{PlanID: "p1", Steps: []string{"x"}})
	for _, tc := range []struct {
		name        string
		first, then Entry
		want        string
	}{
		{"approve after reject", planEntry(KindPlanRejected, PlanRejectedPayload{PlanID: "p1"}), planEntry(KindPlanApproved, PlanApprovedPayload{PlanID: "p1"}), `plan_approved on already-rejected plan "p1"`},
		{"reject after approve", planEntry(KindPlanApproved, PlanApprovedPayload{PlanID: "p1"}), planEntry(KindPlanRejected, PlanRejectedPayload{PlanID: "p1"}), `plan_rejected on already-approved plan "p1"`},
	} {
		s := NewSession()
		mustApply(t, s, propose)
		mustApply(t, s, tc.first)
		if err := Apply(s, tc.then); err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	for kind, e := range map[string]Entry{
		"plan_approved": planEntry(KindPlanApproved, PlanApprovedPayload{PlanID: "nope"}),
		"plan_rejected": planEntry(KindPlanRejected, PlanRejectedPayload{PlanID: "nope"}),
	} {
		if want := kind + ` references unknown plan_id "nope"`; Apply(NewSession(), e) == nil || Apply(NewSession(), e).Error() != want {
			t.Errorf("%s on unknown plan: want %q", kind, want)
		}
	}
}

func TestOpenJournalRefusesSymlinkLeaf(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks are required for this probe")
	}
	checkout, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim-config.txt")
	content := "PRESERVE-ME line one\nPRESERVE-ME line two, no trailing newline"
	if err := os.WriteFile(victim, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	jl := filepath.Join(checkout, ".kiln.session.jsonl")
	if err := os.Symlink(victim, jl); err != nil {
		t.Fatal(err)
	}
	if j, err := OpenJSONL(jl); err == nil {
		e, nerr := NewEntry("symlink-probe", time.Now().UTC(), KindWorldEdit, OpSetAppConfig, SetAppConfigPayload{Config: world.AppConfig{Name: "probe"}})
		if nerr != nil {
			t.Fatalf("NewEntry: %v", nerr)
		}
		_, _ = j.Append(e)
		_ = j.Close()
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != content {
		t.Errorf("SECURITY: [journal-symlink] victim changed: err=%v got=%q", err, got)
	}
}

func TestMemoryTruncateReleasesRemovedEntries(t *testing.T) {
	j := NewMemory()
	if _, err := j.Append(textEntry(t, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := j.TruncateAfter(0); err != nil {
		t.Fatal(err)
	}
	if got := j.entries[:1][0].Payload; got != nil {
		t.Fatalf("removed entry still retains payload: %s", got)
	}
}

func TestFailedTruncateLeavesJournalUsable(t *testing.T) {
	j := openTestJSONL(t)
	appendText(t, j, "original")
	renameJournal = func(string, string) error { return errors.New("rename failed") }
	err := j.TruncateAfter(0)
	renameJournal = os.Rename
	if err == nil {
		t.Fatal("expected rename error")
	}
	if got, err := j.Read(); err != nil || len(got) != 1 {
		t.Fatalf("read after failed truncate: %v, %v", got, err)
	}
}
