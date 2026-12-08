// Package deploy describes the host an app runs on (how many copies, how
// long its disk lives, whether it is stopped when idle) and lets a
// component say how it fits that host.
package deploy

import (
	"fmt"
	"reflect"
	"strings"
)

// Shape is what the host promises the app. The zero value declares nothing.
type Shape struct {
	// Replicas is the number of copies of this process that run at once.
	// 0 leaves it undeclared.
	Replicas int
	// Disk says whether files the app writes survive a redeploy and
	// whether every replica sees the same files. Empty leaves it
	// undeclared.
	Disk Disk
	// ScaleToZero says the host stops the process while no request comes.
	ScaleToZero bool
}

// Disk is the lifetime of the disk the app writes to.
type Disk string

const (
	// Persistent survives restarts and redeploys, and each replica has its
	// own: a server's own disk or a volume mounted on one replica.
	Persistent Disk = "persistent"
	// Shared is persistent and the same volume on every replica.
	Shared Disk = "shared"
	// Ephemeral is wiped on a redeploy, and on some hosts on every
	// restart: a container's own filesystem.
	Ephemeral Disk = "ephemeral"
)

// Declared reports whether s declares anything.
func (s Shape) Declared() bool {
	return s.Replicas != 0 || s.Disk != "" || s.ScaleToZero
}

// Replicated reports whether more than one copy runs at once.
func (s Shape) Replicated() bool { return s.Replicas > 1 }

// SplitsFiles reports whether a file one copy writes can be missing on
// another: more than one replica, on a disk not declared shared.
func (s Shape) SplitsFiles() bool { return s.Replicas > 1 && s.Disk != Shared }

// String describes s in words, for logs and errors.
func (s Shape) String() string {
	var parts []string
	switch {
	case s.Replicas == 1:
		parts = append(parts, "1 replica")
	case s.Replicas > 1:
		parts = append(parts, fmt.Sprintf("%d replicas", s.Replicas))
	}
	if s.Disk != "" {
		parts = append(parts, string(s.Disk)+" disk")
	}
	if s.ScaleToZero {
		parts = append(parts, "scales to zero")
	}
	if len(parts) == 0 {
		return "undeclared"
	}
	return strings.Join(parts, ", ")
}

// Finding is one way a component's setup does not fit the shape.
type Finding struct {
	// Refuse stops the boot; otherwise the finding is logged as a warning.
	Refuse bool
	// Problem says what goes wrong on this shape.
	Problem string
	// Fix names the change that makes the setup fit.
	Fix string
}

// Checker is implemented by a component whose state lives in one process
// or on the local disk. The app asks every checker it holds once, after
// every plugin and battery Init, when the shape is declared.
type Checker interface {
	CheckDeployShape(Shape) []Finding
}

// Ask returns v's findings when v is a Checker, and nothing when it is
// not or is a nil pointer, so a component can pass the question on to a
// part it holds.
func Ask(v any, s Shape) []Finding {
	c, ok := v.(Checker)
	if !ok {
		return nil
	}
	if NilPointer(c) {
		return nil
	}
	return c.CheckDeployShape(s)
}

// NilPointer reports whether v holds a nil pointer, which a typed
// interface hides from v == nil.
func NilPointer(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// Same reports whether x and y are the same component, so a checker held
// in two places is asked once. A pair whose == would panic, such as a
// struct holding a slice, counts as different.
func Same(x, y any) (same bool) {
	defer func() { _ = recover() }()
	return reflect.TypeOf(x) == reflect.TypeOf(y) && x == y
}
