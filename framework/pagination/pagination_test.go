package pagination

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func wantPaginationReason(t *testing.T, err error, reason i18n.Phrase) {
	t.Helper()
	var ie *i18n.Error
	if !errors.As(err, &ie) || ie.Reason != reason {
		t.Fatalf("error %v, want %s", err, reason.Key())
	}
}

func decodeMultiCursorField(t *testing.T, name, value string) multiCursorField {
	t.Helper()
	raw, err := json.Marshal(multiCursorToken{Fields: []multiCursorField{{Name: name, Value: value}}})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	fields, err := DecodeMultiCursor(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatalf("DecodeMultiCursor: %v", err)
	}
	return fields[0]
}

func TestParsePagination_OffsetDoesNotOverflowNegative(t *testing.T) {
	t.Parallel()
	maxInt := int(^uint(0) >> 1)
	if _, _, offset := ParsePagination(httptest.NewRequest("GET", fmt.Sprintf("/?page=%d&limit=%d", maxInt, MaxPageSize), nil)); offset < 0 {
		t.Fatalf("SECURITY: [pagination] offset overflowed negative")
	}
}

func TestParsePagination_OffsetCorrectForAnyLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ page, limit, want int }{{1, 1, 0}, {3, 1, 2}, {3, 2, 4}, {3, 100, 200}} {
		if _, _, offset := ParsePagination(httptest.NewRequest("GET", fmt.Sprintf("/?page=%d&limit=%d", c.page, c.limit), nil)); offset != c.want {
			t.Fatalf("page=%d limit=%d -> offset=%d, want %d", c.page, c.limit, offset, c.want)
		}
	}
}

func TestParsePaginationClampsLimit(t *testing.T) {
	for raw, want := range map[string]int{"limit=1000": MaxPageSize, "limit=0": DefaultPageSize, "limit=x": DefaultPageSize, "": DefaultPageSize} {
		if _, limit, _ := ParsePagination(httptest.NewRequest("GET", "/?"+raw, nil)); limit != want {
			t.Errorf("?%s: limit %d, want %d", raw, limit, want)
		}
		if _, limit, _ := ParseCursorPagination(httptest.NewRequest("GET", "/?"+raw, nil)); limit != want {
			t.Errorf("cursor ?%s: limit %d, want %d", raw, limit, want)
		}
	}
}

func TestParsePaginationCursorOverridesPage(t *testing.T) {
	for _, tc := range []struct {
		query, cursor string
		offset        int
	}{{"", "", 20}, {"&cursor=", "", 0}, {"&cursor=next", "next", 0}} {
		req := httptest.NewRequest("GET", "/?page=3&limit=10"+tc.query, nil)
		cursor, limit, offset := ParsePagination(req)
		if cursor != tc.cursor || limit != 10 || offset != tc.offset {
			t.Errorf("%s gave (%q, %d, %d), want (%q, 10, %d)", req.URL, cursor, limit, offset, tc.cursor, tc.offset)
		}
	}
}

func TestParseCursorPagination_InvalidDirectionDefaultsForward(t *testing.T) {
	t.Parallel()
	if _, _, direction := ParseCursorPagination(httptest.NewRequest("GET", "/?direction=sideways", nil)); direction != "forward" {
		t.Fatalf("SECURITY: invalid direction %q accepted", direction)
	}
}

func TestParseCursorPagination_StripsControlBytesFromDirection(t *testing.T) {
	t.Parallel()
	if _, _, direction := ParseCursorPagination(httptest.NewRequest("GET", "/?direction=forward%0d%0aX-Attack:1", nil)); direction != "forward" {
		t.Fatalf("SECURITY: direction retained control bytes %q", direction)
	}
}

func TestOffsetForPage(t *testing.T) {
	for _, c := range []struct {
		name              string
		page, limit, want int
	}{
		{"page1", 1, 20, 0}, {"page2", 2, 20, 20}, {"page3-limit1", 3, 1, 2},
		{"limit1-huge-exact", math.MaxInt, 1, math.MaxInt - 1},
		{"maxint-limit2", math.MaxInt, 2, 0}, {"wrap-positive", math.MaxInt/2 + 3, 4, 0},
		{"just-over-boundary", math.MaxInt/100 + 2, 100, 0},
		{"at-boundary-exact", math.MaxInt / 100, 100, (math.MaxInt/100 - 1) * 100},
		{"negative-page", -5, 20, 0}, {"limit0-page2", 2, 0, 0}, {"negative-limit", 2, -3, 0},
	} {
		if got := OffsetForPage(c.page, c.limit); got != c.want {
			t.Errorf("%s: OffsetForPage(%d, %d) = %d, want %d", c.name, c.page, c.limit, got, c.want)
		}
	}
}

func TestOffsetPageRoundsTotalPagesUp(t *testing.T) {
	if got := NewOffsetPage(nil, 1, 10, 21).TotalPages; got != 3 {
		t.Fatalf("got %d, want 3", got)
	}
	if got := NewOffsetPage(nil, 1, 0, 21).TotalPages; got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestOffsetPageKeepsIntegerPrecision(t *testing.T) {
	for _, total := range []int{math.MaxInt, math.MaxInt - 1} {
		if got := NewOffsetPage(nil, 1, 1, total).TotalPages; got != total {
			t.Fatalf("total %d gave %d pages", total, got)
		}
	}
}

func TestDecodeCursor_StripsNewlinesFromFieldName(t *testing.T) {
	t.Parallel()
	if field, _, err := DecodeCursor(EncodeCursor("id\nrole", "42")); err != nil || field != "idrole" {
		t.Fatalf("field=%q err=%v", field, err)
	}
}

func TestDecodeCursor_StripsNULFromFieldName(t *testing.T) {
	t.Parallel()
	if field, _, err := DecodeCursor(EncodeCursor("id\x00role", "42")); err != nil || field != "idrole" {
		t.Fatalf("field=%q err=%v", field, err)
	}
}

func TestDecodeMultiCursor_StripsNewlinesFromFieldNames(t *testing.T) {
	t.Parallel()
	if field := decodeMultiCursorField(t, "id\nrole", "42"); field.Name != "idrole" {
		t.Fatalf("field.Name=%q", field.Name)
	}
}

func TestDecodeMultiCursor_StripsNULFromFieldNames(t *testing.T) {
	t.Parallel()
	if field := decodeMultiCursorField(t, "id\x00role", "42"); field.Name != "idrole" {
		t.Fatalf("field.Name=%q", field.Name)
	}
}

func TestDecodeCursor_ValueIsBoundDataNotSanitized(t *testing.T) {
	t.Parallel()
	if _, value, err := DecodeCursor(EncodeCursor("id", "42\nadmin")); err != nil || value != "42\nadmin" {
		t.Fatalf("value=%q err=%v", value, err)
	}
}

func TestDecodeMultiCursor_ValueIsBoundDataNotSanitized(t *testing.T) {
	t.Parallel()
	if field := decodeMultiCursorField(t, "id", "42\nadmin"); field.Value != "42\nadmin" {
		t.Fatalf("value=%q", field.Value)
	}
}

func TestDecodeMultiCursorCapsFieldCount(t *testing.T) {
	t.Parallel()
	const flood = 5_000
	tok := multiCursorToken{Fields: make([]multiCursorField, flood)}
	for i := range flood {
		tok.Fields[i] = multiCursorField{Name: "f" + strconv.Itoa(i), Value: "v"}
	}
	b, err := json.Marshal(tok)
	if err != nil {
		t.Fatal(err)
	}
	cursor := base64.StdEncoding.EncodeToString(b)
	if _, err := DecodeMultiCursor(cursor); err == nil {
		t.Errorf("SECURITY: DecodeMultiCursor accepted %d fields", flood)
	}
	if _, _, err := DecodeCursor(cursor); err == nil {
		t.Errorf("SECURITY: DecodeCursor accepted %d-byte cursor", len(cursor))
	}
	if _, err := DecodeMultiCursor(EncodeMultiCursor([]string{"id"}, map[string]any{"id": 42})); err != nil {
		t.Errorf("legitimate composite cursor refused: %v", err)
	}
	if _, _, err := DecodeCursor(EncodeCursor("id", 42)); err != nil {
		t.Errorf("legitimate single-field cursor refused: %v", err)
	}
}

func TestDecodersRefuseOversizeCursorFirst(t *testing.T) {
	huge := strings.Repeat("A", maxCursorEncodedSize+4)
	_, _, err := DecodeCursor(huge)
	wantPaginationReason(t, err, reasonCursorTooLong)
	_, err = DecodeMultiCursor(huge)
	wantPaginationReason(t, err, reasonCursorTooLong)
}

func TestMultiCursorFieldCapUnderSizeCap(t *testing.T) {
	fields := make([]string, maxCursorFields+1)
	row := map[string]any{}
	for i := range fields {
		fields[i] = "f" + strconv.Itoa(i)
		row[fields[i]] = 1
	}
	cursor := EncodeMultiCursor(fields, row)
	if len(cursor) > maxCursorEncodedSize {
		t.Fatalf("test cursor is %d bytes, over size cap", len(cursor))
	}
	_, err := DecodeMultiCursor(cursor)
	wantPaginationReason(t, err, reasonCursorTooManyFields)
}

func TestCursorFitsCountsFields(t *testing.T) {
	token := func(n int) string {
		fields := make([]string, n)
		row := map[string]any{}
		for i := range fields {
			fields[i] = fmt.Sprintf("f%02d", i)
			row[fields[i]] = 1
		}
		return EncodeMultiCursor(fields, row)
	}
	if !CursorFits(token(maxCursorFields)) || CursorFits(token(maxCursorFields+1)) {
		t.Error("CursorFits disagreed with maxCursorFields")
	}
	if _, err := DecodeMultiCursor(token(maxCursorFields + 1)); err == nil {
		t.Fatal("decoder no longer refuses token past field cap")
	}
}

func TestCursorTokenDecodeDetailIsPhrased(t *testing.T) {
	decodeSingle := func(c string) error { _, _, err := DecodeCursor(c); return err }
	decodeMulti := func(c string) error { _, err := DecodeMultiCursor(c); return err }
	for _, tc := range []struct {
		name   string
		decode func(string) error
		token  string
		want   string
	}{
		{"single wrong type", decodeSingle, `{"f":5}`, "pagination: cursor token: f: expected a string, got a number"},
		{"single folded keys", decodeSingle, `{"f":"a","F":"b"}`, `pagination: cursor token: invalid JSON: keys "f" and "F" name the same field`},
		{"multi wrong type", decodeMulti, `{"f":[{"n":1}]}`, "pagination: cursor token: f[0].n: expected a string, got a number"},
		{"multi folded keys", decodeMulti, `{"f":[{"n":"a","N":"b"}]}`, `pagination: cursor token: invalid JSON: keys "n" and "N" in f[0] name the same field`},
	} {
		err := tc.decode(b64(tc.token))
		var ie *i18n.Error
		if !errors.As(err, &ie) || ie.Reason != reasonCursorToken {
			t.Fatalf("%s: %v, want pagination.cursor_token", tc.name, err)
		}
		if _, ok := ie.Params["detail"].(i18n.Phrased); !ok {
			t.Fatalf("%s: detail %T is not a phrase", tc.name, ie.Params["detail"])
		}
		if err.Error() != tc.want || strings.Contains(err.Error(), "Go ") || strings.Contains(err.Error(), "cursorToken") {
			t.Fatalf("%s: %q, want %q", tc.name, err, tc.want)
		}
	}
}

func TestCursorValueRoundTripIsLossless(t *testing.T) {
	for _, v := range []string{"a\u200bb", "a\ufeffb", "a\u202Eb", "a\nb", "a\rb", "a\x00b", "plain", "", "日本的"} {
		if f, got, err := DecodeCursor(EncodeCursor("title", v)); err != nil || f != "title" || got != v {
			t.Errorf("round-trip %q -> (%q, %q, %v)", v, f, got, err)
		}
	}
}

func TestMultiCursorValueRoundTripIsLossless(t *testing.T) {
	cur := EncodeMultiCursor([]string{"title", "payload", "id"}, map[string]any{"title": "a\u200bb", "payload": "x\u202Ey", "id": "n-1"})
	fields, err := DecodeMultiCursor(cur)
	if err != nil || len(fields) != 3 {
		t.Fatalf("decode: %+v, %v", fields, err)
	}
	for i, want := range []struct{ name, value string }{{"title", "a\u200bb"}, {"payload", "x\u202Ey"}, {"id", "n-1"}} {
		if fields[i].Name != want.name || fields[i].Value != want.value {
			t.Errorf("field %d = %+v, want %+v", i, fields[i], want)
		}
	}
}

func TestCursorFieldNamesStillStripped(t *testing.T) {
	payload, _ := json.Marshal(cursorToken{Field: "ti\u200btle\n", Value: "v"})
	if field, _, err := DecodeCursor(base64.StdEncoding.EncodeToString(payload)); err != nil || field != "title" {
		t.Errorf("field = %q, err = %v", field, err)
	}
}

func TestCursorPointerValueRoundTrip(t *testing.T) {
	value := "a string with spaces"
	if _, got, err := DecodeCursor(EncodeCursor("title", &value)); err != nil || got != value {
		t.Fatalf("decoded = %q, %v", got, err)
	}
}

func TestMultiCursorRejectsMissingFields(t *testing.T) {
	cursor := EncodeMultiCursor([]string{"title"}, nil)
	if CursorFits(cursor) {
		t.Error("cursor without key values reported as usable")
	}
	if fields, err := DecodeMultiCursor(cursor); err == nil {
		t.Fatalf("empty cursor decoded with %d fields", len(fields))
	}
}

func TestCursorNamedStringRoundTrip(t *testing.T) {
	type title string
	for _, v := range []any{title("a title"), new(title("a title"))} {
		if _, got, err := DecodeCursor(EncodeCursor("title", v)); err != nil || got != "a title" {
			t.Errorf("%T decoded as %q, %v", v, got, err)
		}
	}
}

func TestCompositeCursorRefusesIncompleteKey(t *testing.T) {
	for _, row := range []map[string]any{{"id": "one"}, {"id": "one", "title": nil}} {
		cursor := EncodeMultiCursor([]string{"title", "id"}, row)
		if _, err := DecodeMultiCursor(cursor); CursorFits(cursor) || err == nil {
			t.Fatalf("row %v encoded incomplete keyset", row)
		}
	}
}

func TestCursorEncodesTimeFixedWidth(t *testing.T) {
	at := time.Date(2026, 10, 27, 9, 5, 7, 500_000_000, time.FixedZone("x", 2*3600))
	want := "2026-10-27T07:05:07.500000Z"
	if got := toString(at); got != want {
		t.Fatalf("toString(time) = %q, want %q", got, want)
	}
	if _, v, err := DecodeCursor(EncodeCursor("created_at", at)); err != nil || v != want {
		t.Fatalf("single cursor = %q, %v", v, err)
	}
	if f, err := DecodeMultiCursor(EncodeMultiCursor([]string{"created_at", "id"}, map[string]any{"created_at": at, "id": "a"})); err != nil || len(f) != 2 || f[0].Value != want {
		t.Fatalf("multi cursor = %+v, %v", f, err)
	}
	if got := toString(&at); got != want {
		t.Fatalf("toString(*time) = %q, want %q", got, want)
	}
}

func TestCursorRedRefusesAmbiguousKeys(t *testing.T) {
	for _, tc := range []struct{ name, token string }{
		{"DecodeCursor duplicate key", b64(`{"f":"created_at","f":"id","v":"x"}`)},
		{"DecodeCursor case-folded key", b64(`{"F":"created_at","f":"id","v":"x"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if field, _, err := DecodeCursor(tc.token); err == nil {
				t.Errorf("SECURITY: DecodeCursor accepted ambiguous token on field %q", field)
			}
		})
	}
	for _, tc := range []struct{ name, token string }{
		{"DecodeMultiCursor duplicate member key", b64(`{"f":[{"n":"created_at","n":"id","v":"1"}]}`)},
		{"DecodeMultiCursor case-folded member key", b64(`{"f":[{"N":"created_at","n":"id","v":"1"}]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if fields, err := DecodeMultiCursor(tc.token); err == nil {
				t.Errorf("SECURITY: DecodeMultiCursor accepted ambiguous token (%d fields)", len(fields))
			}
		})
	}
	if f, v, err := DecodeCursor(EncodeCursor("created_at", "x")); err != nil || f != "created_at" || v != "x" {
		t.Fatalf("EncodeCursor round-trip = (%q, %q, %v)", f, v, err)
	}
	if mf, err := DecodeMultiCursor(EncodeMultiCursor([]string{"created_at", "id"}, map[string]any{"created_at": "1", "id": "7"})); err != nil || len(mf) != 2 || mf[0].Name != "created_at" || mf[1].Value != "7" {
		t.Fatalf("EncodeMultiCursor round-trip = %+v, %v", mf, err)
	}
}

func TestDecodeCursorRejectsForgedTokens(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"json null", "null"}, {"empty object", "{}"}, {"missing value", `{"f":"id"}`},
		{"null value", `{"f":"id","v":null}`}, {"empty field after strip", `{"f":"\u200b","v":"1"}`},
		{"unknown member", `{"f":"id","v":"1","extra":"x"}`}, {"trailing json", `{"f":"id","v":"1"}{"f":"x","v":"2"}`},
	} {
		if f, v, err := DecodeCursor(b64(tc.raw)); err == nil {
			t.Errorf("DecodeCursor(%s) accepted (%q, %q)", tc.name, f, v)
		}
	}
	for _, tc := range []struct{ name, raw string }{
		{"null element", `{"f":[null]}`}, {"missing value", `{"f":[{"n":"created_at"},{"n":"id","v":"1"}]}`},
		{"null value", `{"f":[{"n":"id","v":null}]}`}, {"empty name after strip", `{"f":[{"n":"\u200b","v":"1"}]}`},
		{"duplicate name after strip", `{"f":[{"n":"id","v":"1"},{"n":"i\u200bd","v":"2"}]}`},
		{"unknown member", `{"f":[{"n":"id","v":"1","x":1}]}`}, {"trailing json", `{"f":[{"n":"id","v":"1"}]} 1`},
	} {
		if fields, err := DecodeMultiCursor(b64(tc.raw)); err == nil {
			t.Errorf("DecodeMultiCursor(%s) accepted %+v", tc.name, fields)
		}
	}
	if f, v, err := DecodeCursor(EncodeCursor("title", "")); err != nil || f != "title" || v != "" {
		t.Fatalf("legitimate empty-string cursor failed: (%q, %q, %v)", f, v, err)
	}
	if mf, err := DecodeMultiCursor(EncodeMultiCursor([]string{"created_at", "id"}, map[string]any{"created_at": "", "id": "1"})); err != nil || len(mf) != 2 || mf[0].Value != "" {
		t.Fatalf("legitimate composite cursor failed: %+v, %v", mf, err)
	}
}

func TestCursorPageRejectsNegativeLimitWithoutPanic(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("negative limit panicked: %v", p)
		}
	}()
	if got, err := NewCursorPage([]map[string]any{{"id": 1}}, "id", -1); err != nil || len(got.Data) != 1 || got.HasMore {
		t.Fatalf("invalid limit failed to use default: %+v, %v", got, err)
	}
}

func TestNewCursorPageRefusesPastCap(t *testing.T) {
	page, err := NewCursorPage([]map[string]any{{"id": strings.Repeat("k", 13<<10)}, {"id": "z"}}, "id", 1)
	if !errors.Is(err, ErrCursorTooLong) || page.Cursor != "" {
		t.Fatalf("err=%v cursorLen=%d, want ErrCursorTooLong and empty cursor", err, len(page.Cursor))
	}
	if _, err := NewCursorPage([]map[string]any{{"id": "a"}, {"id": "b"}}, "id", 1); err != nil {
		t.Errorf("short value refused: %v", err)
	}
}

func TestNewCursorPageRefusesUnusableCursor(t *testing.T) {
	var nilTime *time.Time
	for _, null := range []any{nil, nilTime} {
		if page, err := NewCursorPage([]map[string]any{{"id": 1}, {"id": null}, {"id": 3}}, "id", 2); !errors.Is(err, ErrCursorKeyNull) || page.Cursor != "" {
			t.Errorf("NULL (%T): err=%v cursor=%q", null, err, page.Cursor)
		}
	}
	if page, err := NewCursorPage([]map[string]any{{"name": "a"}, {"name": "b"}, {"name": "c"}}, "id", 2); !errors.Is(err, ErrCursorKeyMissing) || page.Cursor != "" {
		t.Errorf("missing key: page=%+v err=%v", page, err)
	}
	if _, err := NewCursorPage([]map[string]any{{"id": nil}}, "id", 2); err != nil {
		t.Errorf("NULL on last page: %v", err)
	}
	page, err := NewCursorPage([]map[string]any{{"id": 1}, {"id": 2}, {"id": 3}}, "id", 2)
	if err != nil || !page.HasMore {
		t.Fatalf("usable key: %+v, %v", page, err)
	}
	if f, v, err := DecodeCursor(page.Cursor); err != nil || f != "id" || v != "2" {
		t.Fatalf("usable key minted (%q, %q, %v)", f, v, err)
	}
}

func TestKeysetStringLogsEncodeFailure(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	if got := KeysetString(make(chan int)); got != "" || !strings.Contains(logs.String(), "encode keyset value") {
		t.Fatalf("got=%q logs=%s", got, logs.String())
	}
}

var invisibleCodepoints = []struct {
	name string
	r    rune
}{
	{"zwsp", 0x200B}, {"zwnj", 0x200C}, {"zwj", 0x200D}, {"lrm", 0x200E}, {"rlm", 0x200F},
	{"lre", 0x202A}, {"rle", 0x202B}, {"pdf", 0x202C}, {"lro", 0x202D}, {"rlo", 0x202E},
	{"lri", 0x2066}, {"bom", 0xFEFF}, {"word joiner", 0x2060}, {"Hangul filler", 0x3164}, {"tag", 0xE0061},
}

func TestDecodeCursor_StripsInvisibles(t *testing.T) {
	for _, tc := range invisibleCodepoints {
		t.Run("field/"+tc.name, func(t *testing.T) {
			payload, _ := json.Marshal(cursorToken{Field: "na" + string(tc.r) + "me", Value: "v"})
			if field, _, err := DecodeCursor(base64.StdEncoding.EncodeToString(payload)); err != nil || field != "name" {
				t.Fatalf("invisible %U survived: field=%q err=%v", tc.r, field, err)
			}
		})
		t.Run("value/"+tc.name, func(t *testing.T) {
			want := "val" + string(tc.r) + "ue"
			payload, _ := json.Marshal(cursorToken{Field: "name", Value: want})
			if _, value, err := DecodeCursor(base64.StdEncoding.EncodeToString(payload)); err != nil || value != want {
				t.Fatalf("invisible %U stripped from value: got=%q want=%q err=%v", tc.r, value, want, err)
			}
		})
	}
}

func TestDecodeCursor_PreservesC1AndLineSeparatorsInField(t *testing.T) {
	want := "a\u0085\u2028\u2029b"
	if got, _, err := DecodeCursor(EncodeCursor(want, "value")); err != nil || got != want {
		t.Fatalf("DecodeCursor field = %q, %v, want %q", got, err, want)
	}
}

func TestDecodeMultiCursor_StripsInvisibles(t *testing.T) {
	for _, tc := range invisibleCodepoints {
		t.Run(tc.name, func(t *testing.T) {
			want := "val" + string(tc.r) + "ue"
			if f := decodeMultiCursorField(t, "na"+string(tc.r)+"me", want); f.Name != "name" || f.Value != want {
				t.Fatalf("got %+v", f)
			}
		})
	}
}

func FuzzDecodeMultiCursor(f *testing.F) {
	for _, s := range []string{
		"", "not-base64!!", "eyJmaWVsZHMiOltdfQ==",
		EncodeMultiCursor([]string{"id"}, map[string]any{"id": 1}),
		EncodeMultiCursor([]string{"a", "b"}, map[string]any{"a": "x\ny", "b": "\x00"}),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cursor string) {
		fields, err := DecodeMultiCursor(cursor)
		if err != nil {
			return
		}
		for _, fld := range fields {
			for _, r := range fld.Name {
				if r < 0x20 || r == 0x7f {
					t.Fatalf("decoded name retains control %#x: %q", r, fld.Name)
				}
			}
		}
	})
}
