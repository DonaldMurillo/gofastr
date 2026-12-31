package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const (
	jwksMaxBody      = 1 << 20 // 1 MiB cap on a JWKS response
	forcedRefetchGap = 5 * time.Minute

	// requestRefetchGap is how often requestKey looks for a kid it does not know.
	requestRefetchGap = 10 * time.Second
	// jwksMaxStale is how long past its TTL requestKey uses a set it could not refresh.
	jwksMaxStale = time.Hour
	// jwksColdRetryBackoff replaces jwksRetryBackoff for requestKey while it has no set it may use.
	jwksColdRetryBackoff = 5 * time.Second
	// jwksKnownKeyWait is how long a request with a usable key waits for a refresh, which may withdraw that key.
	jwksKnownKeyWait = time.Second
	// jwksRequestTimeout bounds a fetch no visitor can cancel.
	jwksRequestTimeout = 10 * time.Second
)

type oidcKey struct {
	kid    string
	issuer string
	alg    string // "RS256" or "ES256"
	rsa    *rsa.PublicKey
	ec     *ecdsa.PublicKey
}

type jwksSet struct {
	byKid map[string]oidcKey
	list  []oidcKey // every usable key (for kid-less lookup)
}

func (s *jwksSet) lookup(kid string) (oidcKey, bool) {
	if kid != "" {
		k, ok := s.byKid[kid]
		return k, ok
	}
	if len(s.list) == 1 {
		return s.list[0], true
	}
	return oidcKey{}, false
}

type jwksCache struct {
	httpClient *http.Client
	ttl        time.Duration
	log        *slog.Logger // requestKey needs it

	mu          sync.Mutex
	set         *jwksSet
	fetchedAt   time.Time
	retryAt     time.Time
	coldRetryAt time.Time // retryAt for requestKey while no key is usable
	gen         uint64
	lastErr     error
	fetchSlot   chan struct{}
	forcedByKid map[string]time.Time

	now     func() time.Time
	waiting func()
}

func (c *jwksCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

const maxForcedKids = 128

const jwksRetryBackoff = time.Minute

var (
	errJWKSFetchBusy  = errors.New("oidc: jwks fetch already in flight")
	errJWKSUnread     = errors.New("oidc: signing keys are unavailable")
	errUnknownJWKSKid = errors.New("oidc: no signing key for the token's kid")
)

func (c *jwksCache) getKey(ctx context.Context, jwksURI, kid string) (oidcKey, error) {
	now := c.clock()
	c.mu.Lock()
	set := c.set
	stale := set == nil || now.Sub(c.fetchedAt) > c.ttl
	backingOff := now.Before(c.retryAt)
	c.mu.Unlock()

	switch {
	case set == nil:
		if err := c.refresh(ctx, jwksURI, true, true); err != nil {
			return oidcKey{}, err
		}
	case stale && !backingOff:
		_ = c.refresh(ctx, jwksURI, false, true)
	}
	c.mu.Lock()
	set = c.set
	c.mu.Unlock()
	if set == nil {
		return oidcKey{}, errors.New("oidc: jwks unavailable")
	}
	if k, ok := set.lookup(kid); ok {
		return k, nil
	}
	c.mu.Lock()
	last, seen := c.forcedByKid[kid]
	force := (!seen || now.Sub(last) >= forcedRefetchGap) && !now.Before(c.retryAt)
	if force {
		if c.forcedByKid == nil || len(c.forcedByKid) >= maxForcedKids {
			c.forcedByKid = make(map[string]time.Time, 8)
		}
		c.forcedByKid[kid] = now
	}
	c.mu.Unlock()
	if force {
		if err := c.refresh(ctx, jwksURI, true, false); err != nil {
			return oidcKey{}, fmt.Errorf("oidc: no signing key found for kid %q", kid)
		}
	} else if c.awaitInFlight(ctx) != nil {
		return oidcKey{}, fmt.Errorf("oidc: no signing key found for kid %q", kid)
	}
	c.mu.Lock()
	set = c.set
	c.mu.Unlock()
	if k, ok := set.lookup(kid); ok {
		return k, nil
	}
	return oidcKey{}, fmt.Errorf("oidc: no signing key found for kid %q", kid)
}

// requestKey is getKey for a token any visitor can send: a kid it does not know costs one fetch per
// requestRefetchGap, whichever kid it is. errJWKSUnread means nobody can tell, errUnknownJWKSKid that the key is not there.
func (c *jwksCache) requestKey(ctx context.Context, jwksURI, kid string) (oidcKey, error) {
	key, known, due := c.heldKey(kid)
	if due {
		c.loadForRequest(ctx, jwksURI, kid, known)
		key, known, due = c.heldKey(kid)
	}
	if known {
		return key, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Still due means the fetch has not ended.
	if due || c.lastErr != nil || ctx.Err() != nil {
		return oidcKey{}, errors.Join(errJWKSUnread, c.lastErr, ctx.Err())
	}
	return oidcKey{}, errUnknownJWKSKid
}

// heldKey looks a key up without fetching. due says a fetch may be made for it now.
func (c *jwksCache) heldKey(kid string) (key oidcKey, known, due bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	age := now.Sub(c.fetchedAt)
	if c.set == nil || age > c.ttl+jwksMaxStale {
		return oidcKey{}, false, !now.Before(c.coldRetryAt)
	}
	gap := requestRefetchGap
	if key, known = c.set.lookup(kid); known {
		gap = c.ttl
	}
	return key, known, age >= gap && !now.Before(c.retryAt)
}

// loadForRequest fetches unless another request just did. The fetch goes on without a visitor who hangs up or whose
// key is known and who waited long enough.
func (c *jwksCache) loadForRequest(ctx context.Context, jwksURI, kid string, known bool) {
	release, err := c.turn(ctx, !known)
	if err != nil {
		return
	}
	if _, _, due := c.heldKey(kid); !due {
		release()
		return
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jwksRequestTimeout)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer release()
		defer cancel()
		set, err := c.fetchRecovered(fetchCtx, jwksURI)
		if err := c.record(fetchCtx, set, err); err != nil {
			c.log.WarnContext(fetchCtx, "auth: signing keys could not be fetched", "reason", err)
		}
	}()
	waitCtx := ctx
	if known {
		short, stop := context.WithTimeout(ctx, jwksKnownKeyWait)
		defer stop()
		waitCtx = short
	}
	select {
	case <-done:
	case <-waitCtx.Done():
	}
}

// fetchRecovered is fetch for a goroutine of its own, where a panic in the app's HTTP client would end the process.
func (c *jwksCache) fetchRecovered(ctx context.Context, jwksURI string) (set *jwksSet, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			textsafe.LogRecovered(ctx, c.log, "auth: jwks fetch panicked", rec, nil)
			set, err = nil, fmt.Errorf("oidc: jwks fetch panicked (%T)", rec)
		}
	}()
	return c.fetch(ctx, jwksURI)
}

func (c *jwksCache) awaitInFlight(ctx context.Context) error {
	release, err := c.turn(ctx, true)
	if err != nil {
		return err
	}
	release()
	return nil
}

// turn admits one fetch at a time; release ends it.
func (c *jwksCache) turn(ctx context.Context, wait bool) (release func(), err error) {
	c.mu.Lock()
	if c.fetchSlot == nil {
		c.fetchSlot = make(chan struct{}, 1)
	}
	slot := c.fetchSlot
	c.mu.Unlock()
	release = func() { <-slot }
	select {
	case slot <- struct{}{}:
		return release, nil
	default:
	}
	if !wait {
		return nil, errJWKSFetchBusy
	}
	if c.waiting != nil {
		c.waiting()
	}
	select {
	case slot <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *jwksCache) refresh(ctx context.Context, jwksURI string, wait, reuse bool) error {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	release, err := c.turn(ctx, wait)
	if err != nil {
		return err
	}
	defer release()

	c.mu.Lock()
	if reuse && c.gen != gen {
		err := c.lastErr
		c.mu.Unlock()
		return err
	}
	c.mu.Unlock()
	set, err := c.fetch(ctx, jwksURI)
	return c.record(ctx, set, err)
}

// record keeps the outcome of a fetch. The caller holds the turn.
func (c *jwksCache) record(ctx context.Context, set *jwksSet, err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return err
		}
		c.gen++
		c.lastErr = err
		now := c.clock()
		c.retryAt, c.coldRetryAt = now.Add(jwksRetryBackoff), now.Add(jwksColdRetryBackoff)
		return err
	}
	c.gen++
	c.lastErr = nil
	c.set = set
	c.fetchedAt = c.clock()
	c.retryAt, c.coldRetryAt = time.Time{}, time.Time{}
	return nil
}

func (c *jwksCache) fetch(ctx context.Context, jwksURI string) (*jwksSet, error) {
	var doc struct {
		Keys []rawJWK `json:"keys"`
	}
	err := getProviderJSON(ctx, c.httpClient, jwksURI, jwksMaxBody, acceptTokenJSON, func(code int) error {
		return fmt.Errorf("oidc: jwks returned %d", code)
	}, &doc)
	if err != nil {
		return nil, err
	}
	return buildJWKSSet(doc.Keys)
}

type rawJWK struct {
	Kty    string `json:"kty"`
	Use    string `json:"use"`
	Kid    string `json:"kid"`
	Alg    string `json:"alg"`
	N      string `json:"n"`
	E      string `json:"e"`
	Crv    string `json:"crv"`
	X      string `json:"x"`
	Y      string `json:"y"`
	Issuer string `json:"issuer"`
}

func buildJWKSSet(keys []rawJWK) (*jwksSet, error) {
	set := &jwksSet{byKid: map[string]oidcKey{}}
	for _, k := range keys {
		pk, ok := parseJWK(k)
		if !ok {
			continue
		}
		pk.issuer = k.Issuer
		set.list = append(set.list, pk)
		if k.Kid != "" {
			set.byKid[k.Kid] = pk
		}
	}
	if len(set.list) == 0 {
		return nil, errors.New("oidc: jwks has no usable signing keys")
	}
	return set, nil
}

func parseJWK(k rawJWK) (oidcKey, bool) {
	if k.Use != "" && k.Use != "sig" {
		return oidcKey{}, false
	}
	switch k.Kty {
	case "RSA":
		if k.Alg != "" && k.Alg != "RS256" {
			return oidcKey{}, false
		}
		pk, err := buildRSAKey(k.N, k.E)
		if err != nil {
			return oidcKey{}, false
		}
		return oidcKey{kid: k.Kid, alg: "RS256", rsa: pk}, true
	case "EC":
		if k.Alg != "" && k.Alg != "ES256" {
			return oidcKey{}, false
		}
		pk, err := buildECKey(k.Crv, k.X, k.Y)
		if err != nil {
			return oidcKey{}, false
		}
		return oidcKey{kid: k.Kid, alg: "ES256", ec: pk}, true
	}
	return oidcKey{}, false
}

func buildRSAKey(nB64, eB64 string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil {
		return nil, err
	}
	n := new(big.Int).SetBytes(nBytes)
	if n.BitLen() < 2048 {
		return nil, fmt.Errorf("oidc: rsa modulus too weak (%d bits)", n.BitLen())
	}
	if n.BitLen() > maxCOSERSABits {
		return nil, fmt.Errorf("oidc: rsa modulus too large (%d bits)", n.BitLen())
	}
	e := new(big.Int).SetBytes(eBytes)
	if !e.IsUint64() || e.BitLen() > 31 {
		return nil, errors.New("oidc: rsa exponent out of range")
	}
	if e.Int64() < 3 || e.Bit(0) == 0 {
		return nil, errors.New("oidc: degenerate rsa exponent")
	}
	return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
}

func buildECKey(crv, xB64, yB64 string) (*ecdsa.PublicKey, error) {
	if crv != "P-256" {
		return nil, fmt.Errorf("oidc: unsupported ec crv %q", crv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(xB64)
	if err != nil {
		return nil, err
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(yB64)
	if err != nil {
		return nil, err
	}
	x := new(big.Int).SetBytes(xBytes)
	y := new(big.Int).SetBytes(yBytes)
	curve := elliptic.P256()
	if !curve.IsOnCurve(x, y) {
		return nil, errors.New("oidc: ec point not on P-256")
	}
	return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
}

// signedJWT is a token nobody has verified yet.
type signedJWT struct {
	header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
		Cat any    `json:"cat"`
	}
	claims                  map[string]any
	signed, payload, rawSig string
}

func decodeJWTPart(part string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	//gofastr:allow(floatnum) claims are read as strings, plus exp/nbf/iat times far below 2^53
	return json.Unmarshal(raw, out)
}

// parseSignedJWT splits a token and reads its header. The claims stay encoded until readClaims.
func parseSignedJWT(token string) (*signedJWT, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("oidc: malformed id_token")
	}
	t := &signedJWT{signed: parts[0] + "." + parts[1], payload: parts[1], rawSig: parts[2]}
	if decodeJWTPart(parts[0], &t.header) != nil {
		return nil, errors.New("oidc: malformed id_token header")
	}
	if alg := t.header.Alg; alg != "RS256" && alg != "ES256" {
		return nil, fmt.Errorf("oidc: id_token alg %q not allowed", alg)
	}
	return t, nil
}

func (t *signedJWT) readClaims() error {
	if decodeJWTPart(t.payload, &t.claims) != nil {
		return errors.New("oidc: malformed id_token payload")
	}
	return nil
}

// verifySignature checks the token against a key of the type its alg needs.
func (t *signedJWT) verifySignature(key oidcKey) error {
	if t.header.Alg == "RS256" && key.rsa == nil {
		return errors.New("oidc: alg/key type mismatch (RS256 token, non-RSA key)")
	}
	if t.header.Alg == "ES256" && key.ec == nil {
		return errors.New("oidc: alg/key type mismatch (ES256 token, non-EC key)")
	}
	sig, err := base64.RawURLEncoding.DecodeString(t.rawSig)
	if err != nil {
		return errors.New("oidc: malformed id_token signature")
	}
	sum := sha256.Sum256([]byte(t.signed))
	if t.header.Alg == "RS256" {
		if rsa.VerifyPKCS1v15(key.rsa, crypto.SHA256, sum[:], sig) != nil {
			return errors.New("oidc: id_token signature verification failed")
		}
		return nil
	}
	if len(sig) != 64 {
		return fmt.Errorf("oidc: es256 signature must be 64 raw bytes, got %d", len(sig))
	}
	if !ecdsa.Verify(key.ec, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return errors.New("oidc: id_token signature verification failed")
	}
	return nil
}

func (p *OIDCProvider) verifyIDToken(ctx context.Context, idToken, jwksURI string) (map[string]any, error) {
	token, err := parseSignedJWT(idToken)
	if err != nil {
		return nil, err
	}
	key, err := p.jwks.getKey(ctx, jwksURI, token.header.Kid)
	if err != nil {
		return nil, err
	}
	if err := token.verifySignature(key); err != nil {
		return nil, err
	}
	if err := token.readClaims(); err != nil {
		return nil, err
	}
	if err := p.verifyClaims(token.claims); err != nil {
		return nil, err
	}
	if err := p.checkKeyIssuer(key, token.claims); err != nil {
		return nil, err
	}
	return token.claims, nil
}

func (p *OIDCProvider) checkKeyIssuer(key oidcKey, claims map[string]any) error {
	if key.issuer == "" || p.tenantTemplate() == "" {
		return nil
	}
	want := normalizeIssuer(key.issuer)
	if strings.Contains(want, tenantPlaceholder) {
		want = strings.Replace(want, tenantPlaceholder, claimString(claims, "tid"), 1)
	}
	if want != normalizeIssuer(claimString(claims, "iss")) {
		return errors.New("oidc: id_token signing key is scoped to another issuer")
	}
	return nil
}
