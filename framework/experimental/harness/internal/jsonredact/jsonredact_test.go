package jsonredact

import (
	"encoding/json"
	"regexp"
	"testing"
)

func TestStringsRedactsDecodedText(t *testing.T) {
	re := regexp.MustCompile(`<[^>]*>`)
	want := `{"a":"x R","n":12345678901234567890,"b":["R",true]}`
	if out, ok := Strings([]byte(`{"a":"x <dom@x.com>","n":12345678901234567890,"b":["<k>",true]}`), func(s string) string { return re.ReplaceAllString(s, "R") }); !ok || string(out) != want || !json.Valid(out) {
		t.Fatalf("got %s ok=%v, want %s", out, ok, want)
	}
}
func TestStringsRefusesInvalidJSON(t *testing.T) {
	if _, ok := Strings([]byte(`{"a":"cut`), func(s string) string { return s }); ok {
		t.Error("invalid JSON accepted")
	}
}
func TestStringsKeepsEscapedQuotes(t *testing.T) {
	if out, ok := Strings([]byte(`{"a":"say \"hi\" \\","b":"k"}`), func(s string) string {
		if s == "k" {
			return "K"
		}
		return s
	}); !ok || string(out) != `{"a":"say \"hi\" \\","b":"K"}` {
		t.Errorf("got %s ok=%v", out, ok)
	}
}
func TestMembersPassesTheMemberName(t *testing.T) {
	in, got := []byte(`{"a" : "va", "env": {"K": "vk"}, "arr": ["e1", "e2"], "n": 1, "b": "vb"}`), map[string]string{}
	if out, ok := Members(in, func(key, s string) string { got[s] = key; return s }); !ok || string(out) != string(in) {
		t.Fatalf("Members changed untouched doc: ok=%v out=%s", ok, out)
	}
	for s, k := range map[string]string{"a": "", "va": "a", "env": "", "K": "", "vk": "K", "arr": "", "e1": "", "e2": "", "n": "", "b": "", "vb": "b"} {
		if got[s] != k {
			t.Errorf("string %q got key %q, want %q", s, got[s], k)
		}
	}
}
func TestRedactionWithQuotesStaysValidJSON(t *testing.T) {
	out, ok := Strings([]byte(`{"a":"secret"}`), func(s string) string {
		if s == "secret" {
			return `x" , "y\`
		}
		return s
	})
	var got map[string]string
	if !ok || !json.Valid(out) || json.Unmarshal(out, &got) != nil || got["a"] != `x" , "y\` {
		t.Fatalf("out=%s got=%v ok=%v", out, got, ok)
	}
}
func TestUnchangedStringsKeepTheirBytes(t *testing.T) {
	in := []byte(`{"a":"A\/b","n":1.50}`)
	if out, ok := Strings(in, func(s string) string { return s }); !ok || string(out) != string(in) {
		t.Fatalf("got %s, want %s", out, in)
	}
}
