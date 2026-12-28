package devbrowser

import (
	"context"
	"fmt"
	"iter"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const (
	keptLines   = 200
	keptLine    = 2 << 10
	quietFor    = 120 * time.Millisecond
	quietBudget = 6 * time.Second
	quietPoll   = 30 * time.Millisecond
	printBudget = time.Second
)

type Request struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	Type   string `json:"type,omitempty"`
	Status int64  `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`

	id     network.RequestID
	loader cdp.LoaderID
	done   bool
	stream bool
}

// failed leaves out a request the page itself called off, such as one a navigation overtook.
func (r Request) failed() bool {
	return r.Status >= 400 || (r.Error != "" && r.Error != "net::ERR_ABORTED")
}

// pageLog is what the page wrote to its console and asked of the network since the last clear.
type pageLog struct {
	mu       sync.Mutex
	console  []string
	requests []Request
	reported int
	arrived  int
	handled  int
	lastMove time.Time
	home     string
	away     string
	windows  map[target.ID]bool
}

func (l *pageLog) clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.console, l.requests, l.reported = nil, nil, 0
}

func (l *pageLog) follow(tab context.Context) error {
	messages := chromedp.Console(tab)
	go l.printAll(messages)
	return chromedp.Listen(tab, func(ev any) {
		switch ev.(type) {
		case *runtime.EventConsoleAPICalled, *runtime.EventExceptionThrown, *cdplog.EventEntryAdded:
			l.count(&l.arrived)
			return
		}
		if dialog, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			l.print(fmt.Sprintf("dialog: %s %q was accepted", dialog.Type, dialog.Message))
			// A dialog blocks the page until it is answered, and the answer cannot be sent from the listener itself.
			go func() {
				_, _ = chromedp.Call(tab, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true, PromptText: dialog.DefaultPrompt})
			}()
			return
		}
		if nav, ok := ev.(*page.EventFrameNavigated); ok && nav.Frame.ParentID == "" {
			l.left(nav.Frame.LoaderID)
		}
		l.network(ev)
	})
}

func (l *pageLog) printAll(messages iter.Seq2[chromedp.ConsoleMessage, error]) {
	for m, err := range messages {
		if err != nil {
			return
		}
		if line := describeMessage(m); !strings.Contains(line, "[gofastr dev]") && !followsBuilds(m.URL) {
			l.print(line)
		}
		l.count(&l.handled)
	}
}

func (l *pageLog) count(n *int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*n++
}

// waitPrinted waits for the lines that arrived so far: chromedp hands them over on another goroutine than the page's answers.
func (l *pageLog) waitPrinted(ctx context.Context) {
	l.mu.Lock()
	want := l.arrived
	l.mu.Unlock()
	waitFor(ctx, printBudget, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.handled >= want
	})
}

// left ends the requests of the pages before loader: Chrome says nothing of one that a reload cut off.
func (l *pageLog) left(loader cdp.LoaderID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.requests {
		l.requests[i].done = l.requests[i].done || l.requests[i].loader != loader
	}
}

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func describeMessage(m chromedp.ConsoleMessage) string {
	line := m.String()
	if m.URL != "" {
		line += fmt.Sprintf(" (%s:%d)", m.URL, m.Line+1)
	}
	return line
}

func (l *pageLog) print(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keep(textsafe.Truncate(line, keptLine))
}

func (l *pageLog) printOnce(line string) {
	line = textsafe.Truncate(line, keptLine)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.console[l.reported:], line) {
		l.keep(line)
	}
}

func (l *pageLog) keep(line string) {
	if len(l.console) == keptLines {
		l.console = slices.Delete(l.console, 0, 1)
		l.reported = max(0, l.reported-1)
	}
	l.console = append(l.console, line)
}

func (l *pageLog) network(ev any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch ev := ev.(type) {
	case *network.EventRequestWillBeSent:
		l.sent(ev)
	case *network.EventResponseReceived:
		l.update(ev.RequestID, func(r *Request) { r.Status, r.Type = ev.Response.Status, string(ev.Type) })
	case *network.EventLoadingFinished:
		l.update(ev.RequestID, func(r *Request) { r.done = true })
	case *network.EventLoadingFailed:
		l.update(ev.RequestID, func(r *Request) { r.done, r.Error = true, ev.ErrorText })
	}
}

func (l *pageLog) sent(ev *network.EventRequestWillBeSent) {
	if ev.RedirectResponse != nil {
		l.update(ev.RequestID, func(r *Request) { r.done, r.Status, r.id = true, ev.RedirectResponse.Status, "" })
	}
	if strings.HasPrefix(ev.Request.URL, "data:") || followsBuilds(ev.Request.URL) {
		return
	}
	if len(l.requests) == keptLines {
		l.requests = slices.Delete(l.requests, 0, 1)
	}
	l.requests = append(l.requests, Request{
		Method: ev.Request.Method, URL: ev.Request.URL, Type: string(ev.Type), id: ev.RequestID, loader: ev.LoaderID,
		stream: ev.Type == network.ResourceTypeEventSource || ev.Type == network.ResourceTypeWebSocket,
	})
	l.lastMove = time.Now()
}

func (l *pageLog) update(id network.RequestID, change func(*Request)) {
	for i := range slices.Backward(l.requests) {
		if l.requests[i].id == id {
			change(&l.requests[i])
			l.lastMove = time.Now()
			return
		}
	}
}

func (l *pageLog) quiet() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Since(l.lastMove) >= quietFor && !slices.ContainsFunc(l.requests, func(r Request) bool { return !r.done && !r.stream })
}

// waitQuiet waits for the page's requests to finish, and reports whether they did. Streams never do, and are not waited for.
func (l *pageLog) waitQuiet(ctx context.Context) bool { return waitFor(ctx, quietBudget, l.quiet) }

func waitFor(ctx context.Context, budget time.Duration, done func() bool) bool {
	for deadline := time.Now().Add(budget); time.Now().Before(deadline); {
		if done() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(quietPoll):
		}
	}
	return false
}

// unreported returns the console lines no report has carried yet, and the requests that failed.
func (l *pageLog) unreported() (console []string, failed []Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	console = slices.Clone(l.console[l.reported:])
	l.reported = len(l.console)
	for _, r := range l.requests {
		if r.failed() {
			failed = append(failed, r)
		}
	}
	return console, failed
}

func followsBuilds(raw string) bool {
	return origin(raw) != "" && strings.TrimPrefix(raw, origin(raw)) == "/__livereload"
}

// loadedByTools reports whether url is one the runtime or gofastr dev loads
// for itself: their first path segments start with "__".
func loadedByTools(url string) bool {
	segment, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(url, origin(url)), "/"), "/")
	return strings.HasPrefix(segment, "__")
}

func (l *pageLog) all() (console []string, requests []Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.console), slices.DeleteFunc(slices.Clone(l.requests), func(r Request) bool {
		return !r.failed() && loadedByTools(r.URL)
	})
}
