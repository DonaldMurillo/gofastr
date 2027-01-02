package app

// LazyJS modes a screen can declare to defer or omit GoFastr's client runtime
// on cold full-document loads. Soft client navigations reuse the resident runtime.
const (
	// LazyInteraction loads the runtime only when the user interacts with a
	// GoFastr control, capturing and replaying the triggering event.
	LazyInteraction = "interaction"
	// LazyHover warms the runtime on pointerover or focusin of a GoFastr control,
	// and captures/replays interactions that arrive before the load finishes.
	LazyHover = "hover"
	// LazyVisible loads the runtime when an interactive control scrolls near the
	// viewport, capturing and replaying any earlier interaction.
	LazyVisible = "visible"
	// LazyIdle loads the runtime during browser idle time (bounded timeout),
	// while still capturing and replaying earlier interactions.
	LazyIdle = "idle"
	// LazyNever omits GoFastr's client runtime and lazy loader altogether,
	// serving pure SSR HTML with zero framework runtime JS (shared pages that
	// contain a native POST form keep a minimal visitor.js for CSRF on submit).
	LazyNever = "never"
)

// LazyJS is a ScreenOption declaring when the browser loads GoFastr's client
// runtime on cold full-document loads of this screen.
func LazyJS(mode string) ScreenOption {
	switch mode {
	case LazyInteraction, LazyHover, LazyVisible, LazyIdle, LazyNever:
	default:
		panic("app: LazyJS mode " + mode + " unknown (use LazyInteraction, LazyHover, LazyVisible, LazyIdle, or LazyNever)")
	}
	return func(s *Screen) { s.LazyJS = mode }
}
