package filesplit

import "net/http"

type S struct{ hc *http.Client }

func New() *S { return &S{hc: &http.Client{}} } // want `http\.Client with no CheckRedirect on a credential\-bearing`
