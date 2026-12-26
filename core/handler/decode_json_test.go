package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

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
