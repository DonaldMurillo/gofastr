package rangeerr

import (
	"encoding/json"
	"net/http"
)

type RPCErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCErr) Error() string { return e.Message }

func Wrap(err error, errs []error) error {
	for _, err = range errs {
		return &RPCErr{Message: err.Error()} // want `rebuilds a \*RPCErr from an error's text:`
	}
	return nil
}

func H(w http.ResponseWriter, r *http.Request, xs []error) {
	var v any
	err := json.NewDecoder(r.Body).Decode(&v)
	for _, err = range xs {
		println("x")
	}
	http.Error(w, err.Error(), 500) // want `sends an internal error's text on a`
}
