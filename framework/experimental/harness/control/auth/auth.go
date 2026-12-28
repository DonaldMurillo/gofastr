// Package auth signs, verifies and issues HMAC capability tokens for the harness control plane.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Claims is the token claim set.
type Claims struct {
	Ver            int                   `json:"ver"`
	JTI            ids.JTI               `json:"jti"`
	Sessions       []ids.SessionID       `json:"sessions,omitempty"`
	Commands       []string              `json:"commands,omitempty"`
	IdentityClass  control.IdentityClass `json:"identity_class"`
	NotBefore      int64                 `json:"nbf,omitempty"`
	ExpiresAt      int64                 `json:"exp"`
	CanMint        bool                  `json:"can_mint"`
	CriticalClaims []string              `json:"critical_claims,omitempty"`
}

const (
	// VerCurrent is the claim set version this binary issues and the only one it verifies.
	VerCurrent = 1
	defaultTTL = 24 * time.Hour
)

var (
	ErrCommandScope     = errors.New("token is not scoped for command")
	ErrSessionScope     = errors.New("token is not scoped for session")
	knownCriticalClaims = []string{"sessions", "commands", "identity_class", "exp", "nbf", "can_mint"}
)

// AllowsCommand reports whether the token may send the command kind; an empty Commands allows any.
func (c Claims) AllowsCommand(kind string) bool {
	return len(c.Commands) == 0 || slices.Contains(c.Commands, kind)
}

// AllowsSession reports whether the token may drive the session; an empty Sessions allows any.
func (c Claims) AllowsSession(s ids.SessionID) bool {
	return len(c.Sessions) == 0 || slices.Contains(c.Sessions, s)
}

// Expired reports whether the token is past its exp at the given time.
func (c Claims) Expired(now time.Time) bool { return now.Unix() >= c.ExpiresAt }

func (c Claims) withDefaults(now time.Time) Claims {
	if c.Ver == 0 {
		c.Ver = VerCurrent
	}
	if c.JTI == "" {
		c.JTI = ids.NewJTI()
	}
	if c.ExpiresAt == 0 {
		c.ExpiresAt = now.Add(defaultTTL).Unix()
	}
	return c
}

// Authorize refuses a command kind or session the token does not allow; empty skips that check.
func (c Claims) Authorize(kind string, sess ids.SessionID) error {
	if kind != "" && !c.AllowsCommand(kind) {
		return fmt.Errorf("%w %s", ErrCommandScope, kind)
	}
	if sess != "" && !c.AllowsSession(sess) {
		return fmt.Errorf("%w %s", ErrSessionScope, sess)
	}
	return nil
}

// Encoder signs and verifies claim sets under one HMAC secret.
type Encoder struct{ secret []byte }

// NewEncoder returns an Encoder over a copy of secret; it panics on a secret under 32 bytes.
func NewEncoder(secret []byte) *Encoder {
	if len(secret) < 32 {
		panic("auth: secret must be at least 32 bytes")
	}
	return &Encoder{secret: slices.Clone(secret)}
}

func GenerateSecret() ([]byte, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	return b, err
}

// Encode fills a zero Ver, JTI and exp (24h) and returns the `<payload>.<signature>` token.
func (e *Encoder) Encode(c Claims) (string, error) {
	body, err := json.Marshal(c.withDefaults(time.Now()))
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + e.sign(payload), nil
}

// Decode checks the signature, the version and the critical claims and returns the claim set.
func (e *Encoder) Decode(token string) (Claims, error) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok || strings.Contains(sig, ".") {
		return Claims{}, errors.New("auth: malformed token")
	}
	if !hmac.Equal([]byte(sig), []byte(e.sign(payload))) {
		return Claims{}, errors.New("auth: signature mismatch")
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return Claims{}, fmt.Errorf("auth: decode body: %w", err)
	}
	var c Claims
	if err := json.Unmarshal(body, &c); err != nil {
		return Claims{}, fmt.Errorf("auth: parse claims: %w", err)
	}
	if c.Ver != VerCurrent {
		return Claims{}, fmt.Errorf("auth: token ver %d not supported (current %d)", c.Ver, VerCurrent)
	}
	for _, cc := range c.CriticalClaims {
		if !slices.Contains(knownCriticalClaims, cc) {
			return Claims{}, fmt.Errorf("auth: unknown critical claim %q", cc)
		}
	}
	return c, nil
}

func (e *Encoder) sign(payload string) string {
	m := hmac.New(sha256.New, e.secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// RevocationList is a concurrency-safe in-memory set of revoked JTIs.
type RevocationList struct {
	mu      sync.RWMutex
	revoked map[ids.JTI]int64
}

func NewRevocationList() *RevocationList { return &RevocationList{revoked: map[ids.JTI]int64{}} }
func (r *RevocationList) Revoke(jti ids.JTI) {
	r.mu.Lock()
	r.revoked[jti] = time.Now().Unix()
	r.mu.Unlock()
}
func (r *RevocationList) IsRevoked(jti ids.JTI) bool {
	r.mu.RLock()
	_, ok := r.revoked[jti]
	r.mu.RUnlock()
	return ok
}

// Snapshot returns a copy of the revocation set, JTI to revoke time in Unix seconds.
func (r *RevocationList) Snapshot() map[ids.JTI]int64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.revoked)
}

// Verify decodes token and refuses it before nbf, at or after exp, or once its JTI is revoked.
func Verify(enc *Encoder, rl *RevocationList, token string, now time.Time) (Claims, error) {
	c, err := enc.Decode(token)
	if err != nil {
		return Claims{}, err
	}
	if c.NotBefore > 0 && now.Unix() < c.NotBefore {
		return Claims{}, errors.New("auth: token not yet valid")
	}
	if c.Expired(now) {
		return Claims{}, &ExpiredError{ExpAt: time.Unix(c.ExpiresAt, 0)}
	}
	if rl != nil && rl.IsRevoked(c.JTI) {
		return Claims{}, &RevokedError{JTI: c.JTI}
	}
	return c, nil
}

// ExpiredError matches control.ReasonTokenExpired on the wire.
type ExpiredError struct{ ExpAt time.Time }

// RevokedError matches control.ReasonTokenRevoked on the wire.
type RevokedError struct{ JTI ids.JTI }

func (e *ExpiredError) Error() string {
	return "auth: token expired at " + e.ExpAt.Format(time.RFC3339)
}
func (e *RevokedError) Error() string { return "auth: token " + string(e.JTI) + " revoked" }
