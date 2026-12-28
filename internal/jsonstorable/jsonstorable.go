// Package jsonstorable checks a JSON document against what Postgres jsonb stores.
package jsonstorable

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

var (
	ErrSyntax = errors.New("jsonstorable: not valid JSON")
	ErrText   = errors.New("jsonstorable: text is not valid UTF-8 without NUL or lone surrogate escapes")
	ErrNumber = errors.New("jsonstorable: number outside the range of jsonb")
)

const (
	MaxIntegerDigits  = 131072
	MaxFractionDigits = 16383
	maxExponent       = 1<<30 - 1
)

// Check returns ErrSyntax, ErrText or ErrNumber for a document jsonb refuses, nil for one it stores.
func Check(encoded []byte) error {
	if !json.Valid(encoded) {
		return ErrSyntax
	}
	if !utf8.Valid(encoded) || loneSurrogateEscape(encoded) {
		return ErrText
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return ErrSyntax
		}
		if err := checkToken(token); err != nil {
			return err
		}
	}
}

func checkToken(token json.Token) error {
	switch value := token.(type) {
	case string:
		if !textsafe.Storable(value) {
			return ErrText
		}
	case json.Number:
		if !numberFits(string(value)) {
			return ErrNumber
		}
	}
	return nil
}

func numberFits(literal string) bool {
	mantissa, exponentText, _ := strings.Cut(strings.ToLower(strings.TrimPrefix(literal, "-")), "e")
	exponent := int64(0)
	if exponentText != "" {
		parsed, err := strconv.ParseInt(exponentText, 10, 32)
		if err != nil {
			return false
		}
		exponent = parsed
	}
	if exponent > maxExponent {
		return false
	}
	integer, fraction, _ := strings.Cut(mantissa, ".")
	if int64(len(fraction))-exponent > MaxFractionDigits {
		return false
	}
	digits := integer + fraction
	first := strings.IndexFunc(digits, func(r rune) bool { return r != '0' })
	if first < 0 {
		return true
	}
	weight := int64(len(integer)-1-first) + exponent
	return weight < MaxIntegerDigits
}

func loneSurrogateEscape(document []byte) bool {
	afterHigh := false
	for len(document) > 0 {
		unit, size := escapedUnit(document)
		isLow := unit >= 0xDC00 && unit <= 0xDFFF
		if isLow != afterHigh {
			return true
		}
		afterHigh = unit >= 0xD800 && unit <= 0xDBFF
		document = document[size:]
	}
	return afterHigh
}

func escapedUnit(document []byte) (unit uint64, size int) {
	switch {
	case document[0] != '\\':
		return 0, 1
	case document[1] != 'u':
		return 0, 2
	default:
		unit, _ = strconv.ParseUint(string(document[2:6]), 16, 16)
		return unit, 6
	}
}
