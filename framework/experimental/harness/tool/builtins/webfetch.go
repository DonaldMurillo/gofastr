package builtins

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type webFetchImpl struct {
	HTTPClient        *http.Client
	AllowPrivateHosts bool
}

const webFetchModelMaxBody = 32 << 10

var strippedHeaders = strings.Fields("authorization x-harness-token cookie")

func (webFetchImpl) Name() string        { return "WebFetch" }
func (webFetchImpl) Description() string { return "Fetch the body of a URL via HTTP GET." }
func (webFetchImpl) Mutating() bool      { return false }
func (webFetchImpl) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"url":{"type":"string","description":"HTTP(S) URL to fetch"},"headers":{"type":"object","description":"Extra request headers","additionalProperties":{"type":"string"}}},"required":["url"],"additionalProperties":false}`)
}
func (w webFetchImpl) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		URL     string
		Headers map[string]string
	}]("WebFetch", call.Input)
	if err != nil {
		return nil, err
	}
	if args.URL == "" {
		return nil, errors.New("WebFetch: url is required")
	}
	if err := netguard.CheckOutboundURL(args.URL, "WebFetch", w.AllowPrivateHosts); err != nil {
		return errorResult(err.Error()), nil
	}
	client, err := fetchClient(w.HTTPClient, w.AllowPrivateHosts)
	if err != nil {
		return errf("WebFetch: %v", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, args.URL, nil)
	if err != nil {
		return errf("WebFetch: build request: %v", err)
	}
	for k, v := range args.Headers {
		if !slices.Contains(strippedHeaders, strings.ToLower(k)) {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return errf("WebFetch: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return errf("WebFetch: read body: %v", err)
	}
	suffix := ""
	if n := len(body); n > webFetchModelMaxBody {
		body, suffix = body[:webFetchModelMaxBody], fmt.Sprintf("\n\n[... truncated %d more bytes of body, total %d. Increase webFetchModelMaxBody if needed.]", n-webFetchModelMaxBody, n)
	}
	res := textResult(fmt.Sprintf("HTTP %d %s\n%s%s", resp.StatusCode, resp.Status, body, suffix))
	res.IsError = resp.StatusCode >= 400
	return res, nil
}
func fetchClient(client *http.Client, allowPrivate bool) (*http.Client, error) {
	c := http.Client{Timeout: 10 * time.Second}
	if client != nil {
		c = *client
	}
	if c.Transport == nil {
		c.Transport = webFetchTransport()
	} else if !allowPrivate {
		tr, ok := c.Transport.(*http.Transport)
		if !ok {
			return nil, fmt.Errorf("the HTTP client's transport %T cannot carry the dial-time address check; use a nil or *http.Transport", c.Transport)
		}
		if c.Transport, ok = netguard.GuardPlainTransport(tr, "WebFetch"); !ok {
			return nil, errors.New("the HTTP client's transport has its own proxy or dialer, which the dial-time address check cannot reach")
		}
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if err := assertPublicHost(req.URL.Host); err != nil {
			return fmt.Errorf("redirect into internal address blocked: %w", err)
		}
		return nil
	}
	return &c, nil
}
func webFetchTransport() *http.Transport { return netguard.GuardedTransport(false, "WebFetch") }
func assertPublicHost(host string) error {
	return netguard.CheckOutboundURL("http://"+host, "WebFetch", false)
}
func isInternalIP(ip net.IP) bool { return netguard.IsInternal(ip) }
