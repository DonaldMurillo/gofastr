package framework

import "testing"

func TestParseCgroupMemoryLimit(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"max\n", 0, false},
		{"", 0, false},
		{"not-a-number", 0, false},
		{"1048576\n", 0, false},
		{"9223372036854771712\n", 0, false},
		{"536870912\n", 536870912, true},
		{" 1073741824 ", 1073741824, true},
	}
	for _, tc := range cases {
		got, ok := parseCgroupMemoryLimit(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseCgroupMemoryLimit(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}
