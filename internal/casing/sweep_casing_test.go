package casing

import "testing"

func TestUpperFirstTakesAnyLetter(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"send":     "Send",
		"Send":     "Send",
		"éditer":   "Éditer",
		"発送":       "発送",
		"1st":      "1st",
		"\xffsend": "\xffsend",
	} {
		if got := UpperFirst(in); got != want {
			t.Errorf("UpperFirst(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConversionsAndMappings(t *testing.T) {
	for in, want := range map[string]string{
		"":           "",
		"id":         "id",
		"created_at": "createdAt",
		"a__b":       "aB",
		"x_1":        "x1",
		"a_é":        "aé",
		"Title":      "Title",
		"_note":      "Note",
	} {
		if got := ToCamel(in); got != want {
			t.Errorf("ToCamel(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", "ID": "i_d", "createdAt": "created_at", "Name": "name"} {
		if got := ToSnake(in); got != want {
			t.Errorf("ToSnake(%q) = %q, want %q", in, got, want)
		}
	}
	if got := MapToCamel(map[string]any{"author_id": 1}); got["authorId"] != 1 || len(got) != 1 {
		t.Errorf("MapToCamel = %v", got)
	}
	if got := MapToSnake(map[string]any{"authorId": 1}); got["author_id"] != 1 || len(got) != 1 {
		t.Errorf("MapToSnake = %v", got)
	}
}
