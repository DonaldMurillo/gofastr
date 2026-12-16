// Package responses implements the shared public OpenAI wire protocol.
package responses

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/ai"
)

// Client owns transport only. Credentials are supplied per call.
type Client struct{ Transport http.RoundTripper }

func (c Client) do(ctx context.Context, key string, body []byte) (*http.Response, error) {
	method, path := "GET", "models"
	if body != nil {
		method, path = "POST", "responses"
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.openai.com/v1/"+path, bytes.NewReader(body))
	if err != nil || key == "" {
		return nil, ai.ErrUnauthorized
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
	}
	client := http.Client{Transport: c.Transport, Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ai.ErrUnavailable
	}
	if res.StatusCode == 200 {
		return res, nil
	}
	res.Body.Close()
	switch res.StatusCode {
	case 403:
		return nil, ai.ErrUnsupported
	case 401:
		return nil, ai.ErrUnauthorized
	case 429:
		return nil, ai.ErrLimit
	case 400, 404:
		return nil, ai.ErrUnsupported
	default:
		return nil, ai.ErrUnavailable
	}
}

func (c Client) Models(ctx context.Context, key string, plan bool) ([]ai.Model, error) {
	res, err := c.do(ctx, key, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var catalog listing
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20+1))
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, &catalog) != nil {
		return nil, ai.ErrUnavailable
	}
	if plan {
		return catalog.listed()
	}
	var models []ai.Model

	if catalog.Data == nil {
		return nil, ai.ErrUnavailable
	}
	for _, m := range catalog.Data {
		if m.ID != "" && len(m.ID) <= 200 {
			models = append(models, ai.Model{ID: m.ID})
		}
	}
	return models, nil
}

func (c Client) Stream(ctx context.Context, key string, q ai.Request, yield ai.Yield) error {
	if yield == nil {
		return ai.ErrInvalid
	}
	if err := q.Validate(); err != nil {
		return err
	}
	payload := map[string]any{"model": q.Model, "stream": true, "store": false, "input": []map[string]string{{"role": "user", "content": q.Input}}}
	if q.Instructions != "" {
		payload["instructions"] = q.Instructions
	}
	if s := q.Schema; s != nil {
		payload["text"] = map[string]any{"format": map[string]any{"type": "json_schema", "strict": true, "name": s.Name, "schema": s.Definition}}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ai.ErrInvalid
	}
	res, err := c.do(ctx, key, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if header := res.Header.Get("Content-Type"); header != "" {
		if typ, _, _ := mime.ParseMediaType(header); typ != "text/event-stream" {
			return ai.ErrIncomplete
		}
	}
	return consume(ctx, res.Body, yield)
}

func consume(ctx context.Context, r io.Reader, yield ai.Yield) error {
	scan := bufio.NewScanner(io.LimitReader(r, 16<<20))
	scan.Buffer(nil, 2<<20)
	var data strings.Builder
	var event string
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scan.Text()
		if line != "" {
			k, v, _ := strings.Cut(line, ":")
			v = strings.TrimPrefix(v, " ")
			switch k {
			case "event":
				event = v
			case "data":
				data.WriteString(v)
				data.WriteByte('\n')
			}
			continue
		}
		if data.Len() == 0 {
			event = ""
			continue
		}
		done, err := dispatch(event, data.String(), yield)
		if err != nil {
			return err
		}
		if done {
			return ctx.Err()
		}
		data.Reset()
		event = ""

	}
	return streamFailure(ctx, scan.Err())
}
func streamFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ai.ErrUnavailable
	}
	return ai.ErrIncomplete
}

type listing struct {
	Data   []struct{ ID string }
	Models []struct{ Slug, Visibility string }
}

func (catalog listing) listed() ([]ai.Model, error) {
	var models []ai.Model
	if catalog.Models == nil {
		return nil, ai.ErrUnavailable
	}
	for _, m := range catalog.Models {
		if m.Visibility == "list" && m.Slug != "" && len(m.Slug) <= 200 {
			models = append(models, ai.Model{ID: m.Slug})
		}
	}
	return models, nil
}

func dispatch(event, data string, yield ai.Yield) (bool, error) {
	var msg struct {
		Type     string           `json:"type"`
		Delta    *string          `json:"delta"`
		Error    *json.RawMessage `json:"error"`
		Response struct {
			Status     string           `json:"status"`
			Error      *json.RawMessage `json:"error"`
			Incomplete *json.RawMessage `json:"incomplete_details"`
		} `json:"response"`
	}
	if jsonv2.Unmarshal([]byte(data), &msg) != nil || msg.Error != nil || msg.Type == "" || event != "" && event != msg.Type {
		return false, ai.ErrIncomplete
	}

	switch msg.Type {
	case "response.output_text.delta":
		if msg.Delta == nil {
			return false, ai.ErrIncomplete
		}
		if err := yield(*msg.Delta); err != nil {
			return false, err
		}
	case "response.completed":
		if msg.Response.Status != "completed" || msg.Response.Error != nil || msg.Response.Incomplete != nil {
			return false, ai.ErrIncomplete
		}
		return true, nil
	case "error", "response.error", "response.failed", "response.incomplete", "response.refusal.delta", "response.refusal.done":
		return false, ai.ErrIncomplete
	}
	return false, nil
}
