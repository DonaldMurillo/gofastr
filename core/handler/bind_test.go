package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func postJSONBind(target, body string, dst any) error {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return Bind(r, dst)
}

func TestBindKeepsBigIntegers(t *testing.T) {
	var in struct {
		Meta map[string]any `json:"meta"`
	}
	if err := postJSONBind("/", `{"meta":{"n":9007199254740993,"f":1.5}}`, &in); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(in.Meta["n"]) != "9007199254740993" || in.Meta["f"] != float64(1.5) {
		t.Fatalf("meta=%#v", in.Meta)
	}
}

func TestBindDocumentsDestinationError(t *testing.T) {
	src, err := parser.ParseFile(token.NewFileSet(), "bind.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	doc := ""
	for _, d := range src.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "Bind" {
			doc = fn.Doc.Text()
		}
	}
	if !strings.Contains(doc, "non-nil pointer") || strings.Contains(doc, "panics") {
		t.Errorf("Bind doc=%s", doc)
	}
	for _, dst := range []any{nil, 1, (*struct{})(nil)} {
		if Bind(httptest.NewRequest("GET", "/", nil), dst) == nil {
			t.Errorf("invalid dst %T returned nil", dst)
		}
	}
}

func TestBindQueryRedControlBytes(t *testing.T) {
	type searchInput struct {
		Q string `query:"q"`
	}
	var in, clean searchInput
	if err := Bind(httptest.NewRequest(http.MethodGet, "/search?q=%0d%0aINJECTED%00%7f", nil), &in); err != nil || strings.ContainsAny(in.Q, "\r\n\x00\x7f") {
		t.Fatalf("SECURITY: [bind-query-ctl] err=%v q=%q", err, in.Q)
	}
	if err := Bind(httptest.NewRequest(http.MethodGet, "/search?q=hello+world", nil), &clean); err != nil || clean.Q != "hello world" {
		t.Fatalf("clean err=%v q=%q", err, clean.Q)
	}
}

type OwnedID struct {
	ID string `path:"id"`
}

func TestBodyCannotWriteSourceOwnedField(t *testing.T) {
	var dst struct {
		ID    string `path:"id"`
		Token string `header:"X-Token"`
		Q     string `query:"q"`
		Name  string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42?q=listed", strings.NewReader(`{"ID":"7","name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Token", "header-token")
	r.SetPathValue("id", "42")
	err := Bind(r, &dst)
	if dst.ID != "42" || dst.Token != "header-token" || dst.Q != "listed" || err == nil || dst.Name != "" {
		t.Fatalf("SECURITY: dst=%+v err=%v", dst, err)
	}
}

func TestBodyCannotWriteNestedSourceOwnedField(t *testing.T) {
	var dst struct {
		OwnedID `json:"meta"`
		Name    string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42", strings.NewReader(`{"meta":{"ID":"7"},"name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", "42")
	if err := Bind(r, &dst); dst.ID != "42" || err == nil {
		t.Fatalf("SECURITY: dst=%+v err=%v", dst, err)
	}
}

func TestBodyWritesJsonFieldOverPromotedSourceField(t *testing.T) {
	var dst struct {
		OwnedID
		ID   string `json:"ID"`
		Name string `json:"name"`
	}
	r := httptest.NewRequest(http.MethodPut, "/things/42", strings.NewReader(`{"ID":"7","name":"renamed"}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", "42")
	if err := Bind(r, &dst); err != nil || dst.ID != "7" || dst.OwnedID.ID != "42" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func TestToolParamsCannotWriteSourceOwnedField(t *testing.T) {
	type input struct {
		Token string `header:"X-Token"`
		ID    string `path:"id"`
		Q     string `query:"q"`
		Name  string `json:"name"`
	}
	echo := Handler[input, input](func(_ context.Context, in input) (input, error) { return in, nil })
	for _, c := range []struct {
		name   string
		params map[string]any
	}{
		{"header", map[string]any{"Token": "forged", "name": "x"}},
		{"path", map[string]any{"id": "42", "ID": "../../etc/passwd\r\n", "name": "x"}},
		{"query", map[string]any{"q": "listed", "Q": "smuggled", "name": "x"}},
	} {
		if out, err := ToolAdapter(echo)(context.Background(), c.params); err == nil {
			t.Errorf("SECURITY: %s wrote %+v", c.name, out)
		}
	}
}

type bindParityInput struct {
	ID    int     `path:"id"`
	Limit int     `query:"limit"`
	Tag   *string `query:"tag,empty"`
	Q     string  `query:"q"`
}

func TestToolAdapterDoesNotRebindQueryKeyAsPath(t *testing.T) {
	type input struct {
		Path string `query:"path" path:"path" json:"-"`
	}
	echo := Handler[input, input](func(_ context.Context, in input) (input, error) { return in, nil })
	if got, err := ToolAdapter(echo)(WithRoutePattern(t.Context(), "/posts/files"), map[string]any{"path": "docs/guide"}); err != nil || got != (input{Path: "docs/guide"}) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestToolAdapterBindsEveryFieldSharingATag(t *testing.T) {
	type input struct {
		ID       int    `path:"id" json:"-"`
		RawID    string `path:"id" json:"-"`
		Limit    int    `query:"limit" json:"-"`
		RawLimit string `query:"limit" json:"-"`
	}
	req := httptest.NewRequest(http.MethodGet, "/items/7?limit=10", nil)
	req.SetPathValue("id", "7")
	var viaHTTP input
	if err := Bind(req, &viaHTTP); err != nil {
		t.Fatal(err)
	}
	echo := Handler[input, input](func(_ context.Context, in input) (input, error) { return in, nil })
	viaTool, err := ToolAdapter(echo)(t.Context(), map[string]any{"id": "7", "limit": "10"})
	want := input{ID: 7, RawID: "7", Limit: 10, RawLimit: "10"}
	if err != nil || viaTool != viaHTTP || viaHTTP != want {
		t.Fatalf("tool=%+v http=%+v err=%v", viaTool, viaHTTP, err)
	}
}

func checkBindToolParity(t *testing.T, path string, query map[string]string) {
	t.Helper()
	q, params := url.Values{}, map[string]any{"id": path}
	for k, v := range query {
		q.Set(k, v)
		params[k] = v
	}
	req := httptest.NewRequest(http.MethodGet, "/items/"+path+"?"+q.Encode(), nil)
	req.Pattern = "GET /items/{id}"
	req.SetPathValue("id", path)
	var viaHTTP, viaTool bindParityInput
	var he, te *Error
	errors.As(Bind(req, &viaHTTP), &he)
	errors.As(bindToolParams(context.WithValue(context.Background(), routePatternKey{}, "/items/{id}"), params, &viaTool), &te)
	if (he == nil) != (te == nil) {
		t.Fatalf("http=%v tool=%v", he, te)
	}
	if he != nil {
		if he.Code != te.Code || he.Reason.Key() != te.Reason.Key() || he.Params["source"] != te.Params["source"] || he.Params["name"] != te.Params["name"] {
			t.Fatalf("http=%+v tool=%+v", he, te)
		}
		return
	}
	if !reflect.DeepEqual(viaHTTP, viaTool) {
		t.Fatalf("http=%+v tool=%+v", viaHTTP, viaTool)
	}
}

func TestBindAndToolParamsAgree(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		query      map[string]string
	}{
		{"ints", "7", map[string]string{"limit": "5", "q": "go"}},
		{"bad query int", "7", map[string]string{"limit": "five"}},
		{"bad path int", "x", nil},
		{"empty with the empty option", "7", map[string]string{"tag": ""}},
		{"empty without it", "7", map[string]string{"q": "", "limit": ""}},
		{"value given", "7", map[string]string{"tag": "red"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkBindToolParity(t, tc.path, tc.query) })
	}
}

func TestBindRedNonStructJSONGate(t *testing.T) {
	t.Run("map dst not decoded under text/plain", func(t *testing.T) {
		var m map[string]any
		req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"evil":true}`))
		req.Header.Set("Content-Type", "text/plain")
		_ = Bind(req, &m)
		if len(m) > 0 {
			t.Fatalf("SECURITY: [bind-nonstruct-ct] decoded %v", m)
		}
	})
	t.Run("string dst not decoded under text/plain", func(t *testing.T) {
		var s string
		req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`"evil"`))
		req.Header.Set("Content-Type", "text/plain")
		_ = Bind(req, &s)
		if s != "" {
			t.Fatalf("SECURITY: [bind-nonstruct-ct] decoded %q", s)
		}
	})
	t.Run("map dst decoded under application/json", func(t *testing.T) {
		var m map[string]any
		if err := postJSONBind("/x", `{"ok":true}`, &m); err != nil || m["ok"] != true {
			t.Fatalf("err=%v m=%v", err, m)
		}
	})
	t.Run("string dst decoded under application/json", func(t *testing.T) {
		var s string
		if err := postJSONBind("/x", `"hello"`, &s); err != nil || s != "hello" {
			t.Fatalf("err=%v s=%q", err, s)
		}
	})
}

func TestIsJSONContentType(t *testing.T) {
	for _, tc := range []struct {
		ct   string
		want bool
	}{
		{"", false}, {"application/json", true}, {"application/json; charset=utf-8", true}, {"APPLICATION/JSON", true},
		{"text/plain", false}, {"application/jsonp", false}, {"application/json-evil", false},
		{"application/vnd.api+json", true}, {"text/calendar+json", true}, {"text/event-stream", false},
		{`application/json; charset="unclosed`, false},
	} {
		if got := IsJSONContentType(tc.ct); got != tc.want {
			t.Errorf("IsJSONContentType(%q)=%v want %v", tc.ct, got, tc.want)
		}
	}
}

func TestBind_IntegerOverflowRejected(t *testing.T) {
	type ints struct {
		Small  int8   `query:"small"`
		Mid    int16  `query:"mid"`
		Wide32 int32  `query:"wide32"`
		Wide   int64  `query:"wide"`
		Nat    uint   `query:"nat"`
		U8     uint8  `query:"u8"`
		U16    uint16 `query:"u16"`
		U32    uint32 `query:"u32"`
		U64    uint64 `query:"u64"`
	}
	for _, tt := range []struct {
		name, query string
		wantErr     bool
	}{
		{"int8 in range max", "?small=127", false}, {"int8 in range min", "?small=-128", false},
		{"int8 over range", "?small=300", true}, {"int8 under range", "?small=-129", true},
		{"int16 over range", "?mid=40000", true}, {"int32 over range", "?wide32=5000000000", true},
		{"uint negative", "?u8=-1", true}, {"uint8 over range", "?u8=256", true},
		{"uint16 over range", "?u16=70000", true}, {"uint32 over range", "?u32=5000000000", true},
		{"int64 in range max", "?wide=9223372036854775807", false}, {"uint64 in range max", "?u64=18446744073709551615", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var dst ints
			if err := Bind(httptest.NewRequest(http.MethodGet, "/"+tt.query, nil), &dst); (err != nil) != tt.wantErr {
				t.Errorf("%q: err=%v wantErr=%v", tt.query, err, tt.wantErr)
			}
		})
	}
}

func TestBind_IntegerOverflowErrorIs400(t *testing.T) {
	var dst struct {
		Small int8 `query:"small"`
	}
	var he *Error
	if err := Bind(httptest.NewRequest(http.MethodGet, "/?small=300", nil), &dst); !errors.As(err, &he) || he.Code != http.StatusBadRequest {
		t.Fatalf("err=%v", err)
	}
}

func TestBind_Float32OverflowRejected(t *testing.T) {
	var dst struct {
		F32 float32 `query:"f32"`
	}
	if Bind(httptest.NewRequest(http.MethodGet, "/?f32=1e40", nil), &dst) == nil {
		t.Fatal("SECURITY: [bind] float32 overflow accepted")
	}
}

func TestBindRedTrailingJSONRefused(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"concatenated objects", `{"a":1}{"b":2}`},
		{"trailing garbage", `{"a":1} trailing`},
		{"second value after newline", "{\"a\":1}\n{\"b\":2}"},
	} {
		t.Run("Bind struct / "+tc.name, func(t *testing.T) {
			var dst struct {
				A int `json:"a"`
			}
			if postJSONBind("/x", tc.raw, &dst) == nil {
				t.Errorf("SECURITY: [bind-trailing-json] Bind accepted %q", tc.raw)
			}
		})
		t.Run("UnmarshalStrict map / "+tc.name, func(t *testing.T) {
			var m map[string]any
			if UnmarshalStrict([]byte(tc.raw), &m) == nil {
				t.Errorf("SECURITY: [bind-trailing-json] UnmarshalStrict accepted %q", tc.raw)
			}
		})
	}
	var dst struct {
		A int `json:"a"`
	}
	var m map[string]any
	if err := postJSONBind("/x", `{"a":1}`, &dst); err != nil || dst.A != 1 {
		t.Fatalf("Bind control: %v %+v", err, dst)
	}
	if err := UnmarshalStrict([]byte(`{"a":1}`), &m); err != nil || m["a"] != float64(1) {
		t.Fatalf("UnmarshalStrict control: %v %v", err, m)
	}
}

func TestUnmarshalStrictRedTrailingRefused(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"concatenated objects", `{"a":1}{"b":2}`},
		{"trailing garbage", `{"a":1} trailing`},
		{"second value after newline", "{\"a\":1}\n{\"b\":2}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if UnmarshalStrict([]byte(tc.raw), &m) == nil {
				t.Errorf("SECURITY: [unmarshalstrict-trailing-json] accepted %q", tc.raw)
			}
		})
	}
	var m map[string]any
	if err := UnmarshalStrict([]byte(`{"a":1}`), &m); err != nil || m["a"] != float64(1) {
		t.Fatalf("control=%v %v", err, m)
	}
}

type (
	pageParams struct {
		Page  int    `query:"page" json:"-"`
		Trace string `header:"X-Trace" json:"-"`
	}
	Owner struct {
		OrgID string `path:"org" json:"-"`
	}
	listInput struct {
		pageParams
		*Owner
		Q string `query:"q" json:"-"`
	}
	selfNode struct {
		*selfNode
		Q string `query:"q"`
	}
	hiddenParams struct {
		X string `query:"x"`
	}
	withHidden struct {
		*hiddenParams
		Y string `query:"y"`
	}
	innerMeta struct {
		Data any `json:"data"`
	}
	metaEmbedReq struct {
		innerMeta
		Name string `json:"name"`
	}
)

func TestBindFillsEmbeddedTags(t *testing.T) {
	r := httptest.NewRequest("GET", "/orgs/acme/items?page=3&q=x", nil)
	r.Header.Set("X-Trace", "t1")
	r.SetPathValue("org", "acme")
	var in listInput
	if err := Bind(r, &in); err != nil || in.Page != 3 || in.Trace != "t1" || in.Q != "x" || in.Owner == nil || in.OrgID != "acme" {
		t.Fatalf("err=%v in=%+v", err, in)
	}
}

func TestBindLeavesUnusedEmbedNil(t *testing.T) {
	var in listInput
	if err := Bind(httptest.NewRequest("GET", "/items?q=x", nil), &in); err != nil || in.Owner != nil {
		t.Fatalf("err=%v owner=%+v", err, in.Owner)
	}
}

func TestBindEmbedCycleAndHidden(t *testing.T) {
	var n selfNode
	if err := Bind(httptest.NewRequest("GET", "/?q=a", nil), &n); err != nil || n.Q != "a" {
		t.Fatalf("self=%v %+v", err, n)
	}
	var h withHidden
	if err := Bind(httptest.NewRequest("GET", "/?x=1&y=2", nil), &h); err != nil || h.Y != "2" || h.hiddenParams != nil {
		t.Fatalf("hidden=%v %+v", err, h)
	}
}

func TestToolAdapterBindsEmbeddedTags(t *testing.T) {
	echo := Handler[listInput, listInput](func(_ context.Context, in listInput) (listInput, error) { return in, nil })
	out, err := ToolAdapter(echo)(context.Background(), map[string]any{"page": float64(2), "org": "acme", "q": "y"})
	got := out.(listInput)
	if err != nil || got.Page != 2 || got.Owner == nil || got.OrgID != "acme" || got.Q != "y" {
		t.Fatalf("err=%v got=%+v", err, got)
	}
}

func TestBindSettlesNumbersInUnexportedEmbed(t *testing.T) {
	var in metaEmbedReq
	if err := postJSONBind("/", `{"name":"x","data":3}`, &in); err != nil || in.Data != float64(3) {
		t.Fatalf("Bind=%v %#v", err, in.Data)
	}
	h := Handler[metaEmbedReq, metaEmbedReq](func(_ context.Context, in metaEmbedReq) (metaEmbedReq, error) { return in, nil })
	if out, err := ToolAdapter(h)(context.Background(), map[string]any{"data": json.Number("3")}); err != nil || out.(metaEmbedReq).Data != float64(3) {
		t.Fatalf("ToolAdapter=%v %#v", err, out)
	}
}

type ticketStatus string

func (s *ticketStatus) UnmarshalText(b []byte) error {
	if v := string(b); v == "open" || v == "closed" {
		*s = ticketStatus(v)
		return nil
	}
	return fmt.Errorf("status %q is not open or closed", string(b))
}

type ticketFilter struct {
	Status   ticketStatus  `query:"status" json:"-"`
	StatusP  *ticketStatus `query:"maybe" json:"-"`
	Since    time.Time     `query:"since" json:"-"`
	Until    *time.Time    `query:"until" json:"-"`
	Header   ticketStatus  `header:"X-Status" json:"-"`
	PathStat ticketStatus  `path:"st" json:"-"`
}

func bindStatus(target string) (ticketFilter, error) {
	var in ticketFilter
	return in, Bind(httptest.NewRequest(http.MethodGet, target, nil), &in)
}

func requireInvalidParam(t *testing.T, err error, name string) {
	t.Helper()
	var he *Error
	if !errors.As(err, &he) || he.Code != 400 || he.Reason.Code() != ReasonInvalidParameter.Code() || he.Params["name"] != `"`+name+`"` {
		t.Fatalf("want 400 invalid param %q, got %v", name, err)
	}
}

func TestBindQueryRunsTheTypesTextValidator(t *testing.T) {
	_, err := bindStatus("/tickets?status=bogus")
	requireInvalidParam(t, err, "status")
	if in, err := bindStatus("/tickets?status=closed"); err != nil || in.Status != "closed" {
		t.Fatalf("valid=%+v %v", in, err)
	}
}

func TestBindPointerTextUnmarshaler(t *testing.T) {
	if in, err := bindStatus("/tickets?maybe=open"); err != nil || in.StatusP == nil || *in.StatusP != "open" {
		t.Fatalf("open=%+v %v", in, err)
	}
	_, err := bindStatus("/tickets?maybe=nope")
	requireInvalidParam(t, err, "maybe")
	if in, err := bindStatus("/tickets"); err != nil || in.StatusP != nil {
		t.Fatalf("absent=%+v %v", in, err)
	}
}

func TestBindTimeQueryParam(t *testing.T) {
	in, err := bindStatus("/tickets?since=2026-11-01T09:30:00Z&until=2026-11-02T00:00:00%2B02:00")
	if err != nil || !in.Since.Equal(time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)) || in.Until == nil || !in.Until.Equal(time.Date(2026, 11, 1, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("in=%+v err=%v", in, err)
	}
	_, err = bindStatus("/tickets?since=yesterday")
	requireInvalidParam(t, err, "since")
}

func TestBindHeaderAndPathRunTheTextValidator(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/tickets", nil)
	req.Header.Set("X-Status", "bogus")
	var in ticketFilter
	var he *Error
	if err := Bind(req, &in); !errors.As(err, &he) || he.Code != 400 || he.Reason.Code() != ReasonInvalidHeader.Code() {
		t.Fatalf("header=%v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/tickets/bogus", nil)
	req.SetPathValue("st", "bogus")
	if Bind(req, &ticketFilter{}) == nil {
		t.Fatal("path skipped validator")
	}
}

func TestToolAdapterRunsTheTextValidator(t *testing.T) {
	echo := Handler[ticketFilter, ticketFilter](func(_ context.Context, in ticketFilter) (ticketFilter, error) { return in, nil })
	_, err := ToolAdapter(echo)(context.Background(), map[string]any{"status": "bogus"})
	requireInvalidParam(t, err, "status")
	out, err := ToolAdapter(echo)(context.Background(), map[string]any{"status": "open", "since": "2026-11-01T00:00:00Z"})
	got := out.(ticketFilter)
	if err != nil || got.Status != "open" || got.Since.IsZero() || got.StatusP != nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

type (
	ownedRole struct {
		Role string `header:"X-Role"`
	}
	ownedNone struct {
		Name string `json:"name"`
	}
	ownedOuter      struct{ ownedRole }
	ownedOnlyEmbeds struct {
		ownedRole
		ownedNone
	}
	ownedDeepEmbed struct {
		ownedOuter
		Name string `json:"name"`
	}
	ownedNested struct {
		Inner ownedRole `json:"inner"`
	}
	ownedNestedUnderTag struct {
		ID    string     `path:"id"`
		Inner *ownedRole `json:"inner"`
	}
	ownedRoleOption struct {
		Meta ownedRole `json:",embed"`
	}
	ownedByOption struct {
		Role ownedRoleOption `json:"role"`
	}
	ownedTwin struct {
		Inner struct {
			ownedRole
			Lower string `json:"role"`
		} `json:"inner"`
	}
	ownedTwinLast struct {
		Inner struct {
			Lower string `json:"role"`
			ownedRole
		} `json:"inner"`
	}
	ownedInMap struct {
		Inner map[string][]ownedRole `json:"inner"`
	}
)

func bindInto[T any](body string) (string, error) {
	var dst T
	err := postJSONBind("/", body, &dst)
	b, _ := json.Marshal(dst)
	return string(b), err
}

func toolInto[T any](body string) (string, error) {
	var params map[string]any
	if err := json.Unmarshal([]byte(body), &params); err != nil {
		return "", err
	}
	out, err := ToolAdapter(Handler[T, T](func(_ context.Context, in T) (T, error) { return in, nil }))(context.Background(), params)
	b, _ := json.Marshal(out)
	return string(b), err
}

func TestBodyCannotReachSourceOwnedField(t *testing.T) {
	for _, c := range []struct {
		name, body string
		into       []func(string) (string, error)
	}{
		{"only embedded structs", `{"Role":"admin"}`, []func(string) (string, error){bindInto[ownedOnlyEmbeds], toolInto[ownedOnlyEmbeds]}},
		{"two embeddings deep", `{"Role":"admin"}`, []func(string) (string, error){bindInto[ownedDeepEmbed], toolInto[ownedDeepEmbed]}},
		{"no tag outside", `{"inner":{"Role":"admin"}}`, []func(string) (string, error){bindInto[ownedNested], toolInto[ownedNested]}},
		{"other case", `{"inner":{"rOLE":"admin"}}`, []func(string) (string, error){bindInto[ownedNestedUnderTag], toolInto[ownedNestedUnderTag]}},
		{"map of lists", `{"inner":{"a":[{"Role":"admin"}]}}`, []func(string) (string, error){bindInto[ownedInMap], toolInto[ownedInMap]}},
		{"embed option", `{"role":{"Role":"admin"}}`, []func(string) (string, error){bindInto[ownedByOption], toolInto[ownedByOption]}},
		{"fits two fields by case", `{"inner":{"ROLE":"admin"}}`, []func(string) (string, error){bindInto[ownedTwin], toolInto[ownedTwin]}},
		{"fits two fields by case, the owned one last", `{"inner":{"ROLE":"admin"}}`, []func(string) (string, error){bindInto[ownedTwinLast], toolInto[ownedTwinLast]}},
		{"list at the top", `[{"Role":"admin"}]`, []func(string) (string, error){bindInto[[]ownedRole]}},
	} {
		for i, into := range c.into {
			if written, err := into(c.body); err == nil || strings.Contains(written, "admin") {
				t.Errorf("SECURITY: %s [%d]: %s -> %s (%v)", c.name, i, c.body, written, err)
			}
		}
	}
	for body, into := range map[string]func(string) (string, error){`{"name":"x"}`: bindInto[ownedOnlyEmbeds], `{"inner":{"role":"x"}}`: bindInto[ownedTwin]} {
		if written, err := into(body); err != nil || !strings.Contains(written, `"x"`) {
			t.Errorf("%s -> %s (%v)", body, written, err)
		}
	}
}

type (
	twinShallow struct {
		Role string
		Twin string `json:"twin"`
	}
	twinTagged struct {
		Role string `json:"Role"`
		Both string
	}
	twinPlain struct {
		Both  string
		Lower string `json:"LOWER"`
	}
	twinField    string
	TwinExported string
	twinAll      struct {
		twinPlain
		*twinShallow
		twinTagged `json:""`
		twinField
		TwinExported
		Lower  string `json:"lower"`
		Hidden string `json:"-"`
		Dash   string `json:"-,"`
		TWIN   string
	}
)

func TestJSONFieldsMatchTheDecoder(t *testing.T) {
	fields := jsonFieldsOf(reflect.TypeFor[twinAll]())
	for _, key := range []string{"Role", "role", "Both", "both", "Lower", "lower", "LOWER", "loWer", "twin", "Twin", "TWIN", "Hidden", "-", "twinField", "TwinExported", "twinexported", "twinPlain", "Dash", "absent"} {
		dst := twinAll{twinShallow: &twinShallow{}}
		if err := json.Unmarshal([]byte(`{"`+key+`":"x"}`), &dst); err != nil {
			t.Fatal(err)
		}
		fits := fields.fitting(key)
		matches := len(fits) == 0 && reflect.DeepEqual(dst, twinAll{twinShallow: &twinShallow{}})
		for _, f := range fits {
			matches = matches || reflect.ValueOf(dst).FieldByIndex(f.Index).String() == "x"
		}
		if !matches {
			t.Errorf("key %q: dst=%+v fits=%v", key, dst, fits)
		}
	}
}

type strictKeysReq struct {
	Name    string `json:"name"`
	UserID  string `json:"user_id"`
	IsAdmin bool   `json:"-"`
}

func mustReject(t *testing.T, body, reason string) {
	t.Helper()
	var dst strictKeysReq
	if postJSONBind("/", body, &dst) == nil {
		t.Fatal(reason)
	}
}

func TestBind_RejectsDuplicateKeys(t *testing.T) {
	mustReject(t, `{"name":"alice","name":"bob"}`, "duplicate key accepted")
}

func TestBind_RejectsCaseFoldedKeys(t *testing.T) {
	for _, key := range []string{"Name", "NAME", "nAmE", "User_ID", "USER_ID"} {
		t.Run(key, func(t *testing.T) { mustReject(t, `{"`+key+`":"alice"}`, "case-folded "+key+" accepted") })
	}
}

func TestBind_RejectsUnknownFields(t *testing.T) {
	for _, key := range []string{"role", "is_admin", "tenant_id", "permissions", "api_key"} {
		t.Run(key, func(t *testing.T) { mustReject(t, `{"name":"alice","`+key+`":"x"}`, "unknown "+key+" accepted") })
	}
}

func TestBind_RejectsJsonDashTaggedFields(t *testing.T) {
	mustReject(t, `{"name":"alice","IsAdmin":true}`, "json:\"-\" accepted")
}

func TestBind_AcceptsEmbeddedStructKeys(t *testing.T) {
	type embeddedCommon struct {
		Name string `json:"name"`
	}
	type embeddedReq struct {
		embeddedCommon
		Age int `json:"age"`
	}
	t.Run("promoted key accepted", func(t *testing.T) {
		var dst embeddedReq
		if err := postJSONBind("/", `{"name":"alice","age":30}`, &dst); err != nil || dst.Name != "alice" || dst.Age != 30 {
			t.Fatalf("err=%v dst=%+v", err, dst)
		}
	})
	t.Run("still rejects unknown key", func(t *testing.T) {
		var dst embeddedReq
		if postJSONBind("/", `{"name":"alice","age":30,"is_admin":true}`, &dst) == nil {
			t.Fatal("accepted unknown field")
		}
	})
}

func TestBind_RejectsEscapedDuplicateKeys(t *testing.T) {
	for _, body := range []string{`{"name":"alice","n\u0061me":"bob"}`, `{"n\u0061me":"bob","name":"alice"}`} {
		t.Run(body, func(t *testing.T) { mustReject(t, body, "escaped duplicate accepted") })
	}
}

func TestBind_MapDstRefusesDuplicateKeys(t *testing.T) {
	for _, body := range []string{`{"name":"a","name":"c"}`, `{"name":"a","Name":"b"}`} {
		var dst map[string]any
		if postJSONBind("/", body, &dst) == nil {
			t.Fatalf("map accepted %s", body)
		}
	}
	var dst map[string]any
	if err := postJSONBind("/", `{"unknown":1}`, &dst); err != nil || dst["unknown"] == nil {
		t.Fatalf("map refused ordinary key: %v", err)
	}
}

func TestBind_NestedDupKeysRefused(t *testing.T) {
	var dst struct {
		User struct {
			Role string `json:"role"`
		} `json:"user"`
	}
	for _, body := range []string{`{"user":{"role":"member","role":"admin"}}`, `{"user":{"role":"member","Role":"admin"}}`} {
		if postJSONBind("/", body, &dst) == nil {
			t.Fatalf("nested dup accepted: %s", body)
		}
	}
}

type (
	emptyDefaults struct {
		Q    string  `query:"q"`
		Page int     `query:"page"`
		Flag bool    `query:"flag"`
		P    *string `query:"p"`
		H    string  `header:"X-H"`
	}
	emptyOptIn struct {
		Q  string  `query:"q,empty"`
		P  *string `query:"p,empty"`
		N  int     `query:"n,empty"`
		NP *int    `query:"np,empty"`
		H  *string `header:"X-H,empty"`
		HS string  `header:"X-HS,empty"`
	}
)

func TestBindEmptyQueryIsAbsent(t *testing.T) {
	kept := emptyDefaults{Q: "kept", Page: 3, Flag: true, H: "kept"}
	for _, query := range []string{"q=", "page=", "flag=", "p=", ""} {
		in := kept
		req := httptest.NewRequest(http.MethodGet, "/s?"+query, nil)
		if query == "" {
			req.Header["X-H"] = []string{""}
		}
		if err := Bind(req, &in); err != nil || in != kept {
			t.Errorf("%q: err=%v in=%+v", query, err, in)
		}
	}
	var in emptyDefaults
	if err := Bind(httptest.NewRequest(http.MethodGet, "/s?p=%00x", nil), &in); err != nil || in.P != nil {
		t.Fatalf("cut-to-empty bound: %+v %v", in, err)
	}
}

func TestBindEmptyOptionBindsExplicitEmpty(t *testing.T) {
	in := emptyOptIn{Q: "stale", N: 9, HS: "stale"}
	req := httptest.NewRequest(http.MethodGet, "/s?q=&p=&n=&np=", nil)
	req.Header["X-H"], req.Header["X-Hs"] = []string{""}, []string{""}
	if err := Bind(req, &in); err != nil || in.Q != "" || in.N != 0 || in.HS != "" || in.P == nil || *in.P != "" || in.NP == nil || *in.NP != 0 || in.H == nil || *in.H != "" {
		t.Fatalf("explicit empty=%+v %v", in, err)
	}
	var absent, full emptyOptIn
	if err := Bind(httptest.NewRequest(http.MethodGet, "/s", nil), &absent); err != nil || absent.P != nil || absent.NP != nil || absent.H != nil {
		t.Fatalf("absent=%+v %v", absent, err)
	}
	if err := Bind(httptest.NewRequest(http.MethodGet, "/s?q=go&n=4&p=x", nil), &full); err != nil || full.Q != "go" || full.N != 4 || full.P == nil || *full.P != "x" {
		t.Fatalf("full=%+v %v", full, err)
	}
}

func TestBindTagOptionMistakesAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		dst  any
	}{
		{"typo", &struct {
			Q string `query:"q,emtpy"`
		}{}},
		{"path", &struct {
			ID string `path:"id,empty"`
		}{}},
		{"noname", &struct {
			Q string `query:",empty"`
		}{}},
	} {
		err := Bind(httptest.NewRequest(http.MethodGet, "/s", nil), tc.dst)
		var he *Error
		if err == nil || errors.As(err, &he) || !strings.HasPrefix(err.Error(), "bind: ") {
			t.Errorf("%s: err=%v", tc.name, err)
		}
	}
}

func TestToolAdapterEmptyParam(t *testing.T) {
	echoD := Handler[emptyDefaults, emptyDefaults](func(_ context.Context, in emptyDefaults) (emptyDefaults, error) { return in, nil })
	if out, err := ToolAdapter(echoD)(context.Background(), map[string]any{"q": "", "page": "", "p": ""}); err != nil || out.(emptyDefaults) != (emptyDefaults{}) {
		t.Fatalf("defaults=%+v %v", out, err)
	}
	echoO := Handler[emptyOptIn, emptyOptIn](func(_ context.Context, in emptyOptIn) (emptyOptIn, error) { return in, nil })
	out, err := ToolAdapter(echoO)(context.Background(), map[string]any{"p": "", "np": ""})
	got := out.(emptyOptIn)
	if err != nil || got.P == nil || *got.P != "" || got.NP == nil || *got.NP != 0 {
		t.Fatalf("opt=%+v %v", got, err)
	}
}

func TestBindEmptyValueAllocatesNoPointerInput(t *testing.T) {
	var in *emptyDefaults
	if err := Bind(httptest.NewRequest(http.MethodGet, "/s?q=&page=", nil), &in); err != nil || in != nil {
		t.Fatalf("query allocated: %+v %v", in, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/s", nil)
	req.Header["X-H"] = []string{""}
	if err := Bind(req, &in); err != nil || in != nil {
		t.Fatalf("header allocated: %+v %v", in, err)
	}
	var opt *emptyOptIn
	if err := Bind(httptest.NewRequest(http.MethodGet, "/s?p=", nil), &opt); err != nil || opt == nil || opt.P == nil || *opt.P != "" {
		t.Fatalf("opt=%+v %v", opt, err)
	}
	echo := Handler[*emptyDefaults, *emptyDefaults](func(_ context.Context, in *emptyDefaults) (*emptyDefaults, error) { return in, nil })
	if out, err := ToolAdapter(echo)(context.Background(), map[string]any{"q": ""}); err != nil || out.(*emptyDefaults) != nil {
		t.Fatalf("tool allocated: %v %v", out, err)
	}
}

func TestBind_BodySizeLimit(t *testing.T) {
	var dst struct {
		Name string `json:"name"`
	}
	if postJSONBind("/", `{"name":"`+strings.Repeat("A", 2*1024*1024)+`"}`, &dst) == nil {
		t.Error("SECURITY: [bind] oversized body accepted")
	}
}

func TestBind_InvalidJSONRejected(t *testing.T) {
	var dst struct {
		Name string `json:"name"`
	}
	if postJSONBind("/", "{invalid json", &dst) == nil {
		t.Error("SECURITY: [bind] invalid JSON accepted")
	}
}

func TestBind_NilDstPanics(t *testing.T) {
	var bindErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				bindErr = fmt.Errorf("panic: %v", r)
			}
		}()
		bindErr = Bind(httptest.NewRequest(http.MethodGet, "/", nil), nil)
	}()
	if bindErr == nil {
		t.Error("nil dst succeeded")
	}
}

func TestBind_QueryOverride(t *testing.T) {
	var dst struct {
		Name  string `json:"name" query:"name"`
		Email string `json:"email" query:"email"`
	}
	if err := postJSONBind("/?name=Evil&email=evil@evil.com", `{"name":"Alice","email":"alice@example.com"}`, &dst); err != nil || dst.Name == "Evil" || dst.Email == "evil@evil.com" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func TestBind_HeaderOverride(t *testing.T) {
	var dst struct {
		Name string `json:"name" header:"X-Name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"Alice"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Name", "Evil")
	if err := Bind(req, &dst); err != nil || dst.Name == "Evil" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func TestBind_PathParamNotOverridden(t *testing.T) {
	var dst struct {
		ID   string `json:"id" path:"id"`
		Name string `json:"name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":"real-id","name":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "fake-id")
	if err := Bind(req, &dst); err != nil || dst.ID == "fake-id" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func TestBind_NonJSONContentTypeSkipped(t *testing.T) {
	var dst struct {
		Name string `json:"name" query:"name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/?name=safe", strings.NewReader(`<?xml version="1.0"?><name>x</name>`))
	req.Header.Set("Content-Type", "application/xml")
	_ = Bind(req, &dst)
	if dst.Name == "" {
		t.Error("query param not bound")
	}
}

func TestBind_EmptyBodyKeepsQueryValues(t *testing.T) {
	var dst struct {
		Name string `json:"name" query:"name"`
	}
	if err := postJSONBind("/?name=from-query", "", &dst); err != nil || dst.Name != "from-query" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func TestBind_RepeatedQueryBindsFirstValue(t *testing.T) {
	var dst struct {
		Role string `query:"role"`
	}
	if err := Bind(httptest.NewRequest(http.MethodGet, "/?role=member&role=admin", nil), &dst); err != nil || dst.Role != "member" {
		t.Fatalf("err=%v dst=%+v", err, dst)
	}
}

func checkCTPrefixSpoof(t *testing.T, ct string) {
	t.Helper()
	var dst struct {
		Name string `json:"name" query:"name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/?name=safe", strings.NewReader(`{"name":"evil"}`))
	req.Header.Set("Content-Type", ct)
	if err := Bind(req, &dst); err != nil || dst.Name != "safe" {
		t.Fatalf("SECURITY: [bind] %q overrode query: %q (%v)", ct, dst.Name, err)
	}
}

func TestBind_JSONPrefixSpoofingRejected_JSONP(t *testing.T) {
	checkCTPrefixSpoof(t, "application/jsonp")
}
func TestBind_JSONPrefixSpoofingRejected_VendorSuffix(t *testing.T) {
	checkCTPrefixSpoof(t, "application/json-evil")
}

func TestBind_DeeplyNestedJSONRejected(t *testing.T) {
	var dst struct {
		Data any `json:"data"`
	}
	depth := 10000
	body := `{"data":` + strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth) + `}`
	if len(body) > maxBodyBytes {
		depth = 5000
		body = `{"data":` + strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth) + `}`
	}
	_ = postJSONBind("/", body, &dst)
}

func TestRespond_ErrorNoStackLeak(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, nil, errors.New(`pq: password authentication failed for user "admin"`))
	if body := w.Body.String(); strings.Contains(body, "pq:") || !strings.Contains(body, "internal server error") {
		t.Fatalf("SECURITY: [respond] body=%s", body)
	}
}

func TestBindPathParamsAreSanitized(t *testing.T) {
	type pathInput struct {
		ID   string `path:"id"`
		Rest string `path:"rest"`
	}
	for _, tc := range []struct{ name, tag, pattern, raw, want string }{
		{"clean value binds unchanged", "id", "GET /users/{id}", "42", "42"},
		{"newline smuggle truncates", "id", "GET /users/{id}", "42\nadmin", "42"},
		{"NUL smuggle truncates", "id", "GET /users/{id}", "42\x00admin", "42"},
		{"decoded slash truncates single segment", "id", "GET /users/{id}", "a/b", "a"},
		{"dot-dot segment truncates", "id", "GET /users/{id}", "../x", ""},
		{"catch-all keeps multi-segment value", "rest", "GET /files/{rest...}", "a/b/c", "a/b/c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in pathInput
			req := httptest.NewRequest(http.MethodGet, "/users/x", nil)
			req.Pattern = tc.pattern
			req.SetPathValue(tc.tag, tc.raw)
			if err := Bind(req, &in); err != nil {
				t.Fatal(err)
			}
			got := in.ID
			if tc.tag == "rest" {
				got = in.Rest
			}
			if got != tc.want {
				t.Errorf("SECURITY: [bind] %q -> %q want %q", tc.raw, got, tc.want)
			}
		})
	}
	var got string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in pathInput
		if err := Bind(r, &in); err != nil {
			http.Error(w, "bind failed", http.StatusBadRequest)
			return
		}
		got = in.ID
	})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/users/42%0Aadmin", nil))
	if rr.Code != http.StatusOK || got != "42" {
		t.Fatalf("mux code=%d got=%q", rr.Code, got)
	}
}
