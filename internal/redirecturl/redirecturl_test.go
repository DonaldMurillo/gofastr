package redirecturl

import "testing"

type pairCase struct{ a, b, want string }

func checkPairs(t *testing.T, name string, fn func(string, string) string, cases []pairCase) {
	t.Helper()
	for _, tc := range cases {
		if got := fn(tc.a, tc.b); got != tc.want {
			t.Errorf("%s(%q, %q) = %q, want %q", name, tc.a, tc.b, got, tc.want)
		}
	}
}

func TestJoinBaseAddsTheMountOnce(t *testing.T) {
	checkPairs(t, "JoinBase", JoinBase, []pairCase{
		{"https://x.test", "", "https://x.test"},
		{"https://x.test/", "/docs/", "https://x.test/docs"},
		{"https://x.test/docs", "/docs", "https://x.test/docs"},
		{"https://x.test/a/docs/", "/docs", "https://x.test/a/docs"},
		{"https://x.test/mydocs", "/docs", "https://x.test/mydocs/docs"},
		{"https://docs", "/docs", "https://docs/docs"},
		{"https://docs.test", "/docs.test", "https://docs.test/docs.test"},
		{"x.test/docs", "/docs", "x.test/docs"},
	})
}

func TestCarryQueryKeepsTheTargetsOwnKeys(t *testing.T) {
	checkPairs(t, "CarryQuery", CarryQuery, []pairCase{
		{"/next", "", "/next"},
		{"/next", "a=1&b=2", "/next?a=1&b=2"},
		{"/next?a=9", "a=1&b=2", "/next?a=9&b=2"},
		{"/next?a=9#top", "b=2", "/next?a=9&b=2#top"},
		{"/next#top", "&&", "/next#top"},
		{"/next?my%20key=1", "my+key=2&other", "/next?my%20key=1&other"},
		{"/next?%zz=1", "%zz=2&%zy=3", "/next?%zz=1&%zy=3"},
		{"/next?&a=1&", "c", "/next?a=1&c"},
	})
}
