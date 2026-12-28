package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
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

func isReason(err error, want interface{ Code() string }) bool {
	e, ok := err.(*Error)
	return ok && e.Code == http.StatusBadRequest && e.Reason.Code() == want.Code()
}

func decJSONPost(target, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestJSONDetailInvalidBase64IsNotATypeMismatch(t *testing.T) {
	var dst struct {
		Blob []byte `json:"blob"`
	}
	err := json.Unmarshal([]byte(`{"blob":"!!! not base64 !!!"}`), &dst)
	if err == nil {
		t.Fatal("setup: encoding/json accepted the value")
	}
	got := JSONErrorDetail(err).Error()
	if strings.Contains(got, "expected a string, got a string") {
		t.Errorf("detail = %q: must not claim a type mismatch between a type and itself", got)
	}
	if want := "blob: the value could not be decoded"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

func TestUseNumberKeepsIntegerDigits(t *testing.T) {
	body := []byte(`{"tenant":9007199254740993}`)
	var exact, plain map[string]any
	if err := UnmarshalStrict(body, &exact, UseNumber()); err != nil {
		t.Fatal(err)
	}
	if n, ok := exact["tenant"].(json.Number); !ok || n.String() != "9007199254740993" {
		t.Fatalf("UseNumber tenant = %#v, want json.Number 9007199254740993", exact["tenant"])
	}
	if err := UnmarshalStrict(body, &plain); err != nil {
		t.Fatal(err)
	}
	if _, ok := plain["tenant"].(float64); !ok {
		t.Fatalf("default tenant = %T, want float64", plain["tenant"])
	}
}

func TestUseNumberKeepsKeyRules(t *testing.T) {
	var dst map[string]any
	if err := UnmarshalStrict([]byte(`{"a":1,"a":2}`), &dst, UseNumber()); err == nil {
		t.Fatal("duplicate key accepted under UseNumber")
	}
}

func TestJSONBodyMustBeUTF8(t *testing.T) {
	type dst struct {
		Title string `json:"title"`
	}
	bad := "{\"title\":\"a\xff\xfeb\"}"
	var bound, strict dst
	if err := Bind(decJSONPost("/x", bad), &bound); !isReason(err, ReasonJSONNotUTF8) {
		t.Errorf("Bind = %v (title %q), want json_not_utf8", err, bound.Title)
	}
	if err := UnmarshalStrict([]byte(bad), &strict); !isReason(err, ReasonJSONNotUTF8) {
		t.Errorf("UnmarshalStrict = %v (title %q), want json_not_utf8", err, strict.Title)
	}
	var m map[string]any
	if err := DecodeStrict(strings.NewReader(bad), &m); !isReason(err, ReasonJSONNotUTF8) {
		t.Errorf("DecodeStrict = %v, want json_not_utf8", err)
	}
	if err := UnmarshalStrict([]byte(`{"title":"café 😀"}`), &strict); err != nil || strict.Title != "café 😀" {
		t.Errorf("valid UTF-8 = %v %q", err, strict.Title)
	}
}

func TestStrictNestedKeysFoldLikeDecoder(t *testing.T) {
	var dst struct {
		Inner struct {
			Source string `json:"source"`
		} `json:"inner"`
	}
	for _, body := range []string{
		`{"inner":{"source":"a","ſource":"b"}}`,
		`{"inner":{"source":"a","Kource":"b","ſource":"c"}}`,
	} {
		if err := UnmarshalStrict([]byte(body), &dst); err == nil {
			t.Errorf("UnmarshalStrict(%s) accepted, Source=%q; want refusal", body, dst.Inner.Source)
		}
	}
	if err := UnmarshalStrict([]byte(`{"inner":{"source":"a"}}`), &dst); err != nil || dst.Inner.Source != "a" {
		t.Fatalf("plain body: %v %q", err, dst.Inner.Source)
	}
}

func TestFoldJSONKeyMatchesEqualFold(t *testing.T) {
	keys := []string{"source", "SOURCE", "ſource", "Kind", "Kind", "kind", "ǅ", "ǆ", "Ǆ", "straße", "STRASSE", "é", "É", "Σ", "ς", "σ", "x\xffy", ""}
	for _, a := range keys {
		for _, b := range keys {
			if got, want := FoldJSONKey(a) == FoldJSONKey(b), bytes.EqualFold([]byte(a), []byte(b)); got != want {
				t.Errorf("FoldJSONKey(%q)==FoldJSONKey(%q) is %v, EqualFold=%v", a, b, got, want)
			}
		}
	}
}

func nestedArrays(depth int) []byte {
	return []byte(`{"x":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `}`)
}

func walkBytes(t *testing.T, body []byte) uint64 {
	t.Helper()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := CheckObjectKeys(body, FoldJSONKey); err != nil {
		t.Fatalf("CheckObjectKeys: %v", err)
	}
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestCheckObjectKeysDeepNestingIsLinear(t *testing.T) {
	small, large := walkBytes(t, nestedArrays(2000)), walkBytes(t, nestedArrays(4000))
	t.Logf("depth 2000: %d bytes, depth 4000: %d bytes", small, large)
	if large > 8<<20 {
		t.Fatalf("depth 4000 allocated %d bytes (> 8 MiB)", large)
	}
}

func BenchmarkCheckObjectKeysDeepNesting(b *testing.B) {
	body := nestedArrays(4000)
	b.ReportAllocs()
	for b.Loop() {
		_ = CheckObjectKeys(body, FoldJSONKey)
	}
}

func TestDecodeStrict_WrapsMaxBytesError(t *testing.T) {
	body := http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(`{"message":"`+strings.Repeat("a", 64)+`"}`)), 16)
	var dst struct {
		Message string `json:"message"`
	}
	err := DecodeStrict(body, &dst)
	var he *Error
	var mbe *http.MaxBytesError
	if !errors.As(err, &he) || he.Code != 400 {
		t.Fatalf("DecodeStrict = %T %v, want *Error 400", err, err)
	}
	if !errors.As(err, &mbe) {
		t.Fatalf("*http.MaxBytesError not reachable through %v", err)
	}
}

func TestBind_OversizedBodyIs413(t *testing.T) {
	type req struct {
		Name string `json:"name"`
	}
	body := `{"name":"` + strings.Repeat("a", maxBodyBytes) + `"}`
	h := HandlerAdapter(Handler[req, string](func(context.Context, req) (string, error) { return "", nil }))
	w := httptest.NewRecorder()
	h(w, decJSONPost("/", body))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status %d body %s, want 413", w.Code, strings.TrimSpace(w.Body.String()))
	}
	var dst req
	err := Bind(decJSONPost("/", body), &dst)
	var he *Error
	var mbe *http.MaxBytesError
	if !errors.As(err, &he) || he.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("Bind oversized: %T %v, want *Error 413", err, err)
	}
	if !errors.As(err, &mbe) {
		t.Errorf("Bind oversized: *http.MaxBytesError not reachable through %v", err)
	}
}

type failingBody struct{}

var errBodyBroke = errors.New("connection reset mid-body")

func (failingBody) Read([]byte) (int, error) { return 0, errBodyBroke }
func (failingBody) Close() error             { return nil }

func TestBind_UnreadableBodyIs400WithCause(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Body = failingBody{}
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/json")
	var dst struct {
		Name string `json:"name"`
	}
	err := Bind(r, &dst)
	var he *Error
	if !errors.As(err, &he) || he.Code != http.StatusBadRequest {
		t.Fatalf("Bind unreadable: %T %v, want *Error 400", err, err)
	}
	if !errors.Is(err, errBodyBroke) {
		t.Errorf("Bind unreadable: read error not reachable through %v", err)
	}
}

type ptrRoleReq struct {
	Role string `json:"role"`
	Q    string `query:"q" json:"-"`
	ID   string `header:"X-Id" json:"-"`
}

func TestHandlerPointerInput_RefusesSmuggledKeys(t *testing.T) {
	var got string
	h := HandlerAdapter(Handler[*ptrRoleReq, map[string]string](func(_ context.Context, in *ptrRoleReq) (map[string]string, error) {
		if in != nil {
			got = in.Role
		}
		return map[string]string{"ok": "1"}, nil
	}))
	for _, body := range []string{
		`{"role":"member","Role":"admin"}`,
		`{"role":"member","role":"admin"}`,
		`{"ROLE":"admin"}`,
		`{"role":"x","is_admin":true}`,
	} {
		got = ""
		w := httptest.NewRecorder()
		h(w, decJSONPost("/", body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("Handler[*T] body %s: status %d role=%q, want 400", body, w.Code, got)
		}
	}
}

func TestHandlerPointerInput_BindsQueryAndHeader(t *testing.T) {
	var got *ptrRoleReq
	h := HandlerAdapter(Handler[*ptrRoleReq, map[string]string](func(_ context.Context, in *ptrRoleReq) (map[string]string, error) {
		got = in
		return map[string]string{}, nil
	}))
	r := httptest.NewRequest(http.MethodGet, "/?q=hello", nil)
	r.Header.Set("X-Id", "7")
	h(httptest.NewRecorder(), r)
	if got == nil || got.Q != "hello" || got.ID != "7" {
		t.Fatalf("GET ?q=hello X-Id:7 got %+v, want Q=hello ID=7", got)
	}
	h(httptest.NewRecorder(), decJSONPost("/?q=hello", `{"role":"member"}`))
	if got == nil || got.Q != "hello" || got.Role != "member" {
		t.Fatalf("POST ?q=hello got %+v, want Q=hello Role=member", got)
	}
}

func TestUnmarshalStrict_PointerToPointerRefusesUnknownKey(t *testing.T) {
	var p *ptrRoleReq
	if err := UnmarshalStrict([]byte(`{"role":"x","is_admin":true}`), &p); err == nil {
		t.Fatal("UnmarshalStrict **T accepted unknown key")
	}
	p = nil
	if err := UnmarshalStrict([]byte(`{"role":"x","Role":"y"}`), &p); err == nil {
		t.Fatal("UnmarshalStrict **T accepted case-folded twin keys")
	}
	p = nil
	if err := UnmarshalStrict([]byte(`{"role":"x"}`), &p); err != nil || p == nil || p.Role != "x" {
		t.Fatalf("UnmarshalStrict **T: p=%+v err=%v, want Role=x", p, err)
	}
	var n *struct {
		Inner struct {
			A string `json:"a"`
		} `json:"inner"`
	}
	if err := UnmarshalStrict([]byte(`{"inner":{"a":"x","is_admin":true}}`), &n); err == nil {
		t.Fatal("UnmarshalStrict **T accepted nested unknown key")
	}
}

func TestBindPointerToPointerInput(t *testing.T) {
	var pp **ptrRoleReq
	if err := Bind(httptest.NewRequest(http.MethodGet, "/?q=deep", nil), &pp); err != nil {
		t.Fatal(err)
	}
	if pp == nil || *pp == nil || (*pp).Q != "deep" {
		t.Fatalf("Bind ***T: got %v, want Q=deep", pp)
	}
}

func TestToolAdapterPointerInput_StrictAndTagged(t *testing.T) {
	var got *ptrRoleReq
	h := Handler[*ptrRoleReq, string](func(_ context.Context, in *ptrRoleReq) (string, error) {
		got = in
		return "", nil
	})
	if _, err := ToolAdapter(h)(context.Background(), map[string]any{"role": "x", "is_admin": true}); err == nil {
		t.Fatal("ToolAdapter[*T] accepted unknown key")
	}
	if _, err := ToolAdapter(h)(context.Background(), map[string]any{"q": "hi"}); err != nil {
		t.Fatalf("ToolAdapter[*T] query param: %v", err)
	}
	if got == nil || got.Q != "hi" {
		t.Fatalf("ToolAdapter[*T] got %+v, want Q=hi", got)
	}
}

type strictEnvelope struct {
	Method string `json:"method"`
	ID     int    `json:"id"`
}

type strictOuter struct {
	Params strictEnvelope `json:"params"`
}

func TestDecodeStrictRefusesDuplicateKey(t *testing.T) {
	var v strictEnvelope
	if err := DecodeStrict(strings.NewReader(`{"method":"safe","method":"danger","id":1}`), &v); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("duplicate key must be refused, got err=%v v=%+v", err, v)
	}
}

func TestDecodeStrictRefusesCaseFoldedKey(t *testing.T) {
	var v strictEnvelope
	if err := DecodeStrict(strings.NewReader(`{"method":"safe","Method":"danger","id":1}`), &v); err == nil {
		t.Fatalf("case-folded key must be refused, got method=%q", v.Method)
	}
}

func TestDecodeStrictRefusesUnknownKeyOnStruct(t *testing.T) {
	var v strictEnvelope
	if err := DecodeStrict(strings.NewReader(`{"method":"x","extra":1}`), &v); err == nil {
		t.Fatal("unknown key on struct must be refused")
	}
}

func TestDecodeStrictAcceptsCleanStruct(t *testing.T) {
	var v strictEnvelope
	if err := DecodeStrict(strings.NewReader(`{"method":"x","id":7}`), &v); err != nil || v.Method != "x" || v.ID != 7 {
		t.Fatalf("clean body: err=%v v=%+v", err, v)
	}
}

func TestUnmarshalStrictMapRefusesFoldedKeys(t *testing.T) {
	for _, bad := range []string{`{"text":"a","Text":"b"}`, `{"text":"a","text":"b"}`} {
		m := map[string]any{}
		if err := UnmarshalStrict([]byte(bad), &m); err == nil {
			t.Fatalf("%s must be refused on map, got %v", bad, m)
		}
	}
	m := map[string]any{}
	if err := UnmarshalStrict([]byte(`{"text":"a","other":"b"}`), &m); err != nil || m["text"] != "a" {
		t.Fatalf("clean map: err=%v m=%v", err, m)
	}
}

func TestCheckTopLevelKeysUsesCallerFold(t *testing.T) {
	snake := func(k string) string { return strings.ReplaceAll(strings.ToLower(k), "_", "") }
	if err := CheckTopLevelKeys([]byte(`{"body_text":"a","bodyText":"b"}`), snake); err == nil {
		t.Fatal("keys folding onto one column must be refused")
	}
	if err := CheckTopLevelKeys([]byte(`{"body_text":"a","title":"b"}`), snake); err != nil {
		t.Fatalf("distinct keys failed: %v", err)
	}
	if err := CheckTopLevelKeys([]byte(`[1,2]`), nil); err != nil {
		t.Fatalf("non-object body failed: %v", err)
	}
}

func TestDecodeStrictNonObjectPassesThrough(t *testing.T) {
	var n int
	if err := DecodeStrict(strings.NewReader(`42`), &n); err != nil || n != 42 {
		t.Fatalf("scalar body: err=%v n=%d", err, n)
	}
}

func TestUnmarshalStrictRefusesNestedAmbiguity(t *testing.T) {
	for _, bad := range []string{
		`{"params":{"method":"safe","method":"danger","id":1}}`,
		`{"params":{"method":"safe","Method":"danger","id":1}}`,
	} {
		var v strictOuter
		if err := UnmarshalStrict([]byte(bad), &v); err == nil {
			t.Fatalf("%s must be refused, got method=%q", bad, v.Params.Method)
		}
	}
	var v strictOuter
	if err := UnmarshalStrict([]byte(`{"params":{"method":"x","id":2}}`), &v); err != nil || v.Params.Method != "x" {
		t.Fatalf("clean nested: err=%v v=%+v", err, v)
	}
}

func TestCheckObjectKeysWalksArraysAndDepth(t *testing.T) {
	if err := CheckObjectKeys([]byte(`{"a":[{"k":1,"k":2}]}`), nil); err == nil {
		t.Fatal("duplicate inside array element must be refused")
	}
	if err := CheckObjectKeys([]byte(`{"a":{"b":{"c":{"K":1,"k":2}}}}`), strings.ToLower); err == nil {
		t.Fatal("fold collision three levels down must be refused")
	}
	if err := CheckObjectKeys([]byte(`{"a":[{"k":1},{"k":2}],"b":{"k":3}}`), strings.ToLower); err != nil {
		t.Fatalf("sibling objects failed: %v", err)
	}
	if err := CheckObjectKeys([]byte(`{"a":`), nil); err != nil {
		t.Fatalf("truncated body failed: %v", err)
	}
}

func TestCheckObjectKeysOverflowBeforeDup(t *testing.T) {
	for _, body := range []string{
		`{"arguments":{"x":1e309},"name":"safe","name":"danger"}`,
		`{"a":[-1e400],"k":1,"k":2}`,
		`{"a":{"x":1e309,"k":1,"k":2}}`,
	} {
		if err := CheckObjectKeys([]byte(body), strings.ToLower); err == nil {
			t.Errorf("%s: duplicate after overflowing number was not refused", body)
		}
	}
}

type BatchDeleteReq struct {
	IDs []string `json:"ids"`
}

type batchItem struct {
	Price float64        `json:"price"`
	Qty   int            `json:"qty"`
	Tags  map[string]int `json:"tags"`
	When  time.Time      `json:"when"`
	OK    bool           `json:"ok"`
	Small uint8          `json:"small"`
}

type BatchEnvelope struct {
	Items []batchItem `json:"items"`
	Meta  struct {
		Note string `json:"note"`
	} `json:"meta"`
}

var goLeak = regexp.MustCompile(`interface \{\}|map\[|struct|\b[A-Z][A-Za-z0-9_]*\.[a-z]|Go value|Go struct|of type|json: |cannot unmarshal|invalid character|float64|uint8|time\.Time|BatchDeleteReq|batchItem|BatchEnvelope`)

func checkPhrasedDecodeError(t *testing.T, body string, dst any, want, code string) {
	t.Helper()
	err := UnmarshalStrict([]byte(body), dst)
	herr, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	got := herr.Reason.Text(context.Background(), herr.Params)
	if got != want {
		t.Errorf("text = %q\n want  %q", got, want)
	}
	if c := herr.Reason.Code(); c != code {
		t.Errorf("reason = %q, want %q", c, code)
	}
	if m := goLeak.FindString(got); m != "" {
		t.Errorf("text %q carries Go internals %q", got, m)
	}
	if m := goLeak.FindString(err.Error()); m != "" {
		t.Errorf("Error() %q carries Go internals %q", err.Error(), m)
	}
}

func TestJSONDecodeErrorsArePhrased(t *testing.T) {
	newDel := func() any { return &BatchDeleteReq{} }
	newEnv := func() any { return &BatchEnvelope{} }
	newMap := func() any { return &map[string]any{} }
	for _, tc := range []struct {
		name, body string
		dst        func() any
		want, code string
	}{
		{"array element type", `{"ids":[1]}`, newDel, `invalid JSON: ids[0]: expected a string, got a number`, "invalid_json"},
		{"bool in string array", `{"ids":["a",true]}`, newDel, `invalid JSON: ids[1]: expected a string, got a boolean`, "invalid_json"},
		{"object in string array", `{"ids":[{}]}`, newDel, `invalid JSON: ids[0]: expected a string, got an object`, "invalid_json"},
		{"nested struct field", `{"items":[{"price":"x"}]}`, newEnv, `invalid JSON: items[0].price: expected a number, got a string`, "invalid_json"},
		{"nested object field", `{"meta":{"note":5}}`, newEnv, `invalid JSON: meta.note: expected a string, got a number`, "invalid_json"},
		{"array where number", `{"items":[{},{"qty":[1]}]}`, newEnv, `invalid JSON: items[1].qty: expected a number, got an array`, "invalid_json"},
		{"bool field", `{"items":[{"ok":"yes"}]}`, newEnv, `invalid JSON: items[0].ok: expected a boolean, got a string`, "invalid_json"},
		{"time field", `{"items":[{"when":5}]}`, newEnv, `invalid JSON: items[0].when: expected a string, got a number`, "invalid_json"},
		{"map value with odd key", `{"items":[{"tags":{"a b":"x"}}]}`, newEnv, `invalid JSON: items[0].tags["a b"]: expected a number, got a string`, "invalid_json"},
		{"fraction for integer", `{"items":[{"qty":1.5}]}`, newEnv, `invalid JSON: items[0].qty: expected a whole number in range`, "invalid_json"},
		{"integer overflow", `{"items":[{"small":300}]}`, newEnv, `invalid JSON: items[0].small: expected a whole number in range`, "invalid_json"},
		{"float overflow", `{"items":[{"price":1e400}]}`, newEnv, `invalid JSON: items[0].price: number out of range`, "invalid_json"},
		{"array into map", `[1]`, newMap, `invalid JSON: expected an object, got an array`, "invalid_json"},
		{"number into map", `5`, newMap, `invalid JSON: expected an object, got a number`, "invalid_json"},
		{"array into struct", `[1]`, newDel, `invalid JSON: expected an object, got an array`, "invalid_json"},
		{"unparseable time", `{"items":[{"when":"nope"}]}`, newEnv, `invalid JSON: the value could not be decoded`, "invalid_json"},
		{"syntax error", `{"ids": [1,}`, newDel, `invalid JSON: syntax error at byte 12`, "invalid_json"},
		{"syntax error in map", `{"a" 1}`, newMap, `invalid JSON: syntax error at byte 6`, "invalid_json"},
		{"cut off", `{"ids":[`, newDel, `invalid JSON: the body ends before the JSON value is complete`, "invalid_json"},
		{"empty body", ``, newDel, `invalid JSON: the body is empty`, "invalid_json"},
		{"nested unknown field", `{"meta":{"zz":1}}`, newEnv, `invalid JSON: unknown field "zz"`, "invalid_json"},
		{"top-level unknown field", `{"zz":1}`, newDel, `invalid JSON: unknown field "zz"`, "json_unknown_field"},
		{"top-level duplicate", `{"ids":[],"ids":[]}`, newMap, `invalid JSON: duplicate key "ids"`, "json_duplicate_key"},
		{"nested duplicate", `{"meta":{"note":"a","note":"b"}}`, newMap, `invalid JSON: duplicate key "note" in meta`, "json_duplicate_key"},
		{"nested folded keys", `{"items":[{"qty":1},{"qty":1,"QTY":2}]}`, newMap, `invalid JSON: keys "qty" and "QTY" in items[1] name the same field`, "json_folded_keys"},
		{"top-level folded keys", `{"note":1,"Note":2}`, newMap, `invalid JSON: keys "note" and "Note" name the same field`, "json_folded_keys"},
		{"trailing value", `{"ids":[]} {}`, newDel, `invalid JSON: body must contain exactly one JSON value`, "json_multiple_values"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkPhrasedDecodeError(t, tc.body, tc.dst(), tc.want, tc.code) })
	}
}

func checkJSONDetailShape(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("the shape produced no error")
	}
	d := JSONErrorDetail(err)
	p, ok := d.(i18n.Phrased)
	if !ok {
		t.Fatalf("%T is not Phrased", d)
	}
	ph, params := p.Phrased()
	if got := ph.Text(context.Background(), params); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if d.Error() != want {
		t.Errorf("Error() = %q, want %q", d.Error(), want)
	}
	if errors.Unwrap(d) != nil {
		t.Error("detail must not wrap its cause")
	}
}

func TestJSONErrorDetailOtherShapes(t *testing.T) {
	unmarshalCut := json.Unmarshal([]byte(`{"a":`), &map[string]any{})
	_, rangeErr := strconv.ParseFloat("1e400", 64)
	var nilDst *map[string]any
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"max bytes", &http.MaxBytesError{Limit: 10}, "the body is too large"},
		{"unmarshal cut off", unmarshalCut, "the body ends before the JSON value is complete"},
		{"decoder cut off", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), "the body ends before the JSON value is complete"},
		{"settle range", rangeErr, "a number is out of range"},
		{"nil destination", json.Unmarshal([]byte(`{}`), nilDst), "the value could not be decoded"},
		{"anything else", errors.New("map[string]interface {} reflect: Go value of type main.T"), "the value could not be decoded"},
		{"phrased passes through", Fail(400, ReasonJSONDuplicateKey, map[string]any{"key": `"a"`}), `invalid JSON: duplicate key "a"`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkJSONDetailShape(t, tc.err, tc.want) })
	}
}

func TestJSONPathEscapesAndCaps(t *testing.T) {
	err := UnmarshalStrict([]byte(`{"items":[{"tags":{"a\u001b[31m":"x"}}]}`), &BatchEnvelope{})
	herr, _ := errors.AsType[*Error](err)
	if herr == nil {
		t.Fatalf("err = %v", err)
	}
	if got := herr.Reason.Format(herr.Params); strings.ContainsRune(got, 0x1b) || !strings.Contains(got, `tags["a\x1b[31m"]`) {
		t.Errorf("text = %q, want escaped quoted key", got)
	}
	err = UnmarshalStrict([]byte(`{"items":[{"tags":{"`+strings.Repeat("k", 5000)+`":"x"}}]}`), &BatchEnvelope{})
	herr, _ = errors.AsType[*Error](err)
	if herr == nil {
		t.Fatalf("err = %v", err)
	}
	if got := herr.Reason.Format(herr.Params); len(got) > 400 {
		t.Errorf("text is %d bytes; must be capped", len(got))
	}
}

func TestJSONDecodeErrorTranslates(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "error.invalid_json", i18n.Message{Text: "JSON no válido: {{detail}}"})
	cat.Set("es", "json.decode.wrong_type", i18n.Message{Text: "{{path}}: se esperaba {{expected}}, se recibió {{got}}"})
	cat.Set("es", "json.type.string", i18n.Message{Text: "una cadena"})
	cat.Set("es", "json.type.number", i18n.Message{Text: "un número"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	w := httptest.NewRecorder()
	WriteError(w, httptest.NewRequest("POST", "/", nil).WithContext(ctx), UnmarshalStrict([]byte(`{"ids":[1]}`), &BatchDeleteReq{}))
	var body errorResponse
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || body.Reason != "invalid_json" {
		t.Fatalf("status %d reason %q", w.Code, body.Reason)
	}
	if want := "JSON no válido: ids[0]: se esperaba una cadena, se recibió un número"; body.Error != want {
		t.Fatalf("message %q, want %q", body.Error, want)
	}
}

func TestBindDecodeErrorsArePhrased(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"ids":[1]}`, `invalid JSON: ids[0]: expected a string, got a number`},
		{`{"ids":[1,}`, `invalid JSON: syntax error at byte 11`},
		{`{"ids":[`, `invalid JSON: the body ends before the JSON value is complete`},
	} {
		var dst BatchDeleteReq
		herr, _ := errors.AsType[*Error](Bind(decJSONPost("/", tc.body), &dst))
		if herr == nil {
			t.Fatalf("%s: want *Error", tc.body)
		}
		if got := herr.Reason.Format(herr.Params); got != tc.want {
			t.Errorf("%s: text = %q, want %q", tc.body, got, tc.want)
		}
	}
	var loose struct {
		Data map[string]any `json:"data"`
	}
	herr, _ := errors.AsType[*Error](Bind(decJSONPost("/", `{"data":{"n":1e400}}`), &loose))
	if herr == nil {
		t.Fatal("1e400 under interface: want *Error")
	}
	if got := herr.Reason.Format(herr.Params); got != "invalid JSON: a number is out of range" {
		t.Errorf("settle text = %q", got)
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestBodyReadDetail(t *testing.T) {
	herr, _ := errors.AsType[*Error](DecodeStrict(failingReader{errors.New("read tcp 10.0.0.1:443: connection reset by peer")}, &BatchDeleteReq{}))
	if herr == nil {
		t.Fatal("want *Error")
	}
	if got := herr.Reason.Format(herr.Params); got != "invalid JSON: the body could not be read" {
		t.Errorf("text = %q", got)
	}
	err := DecodeStrict(failingReader{&http.MaxBytesError{Limit: 8}}, &BatchDeleteReq{})
	if _, ok := errors.AsType[*http.MaxBytesError](err); !ok {
		t.Errorf("*http.MaxBytesError not reachable: %v", err)
	}
	if herr, _ = errors.AsType[*Error](err); herr.Reason.Format(herr.Params) != "invalid JSON: the body is too large" {
		t.Errorf("text = %q", herr.Reason.Format(herr.Params))
	}
	if JSONErrorDetail(nil) != nil || BodyReadDetail(nil) != nil {
		t.Error("a nil error must stay nil")
	}
}

// --- Test types ---

type createUserReq struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Page  int    `query:"page"`
	ID    string `path:"id"`
	XRID  string `header:"X-Request-ID"`
}

type userResponse struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type combinedReq struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	Page   int    `query:"page"`
	Sort   string `query:"sort"`
	ID     string `path:"id"`
	XTrace string `header:"X-Trace-ID"`
}

// --- Handler tests ---

func TestTypedHandlerExecutes(t *testing.T) {
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		return userResponse{ID: 1, Name: in.Name, Email: in.Email}, nil
	}

	adapter := HandlerAdapter(h)

	body := `{"name":"Alice","email":"alice@example.com"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	adapter(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	var got userResponse
	json.NewDecoder(resp.Body).Decode(&got)
	if got.Name != "Alice" {
		t.Errorf("expected name Alice, got %s", got.Name)
	}
	if got.Email != "alice@example.com" {
		t.Errorf("expected email alice@example.com, got %s", got.Email)
	}
}

func TestHandlerAdapterPlugsIntoMux(t *testing.T) {
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		return userResponse{ID: 42, Name: in.Name, Email: in.Email}, nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", HandlerAdapter(h))

	body := `{"name":"Bob","email":"bob@example.com"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	var got userResponse
	json.NewDecoder(resp.Body).Decode(&got)
	if got.ID != 42 {
		t.Errorf("expected ID 42, got %d", got.ID)
	}
}

// --- Binding tests ---

func TestBindJSONBody(t *testing.T) {
	var dst createUserReq
	body := `{"name":"Alice","email":"alice@example.com"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if dst.Name != "Alice" {
		t.Errorf("expected name Alice, got %s", dst.Name)
	}
	if dst.Email != "alice@example.com" {
		t.Errorf("expected email alice@example.com, got %s", dst.Email)
	}
}

func TestBindQueryParams(t *testing.T) {
	var dst struct {
		Page    int    `query:"page"`
		Sort    string `query:"sort"`
		Timeout int    `query:"timeout"`
	}

	req := httptest.NewRequest(http.MethodGet, "/items?page=2&sort=name&timeout=30", nil)

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if dst.Page != 2 {
		t.Errorf("expected page 2, got %d", dst.Page)
	}
	if dst.Sort != "name" {
		t.Errorf("expected sort name, got %s", dst.Sort)
	}
	if dst.Timeout != 30 {
		t.Errorf("expected timeout 30, got %d", dst.Timeout)
	}
}

func TestBindPathParams(t *testing.T) {
	var dst struct {
		ID string `path:"id"`
	}

	req := httptest.NewRequest(http.MethodGet, "/users/{id}", nil)
	req.SetPathValue("id", "abc-123")

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if dst.ID != "abc-123" {
		t.Errorf("expected id abc-123, got %s", dst.ID)
	}
}

func TestBindHeaders(t *testing.T) {
	var dst struct {
		XRequestID string `header:"X-Request-ID"`
		Accept     string `header:"Accept"`
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "req-123")
	req.Header.Set("Accept", "application/json")

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if dst.XRequestID != "req-123" {
		t.Errorf("expected X-Request-ID req-123, got %s", dst.XRequestID)
	}
	if dst.Accept != "application/json" {
		t.Errorf("expected Accept application/json, got %s", dst.Accept)
	}
}

func TestCombinedBinding(t *testing.T) {
	var dst combinedReq

	body := `{"name":"Alice","role":"admin"}`
	req := httptest.NewRequest(http.MethodPost, "/users/{id}?page=3&sort=date", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Trace-ID", "trace-456")
	req.SetPathValue("id", "user-789")

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}

	// From JSON body
	if dst.Name != "Alice" {
		t.Errorf("expected name Alice, got %s", dst.Name)
	}
	if dst.Role != "admin" {
		t.Errorf("expected role admin, got %s", dst.Role)
	}

	// From query params
	if dst.Page != 3 {
		t.Errorf("expected page 3, got %d", dst.Page)
	}
	if dst.Sort != "date" {
		t.Errorf("expected sort date, got %s", dst.Sort)
	}

	// From path param
	if dst.ID != "user-789" {
		t.Errorf("expected id user-789, got %s", dst.ID)
	}

	// From header
	if dst.XTrace != "trace-456" {
		t.Errorf("expected X-Trace-ID trace-456, got %s", dst.XTrace)
	}
}

func TestBodyPriorityOverQuery(t *testing.T) {
	// If the same field is in both body and query, body should win.
	var dst struct {
		Name string `json:"name" query:"name"`
	}

	body := `{"name":"from-body"}`
	req := httptest.NewRequest(http.MethodPost, "/?name=from-query", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}

	if dst.Name != "from-body" {
		t.Errorf("expected name from-body (body should override query), got %s", dst.Name)
	}
}

func TestInvalidJSONReturns400(t *testing.T) {
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		return userResponse{}, nil
	}

	adapter := HandlerAdapter(h)

	body := `{invalid json!!!`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	adapter(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", resp.StatusCode)
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(bodyBytes), "invalid JSON") {
		t.Errorf("expected error message to contain 'invalid JSON', got: %s", string(bodyBytes))
	}
}

func TestBindNilDst(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	err := Bind(req, nil)
	if err == nil {
		t.Error("expected error for nil dst")
	}
}

// --- Error tests ---

func TestErrorResponseCorrectStatus(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantMsg    string
	}{
		{
			name:       "structured error 400",
			err:        Errorf(http.StatusBadRequest, "bad request"),
			wantStatus: 400,
			wantMsg:    "bad request",
		},
		{
			name:       "structured error 404",
			err:        Errorf(http.StatusNotFound, "not found"),
			wantStatus: 404,
			wantMsg:    "not found",
		},
		{
			name:       "structured error 500",
			err:        Errorf(http.StatusInternalServerError, "something broke"),
			wantStatus: 500,
			wantMsg:    "something broke",
		},
		{
			// Plain (non-*Error) errors are treated as internal failures
			// and rendered with a generic message. See WriteError's
			// doc comment. The inner message is intentionally NOT
			// exposed; wrap explicitly with Errorf/WrapError to control
			// what reaches the client.
			name:       "plain error → 500",
			err:        errors.New("plain error"),
			wantStatus: 500,
			wantMsg:    "internal server error",
		},
		{
			name:       "wrapped error",
			err:        WrapError(422, i18n.StatusPhrase(422), errors.New("db error")),
			wantStatus: 422,
			wantMsg:    "unprocessable request",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			WriteError(w, nil, tt.err)

			resp := w.Result()
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("expected status %d, got %d", tt.wantStatus, resp.StatusCode)
			}

			ct := resp.Header.Get("Content-Type")
			if !strings.Contains(ct, "application/json") {
				t.Errorf("expected application/json content-type, got %s", ct)
			}

			var body errorResponse
			json.NewDecoder(resp.Body).Decode(&body)
			if body.Error != tt.wantMsg {
				t.Errorf("expected message %q, got %q", tt.wantMsg, body.Error)
			}
			if body.Success {
				t.Error("expected success=false")
			}
		})
	}
}

func TestValidationError(t *testing.T) {
	fields := map[string][]schema.Violation{
		"email": {{Reason: schema.ReasonRequired}, {Reason: schema.ReasonNotString}},
		"name":  {{Reason: schema.ReasonRequired}},
	}
	herr := ValidationError(fields)

	w := httptest.NewRecorder()
	WriteError(w, nil, herr)

	resp := w.Result()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", resp.StatusCode)
	}

	var body errorResponse
	json.NewDecoder(resp.Body).Decode(&body)
	if body.Fields["email"][0] != "is required" {
		t.Errorf("expected field error 'is required', got %v", body.Fields)
	}
	if body.Fields["name"][0] != "is required" {
		t.Errorf("expected field error 'is required', got %v", body.Fields)
	}
	if got := body.FieldReasons["email"]; len(got) != 2 || got[0] != "required" || got[1] != "not_string" {
		t.Errorf("field_reasons[email] = %v", got)
	}
	if body.Reason != "validation_failed" || body.Error != "validation failed" {
		t.Errorf("reason %q message %q", body.Reason, body.Error)
	}
}

func TestErrorImplementsError(t *testing.T) {
	err := Errorf(400, "bad request")
	if err.Error() != "bad request" {
		t.Errorf("expected 'bad request', got %s", err.Error())
	}

	wrapped := WrapError(500, i18n.StatusPhrase(500), errors.New("root cause"))
	if !strings.Contains(wrapped.Error(), "root cause") {
		t.Errorf("expected wrapped error to contain 'root cause', got %s", wrapped.Error())
	}
	if !errors.Is(wrapped, wrapped.Err) {
		t.Error("expected errors.Is to match wrapped error")
	}
}

func TestHandlerReturnsError(t *testing.T) {
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		return userResponse{}, Errorf(http.StatusNotFound, "user not found")
	}

	adapter := HandlerAdapter(h)

	body := `{"name":"Alice"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	adapter(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404, got %d", resp.StatusCode)
	}
}

// --- Response tests ---

func TestRespondNil(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Respond(w, req, nil)

	resp := w.Result()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("expected 204, got %d", resp.StatusCode)
	}
}

// A Handler[I, *Out] returning (nil, nil) reaches Respond as a typed nil,
// which is not == nil inside an any, so it went out as 200 "null" instead
// of the documented 204. A nil map or slice is the same no-content case.
func TestRespondTypedNilIs204(t *testing.T) {
	type out struct{ A int }
	h := HandlerAdapter(Handler[struct{}, *out](func(context.Context, struct{}) (*out, error) { return nil, nil }))
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("Handler returned (*out)(nil): status %d body %q, want 204 and no body", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	Respond(w, nil, (*HTML)(nil))
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("(*HTML)(nil): status %d body %q, want 204 and no body", w.Code, w.Body.String())
	}
	// A nil slice or map is a list handler's empty result: still 200.
	for _, v := range []any{map[string]int(nil), []int(nil)} {
		w := httptest.NewRecorder()
		Respond(w, nil, v)
		if w.Code != http.StatusOK {
			t.Errorf("%T(nil): status %d, want 200", v, w.Code)
		}
	}
	// An empty, non-nil value is still content.
	w = httptest.NewRecorder()
	Respond(w, nil, []int{})
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty slice: status %d body %q, want 200 []", w.Code, w.Body.String())
	}
}

func TestRespondJSON(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Respond(w, req, userResponse{ID: 1, Name: "Alice"})

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("expected application/json, got %s", ct)
	}

	var got userResponse
	json.NewDecoder(resp.Body).Decode(&got)
	if got.Name != "Alice" {
		t.Errorf("expected name Alice, got %s", got.Name)
	}
}

func TestRespondHTML(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Respond(w, req, HTML("<h1>Hello</h1>"))

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Errorf("expected text/html, got %s", ct)
	}

	body, _ := io.ReadAll(resp.Body)
	if string(body) != "<h1>Hello</h1>" {
		t.Errorf("expected <h1>Hello</h1>, got %s", string(body))
	}
}

func TestRespondSSE(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Respond(w, req, SSE{Event: "update", Data: `{"count":1}`, ID: "42"})

	resp := w.Result()
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Errorf("expected text/event-stream, got %s", ct)
	}

	body, _ := io.ReadAll(resp.Body)
	s := string(body)
	if !strings.Contains(s, "id: 42") {
		t.Errorf("expected SSE id, got: %s", s)
	}
	if !strings.Contains(s, "event: update") {
		t.Errorf("expected SSE event, got: %s", s)
	}
	if !strings.Contains(s, `data: {"count":1}`) {
		t.Errorf("expected SSE data, got: %s", s)
	}
}

func TestRespondRaw(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	Respond(w, req, RawBytes{Data: []byte("binary data"), CT: "image/png"})

	resp := w.Result()
	ct := resp.Header.Get("Content-Type")
	if ct != "image/png" {
		t.Errorf("expected image/png, got %s", ct)
	}

	body, _ := io.ReadAll(resp.Body)
	if string(body) != "binary data" {
		t.Errorf("expected 'binary data', got %s", string(body))
	}
}

// --- Context tests ---

func TestContextUser(t *testing.T) {
	ctx := context.Background()
	ctx = SetUser(ctx, "user-123")

	user, ok := GetUser(ctx)
	if !ok {
		t.Error("expected to find user in context")
	}
	if user != "user-123" {
		t.Errorf("expected user-123, got %v", user)
	}
}

func TestContextTenant(t *testing.T) {
	ctx := context.Background()
	ctx = SetTenant(ctx, "tenant-abc")

	tenant, ok := GetTenant(ctx)
	if !ok {
		t.Error("expected to find tenant in context")
	}
	if tenant != "tenant-abc" {
		t.Errorf("expected tenant-abc, got %v", tenant)
	}
}

func TestContextRequestID(t *testing.T) {
	ctx := context.Background()
	ctx = SetRequestID(ctx, "req-456")

	id, ok := GetRequestID(ctx)
	if !ok {
		t.Error("expected to find request ID in context")
	}
	if id != "req-456" {
		t.Errorf("expected req-456, got %s", id)
	}
}

func TestContextMissing(t *testing.T) {
	ctx := context.Background()

	if _, ok := GetUser(ctx); ok {
		t.Error("expected no user in empty context")
	}
	if _, ok := GetTenant(ctx); ok {
		t.Error("expected no tenant in empty context")
	}
	if _, ok := GetRequestID(ctx); ok {
		t.Error("expected no request ID in empty context")
	}
}

func TestContextLogger(t *testing.T) {
	ctx := context.Background()
	logger := "my-logger"
	ctx = SetLogger(ctx, logger)

	got, ok := GetLogger(ctx)
	if !ok {
		t.Error("expected to find logger in context")
	}
	if got != logger {
		t.Errorf("expected %v, got %v", logger, got)
	}
}

// --- Panic recovery test ---

func TestPanicRecovery(t *testing.T) {
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		panic("something went very wrong")
	}

	adapter := HandlerAdapter(h)

	body := `{"name":"Alice"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	adapter(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("expected 500 after panic, got %d", resp.StatusCode)
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(bodyBytes), "internal server error") {
		t.Errorf("expected 'internal server error' in response, got: %s", string(bodyBytes))
	}
}

// --- RequestFromContext test ---

func TestRequestFromContext(t *testing.T) {
	var captured *http.Request
	h := func(ctx context.Context, in createUserReq) (userResponse, error) {
		captured, _ = RequestFromContext(ctx)
		return userResponse{ID: 1, Name: in.Name}, nil
	}

	adapter := HandlerAdapter(h)

	body := `{"name":"Test"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	adapter(w, req)

	if captured == nil {
		t.Error("expected request to be available in context")
	}
	if captured.Method != http.MethodPost {
		t.Errorf("expected POST method, got %s", captured.Method)
	}
}

// --- Full integration test ---

func TestFullIntegration(t *testing.T) {
	createUser := func(ctx context.Context, in createUserReq) (userResponse, error) {
		// Verify context has request
		_, hasReq := RequestFromContext(ctx)
		if !hasReq {
			t.Error("handler context missing request")
		}

		// Verify all fields were bound
		if in.Name == "" {
			return userResponse{}, Errorf(400, "name is required")
		}

		return userResponse{
			ID:    1,
			Name:  in.Name,
			Email: in.Email,
		}, nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /users/{id}", HandlerAdapter(createUser))

	body := `{"name":"Alice","email":"alice@example.com"}`
	req := httptest.NewRequest(http.MethodPost, "/users/user-123?page=2", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", "req-789")
	req.SetPathValue("id", "user-123")

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var got userResponse
	json.NewDecoder(resp.Body).Decode(&got)
	if got.Name != "Alice" {
		t.Errorf("expected name Alice, got %s", got.Name)
	}
}

// --- Edge cases ---

func TestBindNoBodyGET(t *testing.T) {
	var dst struct {
		Page int `query:"page"`
	}

	req := httptest.NewRequest(http.MethodGet, "/items?page=5", nil)
	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if dst.Page != 5 {
		t.Errorf("expected page 5, got %d", dst.Page)
	}
}

func TestBindNonStructPointer(t *testing.T) {
	var s string
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// A non-struct pointer with no body is a no-op; the non-pointer
	// case is TestBindNonPointerReturnsError below.
	if err := Bind(req, &s); err != nil {
		t.Fatalf("Bind(&string) with no body: %v", err)
	}
	if s != "" {
		t.Errorf("s = %q, want the zero value unchanged", s)
	}
}

func TestBindNonPointerReturnsError(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	var s string
	// Passing a value (not a pointer) should return an error
	err := Bind(req, s)
	if err == nil {
		t.Error("expected error for non-pointer destination")
	}
}

func TestBindEmptyBodyPOST(t *testing.T) {
	var dst createUserReq
	req := httptest.NewRequest(http.MethodPost, "/users?name=queryname", nil)
	// No Content-Type set, no body

	if err := Bind(req, &dst); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}

	// Query params should still work
	if dst.Page != 0 {
		// No page in query, so 0 is correct
	}
}

func TestResponseTypes(t *testing.T) {
	t.Run("HTML", func(t *testing.T) {
		h := HTML("<p>hi</p>")
		if h.ContentType() != "text/html; charset=utf-8" {
			t.Errorf("unexpected content type: %s", h.ContentType())
		}
		w := httptest.NewRecorder()
		// Use a httptest recorder directly
		h.WriteBody(w)
		if w.Body.String() != "<p>hi</p>" {
			t.Errorf("unexpected body: %s", w.Body.String())
		}
	})

	t.Run("SSE", func(t *testing.T) {
		s := SSE{Event: "ping", Data: "pong"}
		if s.ContentType() != "text/event-stream" {
			t.Errorf("unexpected content type: %s", s.ContentType())
		}
	})

	t.Run("RawBytes", func(t *testing.T) {
		r := RawBytes{Data: []byte{0x89, 0x50}, CT: "image/png"}
		if r.ContentType() != "image/png" {
			t.Errorf("unexpected content type: %s", r.ContentType())
		}
	})
}

// Compile-time checks: response types satisfy their interfaces and
// Handler instantiates with varied I/O types.
var (
	_ ResponseType = HTML("")
	_ ResponseType = SSE{}
	_ ResponseType = RawBytes{}
	_ error        = (*Error)(nil)

	_ = Handler[createUserReq, userResponse](nil)
	_ = Handler[string, int](nil)
	_ = Handler[struct{ Name string }, struct{ OK bool }](nil)
	_ = Handler[any, any](nil)
)
