package a

import (
	"net/http"
)

// A literal the defer only passes to a callee is armed only if the
// callee runs it: the inline clear still reports.
func (tw *timeoutWriter) deferPassesLiteral(run func(func())) {
	tw.hijacking = true
	http.NewResponseController(tw.w).Hijack()
	defer run(func() { tw.hijacking = false })
	tw.hijacking = false // want `deferreset: tw\.hijacking undoes tw\.hijacking`
}

// A handler launched with go cannot panic into this goroutine.
func (q *queue) launched(next http.Handler, w http.ResponseWriter, r *http.Request) {
	q.claim()
	go next.ServeHTTP(w, r)
	q.unclaim()
}

// A reset before the panic point closes the set: the second clear has
// nothing to undo.
func (r *runner) resetTwice(i int) error {
	r.busy = true
	r.busy = false
	err := r.OnStep(i)
	r.busy = false
	return err
}
