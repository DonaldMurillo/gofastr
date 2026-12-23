package framework

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

const (
	devRequestBudget  = 20 * time.Second
	devBodyDefault    = 8 << 10
	devBodyMax        = 256 << 10
	devOutputPoll     = 40 * time.Millisecond
	devOutputAttempts = 8
)

func (a *App) devRequestTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			name: "dev_request",
			description: "Send one HTTP request through the running app's full middleware and return everything about it: status, headers, body, " +
				"the route that matched, the SQL it ran (grouped, with a count each, so a repeated query shows as an N+1), the panic and its stack, " +
				"and what the app printed meanwhile. Use `as` to send it signed in as a user. Use it to reproduce a bug and to check a fix. " +
				"It carries no CSRF token: post a protected form with browser_act.",
			schema: toolSchema([]string{"path"}, map[string]any{
				"path":        prop("string", "Path and query, starting with /."),
				"method":      prop("string", "Default GET, or POST with a body."),
				"headers":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Extra request headers."},
				"json":        map[string]any{"description": "A value to send as a JSON body."},
				"form":        map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Fields to send as a URL-encoded form."},
				"body":        prop("string", "A raw body; set Content-Type in `headers`."),
				"as":          prop("string", "Email or id of the user to send it as (see dev_users). Omit to send it signed out."),
				"max_body":    map[string]any{"type": "integer", "minimum": 0, "maximum": devBodyMax, "description": "Response body bytes to return. Default 8192."},
				"all_headers": prop("boolean", "Include the security headers that are on every response."),
			}),
			handler: a.toolDevRequest,
			hints:   actingToolHints(true),
		},
		{
			name: "dev_requests",
			description: "List the newest requests the app served, from the browser, from tests or from dev_request: id, method, path, status, " +
				"milliseconds, SQL count and panic. Pass `id` (or the X-Request-ID of a response) for one request with its SQL and stack. " +
				"Use it to see what the user just did, or which request failed or was slow. " +
				"One visit to a page shows up as two or three requests, and each of its files as two: the open tab asks again, to compare with the next build.",
			schema: toolSchema(nil, map[string]any{
				"id":         prop("string", "Return this one request in full."),
				"contains":   prop("string", "Keep only paths that hold this text."),
				"min_status": prop("integer", "Keep only this status and above: 400 for failures, 500 for server errors."),
				"min_ms":     prop("number", "Keep only requests that took at least this long."),
				"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": devKeptRequests, "description": "Default 20."},
			}),
			handler: a.toolDevRequests,
			hints:   readOnlyToolHints(),
		},
	}
}

func (a *App) toolDevRequests(_ context.Context, params map[string]any) (any, error) {
	var id, contains string
	limit, minStatus, minMS := float64(20), float64(0), float64(0)
	if err := errors.Join(devstate.Arg(params, "id", &id), devstate.Arg(params, "contains", &contains), devstate.Arg(params, "limit", &limit),
		devstate.Arg(params, "min_status", &minStatus), devstate.Arg(params, "min_ms", &minMS)); err != nil {
		return nil, err
	}
	log := &a.devInspect.requests
	if id != "" {
		r, ok := log.byID(id)
		if !ok {
			return nil, fmt.Errorf("no request %q since the app last started", id)
		}
		return r, nil
	}
	found := log.newest(within(limit, 1, devKeptRequests), func(r devRequest) bool {
		return strings.Contains(r.Path, contains) && r.Status >= int(minStatus) && r.MS >= minMS
	})
	for i := range found {
		found[i].SQL, found[i].Unlisted, found[i].Stack = nil, 0, ""
	}
	return map[string]any{"requests": found}, nil
}

type devRequestArgs struct {
	path, method, body, as string
	headers, form          map[string]any
	json                   any
	hasJSON                bool
	maxBody                float64
	allHeaders             bool
}

func readDevRequestArgs(params map[string]any) (devRequestArgs, error) {
	in := devRequestArgs{maxBody: devBodyDefault}
	err := errors.Join(
		devstate.Arg(params, "path", &in.path), devstate.Arg(params, "method", &in.method), devstate.Arg(params, "body", &in.body),
		devstate.Arg(params, "as", &in.as), devstate.Arg(params, "headers", &in.headers), devstate.Arg(params, "form", &in.form),
		devstate.Arg(params, "max_body", &in.maxBody), devstate.Arg(params, "all_headers", &in.allHeaders),
	)
	in.json, in.hasJSON = params["json"]
	return in, err
}

// payload is the body the arguments ask for and the Content-Type it implies.
func (in devRequestArgs) payload() (body []byte, contentType string, err error) {
	given := 0
	for _, on := range []bool{in.hasJSON, in.form != nil, in.body != ""} {
		if on {
			given++
		}
	}
	switch {
	case given > 1:
		return nil, "", errors.New("give one of json, form and body")
	case in.hasJSON:
		body, err = json.Marshal(in.json)
		return body, "application/json", err
	case in.form != nil:
		values := url.Values{}
		for name, v := range in.form {
			values.Set(name, fmt.Sprint(v))
		}
		return []byte(values.Encode()), "application/x-www-form-urlencoded", nil
	}
	return []byte(in.body), "", nil
}

func (in devRequestArgs) request(host string) (*http.Request, error) {
	if !strings.HasPrefix(in.path, "/") || strings.HasPrefix(in.path, "//") {
		return nil, errors.New("path must start with a single /")
	}
	body, contentType, err := in.payload()
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(in.method)
	if method == "" {
		method = http.MethodGet
		if len(body) > 0 {
			method = http.MethodPost
		}
	}
	r, err := http.NewRequest(method, "http://"+host+in.path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.RequestURI, r.RemoteAddr = in.path, "127.0.0.1:0"
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for name, v := range in.headers {
		r.Header.Set(name, fmt.Sprint(v))
	}
	return r, nil
}

func (a *App) toolDevRequest(ctx context.Context, params map[string]any) (any, error) {
	in, err := readDevRequestArgs(params)
	if err != nil {
		return nil, err
	}
	host := "localhost"
	if caller, ok := mcp.RequestFromContext(ctx); ok {
		host = caller.Host
	}
	r, err := in.request(host)
	if err != nil {
		return nil, err
	}
	if in.as != "" {
		cookie, err := a.devSession(ctx, in.as)
		if err != nil {
			return nil, err
		}
		r.AddCookie(cookie)
	}
	id := "dev-" + rand.Text()
	r.Header.Set(middleware.HeaderRequestID, id)

	d := a.devInspect
	mark := devstate.MarkOutput(d.dir)
	rec, answered := a.serveInProcess(ctx, r)
	out := map[string]any{"request_id": id, "status": rec.Code, "headers": shownHeaders(rec.Result().Header, in.allHeaders)}
	if !answered {
		out["status"] = "none: the handler panicked past every middleware, and a client's connection would close"
	}
	seen, recorded := d.requests.byID(id)
	if recorded {
		out["ms"], out["sql"], out["sql_total"] = seen.MS, seen.SQL, seen.SQLTotal
		put(out, "panic", seen.Panic)
	}
	put(out, "route", seen.Route)
	if seen.Route == "" {
		out["reached"] = a.findRoute(r)
	}
	body, size := shownBody(rec.Body.Bytes(), within(in.maxBody, 0, devBodyMax))
	out["body_bytes"] = size
	printed := printedSince(ctx, d.dir, mark, rec.Code >= http.StatusInternalServerError)
	if seen.Panic != "" {
		printed = beforePanicLog(printed)
	}
	return devstate.Answer(out, devstate.Section{Title: "stack", Text: seen.Stack}, devstate.Section{Title: "printed", Text: printed}, devstate.Section{Title: "body", Text: body})
}

// beforePanicLog drops the recovery middleware's log line, which repeats the stack, and what follows it.
func beforePanicLog(printed string) string {
	i := strings.Index(printed, "panic recovered")
	if i < 0 {
		return printed
	}
	return printed[:strings.LastIndexByte(printed[:i], '\n')+1]
}

// serveInProcess answers r with the handler the server runs, carrying nothing of the caller but its deadline. answered is
// false when the handler panicked out of it.
func (a *App) serveInProcess(ctx context.Context, r *http.Request) (rec *httptest.ResponseRecorder, answered bool) {
	own, cancel := context.WithTimeout(context.Background(), devRequestBudget)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	var h http.Handler = a.router
	a.serverMu.Lock()
	if a.server != nil && a.server.Handler != nil {
		h = a.server.Handler
	}
	a.serverMu.Unlock()
	rec = httptest.NewRecorder()
	defer func() { answered = recover() == nil }()
	h.ServeHTTP(rec, r.WithContext(own))
	return rec, true
}

// everyResponse are the headers the default middleware sets on every response.
var everyResponse = []string{
	"Content-Security-Policy", "Cross-Origin-Opener-Policy", "Cross-Origin-Resource-Policy", "Permissions-Policy",
	"Referrer-Policy", "X-Content-Type-Options", "X-Frame-Options", "X-Xss-Protection", "X-Request-Id",
}

func shownHeaders(h http.Header, all bool) map[string]string {
	out := map[string]string{}
	for name, values := range h {
		if !all && slices.Contains(everyResponse, name) {
			continue
		}
		if name == "Set-Cookie" {
			values = slices.Clone(values)
			for i, v := range values {
				values[i] = withoutCookieValue(v)
			}
		}
		out[name] = strings.Join(values, ", ")
	}
	return out
}

func shownBody(body []byte, limit int) (text string, size int) {
	if !utf8.Valid(body) {
		return "(not text)", len(body)
	}
	return textsafe.Truncate(string(body), limit), len(body)
}

func withoutCookieValue(set string) string {
	pair, attrs, _ := strings.Cut(set, ";")
	name, value, _ := strings.Cut(pair, "=")
	if value != "" {
		value = "hidden"
	}
	return name + "=" + value + ";" + attrs
}

// printedSince is what the app printed after mark. The output reaches the record through a pipe, so a failure, which
// always logs, is waited for.
func printedSince(ctx context.Context, dir string, mark devstate.Mark, failed bool) string {
	for try := range devOutputAttempts {
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(devOutputPoll):
		}
		text, err := devstate.Since(dir, mark)
		if err != nil {
			return ""
		}
		if text != "" && try > 0 || !failed {
			return text
		}
	}
	return ""
}
