package peerish

import "net/http"

type pusher struct {
	client *http.Client
	onDone func()
}

func newPusher() *pusher {
	c := &http.Client{}
	return &pusher{client: c}
}

func (p *pusher) drain(reqs []*http.Request) {
	go func() {
		for _, r := range reqs {
			_, _ = p.client.Do(r) // quiet: a client the package built runs net/http's own transport
		}
	}()
}

// The launcher's deferred recover runs on another stack than the goroutine.
func (p *pusher) finish() {
	defer func() { _ = recover() }()
	go func() {
		p.onDone() // want `recovercallback: p\.onDone is invoked with no recover in scope`
	}()
}
