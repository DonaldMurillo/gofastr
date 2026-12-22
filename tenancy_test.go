package main

import "testing"

// Level 2: company B cannot see or change company A's data in the UI, API or MCP.
func TestCompaniesAreIsolated(t *testing.T) {
	s := startServer(t)
	a, b := s.company("Acme", "a@acme.test"), s.company("Bolt", "b@bolt.test")

	ids := map[string]string{}
	ids["customers"] = a.create("customers", map[string]any{"name": "SECRET-customer"})
	ids["sites"] = a.create("sites", map[string]any{"name": "SECRET-site", "address": "1 Quay", "customerId": ids["customers"]})
	ids["technicians"] = a.create("technicians", map[string]any{"name": "SECRET-tech"})
	ids["jobs"] = a.create("jobs", map[string]any{"title": "SECRET-job", "customerId": ids["customers"], "siteId": ids["sites"], "technicianId": ids["technicians"]})
	ids["job_notes"] = a.create("job_notes", map[string]any{"body": "SECRET-note", "jobId": ids["jobs"]})
	own := b.create("customers", map[string]any{"name": "Bolt customer"})

	paths := basePaths()
	patch := map[string]map[string]any{
		"customers": {"name": "x"}, "sites": {"name": "x"}, "technicians": {"name": "x"}, "jobs": {"title": "x"}, "job_notes": {"body": "x"},
	}
	for entity, id := range ids {
		api := "/api/" + entity
		s.has("A's own list", string(a.must(200, "A lists "+entity, a.get(api)).body), "SECRET")
		s.lacks("B's list of "+entity, string(b.must(200, "B lists "+entity, b.get(api)).body), "SECRET", id)
		s.lacks("B's search of "+entity, string(b.get(api+"?q=SECRET").body), id)
		s.lacks("B's export of "+entity, string(b.get(api+"/_export.csv").body), "SECRET")
		b.must(404, "B reads "+entity, b.get(api+"/"+id))
		b.must(404, "B patches "+entity, b.send("PATCH", api+"/"+id, patch[entity]))
		b.must(404, "B deletes "+entity, b.send("DELETE", api+"/"+id, nil))
		if r := b.send("DELETE", api+"/_batch", map[string]any{"ids": []string{id}}); r.status < 400 {
			t.Errorf("B batch-deletes %s: status %d: %s", entity, r.status, r.body)
		}
		page := b.get(paths[entity] + "/" + id)
		s.lacks("B's record screen of "+entity, string(page.body), "SECRET")
		s.has("A's record screen", string(a.get(paths[entity]+"/"+id).body), "SECRET")

		s.has("A's MCP get", a.tool(entity+"_get", map[string]any{"id": id}), "SECRET")
		s.lacks("B's MCP get", b.tool(entity+"_get", map[string]any{"id": id}), "SECRET")
		s.has("A's MCP list", a.tool(entity+"_list", nil), "SECRET", id)
		s.lacks("B's MCP list", b.tool(entity+"_list", nil), "SECRET", id)
		args := map[string]any{"id": id}
		for k, v := range patch[entity] {
			args[k] = v
		}
		b.deniedTool(entity+"_get", map[string]any{"id": id})
		b.deniedTool(entity+"_update", args)
		b.deniedTool(entity+"_delete", map[string]any{"id": id})
		s.has("A's record after B's attempts", string(a.must(200, "A reads "+entity, a.get(api+"/"+id)).body), "SECRET")
	}

	s.has("A's board", string(a.must(200, "A opens the board", a.get("/board")).body), "SECRET-job")
	s.lacks("B's board", string(b.must(200, "B opens the board", b.get("/board")).body), "SECRET")

	b.must(404, "B moves A's job", b.send("POST", "/api/jobs/"+ids["jobs"]+"/transitions/schedule", nil))
	b.deniedTool("jobs_schedule", map[string]any{"id": ids["jobs"]})
	s.has("A's job state", string(a.get("/api/jobs/"+ids["jobs"]).body), `"status":"new"`)

	if r := b.send("POST", "/api/jobs", map[string]any{"title": "steal", "customerId": ids["customers"]}); r.status < 400 {
		t.Errorf("B links a job to A's customer: status %d: %s", r.status, r.body)
	}
	b.deniedTool("jobs_create", map[string]any{"title": "steal", "customer_id": ids["customers"]})
	tenantA := s.value(`SELECT tenant_id FROM customers WHERE id = $1`, ids["customers"])
	for _, key := range []string{"tenantId", "tenant_id"} {
		planted := b.create("customers", map[string]any{"name": "planted", key: tenantA})
		if got := s.value(`SELECT tenant_id FROM customers WHERE id = $1`, planted); got == tenantA || got == "" {
			t.Errorf("%s: B planted a customer in company %q (A is %q)", key, got, tenantA)
		}
	}
	s.lacks("A's list after a spoofed tenant id", string(a.get("/api/customers").body), "planted", own)

	stranger := s.account("nobody@else.test")
	for entity := range ids {
		if r := stranger.get("/api/" + entity); r.status < 400 {
			t.Errorf("a user with no company lists %s: %d %s", entity, r.status, r.body)
		}
	}
	if loc := stranger.must(303, "no company", stranger.get("/jobs")).header.Get("Location"); loc != "/welcome" {
		t.Errorf("a user with no company goes to %q, want /welcome", loc)
	}
}
