// Package chatgpt implements a local, single-profile ChatGPT plan adapter.
// A Session is not an application identity or a server-side OAuth plugin.
package chatgpt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/battery/ai/internal/responses"
)

// Host owns a single exclusive OS-protected slot bound to an application,
// principal and workspace. Read returns nil, nil only on first use.
type Host interface {
	HostID() string
	Read() ([]byte, error)
	Write([]byte) error
	OpenBrowser(context.Context, string) error
}
type record struct {
	HostID, Client, Subject, Email, Access, Refresh string
	Expires, RefreshAfter                           int64
}

// Status contains only fields safe for the current owner's settings view.
type Status struct {
	Connected bool
	Email     string
}

// Session serializes browser approval, token rotation, inference and unlink.
type Session struct {
	name    string
	host    Host
	gate    chan struct{}
	record  record
	api     responses.Client
	blocked bool
}

func (*Session) String() string   { return "ChatGPT plan" }
func (*Session) GoString() string { return "ChatGPT plan" }

// New opens a trusted local host. Create exactly one session per slot.
func New(name string, h Host) (*Session, error) {
	if name == "" || h == nil || h.HostID() == "" {
		return nil, ai.ErrInvalid
	}
	s := &Session{name: name, host: h, gate: make(chan struct{}, 1)}
	raw, err := h.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ai.ErrUnavailable, err)
	}
	if raw == nil {
		if err = s.save(record{HostID: h.HostID()}); err != nil {
			return nil, err
		}
	} else if json.Unmarshal(raw, &s.record) != nil || s.record.HostID != h.HostID() || s.record.Client != "" && !clientID.MatchString(s.record.Client) || s.record.Access != "" && (s.record.Subject == "" || s.record.Client == "" || s.record.Refresh == "") {
		return nil, ai.ErrUnavailable
	}
	return s, nil
}
func (s *Session) save(r record) error {
	data, err := json.Marshal(r)
	if err == nil {
		err = s.host.Write(data)
	}
	if err != nil {
		s.blocked = true
		return fmt.Errorf("%w: %w", ai.ErrUnavailable, err)
	}
	s.record = r
	s.blocked = false
	return nil
}
func (s *Session) lock(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Session) unlock() { <-s.gate }

func (s *Session) Status(ctx context.Context) (Status, error) {
	if err := s.lock(ctx); err != nil {
		return Status{}, err
	}
	defer s.unlock()
	if s.blocked {
		return Status{}, ai.ErrUnavailable
	}
	return Status{Connected: s.record.Access != "", Email: s.record.Email}, nil
}

func (s *Session) Connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	if s.blocked || s.record.Access != "" {
		return ai.ErrUnavailable
	}
	d, err := s.discover(ctx)
	if err != nil {
		return err
	}
	form, err := s.authorize(ctx, d)
	if err != nil {
		return err
	}
	if s.record.Client == "" {
		r := s.record
		r.Client = form.Get("client_id")
		if err := s.save(r); err != nil {
			return err
		}
	}
	nonce := form.Get("nonce")
	form.Del("nonce")
	return s.exchange(ctx, d, form, nonce, s.record)
}

func (s *Session) exchange(ctx context.Context, d discovery, form url.Values, nonce string, r record) error {
	var t tokens
	err := s.request(ctx, d.Token, form, &t)
	if err != nil {
		return err
	}
	if err := t.validate(nonce != ""); err != nil {
		return err
	}
	r.Client = form.Get("client_id")
	if nonce != "" || t.ID != "" {
		id, err := s.verify(ctx, d.Keys, t.ID, r.Client, nonce)
		if err != nil {
			return err
		}
		if r.Subject != "" && id.Sub != r.Subject {
			return ai.ErrUnauthorized
		}
		r.Subject, r.Email = id.Sub, id.Email
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.Access, r.Refresh, r.Expires = t.Access, t.Refresh, time.Now().Unix()+t.Life
	r.RefreshAfter = int64(t.Earliest)
	return s.save(r)
}

func (s *Session) clear() error {
	r := s.record
	r.Access, r.Refresh, r.Email, r.Expires = "", "", "", 0
	return s.save(r)
}

// Disconnect deletes local tokens first. A subsequent error means remote
// revocation could not be confirmed or the protected write failed.
func (s *Session) Disconnect(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	old := s.record
	if err := s.clear(); err != nil {
		return err
	}
	if old.Refresh == "" {
		return nil
	}
	d, err := s.discover(ctx)
	if err != nil || d.Revoke == "" {
		return ai.ErrUnavailable
	}
	return s.request(ctx, d.Revoke, url.Values{"token": {old.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {old.Client}}, nil)
}

func (s *Session) authorized(ctx context.Context, fn func(string) error) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	if s.blocked || s.record.Access == "" {
		return ai.ErrUnauthorized
	}
	if err := s.refresh(ctx); err != nil {
		return err
	}
	err := fn(s.record.Access)
	if err == ai.ErrUnauthorized {
		r := s.record
		r.Access, r.Expires = "", 0
		if clearErr := s.save(r); clearErr != nil {
			return clearErr
		}
	}
	return err
}

func (s *Session) Models(ctx context.Context) ([]ai.Model, error) {
	var models []ai.Model
	err := s.authorized(ctx, func(token string) error {
		var err error
		models, err = s.api.Models(ctx, token, true)
		return err
	})
	return models, err
}

func (s *Session) Stream(ctx context.Context, q ai.Request, y ai.Yield) error {
	if err := q.Validate(); err != nil {
		return err
	}
	if q.Schema != nil || q.Model == "" || y == nil {
		return ai.ErrUnsupported
	}
	var consumerErr error
	err := s.authorized(ctx, func(token string) error {
		return s.api.Stream(ctx, token, q, func(text string) error {
			if consumerErr = y(text); consumerErr != nil {
				return ai.ErrIncomplete
			}
			return nil
		})
	})
	if consumerErr != nil {
		return consumerErr
	}
	return err
}

func (t tokens) validate(initial bool) error {
	if t.Scope == "" && initial || t.Scope != "" && (!slices.Contains(strings.Fields(t.Scope), "chatgpt.tokens.use.direct") || !slices.Contains(strings.Fields(t.Scope), "resource.invoke")) {
		return ai.ErrUnauthorized
	}
	if !strings.EqualFold(t.Kind, "Bearer") || t.Access == "" || t.Refresh == "" || t.Life <= 0 || t.Life > 31536000 {
		return ai.ErrUnauthorized
	}
	return nil
}

func (s *Session) refresh(ctx context.Context) error {
	now := time.Now().Unix()
	if now >= s.record.Expires && now < s.record.RefreshAfter {
		return ai.ErrUnauthorized
	}
	if now+30 >= s.record.Expires && now >= s.record.RefreshAfter {
		d, err := s.discover(ctx)
		if err != nil {
			return err
		}
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.record.Refresh}, "client_id": {s.record.Client}, "resource": {resource}}
		// Keep the verified identity in memory if rotation omits the ID token.
		previous := s.record
		// Retire the consumed grant before sending it. An uncertain rotation
		// requires fresh consent, even across a process restart.
		if err = s.clear(); err != nil {
			return err
		}
		if err = s.exchange(ctx, d, form, "", previous); err != nil {
			return err
		}
	}
	return nil
}
