package openai

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/battery/ai"
	"strings"
	"testing"
)

func TestExplicitBilling(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatal("missing key")
	}
	m := ai.Model{ID: "m"}
	if _, err := New("sample", m, m); err == nil {
		t.Fatal("ambiguous model")
	}
	p, err := New("sample", m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v %#v", p, p), "sample") {
		t.Fatal("key formatted")
	}
	if err = p.Stream(t.Context(), ai.Request{Model: "other"}, nil); err != ai.ErrUnsupported {
		t.Fatal(err)
	}
}
