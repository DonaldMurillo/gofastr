package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type ownedRole struct {
	Role string `header:"X-Role"`
}

type ownedNone struct {
	Name string `json:"name"`
}

type ownedOuter struct{ ownedRole }

type (
	ownedOnlyEmbeds struct {
		ownedRole
		ownedNone
	}
	ownedDeepEmbed struct {
		ownedOuter
		Name string `json:"name"`
	}
	ownedNested struct {
		Inner ownedRole `json:"inner"`
	}
	ownedNestedUnderTag struct {
		ID    string     `path:"id"`
		Inner *ownedRole `json:"inner"`
	}
	ownedByOption struct {
		Role ownedRoleOption `json:"role"`
	}
	ownedRoleOption struct {
		Meta ownedRole `json:",embed"`
	}
	ownedTwin struct {
		Inner struct {
			ownedRole
			Lower string `json:"role"`
		} `json:"inner"`
	}
	ownedTwinLast struct {
		Inner struct {
			Lower string `json:"role"`
			ownedRole
		} `json:"inner"`
	}
	ownedInMap struct {
		Inner map[string][]ownedRole `json:"inner"`
	}
)

func bindInto[T any](body string) (string, error) {
	var dst T
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	err := Bind(r, &dst)
	written, _ := json.Marshal(dst)
	return string(written), err
}

func toolInto[T any](body string) (string, error) {
	var params map[string]any
	if err := json.Unmarshal([]byte(body), &params); err != nil {
		return "", err
	}
	out, err := ToolAdapter(Handler[T, T](func(_ context.Context, in T) (T, error) { return in, nil }))(context.Background(), params)
	written, _ := json.Marshal(out)
	return string(written), err
}

// The walk that keeps a body off a header, query or path field stopped at a
// struct with no field of its own, was skipped when the outer struct had no
// such tag, and missed maps, lists at the top and a key in other case, which
// the decoder still matches.
func TestBodyCannotReachSourceOwnedField(t *testing.T) {
	for _, c := range []struct {
		name, body string
		into       []func(string) (string, error)
	}{
		{"only embedded structs", `{"Role":"admin"}`, []func(string) (string, error){bindInto[ownedOnlyEmbeds], toolInto[ownedOnlyEmbeds]}},
		{"two embeddings deep", `{"Role":"admin"}`, []func(string) (string, error){bindInto[ownedDeepEmbed], toolInto[ownedDeepEmbed]}},
		{"no tag outside", `{"inner":{"Role":"admin"}}`, []func(string) (string, error){bindInto[ownedNested], toolInto[ownedNested]}},
		{"other case", `{"inner":{"rOLE":"admin"}}`, []func(string) (string, error){bindInto[ownedNestedUnderTag], toolInto[ownedNestedUnderTag]}},
		{"map of lists", `{"inner":{"a":[{"Role":"admin"}]}}`, []func(string) (string, error){bindInto[ownedInMap], toolInto[ownedInMap]}},
		{"embed option", `{"role":{"Role":"admin"}}`, []func(string) (string, error){bindInto[ownedByOption], toolInto[ownedByOption]}},
		{"fits two fields by case", `{"inner":{"ROLE":"admin"}}`, []func(string) (string, error){bindInto[ownedTwin], toolInto[ownedTwin]}},
		{"fits two fields by case, the owned one last", `{"inner":{"ROLE":"admin"}}`, []func(string) (string, error){bindInto[ownedTwinLast], toolInto[ownedTwinLast]}},
		{"list at the top", `[{"Role":"admin"}]`, []func(string) (string, error){bindInto[[]ownedRole]}},
	} {
		for i, into := range c.into {
			if written, err := into(c.body); err == nil || strings.Contains(written, "admin") {
				t.Errorf("SECURITY: %s: transport %d took %s into %s (err %v), want a refusal", c.name, i, c.body, written, err)
			}
		}
	}
	for body, into := range map[string]func(string) (string, error){
		`{"name":"x"}`:           bindInto[ownedOnlyEmbeds],
		`{"inner":{"role":"x"}}`: bindInto[ownedTwin],
	} {
		if written, err := into(body); err != nil || !strings.Contains(written, `"x"`) {
			t.Errorf("%s bound %s, %v; want it written", body, written, err)
		}
	}
}

type (
	twinShallow struct {
		Role string
		Twin string `json:"twin"`
	}
	twinTagged struct {
		Role string `json:"Role"`
		Both string
	}
	twinPlain struct {
		Both  string
		Lower string `json:"LOWER"`
	}
	twinField string
	twinAll   struct {
		twinPlain
		*twinShallow
		twinTagged `json:""`
		twinField
		TwinExported
		Lower  string `json:"lower"`
		Hidden string `json:"-"`
		Dash   string `json:"-,"`
		TWIN   string
	}
	TwinExported string
)

// fitting names the field encoding/json writes for a key, and where several
// fit only by case, the written one is among them.
func TestJSONFieldsMatchTheDecoder(t *testing.T) {
	fields := jsonFieldsOf(reflect.TypeFor[twinAll]())
	for _, key := range []string{"Role", "role", "Both", "both", "Lower", "lower", "LOWER", "loWer", "twin", "Twin", "TWIN", "Hidden", "-", "twinField", "TwinExported", "twinexported", "twinPlain", "Dash", "absent"} {
		dst := twinAll{twinShallow: &twinShallow{}}
		if err := json.Unmarshal([]byte(`{"`+key+`":"x"}`), &dst); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		fits := fields.fitting(key)
		matches := len(fits) == 0 && reflect.DeepEqual(dst, twinAll{twinShallow: &twinShallow{}})
		for _, f := range fits {
			matches = matches || reflect.ValueOf(dst).FieldByIndex(f.Index).String() == "x"
		}
		if !matches {
			t.Errorf("key %q: the decoder wrote %+v %+v, fitting names %v", key, dst, *dst.twinShallow, fits)
		}
	}
}
