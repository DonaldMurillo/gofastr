package uihost

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/internal/jwskey"
)

// AgentCardSigningKey is one key that signs the agent card; each key adds
// one signature to the card and one JWK to /.well-known/jwks.json.
type AgentCardSigningKey struct {
	KeyID  string        // the JWS and JWKS kid; empty means the RFC 7638 thumbprint
	Signer crypto.Signer // *ecdsa.PrivateKey on P-256, P-384 or P-521, or ed25519.PrivateKey
}

type agentCardSigning struct {
	keys    []resolvedSigningKey
	jwksURL string
}

type resolvedSigningKey struct {
	alg    string
	kid    string
	signer crypto.Signer
	jwk    map[string]any
}

const jwksPath = "/.well-known/jwks.json"

func resolveSigningKeys(keys []AgentCardSigningKey) ([]resolvedSigningKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	out := make([]resolvedSigningKey, 0, len(keys))
	seen := map[string]bool{}
	for i, k := range keys {
		if k.Signer == nil {
			return nil, fmt.Errorf("uihost: agent card SigningKeys[%d]: Signer is nil", i)
		}
		rk, err := resolveSigningKey(k)
		if err != nil {
			return nil, fmt.Errorf("uihost: agent card SigningKeys[%d]: %w", i, err)
		}
		if seen[rk.kid] {
			return nil, fmt.Errorf("uihost: agent card SigningKeys[%d]: duplicate kid %q", i, rk.kid)
		}
		seen[rk.kid] = true
		out = append(out, rk)
	}
	return out, nil
}

func resolveSigningKey(k AgentCardSigningKey) (resolvedSigningKey, error) {
	jwk, alg, _, err := jwskey.PublicKeyToJWK(k.Signer.Public())
	if err != nil {
		if k.KeyID != "" {
			return resolvedSigningKey{}, fmt.Errorf("key %q: %w", k.KeyID, err)
		}
		return resolvedSigningKey{}, err
	}
	kid := k.KeyID
	if kid == "" {
		kid = jwskey.Thumbprint(jwk)
	}
	jwk["kid"], jwk["alg"], jwk["use"] = kid, alg, "sig"
	return resolvedSigningKey{alg: alg, kid: kid, signer: k.Signer, jwk: jwk}, nil
}

func base64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signAgentCard(doc map[string]any, signing *agentCardSigning) ([]map[string]any, error) {
	payload, err := jcs.Canonicalize(doc)
	if err != nil {
		return nil, fmt.Errorf("canonicalizing agent card: %w", err)
	}
	payloadB64 := base64URL(payload)
	sigs := make([]map[string]any, 0, len(signing.keys))
	for _, key := range signing.keys {
		headerJSON, err := jcs.Canonicalize(map[string]string{"alg": key.alg, "typ": "JOSE", "kid": key.kid, "jku": signing.jwksURL})
		if err != nil {
			return nil, fmt.Errorf("canonicalizing JWS header: %w", err)
		}
		protected := base64URL(headerJSON)
		sig, err := signJWSInput(key, []byte(protected+"."+payloadB64))
		if err != nil {
			return nil, fmt.Errorf("signing agent card with kid %q: %w", key.kid, err)
		}
		sigs = append(sigs, map[string]any{"protected": protected, "signature": base64URL(sig)})
	}
	return sigs, nil
}

func signJWSInput(key resolvedSigningKey, input []byte) ([]byte, error) {
	switch pub := key.signer.Public().(type) {
	case *ecdsa.PublicKey:
		var digest []byte
		var hash crypto.Hash
		switch key.alg {
		case "ES256":
			sum := sha256.Sum256(input)
			digest, hash = sum[:], crypto.SHA256
		case "ES384":
			sum := sha512.Sum384(input)
			digest, hash = sum[:], crypto.SHA384
		case "ES512":
			sum := sha512.Sum512(input)
			digest, hash = sum[:], crypto.SHA512
		default:
			return nil, fmt.Errorf("internal: alg %q on EC key", key.alg)
		}
		der, err := key.signer.Sign(rand.Reader, digest, hash)
		if err != nil {
			return nil, err
		}
		return jwskey.ECDSADERToJOSE(der, pub.Curve)
	case ed25519.PublicKey:
		return key.signer.Sign(rand.Reader, input, crypto.Hash(0))
	default:
		return nil, fmt.Errorf("internal: unvalidated key type %T", pub)
	}
}

func (ds *UIHost) handleJWKS(w http.ResponseWriter, req *http.Request) {
	if ds.agentReady == nil || ds.agentReady.signing == nil {
		http.NotFound(w, req)
		return
	}
	keys := make([]map[string]any, 0, len(ds.agentReady.signing.keys))
	for _, k := range ds.agentReady.signing.keys {
		keys = append(keys, k.jwk)
	}
	b, err := json.MarshalIndent(map[string]any{"keys": keys}, "", "  ")
	if err != nil {
		slog.Warn("uihost: encode JWK set", "error", err)
		writeInternalErr(w, req)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeBytes(w, "application/jwk-set+json", "no-cache", append(b, '\n'))
}

func (ds *UIHost) pinnedBaseURL() string {
	if ds.agentReady != nil && ds.agentReady.baseURL != "" {
		return strings.TrimRight(ds.agentReady.baseURL, "/")
	}
	if ds.sitemapConfig != nil && ds.sitemapConfig.BaseURL != "" {
		return strings.TrimRight(ds.sitemapConfig.BaseURL, "/")
	}
	return ""
}
