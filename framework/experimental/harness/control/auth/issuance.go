package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Channel shows a 6-digit mint confirmation code to the user out of band.
type Channel interface {
	Show(ctx context.Context, code string, desc string) error
}

// Issuer mints tokens after out-of-band confirmation within 60s.
type Issuer struct {
	enc     *Encoder
	channel Channel
	now     func() time.Time
	ttl     time.Duration
	mu      sync.Mutex
	pending map[string]pendingMint
}

type pendingMint struct {
	code    string
	claims  Claims
	expires time.Time
}

var (
	ErrNoChannel    = errors.New("auth: token issuance requires an interactive confirmation channel; mint the token from an interactive harness session and reuse it for headless setups")
	ErrUnknownMint  = errors.New("auth: unknown mint ID")
	ErrCodeMismatch = errors.New("auth: confirmation code mismatch")
	ErrCodeExpired  = errors.New("auth: confirmation code expired (60s window)")
)

// NewIssuer returns an Issuer; with a nil channel every Begin returns ErrNoChannel.
func NewIssuer(enc *Encoder, channel Channel) *Issuer {
	return &Issuer{enc: enc, channel: channel, now: time.Now, ttl: 60 * time.Second, pending: map[string]pendingMint{}}
}
func (i *Issuer) WithClock(now func() time.Time) *Issuer { i.now = now; return i }

// Begin shows a fresh code on the channel and returns the mint ID to pass to Confirm.
func (i *Issuer) Begin(ctx context.Context, claims Claims, desc string) (string, error) {
	if i.channel == nil {
		return "", ErrNoChannel
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	code, mintID, now := fmt.Sprintf("%06d", n.Int64()), string(ids.NewJTI()), i.now()
	i.mu.Lock()
	i.pending[mintID] = pendingMint{code, claims.withDefaults(now), now.Add(i.ttl)}
	i.mu.Unlock()
	if err := i.channel.Show(ctx, code, desc); err != nil {
		i.mu.Lock()
		delete(i.pending, mintID)
		i.mu.Unlock()
		return "", err
	}
	return mintID, nil
}

// Confirm returns the token when code matches; any attempt, right or wrong, ends the mint.
func (i *Issuer) Confirm(mintID, code string) (string, error) {
	i.mu.Lock()
	p, ok := i.pending[mintID]
	delete(i.pending, mintID)
	i.mu.Unlock()
	if !ok {
		return "", ErrUnknownMint
	}
	if i.now().After(p.expires) {
		return "", ErrCodeExpired
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		return "", ErrCodeMismatch
	}
	return i.enc.Encode(p.claims)
}

// IssueDirect encodes claims with no confirmation, for callers already trusted in process.
func (i *Issuer) IssueDirect(claims Claims) (string, error) { return i.enc.Encode(claims) }

// PrintTTYChannel is a Channel that writes the code to W.
type PrintTTYChannel struct {
	W interface{ Write(p []byte) (int, error) }
}

func (c PrintTTYChannel) Show(_ context.Context, code string, desc string) error {
	if c.W == nil {
		return errors.New("auth: PrintTTYChannel has no writer")
	}
	_, err := fmt.Fprintf(c.W, "\n  gofastr harness: confirm token mint %s\n  code: %s\n\n", textsafe.ScrubControlBytes(desc), code)
	return err
}

// ClaimsFor returns 24h claims bound to one session and identity class, with no mint right.
func ClaimsFor(session ids.SessionID, identity control.IdentityClass) Claims {
	return Claims{
		Sessions: []ids.SessionID{session}, IdentityClass: identity,
		CriticalClaims: []string{"sessions", "identity_class"},
	}.withDefaults(time.Now())
}
