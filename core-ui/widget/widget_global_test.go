package widget

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func registerForTest(d Definition) {
	registryMu.Lock()
	registry[d.Name] = &d
	registryMu.Unlock()
}

func TestAllGlobalAndWidgetsGlobalHeader(t *testing.T) {
	IsolateForTest(t)

	// Empty registry: globally uniform across pages.
	if !AllGlobal() {
		t.Fatal("empty registry should report AllGlobal() == true")
	}

	// Register one global ungated widget.
	registerForTest(New("global-toast").Build())
	if !AllGlobal() {
		t.Fatal("global ungated widget should keep AllGlobal() == true")
	}
	rec := httptest.NewRecorder()
	ServeWidgetList(rec, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
	if got := rec.Header().Get("X-Gofastr-Widgets-Global"); got != "1" {
		t.Fatalf("X-Gofastr-Widgets-Global = %q, want 1", got)
	}

	// Adding a page-scoped widget must turn AllGlobal() off and omit the header.
	registerForTest(New("admin-drawer").Pages("/admin").Build())
	if AllGlobal() {
		t.Fatal("page-scoped widget must make AllGlobal() == false")
	}
	rec2 := httptest.NewRecorder()
	ServeWidgetList(rec2, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
	if got := rec2.Header().Get("X-Gofastr-Widgets-Global"); got != "" {
		t.Fatalf("X-Gofastr-Widgets-Global = %q with page-scoped widget, want empty", got)
	}

	// ListedFor or RequireAuthenticated must also disable AllGlobal().
	t.Run("listed-for", func(t *testing.T) {
		IsolateForTest(t)
		registerForTest(New("gated").ListedFor(func(*http.Request) bool { return true }).Build())
		if AllGlobal() {
			t.Fatal("ListedFor widget must make AllGlobal() == false")
		}
	})

	t.Run("require-authenticated", func(t *testing.T) {
		IsolateForTest(t)
		def := New("auth-only").Build()
		def.RequireAuthenticated = true
		registerForTest(def)
		if AllGlobal() {
			t.Fatal("RequireAuthenticated widget must make AllGlobal() == false")
		}
	})

	t.Run("require-session", func(t *testing.T) {
		IsolateForTest(t)
		def := New("session-only").Build()
		def.RequireSession = true
		registerForTest(def)
		if AllGlobal() {
			t.Fatal("RequireSession widget must make AllGlobal() == false")
		}
		rec := httptest.NewRecorder()
		ServeWidgetList(rec, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
		if got := rec.Header().Get("X-Gofastr-Widgets-Global"); got != "" {
			t.Fatalf("X-Gofastr-Widgets-Global = %q with RequireSession widget, want empty", got)
		}
	})
}
