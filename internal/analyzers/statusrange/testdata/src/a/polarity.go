package a

import "net/http"

// A one-sided bound proves nothing about the other side.
func LowerOnly(w http.ResponseWriter, e *Error) {
	if e.Code > 399 {
		w.WriteHeader(e.Code) // want `reaches WriteHeader`
	}
}

// A lower bound under 100 leaves 1-99 in the window.
func WideWindow(w http.ResponseWriter, e *Error) {
	if e.Code > 0 && e.Code < 600 {
		w.WriteHeader(e.Code) // want `reaches WriteHeader`
	}
}

// An equality with a value outside the window proves nothing.
func IsZero(w http.ResponseWriter, e *Error) {
	if e.Code == 0 {
		w.WriteHeader(e.Code) // want `reaches WriteHeader`
	}
}

// A clamp in the store's own block covers the value it stores.
func StoreClamped(w http.ResponseWriter, e *Error) {
	status := http.StatusOK
	if e != nil {
		status = e.Code
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}
	}
	w.WriteHeader(status)
}
