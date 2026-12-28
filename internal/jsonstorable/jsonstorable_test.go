package jsonstorable

import (
	"errors"
	"testing"
)

func TestCheck(t *testing.T) {
	for document, want := range map[string]error{
		`{"a":[1,"\ud83d\ude00","\\ud800",null]}`: nil,
		`1e131071`:             nil,
		`-1e-16383`:            nil,
		`0e1073741823`:         nil,
		`1e131072`:             ErrNumber,
		`{"a":[1e-16384]}`:     ErrNumber,
		`0E1073741824`:         ErrNumber,
		`"\ud800"`:             ErrText,
		`{"\udc00":1}`:         ErrText,
		`"\ud800\ud800"`:       ErrText,
		`["a\u0000b"]`:         ErrText,
		"\"a\xffb\"":           ErrText,
		`{"a":1e200000} extra`: ErrSyntax,
		`{"a"`:                 ErrSyntax,
		``:                     ErrSyntax,
	} {
		if err := Check([]byte(document)); !errors.Is(err, want) {
			t.Errorf("Check(%q) = %v, want %v", document, err, want)
		}
	}
}
