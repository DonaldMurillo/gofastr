package main

import (
	"net/url"
	"regexp"
	"testing"
)

var newToken = regexp.MustCompile(`gfsk_[0-9a-f]{40}`)

// agent makes a token as c does on the page, and returns a client holding only that token.
func (c *client) agent() *client {
	c.s.t.Helper()
	page := c.must(200, "create token", c.form("/agents/tokens", url.Values{"name": {"assistant"}}))
	a := c.s.visitor()
	if a.token = newToken.FindString(string(page.body)); a.token == "" {
		c.s.t.Fatalf("no token on the page: %.500s", page.body)
	}
	return a
}

// Level 10: an agent acts as the person who made its token, no more.
func TestAgentAccess(t *testing.T) {
	s := startServer(t)
	c := s.crew()
	tech, office := c.tech1.agent(), c.dispatcher.agent()
	rival := s.company("Bolt", "b@bolt.test").agent()

	for who, a := range map[string]*client{"technician agent": tech, "rival agent": rival} {
		for tool, args := range map[string]map[string]any{
			"jobs_list": nil, "jobs_get": {"id": c.job2}, "job_notes_list": nil, "customers_list": nil,
			"customers_get": {"id": c.customer2}, "sites_list": nil, "technicians_get": {"id": c.techID2},
		} {
			s.lacks(who+" "+tool, a.tool(tool, args), "Hidden", c.job2, "Tech Two")
		}
		for tool, args := range map[string]map[string]any{
			"jobs_update": {"id": c.job2, "description": "pwned"}, "jobs_start": {"id": c.job2}, "jobs_delete": {"id": c.job2},
			"job_notes_create": {"job_id": c.job2, "body": "pwned"},
		} {
			a.deniedTool(tool, args)
		}
	}
	s.lacks("the other job after the attempts", string(c.admin.get("/api/jobs/"+c.job2).body), "pwned", "in_progress")
	s.lacks("its notes", string(c.admin.get("/api/job_notes").body), "pwned")
	tech.must(404, "agent reads another's job over the API", tech.get("/api/jobs/"+c.job2))

	s.has("technician agent lists", tech.tool("jobs_list", nil), "Job One")
	s.has("dispatcher agent lists", office.tool("jobs_list", nil), "Job One", "Hidden Job")
	s.has("dispatcher agent schedules", office.tool("jobs_schedule", map[string]any{"id": c.job1}), "scheduled")
	s.has("technician agent starts", tech.tool("jobs_start", map[string]any{"id": c.job1}), "in_progress")
	s.has("technician agent updates", tech.tool("jobs_update", map[string]any{"id": c.job1, "description": "Ordered a part"}), "Ordered a part")
	s.has("technician agent notes", tech.tool("job_notes_create", map[string]any{"job_id": c.job1, "body": "Part arrives Friday"}), "Part arrives Friday")
	tech.deniedTool("jobs_update", map[string]any{"id": c.job1, "technician_id": c.techID2})
	if got := s.value(`SELECT technician_id FROM jobs WHERE id = $1`, c.job1); got != c.techID1 {
		t.Errorf("a technician's agent handed the job over to %q", got)
	}
	if got := s.value(`SELECT actor_id FROM audit_log WHERE record_id = $1 AND op = 'transition:start'`, c.job1); got != s.value(`SELECT user_id FROM memberships WHERE email = 'one@acme.test'`) {
		t.Errorf("the agent's change is audited as %q", got)
	}

	tools := string(tech.rpc("tools/list", map[string]any{}).body)
	s.has("technician agent's tools", tools, "jobs_list", "jobs_update")
	s.lacks("technician agent's tools", tools, `"jobs_delete"`, `"jobs_create"`, `"customers_update"`)

	s.lacks("a caller with no token", string(s.visitor().rpc("tools/list", map[string]any{}).body), "jobs_list")
	admin := c.admin.agent()
	for _, path := range []string{"/team", "/admin/audit", "/agents"} {
		if r := admin.get(path); r.status < 300 {
			t.Errorf("an admin's agent opens %s: %d", path, r.status)
		}
	}
	if r := admin.form("/team/invites", url.Values{"role": {"admin"}}); r.status < 400 {
		t.Errorf("an admin's agent invites people: %d", r.status)
	}
	id := s.value(`SELECT id FROM memberships WHERE email = 'one@acme.test'`)
	c.admin.must(303, "remove", c.admin.form("/team/members/"+id+"/remove", nil))
	s.lacks("a removed technician's agent", tech.tool("jobs_list", nil), "Job One")
}
