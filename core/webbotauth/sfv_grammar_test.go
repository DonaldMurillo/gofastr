package webbotauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// RFC 9651 lets a token hold ":" and "/" and start with "*" (section 3.3.4), a dictionary member carry parameters and
// no value (3.2), and a list hold inner lists (3.1), and writes a true member without its value (4.1.2). The verifier
// refused the first three and wrote the last as "a=?1", so a correct signature over a header such as
// Content-Type: application/json, covered with ;sf or ;key, was answered as invalid.
func TestSignedStructuredFieldsVerify(t *testing.T) {
	signed := signedOver(t)
	for _, c := range []struct{ component, header, value string }{
		{`"x-field";sf`, "application/json;  charset=utf-8", "application/json;charset=utf-8"},
		{`"x-field";sf`, "*/*;q=0.10", "*/*;q=0.1"},
		{`"x-field";sf`, "urn:a:b,x", "urn:a:b, x"},
		{`"x-field";sf`, "a=urn:x;p=y/z,  b;q=1.50, c", "a=urn:x;p=y/z, b;q=1.5, c"},
		{`"x-field";sf`, "a=?1;x, b=?0", "a;x, b=?0"},
		{`"x-field";sf`, `("a"  "b");x, (c d)`, `("a" "b");x, (c d)`},
		{`"x-field";key="b"`, "a=1, b;q=1.50", "?1;q=1.5"},
		{`"x-field";key="a"`, "a=x/y, b;q", "x/y"},
		{`"x-field";sf`, "gzip;q=1.0, gzip;q=0.50", "gzip;q=1.0, gzip;q=0.5"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Field", c.header)
		if got := signed(r, c.component, c.value); got.Outcome != OutcomeVerified {
			t.Errorf("X-Field: %s signed as %s: %s (%s), want verified", c.header, c.component, got.Outcome, got.Reason)
		}
	}
}

// Priority is a Dictionary (RFC 9218), so a repeated member counts once; read as a List it stayed twice and the correct
// signature was refused.
func TestSignedDictionaryFieldCountsARepeatedMemberOnce(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header["Priority"] = []string{"i", "i"}
	if got := signedOver(t)(r, `"priority";sf`, "i"); got.Outcome != OutcomeVerified {
		t.Errorf("Priority: i, i signed as i: %s (%s), want verified", got.Outcome, got.Reason)
	}
}

// What the grammar refuses stays refused.
func TestMalformedStructuredFieldsRefused(t *testing.T) {
	for _, in := range []string{"a/b=1", "/a", ":a", "a ;x", "a;x=1=2", "a=1;", "a,", "a,,b", "(a b", "(a", "a=(b", "a=", "a b", "?2", "a=?"} {
		if got, err := strictSerializeField(in); err == nil {
			t.Errorf("strictSerializeField(%q) = %q, want an error", in, got)
		}
	}
}
