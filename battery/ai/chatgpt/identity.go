package chatgpt

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/core/jcs"
)

type identity struct {
	Iss, Sub, Azp, Nonce, Email string
	Aud                         json.RawMessage
	Exp, Iat, Nbf               int64
}

func decodeSegment(part string, target any) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(part)
	if err != nil {
		return false
	}
	if _, err = jcs.CanonicalizeJSON(raw); err != nil {
		return false
	}
	return json.Unmarshal(raw, target) == nil
}
func (s *Session) verify(ctx context.Context, keys, token, client, nonce string) (identity, error) {
	var empty, id identity
	parts := strings.Split(token, ".")
	var h struct {
		Alg, Kid string
		Crit     json.RawMessage
	}
	if len(parts) != 3 || !decodeSegment(parts[0], &h) || h.Alg != "RS256" || h.Kid == "" || h.Crit != nil {
		return empty, ai.ErrUnauthorized
	}
	key, err := s.signingKey(ctx, keys, h.Kid)
	if err != nil {
		return empty, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if key == nil || key.N.BitLen() < 2048 || err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil || !decodeSegment(parts[1], &id) {
		return empty, ai.ErrUnauthorized
	}
	return id.validate(client, nonce)
}
func (s *Session) signingKey(ctx context.Context, keys, kid string) (*rsa.PublicKey, error) {
	var set struct {
		Keys []struct{ Kty, Kid, Alg, Use, N, E string }
	}
	if err := s.request(ctx, keys, nil, &set); err != nil {
		return nil, err
	}
	var key *rsa.PublicKey
	for _, k := range set.Keys {
		if k.Kid != kid {
			continue
		}
		if key != nil || k.Kty != "RSA" || !allowed(k.Use, "sig") || !allowed(k.Alg, "RS256") || k.E != "AQAB" {
			return nil, ai.ErrUnauthorized
		}
		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil || len(n) > 1024 {
			return nil, ai.ErrUnauthorized
		}
		modulus := new(big.Int).SetBytes(n)
		if modulus.BitLen() > 8192 {
			return nil, ai.ErrUnauthorized
		}
		key = &rsa.PublicKey{N: modulus, E: 65537}
	}
	return key, nil
}
func (id identity) validate(client, nonce string) (identity, error) {
	var empty identity
	now := time.Now().Unix()
	if id.Iss != issuer || id.Exp <= now || id.Iat <= 0 || id.Iat > now+5 || id.Exp <= id.Iat || id.Nbf > now+5 || id.Sub == "" || nonce != "" && subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(nonce)) != 1 || id.Azp != "" && id.Azp != client {
		return empty, ai.ErrUnauthorized
	}
	var one string
	var many []string
	if json.Unmarshal(id.Aud, &one) == nil && one == client || json.Unmarshal(id.Aud, &many) == nil && len(many) == 1 && many[0] == client {
		return id, nil
	}
	return empty, ai.ErrUnauthorized
}
func allowed(actual, want string) bool { return actual == "" || actual == want }
