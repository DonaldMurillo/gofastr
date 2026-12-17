package chatgpt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
	"github.com/DonaldMurillo/gofastr/core/jcs"
)

const issuer = "https://auth.openai.com"
const resource = "https://api.openai.com/v1"

type discovery struct {
	Issuer        string `json:"issuer"`
	Authorization string `json:"authorization_endpoint"`
	Token         string `json:"token_endpoint"`
	Revoke        string `json:"revocation_endpoint"`
	Keys          string `json:"jwks_uri"`
}

func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == "auth.openai.com" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Path != ""
}

func (s *Session) request(ctx context.Context, endpoint string, form url.Values, dest any) error {
	if !validEndpoint(endpoint) {
		return ai.ErrUnavailable
	}
	method := "GET"
	if form != nil {
		method = "POST"
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return ai.ErrUnavailable
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	c := http.Client{Timeout: 20 * time.Second, Transport: s.api.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ai.ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode == 400 || res.StatusCode == 401 {
		return ai.ErrUnauthorized
	}
	if res.StatusCode != 200 {
		return ai.ErrUnavailable
	}
	if dest == nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		return ai.ErrUnavailable
	}
	if _, err = jcs.CanonicalizeJSON(b); err != nil || json.Unmarshal(b, dest) != nil {
		return ai.ErrUnavailable
	}
	return nil
}

func (s *Session) discover(ctx context.Context) (discovery, error) {
	var d discovery
	if err := s.request(ctx, issuer+"/.well-known/openid-configuration", nil, &d); err != nil {
		return d, err
	}
	if d.Issuer != issuer || !validEndpoint(d.Keys) || !validEndpoint(d.Authorization) || !validEndpoint(d.Token) || d.Revoke != "" && !validEndpoint(d.Revoke) {
		return discovery{}, ai.ErrUnavailable
	}
	return d, nil
}

type tokens struct {
	Access   string      `json:"access_token"`
	Refresh  string      `json:"refresh_token"`
	ID       string      `json:"id_token"`
	Kind     string      `json:"token_type"`
	Life     int64       `json:"expires_in"`
	Earliest refreshTime `json:"earliest_refresh_at"`
	Scope    string      `json:"scope"`
}

// Explicit null and empty identity or scope fields are invalid. Only
// omission on a refresh is permission to retain the prior binding.
func (t *tokens) UnmarshalJSON(data []byte) error {
	type wire tokens
	var fields map[string]json.RawMessage
	var v wire
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(data, &v) != nil {
		return ai.ErrUnauthorized
	}
	if fields["scope"] != nil && v.Scope == "" || fields["id_token"] != nil && v.ID == "" {
		return ai.ErrUnauthorized
	}
	*t = tokens(v)
	return nil
}

type refreshTime int64

func (t *refreshTime) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var text string
		if json.Unmarshal(b, &text) != nil {
			return ai.ErrUnauthorized
		}
		when, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return ai.ErrUnauthorized
		}
		*t = refreshTime(when.Unix())
		return nil
	}
	var seconds int64
	if json.Unmarshal(b, &seconds) != nil || seconds <= 0 {
		return ai.ErrUnauthorized
	}
	*t = refreshTime(seconds)
	return nil
}
