package framework

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mediatype"
)

// NLWebDefaultPath is the conventional NLWeb natural-language query endpoint.
const NLWebDefaultPath = "/ask"

const (
	maxNLWebQueryIDBytes = 128
	maxNLWebQueryBytes   = 2048
	maxNLWebPrevItems    = 32
)

// NLWebConfig configures an NLWeb natural-language query endpoint (GET and POST
// at Path, default "/ask") returning Schema.org JSON or SSE streams.
type NLWebConfig struct {
	// Path is the route path; empty defaults to "/ask".
	Path string
	// Site is the default site identifier in results; empty derives the host
	// from AppConfig.BaseURL or the request Host.
	Site string
	// Query executes a natural-language query and returns ranked results.
	// Required; WithNLWeb panics if Query is nil.
	Query func(ctx context.Context, req NLWebRequest) ([]NLWebResult, error)
}

// NLWebRequest holds the parsed NLWeb /ask query parameters.
type NLWebRequest struct {
	Query                 string
	Site                  string
	Prev                  []string
	DecontextualizedQuery string
	QueryID               string
	Mode                  string // "list" (default), "summarize", or "generate"
	Streaming             bool
}

// NLWebResult is one Schema.org-backed match returned by /ask.
type NLWebResult struct {
	URL          string         `json:"url"`
	Name         string         `json:"name"`
	Site         string         `json:"site"`
	Score        int            `json:"score"`
	Description  string         `json:"description,omitempty"`
	SchemaObject map[string]any `json:"schema_object,omitempty"`
}

// WithNLWeb mounts an NLWeb /ask endpoint (GET and POST) answering JSON or
// text/event-stream SSE responses. Panics when cfg.Query is nil or cfg.Path
// is invalid.
func WithNLWeb(cfg NLWebConfig) AppOption {
	if cfg.Query == nil {
		panic("framework.WithNLWeb: Query function is required")
	}
	p := strings.TrimSpace(cfg.Path)
	validateWellKnownRoutePath("framework.WithNLWeb", "Path", p)
	c := NLWebConfig{
		Path:  p,
		Site:  strings.TrimSpace(cfg.Site),
		Query: cfg.Query,
	}
	return func(a *App) { a.nlweb = &c }
}

func (c *NLWebConfig) routePath() string { return cmp.Or(c.Path, NLWebDefaultPath) }

func (a *App) mountNLWeb() {
	if a.nlweb == nil || a.nlwebMounted {
		return
	}
	a.nlwebMounted = true
	p := a.nlweb.routePath()
	a.router.Get(p, http.HandlerFunc(a.handleNLWeb))
	a.router.Post(p, http.HandlerFunc(a.handleNLWeb))
	a.router.Handle(http.MethodOptions, p, handleDiscoveryCORSPreflight("GET, POST, OPTIONS"))
}

type nlwebPostBody struct {
	Query                 string          `json:"query"`
	Site                  string          `json:"site"`
	Prev                  json.RawMessage `json:"prev"`
	DecontextualizedQuery string          `json:"decontextualized_query"`
	QueryID               string          `json:"query_id"`
	Mode                  string          `json:"mode"`
	Streaming             *bool           `json:"streaming"`
}

type nlwebParamError struct{ msg string }

func (e nlwebParamError) Error() string { return e.msg }

func (a *App) setNLWebHeaders(w http.ResponseWriter) {
	w.Header().Add("Vary", "Accept")
	w.Header().Add("Vary", "Cookie")
	w.Header().Add("Vary", "Authorization")
	a.varyWellKnown(w)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func (a *App) writeNLWebError(w http.ResponseWriter, r *http.Request, status int, payload ardErrorBody) {
	a.setNLWebHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(`{"errorCode":"INTERNAL","message":"internal error"}`)
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func (a *App) writeNLWebJSON(w http.ResponseWriter, r *http.Request, doc any) {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		slog.Warn("nlweb: encode document", "error", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	a.setNLWebHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(append(b, '\n'))
}

func (a *App) handleNLWeb(w http.ResponseWriter, r *http.Request) {
	if a.nlweb == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost && !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		a.writeNLWebError(w, r, http.StatusUnsupportedMediaType, ardErrorBody{
			ErrorCode: "UNSUPPORTED_MEDIA_TYPE",
			Message:   "Content-Type must be application/json",
		})
		return
	}

	req, err := parseNLWebRequest(w, r)
	if err != nil {
		var pErr nlwebParamError
		if errors.As(err, &pErr) {
			a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: pErr.msg})
			return
		}
		if errors.Is(err, errARDBodyTooLarge) {
			a.writeNLWebError(w, r, http.StatusRequestEntityTooLarge, ardErrorBody{ErrorCode: "REQUEST_TOO_LARGE", Message: "request body exceeds 1 MiB limit"})
			return
		}
		detail := "invalid JSON request body"
		if d := handler.JSONErrorDetail(err); d != nil {
			detail = d.Error()
		}
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: detail})
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "query is required"})
		return
	}
	if len(req.Query) > maxNLWebQueryBytes {
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "query exceeds maximum length"})
		return
	}
	if len(req.DecontextualizedQuery) > maxNLWebQueryBytes {
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "decontextualized_query exceeds maximum length"})
		return
	}
	if len(req.Prev) > maxNLWebPrevItems {
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "prev exceeds maximum item count"})
		return
	}
	for _, p := range req.Prev {
		if len(p) > maxNLWebQueryBytes {
			a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "prev item exceeds maximum length"})
			return
		}
	}
	if req.QueryID == "" {
		req.QueryID = newNLWebQueryID()
	} else if !isValidNLWebQueryID(req.QueryID) {
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "invalid query_id"})
		return
	}
	req.Mode = cmp.Or(req.Mode, "list")
	switch req.Mode {
	case "list", "summarize", "generate":
	default:
		a.writeNLWebError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "mode must be one of list, summarize, generate"})
		return
	}

	base := a.resolveWellKnownBase(r)
	defaultSite := a.nlweb.Site
	if defaultSite == "" {
		if u, parseErr := url.Parse(base); parseErr == nil {
			defaultSite = u.Hostname()
		}
	}
	if req.Site == "" {
		req.Site = defaultSite
	}

	results, err := a.nlweb.Query(r.Context(), req)
	if err != nil {
		slog.Warn("nlweb: query failed", "error", err)
		a.writeNLWebError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "query failed"})
		return
	}
	out := make([]NLWebResult, 0, len(results))
	for _, res := range results {
		res.URL = sanitizeNLWebResultURL(base, res.URL)
		res.Site = cmp.Or(res.Site, defaultSite)
		if res.Score < 0 {
			res.Score = 0
		} else if res.Score > 100 {
			res.Score = 100
		}
		out = append(out, res)
	}

	if req.Streaming {
		a.writeNLWebSSE(w, r, req.QueryID, out)
		return
	}
	a.writeNLWebJSON(w, r, map[string]any{
		"query_id": req.QueryID,
		"results":  out,
	})
}

func isValidNLWebQueryID(id string) bool {
	if len(id) > maxNLWebQueryIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] <= ' ' || id[i] == 0x7f {
			return false
		}
	}
	return true
}

func sanitizeNLWebResultURL(base, raw string) string {
	if raw == "" {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] == 0x7f {
			return ""
		}
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return base + raw
	}
	u, err := url.Parse(raw)
	if err == nil && (strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) && u.Host != "" {
		return raw
	}
	return ""
}

// acceptsNLWebSSE parses every Accept header line per RFC 9110 and returns true
// only when text/event-stream is explicitly accepted with positive quality >=
// the best matching JSON weight (application/json, application/*, or */*).
func acceptsNLWebSSE(r *http.Request) bool {
	sseQ, sseSpec := 0.0, 0
	jsonQ, jsonSpec := 0.0, 0
	for _, field := range r.Header.Values("Accept") {
		for mediaRange := range mediatype.AcceptRanges(field) {
			mt, params, err := mime.ParseMediaType(mediaRange)
			if err != nil {
				continue
			}
			q := 1.0
			if rawQ, ok := params["q"]; ok {
				q, err = strconv.ParseFloat(rawQ, 64)
				if err != nil || !(q >= 0 && q <= 1) {
					continue
				}
			}
			switch mt {
			case "text/event-stream":
				if 3 > sseSpec || (3 == sseSpec && q > sseQ) {
					sseQ, sseSpec = q, 3
				}
			case "application/json":
				if 3 > jsonSpec || (3 == jsonSpec && q > jsonQ) {
					jsonQ, jsonSpec = q, 3
				}
			case "application/*":
				if 2 > jsonSpec || (2 == jsonSpec && q > jsonQ) {
					jsonQ, jsonSpec = q, 2
				}
			case "*/*":
				if 1 > jsonSpec || (1 == jsonSpec && q > jsonQ) {
					jsonQ, jsonSpec = q, 1
				}
			}
		}
	}
	return sseSpec > 0 && sseQ > 0 && sseQ >= jsonQ
}

func parseNLWebPostPrev(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return parseNLWebPrevQuery([]string{str}), nil
	}
	return nil, nlwebParamError{msg: "prev must be a string or array of strings"}
}

func parseNLWebRequest(w http.ResponseWriter, r *http.Request) (NLWebRequest, error) {
	acceptSSE := acceptsNLWebSSE(r)
	if r.Method == http.MethodPost {
		var body nlwebPostBody
		if err := decodeARDBody(w, r, &body); err != nil {
			return NLWebRequest{}, err
		}
		prev, err := parseNLWebPostPrev(body.Prev)
		if err != nil {
			return NLWebRequest{}, err
		}
		streaming := acceptSSE
		if body.Streaming != nil {
			streaming = *body.Streaming
		}
		return NLWebRequest{
			Query:                 strings.TrimSpace(body.Query),
			Site:                  strings.TrimSpace(body.Site),
			Prev:                  prev,
			DecontextualizedQuery: strings.TrimSpace(body.DecontextualizedQuery),
			QueryID:               body.QueryID,
			Mode:                  strings.TrimSpace(body.Mode),
			Streaming:             streaming,
		}, nil
	}
	q := r.URL.Query()
	prev := parseNLWebPrevQuery(q["prev"])
	streaming := acceptSSE
	if rawStream := strings.TrimSpace(q.Get("streaming")); rawStream != "" {
		switch strings.ToLower(rawStream) {
		case "1", "true":
			streaming = true
		case "0", "false":
			streaming = false
		default:
			return NLWebRequest{}, nlwebParamError{msg: "streaming must be true or false"}
		}
	}
	return NLWebRequest{
		Query:                 strings.TrimSpace(q.Get("query")),
		Site:                  strings.TrimSpace(q.Get("site")),
		Prev:                  prev,
		DecontextualizedQuery: strings.TrimSpace(q.Get("decontextualized_query")),
		QueryID:               q.Get("query_id"),
		Mode:                  strings.TrimSpace(q.Get("mode")),
		Streaming:             streaming,
	}, nil
}

func parseNLWebPrevQuery(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	if len(values) > 1 {
		var out []string
		for _, v := range values {
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err == nil {
			return list
		}
	}
	var out []string
	for p := range strings.SplitSeq(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (a *App) writeNLWebSSE(w http.ResponseWriter, r *http.Request, queryID string, results []NLWebResult) {
	var resultFrame []byte
	if len(results) > 0 {
		var err error
		resultFrame, err = json.Marshal(map[string]any{
			"message_type": "result",
			"query_id":     queryID,
			"content":      results,
		})
		if err != nil {
			slog.Warn("nlweb: encode SSE results", "error", err)
			a.writeNLWebError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "encode failed"})
			return
		}
	}
	doneFrame, err := json.Marshal(map[string]any{
		"message_type": "complete",
		"query_id":     queryID,
	})
	if err != nil {
		slog.Warn("nlweb: encode SSE completion", "error", err)
		a.writeNLWebError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "encode failed"})
		return
	}

	a.setNLWebHeaders(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	flusher, canFlush := w.(http.Flusher)

	if len(resultFrame) > 0 {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", resultFrame)
		if canFlush {
			flusher.Flush()
		}
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", doneFrame)
	if canFlush {
		flusher.Flush()
	}
}

func newNLWebQueryID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "nlw_" + hex.EncodeToString(b[:])
}
