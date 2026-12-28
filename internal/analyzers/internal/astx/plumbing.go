package astx

import "go/types"

// IsPrintfFunc reports whether t is a func(string, ...any) with no
// results: a printf-shaped logger, not an app callback.
func IsPrintfFunc(t types.Type) bool {
	if t == nil {
		return false
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || !sig.Variadic() || sig.Params().Len() != 2 || sig.Results().Len() != 0 {
		return false
	}
	if !IsString(sig.Params().At(0).Type()) {
		return false
	}
	sl, ok := sig.Params().At(1).Type().Underlying().(*types.Slice)
	if !ok {
		return false
	}
	e, ok := sl.Elem().Underlying().(*types.Interface)
	return ok && e.Empty()
}

// IsClockFunc reports whether t is a func() time.Time, an injected
// clock.
func IsClockFunc(t types.Type) bool {
	if t == nil {
		return false
	}
	sig, ok := t.Underlying().(*types.Signature)
	if !ok || sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	return IsNamed(sig.Results().At(0).Type(), "time", "Time")
}

// IsCancelFunc reports whether t is context.CancelFunc.
func IsCancelFunc(t types.Type) bool {
	return IsNamed(t, "context", "CancelFunc")
}
