// Package ns holds the nostore fixtures: per-caller 2xx writes with
// and without Cache-Control credit on the path, in the shapes the repo
// actually spells them (auth helper resolution, a verifying wrapper
// with a shared JSON writer, an identity parameter, a branch-guarded
// no-store, the gate-threaded wrapper credit), plus the silent
// postures.
package ns

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
)

// ---- shared spellings --------------------------------------------------

type sessionKey struct{}

func CurrentUser(ctx context.Context) string { return "u1" }

func verifyToken(r *http.Request) error { return nil }

func writeCredHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
}

// ---- fires -------------------------------------------------------------

// listFire is the auth oracle shape: resolve through a helper, encode
// per-caller data (the store read's result), no Cache-Control.
func listFire(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	toks := listTokens(r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"tokens": toks}) // want `2xx response for a resolved principal`
}

// aliasFire is listFire through a local copy of the writer: w2 := w
// is the same ResponseWriter, and the encode through it is the same
// per-caller body.
func aliasFire(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	toks := listTokens(r)
	w2 := w
	w2.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w2).Encode(map[string]any{"tokens": toks}) // want `2xx response for a resolved principal`
}

func listTokens(r *http.Request) []string { return []string{"t1"} }

func requireUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	u := CurrentUser(r.Context())
	if u == "" {
		authErrJSON(w)
		return "", false
	}
	return u, true
}

// wrap is the REST shape: the wrapper resolves (verifyToken), the
// writer is a shared helper one frame down.
func wrap(inner http.HandlerFunc, needToken bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if needToken {
			if err := verifyToken(r); err != nil {
				return
			}
		}
		inner(w, r)
	}
}

func mountWrap() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/sessions", wrap(sessionsHandler, true))
	return mux
}

func sessionsHandler(w http.ResponseWriter, r *http.Request) {
	writeBody(w, http.StatusOK, map[string]any{"n": 1})
}

func writeBody(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)             // want `2xx response for a resolved principal`
	json.NewEncoder(w).Encode(body) // want `2xx response for a resolved principal`
}

// chatFire is the harness chat-page shape: the identity arrives as a
// session-named parameter and lands in the body.
type sessionID string

func chatFire(w http.ResponseWriter, r *http.Request, sess sessionID, token string) {
	w.Header().Set("Content-Type", "text/html")
	w.Write([]byte("<p>" + string(sess) + " " + token + "</p>")) // want `2xx response for a resolved principal`
}

// pageFire is the uihost pagecache shape: the no-store exists but only
// one branch executes it.
func pageFire(w http.ResponseWriter, r *http.Request) {
	if verifyToken(r) != nil {
		w.Header().Set("Cache-Control", "no-store")
		return
	}
	w.Write([]byte("page")) // want `2xx response for a resolved principal`
}

// rowsFire is the crud shape: the closure resolves through requireScope,
// the write sits in a helper.
func rowsFire() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireScope(w, r) {
			return
		}
		serveRows(w)
	}
}

func requireScope(w http.ResponseWriter, r *http.Request) bool {
	_, ok := requireUser(w, r)
	return ok
}

func serveRows(w http.ResponseWriter) {
	w.Write([]byte("rows")) // want `2xx response for a resolved principal`
}

// ---- quiet: the credit postures ----------------------------------------

// meQuiet is meHandler's shape: the helper sets the headers at the
// call's top level.
func meQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeCredHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"me": 1})
}

// chainQuiet's writer reaches the headers through a helper declared
// after it, so the credit cannot depend on declaration order.
func chainQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	if r.URL.Path != "" {
		chainWrite(w)
	}
}

func chainWrite(w http.ResponseWriter) {
	chainHeaders(w)
	w.Write([]byte("me"))
}

func chainHeaders(w http.ResponseWriter) {
	writeCredHeaders(w)
}

// gateQuiet is the admin battery's shape: the wrapper stamps no-store
// before next(w, r), and the handler is mounted through a local guard
// literal that forwards into the gate.
func gate(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	})
}

func mountGate() *http.ServeMux {
	guard := func(h http.HandlerFunc) http.Handler { return gate(h) }
	mux := http.NewServeMux()
	mux.Handle("/rows", guard(rowsHandler("t")))
	return mux
}

func rowsHandler(ent string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireUser(w, r); !ok {
			return
		}
		w.Write([]byte("rows " + ent))
	}
}

// registerQuiet is an anti-enumeration answer: uniform for every
// caller, no resolver on the path.
func registerQuiet(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"accepted":true}`))
}

// noopQuiet: 204 carries no body, nothing to store.
func noopQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func authErrJSON(w http.ResponseWriter) {
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// ---- round-2 postures ---------------------------------------------------

// ackPathQuiet: the encoded composite carries only constants and a
// path scalar — an acknowledgement, quiet.
func ackPathQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	provider := r.PathValue("provider")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"unlinked": provider})
}

// ackDecodedQuiet: the scalar is a field of a struct decoded from the
// request body (the uihost action ack).
type actionBody struct {
	Action string `json:"action"`
}

func ackDecodedQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	var body actionBody
	decodeBounded(w, r, &body)
	actionName := body.Action
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"action":  actionName,
		"message": "Server action processed",
	})
}

func decodeBounded(w http.ResponseWriter, r *http.Request, dst any) {}

// ackStoreFire: the composite embeds a store read's result — data, and
// the ack posture must not save it.
func ackStoreFire(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	tok := readSecret(r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"token": tok}) // want `2xx response for a resolved principal`
}

func readSecret(r *http.Request) string { return "live-credential" }

// passthroughQuiet: the response's headers come from a stored/upstream
// map copied onto the writer — the origin decided caching.
func passthroughQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	replay := storedResponse()
	maps.Copy(w.Header(), replay.Header)
	w.WriteHeader(replay.Status)
	_, _ = w.Write(replay.Body)
}

// passthroughRangeQuiet: the loop spelling of the same copy.
func passthroughRangeQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	replay := storedResponse()
	for k, vs := range replay.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(replay.Status)
	_, _ = w.Write(replay.Body)
}

type stored struct {
	Header map[string][]string
	Status int
	Body   []byte
}

func storedResponse() stored {
	return stored{Header: map[string][]string{"X-Trace": {"t"}}, Status: 200, Body: []byte("hi")}
}

// bodyless202Quiet: an accepted status with no body after it — nothing
// for a cache to store.
func bodyless202Quiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// ---- error writers (ledger I8) ------------------------------------------

// errorWriterQuiet is the webbotauth shape: every body write follows a
// non-2xx WriteHeader in its own block, so no body here is a 2xx body.
func errorWriterQuiet(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	if u == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":503}`))
		return
	}
	w.WriteHeader(http.StatusForbidden)
	if r.URL.Path != "" {
		w.Write([]byte(u))
	}
}

// earlyErrorFire is I8: the only explicit status is the 401 arm, and
// the plain write after it is an implicit 200 carrying the caller's
// data.
func earlyErrorFire(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	if u == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// errorInClosureFire: a non-2xx status in another function literal says
// nothing about this function's write.
func errorInClosureFire(w http.ResponseWriter, r *http.Request) {
	deny := func() { w.WriteHeader(http.StatusForbidden) }
	u := CurrentUser(r.Context())
	if u == "" {
		deny()
		return
	}
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// everyArmCCQuiet is the uihost serveVersionedText shape: a 304 arm
// beside the implicit 200, and Cache-Control set in every arm of an
// if/else chain that ends in a plain else, so every path carries it.
func everyArmCCQuiet(w http.ResponseWriter, r *http.Request, private bool) {
	u := CurrentUser(r.Context())
	if private {
		w.Header().Set("Cache-Control", "private, no-cache")
	} else if r.URL.RawQuery != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if r.Header.Get("If-None-Match") != "" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write([]byte(u))
}

// someArmsCCFire: no final else, so one path sets nothing.
func someArmsCCFire(w http.ResponseWriter, r *http.Request, private bool) {
	u := CurrentUser(r.Context())
	if private {
		w.Header().Set("Cache-Control", "private, no-cache")
	} else if r.URL.RawQuery != "" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if r.Header.Get("If-None-Match") != "" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// varStatusFire: the status before the write is a variable, not a
// non-2xx constant, so it does not make the write an error body.
func varStatusFire(w http.ResponseWriter, r *http.Request, code int) {
	u := CurrentUser(r.Context())
	if u == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(code) // want `2xx response for a resolved principal`
	w.Write([]byte(u))  // want `2xx response for a resolved principal`
}

// ---- 6afdefa3: only no-store or private suppress storage ---------------

// llmMDNoCacheFire is the pre-6afdefa3 llm.md shape: a per-caller body
// sent with no-cache, which every cache may store and serve after a
// cookie-blind revalidation.
func llmMDNoCacheFire(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Content-Type", "text/markdown")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write([]byte(u)) // want `without a Cache-Control directive that suppresses shared storage`
}

// maxAgeFire and publicFire invite storage outright.
func maxAgeFire(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", "max-age=60")
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

func publicFire(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", "public, must-revalidate")
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// privateFieldFire: private="Set-Cookie" names fields, not the response;
// a matcher on the substring "private" would credit it.
func privateFieldFire(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", `private="Set-Cookie", max-age=60`)
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// everyArmNoCacheFire: every arm sets Cache-Control, none suppresses.
func everyArmNoCacheFire(w http.ResponseWriter, r *http.Request, fresh bool) {
	u := CurrentUser(r.Context())
	if fresh {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	w.Write([]byte(u)) // want `2xx response for a resolved principal`
}

// The fix spellings: private (no shared cache stores it), private with
// no-store in any case (6afdefa3's setPageMarkdownHeaders), and a value
// the rule cannot read.
func privateQuiet(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", "private, max-age=0")
	w.Write([]byte(u))
}

func privateNoStoreQuiet(w http.ResponseWriter, r *http.Request) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", "Private, No-Store")
	w.Write([]byte(u))
}

func dynamicCCQuiet(w http.ResponseWriter, r *http.Request, cc string) {
	u := CurrentUser(r.Context())
	w.Header().Set("Cache-Control", cc)
	w.Write([]byte(u))
}

func uncalledHeaderSetter(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	if r.URL.Path != "" {
		_ = func() {
			if r.URL.RawQuery != "" {
				w.Header().Set("Cache-Control", "no-store")
			}
		}
		w.Write([]byte("account")) // want `2xx response for a resolved principal`
	}
}

func cacheControlAfterWrite(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	w.Write([]byte("account")) // want `2xx response for a resolved principal`
	w.Header().Set("Cache-Control", "no-store")
}

func cacheControlHelperAfterWrite(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	w.Write([]byte("account")) // want `2xx response for a resolved principal`
	writeCredHeaders(w)
}

func independentMounts(mux *http.ServeMux) {
	mux.HandleFunc("/private", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireUser(w, r); !ok {
			return
		}
		writeCredHeaders(w)
		w.Write([]byte("private"))
	})
	mux.HandleFunc("/public", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("public"))
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireUser(w, r); !ok {
			return
		}
		w.Write([]byte("missing")) // want `2xx response for a resolved principal`
	})
}

// An identity field read alone resolves the principal.
type claims struct{ UserID string }

func claimsOf(r *http.Request) claims { return claims{} }

func claimsFire(w http.ResponseWriter, r *http.Request) {
	c := claimsOf(r)
	w.Write([]byte(c.UserID)) // want `2xx response for a resolved principal`
}

// A handler credited through a wrapper writes through a helper it calls.
func mountGatedHelper() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/list", gate(gatedList))
	return mux
}

func gatedList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	gatedWrite(w)
	w.Write([]byte("direct"))
}

func gatedWrite(w http.ResponseWriter) { w.Write([]byte("rows")) }

// The same helper reached from an uncredited handler still fires.
func mountGatedShared() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/shared", gate(gatedShared))
	return mux
}

func gatedShared(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	sharedWrite(w)
}

func openShared(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	sharedWrite(w)
}

func sharedWrite(w http.ResponseWriter) { w.Write([]byte("shared")) } // want `2xx response for a resolved principal`

// A credited handler reached by a plain named call from an uncredited one.
func mountGatedReached() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/list2", gate(reachedList))
	mux.HandleFunc("/open", openCallsGated)
	return mux
}

func reachedList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	reachedWrite(w)
	w.Write([]byte("direct")) // want `2xx response for a resolved principal`
}

func reachedWrite(w http.ResponseWriter) { w.Write([]byte("rows")) } // want `2xx response for a resolved principal`

func openCallsGated(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	reachedList(w, r)
}

// A variable status every resolvable caller fills with a non-2xx constant.
func conflictQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeErrStatus(w, http.StatusConflict, "taken")
}

func writeErrStatus(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	w.Write([]byte(msg))
}

// A 204 carries no body even when a write follows it.
func noContentBodyQuiet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	w.WriteHeader(http.StatusNoContent)
	w.Write([]byte("ignored"))
}

// A non-2xx status passed down a plain call keeps the shared writer quiet on that path.
func statusHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := requireUser(w, r); !ok {
		writeStatusErr(w, http.StatusNotFound)
		return
	}
	writeStatusJSON(w, http.StatusOK, "rows")
}

func writeStatusErr(w http.ResponseWriter, status int) {
	if status < 400 {
		status = http.StatusInternalServerError
	}
	writeStatusJSON(w, status, "error")
}

func writeStatusJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func openStatusErr(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeStatusErr(w, http.StatusConflict)
}

// A status reassigned to 2xx on the path does not stay quiet.
func flipHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeFlipJSON(w, http.StatusOK, "rows")
	writeFlip(w, http.StatusNotFound)
}

func writeFlip(w http.ResponseWriter, status int) {
	if status == http.StatusConflict {
		status = http.StatusOK
	}
	writeFlipJSON(w, status, "error")
}

func writeFlipJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)        // want `2xx response for a resolved principal`
	json.NewEncoder(w).Encode(v) // want `2xx response for a resolved principal`
}

func openFlip(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeFlip(w, http.StatusConflict)
}

// A header pass-through helper stays quiet when a resolving handler calls it.
func openReplay(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	writeStored(w, storedResponse())
}

func writeStored(w http.ResponseWriter, replay stored) {
	maps.Copy(w.Header(), replay.Header)
	w.WriteHeader(replay.Status)
	_, _ = w.Write(replay.Body)
}
