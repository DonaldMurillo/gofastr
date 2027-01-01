package browser

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
)

func isHTMLDocument(contentType string) bool {
	return contentType == "" || strings.HasPrefix(strings.ToLower(contentType), "text/html")
}

// NoUncaughtExceptions asserts that no uncaught JavaScript exception occurs on any step.
func NoUncaughtExceptions() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "no-uncaught-exceptions",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if len(st.UncaughtExceptions) == 0 {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("uncaught JS exception on %s: %s", st.Path, st.UncaughtExceptions[0]))
		})),
	}
}

// NoConsoleErrors asserts that nothing is logged via console.error on any step.
func NoConsoleErrors() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "no-console-errors",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if len(st.ConsoleErrors) == 0 {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("console.error on %s: %s", st.Path, st.ConsoleErrors[0]))
		})),
	}
}

// NoHTTPErrors asserts that no same-origin HTTP response returns status >= 400.
func NoHTTPErrors() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "no-http-errors",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if len(st.HTTPErrors) == 0 {
				return temporal.True[State]()
			}
			e := st.HTTPErrors[0]
			return temporal.False[State](fmt.Sprintf("HTTP %d from %s", e.Status, e.URL))
		})),
	}
}

// HasDocumentTitle asserts that every visited HTML page carries a non-empty document title.
func HasDocumentTitle() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "has-document-title",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if !isHTMLDocument(st.ContentType) || st.Title != "" {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("empty document.title on %s", st.Path))
		})),
	}
}

// NoDoubleAssertiveAriaAlert upholds frontend/quiet-load-time-aria-live-regions
// by asserting no element pairs role="alert" with aria-live="assertive".
func NoDoubleAssertiveAriaAlert() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "no-double-assertive-aria-alert",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if st.DoubleAssertiveAlerts == 0 {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("%d [role=alert][aria-live=assertive] elements on %s", st.DoubleAssertiveAlerts, st.Path))
		})),
	}
}

// RuntimeHydrated asserts that any page loading /__gofastr/runtime.js exposes
// a hydrated window.__gofastr object.
func RuntimeHydrated() temporal.Property[State] {
	return temporal.Property[State]{
		Name: "runtime-hydrated",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if !st.HasRuntimeScript || st.RuntimeLoaded {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("runtime.js script present without window.__gofastr on %s", st.Path))
		})),
	}
}

// NoHorizontalOverflow asserts that documentElement.scrollWidth does not exceed
// window.innerWidth by more than maxPx CSS pixels across HTML routes and viewport resizes.
func NoHorizontalOverflow(maxPx int) temporal.Property[State] {
	return temporal.Property[State]{
		Name: "no-horizontal-overflow",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if !isHTMLDocument(st.ContentType) || st.OverflowPx <= maxPx {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("horizontal overflow %dpx at %dx%d on %s", st.OverflowPx, st.ViewportWidth, st.ViewportHeight, st.Path))
		})),
	}
}

// BoundedEventListeners upholds runtime/per-instance-weakmap-and-navigate-cleanup
// by asserting JS event listeners stay strictly below limit.
func BoundedEventListeners(limit int) temporal.Property[State] {
	return temporal.Property[State]{
		Name: "bounded-event-listeners",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if st.JSEventListeners < limit {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("js_event_listeners=%d reached limit %d on %s", st.JSEventListeners, limit, st.Path))
		})),
	}
}

// NoHardNavigation upholds runtime/no-hard-navigation by asserting that clicking
// between any two distinct paths listed in sameShellPaths never reloads the
// document (performance.timeOrigin remains unchanged).
func NoHardNavigation(sameShellPaths ...string) temporal.Property[State] {
	inShell := make(map[string]bool, len(sameShellPaths))
	for _, p := range sameShellPaths {
		inShell[p] = true
	}
	return temporal.Property[State]{
		Name: "no-hard-navigation",
		Formula: temporal.Always(temporal.Observe(func(prev State) temporal.Formula[State] {
			if !inShell[prev.Path] {
				return temporal.True[State]()
			}
			return temporal.Next(temporal.Observe(func(cur State) temporal.Formula[State] {
				if cur.LastAction != nil && cur.LastAction.Kind == ActionClick &&
					cur.Path != prev.Path && inShell[cur.Path] &&
					cur.TimeOrigin != prev.TimeOrigin {
					return temporal.False[State](fmt.Sprintf("hard reload on click %s -> %s", prev.Path, cur.Path))
				}
				return temporal.True[State]()
			}))
		})),
	}
}

// GoFastrDefaults returns the standard set of GoFastr web UI temporal properties.
func GoFastrDefaults() []temporal.Property[State] {
	return []temporal.Property[State]{
		NoUncaughtExceptions(),
		NoConsoleErrors(),
		NoHTTPErrors(),
		HasDocumentTitle(),
		NoDoubleAssertiveAriaAlert(),
		RuntimeHydrated(),
		NoHorizontalOverflow(2),
		BoundedEventListeners(3000),
	}
}
