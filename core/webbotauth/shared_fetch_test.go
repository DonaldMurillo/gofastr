package webbotauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// signedAgent signs GET /orders on app.example as the agent whose directory is at 1.1.1.1, with the key x names there.
type signedAgent struct{ x, params, sig string }

func newSignedAgent(t *testing.T) signedAgent {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	params := fmt.Sprintf(`("@authority" "signature-agent";key="sig1");created=1735689600;expires=1735689660;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
		okpThumbprint("Ed25519", "OKP", x))
	sig := ed25519.Sign(priv, []byte("\"@authority\": app.example\n\"signature-agent\";key=\"sig1\": \"https://1.1.1.1\"\n\"@signature-params\": "+params))
	return signedAgent{x: x, params: params, sig: base64.StdEncoding.EncodeToString(sig)}
}

func (a signedAgent) send(ctx context.Context, h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	go func() {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/orders", nil)
		r.Host = "app.example"
		r.Header.Set("Signature-Agent", `sig1="https://1.1.1.1"`)
		r.Header.Set("Signature-Input", "sig1="+a.params)
		r.Header.Set("Signature", "sig1=:"+a.sig+":")
		h.ServeHTTP(rec, r)
	}()
	return rec
}

// directory serves the agent's key; with stallFirst the first fetch answers only when its context ends.
func (a signedAgent) directory(stallFirst bool) http.RoundTripper {
	keys := directoryOf(fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q}]}`, a.x))
	fetches := 0
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fetches++; stallFirst && fetches == 1 {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return keys(r)
	})
}

// directoryOf answers every fetch with body.
func directoryOf(body string) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Request: r,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   io.NopCloser(strings.NewReader(body))}, nil
	}
}

// Two correctly signed requests from one agent share a directory fetch. The first caller goes away before it is
// answered: the second, still connected, was handed the first one's context error and refused with a 403.
func TestSharedFetchOutlivesItsFirstCaller(t *testing.T) {
	agent := newSignedAgent(t)
	for _, tc := range []struct {
		name  string
		leave func(res *directoryResolver, cancel context.CancelFunc)
		slots int // fetch slots taken before the requests arrive
	}{
		{"hangs up while waiting for a fetch slot", func(res *directoryResolver, cancel context.CancelFunc) {
			cancel()
			synctest.Wait()
			<-res.sem
		}, maxConcurrentFetches},
		{"runs out of time mid-fetch", func(*directoryResolver, context.CancelFunc) {
			time.Sleep(time.Second)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				res := newDirectoryResolver(nil)
				res.client.Transport = agent.directory(tc.slots == 0)
				for range tc.slots {
					res.sem <- struct{}{}
				}
				h := testVerifier(res, time.Unix(1735689600, 0), true).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				}))

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				first := agent.send(ctx, h)
				synctest.Wait()
				second := agent.send(t.Context(), h)
				synctest.Wait()

				tc.leave(res, cancel)
				synctest.Wait()
				if first.Code != http.StatusForbidden {
					t.Errorf("the caller that left got %d; want 403 as soon as its own context ended", first.Code)
				}
				if second.Code != http.StatusNoContent {
					t.Fatalf("the caller that stayed got %d %s; want 204", second.Code, second.Body)
				}
			})
		})
	}
}

// A waiter that resumes after another one has already replaced the abandoned fetch takes the keys from the cache.
func TestLateWaiterTakesTheKeysAnotherFetched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		res := newDirectoryResolver(nil)
		res.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("a second fetch")
		})
		ref := &agentRef{identifier: "https://1.1.1.1", fetchURL: "https://1.1.1.1/keys"}
		left := &fetchCall{done: make(chan struct{}), abandoned: true}
		res.inflight[ref.identifier] = left

		var set *jwkSet
		var err error
		go func() { set, err = res.resolve(t.Context(), ref) }()
		synctest.Wait()

		res.mu.Lock()
		delete(res.inflight, ref.identifier)
		res.mu.Unlock()
		res.pos.put(ref.identifier, &cacheEntry{keys: []jwk{{}}, expiresAt: res.now().Add(time.Hour)})
		close(left.done)
		synctest.Wait()
		if err != nil || set == nil || len(set.keys) != 1 {
			t.Fatalf("resolve = %v, %v; want the cached keys", set, err)
		}
	})
}

// A caller that is already gone could take a free fetch slot and hold it for the whole fetch.
func TestEndedCallerStartsNoFetch(t *testing.T) {
	res := newDirectoryResolver(nil)
	fetches := 0
	res.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		fetches++
		return nil, errors.New("fetched")
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for i := range 40 {
		id := fmt.Sprintf("https://1.1.1.1/%d", i)
		if _, err := res.resolve(ctx, &agentRef{identifier: id, fetchURL: id}); !errors.Is(err, context.Canceled) {
			t.Errorf("resolve = %v, want context.Canceled", err)
		}
	}
	if fetches != 0 {
		t.Errorf("%d of 40 callers that had left started a fetch", fetches)
	}
}
