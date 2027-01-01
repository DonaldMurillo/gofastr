// Package cdn purges shared pages by tag at Cloudflare and Fastly. Hand one to uihost.WithPageCDN.
package cdn

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const (
	requestTimeout = 15 * time.Second
	maxAnswerBytes = 64 << 10
	maxMessageLen  = 200
)

// CDN tags pages for one CDN and purges them by tag. It is safe for concurrent use.
type CDN struct {
	name      string
	tagHeader string
	separator string
	base      string
	client    *http.Client
	request   func(ctx context.Context, base string, tags []string) (*http.Request, error)
	token     string
	refused   func(body []byte, tags []string) string // what an answer of 200 says went wrong, or ""
}

// Option changes how a [CDN] reaches its API.
type Option func(*CDN)

// WithBaseURL sends the purges to url instead of the vendor's API host.
func WithBaseURL(url string) Option {
	return func(c *CDN) { c.base = strings.TrimSuffix(url, "/") }
}

// WithHTTPClient sends the purges through a copy of client, for its transport and timeout. The copy
// gives up after 15 seconds when client has no timeout, and follows no redirect whatever client
// does, since a redirect would carry the token along. A nil client is the default one.
func WithHTTPClient(client *http.Client) Option {
	return func(c *CDN) {
		if client == nil {
			client = &http.Client{Timeout: requestTimeout}
		}
		c.client = client
	}
}

// Cloudflare returns the CDN for one Cloudflare zone. apiToken needs the zone's Cache Purge
// permission. It panics when either is empty.
func Cloudflare(zoneID, apiToken string, opts ...Option) *CDN {
	mustHave("Cloudflare", "zone id", zoneID)
	mustHave("Cloudflare", "API token", apiToken)
	return build(&CDN{
		name: "Cloudflare", token: apiToken, tagHeader: "Cache-Tag", separator: ",", base: "https://api.cloudflare.com/client/v4",
		request: func(ctx context.Context, base string, tags []string) (*http.Request, error) {
			body, err := json.Marshal(map[string][]string{"tags": tags})
			if err != nil {
				return nil, err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/zones/"+url.PathEscape(zoneID)+"/purge_cache", strings.NewReader(string(body)))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+apiToken)
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		},
		refused: cloudflareRefusal,
	}, opts)
}

// Fastly returns the CDN for one Fastly service. apiToken needs the purge_select scope. It panics
// when either is empty.
func Fastly(serviceID, apiToken string, opts ...Option) *CDN {
	mustHave("Fastly", "service id", serviceID)
	mustHave("Fastly", "API token", apiToken)
	return build(&CDN{
		name: "Fastly", token: apiToken, tagHeader: "Surrogate-Key", separator: " ", base: "https://api.fastly.com",
		request: func(ctx context.Context, base string, tags []string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/service/"+url.PathEscape(serviceID)+"/purge", nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Fastly-Key", apiToken)
			req.Header.Set("Surrogate-Key", strings.Join(tags, " "))
			req.Header.Set("Accept", "application/json")
			return req, nil
		},
		refused: fastlyRefusal,
	}, opts)
}

func mustHave(cdn, what, value string) {
	if strings.TrimSpace(value) == "" {
		panic("cdn: " + cdn + " needs a " + what)
	}
}

func build(c *CDN, opts []Option) *CDN {
	c.client = &http.Client{Timeout: requestTimeout}
	for _, opt := range opts {
		opt(c)
	}
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Timeout <= 0 {
		client.Timeout = requestTimeout
	}
	c.client = &client
	return c
}

// TagHeader returns the response header that names a page's tags to the CDN.
func (c *CDN) TagHeader(tags []string) (name, value string) {
	return c.tagHeader, strings.Join(tags, c.separator)
}

// Purge drops every cached page that carries one of tags. A refusal is an [Error].
func (c *CDN) Purge(ctx context.Context, tags []string) error {
	req, err := c.request(ctx, c.base, tags)
	if err != nil {
		return fmt.Errorf("cdn: %s: %w", c.name, err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("cdn: %s: %w", c.name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return fmt.Errorf("cdn: %s: read the answer: %w", c.name, err)
	}
	refused := c.refused(body, tags)
	if resp.StatusCode == http.StatusOK && refused == "" {
		return nil
	}
	if refused == "" {
		refused = string(body)
	}
	return &Error{
		CDN: c.name, Status: resp.StatusCode, Message: c.message(refused),
		retryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
}

// Error is a purge the CDN refused.
type Error struct {
	CDN     string
	Status  int
	Message string

	retryAfter time.Duration
}

func (e *Error) Error() string {
	return fmt.Sprintf("cdn: %s refused the purge with status %d: %s", e.CDN, e.Status, e.Message)
}

// RetryAfter returns how long the CDN asked to be left alone, or zero.
func (e *Error) RetryAfter() time.Duration { return e.retryAfter }

func retryAfter(v string, now time.Time) time.Duration {
	if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
		return time.Duration(min(max(0, n), 24*60*60)) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

func cloudflareRefusal(body []byte, _ []string) string {
	var answer struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	switch err := json.Unmarshal(body, &answer); {
	case err != nil:
		return "the answer is not JSON: " + string(body)
	case len(answer.Errors) > 0:
		return fmt.Sprintf("%s (code %d)", answer.Errors[0].Message, answer.Errors[0].Code)
	case !answer.Success:
		return "the answer does not say success"
	}
	return ""
}

// fastlyRefusal is "" when the answer holds the id of a purge for every tag.
func fastlyRefusal(body []byte, tags []string) string {
	var answer map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&answer); err != nil {
		return "the answer is not a JSON object: " + string(body)
	}
	for _, t := range tags {
		if id, _ := answer[t].(string); id != "" {
			continue
		}
		if msg, _ := answer["msg"].(string); msg != "" {
			return msg
		}
		return "the answer names no purge of " + t
	}
	return ""
}

// message is the CDN's answer s as an error may show it: an answer can echo the token.
func (c *CDN) message(s string) string {
	s = textsafe.SanitizeControlBytes(strings.ToValidUTF8(s, ""))
	s = strings.ReplaceAll(s, c.token, "[redacted]")
	if len(s) > maxMessageLen {
		s = strings.ToValidUTF8(s[:maxMessageLen], "") + "..."
	}
	return s
}
