package main

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func photo(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Level 6: files belong to a job and only its company can fetch them.
func TestFilesArePrivate(t *testing.T) {
	s := startServer(t)
	c := s.crew()
	rival := s.company("Bolt", "b@bolt.test")
	content := photo(t)

	made := c.tech1.must(201, "technician uploads to their job", c.tech1.upload(c.job1, "Freezer door", "door.png", content)).json()
	if data, ok := made["data"].(map[string]any); ok {
		made = data
	}
	key, _ := made["file"].(string)
	id, _ := made["id"].(string)
	if key == "" || id == "" {
		t.Fatalf("upload answered no key: %v", made)
	}
	form := c.dispatcher.must(201, "signed form", c.dispatcher.upload(c.job2, "Hidden form", "signed.pdf", []byte("%PDF-1.4\n%%EOF\n"))).json()
	if data, ok := form["data"].(map[string]any); ok {
		form = data
	}
	hidden, _ := form["file"].(string)

	for who, reader := range map[string]*client{"the uploader": c.tech1, "the dispatcher": c.dispatcher} {
		if got := reader.must(200, who+" downloads", reader.get("/uploads/"+key)); !bytes.Equal(got.body, content) {
			t.Errorf("%s got %d bytes, want %d", who, len(got.body), len(content))
		}
	}
	rival.must(404, "another company downloads", rival.get("/uploads/"+key))
	rival.must(404, "another company reads the record", rival.get("/api/attachments/"+id))
	c.tech1.must(404, "a technician downloads from another's job", c.tech1.get("/uploads/"+hidden))
	c.tech1.must(404, "a technician uploads to another's job", c.tech1.upload(c.job2, "x", "x.png", content))
	if r := s.visitor().get("/uploads/" + key); r.status != 401 && r.status != 303 {
		t.Errorf("a logged-out visitor got %d", r.status)
	}

	customer := rival.create("customers", map[string]any{"name": "Bolt customer"})
	job := rival.create("jobs", map[string]any{"title": "Bolt job", "customerId": customer})
	r := rival.send("POST", "/api/attachments", map[string]any{"jobId": job, "caption": "stolen", "file": key})
	if r.status < 400 {
		t.Errorf("another company attached a stolen key: %d %s", r.status, r.body)
	}
	rival.must(404, "download after the attempt", rival.get("/uploads/"+key))

	html := c.dispatcher.upload(c.job1, "page", "page.html", []byte("<script>alert(1)</script>"))
	if html.status == 201 {
		data, _ := html.json()["data"].(map[string]any)
		served := c.dispatcher.get("/uploads/" + data["file"].(string))
		if ct := served.header.Get("Content-Type"); ct != "application/octet-stream" {
			t.Errorf("uploaded HTML is served as %q", ct)
		}
	}
}
