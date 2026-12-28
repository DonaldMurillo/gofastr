package main

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// The seed's shape, which every test below leans on:
//
//	Ana:  Platform (lead), Design      -> API, DS
//	Ben:  Platform, Growth (lead)      -> API, ONB
//	Cleo: Design (lead), Growth        -> DS, ONB
//
// Links: API-1 and ONB-2 block API-3; API-4 blocks DS-2; DS-1 blocks
// ONB-5; API-2 blocks ONB-2.

var visibleProjects = map[string][]string{
	"ana":  {"API", "DS"},
	"ben":  {"API", "ONB"},
	"cleo": {"DS", "ONB"},
}

func TestSecurity_ProjectsListOnlyMemberTeams(t *testing.T) {
	b := boot(t)
	for who, want := range visibleProjects {
		ps, err := readsFor(b.as(who)).projects()
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		var got []string
		for _, p := range ps {
			got = append(got, p.Key)
		}
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s sees projects %v, want %v", who, got, want)
		}
	}
}

func TestSecurity_IssueListsAndCountsStayInVisibleProjects(t *testing.T) {
	b := boot(t)
	ids := map[string]string{}
	for _, k := range []string{"API", "DS", "ONB"} {
		ids[k] = b.projectByKey(t, k)
	}
	for who, want := range visibleProjects {
		rd, err := b.app.Reader(b.as(who), "issues")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := rd.List(crud.ListOptions{Limit: 500})
		if err != nil {
			t.Fatalf("%s list: %v", who, err)
		}
		n, err := rd.Count(crud.ListOptions{})
		if err != nil {
			t.Fatalf("%s count: %v", who, err)
		}
		if n != len(rows) {
			t.Errorf("%s: count %d disagrees with list %d", who, n, len(rows))
		}
		for _, row := range rows {
			pid := str(row["projectId"])
			if pid != ids[want[0]] && pid != ids[want[1]] {
				t.Errorf("%s listed issue %v of a project outside %v", who, row["title"], want)
			}
		}
		// A project the viewer cannot see counts zero, filtered or not.
		for k, pid := range ids {
			if slices.Contains(want, k) {
				continue
			}
			if n, err := rd.Count(crud.ListOptions{Filters: eq("project_id", pid)}); err != nil || n != 0 {
				t.Errorf("%s counts %d issues in hidden project %s (err %v)", who, n, k, err)
			}
			done, total, err := readsFor(b.as(who)).progress(pid)
			if err != nil || done != 0 || total != 0 {
				t.Errorf("%s progress on hidden %s = %d/%d (err %v)", who, k, done, total, err)
			}
		}
	}
}

func TestSecurity_DetailOfHiddenIssueIsNotFound(t *testing.T) {
	b := boot(t)
	onb := b.issueByKey(t, "ONB-2")
	_, _, _, err := readsFor(b.as("ana")).issue(onb.ID)
	if !crud.IsNotFound(err) {
		t.Fatalf("Ana reading ONB-2: err %v, want not found", err)
	}
	if _, err := readsFor(b.as("ana")).project(onb.ProjectID); !crud.IsNotFound(err) {
		t.Fatalf("Ana reading Onboarding: err %v, want not found", err)
	}
	// Over HTTP the page is the same 404 as a project that does not exist.
	c := b.client(t, "ana")
	b.get(t, c, issuePath(onb.ProjectID, onb.ID), http.StatusNotFound)
	b.get(t, c, projectPath(onb.ProjectID), http.StatusNotFound)
	b.get(t, c, boardPath(onb.ProjectID), http.StatusNotFound)
	b.get(t, c, projectPath("00000000-0000-4000-8000-000000000000"), http.StatusNotFound)
	// An issue of a visible project reached under another project's path
	// is not found either.
	api3 := b.issueByKey(t, "API-3")
	b.get(t, c, issuePath(b.projectByKey(t, "DS"), api3.ID), http.StatusNotFound)
}

func TestSecurity_BlockerIndicatorNeverCountsHiddenBlockers(t *testing.T) {
	b := boot(t)
	api := b.projectByKey(t, "API")
	count := func(who, issueKey string) int {
		t.Helper()
		rows, err := readsFor(b.as(who)).projectIssues(b.issueByKey(t, issueKey).ProjectID)
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		for _, r := range rows {
			if r.ID == b.issueByKey(t, issueKey).ID {
				return r.Blockers
			}
		}
		t.Fatalf("%s cannot see %s", who, issueKey)
		return 0
	}
	// API-3 is blocked by API-1 and by ONB-2; Ana cannot read Onboarding.
	if got := count("ana", "API-3"); got != 1 {
		t.Errorf("Ana's API-3 blocker count = %d, want 1 (ONB-2 is hidden from her)", got)
	}
	if got := count("ben", "API-3"); got != 2 {
		t.Errorf("Ben's API-3 blocker count = %d, want 2", got)
	}
	// ONB-5 is blocked by DS-1; Ben cannot read Design.
	if got := count("ben", "ONB-5"); got != 0 {
		t.Errorf("Ben's ONB-5 blocker count = %d, want 0", got)
	}
	if got := count("cleo", "ONB-5"); got != 1 {
		t.Errorf("Cleo's ONB-5 blocker count = %d, want 1", got)
	}
	// The detail page names only readable blockers.
	_, blockers, _, err := readsFor(b.as("ana")).issue(b.issueByKey(t, "API-3").ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, bl := range blockers {
		if bl.ProjectID != api {
			t.Errorf("Ana's API-3 detail names blocker %q from another project", bl.Title)
		}
	}
	// The project's "blocked" metric and saved view agree with the badges.
	onb := b.projectByKey(t, "ONB")
	for who, want := range map[string]int{"ben": 1, "cleo": 1} {
		n, err := readsFor(b.as(who)).blockedCount(onb)
		if err != nil || n != want {
			t.Errorf("%s ONB blocked count = %d (err %v), want %d", who, n, err, want)
		}
	}
	rows, _, err := readsFor(b.as("ben")).issuePage(onb, listView{View: "blocked", Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Number != 2 {
		t.Errorf("Ben's blocked view of ONB = %+v, want only ONB-2 (ONB-5's blocker is hidden)", rows)
	}
	// The same over HTTP: the rendered list carries one badge for Ana.
	c := b.client(t, "ana")
	body := b.get(t, c, projectPath(api), http.StatusOK)
	if strings.Count(body, `data-test="blocked"`) != 1 || !strings.Contains(body, "Blocked by 1 issue") {
		t.Errorf("Ana's API list does not show exactly one 'Blocked by 1 issue' badge")
	}
	if strings.Contains(body, "Gateway quota warning email") {
		t.Errorf("Ana's API list names the hidden blocker ONB-2")
	}
}

func TestSecurity_LinksNeedBothEndsReadable(t *testing.T) {
	b := boot(t)
	rd, err := b.app.Reader(b.as("ana"), "issue_links")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rd.List(crud.ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	// Ana reads API and DS: API-1->API-3 and API-4->DS-2 only.
	if len(rows) != 2 {
		t.Errorf("Ana reads %d links, want 2: %v", len(rows), rows)
	}
}

func TestSecurity_AnonymousReadsNothing(t *testing.T) {
	b := boot(t)
	rd, err := b.app.Reader(context.Background(), "issues")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rd.List(crud.ListOptions{}); err == nil {
		t.Fatal("an anonymous Reader listed issues")
	}
	// Pages send a signed-out visitor to the picker.
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(b.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/sign-in") {
		t.Errorf("anonymous / = %d %q, want 303 to /sign-in", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestSecurity_NoGeneratedCRUDRoutes(t *testing.T) {
	// /teams is a screen, so the entity check below covers that entity.
	b := boot(t)
	c := b.client(t, "ana")
	for _, path := range []string{"/issues", "/projects", "/users", "/team_memberships", "/issue_links", "/api/issues"} {
		res, err := c.Get(b.base + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Errorf("GET %s answered 200: a CRUD route is mounted", path)
		}
	}
	for _, name := range []string{"users", "teams", "team_memberships", "projects", "issues", "issue_links"} {
		ent, err := b.app.Registry.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if b.app.EntityCRUDMounted(ent) {
			t.Errorf("entity %s has CRUD routes mounted", name)
		}
	}
}

// Identity comes from the session, never the request: a body or query
// naming another user changes nothing.
func TestSecurity_IdentityIgnoresRequestParams(t *testing.T) {
	b := boot(t)
	c := b.client(t, "ana")
	onb := b.projectByKey(t, "ONB")
	b.get(t, c, projectPath(onb)+"?user_id="+b.users["ben"], http.StatusNotFound)
	b.get(t, c, projectPath(onb)+"?viewer="+b.users["ben"], http.StatusNotFound)
}
