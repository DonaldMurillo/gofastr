package framework

import (
	"encoding/json"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

func TestModuleHTTPFrameFitsAgreesWithCodec(t *testing.T) {
	const capBytes = 4096
	seen := map[bool]bool{}
	for n := 3800; n <= 4000; n++ {
		params := moduleproto.HTTPRequestParams{RequestID: "r", RouteID: "x", Method: "POST", BodyB64: strings.Repeat("A", n)}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		codec, err := moduleproto.NewCodec(strings.NewReader(""), io.Discard, capBytes)
		if err != nil {
			t.Fatal(err)
		}
		id := uint64(math.MaxUint64)
		wrote := codec.WriteFrame(&moduleproto.Frame{JSONRPC: "2.0", ID: &id, Method: moduleproto.MethodHTTP, Params: raw}) == nil
		if fits := moduleHTTPFrameFits(params, capBytes); fits != wrote {
			t.Fatalf("body of %d bytes: proxy says fits %v, codec wrote %v", n, fits, wrote)
		}
		seen[wrote] = true
	}
	if !seen[true] || !seen[false] {
		t.Fatalf("the bodies never crossed the cap: %v", seen)
	}
}
