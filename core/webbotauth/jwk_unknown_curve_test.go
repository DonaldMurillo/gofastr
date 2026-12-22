package webbotauth

import (
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// RFC 7517 section 5: a key of a set that names a type or curve the reader
// does not know is ignored, so the agent's Ed25519 key beside it verifies.
func TestUnknownCurveLeavesTheOtherKeysUsable(t *testing.T) {
	agent := newSignedAgent(t)
	for _, other := range []string{
		`{"kty":"OKP","crv":"X25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"enc"}`,
		`{"kty":"OKP","crv":"Ed448","x":"X9dEm1m0Yf0s54fsYWrUah2hNCSFpw4fig6nXYDpZ3jt8SR2m0bHBhvWeD3x5Q9s0foavq_oJWGA"}`,
		`{"kty":"OKP","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"}`,
	} {
		synctest.Test(t, func(t *testing.T) {
			res := newDirectoryResolver(nil)
			res.client.Transport = directoryOf(fmt.Sprintf(`{"keys":[%s,{"kty":"OKP","crv":"Ed25519","x":%q}]}`, other, agent.x))
			h := testVerifier(res, time.Unix(1735689600, 0), true).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			rec := agent.send(t.Context(), h)
			synctest.Wait()
			if rec.Code != http.StatusNoContent {
				t.Errorf("a signed request, with %s in the agent's directory, got %d %s; want 204", other, rec.Code, rec.Body)
			}
		})
	}
}
