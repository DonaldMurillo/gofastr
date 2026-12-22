package main

import (
	"strings"
	"testing"
)

// Level 7: every change to a job is recorded with who and when; only admins see it.
func TestAuditLog(t *testing.T) {
	s := startServer(t)
	c := s.crew()
	rival := s.company("Bolt", "b@bolt.test")
	note := c.tech1.create("job_notes", map[string]any{"body": "On site", "jobId": c.job1})
	c.tech1.must(200, "describe", c.tech1.send("PATCH", "/api/jobs/"+c.job1, map[string]any{"description": "Compressor swapped"}))
	c.dispatcher.complete(c.job1)
	c.dispatcher.must(200, "rename", c.dispatcher.send("PATCH", "/api/jobs/"+c.job1, map[string]any{"title": "Job One, done"}))

	job := string(c.admin.must(200, "job activity", c.admin.get("/jobs/"+c.job1+"?tab=activity")).body)
	s.has("the job's activity", job, "Compressor swapped", "Job One, done", "one@acme.test", "dispatch@acme.test")
	c.admin.must(204, "delete a note", c.admin.send("DELETE", "/api/job_notes/"+note, nil))
	gone := c.admin.create("jobs", map[string]any{"title": "Mistake", "customerId": c.customer1})
	c.admin.must(204, "delete a job", c.admin.send("DELETE", "/api/jobs/"+gone, nil))
	c.admin.must(409, "delete a job that has notes", c.admin.send("DELETE", "/api/jobs/"+c.job2, nil))

	rows := strings.Split(s.value(`SELECT GROUP_CONCAT(op, ',') FROM (SELECT op FROM audit_log WHERE record_id = $1 ORDER BY created_at, rowid)`, c.job1), ",")
	want := []string{"create", "update", "transition:schedule", "transition:start", "transition:complete", "update"}
	if strings.Join(rows, ",") != strings.Join(want, ",") {
		t.Errorf("recorded %v, want %v", rows, want)
	}
	if n := s.value(`SELECT COUNT(*) FROM audit_log WHERE actor_id IS NULL OR actor_id = '' OR tenant_id IS NULL OR tenant_id = '' OR created_at IS NULL`); n != "0" {
		t.Errorf("%s audit rows lack who, when or which company", n)
	}
	if n := s.value(`SELECT COUNT(*) FROM audit_log WHERE record_id = $1 AND op = 'delete'`, gone); n != "1" {
		t.Errorf("the deletion of a job has %s rows", n)
	}

	page := string(c.admin.must(200, "audit page", c.admin.get("/admin/audit")).body)
	s.has("the audit page", page, c.job1[:8])
	for who, x := range map[string]*client{"a dispatcher": c.dispatcher, "a technician": c.tech1} {
		x.must(403, who+" opens the audit page", x.get("/admin/audit"))
		x.must(403, who+" opens the admin area", x.get("/admin"))
		s.lacks(who+"'s job page", string(x.get("/jobs/"+c.job1+"?tab=activity").body), "?tab=activity", "dispatch@acme.test")
	}
	s.lacks("another company's audit page", string(rival.must(200, "rival audit", rival.get("/admin/audit")).body), c.job1, c.job1[:8], c.job2[:8], "Job One")
	rival.must(404, "another company opens the activity", rival.get("/jobs/"+c.job1+"?tab=activity"))
}
