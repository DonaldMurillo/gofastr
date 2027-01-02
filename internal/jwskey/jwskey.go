// Package jwskey holds shared public-JWK, RFC 7638 thumbprint, and ECDSA
// ASN.1-to-JOSE signature helpers used by A2A Agent Card signing and
// W3C did:web / AI Catalog did-web-v1 signing.
package jwskey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"fmt"
	"math/big"

	"github.com/DonaldMurillo/gofastr/core/jcs"
)

// PublicKeyToJWK converts an ECDSA (P-256, P-384, P-521) or Ed25519 public key
// into its public-only JWK map (without private parameters), returning the JWS
// algorithm name ("ES256", "ES384", "ES512", or "EdDSA") and coordinate byte size.
func PublicKeyToJWK(pub crypto.PublicKey) (jwk map[string]any, alg string, coordSize int, err error) {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if k == nil || k.Curve == nil {
			return nil, "", 0, fmt.Errorf("EC key has no curve (want P-256, P-384, or P-521)")
		}
		var crv string
		switch k.Curve {
		case elliptic.P256():
			crv, alg, coordSize = "P-256", "ES256", 32
		case elliptic.P384():
			crv, alg, coordSize = "P-384", "ES384", 48
		case elliptic.P521():
			crv, alg, coordSize = "P-521", "ES512", 66
		default:
			return nil, "", 0, fmt.Errorf("unsupported EC curve %s (want P-256, P-384, or P-521)", k.Curve.Params().Name)
		}
		if k.X == nil || k.Y == nil {
			return nil, "", 0, fmt.Errorf("EC public key has nil coordinates")
		}
		if _, err := k.ECDH(); err != nil {
			return nil, "", 0, fmt.Errorf("EC public key is not a valid point on %s: %w", crv, err)
		}
		xb, yb := make([]byte, coordSize), make([]byte, coordSize)
		k.X.FillBytes(xb)
		k.Y.FillBytes(yb)
		return map[string]any{
			"kty": "EC",
			"crv": crv,
			"x":   base64.RawURLEncoding.EncodeToString(xb),
			"y":   base64.RawURLEncoding.EncodeToString(yb),
		}, alg, coordSize, nil
	case ed25519.PublicKey:
		if len(k) != ed25519.PublicKeySize {
			return nil, "", 0, fmt.Errorf("invalid Ed25519 public key length %d", len(k))
		}
		return map[string]any{
			"kty": "OKP",
			"crv": "Ed25519",
			"x":   base64.RawURLEncoding.EncodeToString(k),
		}, "EdDSA", ed25519.PublicKeySize, nil
	default:
		return nil, "", 0, fmt.Errorf("unsupported key type %T (want *ecdsa.PublicKey or ed25519.PublicKey)", pub)
	}
}

// Thumbprint computes the RFC 7638 SHA-256 JWK thumbprint (base64url, unpadded)
// of an EC or OKP public JWK map.
func Thumbprint(pub map[string]any) string {
	members := map[string]any{"crv": pub["crv"], "kty": pub["kty"], "x": pub["x"]}
	if pub["kty"] == "EC" {
		members["y"] = pub["y"]
	}
	canonical, err := jcs.Canonicalize(members)
	if err != nil {
		panic(fmt.Sprintf("jwskey: canonicalizing JWK thumbprint: %v", err))
	}
	sum := sha256.Sum256(canonical)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ECDSADERToJOSE decodes an ASN.1 DER ECDSA signature into fixed-width JOSE
// r||s bytes for curve, rejecting trailing bytes and out-of-range R or S values.
func ECDSADERToJOSE(der []byte, curve elliptic.Curve) ([]byte, error) {
	if curve == nil {
		return nil, fmt.Errorf("ECDSA curve is nil")
	}
	var rs struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &rs)
	if err != nil {
		return nil, fmt.Errorf("decoding ECDSA signature: %w", err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("ECDSA signature has %d trailing byte(s)", len(rest))
	}
	n := curve.Params().N
	if rs.R == nil || rs.S == nil || rs.R.Sign() <= 0 || rs.S.Sign() <= 0 || rs.R.Cmp(n) >= 0 || rs.S.Cmp(n) >= 0 {
		return nil, fmt.Errorf("ECDSA signature R/S out of curve order range")
	}
	size := (curve.Params().BitSize + 7) / 8
	jose := make([]byte, 2*size)
	rs.R.FillBytes(jose[:size])
	rs.S.FillBytes(jose[size:])
	return jose, nil
}
