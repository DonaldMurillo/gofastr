package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// row reads an issue as key sees it.
func (b *booted) row(t *testing.T, who, issueKey string) map[string]any {
	t.Helper()
	rd, err := readsFor(b.as(who)).reader("issues")
	if err != nil {
		t.Fatal(err)
	}
	row, err := rd.Get(b.issueByKey(t, issueKey).ID)
	if err != nil {
		t.Fatalf("%s reads %s: %v", who, issueKey, err)
	}
	return row
}

func TestIssueField_WritesAtTheVersionSeen(t *testing.T) {
	b := boot(t)
	row := b.row(t, "ana", "API-3")
	seen := theApp.Live().Version("issues", row)
	if err := setIssueField(b.as("ana"), live.Change{ID: str(row["id"]), Field: "priority", Value: "urgent", Version: seen}); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if got := str(b.row(t, "ana", "API-3")["priority"]); got != "urgent" {
		t.Fatalf("priority = %q, want urgent", got)
	}
	// Ben read the same version before Ana wrote; his write loses.
	err := setIssueField(b.as("ben"), live.Change{ID: str(row["id"]), Field: "priority", Value: "low", Version: seen})
	if !errors.Is(err, live.ErrConflict) {
		t.Fatalf("stale write: %v, want live.ErrConflict", err)
	}
	if got := str(b.row(t, "ana", "API-3")["priority"]); got != "urgent" {
		t.Fatalf("a conflicting write changed priority to %q", got)
	}
}

func TestIssueField_RefusesBadInput(t *testing.T) {
	b := boot(t)
	row := b.row(t, "ana", "API-3")
	v := theApp.Live().Version("issues", row)
	for _, c := range []live.Change{
		{ID: str(row["id"]), Field: "title", Value: "x", Version: v},
		{ID: str(row["id"]), Field: "priority", Value: "someday", Version: v},
		{ID: str(row["id"]), Field: "status", Value: "done", Version: ""},
	} {
		if err := setIssueField(b.as("ana"), c); !errors.Is(err, errInvalid) {
			t.Errorf("%+v: %v, want errInvalid", c, err)
		}
	}
}

func TestIssueField_StatusChangeMovesTheBoardToken(t *testing.T) {
	b := boot(t)
	api := b.projectByKey(t, "API")
	before, _ := readsFor(b.as("ana")).project(api)
	row := b.row(t, "ana", "API-1")
	if err := setIssueField(b.as("ana"), live.Change{ID: str(row["id"]), Field: "status", Value: "done", Version: theApp.Live().Version("issues", row)}); err != nil {
		t.Fatal(err)
	}
	after, _ := readsFor(b.as("ana")).project(api)
	if after.BoardVersion != before.BoardVersion+1 {
		t.Errorf("board_version %d -> %d, want one step", before.BoardVersion, after.BoardVersion)
	}
	// API-1 no longer blocks API-3 for Ana: her only visible blocker closed.
	rows, _, err := readsFor(b.as("ana")).issuePage(api, listView{View: "all", Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range rows {
		if it.Number == 3 && it.Blockers != 0 {
			t.Errorf("Ana's API-3 still counts %d blockers after API-1 closed", it.Blockers)
		}
	}
}

func TestIssueField_HiddenIssueIsNotFound(t *testing.T) {
	b := boot(t)
	ds1 := b.issueByKey(t, "DS-1")
	err := setIssueField(b.as("ben"), live.Change{ID: ds1.ID, Field: "priority", Value: "low", Version: "v1"})
	if !errors.Is(err, errNotFound) {
		t.Fatalf("Ben writing DS-1: %v, want errNotFound", err)
	}
}

// liveToken is the page's CSRF meta, which the live module sends.
func (b *booted) liveToken(t *testing.T, c *http.Client) string {
	t.Helper()
	return b.formToken(t, c, "/")
}

func (b *booted) post(t *testing.T, c *http.Client, path, contentType, body string, header map[string]string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", b.base)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw), res.Header
}

func TestIssueField_OverHTTP(t *testing.T) {
	b := boot(t)
	ana, ben := b.client(t, "ana"), b.client(t, "ben")
	row := b.row(t, "ana", "API-3")
	id, seen := str(row["id"]), theApp.Live().Version("issues", row)
	body := func(value, v string) string {
		return `{"e":"issues","id":"` + id + `","field":"priority","value":"` + value + `","v":"` + v + `"}`
	}
	anaTok := map[string]string{"X-CSRF-Token": b.liveToken(t, ana)}

	if code, _, _ := b.post(t, ana, "/__gofastr/live/m/issue-priority", "application/json", body("urgent", seen), nil); code != http.StatusForbidden {
		t.Errorf("no CSRF token: %d, want 403", code)
	}
	code, out, _ := b.post(t, ana, "/__gofastr/live/m/issue-priority", "application/json", body("urgent", seen), anaTok)
	if code != http.StatusOK || !strings.Contains(out, "Urgent") {
		t.Fatalf("write: %d %s", code, out)
	}
	// The priority mutation writes priority only.
	other := `{"e":"issues","id":"` + id + `","field":"status","value":"done","v":"` + seen + `"}`
	if code, _, _ := b.post(t, ana, "/__gofastr/live/m/issue-priority", "application/json", other, anaTok); code != http.StatusBadRequest {
		t.Errorf("a status write through the priority mutation: %d, want 400", code)
	}
	// The same base version again is stale: 409 with the value as it is.
	code, out, _ = b.post(t, ana, "/__gofastr/live/m/issue-priority", "application/json", body("low", seen), anaTok)
	if code != http.StatusConflict || !strings.Contains(out, "Urgent") {
		t.Fatalf("stale write: %d %s, want 409 carrying Urgent", code, out)
	}
	// Without script the option is a form post; it lands back on the page.
	fresh := theApp.Live().Version("issues", b.row(t, "ana", "API-3"))
	q := url.Values{"e": {"issues"}, "id": {id}, "field": {"priority"}, "v": {fresh}}
	form := url.Values{"_csrf": {anaTok["X-CSRF-Token"]}, "value": {"medium"}}
	code, _, h := b.post(t, ana, "/__gofastr/live/m/issue-priority?"+q.Encode(), "application/x-www-form-urlencoded", form.Encode(),
		map[string]string{"Referer": b.base + projectPath(b.projectByKey(t, "API"))})
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/projects/") {
		t.Fatalf("form post: %d to %q", code, h.Get("Location"))
	}
	if got := str(b.row(t, "ana", "API-3")["priority"]); got != "medium" {
		t.Fatalf("form post left priority %q", got)
	}
	// A refused form post says so: the same version again is now stale,
	// and the page that answers names the conflict and links back.
	form.Set("value", "low")
	code, out, _ = b.post(t, ana, "/__gofastr/live/m/issue-priority?"+q.Encode(), "application/x-www-form-urlencoded", form.Encode(),
		map[string]string{"Referer": b.base + projectPath(b.projectByKey(t, "API"))})
	if code != http.StatusConflict || !strings.Contains(out, "Updated elsewhere") || !strings.Contains(out, "/projects/") {
		t.Fatalf("stale form post: %d %s, want 409 naming the conflict and linking back", code, out)
	}
	if got := str(b.row(t, "ana", "API-3")["priority"]); got != "medium" {
		t.Fatalf("stale form post wrote priority %q", got)
	}
	// Ben cannot write, or learn anything about, a Design issue.
	ds1 := b.issueByKey(t, "DS-1")
	code, out, _ = b.post(t, ben, "/__gofastr/live/m/issue-priority", "application/json",
		`{"e":"issues","id":"`+ds1.ID+`","field":"priority","value":"low","v":"v1"}`,
		map[string]string{"X-CSRF-Token": b.liveToken(t, ben)})
	if code != http.StatusNotFound || strings.Contains(out, ds1.Title) || strings.Contains(out, ds1.Priority) {
		t.Fatalf("Ben writing DS-1: %d %s", code, out)
	}
	// Without script too: a 404 page that names nothing of the issue.
	q = url.Values{"e": {"issues"}, "id": {ds1.ID}, "field": {"priority"}, "v": {"v1"}}
	form = url.Values{"_csrf": {b.liveToken(t, ben)}, "value": {"low"}}
	code, out, _ = b.post(t, ben, "/__gofastr/live/m/issue-priority?"+q.Encode(), "application/x-www-form-urlencoded", form.Encode(), nil)
	if code != http.StatusNotFound || strings.Contains(out, ds1.Title) || strings.Contains(out, ds1.Priority) {
		t.Fatalf("Ben's form post to DS-1: %d %s", code, out)
	}
}

// columnOrder is the ids of a project's issues in one status, by rank.
func columnOrder(t *testing.T, ctx context.Context, projectID, status string) []string {
	t.Helper()
	all, err := readsFor(ctx).projectIssues(projectID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range all {
		if it.Status == status {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func TestMoveCard_StaleBoardIsConflict(t *testing.T) {
	b := boot(t)
	api := b.projectByKey(t, "API")
	ctx := b.as("ana")
	order := columnOrder(t, ctx, api, "todo")
	slices.Reverse(order)
	v, err := moveCard(ctx, api, "todo", "", "1", order)
	if err != nil || v != 2 {
		t.Fatalf("first move: %d %v", v, err)
	}
	if got := columnOrder(t, ctx, api, "todo"); !slices.Equal(got, order) {
		t.Errorf("order after move = %v, want %v", got, order)
	}
	if _, err := moveCard(b.as("ben"), api, "todo", "", "1", order); !errors.Is(err, errConflict) {
		t.Fatalf("move at a stale board version: %v, want conflict", err)
	}
	// Over HTTP the stale commit is a 409, and the refresh hands back the
	// current token.
	c := b.client(t, "ben")
	tok := map[string]string{"X-CSRF-Token": b.liveToken(t, c)}
	form := url.Values{"order": {strings.Join(order, ",")}, "version": {"1"}, "container": {"todo"}}
	if code, _, _ := b.post(t, c, "/commands/projects/"+api+"/board", "application/x-www-form-urlencoded", form.Encode(), tok); code != http.StatusConflict {
		t.Errorf("stale commit: %d, want 409", code)
	}
	res, err := c.Get(b.base + "/commands/projects/" + api + "/board/column?status=todo")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("X-Gofastr-Sortable-Version") != "2" {
		t.Errorf("conflict refresh: %d version %q, want 200 and 2", res.StatusCode, res.Header.Get("X-Gofastr-Sortable-Version"))
	}
	form.Set("version", "2")
	form.Set("moved", order[0])
	form.Set("container", "in_progress")
	form.Set("order", order[0])
	code, _, h := b.post(t, c, "/commands/projects/"+api+"/board", "application/x-www-form-urlencoded", form.Encode(), tok)
	if code != http.StatusNoContent || h.Get("X-Gofastr-Sortable-Version") != "3" {
		t.Fatalf("drop into In progress: %d version %q", code, h.Get("X-Gofastr-Sortable-Version"))
	}
}

func TestMoveCard_RefusesForeignIssues(t *testing.T) {
	b := boot(t)
	api := b.projectByKey(t, "API")
	ds1 := b.issueByKey(t, "DS-1")
	ctx := b.as("ana")
	order := append(columnOrder(t, ctx, api, "todo"), ds1.ID)
	if _, err := moveCard(ctx, api, "todo", "", "1", order); !errors.Is(err, errNotFound) {
		t.Fatalf("order with another project's issue: %v, want errNotFound", err)
	}
	if _, err := moveCard(ctx, api, "todo", ds1.ID, "1", nil); !errors.Is(err, errNotFound) {
		t.Fatalf("moving another project's issue: %v, want errNotFound", err)
	}
	// Ben cannot touch the Design board at all.
	if _, err := moveCard(b.as("ben"), b.projectByKey(t, "DS"), "todo", "", "1", nil); !errors.Is(err, errNotFound) {
		t.Fatalf("Ben on the Design board: %v, want errNotFound", err)
	}
}

// teamVersion reads a team's version as who.
func teamVersion(t *testing.T, ctx context.Context, name string) (string, string) {
	t.Helper()
	teams, err := readsFor(ctx).teams()
	if err != nil {
		t.Fatal(err)
	}
	for _, tm := range teams {
		if tm.Name == name {
			return tm.ID, strconv.Itoa(tm.Version)
		}
	}
	t.Fatalf("team %s not visible", name)
	return "", ""
}

func TestMembership_OnlyTheLeadAtTheVersionRead(t *testing.T) {
	b := boot(t)
	platform, v := teamVersion(t, b.as("ana"), "Platform")
	if err := changeMembership(b.as("ben"), platform, b.users["cleo"], "add", v); !errors.Is(err, errForbidden) {
		t.Fatalf("member adding: %v, want errForbidden", err)
	}
	if err := changeMembership(b.as("ana"), platform, b.users["ana"], "remove", v); !errors.Is(err, errInvalid) {
		t.Fatalf("lead removing themselves: %v, want errInvalid", err)
	}
	if err := changeMembership(b.as("ana"), platform, b.users["cleo"], "add", v); err != nil {
		t.Fatalf("lead adding Cleo: %v", err)
	}
	if _, err := readsFor(b.as("cleo")).project(b.projectByKey(t, "API")); err != nil {
		t.Fatalf("Cleo cannot read API after joining Platform: %v", err)
	}
	if err := changeMembership(b.as("ana"), platform, b.users["cleo"], "remove", v); !errors.Is(err, errConflict) {
		t.Fatalf("remove at the old team version: %v, want conflict", err)
	}
	// Cleo cannot change a team she cannot see.
	if err := changeMembership(b.as("cleo"), platform, b.users["cleo"], "remove", "2"); !errors.Is(err, errForbidden) {
		t.Fatalf("Cleo removing herself from Platform: %v, want errForbidden", err)
	}
}

// After a lead removes someone, the project channel's join refuses that
// person, so a recheck clears their open regions and a sync answers them
// gone; the region renders themselves answer not-found as well.
func TestMembership_RevokedViewerRegionsEmpty(t *testing.T) {
	b := boot(t)
	growth, v := teamVersion(t, b.as("ben"), "Growth")
	onb := b.projectByKey(t, "ONB")
	params := live.Params{"project_id": onb, "view": "all", "p": "1"}
	before, err := issueListRegion(b.as("cleo"), params)
	if err != nil || !strings.Contains(string(before), "Welcome checklist") {
		t.Fatalf("Cleo's ONB list before: %v", err)
	}
	if aud, err := joinProject(b.as("cleo"), params); err != nil || aud == live.Deny {
		t.Fatalf("Cleo's join before: %q, %v", aud, err)
	}
	if err := changeMembership(b.as("ben"), growth, b.users["cleo"], "remove", v); err != nil {
		t.Fatal(err)
	}
	if aud, err := joinProject(b.as("cleo"), params); err != nil || aud != live.Deny {
		t.Fatalf("Cleo's join after the revocation: %q, %v, want Deny", aud, err)
	}
	for name, render := range map[string]func(context.Context, live.Params) (string, error){
		"issue-list": func(ctx context.Context, p live.Params) (string, error) {
			h, err := issueListRegion(ctx, p)
			return string(h), err
		},
		"board": func(ctx context.Context, p live.Params) (string, error) {
			h, err := boardRegion(ctx, p)
			return string(h), err
		},
		"progress": func(ctx context.Context, p live.Params) (string, error) {
			h, err := progressRegion(ctx, p)
			return string(h), err
		},
	} {
		out, err := render(b.as("cleo"), params)
		if !crud.IsNotFound(err) {
			t.Errorf("%s after revocation: %v, want not found", name, err)
		}
		for _, it := range demoIssues {
			if it.Project == "ONB" && strings.Contains(out, it.Title) {
				t.Errorf("%s still shows %q to Cleo", name, it.Title)
			}
		}
	}
}

func TestMembership_OverHTTP(t *testing.T) {
	b := boot(t)
	platform, v := teamVersion(t, b.as("ana"), "Platform")
	path := "/commands/teams/" + platform + "/members"
	form := func(c *http.Client, action string) string {
		return url.Values{"_csrf": {b.liveToken(t, c)}, "user_id": {b.users["cleo"]}, "action": {action}, "v": {v}, "return": {"/teams"}}.Encode()
	}
	ben := b.client(t, "ben")
	if code, _, _ := b.post(t, ben, path, "application/x-www-form-urlencoded", form(ben, "add"), nil); code != http.StatusForbidden {
		t.Errorf("member posting: %d, want 403", code)
	}
	ana := b.client(t, "ana")
	code, _, h := b.post(t, ana, path, "application/x-www-form-urlencoded", form(ana, "add"), nil)
	if code != http.StatusSeeOther || h.Get("Location") != "/teams" {
		t.Fatalf("lead adding: %d to %q, want 303 to /teams", code, h.Get("Location"))
	}
	// The same version again lost the race: back to the page with a notice.
	code, _, h = b.post(t, ana, path, "application/x-www-form-urlencoded", form(ana, "remove"), nil)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=conflict") {
		t.Fatalf("stale post: %d to %q, want 303 with notice=conflict", code, h.Get("Location"))
	}
	if !strings.Contains(b.get(t, ana, "/teams?notice=conflict", http.StatusOK), "Someone else changed this first") {
		t.Error("the teams page does not explain the conflict")
	}
}
