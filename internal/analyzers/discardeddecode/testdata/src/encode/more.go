package encode

import "encoding/json"

type withChan struct{ C chan int }

type withFunc struct{ F func() }

type tagged struct {
	Name string
	Skip any `json:"-"`
	hide any
}

// A chan or func field cannot encode.
func chanAndFunc(c withChan, f withFunc) {
	_, _ = json.Marshal(c) // want `json.Marshal error discarded on a withChan`
	_, _ = json.Marshal(f) // want `json.Marshal error discarded on a withFunc`
}

// A literal that sets only a dash-tagged or unexported field encodes.
func literalSkips(v any) {
	_, _ = json.Marshal(tagged{Name: "n", Skip: v})
	_, _ = json.Marshal(tagged{Name: "n", hide: v})
}

// A literal is judged by what it sets: an any-typed map of strings
// encodes.
func literalValues(id string) {
	_, _ = json.Marshal(map[string]any{"ok": "yes", "id": id})
}
