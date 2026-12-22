package main

import (
	"net/url"
	"strings"
	"testing"
)

// Level 8: search finds by customer name and by note text, within the caller's reach.
func TestSearch(t *testing.T) {
	s := startServer(t)
	c := s.crew()
	rival := s.company("Bolt", "b@bolt.test")
	c.dispatcher.create("job_notes", map[string]any{"body": "Gate code is under the blue pot", "jobId": c.job1})

	find := func(who *client, q string) string {
		t.Helper()
		page := string(who.must(200, "search "+q, who.get("/search?q="+url.QueryEscape(q))).body)
		_, main, _ := strings.Cut(page, "<main")
		return main
	}
	byName := find(c.dispatcher, "harbor caf")
	s.has("search by customer name", byName, "/customers/"+c.customer1, "/jobs/"+c.job1)
	s.lacks("search by customer name", byName, c.job2, c.customer2)
	s.has("search by note text", find(c.dispatcher, "blue pot"), "/jobs/"+c.job1, "Gate code is under the blue pot")
	s.has("search by job title", find(c.dispatcher, "hidden job"), "/jobs/"+c.job2)

	for _, q := range []string{"Hidden", "Hidden note", "Hidden Bakery"} {
		s.has("the office's search", find(c.dispatcher, q), c.job2)
		s.lacks("another technician's search", find(c.tech1, q), c.job2, c.customer2, "Hidden Job")
	}
	s.has("a technician's own search", find(c.tech1, "blue pot"), "/jobs/"+c.job1)
	for _, q := range []string{"harbor", "blue pot", "Job", "%", "_"} {
		s.lacks("another company's search", find(rival, q), c.job1, c.job2, c.customer1, "Gate code")
	}
	s.lacks("an odd search", find(c.dispatcher, strings.Repeat("x", 500)), "/jobs/"+c.job1)
	find(c.dispatcher, "<script>'\"")
	if r := s.visitor().get("/search?q=harbor"); r.status != 303 {
		t.Errorf("a logged-out visitor searches: %d", r.status)
	}
}
