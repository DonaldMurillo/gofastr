package schema

import (
	"context"
	"errors"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// Violation is one field-level validation failure: its phrase and the
// values its message interpolates. Error() is the English message.
type Violation struct {
	Reason i18n.Phrase
	Params map[string]any
}

// Error is the English message.
func (v Violation) Error() string { return v.Reason.Format(v.Params) }

// Text is the message in ctx's locale.
func (v Violation) Text(ctx context.Context) string { return v.Reason.Text(ctx, v.Params) }

// Code is the stable code: "required", "max_length", ...
func (v Violation) Code() string { return v.Reason.Code() }

// Phrased implements i18n.Phrased.
func (v Violation) Phrased() (i18n.Phrase, map[string]any) { return v.Reason, v.Params }

func violate(p i18n.Phrase, params map[string]any) error {
	return Violation{Reason: p, Params: params}
}

// AsViolation returns err as a Violation, or a plain error as
// [ReasonInvalid] with its text as the detail.
func AsViolation(err error) Violation {
	if v, ok := errors.AsType[Violation](err); ok {
		return v
	}
	return Violation{Reason: ReasonInvalid, Params: map[string]any{"detail": err.Error()}}
}

// The built-in validation phrases, under "validation.<code>".
var (
	ReasonRequired                 i18n.Phrase
	ReasonInvalid                  i18n.Phrase
	ReasonUnsupportedType          i18n.Phrase
	ReasonNotString                i18n.Phrase
	ReasonInvalidText              i18n.Phrase
	ReasonMinLength                i18n.Phrase
	ReasonMaxLength                i18n.Phrase
	ReasonPatternInvalid           i18n.Phrase
	ReasonPattern                  i18n.Phrase
	ReasonNotInteger               i18n.Phrase
	ReasonMin                      i18n.Phrase
	ReasonMax                      i18n.Phrase
	ReasonNotNumber                i18n.Phrase
	ReasonNotFinite                i18n.Phrase
	ReasonNotDecimalString         i18n.Phrase
	ReasonNotDecimal               i18n.Phrase
	ReasonNotFiniteDecimal         i18n.Phrase
	ReasonDecimalExponent          i18n.Phrase
	ReasonDecimalIntegerDigits     i18n.Phrase
	ReasonDecimalFractionDigits    i18n.Phrase
	ReasonDecimalSignificantDigits i18n.Phrase
	ReasonDecimalRounding          i18n.Phrase
	ReasonDecimalUnderflow         i18n.Phrase
	ReasonNotTrueFalse             i18n.Phrase
	ReasonNotBoolean               i18n.Phrase
	ReasonNotOneOf                 i18n.Phrase
	ReasonNotUUID                  i18n.Phrase
	ReasonNotTimestamp             i18n.Phrase
	ReasonNotDate                  i18n.Phrase
	ReasonNotJSON                  i18n.Phrase
	ReasonJSONNumberRange          i18n.Phrase
	ReasonNotReference             i18n.Phrase
	ReasonEmptyReference           i18n.Phrase
	ReasonNotPath                  i18n.Phrase
	ReasonEmptyPath                i18n.Phrase
	ReasonUniqueTaken              i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_violation[:], packedPhrases_violation)
}

var phraseDsts_violation = [...]*i18n.Phrase{
	&ReasonRequired,
	&ReasonInvalid,
	&ReasonUnsupportedType,
	&ReasonNotString,
	&ReasonInvalidText,
	&ReasonMinLength,
	&ReasonMaxLength,
	&ReasonPatternInvalid,
	&ReasonPattern,
	&ReasonNotInteger,
	&ReasonMin,
	&ReasonMax,
	&ReasonNotNumber,
	&ReasonNotFinite,
	&ReasonNotDecimalString,
	&ReasonNotDecimal,
	&ReasonNotFiniteDecimal,
	&ReasonDecimalExponent,
	&ReasonDecimalIntegerDigits,
	&ReasonDecimalFractionDigits,
	&ReasonDecimalSignificantDigits,
	&ReasonDecimalRounding,
	&ReasonDecimalUnderflow,
	&ReasonNotTrueFalse,
	&ReasonNotBoolean,
	&ReasonNotOneOf,
	&ReasonNotUUID,
	&ReasonNotTimestamp,
	&ReasonNotDate,
	&ReasonNotJSON,
	&ReasonJSONNumberRange,
	&ReasonNotReference,
	&ReasonEmptyReference,
	&ReasonNotPath,
	&ReasonEmptyPath,
	&ReasonUniqueTaken,
}

const packedPhrases_violation = "\x1fvalidation.required\x00is required\x1fvalidation.invalid\x00is invalid: {{detail}}\x1fvalidation.unsupported_type\x00has unsupported field type {{type}}\x1fvalidation.not_string\x00must be a string\x1fvalidation.invalid_text\x00must be valid UTF-8 without NUL bytes\x1fvalidation.min_length\x00must be at least {{min}} characters\x1fvalidation.max_length\x00must be at most {{max}} characters\x1fvalidation.pattern_invalid\x00has an invalid pattern: {{detail}}\x1fvalidation.pattern\x00must match pattern {{pattern}}\x1fvalidation.not_integer\x00must be an integer\x1fvalidation.min\x00must be at least {{min}}\x1fvalidation.max\x00must be at most {{max}}\x1fvalidation.not_number\x00must be a number\x1fvalidation.not_finite\x00must be a finite number\x1fvalidation.not_decimal_string\x00must be a decimal string\x1fvalidation.not_decimal\x00must be a valid decimal number\x1fvalidation.not_finite_decimal\x00must be a finite decimal number\x1fvalidation.decimal_exponent\x00must have an exponent between -{{max}} and {{max}}\x1fvalidation.decimal_integer_digits\x00must have at most {{max}} digits before the decimal point\x1fvalidation.decimal_fraction_digits\x00must have at most {{max}} digits after the decimal point\x1fvalidation.decimal_significant_digits\x00must have at most {{max}} significant digits\x1fvalidation.decimal_rounding\x00must be sent as a plain integer to avoid rounding in SQLite\x1fvalidation.decimal_underflow\x00must be 0 or at least {{min}} in absolute value\x1fvalidation.not_true_false\x00must be true or false\x1fvalidation.not_boolean\x00must be a boolean\x1fvalidation.not_one_of\x00must be one of {{values}}\x1fvalidation.not_uuid\x00must be a valid UUID\x1fvalidation.not_timestamp\x00must be a valid RFC 3339 timestamp\x1fvalidation.not_date\x00must be a valid date (YYYY-MM-DD)\x1fvalidation.not_json\x00must be valid JSON\x1fvalidation.json_number_range\x00must hold no number with more than {{integer}} digits before the decimal point or {{fraction}} after it\x1fvalidation.not_reference\x00must be a string reference\x1fvalidation.empty_reference\x00must be a non-empty reference\x1fvalidation.not_path\x00must be a string path or URL\x1fvalidation.empty_path\x00must be a non-empty path or URL\x1fvalidation.unique_taken\x00is already in use\x1f"
