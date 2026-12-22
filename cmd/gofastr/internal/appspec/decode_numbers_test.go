package appspec

import (
	"strings"
	"testing"
)

const (
	numberApp    = "app:\n  name: a\n"
	numberEntity = numberApp + "entities:\n  - name: notes\n    fields:\n      - name: title\n        type: string\n"
	numberScreen = numberApp + "screens:\n  - name: home\n    route: /\n    body:\n"
)

func TestNumberKeysRefuseWhatIsNoNumber(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
	}{
		{"quoted max", numberEntity + "        max: \"200\"\n", `fields[0].max must be a number, got "200" at line 8`},
		{"min in words", numberEntity + "        min: two\n", `fields[0].min must be a number, got "two" at line 8`},
		{"max with a digit separator", numberEntity + "        max: 1_000\n", `fields[0].max must be a number, got "1_000"`},
		{"max beyond int64", numberEntity + "        max: 99999999999999999999\n", `fields[0].max must be a number`},
		{"max as a list", numberEntity + "        max: [3]\n", `fields[0].max must be a number, got a list`},
		{"max as a bool", numberEntity + "        max: true\n", `fields[0].max must be a number, got "true"`},
		{"empty max", numberEntity + "        max: \"\"\n", `fields[0].max must be a number, got ""`},
		{"quoted max_list_limit", numberEntity + "    max_list_limit: \"50\"\n", `entities[0].max_list_limit must be a whole number, got "50"`},
		{"quoted grouped max_list_limit", numberEntity + "    pagination:\n      max_list_limit: \"50\"\n", `entities[0].pagination.max_list_limit must be a whole number, got "50"`},
		{"max_list_limit with a fraction", numberEntity + "    max_list_limit: 2.5\n", `entities[0].max_list_limit must be a whole number, got 2.5`},
		{"max_list_limit past int64", numberEntity + "    max_list_limit: 1e30\n", `entities[0].max_list_limit must be a whole number, got 1e+30`},
		{"quoted block limit", numberScreen + "      - kind: entity_list\n        entity: notes\n        limit: \"20\"\n", `body[0].limit must be a whole number, got "20"`},
		{"quoted block level", numberScreen + "      - type: heading\n        text: Hi\n        level: \"2\"\n", `body[0].level must be a whole number, got "2"`},
		{"quoted level prop", numberScreen + "      - kind: heading\n        text: Hi\n        props:\n          level: \"2\"\n", `body[0].props.level must be a whole number, got "2"`},
		{"child block level", numberScreen + "      - type: section\n        children:\n          - type: heading\n            level: two\n", `body[0].level must be a whole number, got "two"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeSpecString(t, tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("decode error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestNumberKeysReadEveryNumberSpelling(t *testing.T) {
	for spelled, want := range map[string]float64{
		"200": 200, "5.0": 5, "1e3": 1000, "0x10": 16, "-3": -3,
	} {
		bp, err := decodeSpecString(t, numberEntity+"        min: "+spelled+"\n    max_list_limit: "+spelled+"\n"+
			strings.TrimPrefix(numberScreen, numberApp)+"      - type: heading\n        level: "+spelled+"\n        limit: "+spelled+"\n")
		if err != nil {
			t.Errorf("%s refused: %v", spelled, err)
			continue
		}
		field, block := bp.Entities[0].Fields[0], bp.Screens[0].Body[0]
		if field.Min == nil || *field.Min != want || field.Max != nil {
			t.Errorf("%s: min = %v, max = %v, want min %v alone", spelled, field.Min, field.Max, want)
		}
		if got := bp.Entities[0].Pagination.MaxListLimit; got != int(want) || block.Level != int(want) || block.Limit != int(want) {
			t.Errorf("%s: max_list_limit %d, level %d, limit %d, want %v", spelled, got, block.Level, block.Limit, want)
		}
	}
	// A key with no value sets nothing, as it does for the text keys.
	for _, blank := range []string{"", " ~", " null"} {
		bp, err := decodeSpecString(t, numberEntity+"        max:"+blank+"\n    max_list_limit:"+blank+"\n")
		if err != nil {
			t.Fatalf("max:%s refused: %v", blank, err)
		}
		if got := bp.Entities[0].Fields[0].Max; got != nil {
			t.Errorf("max:%s sets a maximum of %v, want none", blank, *got)
		}
	}
}
