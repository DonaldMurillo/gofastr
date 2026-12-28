// Package swapped passes one writer through helpers that name it in a different position each time. A walk in map
// order marks a different parameter on some runs, so the same shape stands here several times.
package swapped

import "net/http"

func discard() http.ResponseWriter { return nil }

func a1(y http.ResponseWriter) { a2(discard(), y) } // want a1:`writesResponse\[0\]`

func a2(a, b http.ResponseWriter) { // want a2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	a3(a)
}

func a3(c http.ResponseWriter) { c.WriteHeader(200) } // want a3:`writesResponse\[0\]`

func A(w http.ResponseWriter, r *http.Request) { // want A:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	a1(w) // want `this response write runs after a deferred`
}

func b1(y http.ResponseWriter) { b2(discard(), y) } // want b1:`writesResponse\[0\]`

func b2(a, b http.ResponseWriter) { // want b2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	b3(a)
}

func b3(c http.ResponseWriter) { c.WriteHeader(200) } // want b3:`writesResponse\[0\]`

func B(w http.ResponseWriter, r *http.Request) { // want B:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	b1(w) // want `this response write runs after a deferred`
}

func c1(y http.ResponseWriter) { c2(discard(), y) } // want c1:`writesResponse\[0\]`

func c2(a, b http.ResponseWriter) { // want c2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	c3(a)
}

func c3(c http.ResponseWriter) { c.WriteHeader(200) } // want c3:`writesResponse\[0\]`

func C(w http.ResponseWriter, r *http.Request) { // want C:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	c1(w) // want `this response write runs after a deferred`
}

func d1(y http.ResponseWriter) { d2(discard(), y) } // want d1:`writesResponse\[0\]`

func d2(a, b http.ResponseWriter) { // want d2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	d3(a)
}

func d3(c http.ResponseWriter) { c.WriteHeader(200) } // want d3:`writesResponse\[0\]`

func D(w http.ResponseWriter, r *http.Request) { // want D:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	d1(w) // want `this response write runs after a deferred`
}

func e1(y http.ResponseWriter) { e2(discard(), y) } // want e1:`writesResponse\[0\]`

func e2(a, b http.ResponseWriter) { // want e2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	e3(a)
}

func e3(c http.ResponseWriter) { c.WriteHeader(200) } // want e3:`writesResponse\[0\]`

func E(w http.ResponseWriter, r *http.Request) { // want E:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	e1(w) // want `this response write runs after a deferred`
}

func f1(y http.ResponseWriter) { f2(discard(), y) } // want f1:`writesResponse\[0\]`

func f2(a, b http.ResponseWriter) { // want f2:`writesResponse\[0 1\]`
	b.WriteHeader(200)
	f3(a)
}

func f3(c http.ResponseWriter) { c.WriteHeader(200) } // want f3:`writesResponse\[0\]`

func F(w http.ResponseWriter, r *http.Request) { // want F:`writesResponse\[0\]`
	defer func() { w.WriteHeader(500) }()
	f1(w) // want `this response write runs after a deferred`
}
