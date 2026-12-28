package casing

import (
	"fmt"
	"testing"
)

// Both conversions go through one bounded cache: each stays at maxCacheSize and keeps converting.
func TestCachesBounded(t *testing.T) {
	for _, tc := range []struct {
		c       *cache
		convert func(string) string
		key     string
		want    string
	}{
		{snakeCache, ToSnake, "uniqueKey%d", "unique_key9999"},
		{camelCache, ToCamel, "unique_key_%d", "uniqueKey9999"},
	} {
		tc.c.reset()
		var last string
		for i := range 10000 {
			last = tc.convert(fmt.Sprintf(tc.key, i))
		}
		if size := tc.c.len(); size > maxCacheSize || size == 0 {
			t.Fatalf("cache size = %d, want 1 to %d", size, maxCacheSize)
		}
		if last != tc.want || tc.convert(fmt.Sprintf(tc.key, 9999)) != tc.want {
			t.Fatalf("last conversion = %q, want %q from the converter and the cache", last, tc.want)
		}
	}
}

func TestSnakeStillConverts(t *testing.T) {
	if got := ToSnake("authorId"); got != "author_id" {
		t.Fatalf("ToSnake(authorId) = %q", got)
	}
	if got := ToCamel("author_id"); got != "authorId" {
		t.Fatalf("ToCamel(author_id) = %q", got)
	}
}

func TestUpperFirstTakesAnyLetter(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"send":     "Send",
		"Send":     "Send",
		"éditer":   "Éditer",
		"発送":       "発送",
		"1st":      "1st",
		"\xffsend": "\xffsend",
	} {
		if got := UpperFirst(in); got != want {
			t.Errorf("UpperFirst(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConversionsAndMappings(t *testing.T) {
	for in, want := range map[string]string{
		"":           "",
		"id":         "id",
		"created_at": "createdAt",
		"a__b":       "aB",
		"x_1":        "x1",
		"a_é":        "aé",
		"Title":      "Title",
		"_note":      "Note",
	} {
		if got := ToCamel(in); got != want {
			t.Errorf("ToCamel(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", "ID": "i_d", "createdAt": "created_at", "Name": "name"} {
		if got := ToSnake(in); got != want {
			t.Errorf("ToSnake(%q) = %q, want %q", in, got, want)
		}
	}
	if got := MapToCamel(map[string]any{"author_id": 1}); got["authorId"] != 1 || len(got) != 1 {
		t.Errorf("MapToCamel = %v", got)
	}
	if got := MapToSnake(map[string]any{"authorId": 1}); got["author_id"] != 1 || len(got) != 1 {
		t.Errorf("MapToSnake = %v", got)
	}
}
