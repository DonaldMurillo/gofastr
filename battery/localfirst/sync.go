package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/live"
)

var (
	errOffline   = errors.New("localfirst: the server did not answer")
	errSignedOut = errors.New("localfirst: nobody is signed in on the server")
	errOther     = errors.New("localfirst: another person is signed in on the server")
	errGreet     = errors.New("localfirst: the server does not take this copy for its user's")
)

const (
	maxAnswerBytes = 64 << 20
	callTimeout    = time.Minute
	maxGreetings   = 3
)

func (d *device) sync(ctx context.Context) (err error) {
	select {
	case d.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() {
		<-d.turn
		d.problem.Store(&err)
		if err == nil {
			d.synced.Store(new(time.Now()))
		}
		if err := d.statusChanged.Notify(context.WithoutCancel(ctx), live.Params{}); err != nil {
			d.app.Logger().Warn("localfirst: redraw the sync status", "err", err)
		}
	}()
	last, err := lastChange(ctx, d.app.DB)
	if err != nil {
		return err
	}
	d.tried.Store(last)
	if err := d.alone(ctx, d.meet); err != nil {
		return err
	}
	return d.rounds(ctx)
}

func (d *device) rounds(ctx context.Context) error {
	failed := map[key]bool{}
	for greetings := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := d.round(ctx, failed)
		if errors.Is(err, errGreet) && greetings < maxGreetings {
			greetings++
			if err := d.alone(ctx, d.greet); err != nil {
				return err
			}
			continue
		}
		if err != nil || !more {
			return err
		}
	}
}

// meet settles whose copy this is, asking the server when that is not sure.
func (d *device) meet(ctx context.Context) error {
	s, last := d.now(), d.problem.Load()
	// After a sync that failed, a change made since is best not sent before it
	// is known that the server answers.
	if last != nil && *last == nil && d.csrf.Load() != nil && s.User != nil && !s.Unsure && s.Other == nil {
		return nil
	}
	return d.greet(ctx)
}

func (d *device) endSession(ctx context.Context) error {
	s := d.now()
	if !s.LogOut {
		return nil
	}
	if !d.ended.Load() {
		if err := d.leave(ctx, s.LogOutID); err != nil {
			return err
		}
	}
	d.ended.Store(false)
	return d.change(ctx, func(s *session) { s.LogOut, s.LogOutID = false, "" })
}

func (d *device) whoIs(ctx context.Context) (h hello, err error) {
	status, err := d.call(ctx, http.MethodGet, Path, nil, &h)
	if err != nil {
		return h, err
	}
	if status == http.StatusUnauthorized {
		return hello{SignedOut: true}, nil // the app lets nobody unknown in
	}
	if status != http.StatusOK || (h.User == nil) != h.SignedOut {
		return h, fmt.Errorf("localfirst: the server answered %d when asked who is signed in", status)
	}
	return h, nil
}

func (d *device) greet(ctx context.Context) error {
	if err := d.endSession(ctx); err != nil {
		return err
	}
	s := d.now()
	h, err := d.whoIs(ctx)
	if err != nil {
		return err
	}
	switch {
	case h.User == nil && (s.User == nil || !s.Leaving && s.Other == nil):
		return errors.Join(errSignedOut, d.change(ctx, func(now *session) { now.heard(s, false) }))
	case h.User != nil && s.User == nil:
		return d.adopt(ctx, s, h)
	case h.User != nil && s.User.ID == h.User.ID && s.Tenant == h.Tenant:
		d.csrf.Store(&h.CSRF)
		return d.change(ctx, func(now *session) {
			now.User = h.User
			now.heard(s, true)
		})
	}
	return d.makeWay(ctx, s, h)
}

// adopt makes a copy of nobody's h's person's. asked is the session when the
// server was asked.
func (d *device) adopt(ctx context.Context, asked session, h hello) error {
	if err := d.finishForget(ctx); err != nil {
		return err
	}
	err := d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return d.empty(ctx, tx, func(now *session) {
			now.User, now.Tenant = h.User, h.Tenant
			now.heard(asked, true)
		})
	})
	if err == nil {
		d.csrf.Store(&h.CSRF)
	}
	return err
}

// makeWay hands the browser to h's person or tenant unless changes are unsent.
func (d *device) makeWay(ctx context.Context, asked session, h hello) error {
	d.csrf.Store(nil)
	// No page is the last person's from here on, also when their requests do
	// not end and the copy cannot be emptied.
	if err := d.change(ctx, func(now *session) { now.Unsure = true }); err != nil {
		return err
	}
	err := d.forget(ctx, false, func(*session) {})
	if _, ok := errors.AsType[*unsentError](err); ok {
		other := h.User
		if other == nil {
			other = &person{}
		}
		return errors.Join(errOther, d.change(ctx, func(now *session) {
			now.heard(asked, true)
			now.Other = other
		}))
	}
	if err != nil {
		return err
	}
	if h.User == nil {
		return errors.Join(errSignedOut, d.finishForget(ctx))
	}
	return d.adopt(ctx, asked, h)
}

// leave signs id out on the server and saves nothing more from the moment the
// server hears of it, for its answer has the browser delete what is saved here.
func (d *device) leave(ctx context.Context, id string) error {
	d.leaving.Lock()
	defer d.leaving.Unlock()
	posted, err := d.logOut(ctx, id, "") //gofastr:allow(iounderlock) what would save has to wait for this answer, call limits how long
	if !posted {
		return err
	}
	d.left.Store(true)
	d.ended.Store(err == nil)
	return errors.Join(errSignedOut, err)
}

// logOut ends the session of the person id names, "" for anybody, on the
// server. Once posted, nothing can be saved here, unless keep asks the server
// to leave Clear-Site-Data out.
func (d *device) logOut(ctx context.Context, id, keep string) (posted bool, err error) {
	var status int
	for range 2 {
		h, err := d.whoIs(ctx)
		if err != nil || h.User == nil || id != "" && h.User.ID != id {
			return posted, err
		}
		d.csrf.Store(&h.CSRF)
		status, err = d.call(ctx, http.MethodPost, d.cfg.SignOutPath, struct{}{}, nil, keepHeader, keep)
		d.csrf.Store(nil)
		if err != nil {
			return posted, err
		}
		posted = true
	}
	h, err := d.whoIs(ctx)
	if err == nil && h.User != nil && (id == "" || h.User.ID == id) {
		return false, fmt.Errorf("localfirst: the person is still signed in after %s answered %d", d.cfg.SignOutPath, status)
	}
	return posted, err
}

// round sends what fits one request and stores the answer. more asks for
// another; without it, err also covers what this sync could not do.
func (d *device) round(ctx context.Context, failed map[key]bool) (more bool, err error) {
	out, err := d.collect(ctx, failed)
	if err != nil {
		return false, err
	}
	var in syncResponse
	status, err := d.call(ctx, http.MethodPost, Path, out.req, &in)
	switch {
	case err != nil:
		return false, err
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusConflict:
		return false, errGreet
	case status != http.StatusOK, in.User == nil:
		return false, fmt.Errorf("localfirst: the server refused to sync: %d", status)
	}
	did, err := d.store(ctx, out, in, failed)
	if err != nil || did.more {
		return did.more, err
	}
	if in.Problem != "" {
		return false, fmt.Errorf("localfirst: the server left rows out: %s", in.Problem)
	}
	if len(failed) > 0 {
		return false, fmt.Errorf("localfirst: the server failed to save %d changes", len(failed))
	}
	return false, did.unfit
}

func (d *device) call(ctx context.Context, method, path string, body, into any, header ...string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	req, err := d.request(ctx, method, path, body, header...)
	if err != nil {
		return 0, err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return 0, errors.Join(errOffline, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswerBytes))
	if err != nil {
		return 0, errors.Join(errOffline, err)
	}
	if into == nil || res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		// A captive portal or a proxy's page is not the server.
		return 0, errOffline
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return 0, fmt.Errorf("localfirst: read the server's answer: %w", err)
	}
	return res.StatusCode, nil
}

func (d *device) request(ctx context.Context, method, path string, body any, header ...string) (*http.Request, error) {
	var send io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		send = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.server+path, send)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if body == nil {
		return req, nil
	}
	req.Header.Set("Content-Type", "application/json")
	if token := d.csrf.Load(); token != nil {
		req.Header.Set("X-CSRF-Token", *token)
	}
	return req, nil
}
