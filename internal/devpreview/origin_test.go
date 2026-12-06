package devpreview

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOriginTreatsPreviewAsExternal(t *testing.T) {
	t.Setenv(OriginKeyEnv, "test-origin")
	for _, tc := range []struct {
		name, key, addr string
		setup, proxied  bool
		status          int
	}{
		{"local request", "", "127.0.0.1:1234", false, false, 200},
		{"preview request", "test-origin", "127.0.0.1:1234", false, true, 200},
		{"wrong key", "wrong", "127.0.0.1:1234", false, false, 404},
		{"nonlocal key", "test-origin", "192.168.1.3:1234", false, false, 404},
		{"interactive setup", "test-origin", "127.0.0.1:1234", true, false, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := Origin(expectPreviewIdentity(t, tc.proxied), func() bool { return tc.setup })
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.addr
			if tc.key != "" {
				r.Header.Set(OriginKeyHeader, tc.key)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || (w.Header().Get(OriginReadyHeader) == "1") != tc.proxied ||
				(w.Header().Get("X-Test-App-Called") == "1") != (tc.status == http.StatusOK) {
				t.Fatalf("response %d %v", w.Code, w.Header())
			}
		})
	}
}

func expectPreviewIdentity(t *testing.T, proxied bool) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-App-Called", "1")
		if r.Header.Get(OriginKeyHeader) != "" || (r.TLS != nil) != proxied {
			t.Error("unexpected origin key or TLS state")
		}
		if proxied && r.RemoteAddr != "192.0.2.1:0" {
			t.Errorf("preview kept loopback identity: %s", r.RemoteAddr)
		}
	}
}

func TestOriginRejectsDuplicateKeys(t *testing.T) {
	t.Setenv(OriginKeyEnv, "test-origin")
	h := Origin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("duplicate preview keys reached the app")
	}), nil)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Add(OriginKeyHeader, "test-origin")
	r.Header.Add(OriginKeyHeader, "test-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d for duplicate origin keys", w.Code)
	}
}
