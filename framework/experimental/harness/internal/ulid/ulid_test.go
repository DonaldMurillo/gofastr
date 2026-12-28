package ulid

import (
	"strings"
	"testing"
	"time"
)

func TestNewIsValid(t *testing.T) {
	for range 100 {
		if u, err := New(); err != nil || len(u.String()) != Length || !IsValid(u.String()) {
			t.Fatalf("New() = %v, %v", u, err)
		}
	}
}
func TestRoundTrip(t *testing.T) {
	for range 100 {
		u, _ := New()
		if parsed, err := Parse(u.String()); err != nil || parsed != u {
			t.Fatalf("round-trip %q = %v, %v; want %v", u, parsed, err, u)
		}
	}
}
func TestTimeRecoverable(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	if u, err := NewAt(now); err != nil || !u.Time().Equal(now) {
		t.Fatalf("Time = %v, err=%v, want %v", u.Time(), err, now)
	}
}
func TestSortable(t *testing.T) {
	earlier, _ := NewAt(time.UnixMilli(1000))
	later, _ := NewAt(time.UnixMilli(2000))
	if earlier.String() >= later.String() {
		t.Fatalf("expected %s < %s", earlier, later)
	}
}
func TestPrefixed(t *testing.T) {
	s, err := NewPrefixed("sess")
	if err != nil || !strings.HasPrefix(s, "sess_") {
		t.Fatalf("NewPrefixed = %q, %v", s, err)
	}
	if prefix, _, err := SplitPrefixed(s); err != nil || prefix != "sess" {
		t.Fatalf("SplitPrefixed = %q, %v; want sess", prefix, err)
	}
}
func TestSplitPrefixedRejectsMalformed(t *testing.T) {
	for _, s := range []string{"", "sess", "sess_", "_01H123", "sess_too-short"} {
		if _, _, err := SplitPrefixed(s); err == nil {
			t.Errorf("SplitPrefixed(%q) = nil, want error", s)
		}
	}
}
func TestIsValidRejects(t *testing.T) {
	z := strings.Repeat("0", Length-1)
	for _, s := range []string{"", "short", strings.Repeat("Z", Length-1), "Z" + z, "I" + z} {
		if IsValid(s) {
			t.Errorf("IsValid(%q) = true, want false", s)
		}
	}
}
func TestFromSeedDeterministic(t *testing.T) {
	if seed := []byte("0123456789abcdef"); FromSeed(seed) != FromSeed(seed) {
		t.Fatal("FromSeed not deterministic")
	}
}
func TestParseIsValidAndSplitPrefixedAgree(t *testing.T) {
	good, z := MustNew().String(), strings.Repeat("0", Length-1)
	for _, s := range []string{good, strings.ToLower(good), "7ZZZZZZZZZZZZZZZZZZZZZZZZZ", "8" + z, "Z" + z, "I" + z, z + "U", z, z + "00", ""} {
		u, err := Parse(s)
		if IsValid(s) != (err == nil) {
			t.Errorf("IsValid(%q) != Parse err=%v", s, err)
		}
		if _, su, serr := SplitPrefixed("p_" + s); (serr == nil) != (err == nil) || su != u {
			t.Errorf("SplitPrefixed(p_%q) = %v, %v; Parse = %v, %v", s, su, serr, u, err)
		}
	}
}
func TestParseRefusesOverflowAndAcceptsLowercase(t *testing.T) {
	over := "8" + strings.Repeat("0", Length-1)
	if _, err := Parse(over); err == nil {
		t.Error("Parse accepted overflow")
	}
	if _, _, err := SplitPrefixed("sess_" + over); err == nil {
		t.Error("SplitPrefixed accepted overflow")
	}
	u := MustNew()
	if got, err := Parse(strings.ToLower(u.String())); err != nil || got != u {
		t.Errorf("lowercase Parse = %v, %v; want %v", got, err, u)
	}
}
