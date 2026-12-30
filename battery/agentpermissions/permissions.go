// Package agentpermissions enforces company policy and user consent for agent actions.
package agentpermissions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/auth/authui"
	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// Action is a stable permission key (for example "builds:read") and its display label.
type Action struct{ Key, Label string }

// Agent comes from the host registry. Generation must change on transfer or detachment.
// Eligible lists the actions the current owner can delegate for this resource.
type Agent struct {
	ID, Owner, Resource, Name string
	Generation                int64
	Eligible                  []string
}

// Viewer identifies the current company. Admin permits setting that company's
// delegation policy and reading its audit history, never granting as an owner.
type Viewer struct {
	Company string
	Admin   bool
}

// Directory resolves authority from the host's trusted tables in the supplied
// transaction. Return sql.ErrNoRows for a missing membership or inactive agent.
// ActiveAgent must constrain the lookup by both company and agent ID.
type Directory interface {
	Viewer(context.Context, *sql.Tx, string) (Viewer, error)
	ActiveAgent(ctx context.Context, tx *sql.Tx, company, id string) (Agent, error)
}

// Plugin adds browser permission screens and JSON endpoints to an auth manager.
// Configure once at startup with a SQLite or Postgres DB, UI host, directory and catalog.
type Plugin struct {
	DB        *sql.DB
	Host      authui.Host
	Directory Directory
	Actions   []Action
	manager   *auth.AuthManager
	catalog   []Action
	postgres  bool
}

// Option describes one action and whether it can be selected and is enabled.
type Option struct {
	Action
	Allowed, Granted bool
	Reason           string
}

func (o Option) reasonText(ctx context.Context) string {
	if o.Reason == blockedPolicy.Code() {
		return blockedPolicy.Text(ctx)
	}
	return blockedOwner.Text(ctx)
}

// View is the current selection. An empty AgentID denotes company policy.
type View struct {
	Company, AgentID, Owner, Resource, Name, Version string
	Generation                                       int64
	Options                                          []Option
	// Stored includes approvals temporarily outside the owner's eligibility.
	// Only Check determines whether an operation is currently allowed.
	Stored []string
}

// Choice replaces a versioned selection. Mode is custom, all or revoke.
// Only custom accepts explicit Actions.
type Choice struct {
	Version string   `json:"version"`
	Mode    string   `json:"mode"`
	Actions []string `json:"actions"`
}

// Event records a policy change, approval, withdrawal or authorization decision.
type Event struct {
	ID                                            int64
	At, Actor, AgentID, Owner, Resource, Decision string
	Generation                                    int64
	Before, After                                 []string
}

var (
	invalid = errors.New("invalid permission selection")
	stale   = errors.New("permissions changed, review again")
	hidden  = errors.New("not found")
	key     = regexp.MustCompile(`^[a-z][a-z0-9_-]*:[a-z][a-z0-9_-]*$`)
)

// Name implements auth.AuthPlugin.
func (p *Plugin) Name() string { return "agent-permissions" }

// Init validates the catalog and creates private grant and audit tables.
func (p *Plugin) Init(m *auth.AuthManager) error {
	if m == nil || p.DB == nil || p.Directory == nil || p.Host == nil || len(p.Actions) == 0 {
		return errors.New("permissions: missing manager, DB, directory, UI host or actions")
	}
	seen := map[string]bool{}
	for _, a := range p.Actions {
		if seen[a.Key] || !key.MatchString(a.Key) || a.Label == "" {
			return fmt.Errorf("invalid or repeated action %q", a.Key)
		}
		seen[a.Key] = true
	}
	p.catalog = slices.Clone(p.Actions)
	p.manager = m
	if err := p.createTables(); err != nil {
		return err
	}
	registerData()
	return nil
}

func (p *Plugin) createTables() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dialect, err := migrate.DetectDialectStrictContext(ctx, p.DB)
	if err != nil {
		return err
	}
	p.postgres = dialect == migrate.DialectPostgres
	id := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if p.postgres {
		id = "BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY"
	}
	return coremigrate.WithAdvisoryLock(ctx, p.DB, dialect, func(conn *sql.Conn) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS agent_allow (
    company TEXT NOT NULL, agent TEXT NOT NULL, owner TEXT NOT NULL, generation BIGINT NOT NULL,
    resource TEXT NOT NULL, action TEXT NOT NULL,
    PRIMARY KEY(company,agent,owner,generation,resource,action))`,
			`CREATE TABLE IF NOT EXISTS agent_events(
    id ` + id + `, company TEXT NOT NULL, agent TEXT NOT NULL, owner TEXT NOT NULL,
    generation BIGINT NOT NULL, resource TEXT NOT NULL, actor TEXT NOT NULL, decision TEXT NOT NULL,
    created TEXT NOT NULL, previous TEXT NOT NULL, current TEXT NOT NULL)`,
			`CREATE INDEX IF NOT EXISTS agent_history ON agent_events(company,agent,id)`,
			`CREATE INDEX IF NOT EXISTS agent_company_history ON agent_events(company,id)`,
			`CREATE INDEX IF NOT EXISTS agent_revisions ON agent_events(company,agent,id)
		 WHERE decision IN ('policy','custom','all','revoke')`,
		} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
}

// lockCompany makes changes to one company's permissions wait for each other,
// so the version a change was made on is still current when it is saved.
// SQLite refuses the second writer by itself.
func (p *Plugin) lockCompany(ctx context.Context, tx *sql.Tx, company string) error {
	if !p.postgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('agent-permissions/' || $1, 0))`, company)
	return err
}

func (p *Plugin) load(ctx context.Context, tx *sql.Tx, company, id string) (View, error) {
	v := View{Company: company, AgentID: id}
	if company == "" {
		return v, hidden
	}
	var eligible []string
	if id != "" {
		a, err := p.Directory.ActiveAgent(ctx, tx, company, id)
		if errors.Is(err, sql.ErrNoRows) {
			return v, hidden
		}
		if err != nil {
			return v, err
		}
		if a.ID != id || a.Owner == "" || a.Generation < 1 || a.Resource == "" {
			return v, hidden
		}
		v.Owner, v.Resource, v.Name, v.Generation = a.Owner, a.Resource, a.Name, a.Generation
		eligible = a.Eligible
	}
	if err := p.options(ctx, tx, &v, eligible); err != nil {
		return v, err
	}
	return v, nil
}

func (p *Plugin) options(ctx context.Context, tx *sql.Tx, v *View, eligible []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT agent,action FROM agent_allow WHERE company=$1 AND
 (agent='' OR (agent=$2 AND owner=$3 AND generation=$4 AND resource=$5))`, v.Company, v.AgentID, v.Owner, v.Generation, v.Resource)
	if err != nil {
		return err
	}
	defer rows.Close()
	policy, grants := map[string]bool{}, map[string]bool{}
	v.Stored = []string{}
	for rows.Next() {
		var target, action string
		if err = rows.Scan(&target, &action); err != nil {
			return err
		}
		if target == v.AgentID {
			v.Stored = append(v.Stored, action)
		}
		if target == "" {
			policy[action] = true
		} else {
			grants[action] = true
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	slices.Sort(v.Stored)
	v.setOptions(p.catalog, eligible, policy, grants)
	return nil
}

func (v *View) setOptions(catalog []Action, eligible []string, policy, grants map[string]bool) {
	for _, a := range catalog {
		o := Option{Action: a, Allowed: true}
		switch {
		case v.AgentID == "":
			o.Granted = policy[a.Key]
		case !policy[a.Key]:
			o.Allowed = false
			o.Reason = blockedPolicy.Code()
		case !slices.Contains(eligible, a.Key):
			o.Allowed = false
			o.Reason = blockedOwner.Code()
		default:
			o.Granted = grants[a.Key]
		}
		v.Options = append(v.Options, o)
	}
}

func (p *Plugin) formView(ctx context.Context, tx *sql.Tx, company, id string) (View, error) {
	v, err := p.load(ctx, tx, company, id)
	if err != nil {
		return v, err
	}
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM agent_events WHERE company=$1 AND agent IN ('',$2) AND decision IN ('policy','custom','all','revoke')`, company, id).Scan(&revision)
	if err != nil {
		return v, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v, err
	}
	v.Version = fmt.Sprintf("%d-%x", revision, sha256.Sum256(b))
	return v, nil
}

func (v View) selected() []string {
	out := []string{}
	for _, o := range v.Options {
		if o.Granted {
			out = append(out, o.Key)
		}
	}
	return out
}

func (v View) resolve(c Choice) ([]string, error) {
	if v.Version != c.Version {
		return nil, stale
	}
	if c.Mode != "custom" && len(c.Actions) > 0 {
		return nil, invalid
	}
	switch c.Mode {
	case "revoke":
		return []string{}, nil
	case "custom", "all":
	default:
		return nil, invalid
	}
	selected := []string{}
	for _, o := range v.Options {
		if o.Allowed && (c.Mode == "all" || slices.Contains(c.Actions, o.Key)) {
			selected = append(selected, o.Key)
		}
	}
	if c.Mode == "custom" && len(selected) != len(c.Actions) {
		return nil, invalid
	}
	return selected, nil
}

func logEvent(ctx context.Context, tx *sql.Tx, v View, actor, decision string, before, after []string) error {
	prev, err := json.Marshal(before)
	if err != nil {
		return err
	}
	next, err := json.Marshal(after)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_events(company,agent,owner,generation,resource,actor,decision,created,previous,current)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, v.Company, v.AgentID, v.Owner, v.Generation, v.Resource, actor, decision, time.Now().UTC().Format(time.RFC3339Nano), string(prev), string(next))
	return err
}

func (p *Plugin) save(ctx context.Context, tx *sql.Tx, v View, user string, c Choice) error {
	if !textsafe.Storable(c.Mode) {
		return invalid
	}
	selected, err := v.resolve(c)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM agent_allow WHERE company=$1 AND agent=$2 AND owner=$3 AND generation=$4 AND resource=$5`, v.Company, v.AgentID, v.Owner, v.Generation, v.Resource); err != nil {
		return err
	}
	for _, action := range selected {
		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_allow(company,agent,owner,generation,resource,action)
 VALUES($1,$2,$3,$4,$5,$6)`, v.Company, v.AgentID, v.Owner, v.Generation, v.Resource, action); err != nil {
			return err
		}
	}
	if v.AgentID == "" {
		c.Mode = "policy"
		// Attribute each withdrawn permission to the administrator who changed the policy.
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_events(company,agent,owner,generation,resource,actor,decision,created,previous,current)
 SELECT company,agent,owner,generation,resource,$1,'withdraw ' || action,$2,'null','null'
 FROM agent_allow WHERE company=$3 AND agent<>'' AND action NOT IN
 (SELECT action FROM agent_allow WHERE company=$3 AND agent='')`, user, time.Now().UTC().Format(time.RFC3339Nano), v.Company)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM agent_allow WHERE company=$1 AND agent<>'' AND action NOT IN
   (SELECT action FROM agent_allow WHERE company=$1 AND agent='')`, v.Company)
		if err != nil {
			return err
		}
	}
	return logEvent(ctx, tx, v, user, c.Mode, v.Stored, selected)
}

func history(ctx context.Context, tx *sql.Tx, v View) ([]Event, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,created,actor,agent,owner,resource,generation,decision,previous,current
 FROM agent_events WHERE company=$1 AND ($2='' OR (agent=$2 AND owner=$3 AND resource=$4 AND generation=$5)) ORDER BY id DESC LIMIT 50`, v.Company, v.AgentID, v.Owner, v.Resource, v.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		var prev, next []byte
		if err = rows.Scan(&e.ID, &e.At, &e.Actor, &e.AgentID, &e.Owner, &e.Resource, &e.Generation, &e.Decision, &prev, &next); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(prev, &e.Before); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(next, &e.After); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// Principal must come from the app's authenticated agent credential, never from request parameters.
type Principal struct {
	Company, ID, Resource string
	Generation            int64
}

// Check evaluates one action against current policy and records the decision.
// Perform the action only on true and a nil error. Within App.InTx or a CRUD
// transaction on the same database, the audit row commits with the operation.
// Pass only contexts carrying transactions on the configured database.
func (p *Plugin) Check(ctx context.Context, who Principal, action string) (bool, error) {
	if !agentID.MatchString(who.ID) || !key.MatchString(action) {
		return false, invalid
	}
	if tx, ok := framework.TxFromContext(ctx); ok {
		return p.checkTx(ctx, tx, who, action)
	}
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	allowed, err := p.checkTx(ctx, tx, who, action)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return allowed, nil
}

func (p *Plugin) checkTx(ctx context.Context, tx *sql.Tx, who Principal, action string) (bool, error) {
	v, err := p.load(ctx, tx, who.Company, who.ID)
	if err != nil {
		return false, err
	}
	if v.Generation != who.Generation || v.Resource != who.Resource {
		return false, hidden
	}
	allowed := slices.Contains(v.selected(), action)
	kind := "deny "
	if allowed {
		kind = "allow "
	}
	if err = logEvent(ctx, tx, v, "agent/"+who.ID, kind+action, nil, nil); err != nil {
		return false, err
	}
	return allowed, nil
}
