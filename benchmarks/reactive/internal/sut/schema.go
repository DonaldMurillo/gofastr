package sut

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
)

// The app owns its DDL, as the reference app does: the entities are
// Unmanaged and headless, and the indices match the queries below.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS teams (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS memberships (team INTEGER NOT NULL, member INTEGER NOT NULL, PRIMARY KEY (team, member));
CREATE INDEX IF NOT EXISTS memberships_member ON memberships (member, team);
CREATE TABLE IF NOT EXISTS projects (id INTEGER PRIMARY KEY, team INTEGER NOT NULL, name TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS projects_team ON projects (team);
CREATE TABLE IF NOT EXISTS issues (
  id INTEGER PRIMARY KEY, project INTEGER NOT NULL, title TEXT NOT NULL,
  status TEXT NOT NULL, priority TEXT NOT NULL, assignee INTEGER NOT NULL,
  version INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS issues_project ON issues (project, id);
CREATE TABLE IF NOT EXISTS issue_links (blocker INTEGER NOT NULL, blocked INTEGER NOT NULL, PRIMARY KEY (blocker, blocked));
CREATE INDEX IF NOT EXISTS issue_links_blocked ON issue_links (blocked, blocker);
CREATE TABLE IF NOT EXISTS documents (
  id INTEGER PRIMARY KEY, project INTEGER NOT NULL, title TEXT NOT NULL,
  body TEXT NOT NULL, revision INTEGER NOT NULL);
`

func migrateAndSeed(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	var n int
	//gofastr:allow(GOFASTR2003) seeding: an empty users table means a fresh database, before any principal exists
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sd := &seeder{ctx: ctx, tx: tx}
	sd.people()
	for p := 1; p <= fixture.Projects; p++ {
		sd.project(p, time.Now().Unix())
	}
	if sd.err != nil {
		return fmt.Errorf("seed: %w", sd.err)
	}
	return tx.Commit()
}

// seeder inserts the fixture, keeping the first error.
type seeder struct {
	ctx context.Context
	tx  *sql.Tx
	err error
}

func (sd *seeder) exec(q string, args ...any) {
	if sd.err == nil {
		_, sd.err = sd.tx.ExecContext(sd.ctx, q, args...)
	}
}

func (sd *seeder) people() {
	for u := 1; u <= fixture.Users; u++ {
		sd.exec("INSERT INTO users (id, name) VALUES (?, ?)", u, fmt.Sprintf("User %d", u))
	}
	for t := 1; t <= fixture.Teams; t++ {
		sd.exec("INSERT INTO teams (id, name) VALUES (?, ?)", t, fmt.Sprintf("Team %d", t))
		for _, u := range fixture.Members(t) {
			sd.exec("INSERT INTO memberships (team, member) VALUES (?, ?)", t, u)
		}
	}
}

func (sd *seeder) project(p int, now int64) {
	sd.exec("INSERT INTO projects (id, team, name) VALUES (?, ?, ?)", p, fixture.ProjectTeam(p), fmt.Sprintf("Project %d", p))
	for k := 1; k <= fixture.IssuesPerProject; k++ {
		is := fixture.SeedIssue(p, k)
		sd.exec("INSERT INTO issues (id, project, title, status, priority, assignee, version, updated_at) VALUES (?, ?, ?, ?, ?, ?, 1, ?)",
			is.ID, is.Project, is.Title, is.Status, is.Priority, is.Assignee, now)
	}
	for _, l := range fixture.Links(p) {
		sd.exec("INSERT INTO issue_links (blocker, blocked) VALUES (?, ?)", l.Blocker, l.Blocked)
	}
	d := fixture.DocOfProject(p)
	sd.exec("INSERT INTO documents (id, project, title, body, revision) VALUES (?, ?, ?, ?, 1)", d, p, fmt.Sprintf("Spec %d", p), fixture.DocBody(d, 1))
}
