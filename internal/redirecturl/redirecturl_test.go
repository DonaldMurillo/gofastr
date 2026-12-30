package redirecturl

import "testing"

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
