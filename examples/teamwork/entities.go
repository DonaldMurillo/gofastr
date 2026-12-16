package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// Issue states and priorities, in display order.
var (
	issueStatuses   = []string{"todo", "in_progress", "done"}
	issuePriorities = []string{"low", "medium", "high", "urgent"}
)

// headless turns the generated CRUD routes and MCP tools off: every read
// goes through App.Reader and every write through a command in commands.go.
func headless() *entity.ExposureConfig {
	off := false
	return &entity.ExposureConfig{CRUD: &off}
}

// registerEntities declares the six tables and their read gates.
func registerEntities(app *framework.App) {
	//gofastr:allow(GOFASTR1901) headless: CRUD and MCP are off, and reads go through the gates below
	app.Entity("users", framework.EntityConfig{
		// The id is the auth battery's user id, so a session names a row.
		PrimaryKey: []string{"id"},
		Fields: []schema.Field{
			{Name: "id", Type: schema.String, Required: true},
			{Name: "name", Type: schema.String, Required: true},
			{Name: "email", Type: schema.String, Required: true, Unique: true},
		},
		Exposure: headless(),
	})
	app.Entity("teams", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true},
			{Name: "version", Type: schema.Int, Default: 1},
		},
		Exposure: headless(),
	})
	app.Entity("team_memberships", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "team_id", Type: schema.Relation, To: "teams", Required: true},
			{Name: "user_id", Type: schema.Relation, To: "users", Required: true},
			{Name: "role", Type: schema.Enum, Values: []string{"lead", "member"}, Default: "member"},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("team", "teams", "team_id"),
			entity.BelongsTo("user", "users", "user_id"),
		},
		Indices:  []entity.Index{{Columns: []string{"team_id", "user_id"}, Unique: true}, {Columns: []string{"user_id"}}},
		Exposure: headless(),
	})
	app.Entity("projects", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "team_id", Type: schema.Relation, To: "teams", Required: true},
			{Name: "name", Type: schema.String, Required: true},
			{Name: "key", Type: schema.String, Required: true, Unique: true},
			{Name: "board_version", Type: schema.Int, Default: 1},
		},
		Relations: []entity.Relation{entity.BelongsTo("team", "teams", "team_id")},
		Indices:   []entity.Index{{Columns: []string{"team_id"}}},
		Exposure:  headless(),
	})
	app.Entity("issues", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "project_id", Type: schema.Relation, To: "projects", Required: true},
			{Name: "number", Type: schema.Int, Required: true},
			{Name: "title", Type: schema.String, Required: true},
			{Name: "status", Type: schema.Enum, Values: issueStatuses, Default: "todo"},
			{Name: "priority", Type: schema.Enum, Values: issuePriorities, Default: "medium"},
			{Name: "assignee_id", Type: schema.Relation, To: "users"},
			{Name: "rank", Type: schema.Int, Default: 0},
			{Name: "version", Type: schema.Int, Default: 1},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("project", "projects", "project_id"),
			entity.BelongsTo("assignee", "users", "assignee_id"),
			// blockers: the issues that block this one; blocking: the
			// issues this one blocks. Both run through issue_links.
			entity.ManyToMany("blockers", "issues", "issue_links", "blocked_id", "blocker_id"),
			entity.ManyToMany("blocking", "issues", "issue_links", "blocker_id", "blocked_id"),
		},
		SearchFields: []string{"title"},
		Indices:      []entity.Index{{Columns: []string{"project_id", "status", "rank"}}},
		Exposure:     headless(),
	})
	app.Entity("issue_links", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "blocker_id", Type: schema.Relation, To: "issues", Required: true},
			{Name: "blocked_id", Type: schema.Relation, To: "issues", Required: true},
		},
		Indices:  []entity.Index{{Columns: []string{"blocker_id", "blocked_id"}, Unique: true}, {Columns: []string{"blocked_id"}}},
		Exposure: headless(),
	})
	registerReadGates(app)
}

// The visibility rule, as SQL: a user reads the teams they belong to,
// those teams' members and projects, those projects' issues, and links
// whose two ends they can both read. Each predicate takes the viewer id
// as its only argument.
const (
	myTeamsSQL    = `SELECT tm.team_id FROM team_memberships tm WHERE tm.user_id = $1`
	myProjectsSQL = `SELECT p.id FROM projects p WHERE p.team_id IN (` + myTeamsSQL + `)`
	myIssuesSQL   = `SELECT i.id FROM issues i WHERE i.project_id IN (` + myProjectsSQL + `)`
)

// gates maps each entity to the WHERE clause its reads get and how many
// times the clause takes the viewer id.
var gates = map[string]struct {
	where string
	args  int
}{
	"teams":            {`id IN (` + myTeamsSQL + `)`, 1},
	"team_memberships": {`team_id IN (` + myTeamsSQL + `)`, 1},
	"users": {`id = $1 OR id IN (SELECT tm2.user_id FROM team_memberships tm2 WHERE tm2.team_id IN (` +
		`SELECT tm.team_id FROM team_memberships tm WHERE tm.user_id = $2))`, 2},
	"projects": {`team_id IN (` + myTeamsSQL + `)`, 1},
	"issues":   {`project_id IN (` + myProjectsSQL + `)`, 1},
	"issue_links": {`blocker_id IN (` + myIssuesSQL + `) AND blocked_id IN (` +
		`SELECT i.id FROM issues i WHERE i.project_id IN (SELECT p.id FROM projects p WHERE p.team_id IN (` +
		`SELECT tm.team_id FROM team_memberships tm WHERE tm.user_id = $2)))`, 2},
}

// registerReadGates installs the visibility rule as BeforeList and
// BeforeGet hooks, so a Reader, an include and a relation count all apply
// it. A read with no viewer on the context matches nothing.
func registerReadGates(app *framework.App) {
	for name, g := range gates {
		g := g
		where := func(ctx context.Context, add func(string, ...any)) {
			uid := viewerID(ctx)
			if uid == "" {
				add("1 = 0")
				return
			}
			args := make([]any, g.args)
			for i := range args {
				args[i] = uid
			}
			add(g.where, args...)
		}
		framework.OnBeforeList(app, name, func(ctx context.Context, p *hook.ListPayload) error {
			where(ctx, p.AddWhere)
			return nil
		})
		framework.OnBeforeGet(app, name, func(ctx context.Context, p *hook.GetPayload) error {
			where(ctx, p.AddWhere)
			return nil
		})
	}
}

// viewerID is the signed-in user's id from the session middleware's
// context, or "" for an anonymous request. Identity never comes from the
// URL or the body.
func viewerID(ctx context.Context) string {
	u, ok := handler.GetUser(ctx)
	if !ok || u == nil {
		return ""
	}
	if id, ok := u.(interface{ GetID() string }); ok {
		return id.GetID()
	}
	return ""
}
