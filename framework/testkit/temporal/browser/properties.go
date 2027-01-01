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

func isHardNavExempt(act *Action) bool {
	if act == nil {
		return false
	}
	if act.IsFormSubmit {
		return true
	}
	switch act.Kind {
	case ActionBack, ActionForward, ActionReload:
		return true
	case ActionSubmitForm:
		return !act.IsSPAForm
	default:
		return false
	}
}

func noHardNavigationMatcher(name string, inShell func(string) bool) temporal.Property[State] {
	return temporal.Property[State]{
		Name: name,
		Formula: temporal.Always(temporal.Observe(func(prev State) temporal.Formula[State] {
			if !inShell(prev.Path) {
				return temporal.True[State]()
			}
			return temporal.Next(temporal.Observe(func(cur State) temporal.Formula[State] {
				if !cur.RecoveredOffOrigin && !isHardNavExempt(cur.LastAction) &&
					inShell(cur.Path) && cur.TimeOrigin != prev.TimeOrigin {
					kind := ActionKind("unknown")
					if cur.LastAction != nil {
						kind = cur.LastAction.Kind
					}
					return temporal.False[State](fmt.Sprintf("hard reload on %s %s -> %s", kind, prev.URL, cur.URL))
				}
				return temporal.True[State]()
			}))
		})),
	}
}

// NoHardNavigation upholds runtime/no-hard-navigation by asserting that
// navigating within sameShellPaths (including same-path query-string updates,
// other than explicit Back, Forward, Reload, form submissions, or driver
// off-origin recovery) never reloads the document (performance.timeOrigin
// remains unchanged).
func NoHardNavigation(sameShellPaths ...string) temporal.Property[State] {
	inShell := make(map[string]bool, len(sameShellPaths))
	for _, p := range sameShellPaths {
		inShell[p] = true
	}
	return noHardNavigationMatcher("no-hard-navigation", func(p string) bool { return inShell[p] })
}

// NoHardNavigationPrefix upholds runtime/no-hard-navigation for every transition
// within routes under prefix (for example "/", "/app", or "/admin"): SPA
// transitions in that shell must not reload the document.
func NoHardNavigationPrefix(prefix string) temporal.Property[State] {
	norm := strings.TrimRight(prefix, "/")
	return noHardNavigationMatcher("no-hard-navigation:"+prefix, func(p string) bool {
		if norm == "" {
			return strings.HasPrefix(p, "/")
		}
		return p == norm || strings.HasPrefix(p, norm+"/")
	})
}

// BoundedLiveDOMNodes asserts that live DOM nodes (document.querySelectorAll('*').length)
// remain strictly below limit, independent of V8/Blink detached-node GC timing.
func BoundedLiveDOMNodes(limit int) temporal.Property[State] {
	return temporal.Property[State]{
		Name: "bounded-live-dom-nodes",
		Formula: temporal.Always(temporal.Observe(func(st State) temporal.Formula[State] {
			if st.LiveDOMNodes < limit {
				return temporal.True[State]()
			}
			return temporal.False[State](fmt.Sprintf("live_dom_nodes=%d reached limit %d on %s", st.LiveDOMNodes, limit, st.Path))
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
		BoundedLiveDOMNodes(10000),
	}
}
