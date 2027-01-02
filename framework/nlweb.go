package framework

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// NLWebDefaultPath is the conventional NLWeb natural-language query endpoint.
const NLWebDefaultPath = "/ask"

const (
	maxNLWebQueryIDBytes = 128
	maxNLWebQueryBytes   = 2048
	maxNLWebPrevItems    = 32
)

// NLWebConfig configures an NLWeb natural-language query endpoint (GET and POST
// at Path, default "/ask") returning Schema.org JSON responses.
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

// WithNLWeb mounts an NLWeb /ask endpoint (GET and POST) answering Schema.org
// JSON responses (streaming SSE is not served on /ask per runtime/sse-is-push-only).
// Panics when cfg.Query is nil or cfg.Path is invalid.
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

func (a *App) writeNLWebError(w http.ResponseWriter, status int, payload ardErrorBody) {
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

func (a *App) writeNLWebDecodeError(w http.ResponseWriter, err error) {
	var pErr nlwebParamError
	if errors.As(err, &pErr) {
		a.writeNLWebError(w, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: pErr.msg})
		return
	}
	if errors.Is(err, errARDBodyTooLarge) {
		a.writeNLWebError(w, http.StatusRequestEntityTooLarge, ardErrorBody{ErrorCode: "REQUEST_TOO_LARGE", Message: "request body exceeds 1 MiB limit"})
		return
	}
	detail := "invalid JSON request body"
	if d := handler.JSONErrorDetail(err); d != nil {
		detail = d.Error()
	}
	a.writeNLWebError(w, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: detail})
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

func validateNLWebRequest(req *NLWebRequest) error {
	if req.Streaming {
		return nlwebParamError{msg: "streaming SSE mode is not supported on /ask; use JSON mode"}
	}
	if strings.TrimSpace(req.Query) == "" {
		return nlwebParamError{msg: "query is required"}
	}
	if len(req.Query) > maxNLWebQueryBytes {
		return nlwebParamError{msg: "query exceeds maximum length"}
	}
	if len(req.DecontextualizedQuery) > maxNLWebQueryBytes {
		return nlwebParamError{msg: "decontextualized_query exceeds maximum length"}
	}
	if err := validateNLWebPrev(req.Prev); err != nil {
		return err
	}
	if req.QueryID == "" {
		req.QueryID = newNLWebQueryID()
	} else if !isValidNLWebQueryID(req.QueryID) {
		return nlwebParamError{msg: "invalid query_id"}
	}
	req.Mode = cmp.Or(req.Mode, "list")
	switch req.Mode {
	case "list", "summarize", "generate":
		return nil
	default:
		return nlwebParamError{msg: "mode must be one of list, summarize, generate"}
	}
}

func validateNLWebPrev(prev []string) error {
	if len(prev) > maxNLWebPrevItems {
		return nlwebParamError{msg: "prev exceeds maximum item count"}
	}
	for _, p := range prev {
		if len(p) > maxNLWebQueryBytes {
			return nlwebParamError{msg: "prev item exceeds maximum length"}
		}
	}
	return nil
}

func (a *App) handleNLWeb(w http.ResponseWriter, r *http.Request) {
	if a.nlweb == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost && !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		a.writeNLWebError(w, http.StatusUnsupportedMediaType, ardErrorBody{
			ErrorCode: "UNSUPPORTED_MEDIA_TYPE",
			Message:   "Content-Type must be application/json",
		})
		return
	}
	req, err := parseNLWebRequest(w, r)
	if err == nil {
		err = validateNLWebRequest(&req)
	}
	if err != nil {
		a.writeNLWebDecodeError(w, err)
		return
	}
	base := a.resolveWellKnownBase(r)
	defaultSite := a.nlwebDefaultSite(base)
	req.Site = cmp.Or(req.Site, defaultSite)

	results, err := a.nlweb.Query(r.Context(), req)
	if err != nil {
		slog.Warn("nlweb: query failed", "error", err)
		a.writeNLWebError(w, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "query failed"})
		return
	}
	a.writeNLWebJSON(w, r, map[string]any{
		"query_id": req.QueryID,
		"results":  normalizeNLWebResults(base, defaultSite, results),
	})
}

func (a *App) nlwebDefaultSite(base string) string {
	if a.nlweb.Site != "" {
		return a.nlweb.Site
	}
	if u, err := url.Parse(base); err == nil {
		return u.Hostname()
	}
	return ""
}

func normalizeNLWebResults(base, defaultSite string, results []NLWebResult) []NLWebResult {
	out := make([]NLWebResult, 0, len(results))
	for _, res := range results {
		res.URL = sanitizeNLWebResultURL(base, res.URL)
		res.Site = cmp.Or(res.Site, defaultSite)
		res.Score = max(0, min(100, res.Score))
		out = append(out, res)
	}
	return out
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
	if r.Method == http.MethodPost {
		return parseNLWebPostRequest(w, r)
	}
	return parseNLWebGetRequest(r)
}

func parseNLWebPostRequest(w http.ResponseWriter, r *http.Request) (NLWebRequest, error) {
	var body nlwebPostBody
	if err := decodeARDBody(w, r, &body); err != nil {
		return NLWebRequest{}, err
	}
	prev, err := parseNLWebPostPrev(body.Prev)
	if err != nil {
		return NLWebRequest{}, err
	}
	return NLWebRequest{
		Query:                 strings.TrimSpace(body.Query),
		Site:                  strings.TrimSpace(body.Site),
		Prev:                  prev,
		DecontextualizedQuery: strings.TrimSpace(body.DecontextualizedQuery),
		QueryID:               body.QueryID,
		Mode:                  strings.TrimSpace(body.Mode),
		Streaming:             body.Streaming != nil && *body.Streaming,
	}, nil
}

func parseNLWebGetRequest(r *http.Request) (NLWebRequest, error) {
	q := r.URL.Query()
	streaming, err := parseNLWebStreamingFlag(q.Get("streaming"))
	if err != nil {
		return NLWebRequest{}, err
	}
	return NLWebRequest{
		Query:                 strings.TrimSpace(q.Get("query")),
		Site:                  strings.TrimSpace(q.Get("site")),
		Prev:                  parseNLWebPrevQuery(q["prev"]),
		DecontextualizedQuery: strings.TrimSpace(q.Get("decontextualized_query")),
		QueryID:               q.Get("query_id"),
		Mode:                  strings.TrimSpace(q.Get("mode")),
		Streaming:             streaming,
	}, nil
}

func parseNLWebStreamingFlag(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, nlwebParamError{msg: "streaming must be true or false"}
	}
}

func parseNLWebPrevQuery(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	if len(values) > 1 {
		return trimNonEmptyStrings(values)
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
	return splitNonEmptyCSV(raw)
}

func trimNonEmptyStrings(values []string) []string {
	var out []string
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func splitNonEmptyCSV(raw string) []string {
	var out []string
	for p := range strings.SplitSeq(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func newNLWebQueryID() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return "nlw-" + hex.EncodeToString(buf[:])
}
