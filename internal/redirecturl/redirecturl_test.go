package redirecturl

import "testing"

func TestJoinBaseAddsTheMountOnce(t *testing.T) {
	for _, tc := range []struct{ base, mount, want string }{
		{"https://x.test", "", "https://x.test"},
		{"https://x.test/", "/docs/", "https://x.test/docs"},
		{"https://x.test/docs", "/docs", "https://x.test/docs"},
		{"https://x.test/a/docs/", "/docs", "https://x.test/a/docs"},
		{"https://x.test/mydocs", "/docs", "https://x.test/mydocs/docs"},
		{"https://docs", "/docs", "https://docs/docs"},
		{"https://docs.test", "/docs.test", "https://docs.test/docs.test"},
		{"x.test/docs", "/docs", "x.test/docs"},
	} {
		if got := JoinBase(tc.base, tc.mount); got != tc.want {
			t.Errorf("JoinBase(%q, %q) = %q, want %q", tc.base, tc.mount, got, tc.want)
		}
	}
}

func TestCarryQueryKeepsTheTargetsOwnKeys(t *testing.T) {
	for _, tc := range []struct{ target, rawQuery, want string }{
		{"/next", "", "/next"},
		{"/next", "a=1&b=2", "/next?a=1&b=2"},
		{"/next?a=9", "a=1&b=2", "/next?a=9&b=2"},
		{"/next?a=9#top", "b=2", "/next?a=9&b=2#top"},
		{"/next#top", "&&", "/next#top"},
		{"/next?my%20key=1", "my+key=2&other", "/next?my%20key=1&other"},
		{"/next?%zz=1", "%zz=2&%zy=3", "/next?%zz=1&%zy=3"},
		{"/next?&a=1&", "c", "/next?a=1&c"},
	} {
		if got := CarryQuery(tc.target, tc.rawQuery); got != tc.want {
			t.Errorf("CarryQuery(%q, %q) = %q, want %q", tc.target, tc.rawQuery, got, tc.want)
		}
	}
}
