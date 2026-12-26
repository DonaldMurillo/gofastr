package lazyre

import "testing"

func TestLazyRegexp(t *testing.T) {
	re := Must(`^([a-z]+)-([0-9]+)$`)
	if !re.MatchString("abc-12") || re.MatchString("ABC-12") {
		t.Fatalf("MatchString mismatch")
	}
	sub := re.FindStringSubmatch("foo-7")
	if len(sub) != 3 || sub[1] != "foo" || sub[2] != "7" {
		t.Fatalf("FindStringSubmatch = %v", sub)
	}
	all := Must(`([a-z])([0-9])`).FindAllStringSubmatch("a1 b2", -1)
	if len(all) != 2 || all[1][1] != "b" || all[1][2] != "2" {
		t.Fatalf("FindAllStringSubmatch = %v", all)
	}
}
