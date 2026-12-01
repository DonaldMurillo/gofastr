package moduleproto

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestEncodeFrameCapCountsTheFrameOnly(t *testing.T) {
	f := &Frame{JSONRPC: "2.0", Method: MethodHTTP, Params: json.RawMessage(`{"a":1}`)}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := EncodeFrame(f, len(body)); err != nil || string(got) != string(body) {
		t.Fatalf("a frame of exactly the cap: %q, %v", got, err)
	}
	var over *OvercapError
	if _, err := EncodeFrame(f, len(body)-1); !errors.As(err, &over) || over.Size != len(body) || over.Cap != len(body)-1 {
		t.Fatalf("a frame one byte over the cap: %v, want *OvercapError{%d, %d}", err, len(body), len(body)-1)
	}
	if _, err := EncodeFrame(nil, 100); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("nil frame: %v, want ErrInvalidFrame", err)
	}
}
