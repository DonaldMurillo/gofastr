package journal_test

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func pageAt(version int, text string) *world.Page {
	return &world.Page{Path: "/p", Version: version, Tree: world.Node{ID: "root", Kind: "div", Children: []world.Node{
		{ID: "a", Kind: "paragraph", Props: map[string]any{"text": text}},
	}}}
}

func pageEntry(t *testing.T, id string, op journal.Op, payload any) journal.Entry {
	t.Helper()
	e, err := journal.NewEntry(id, time.Unix(0, 0).UTC(), journal.KindWorldEdit, op, payload)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func planEntry(t *testing.T, id string, kind journal.Kind, payload any) journal.Entry {
	t.Helper()
	e, err := journal.NewEntry(id, time.Unix(0, 0).UTC(), kind, "", payload)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func applyAll(s *journal.Session, entries []journal.Entry) error {
	for _, e := range entries {
		if err := journal.Apply(s, e); err != nil {
			return err
		}
	}
	return nil
}

func TestStaleAppConfigIsConflict(t *testing.T) {
	s := journal.NewSession()
	base := world.AppConfig{Name: "shop", APIPrefix: "api"}
	renamed := world.AppConfig{Name: "store", APIPrefix: "api"}
	themed := base
	themed.Theme = map[string]string{"primary": "#123456"}
	entries := []journal.Entry{
		pageEntry(t, "1", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: base}),
		pageEntry(t, "2", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: renamed, Prev: &base}),
		pageEntry(t, "3", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: themed, Prev: &base}),
	}
	if err := applyAll(s, entries); !errors.Is(err, journal.ErrAppConfigChanged) {
		t.Fatalf("err = %v, want ErrAppConfigChanged", err)
	}
	if s.World.App.Name != "store" {
		t.Fatalf("name = %q, want store", s.World.App.Name)
	}
	r, err := journal.ReplayEntries(entries)
	if err != nil {
		t.Fatal(err)
	}
	if r.World.App.Theme["primary"] != "#123456" {
		t.Fatalf("replayed theme = %v, want #123456", r.World.App.Theme)
	}
}

func TestAppConfigPrevComparesAsJSON(t *testing.T) {
	s := journal.NewSession()
	s.World.App = world.AppConfig{Name: "shop", APIPrefix: "api", Theme: map[string]string{}}
	prev := world.AppConfig{Name: "shop", APIPrefix: "api"}
	next := world.AppConfig{Name: "shop", APIPrefix: "api", Theme: map[string]string{"primary": "#000"}}
	if err := journal.Apply(s, pageEntry(t, "1", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: next, Prev: &prev})); err != nil {
		t.Fatal(err)
	}
}

func racedPatches(t *testing.T) []journal.Entry {
	return []journal.Entry{
		pageEntry(t, "1", journal.OpAddPage, journal.AddPagePayload{Page: pageAt(1, "x")}),
		pageEntry(t, "2", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: pageAt(1, "x"), New: pageAt(2, "first")}),
		pageEntry(t, "3", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: pageAt(1, "x"), New: pageAt(2, "second")}),
	}
}

func TestStalePagePatchIsConflict(t *testing.T) {
	err := applyAll(journal.NewSession(), racedPatches(t))
	pc, ok := errors.AsType[*journal.PageConflictError](err)
	if !ok || pc.Have != 2 || pc.Want != 1 {
		t.Fatalf("err = %v, want *PageConflictError(have=2, want=1)", err)
	}
}

func TestRecordedPatchRaceReplays(t *testing.T) {
	s, err := journal.ReplayEntries(racedPatches(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.World.Pages["/p"].Tree.Children[0].Props["text"]; got != "second" {
		t.Fatalf("text = %v, want second", got)
	}
}

func TestReplayRefusesMuxCollisions(t *testing.T) {
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	for name, entries := range map[string][]journal.Entry{
		"overlapping routes": {
			pageEntry(t, "1", journal.OpAddRoute, journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "/x/{id}"}}),
			pageEntry(t, "2", journal.OpAddRoute, journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "/{name}/y"}}),
		},
		"entity onto page": {
			pageEntry(t, "1", journal.OpAddPage, journal.AddPagePayload{Page: &world.Page{Path: "/api/posts", Tree: world.Node{Kind: "div"}}}),
			pageEntry(t, "2", journal.OpAddEntity, journal.AddEntityPayload{Entity: posts}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := journal.ReplayEntries(entries); err == nil {
				t.Fatal("replay accepted an edit the rebuild cannot register")
			}
		})
	}
}

func TestDeleteEntityDropsItsSeeds(t *testing.T) {
	ent := func(n string) *world.Entity {
		return &world.Entity{Name: n, Fields: []world.Field{{Name: "title", Type: "string"}}}
	}
	seed := func(n string) *world.Seed { return &world.Seed{Entity: n, Rows: []map[string]any{{"title": "x"}}} }
	s, err := journal.ReplayEntries([]journal.Entry{
		pageEntry(t, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: ent("posts")}),
		pageEntry(t, "2", journal.OpAddEntity, journal.AddEntityPayload{Entity: ent("tags")}),
		pageEntry(t, "3", journal.OpAddSeed, journal.AddSeedPayload{Seed: seed("posts")}),
		pageEntry(t, "4", journal.OpAddSeed, journal.AddSeedPayload{Seed: seed("tags")}),
		planEntry(t, "5", journal.KindPlanProposed, journal.PlanProposedPayload{PlanID: "p", Steps: []string{"x"},
			Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}}}),
		planEntry(t, "6", journal.KindPlanApproved, journal.PlanApprovedPayload{PlanID: "p"}),
		pageEntry(t, "7", journal.OpDeleteEntity, journal.DeleteEntityPayload{Name: "posts", PlanID: "p"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.World.Seeds) != 1 || s.World.Seeds[0].Entity != "tags" {
		t.Fatalf("seeds = %+v, want only tags", s.World.Seeds)
	}
}

func TestSequentialPagePatchesReplay(t *testing.T) {
	s, err := journal.ReplayEntries([]journal.Entry{
		pageEntry(t, "1", journal.OpAddPage, journal.AddPagePayload{Page: pageAt(0, "x")}),
		pageEntry(t, "2", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: pageAt(0, "x"), New: pageAt(1, "a")}),
		pageEntry(t, "3", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: pageAt(1, "a"), New: pageAt(2, "b")}),
		pageEntry(t, "4", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", New: pageAt(3, "c")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.World.Pages["/p"].Version; got != 3 {
		t.Fatalf("version = %d, want 3", got)
	}
}

func TestPatchAfterReaddIsConflict(t *testing.T) {
	old, readded, patched := pageAt(1, "x"), pageAt(1, "new"), pageAt(2, "stale")
	old.Gen, readded.Gen, patched.Gen = "g1", "g2", "g1"
	entries := []journal.Entry{
		pageEntry(t, "1", journal.OpAddPage, journal.AddPagePayload{Page: old}),
		planEntry(t, "p", journal.KindPlanProposed, journal.PlanProposedPayload{PlanID: "p1", Steps: []string{"delete"},
			Targets: []journal.PlanTarget{{Op: "delete_page", Name: "/p"}}}),
		planEntry(t, "q", journal.KindPlanApproved, journal.PlanApprovedPayload{PlanID: "p1"}),
		pageEntry(t, "2", journal.OpDeletePage, journal.DeletePagePayload{Path: "/p", Prev: old, PlanID: "p1"}),
		pageEntry(t, "3", journal.OpAddPage, journal.AddPagePayload{Page: readded}),
		pageEntry(t, "4", journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: old, New: patched}),
	}
	s := journal.NewSession()
	pc, ok := errors.AsType[*journal.PageConflictError](applyAll(s, entries))
	if !ok || !pc.Replaced || s.World.Pages["/p"].Tree.Children[0].Props["text"] != "new" {
		t.Fatalf("expected replaced PageConflictError keeping re-added page, got ok=%v pc=%+v", ok, pc)
	}
	replayed, err := journal.ReplayEntries(entries)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := replayed.World.Pages["/p"].Tree.Children[0].Props["text"]; got != "stale" {
		t.Fatalf("replayed text = %v, want stale", got)
	}
}

func TestCaseRenameKeepsSeedColumn(t *testing.T) {
	posts := func(field string) *world.Entity {
		return &world.Entity{Name: "posts", Fields: []world.Field{{Name: field, Type: "string"}}}
	}
	s, err := journal.ReplayEntries([]journal.Entry{
		pageEntry(t, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: posts("title")}),
		pageEntry(t, "2", journal.OpAddSeed, journal.AddSeedPayload{Seed: &world.Seed{Entity: "posts",
			Rows: []map[string]any{{"id": "p1", "title": "x", "gone": "y"}}, Weights: map[string]map[string]int{"title": {"x": 1}}}}),
		planEntry(t, "3", journal.KindPlanProposed, journal.PlanProposedPayload{PlanID: "p", Steps: []string{"x"},
			Targets: []journal.PlanTarget{{Op: "update_entity", Name: "posts"}}}),
		planEntry(t, "4", journal.KindPlanApproved, journal.PlanApprovedPayload{PlanID: "p"}),
		pageEntry(t, "5", journal.OpUpdateEntity, journal.UpdateEntityPayload{Entity: posts("Title"), PlanID: "p"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := s.World.Seeds[0]
	if want := []map[string]any{{"id": "p1", "Title": "x"}}; !reflect.DeepEqual(seed.Rows, want) {
		t.Errorf("seed rows = %v, want %v", seed.Rows, want)
	}
	if want := map[string]map[string]int{"Title": {"x": 1}}; !reflect.DeepEqual(seed.Weights, want) {
		t.Errorf("seed weights = %v, want %v", seed.Weights, want)
	}
}

func openJournal(t *testing.T, path string) *journal.JSONL {
	t.Helper()
	j, err := journal.OpenJSONL(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func addPosts(t *testing.T, j journal.Journal) {
	t.Helper()
	e, err := journal.NewEntry("e", time.Unix(1, 0).UTC(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "posts"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Append(e); err != nil {
		t.Fatalf("append: %v", err)
	}
}

func readEntries(t *testing.T, path string) []journal.Entry {
	t.Helper()
	entries, err := journal.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return entries
}

func TestSecondOpenRefusedWhileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".kiln.session.jsonl")
	first := openJournal(t, path)
	addPosts(t, first)
	second, err := journal.OpenJSONL(path)
	if err == nil {
		addPosts(t, second)
		_ = second.Close()
		_, err := journal.ReplayEntries(readEntries(t, path))
		t.Fatalf("second open succeeded; replay: %v", err)
	}
	if !strings.Contains(err.Error(), "in use by another Kiln") || !strings.Contains(err.Error(), "--journal") {
		t.Fatalf("refusal = %q", err)
	}
	if n := len(readEntries(t, path)); n != 1 {
		t.Fatalf("ReadFile read %d entries, want 1", n)
	}
	if err := first.TruncateAfter(0); err != nil {
		t.Fatal(err)
	}
	if j, err := journal.OpenJSONL(path); err == nil {
		_ = j.Close()
		t.Fatal("second open succeeded after TruncateAfter")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	addPosts(t, openJournal(t, path))
}

func TestKilledKilnFreesTheJournal(t *testing.T) {
	if path := os.Getenv("KILN_JOURNAL_HOLD"); path != "" {
		openJournal(t, path)
		os.Stdout.WriteString("held\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledKilnFreesTheJournal$")
	cmd.Env = append(os.Environ(), "KILN_JOURNAL_HOLD="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(stdout).ReadString('\n')
	_, openErr := journal.OpenJSONL(path)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if readErr != nil || line != "held\n" || openErr == nil {
		t.Fatalf("holder=%q readErr=%v openErr=%v", line, readErr, openErr)
	}
	openJournal(t, path)
}

func TestFailedOpenReleasesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.OpenJSONL(path); err == nil {
		t.Fatal("opened a directory as a journal")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	addPosts(t, openJournal(t, path))
}

func TestReadFileLeavesTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.jsonl")
	j, err := journal.OpenJSONL(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"1", "2"} {
		e, err := journal.NewEntry(id, t0, journal.KindChatUser, "", journal.ChatMessagePayload{Text: "hi " + id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"id":"3","kind":"chat_us`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	entries := readEntries(t, path)
	if len(entries) != 2 || entries[1].ID != "2" {
		t.Fatalf("entries = %+v, want 2 complete lines", entries)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("ReadFile changed journal: err=%v", err)
	}
}
