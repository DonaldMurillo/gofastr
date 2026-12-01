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
