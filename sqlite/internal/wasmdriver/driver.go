//go:build js

// Package wasmdriver is the database/sql driver for SQLite in an app compiled
// to WebAssembly. The host page or worker runs the official SQLite build
// beside the app (internal/wasmhost), and this driver calls it.
package wasmdriver

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"syscall/js"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/jspromise"
)

// Driver opens connections with modernc.org/sqlite's DSN parameters.
type Driver struct{}

var _ driver.DriverContext = (*Driver)(nil)

func (d *Driver) Open(dsn string) (driver.Conn, error) {
	cfg, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	return cfg.connect(context.Background())
}

func (d *Driver) OpenConnector(dsn string) (driver.Connector, error) {
	cfg, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	return connector{cfg: cfg, driver: d}, nil
}

type connector struct {
	cfg    *config
	driver *Driver
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) { return c.cfg.connect(ctx) }
func (c connector) Driver() driver.Driver                            { return c.driver }

// Error is a SQLite failure with its extended result code.
type Error struct {
	msg  string
	code int
}

func (e *Error) Error() string { return e.msg }

// Code returns the extended SQLite result code.
func (e *Error) Code() int { return e.code }

const (
	codeBusy  = 5
	codeIOErr = 10
)

func isBusy(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.code&0xff == codeBusy
}

func fromJS(v js.Value) *Error {
	if v.Type() != js.TypeObject {
		return &Error{msg: "sqlite: " + v.String(), code: codeIOErr}
	}
	code := codeIOErr
	if c := v.Get("code"); c.Type() == js.TypeNumber {
		code = c.Int()
	}
	return &Error{msg: v.Get("message").String(), code: code}
}

type api struct{ js.Value }

func host() (api, error) {
	if h := js.Global().Get("gofastrHost"); h.Type() == js.TypeObject {
		if s := h.Get("sqlite"); s.Type() == js.TypeObject {
			return api{s}, nil
		}
	}
	return api{}, errors.New("sqlite: this WebAssembly host runs no SQLite; build the app with gofastr build --target browser or --target cloudflare")
}

func (a api) call(name string, args ...any) (v js.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			thrown, ok := r.(js.Error)
			if !ok {
				panic(r)
			}
			err = fromJS(thrown.Value)
		}
	}()
	return a.Call(name, args...), nil
}

// await waits for the promise of a commit, which is settled once what was
// committed is stored. It does not stop for a context: the outcome of a commit
// already made is the only honest answer.
func await(p js.Value) error {
	_, err := jspromise.Await(p)
	if reason, ok := jspromise.Reason(err); ok {
		return fromJS(reason)
	}
	return err
}

// waitForLock runs fn until it is not refused by another connection's lock.
// SQLite's own busy handler would block the one thread the lock's holder also
// needs, so the wait happens here, where other goroutines run.
func (c *conn) waitForLock(ctx context.Context, fn func() error) error {
	err := fn()
	if !isBusy(err) || c.busy <= 0 {
		return err
	}
	deadline := time.Now().Add(c.busy)
	for wait := time.Millisecond; isBusy(err) && time.Now().Before(deadline); wait = min(2*wait, 25*time.Millisecond) {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		err = fn()
	}
	return err
}

func bytesToJS(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

func bytesFromJS(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func unsupported(what string) error {
	return fmt.Errorf("sqlite: %s is not supported in a WebAssembly build", what)
}
