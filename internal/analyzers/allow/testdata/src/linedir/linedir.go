package linedir

import "encoding/json"

type v struct{ A int }

//line generated.tmpl:100
func standalone(b []byte) {
	var x v
	//gofastr:allow(discardeddecode) best-effort render of bytes already validated by the caller
	_ = json.Unmarshal(b, &x)
}

func trailing(b []byte) {
	var x v
	_ = json.Unmarshal(b, &x) //gofastr:allow(discardeddecode) best-effort render of bytes already validated by the caller
}
