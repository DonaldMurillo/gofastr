package auth

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The numbers here are the ones auth.md gives, written out: a test that
// compared with the code's own constant would follow it when it moves.

func TestDefaultArgon2Cost(t *testing.T) {
	hash, err := Argon2Hasher{}.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hash, "$m=65536,t=3,p=2$") {
		t.Errorf("Argon2Hasher{} hashed with %s, want 64 MiB, t=3, p=2", hash)
	}
}

func TestDefaultPasskeyChallengeLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			w := f.do(t, "POST", "/passkey/login/options", "", nil)
			var opts struct {
				PublicKey struct {
					Timeout int64 `json:"timeout"`
				} `json:"publicKey"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &opts); err != nil || opts.PublicKey.Timeout != 300_000 {
				t.Errorf("sign-in options give the browser %d ms, want 300000: %v", opts.PublicKey.Timeout, err)
			}
			ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", alice, nil))
			time.Sleep(wait)
			w = f.do(t, "POST", "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch))
			if got := w.Code == http.StatusCreated; got != want {
				t.Errorf("a challenge used after %v registered = %v, want %v: %d %s", wait, got, want, w.Code, w.Body)
			}
		}
	})
}

func TestDefaultPasskeyCapIs20(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		for range 20 {
			f.enrol(t, "u-alice")
			time.Sleep(10 * time.Second) // stay under the rate limit
		}
		if w := f.do(t, "POST", "/passkey/register/options", f.session(t, "u-alice"), nil); w.Code != http.StatusConflict {
			t.Errorf("options for a 21st passkey: %d %s, want 409", w.Code, w.Body)
		}
	})
}

func TestDefaultReauthProofLasts5Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		f.age(t, a)
		alice := f.session(t, "u-alice")
		for wait, want := range map[time.Duration]bool{5*time.Minute - time.Second: true, 5*time.Minute + time.Second: false} {
			proof := f.proof(t, alice, a, "u-alice")
			time.Sleep(wait)
			if err := f.redeem(alice, proof); (err == nil) != want {
				t.Errorf("a proof redeemed after %v: %v, want accepted = %v", wait, err, want)
			}
		}
	})
}

func TestDefaultReauthNeedsAPasskeyOneHourOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPasskeyFixture(t)
		a := f.enrol(t, "u-alice")
		time.Sleep(time.Hour - 2*time.Second)
		refusedTooNew(t, f.do(t, "POST", "/passkey/reauth/options", f.session(t, "u-alice"), nil), "a passkey just under an hour old")
		time.Sleep(4 * time.Second)
		if w := f.reauth(t, f.session(t, "u-alice"), a, "u-alice"); w.Code != http.StatusOK {
			t.Errorf("step-up with a passkey over an hour old: %d %s", w.Code, w.Body)
		}
	})
}
