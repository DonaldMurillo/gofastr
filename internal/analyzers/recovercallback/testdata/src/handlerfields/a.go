package handlerfields

import "net/http"

type job struct {
	w http.ResponseWriter
	r *http.Request
}

type Pool struct {
	OnError func(http.ResponseWriter, *http.Request, error)
	Handle  func(http.ResponseWriter, *http.Request) error
	jobs    chan job
}

func (p *Pool) Start() { go p.work() }

func (p *Pool) work() {
	for j := range p.jobs {
		p.OnError(j.w, j.r, nil) // want `p\.OnError is invoked with no recover in`
		_ = p.Handle(j.w, j.r)   // want `p\.Handle is invoked with no recover in`
	}
}
