package openai

import (
	"encoding/json"
	"testing"
)

func assertJSON(t *testing.T, actual any, expected string) {
	t.Helper()
	raw, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != expected {
		t.Fatalf("got %s; want %s", raw, expected)
	}
}

func TestEntrypointsWire(t *testing.T) {
	exts := []string{".json", ".tar.gz"}
	file := File(exts...)
	meta, err := Entrypoints(Global(), Thread(), file)
	if err != nil {
		t.Fatal(err)
	}
	exts[0] = ".changed"
	if file.Extensions[0] != ".json" {
		t.Fatal("File aliases its input")
	}
	file.Extensions[0] = ".changed"
	assertJSON(t, meta, `{"openai/ui":{"entrypoints":[{"type":"global"},{"type":"thread"},{"type":"file","extensions":[".json",".tar.gz"]}]}}`)
}

func TestInvalidEntrypoints(t *testing.T) {
	cases := [][]Entrypoint{
		nil, {Global(), Global()}, {{Type: "unknown"}},
		{{Type: "thread", Extensions: []string{".txt"}}},
		{File()}, {File("text/plain")}, {File(".")}, {File(".txt", ".TXT")},
		{File(".a/b")}, {File(".a b")}, {File(".txt,.json")},
	}
	for _, entries := range cases {
		if meta, err := Entrypoints(entries...); err == nil || meta != nil {
			t.Fatalf("accepted invalid entries: %v", entries)
		}
	}
}

func TestDisplayMetadataWire(t *testing.T) {
	modes := []DisplayMode{Inline, Fullscreen}
	meta, err := DisplayMetadata(modes, Inline)
	if err != nil {
		t.Fatal(err)
	}
	modes[0] = "invalid"
	assertJSON(t, meta, `{"openai/ui":{"availableDisplayModes":["inline","fullscreen"],"preferredDisplayMode":"inline"}}`)
}

func TestDisplayMetadataValidation(t *testing.T) {
	cases := []struct {
		available []DisplayMode
		preferred DisplayMode
	}{
		{[]DisplayMode{"pip"}, ""},
		{[]DisplayMode{Inline, Inline}, ""},
		{[]DisplayMode{Inline}, Fullscreen},
		{nil, "pip"},
	}
	for _, c := range cases {
		if meta, err := DisplayMetadata(c.available, c.preferred); err == nil || meta != nil {
			t.Fatalf("accepted invalid modes: %v", c)
		}
	}
	if meta, err := DisplayMetadata(nil, ""); meta != nil || err != nil {
		t.Fatalf("empty metadata should preserve legacy defaults: %v, %v", meta, err)
	}
}
