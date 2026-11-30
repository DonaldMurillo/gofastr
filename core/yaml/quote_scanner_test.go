package yaml

import "testing"

func TestSplitMappingSharesQuoteScanner(t *testing.T) {
	cases := []struct {
		in, key string
		ok      bool
	}{
		{`"host:port": ok`, `"host:port"`, true},
		{`'it''s: x': y`, `'it''s: x'`, true},
		{`owner's: ok`, `owner's`, true},
		{`"a\": b": c`, `"a\": b"`, true},
		{`url: https://x.test`, `url`, true},
		{`https://x.test`, ``, false},
		{`"unterminated: x`, ``, false},
		{`[a, "b: c"]`, ``, false},
		{`- 'x: y'`, ``, false},
		{`{ "k: v" }: w`, `{ "k: v" }`, true},
	}
	for _, c := range cases {
		key, _, _, ok := splitMapping(c.in)
		if ok != c.ok || key != c.key {
			t.Errorf("splitMapping(%q) = %q, %v; want %q, %v", c.in, key, ok, c.key, c.ok)
		}
	}
}
