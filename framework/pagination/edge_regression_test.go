package pagination

import (
	"errors"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParsePaginationCursorOverridesPage(t *testing.T) {
	for _, tc := range []struct {
		query, cursor string
		offset        int
	}{
		{"", "", 20},
		{"&cursor=", "", 0},
		{"&cursor=next", "next", 0},
	} {
		req := httptest.NewRequest("GET", "/?page=3&limit=10"+tc.query, nil)
		cursor, limit, offset := ParsePagination(req)
		if cursor != tc.cursor || limit != 10 || offset != tc.offset {
			t.Errorf("%s gave (%q, %d, %d), want (%q, 10, %d)", req.URL, cursor, limit, offset, tc.cursor, tc.offset)
		}
	}
}

func TestOffsetPageKeepsIntegerPrecision(t *testing.T) {
	for _, total := range []int{math.MaxInt, math.MaxInt - 1} {
		got := NewOffsetPage(nil, 1, 1, total)
		if got.TotalPages != total {
			t.Fatalf("total %d gave %d pages at size 1", total, got.TotalPages)
		}
	}
}

func TestCursorPageRejectsNegativeLimitWithoutPanic(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("negative limit panicked: %v", p)
		}
	}()
	got, err := NewCursorPage([]map[string]any{{"id": 1}}, "id", -1)
	if err != nil || len(got.Data) != 1 || got.HasMore {
		t.Fatalf("invalid limit failed to use default: %+v, %v", got, err)
	}
}

// A last-row value too long for the decoder's cap is refused, never
// handed out as a cursor DecodeCursor then refuses as too long.
func TestNewCursorPageRefusesPastCap(t *testing.T) {
	data := []map[string]any{{"id": strings.Repeat("k", 13<<10)}, {"id": "z"}}
	page, err := NewCursorPage(data, "id", 1)
	if !errors.Is(err, ErrCursorTooLong) {
		t.Fatalf("err = %v, want ErrCursorTooLong (cursor %d bytes)", err, len(page.Cursor))
	}
	if page.Cursor != "" {
		t.Errorf("refused page still carries a %d-byte cursor", len(page.Cursor))
	}
	if _, err := NewCursorPage([]map[string]any{{"id": "a"}, {"id": "b"}}, "id", 1); err != nil {
		t.Errorf("short value refused: %v", err)
	}
}
