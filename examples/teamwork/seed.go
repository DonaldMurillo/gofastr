package main

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// demoPassword is every demo account's password. The sign-in picker posts
// it to the auth battery's own /auth/login, so the session comes from the
// battery and nothing in the app mints cookies. A demo, not a pattern.
const demoPassword = "teamwork-demo" // not-a-secret: shared password of the seeded demo accounts, posted in plain view by the sign-in picker

// demoUser is one seeded person.
type demoUser struct{ Key, Name, Email string }

var demoUsers = []demoUser{
	{"ana", "Ana Alvarez", "ana@teamwork.test"},
	{"ben", "Ben Okafor", "ben@teamwork.test"},
	{"cleo", "Cleo Park", "cleo@teamwork.test"},
}

// The teams overlap so each pair of people shares exactly one team:
// everyone sees two of the three projects, and no two people see the
// same two.
var demoTeams = []struct {
	Name    string
	Members map[string]string // user key -> role
	Project struct{ Name, Key string }
}{
	{"Platform", map[string]string{"ana": "lead", "ben": "member"}, struct{ Name, Key string }{"API Gateway", "API"}},
	{"Design", map[string]string{"cleo": "lead", "ana": "member"}, struct{ Name, Key string }{"Design System", "DS"}},
	{"Growth", map[string]string{"ben": "lead", "cleo": "member"}, struct{ Name, Key string }{"Onboarding", "ONB"}},
}

// demoIssue is one seeded issue: project key, title, status, priority and
// the assignee's user key ("" for none).
type demoIssue struct{ Project, Title, Status, Priority, Assignee string }

var demoIssues = []demoIssue{
	{"API", "Rate limit the public endpoints", "in_progress", "high", "ana"},
	{"API", "Rotate the signing keys", "todo", "urgent", "ben"},
	{"API", "Ship the v2 auth handshake", "todo", "high", "ana"},
	{"API", "Document the error envelope", "todo", "medium", "ben"},
	{"API", "Drop the legacy XML route", "done", "low", "ana"},
	{"API", "Trace slow upstream calls", "todo", "medium", ""},
	{"API", "Retry idempotent requests once", "in_progress", "medium", "ben"},
	{"DS", "Audit button contrast in dark mode", "in_progress", "high", "cleo"},
	{"DS", "Tokenise the spacing scale", "todo", "medium", "ana"},
	{"DS", "Publish the icon set", "done", "low", "cleo"},
	{"DS", "Card density variants", "todo", "low", "ana"},
	{"DS", "Focus ring for menu items", "todo", "urgent", "cleo"},
	{"ONB", "Welcome checklist", "in_progress", "high", "ben"},
	{"ONB", "Gateway quota warning email", "todo", "medium", "cleo"},
	{"ONB", "Invite teammates step", "todo", "medium", "ben"},
	{"ONB", "Empty states for new workspaces", "done", "low", "cleo"},
	{"ONB", "Measure day-one activation", "todo", "medium", "ben"},
}

// demoLinks are "blocker blocks blocked", by issue key. API-3 has one
// blocker in its own project and one in Onboarding, which Ana cannot see:
// Ana's board shows one blocker on API-3 and Ben's shows two.
var demoLinks = [][2]string{
	{"API-1", "API-3"},
	{"ONB-2", "API-3"},
	{"API-4", "DS-2"},
	{"DS-1", "ONB-5"},
	{"API-2", "ONB-2"},
}

// seedDemo writes the demo data once, through the trusted handles: there
// is no viewer at boot, so the read gates would hide every foreign key
// target. Server writes skip them on purpose.
func seedDemo(app *framework.App, mgr *auth.AuthManager) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		ctx = crud.WithServerWrites(ctx)
		usersCH := app.MustCrudHandler("users")
		if n, err := usersCH.CountAll(ctx, crud.ListOptions{}); err != nil || n > 0 {
			return err
		}
		hash, err := auth.HashPassword(demoPassword)
		if err != nil {
			return err
		}
		userIDs := map[string]string{}
		for _, u := range demoUsers {
			au, _, err := mgr.UserStore().FindByEmail(ctx, u.Email)
			if err != nil {
				if au, err = mgr.UserStore().CreateUser(ctx, u.Email, hash, []string{"user"}); err != nil {
					return fmt.Errorf("seed user %s: %w", u.Email, err)
				}
			}
			if _, err := usersCH.CreateOne(ctx, map[string]any{"id": au.GetID(), "name": u.Name, "email": u.Email}); err != nil {
				return fmt.Errorf("seed user %s: %w", u.Email, err)
			}
			userIDs[u.Key] = au.GetID()
		}
		projectIDs := map[string]string{}
		for _, t := range demoTeams {
			team, err := app.MustCrudHandler("teams").CreateOne(ctx, map[string]any{"name": t.Name})
			if err != nil {
				return fmt.Errorf("seed team %s: %w", t.Name, err)
			}
			for _, u := range demoUsers {
				role, ok := t.Members[u.Key]
				if !ok {
					continue
				}
				if _, err := app.MustCrudHandler("team_memberships").CreateOne(ctx, map[string]any{
					"team_id": team["id"], "user_id": userIDs[u.Key], "role": role,
				}); err != nil {
					return fmt.Errorf("seed membership: %w", err)
				}
			}
			p, err := app.MustCrudHandler("projects").CreateOne(ctx, map[string]any{
				"team_id": team["id"], "name": t.Project.Name, "key": t.Project.Key,
			})
			if err != nil {
				return fmt.Errorf("seed project %s: %w", t.Project.Key, err)
			}
			projectIDs[t.Project.Key] = fmt.Sprint(p["id"])
		}
		issueIDs := map[string]string{}
		numbers := map[string]int{}
		for _, is := range demoIssues {
			numbers[is.Project]++
			n := numbers[is.Project]
			body := map[string]any{
				"project_id": projectIDs[is.Project], "number": n, "title": is.Title,
				"status": is.Status, "priority": is.Priority, "rank": n,
			}
			if is.Assignee != "" {
				body["assignee_id"] = userIDs[is.Assignee]
			}
			row, err := app.MustCrudHandler("issues").CreateOne(ctx, body)
			if err != nil {
				return fmt.Errorf("seed issue %s-%d: %w", is.Project, n, err)
			}
			issueIDs[fmt.Sprintf("%s-%d", is.Project, n)] = fmt.Sprint(row["id"])
		}
		for _, l := range demoLinks {
			if _, err := app.MustCrudHandler("issue_links").CreateOne(ctx, map[string]any{
				"blocker_id": issueIDs[l[0]], "blocked_id": issueIDs[l[1]],
			}); err != nil {
				return fmt.Errorf("seed link %s blocks %s: %w", l[0], l[1], err)
			}
		}
		return nil
	}
}
