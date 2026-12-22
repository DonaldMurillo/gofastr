package devbrowser

import (
	"slices"
	"testing"
)

func TestPageLogLeavesOutWhatTheToolsLoad(t *testing.T) {
	const app = "http://127.0.0.1:8080"
	l := &pageLog{requests: []Request{
		{URL: app + "/__gofastr/runtime.js", Status: 200}, {URL: app + "/__livereload", Status: 200},
		{URL: app + "/__gofastr/live", Status: 500}, {URL: app + "/posts/__draft", Status: 200}, {URL: app + "/_health", Status: 200},
	}}
	_, requests := l.all()
	var got []string
	for _, r := range requests {
		got = append(got, r.URL[len(app):])
	}
	if want := []string{"/__gofastr/live", "/posts/__draft", "/_health"}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}
