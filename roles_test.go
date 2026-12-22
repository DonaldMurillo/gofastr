package main

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var inviteLink = regexp.MustCompile(`/join\?code=([A-Z0-9]+)`)

// invite has admin invite email with a role, and returns the signed-in new member.
func (s *server) invite(admin *client, email, role, technician string) *client {
	s.t.Helper()
	page := admin.must(200, "create invite", admin.form("/team/invites", url.Values{"role": {role}, "technician_id": {technician}}))
	m := inviteLink.FindSubmatch(page.body)
	if m == nil {
		s.t.Fatalf("no invite link on the page: %.500s", page.body)
	}
	c := s.account(email)
	r := c.must(303, "join", c.form("/join", url.Values{"code": {string(m[1])}, "name": {email}}))
	if loc := r.header.Get("Location"); loc != "/jobs" {
		s.t.Fatalf("join went to %s", loc)
	}
	again := s.account("again-" + email)
	r = again.form("/join", url.Values{"code": {string(m[1])}, "name": {"x"}})
	if !strings.Contains(r.header.Get("Location"), "error=invite") {
		s.t.Errorf("an invite worked twice: %d %s", r.status, r.header.Get("Location"))
	}
	return c
}

// crew is one company with every role and one job per technician.
type crew struct {
	admin, dispatcher, tech1, tech2 *client
	techID1, techID2                string
	job1, job2, note2               string
	customer1, customer2, site2     string
}

func (s *server) crew() crew {
	s.t.Helper()
	var c crew
	c.admin = s.company("Acme", "admin@acme.test")
	c.techID1 = c.admin.create("technicians", map[string]any{"name": "Tech One"})
	c.techID2 = c.admin.create("technicians", map[string]any{"name": "Tech Two"})
	c.dispatcher = s.invite(c.admin, "dispatch@acme.test", "dispatcher", "")
	c.tech1 = s.invite(c.admin, "one@acme.test", "technician", c.techID1)
	c.tech2 = s.invite(c.admin, "two@acme.test", "technician", c.techID2)
	c.customer1 = c.dispatcher.create("customers", map[string]any{"name": "Harbor Cafe", "email": "harbor@customer.test"})
	c.customer2 = c.dispatcher.create("customers", map[string]any{"name": "Hidden Bakery"})
	c.site2 = c.dispatcher.create("sites", map[string]any{"name": "Hidden site", "address": "2 Mill", "customerId": c.customer2})
	c.job1 = c.dispatcher.create("jobs", map[string]any{"title": "Job One", "customerId": c.customer1, "technicianId": c.techID1})
	c.job2 = c.dispatcher.create("jobs", map[string]any{"title": "Hidden Job", "customerId": c.customer2, "siteId": c.site2, "technicianId": c.techID2})
	c.note2 = c.dispatcher.create("job_notes", map[string]any{"body": "Hidden note", "jobId": c.job2})
	return c
}

// Level 3: the wrong role gets 403, another technician's record gets 404.
func TestRoles(t *testing.T) {
	s := startServer(t)
	c := s.crew()

	for _, x := range []struct {
		what, method, path string
		body               map[string]any
	}{
		{"creates a job", "POST", "/api/jobs", map[string]any{"title": "x", "customerId": c.customer1}},
		{"deletes their job", "DELETE", "/api/jobs/" + c.job1, nil},
		{"creates a customer", "POST", "/api/customers", map[string]any{"name": "x"}},
		{"edits a customer", "PATCH", "/api/customers/" + c.customer1, map[string]any{"name": "x"}},
		{"creates a technician", "POST", "/api/technicians", map[string]any{"name": "x"}},
		{"cancels their job", "POST", "/api/jobs/" + c.job1 + "/transitions/cancel", nil},
		{"schedules their job", "POST", "/api/jobs/" + c.job1 + "/transitions/schedule", nil},
		{"hands their job over", "PATCH", "/api/jobs/" + c.job1, map[string]any{"technicianId": c.techID2}},
		{"hands their job over in snake case", "PUT", "/api/jobs/" + c.job1, map[string]any{"technician_id": c.techID2}},
		{"renames their job", "PATCH", "/api/jobs/" + c.job1, map[string]any{"title": "x"}},
		{"opens the new job page", "GET", "/jobs/create", nil},
		{"opens the team page", "GET", "/team", nil},
	} {
		c.tech1.must(403, "technician "+x.what, c.tech1.send(x.method, x.path, x.body))
	}
	c.dispatcher.must(403, "dispatcher opens the team page", c.dispatcher.get("/team"))
	c.dispatcher.must(403, "dispatcher invites", c.dispatcher.form("/team/invites", url.Values{"role": {"admin"}}))
	c.admin.must(200, "admin opens the team page", c.admin.get("/team"))

	for entity, id := range map[string]string{
		"jobs": c.job2, "customers": c.customer2, "sites": c.site2, "technicians": c.techID2, "job_notes": c.note2,
	} {
		c.tech1.must(404, "technician reads another's "+entity, c.tech1.get("/api/"+entity+"/"+id))
		s.lacks("technician's list of "+entity, string(c.tech1.must(200, "list", c.tech1.get("/api/"+entity)).body), "Hidden", id)
		s.lacks("technician's export of "+entity, string(c.tech1.get("/api/"+entity+"/_export.csv").body), "Hidden", id)
		c.tech1.must(404, "technician opens another's "+entity, c.tech1.get(basePaths()[entity]+"/"+id))
	}
	c.tech1.must(404, "technician edits another's job", c.tech1.send("PATCH", "/api/jobs/"+c.job2, map[string]any{"description": "x"}))
	c.dispatcher.must(200, "schedule", c.dispatcher.send("POST", "/api/jobs/"+c.job2+"/transitions/schedule", nil))
	c.tech1.must(404, "technician starts another's job", c.tech1.send("POST", "/api/jobs/"+c.job2+"/transitions/start", nil))
	c.tech1.must(404, "technician notes another's job", c.tech1.send("POST", "/api/job_notes", map[string]any{"body": "x", "jobId": c.job2}))
	s.lacks("a relation filter", string(c.tech1.get("/api/customers?include=jobs").body), "Hidden")

	s.has("technician's own job", string(c.tech1.must(200, "own job", c.tech1.get("/api/jobs/"+c.job1)).body), "Job One")
	c.tech1.must(200, "technician describes their job", c.tech1.send("PATCH", "/api/jobs/"+c.job1, map[string]any{"description": "Compressor swapped"}))
	c.tech1.create("job_notes", map[string]any{"body": "On site", "jobId": c.job1})
	c.dispatcher.must(200, "schedule", c.dispatcher.send("POST", "/api/jobs/"+c.job1+"/transitions/schedule", nil))
	c.tech1.must(200, "technician starts their job", c.tech1.send("POST", "/api/jobs/"+c.job1+"/transitions/start", nil))
}

func TestTeamChanges(t *testing.T) {
	s := startServer(t)
	c := s.crew()
	member := func(email string) string {
		return s.value(`SELECT id FROM memberships WHERE email = $1`, email)
	}
	r := c.admin.form("/team/members/"+member("admin@acme.test")+"/remove", nil)
	if !strings.Contains(r.header.Get("Location"), "last-admin") {
		t.Errorf("the last admin was removed: %d %s", r.status, r.header.Get("Location"))
	}
	other := s.company("Bolt", "b@bolt.test")
	other.must(404, "another company's admin removes a member", other.form("/team/members/"+member("one@acme.test")+"/remove", nil))
	c.admin.must(303, "demote", c.admin.form("/team/members/"+member("dispatch@acme.test")+"/role", url.Values{"role": {"technician"}}))
	c.dispatcher.must(403, "a demoted dispatcher creates a job", c.dispatcher.send("POST", "/api/jobs", map[string]any{"title": "x", "customerId": c.customer1}))
	c.admin.must(303, "remove", c.admin.form("/team/members/"+member("one@acme.test")+"/remove", nil))
	if r := c.tech1.get("/api/jobs"); r.status < 400 {
		t.Errorf("a removed technician still lists jobs: %d %s", r.status, r.body)
	}

	page := c.admin.form("/team/invites", url.Values{"role": {"admin"}})
	code := string(inviteLink.FindSubmatch(page.body)[1])
	s.exec(`UPDATE invites SET expires_at = '2020-01-01 00:00:00+00:00' WHERE used_at IS NULL`)
	late := s.account("late@else.test")
	if r := late.form("/join", url.Values{"code": {code}, "name": {"Late"}}); !strings.Contains(r.header.Get("Location"), "error=invite") {
		t.Errorf("an expired invite worked: %d %s", r.status, r.header.Get("Location"))
	}
}
