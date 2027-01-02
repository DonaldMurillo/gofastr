package framework

import (
	"cmp"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/internal/jwskey"
)

// W3C DID Web and AI Catalog did-web-v1 signing constants.
const (
	DIDWebPath              = "/.well-known/did.json"
	DIDWebMediaType         = "application/did+ld+json"
	ARDProfileDIDWebV1      = "did-web-v1"
	ARDCatalogJWSType       = "ai-catalog+jws"
	ARDTrustManifestJWSType = "ai-catalog-trust-manifest+jws"
)

// DIDWebConfig configures /.well-known/did.json (W3C DID Core v1.0 / did:web).
type DIDWebConfig struct {
	// Domain is the FQDN (or host:port / host%3Aport per W3C did:web §3.1) for
	// did:web:<domain>. Empty derives it from BaseURL (or request Host, falling
	// back to "agent.localhost").
	Domain string
	// Keys lists public verification keys published in verificationMethod and
	// referenced by their Purposes (defaults to ["assertionMethod"]).
	Keys []DIDWebKey
	// AlsoKnownAs lists optional equivalent URIs for the DID subject.
	AlsoKnownAs []string
	// Services lists optional DID service endpoints.
	Services []DIDWebService
}

// DIDWebKey is one public key published in /.well-known/did.json.
type DIDWebKey struct {
	// KeyID is the fragment without '#' (e.g. "assertion-key"). Empty defaults
	// to the RFC 7638 SHA-256 JWK thumbprint.
	KeyID string
	// PublicKey is *ecdsa.PublicKey (P-256, P-384, or P-521) or ed25519.PublicKey.
	PublicKey crypto.PublicKey
	// Purposes lists DID verification relationships authorizing this key.
	// Empty defaults to []string{"assertionMethod"}.
	Purposes []string
}

// DIDWebService is one service endpoint advertised in /.well-known/did.json.
type DIDWebService struct {
	ID              string // fragment ("#ard") or absolute URI
	Type            string // service type (e.g. "AgenticResourceDiscovery")
	ServiceEndpoint any    // root-relative path, absolute URL, or structured JSON endpoint
}

// ARDSigningKey configures AI Catalog did-web-v1 detached JWS signing for
// /.well-known/ai-catalog.json and /.well-known/ard.json. Per the AI Catalog
// did:web Signer Profile, Signer MUST be an ECDSA P-256 (ES256) key, and the
// app MUST pin AppConfig.BaseURL.
type ARDSigningKey struct {
	// KeyID is the DID verification method fragment (without '#'). Empty
	// defaults to the RFC 7638 SHA-256 JWK thumbprint.
	KeyID string
	// Signer is an ECDSA P-256 crypto.Signer (e.g. *ecdsa.PrivateKey).
	Signer crypto.Signer
	// ExpiresAfter, when > 0, sets signature.expiresAt to issuedAt + ExpiresAfter
	// (must be at least 1s so RFC 3339 expiresAt is strictly after issuedAt).
	ExpiresAfter time.Duration
}

type resolvedDIDWeb struct {
	domain      string
	keys        []resolvedDIDKey
	alsoKnownAs []string
	services    []DIDWebService
}

type resolvedDIDKey struct {
	kid      string
	jwk      map[string]any
	purposes []string
}

type resolvedARDSigner struct {
	kid          string
	signer       crypto.Signer
	jwk          map[string]any
	expiresAfter time.Duration
}

var allowedDIDPurposes = map[string]bool{
	"assertionMethod":      true,
	"authentication":       true,
	"capabilityInvocation": true,
	"capabilityDelegation": true,
}

// WithDIDWeb serves a W3C did:web DID Document at /.well-known/did.json.
// Invalid configurations panic at option construction time.
func WithDIDWeb(cfg DIDWebConfig) AppOption {
	resolved := buildResolvedDIDWeb(cfg)
	return func(a *App) { a.didWeb = resolved }
}

func buildResolvedDIDWeb(cfg DIDWebConfig) *resolvedDIDWeb {
	domain := normalizeDIDWebDomain(cfg.Domain)
	if cfg.Domain != "" && domain == "" {
		panic("framework.WithDIDWeb: Domain must be a valid DNS domain name (optional :port)")
	}
	return &resolvedDIDWeb{
		domain:      domain,
		keys:        resolveDIDWebKeys(cfg.Keys),
		alsoKnownAs: validateDIDWebAlsoKnownAs(cfg.AlsoKnownAs),
		services:    resolveDIDWebServices(cfg.Services),
	}
}

func resolveDIDWebKeys(in []DIDWebKey) []resolvedDIDKey {
	seen := map[string]bool{}
	keys := make([]resolvedDIDKey, 0, len(in))
	for i, k := range in {
		rk, err := resolveDIDWebKey(k)
		if err != nil {
			panic(fmt.Sprintf("framework.WithDIDWeb: Keys[%d]: %v", i, err))
		}
		if seen[rk.kid] {
			panic(fmt.Sprintf("framework.WithDIDWeb: Keys[%d]: duplicate KeyID %q", i, rk.kid))
		}
		seen[rk.kid] = true
		keys = append(keys, rk)
	}
	return keys
}

func validateDIDWebAlsoKnownAs(in []string) []string {
	var aka []string
	for i, raw := range in {
		if !isValidAbsoluteURI(raw) {
			panic(fmt.Sprintf("framework.WithDIDWeb: AlsoKnownAs[%d] must be a valid absolute URI", i))
		}
		aka = append(aka, raw)
	}
	return aka
}

func resolveDIDWebServices(in []DIDWebService) []DIDWebService {
	services := make([]DIDWebService, 0, len(in))
	for i, s := range in {
		if !isValidDIDServiceID(s.ID) {
			panic(fmt.Sprintf("framework.WithDIDWeb: Services[%d].ID must be a '#fragment' or absolute URI", i))
		}
		if strings.TrimSpace(s.Type) == "" || s.ServiceEndpoint == nil {
			panic(fmt.Sprintf("framework.WithDIDWeb: Services[%d]: Type and ServiceEndpoint are required", i))
		}
		ep := deepCloneJSONValue(s.ServiceEndpoint)
		if epStr, ok := ep.(string); ok {
			validateWellKnownURL("framework.WithDIDWeb", fmt.Sprintf("Services[%d].ServiceEndpoint", i), epStr)
		} else {
			validateJCSValue(fmt.Sprintf("framework.WithDIDWeb: Services[%d].ServiceEndpoint", i), ep)
		}
		services = append(services, DIDWebService{ID: s.ID, Type: s.Type, ServiceEndpoint: ep})
	}
	return services
}

func isValidDIDKeyID(kid string) bool {
	if kid == "" {
		return false
	}
	for i := 0; i < len(kid); i++ {
		c := kid[i]
		if c <= ' ' || c == 0x7f || c == '#' || c == '?' || c == '/' {
			return false
		}
	}
	_, err := url.PathUnescape(kid)
	return err == nil
}

func isValidDIDServiceID(id string) bool {
	if strings.HasPrefix(id, "#") {
		return isValidDIDKeyID(strings.TrimPrefix(id, "#"))
	}
	if base, frag, hasFrag := strings.Cut(id, "#"); hasFrag {
		return isValidAbsoluteURI(base) && isValidDIDKeyID(frag)
	}
	return isValidAbsoluteURI(id)
}

func isValidAbsoluteURI(raw string) bool {
	if raw == "" || strings.Contains(raw, "#") {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" {
		return false
	}
	if u.Host == "" && u.Opaque == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "javascript", "data", "vbscript", "file":
		return false
	}
	return true
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// normalizeDIDWebDomain validates a DNS host (with optional :port or %3Aport
// per W3C did:web §3.1) and returns its canonical lowercase did:web authority
// (using %3A for non-empty ports), or "" if invalid, localhost, or an IP literal.
func normalizeDIDWebDomain(raw string) string {
	s := strings.ToLower(strings.TrimSuffix(raw, "."))
	if s == "" {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] == 0x7f {
			return ""
		}
	}
	host, port := s, ""
	if h, p, ok := strings.Cut(s, "%3a"); ok {
		host, port = h, p
	} else if h, p, ok := strings.Cut(s, ":"); ok {
		host, port = h, p
	}
	host = strings.TrimSuffix(host, ".")
	if !isStrictDNSName(host) || host == "localhost" || net.ParseIP(host) != nil {
		return ""
	}
	if port != "" {
		pn, err := strconv.Atoi(port)
		if err != nil || pn < 1 || pn > 65535 || strconv.Itoa(pn) != port {
			return ""
		}
		return host + "%3A" + port
	}
	return host
}

// didWebDomainHost extracts the bare DNS hostname (without %3Aport) from a
// normalized did:web domain for use in ARD publisher URNs.
func didWebDomainHost(normalized string) string {
	if h, _, ok := strings.Cut(normalized, "%3A"); ok {
		return h
	}
	return normalized
}

func isStrictDNSName(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	// Reject bare IPv4 literals (all-numeric labels are invalid TLDs anyway).
	allNumeric := true
	for label := range strings.SplitSeq(s, ".") {
		nonDigit, ok := validateDNSLabel(label)
		if !ok {
			return false
		}
		if nonDigit {
			allNumeric = false
		}
	}
	return !allNumeric
}

func validateDNSLabel(label string) (hasNonDigit, ok bool) {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false, false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		isDigit := c >= '0' && c <= '9'
		isAlpha := c >= 'a' && c <= 'z'
		if !isAlpha && !isDigit && c != '-' {
			return false, false
		}
		if !isDigit {
			hasNonDigit = true
		}
	}
	return hasNonDigit, true
}

func resolveDIDWebKey(k DIDWebKey) (resolvedDIDKey, error) {
	if k.PublicKey == nil {
		return resolvedDIDKey{}, fmt.Errorf("PublicKey is nil")
	}
	jwk, alg, _, err := jwskey.PublicKeyToJWK(k.PublicKey)
	if err != nil {
		return resolvedDIDKey{}, err
	}
	kid := k.KeyID
	if kid == "" {
		kid = jwskey.Thumbprint(jwk)
	} else if !isValidDIDKeyID(kid) {
		return resolvedDIDKey{}, fmt.Errorf("KeyID %q must be a non-empty fragment without whitespace, control bytes, '#', '?', '/', or malformed percent escapes", kid)
	}
	purposes := slices.Clone(k.Purposes)
	if len(purposes) == 0 {
		purposes = []string{"assertionMethod"}
	}
	for _, p := range purposes {
		if !allowedDIDPurposes[p] {
			return resolvedDIDKey{}, fmt.Errorf("unsupported purpose %q", p)
		}
	}
	jwk["alg"] = alg
	jwk["use"] = "sig"
	return resolvedDIDKey{kid: kid, jwk: jwk, purposes: purposes}, nil
}

func resolveARDSigningKey(k *ARDSigningKey) (*resolvedARDSigner, error) {
	if k == nil {
		return nil, nil
	}
	if k.Signer == nil {
		return nil, fmt.Errorf("SigningKey.Signer is nil")
	}
	if k.ExpiresAfter < 0 {
		return nil, fmt.Errorf("SigningKey.ExpiresAfter must be non-negative")
	}
	if k.ExpiresAfter > 0 && k.ExpiresAfter < time.Second {
		return nil, fmt.Errorf("SigningKey.ExpiresAfter must be 0 or at least 1s")
	}
	ecPub, ok := k.Signer.Public().(*ecdsa.PublicKey)
	if !ok || ecPub == nil || ecPub.Curve != elliptic.P256() {
		return nil, fmt.Errorf("AI Catalog did-web-v1 requires an ECDSA P-256 (ES256) signer")
	}
	jwk, _, _, err := jwskey.PublicKeyToJWK(ecPub)
	if err != nil {
		return nil, err
	}
	kid := k.KeyID
	if kid == "" {
		kid = jwskey.Thumbprint(jwk)
	} else if !isValidDIDKeyID(kid) {
		return nil, fmt.Errorf("SigningKey.KeyID %q must be a non-empty fragment without whitespace, control bytes, '#', '?', '/', or malformed percent escapes", kid)
	}
	jwk["alg"] = "ES256"
	jwk["use"] = "sig"
	return &resolvedARDSigner{kid: kid, signer: k.Signer, jwk: jwk, expiresAfter: k.ExpiresAfter}, nil
}

func jwksEqual(a, b map[string]any) bool {
	return a["kty"] == b["kty"] && a["crv"] == b["crv"] && a["x"] == b["x"] && a["y"] == b["y"]
}

func didWebBaseAuthority(base string) (host, authority string, loopback bool) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if isLoopbackHost(host) {
		return host, "", true
	}
	hostPort := host
	if p := u.Port(); p != "" && !((strings.EqualFold(u.Scheme, "https") && p == "443") || (strings.EqualFold(u.Scheme, "http") && p == "80")) {
		hostPort += ":" + p
	}
	return host, normalizeDIDWebDomain(hostPort), false
}

func (a *App) validateDIDWebARDConsistency(base string) {
	if a.ardSigner == nil {
		return
	}
	a.validateDIDWebKeyConsistency()
	a.validateDIDWebBaseConsistency(base)
}

func (a *App) validateDIDWebKeyConsistency() {
	if a.didWeb == nil {
		return
	}
	if a.didWeb.domain != "" && a.ard != nil && a.ard.Publisher != "" &&
		didWebDomainHost(a.didWeb.domain) != a.ard.Publisher {
		panic(fmt.Sprintf("framework.WithARD: SigningKey requires ARDConfig.Publisher (%q) to match DIDWebConfig.Domain (%q)", a.ard.Publisher, a.didWeb.domain))
	}
	for _, k := range a.didWeb.keys {
		if k.kid == a.ardSigner.kid && !jwksEqual(k.jwk, a.ardSigner.jwk) {
			panic(fmt.Sprintf("framework.WithDIDWeb: KeyID %q collides with ARDConfig.SigningKey using a different public key", k.kid))
		}
	}
}

func (a *App) validateDIDWebBaseConsistency(base string) {
	baseHost, baseAuthority, loopback := didWebBaseAuthority(base)
	if loopback {
		return
	}
	if baseAuthority == "" {
		panic(fmt.Sprintf("framework.WithARD: SigningKey requires AppConfig.BaseURL host %q to be a valid DNS domain for did:web", baseHost))
	}
	if resolved := a.didWebDomain(base); resolved != baseAuthority {
		panic(fmt.Sprintf("framework.WithARD: SigningKey requires did:web authority %q to match AppConfig.BaseURL authority %q", resolved, baseAuthority))
	}
}

func (a *App) mountDIDWeb() {
	if a.didWeb == nil && (a.ard == nil || a.ardSigner == nil) {
		return
	}
	if a.didWebMounted {
		return
	}
	a.didWebMounted = true
	a.router.Get(DIDWebPath, http.HandlerFunc(a.handleDIDWeb))
}

// didWebDomain returns the canonical W3C did:web authority (domain or
// domain%3Aport) shared by /.well-known/did.json and ARD did-web-v1 signatures.
func (a *App) didWebDomain(base string) string {
	if a.didWeb != nil && a.didWeb.domain != "" {
		return a.didWeb.domain
	}
	baseHost, baseAuthority, _ := didWebBaseAuthority(base)
	if a.ard != nil && a.ard.Publisher != "" {
		if baseAuthority != "" && baseHost == a.ard.Publisher {
			return baseAuthority
		}
		return a.ard.Publisher
	}
	if baseAuthority != "" {
		return baseAuthority
	}
	return "agent.localhost"
}

type didKeyCollector struct {
	did     string
	methods []map[string]any
	rels    map[string][]string
	seenRel map[string]map[string]bool
	seenKID map[string]bool
}

func newDIDKeyCollector(did string) *didKeyCollector {
	return &didKeyCollector{
		did:     did,
		rels:    map[string][]string{},
		seenRel: map[string]map[string]bool{},
		seenKID: map[string]bool{},
	}
}

func (c *didKeyCollector) addPurposes(fullID string, purposes []string) {
	for _, p := range purposes {
		if c.seenRel[p] == nil {
			c.seenRel[p] = map[string]bool{}
		}
		if !c.seenRel[p][fullID] {
			c.seenRel[p][fullID] = true
			c.rels[p] = append(c.rels[p], fullID)
		}
	}
}

func (c *didKeyCollector) addKey(rk resolvedDIDKey) {
	fullID := c.did + "#" + rk.kid
	if !c.seenKID[rk.kid] {
		c.seenKID[rk.kid] = true
		c.methods = append(c.methods, map[string]any{
			"id":           fullID,
			"type":         "JsonWebKey2020",
			"controller":   c.did,
			"publicKeyJwk": deepCloneJSONMap(rk.jwk),
		})
	}
	c.addPurposes(fullID, rk.purposes)
}

func (c *didKeyCollector) writeTo(doc map[string]any) {
	if len(c.methods) == 0 {
		return
	}
	doc["verificationMethod"] = c.methods
	for _, relName := range []string{"assertionMethod", "authentication", "capabilityInvocation", "capabilityDelegation"} {
		if ids := c.rels[relName]; len(ids) > 0 {
			doc[relName] = ids
		}
	}
}

func buildDIDServices(did, base string, services []DIDWebService) []map[string]any {
	svcs := make([]map[string]any, 0, len(services))
	for _, s := range services {
		id := s.ID
		if strings.HasPrefix(id, "#") {
			id = did + id
		}
		ep := deepCloneJSONValue(s.ServiceEndpoint)
		if epStr, ok := ep.(string); ok {
			ep = resolveCatalogURL(base, epStr)
		}
		svcs = append(svcs, map[string]any{
			"id":              id,
			"type":            s.Type,
			"serviceEndpoint": ep,
		})
	}
	return svcs
}

func (a *App) handleDIDWeb(w http.ResponseWriter, r *http.Request) {
	if a.didWeb == nil && (a.ard == nil || a.ardSigner == nil) {
		http.NotFound(w, r)
		return
	}
	base := a.resolveWellKnownBase(r)
	did := "did:web:" + a.didWebDomain(base)

	doc := map[string]any{
		"@context": []string{
			"https://www.w3.org/ns/did/v1",
			"https://w3id.org/security/suites/jws-2020/v1",
		},
		"id": did,
	}

	keys := newDIDKeyCollector(did)
	if a.ardSigner != nil {
		keys.addKey(resolvedDIDKey{
			kid:      a.ardSigner.kid,
			jwk:      a.ardSigner.jwk,
			purposes: []string{"assertionMethod"},
		})
	}
	if a.didWeb != nil {
		for _, rk := range a.didWeb.keys {
			keys.addKey(rk)
		}
		if len(a.didWeb.alsoKnownAs) > 0 {
			doc["alsoKnownAs"] = slices.Clone(a.didWeb.alsoKnownAs)
		}
		if len(a.didWeb.services) > 0 {
			doc["service"] = buildDIDServices(did, base, a.didWeb.services)
		}
	}
	keys.writeTo(doc)

	w.Header().Set("Content-Type", DIDWebMediaType+"; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	a.writeWellKnownJSON(w, r, doc)
}

// signARDDetachedJWS builds a detached compact JWS (RFC 7515 Appendix F:
// protected..signature) over the RFC 8785 JCS canonical form of payloadObj
// using the AI Catalog did-web-v1 profile (ES256, typ, kid=did#frag).
func signARDDetachedJWS(signer *resolvedARDSigner, did, typ string, payloadObj map[string]any) (string, error) {
	canonical, err := jcs.Canonicalize(payloadObj)
	if err != nil {
		return "", fmt.Errorf("jcs canonicalize signing payload: %w", err)
	}
	header, err := jcs.Canonicalize(map[string]string{
		"alg": "ES256",
		"kid": did + "#" + signer.kid,
		"typ": typ,
	})
	if err != nil {
		return "", fmt.Errorf("jcs canonicalize JWS header: %w", err)
	}
	protected := base64.RawURLEncoding.EncodeToString(header)
	payloadB64 := base64.RawURLEncoding.EncodeToString(canonical)
	signingInput := []byte(protected + "." + payloadB64)

	sum := sha256.Sum256(signingInput)
	der, err := signer.signer.Sign(rand.Reader, sum[:], crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("sign ES256: %w", err)
	}
	joseSig, err := jwskey.ECDSADERToJOSE(der, elliptic.P256())
	if err != nil {
		return "", err
	}
	return protected + ".." + base64.RawURLEncoding.EncodeToString(joseSig), nil
}

func (a *App) buildSignedPublisherManifest(e ARDEntry, pub, did string, now time.Time, includeExpiry bool) (*ARDTrustManifest, error) {
	if a.ardSigner == nil {
		return nil, nil
	}
	entryPub, ok := ardURNPublisher(e.Identifier)
	if !ok || entryPub != pub {
		return nil, nil
	}
	if e.URL == "" && e.Digest == "" {
		return nil, nil
	}
	for _, existing := range e.TrustManifests {
		if existing.Contributor == did {
			return nil, nil
		}
	}
	subj := &ARDTrustSubject{
		Identifier: e.Identifier,
		Type:       e.Type,
		Digest:     e.Digest,
		URL:        e.URL,
		Version:    e.Version,
	}
	sigMeta := map[string]any{
		"signer":   did,
		"profile":  ARDProfileDIDWebV1,
		"issuedAt": now.Format(time.RFC3339),
	}
	var expiresAt string
	if includeExpiry && a.ardSigner.expiresAfter > 0 {
		expiresAt = now.Add(a.ardSigner.expiresAfter).Format(time.RFC3339)
		sigMeta["expiresAt"] = expiresAt
	}
	payload := map[string]any{
		"contributor": did,
		"subject":     subj,
		"signature":   sigMeta,
	}
	jws, err := signARDDetachedJWS(a.ardSigner, did, ARDTrustManifestJWSType, payload)
	if err != nil {
		slog.Warn("ard: publisher trust manifest signing failed", "identifier", e.Identifier, "error", err)
		return nil, err
	}
	return &ARDTrustManifest{
		Contributor: did,
		Subject:     subj,
		Signature: &ARDSignature{
			Signer:    did,
			Profile:   ARDProfileDIDWebV1,
			IssuedAt:  now.Format(time.RFC3339),
			ExpiresAt: expiresAt,
			JWS:       jws,
		},
	}, nil
}

func (a *App) signARDCatalogDocument(doc map[string]any, base string, now time.Time, includeExpiry bool) error {
	if a.ardSigner == nil {
		return nil
	}
	did := "did:web:" + a.didWebDomain(base)
	if _, hasHost := doc["host"]; !hasHost {
		doc["host"] = ARDHost{
			DisplayName: cmp.Or(a.Config.Name, a.ardPublisherDomain(base)),
			Identifier:  did,
		}
	}
	sigMeta := map[string]any{
		"signer":   did,
		"profile":  ARDProfileDIDWebV1,
		"issuedAt": now.Format(time.RFC3339),
	}
	var expiresAt string
	if includeExpiry && a.ardSigner.expiresAfter > 0 {
		expiresAt = now.Add(a.ardSigner.expiresAfter).Format(time.RFC3339)
		sigMeta["expiresAt"] = expiresAt
	}
	signingDoc := make(map[string]any, len(doc)+1)
	for k, v := range doc {
		if k == "additionalSignatures" {
			continue
		}
		signingDoc[k] = v
	}
	signingDoc["signature"] = sigMeta
	jws, err := signARDDetachedJWS(a.ardSigner, did, ARDCatalogJWSType, signingDoc)
	if err != nil {
		slog.Warn("ard: catalog signing failed", "error", err)
		return err
	}
	doc["signature"] = ARDSignature{
		Signer:    did,
		Profile:   ARDProfileDIDWebV1,
		IssuedAt:  now.Format(time.RFC3339),
		ExpiresAt: expiresAt,
		JWS:       jws,
	}
	return nil
}
