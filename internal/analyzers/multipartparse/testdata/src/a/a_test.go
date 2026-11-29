package a

import "net/http"

func inTest(r *http.Request) {
	if r.Header.Get("Content-Type") != "multipart/form-data" {
		_ = r.ParseForm()
	}
}
