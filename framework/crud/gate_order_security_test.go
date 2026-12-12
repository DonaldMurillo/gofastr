package crud

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// gateSurface is one write route of the owner-scoped world, with the body
// its JSON request carries.
type gateSurface struct {
	name, method, body string
	h                  func() http.HandlerFunc
}

// gateShape is one way an anonymous caller can label that body; the JSON
// label is the reference whose answer the others must match.
type gateShape struct {
	name    string
	ct      string
	headers map[string]string
}

func gateSurfaces(ch *CrudHandler) []gateSurface {
	return []gateSurface{
		{"create", http.MethodPost, `{"number":"n"}`, ch.Create},
		{"update", http.MethodPatch, `{"number":"n"}`, ch.Update},
		{"batch create", http.MethodPost, `{"items":[{"number":"n"}]}`, ch.BatchCreate},
		{"batch update", http.MethodPatch, `{"items":[{"id":"i1","number":"n"}]}`, ch.BatchUpdate},
		{"batch delete", http.MethodDelete, `{"ids":["i1"]}`, ch.BatchDelete},
		{"transition", http.MethodPost, ``, ch.Transition},
	}
}

func gateShapes() []gateShape {
	return []gateShape{
		{"json", "application/json", nil},
		{"text/plain", "text/plain", nil},
		{"no content type", "", nil},
		{"cross-site multipart", "multipart/form-data; boundary=x", map[string]string{"Sec-Fetch-Site": "cross-site"}},
	}
}

// gateOrderWorld is the owner-scoped invoices world with one row alice owns.
func gateOrderWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := statesScopedWorld(t, &entity.ScopeConfig{OwnerField: "user_id"}, "user_id TEXT NOT NULL")
	if _, err := db.Exec(`INSERT INTO invoices (id, number, status, user_id) VALUES ('i1', 'n', 'draft', 'alice')`); err != nil {
		t.Fatal(err)
	}
	return ch, db
}

// gateShapeRequest is the anonymous request that labels s's body as shape.
func gateShapeRequest(s gateSurface, shape gateShape) *http.Request {
	req := httptest.NewRequest(s.method, "/invoices/i1", strings.NewReader(s.body))
	if shape.ct != "" {
		req.Header.Set("Content-Type", shape.ct)
	}
	for k, v := range shape.headers {
		req.Header.Set(k, v)
	}
	req.SetPathValue("id", "i1")
	req.SetPathValue("key", "issue")
	return req
}

// assertGateFirst serves s anonymously under every shape and wants the
// gate's 401 each time; the JSON answer is the reference.
func assertGateFirst(t *testing.T, s gateSurface) {
	t.Helper()
	var reference string
	for _, shape := range gateShapes() {
		rr := httptest.NewRecorder()
		s.h()(rr, gateShapeRequest(s, shape))
		if shape.name == "json" {
			reference = rr.Body.String()
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("%s as anonymous with JSON = %d, want 401 (%s)", s.name, rr.Code, reference)
			}
			continue
		}
		if rr.Code != http.StatusUnauthorized || rr.Body.String() != reference {
			t.Errorf("SECURITY: anonymous %s with %s answered %d (%s), want the gate's 401 (%s) — a pre-auth media-type oracle",
				s.name, shape.name, rr.Code, strings.TrimSpace(rr.Body.String()), strings.TrimSpace(reference))
		}
	}
}

// Property: every generated route of an owner-scoped entity answers the
// scope gate before any other handler work. An anonymous caller gets the
// gate's 401 whatever Content-Type, body or bus state it meets; a 415,
// the cross-site 403 and the no-bus 503 reach only a caller the gate let
// through.
func TestScopeGateRunsBeforeShapeChecks(t *testing.T) {
	ch, _ := gateOrderWorld(t)
	for _, s := range gateSurfaces(ch) {
		assertGateFirst(t, s)
	}
}

// The _events route answers the scope gate before it reports a missing bus.
func TestEventsGatePrecedesBusCheck(t *testing.T) {
	ch, _ := gateOrderWorld(t)
	req := httptest.NewRequest(http.MethodGet, "/invoices/_events", nil)
	rr := httptest.NewRecorder()
	ch.EventStream()(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("SECURITY: anonymous GET _events with no event bus answered %d (%s), want the gate's 401", rr.Code, strings.TrimSpace(rr.Body.String()))
	}
}
