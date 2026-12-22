//go:build js

// Package jspromise lets a goroutine wait for a JavaScript promise.
package jspromise

import (
	"errors"
	"syscall/js"
)

// Rejected is the error of a promise that was rejected with Reason.
type Rejected struct{ Reason js.Value }

func (r *Rejected) Error() string {
	if r.Reason.Type() == js.TypeObject {
		if m := r.Reason.Get("message"); m.Type() == js.TypeString {
			return m.String()
		}
	}
	return r.Reason.String()
}

// Await blocks the calling goroutine until p settles and returns its value.
// A value that is not a promise is returned as it is.
func Await(p js.Value) (js.Value, error) {
	if p.Type() != js.TypeObject || p.Get("then").Type() != js.TypeFunction {
		return p, nil
	}
	type outcome struct {
		value js.Value
		err   error
	}
	done := make(chan outcome, 1)
	ok := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- outcome{value: first(args)}
		return nil
	})
	defer ok.Release()
	failed := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- outcome{err: &Rejected{Reason: first(args)}}
		return nil
	})
	defer failed.Release()
	p.Call("then", ok, failed)
	o := <-done
	return o.value, o.err
}

func first(args []js.Value) js.Value {
	if len(args) == 0 {
		return js.Undefined()
	}
	return args[0]
}

// Reason returns what a promise was rejected with, if err holds one.
func Reason(err error) (js.Value, bool) {
	var r *Rejected
	if errors.As(err, &r) {
		return r.Reason, true
	}
	return js.Undefined(), false
}
