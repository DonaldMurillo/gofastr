package middleware

import (
	"net/http"
	"runtime/debug"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/panicstack"
)

// Observation is one finished request, as Observe saw it.
type Observation struct {
	Request  *http.Request
	Status   int
	Started  time.Time
	Duration time.Duration
	// Panic is the value the handler panicked with, and Stack the frames that raised it.
	Panic any
	Stack string
}

// Observe returns middleware that calls done once after each request, panicked ones included; the panic goes on to
// Recovery. Mount it inside Timeout to see the handler's own stack.
func Observe(done func(Observation)) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen := Observation{Request: r, Started: time.Now()}
			ww := newStatusWriter(w)
			defer func() {
				v := recover()
				if v != nil {
					val, stack, _ := unwrapPanic(v)
					if stack == nil {
						stack = debug.Stack()
					}
					seen.Panic, seen.Stack = val, panicstack.Origin(string(stack))
					ww.status = panickedStatus(w, ww.wroteHeader, ww.status)
				}
				seen.Status, seen.Duration = ww.status, time.Since(seen.Started)
				done(seen)
				if v != nil {
					panic(v)
				}
			}()
			next.ServeHTTP(ww, r)
		})
	}
}
