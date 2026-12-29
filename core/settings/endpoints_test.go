package settings

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const refundEntry = `endpoints:
  - name: refund_order
    entity: orders
    method: POST
    path: "{id}/refund"
    handler: entities/refunds.go#RefundOrder
    description: Refund a delivered order.
    mcp: true
    public: true
`

const hintedEntry = refundEntry + `    hints:
      title: "Refund an order"
      destructive: true
      open_world: true
`

func parseEndpoints(t *testing.T, doc string) ([]Endpoint, error) {
	t.Helper()
	f, err := Parse(FileName, []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return f.Endpoints()
}

func refundEndpoint() Endpoint {
	return Endpoint{
		Name: "refund_order", Entity: "orders", Method: "POST", Path: "{id}/refund",
		Handler: "entities/refunds.go#RefundOrder", Description: `Refund "in full" or in part.`, MCP: true, Public: true,
	}
}

func buildEndpointEntry(over map[string]string) string {
	fields := map[string]string{
		"name": "refund_order", "entity": "orders", "method": "POST",
		"path": `"{id}/refund"`, "handler": "entities/refunds.go#RefundOrder",
	}
	for k, v := range over {
		fields[k] = v
	}
	var b strings.Builder
	b.WriteString("endpoints:\n  -")
	first := true
	for _, k := range []string{"name", "entity", "method", "path", "handler", "description", "mcp", "public", "extra"} {
		v, ok := fields[k]
		if !ok || v == "<none>" {
			continue
		}
		if !first {
			b.WriteString("   ")
		}
		first = false
		b.WriteString(" " + k + ": " + v + "\n")
	}
	return b.String()
}

func TestEndpointsDecode(t *testing.T) {
	got, err := parseEndpoints(t, refundEntry)
	if err != nil {
		t.Fatal(err)
	}
	want := Endpoint{Name: "refund_order", Entity: "orders", Method: "POST", Path: "{id}/refund",
		Handler: "entities/refunds.go#RefundOrder", Description: "Refund a delivered order.", MCP: true, Public: true}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %+v", got)
	}
	e := got[0]
	if e.HandlerFile() != "entities/refunds.go" || e.HandlerName() != "RefundOrder" {
		t.Fatalf("handler parts = %q, %q", e.HandlerFile(), e.HandlerName())
	}
	if p := e.PathParams(); len(p) != 1 || p[0] != "id" {
		t.Fatalf("path params = %v", p)
	}
}

func TestEndpointsRefuseBadEntries(t *testing.T) {
	cases := []struct{ name, doc, want string }{
		{"not a list", "endpoints:\n  refund: x\n", "must be a list"},
		{"unknown key", buildEndpointEntry(map[string]string{"extra": "1"}), `unknown key "extra"`},
		{"missing handler", buildEndpointEntry(map[string]string{"handler": "<none>"}), "handler is required"},
		{"camel name", buildEndpointEntry(map[string]string{"name": "refundOrder"}), "must be snake_case"},
		{"lower method", buildEndpointEntry(map[string]string{"method": "post"}), `method "post" must be one of`},
		{"absolute path", buildEndpointEntry(map[string]string{"path": "/orders/{id}/refund"}), "must be relative"},
		{"trailing slash", buildEndpointEntry(map[string]string{"path": `"{id}/refund/"`}), "no leading or trailing slash"},
		{"params only", buildEndpointEntry(map[string]string{"path": `"{id}"`}), "needs a literal segment"},
		{"param twice", buildEndpointEntry(map[string]string{"path": `"{id}/x/{id}"`}), "names {id} twice"},
		{"dot segment", buildEndpointEntry(map[string]string{"path": `"{id}/.."`}), `segment ".."`},
		{"underscore segment", buildEndpointEntry(map[string]string{"path": "_batch"}), `segment "_batch"`},
		{"move route", buildEndpointEntry(map[string]string{"path": `"{id}/transitions/{key}"`}), "state-move route"},
		{"handler outside entities", buildEndpointEntry(map[string]string{"handler": "app/refunds.go#RefundOrder"}), "must name a file in entities/"},
		{"handler traversal", buildEndpointEntry(map[string]string{"handler": "entities/../main.go#Main"}), "must name a file in entities/"},
		{"handler test file", buildEndpointEntry(map[string]string{"handler": "entities/refunds_test.go#RefundOrder"}), "must name a file in entities/"},
		{"handler gen file", buildEndpointEntry(map[string]string{"handler": "entities/endpoints.gen.go#RefundOrder"}), "must name a file in entities/"},
		{"handler unexported", buildEndpointEntry(map[string]string{"handler": "entities/refunds.go#refundOrder"}), "must name a file in entities/"},
		{"handler no name", buildEndpointEntry(map[string]string{"handler": "entities/refunds.go"}), "must name a file in entities/"},
		{"mcp string", buildEndpointEntry(map[string]string{"mcp": "yes"}), "mcp must be true or false"},
		{"public string", buildEndpointEntry(map[string]string{"public": `"true"`}), "public must be true or false"},
		{"description newline", buildEndpointEntry(map[string]string{"description": `"one\ntwo"`}), "one line of text"},
		{"name not string", buildEndpointEntry(map[string]string{"name": "12"}), "name must be a string"},
		{"camel entity", buildEndpointEntry(map[string]string{"entity": "orderLines"}), `entity "orderLines" must be an entity name`},
		{"camel param", buildEndpointEntry(map[string]string{"path": `"{orderID}/refund"`}), `parameter "{orderID}" must be a snake_case name`},
		{"scalar entry", "endpoints:\n  - refund\n", "endpoints[0] must be a map with name, entity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseEndpoints(t, tc.doc); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, tc.doc)
			}
		})
	}
}

func TestEndpointsRefuseDuplicates(t *testing.T) {
	second := "  - name: refund_order\n    entity: products\n    method: POST\n    path: restock\n    handler: entities/stock.go#Restock\n"
	if _, err := parseEndpoints(t, refundEntry+second); err == nil || !strings.Contains(err.Error(), "name refund_order is taken") {
		t.Fatalf("duplicate name: err = %v", err)
	}
	sameRoute := "  - name: refund_again\n    entity: orders\n    method: POST\n    path: \"{order}/refund\"\n    handler: entities/refunds.go#RefundAgain\n"
	if _, err := parseEndpoints(t, refundEntry+sameRoute); err == nil || !strings.Contains(err.Error(), "is endpoint refund_order's route already") {
		t.Fatalf("duplicate route: err = %v", err)
	}
	if _, err := parseEndpoints(t, refundEntry+strings.Replace(sameRoute, "POST", "DELETE", 1)); err != nil {
		t.Fatalf("same path, other method: %v", err)
	}
}

func TestSetEndpointsKeepsTheRestOfTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	head := "version: 1\n\nunmounted:\n  - source: \"github.com/DonaldMurillo/gofastr/battery/auth\"\n    path: \"internal/auth\"\n"
	writeFile(t, p, head+"\n"+refundEntry)
	want := []Endpoint{refundEndpoint(), {Name: "ping", Entity: "orders", Method: "GET", Path: "ping", Handler: "entities/refunds.go#Ping"}}
	if err := SetEndpoints(p, want); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, p); !strings.HasPrefix(got, head) {
		t.Fatalf("other sections changed:\n%s", got)
	}
	if got, err := mustLoad(t, p).Endpoints(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("endpoints = %+v, err = %v", got, err)
	}
	if err := SetEndpoints(p, nil); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, p); strings.Contains(got, "endpoints") || !strings.HasPrefix(got, head) {
		t.Fatalf("after removal:\n%s", got)
	}
}

func TestSetEndpointsRefusesBadEntry(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	bad := refundEndpoint()
	bad.Path = "/orders/{id}/refund"
	if err := SetEndpoints(p, []Endpoint{bad}); err == nil {
		t.Fatal("an absolute path was written")
	}
	assertAbsent(t, p, "a refused write left a file")
}

func TestFormatEndpointsQuotesKeywords(t *testing.T) {
	var want []Endpoint
	for i, word := range []string{"true", "false", "null"} {
		want = append(want, Endpoint{Name: word, Entity: word, Method: "GET", Path: "ping", Handler: "entities/k.go#K" + strconv.Itoa(i)})
	}
	f, err := Parse(FileName, []byte("version: 1\n\n"+FormatEndpoints(want)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.Endpoints(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("endpoints = %+v, err = %v", got, err)
	}
}

func TestSetEndpointsRefusesOneRouteTwice(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	again := refundEndpoint()
	again.Name, again.Path, again.Handler = "refund_again", "{order_id}/refund", "entities/refunds.go#RefundAgain"
	if err := SetEndpoints(p, []Endpoint{refundEndpoint(), again}); err == nil || !strings.Contains(err.Error(), "route already") {
		t.Fatalf("err = %v, want the route refusal", err)
	}
}

func TestEndpointNamesFirstMissingField(t *testing.T) {
	for range 32 {
		if _, err := parseEndpoints(t, "endpoints:\n  - entity: orders\n    method: POST\n    handler: h.go#H\n"); err == nil || !strings.Contains(err.Error(), "name is required") {
			t.Fatalf("err = %v, want the name field named first", err)
		}
	}
}

func TestEndpointHintsDecodeAndRoundTrip(t *testing.T) {
	got, err := parseEndpoints(t, hintedEntry)
	if err != nil {
		t.Fatal(err)
	}
	want := EndpointHints{Title: "Refund an order", Destructive: HintTrue, OpenWorld: HintTrue}
	if len(got) != 1 || got[0].Hints != want {
		t.Fatalf("hints = %+v, want %+v", got, want)
	}
	explicit, err := parseEndpoints(t, hintedEntry+"      read_only: false\n      idempotent: false\n")
	want.ReadOnly, want.Idempotent = HintFalse, HintFalse
	if err != nil || len(explicit) != 1 || explicit[0].Hints != want {
		t.Fatalf("explicit false hints = %+v, %v; want %+v", explicit, err, want)
	}
	if FormatEndpoints(nil) != "" {
		t.Fatalf("FormatEndpoints(nil) = %q, want no section at all", FormatEndpoints(nil))
	}
	p := filepath.Join(t.TempDir(), FileName)
	writeFile(t, p, "version: 1\n")
	if err := SetEndpoints(p, got); err != nil {
		t.Fatalf("SetEndpoints: %v", err)
	}
	if back, err := mustLoad(t, p).Endpoints(); err != nil || !slices.Equal(back, got) {
		t.Fatalf("read back %+v, err = %v", back, err)
	}
}

func TestEndpointHintsRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ hints, want string }{
		"unknown key":  {"      read_ony: true\n", `unknown key "read_ony"`},
		"not a bool":   {"      read_only: yes please\n", "read_only must be true or false"},
		"title type":   {"      title: [a]\n", "title must be a string"},
		"long title":   {"      title: \"" + strings.Repeat("a", maxHintTitleBytes+1) + "\"\n", "at most 128 bytes"},
		"control char": {"      title: \"a\\u0007b\"\n", "one line of text"},
		"separator":    {"      title: \"a\\u2028b\"\n", "one line of text"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseEndpoints(t, refundEntry+"    hints:\n"+tc.hints); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
	if _, err := parseEndpoints(t, refundEntry+"    hints: true\n"); err == nil || !strings.Contains(err.Error(), "hints must be a map") {
		t.Fatalf("scalar hints: err = %v", err)
	}
	if _, err := parseEndpoints(t, strings.Replace(hintedEntry, "    mcp: true\n", "", 1)); err == nil || !strings.Contains(err.Error(), "set mcp: true") {
		t.Fatalf("hints without mcp: err = %v", err)
	}
	built := refundEndpoint()
	built.Hints.ReadOnly = Hint(7)
	if err := built.Validate(); err == nil {
		t.Fatal("Validate accepted a hint that is neither unset, false nor true")
	}
}

func TestEndpointMCPHintsDefaultByMethod(t *testing.T) {
	type hints struct{ readOnly, destructive, idempotent, openWorld bool }
	for method, want := range map[string]hints{
		"GET":    {true, false, true, false},
		"POST":   {false, false, false, false},
		"PUT":    {false, true, true, false},
		"PATCH":  {false, true, false, false},
		"DELETE": {false, true, true, false},
	} {
		h := Endpoint{Method: method}.MCPHints()
		if got := (hints{h.ReadOnly, h.Destructive, h.Idempotent, h.OpenWorld}); got != want {
			t.Errorf("%s defaults %+v, want %+v", method, got, want)
		}
	}
	override := Endpoint{Method: "DELETE", Hints: EndpointHints{Title: "Clear", Destructive: HintFalse, OpenWorld: HintTrue}}.MCPHints()
	if override.Destructive || !override.OpenWorld || !override.Idempotent || override.Title != "Clear" {
		t.Fatalf("an explicit hint did not win over the method default: %+v", override)
	}
}
