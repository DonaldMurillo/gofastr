package declaredclient

import (
	"io"
	"net/http"
)

type Relay struct{ client *http.Client }

func New(insecure bool) *Relay {
	var c *http.Client
	if insecure {
		c = &http.Client{Transport: http.DefaultTransport}
	} else {
		c = &http.Client{}
	}
	return &Relay{client: c}
}

func (s *Relay) Start(req *http.Request) { go s.forward(req) }

func (s *Relay) forward(req *http.Request) {
	resp, err := s.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
}
