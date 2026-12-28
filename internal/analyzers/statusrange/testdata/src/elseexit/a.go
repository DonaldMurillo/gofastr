package elseexit

import "net/http"

type E struct{ Code int }

func (e *E) next() int { return e.Code * 7 }

func H(w http.ResponseWriter, e *E) {
	code := e.Code
	if code >= 100 && code <= 999 {
		code = e.next()
	} else {
		return
	}
	w.WriteHeader(code) // want `a status that is neither constant nor`
}

func H2(w http.ResponseWriter, es []*E) {
	code := 200
	for _, e := range es {
		code = e.Code
	}
	if code < 100 || code > 999 {
		code = 500
	}
	w.WriteHeader(code)
}

func H3(w http.ResponseWriter, codes []int) {
	var code int
	for _, code = range codes {
		if code < 100 || code > 999 {
			continue
		}
		w.WriteHeader(code)
	}
}
