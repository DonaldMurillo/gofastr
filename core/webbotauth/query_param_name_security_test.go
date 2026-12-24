package webbotauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// RFC 9421 section 2.2.8: @query-param's name holds the percent-encoded name of the parameter, so name="a%20b" covers
// the parameter "a b" and nothing else. The verifier looked it up among the decoded names: the agent that signed
// ?a%20b=x was refused, and its signature verified on a query where "a b" had another value and a second parameter,
// sent as a%2520b, held the signed one.
func TestQueryParamNameIsEncoded(t *testing.T) {
	signed := signedOver(t)
	verify := func(signedName, signedValue, query string) Result {
		t.Helper()
		return signed(httptest.NewRequest(http.MethodGet, "/orders?"+query, nil), fmt.Sprintf(`"@query-param";name=%q`, signedName), signedValue)
	}

	for _, c := range []struct{ name, value, query string }{
		{"q", "x", "q=x"},
		{"a%20b", "x", "a%20b=x"},
		{"a%20b", "x", "a+b=x"},
		{"fa%C3%A7ade%22%3A%20", "something", "fa%C3%A7ade%22%3A%20=something"},
		{"filter%5Bid%5D", "7", "filter[id]=7&page=2"},
	} {
		if got := verify(c.name, c.value, c.query); got.Outcome != OutcomeVerified {
			t.Errorf("?%s signed as name=%q: %s (%s), want verified", c.query, c.name, got.Outcome, got.Reason)
		}
	}
	if got := verify("a%20b", "x", "a%2520b=x&a%20b=evil"); got.Outcome != OutcomeInvalid {
		t.Errorf("a signature over \"a b\"=x on a query where it is \"evil\": %s (%s), want invalid", got.Outcome, got.Reason)
	}
	if got := verify("a b", "x", "a%20b=x"); got.Outcome != OutcomeInvalid {
		t.Errorf("a name that is not percent-encoded: %s (%s), want invalid", got.Outcome, got.Reason)
	}
}
