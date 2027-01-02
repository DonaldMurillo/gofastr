package app

// LazyJS screen modes for cold full-document loads.
const (
	LazyInteraction = "interaction"
	LazyHover       = "hover"
	LazyVisible     = "visible"
	LazyIdle        = "idle"
	LazyNever       = "never"
)

// LazyJS declares when a cold full-document load fetches GoFastr's client runtime.
func LazyJS(mode string) ScreenOption {
	switch mode {
	case LazyInteraction, LazyHover, LazyVisible, LazyIdle, LazyNever:
	default:
		panic("app: LazyJS mode " + mode + " unknown (use LazyInteraction, LazyHover, LazyVisible, LazyIdle, or LazyNever)")
	}
	return func(s *Screen) { s.LazyJS = mode }
}
