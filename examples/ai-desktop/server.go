package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
)

const address = "127.0.0.1:17861"
const projectPath = "/field-guide/tickets"

// The demo application session maps to one project. This process needs
// neither an inference provider nor access to the Desktop profile.
func serveProject(key string) error {
	dir, err := desktop.DataDir(appID + ".server")
	if err != nil {
		return err
	}
	db, err := localapp.OpenDB(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	p := localProject{db: db, owner: "field-guide"}
	if err := initProject(context.Background(), p); err != nil {
		return err
	}
	server := http.Server{Addr: address, Handler: projectHandler(p, key), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	return server.ListenAndServe()
}

func projectHandler(p project, key string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(key) < 32 || r.Host != address || r.URL.Path != projectPath || r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case "GET":
			items, err := p.list(r.Context())
			if err != nil {
				w.WriteHeader(500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(items)
		case "POST":
			var t ticket
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if !handler.IsJSONContentType(r.Header.Get("Content-Type")) || handler.Bind(r, &t) != nil || p.create(r.Context(), t) != nil {
				w.WriteHeader(400)
				return
			}
			w.WriteHeader(201)
		default:
			w.WriteHeader(405)
		}
	})
}

type sharedProject struct {
	key       string
	transport http.RoundTripper
}

func (p sharedProject) request(ctx context.Context, method string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+address+projectPath, bytes.NewReader(body))
	if err != nil {
		return nil, denied
	}
	req.Header.Set("Authorization", "Bearer "+p.key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Second, Transport: p.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, denied
	}
	return res, nil
}

func (p sharedProject) list(ctx context.Context) ([]issue, error) {
	res, err := p.request(ctx, "GET", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var items []issue
	raw, err := io.ReadAll(io.LimitReader(res.Body, 256<<10))
	if res.StatusCode != 200 || err != nil || json.Unmarshal(raw, &items) != nil || len(items) > 20 {
		return nil, denied
	}
	return items, nil
}

func (p sharedProject) create(ctx context.Context, t ticket) error {
	if validate(t) != nil {
		return denied
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return denied
	}
	res, err := p.request(ctx, "POST", raw)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 201 {
		return denied
	}
	return nil
}
