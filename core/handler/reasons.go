package handler

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	ReasonInvalidJSON          i18n.Phrase
	ReasonJSONNotUTF8          i18n.Phrase
	ReasonJSONMultipleValues   i18n.Phrase
	ReasonJSONDuplicateKey     i18n.Phrase
	ReasonJSONUnknownField     i18n.Phrase
	ReasonJSONFoldedKeys       i18n.Phrase
	ReasonInvalidParameter     i18n.Phrase
	ReasonParameterControlByte i18n.Phrase
	ReasonInvalidHeader        i18n.Phrase
	ReasonInvalidParams        i18n.Phrase
)

var (
	reasonJSONDuplicateKeyAt i18n.Phrase
	reasonJSONFoldedKeysAt   i18n.Phrase
)

var (
	jsonWrongType, jsonWrongTypeRoot, jsonUnexpectedType, jsonUnexpectedTypeRoot i18n.Phrase
	jsonIntegerRange, jsonIntegerRangeRoot, jsonNumberRange, jsonNumberRangeRoot i18n.Phrase
	jsonSyntax, jsonUnexpectedEnd, jsonEmpty, jsonTooLarge, jsonUnreadable       i18n.Phrase
	jsonUnknownField, jsonTrailingData, jsonInvalidAt, jsonInvalid               i18n.Phrase
	jsonTypeString, jsonTypeNumber, jsonTypeBoolean                              i18n.Phrase
	jsonTypeObject, jsonTypeArray, jsonTypeNull                                  i18n.Phrase
)

// JSONTrailingData is the JSONErrorDetail for a body holding more after
// its one JSON value, for a decode site with its own trailing check.
func JSONTrailingData() error { return i18n.NewError(jsonTrailingData) }

var (
	ReasonCrossSiteRefused       i18n.Phrase
	ReasonAuthenticationRequired i18n.Phrase
	ReasonMissingPermission      i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_reasons[:], packedPhrases_reasons)
}

var phraseDsts_reasons = [...]*i18n.Phrase{
	&ReasonInvalidJSON,
	&ReasonJSONNotUTF8,
	&ReasonJSONMultipleValues,
	&ReasonJSONDuplicateKey,
	&ReasonJSONUnknownField,
	&ReasonJSONFoldedKeys,
	&ReasonInvalidParameter,
	&ReasonParameterControlByte,
	&ReasonInvalidHeader,
	&ReasonInvalidParams,
	&reasonJSONDuplicateKeyAt,
	&reasonJSONFoldedKeysAt,
	&jsonWrongType,
	&jsonWrongTypeRoot,
	&jsonUnexpectedType,
	&jsonUnexpectedTypeRoot,
	&jsonIntegerRange,
	&jsonIntegerRangeRoot,
	&jsonNumberRange,
	&jsonNumberRangeRoot,
	&jsonSyntax,
	&jsonUnexpectedEnd,
	&jsonEmpty,
	&jsonTooLarge,
	&jsonUnreadable,
	&jsonUnknownField,
	&jsonTrailingData,
	&jsonInvalidAt,
	&jsonInvalid,
	&jsonTypeString,
	&jsonTypeNumber,
	&jsonTypeBoolean,
	&jsonTypeObject,
	&jsonTypeArray,
	&jsonTypeNull,
	&ReasonCrossSiteRefused,
	&ReasonAuthenticationRequired,
	&ReasonMissingPermission,
}

const packedPhrases_reasons = "\x1ferror.invalid_json\x00invalid JSON: {{detail}}\x1ferror.json_not_utf8\x00invalid JSON: the body is not valid UTF-8\x1ferror.json_multiple_values\x00invalid JSON: body must contain exactly one JSON value\x1ferror.json_duplicate_key\x00invalid JSON: duplicate key {{key}}\x1ferror.json_unknown_field\x00invalid JSON: unknown field {{key}}\x1ferror.json_folded_keys\x00invalid JSON: keys {{first}} and {{second}} name the same field\x1ferror.invalid_parameter\x00invalid {{source}} parameter {{name}}: {{detail}}\x1ferror.parameter_control_byte\x00invalid {{source}} parameter {{name}}: it carries a byte a {{source}} value never may\x1ferror.invalid_header\x00invalid header {{name}}: {{detail}}\x1ferror.invalid_params\x00invalid params: {{detail}}\x1ferror.nested.json_duplicate_key\x00invalid JSON: duplicate key {{key}} in {{path}}\x1ferror.nested.json_folded_keys\x00invalid JSON: keys {{first}} and {{second}} in {{path}} name the same field\x1fjson.decode.wrong_type\x00{{path}}: expected {{expected}}, got {{got}}\x1fjson.decode.wrong_type_root\x00expected {{expected}}, got {{got}}\x1fjson.decode.unexpected_type\x00{{path}}: {{got}} is not accepted here\x1fjson.decode.unexpected_type_root\x00{{got}} is not accepted here\x1fjson.decode.integer_range\x00{{path}}: expected a whole number in range\x1fjson.decode.integer_range_root\x00expected a whole number in range\x1fjson.decode.number_range\x00{{path}}: number out of range\x1fjson.decode.number_range_root\x00a number is out of range\x1fjson.decode.syntax\x00syntax error at byte {{offset}}\x1fjson.decode.unexpected_end\x00the body ends before the JSON value is complete\x1fjson.decode.empty\x00the body is empty\x1fjson.decode.too_large\x00the body is too large\x1fjson.decode.unreadable\x00the body could not be read\x1fjson.decode.unknown_field\x00unknown field {{key}}\x1fjson.decode.trailing_data\x00unexpected data after the JSON value\x1fjson.decode.invalid_at\x00{{path}}: the value could not be decoded\x1fjson.decode.invalid\x00the value could not be decoded\x1fjson.type.string\x00a string\x1fjson.type.number\x00a number\x1fjson.type.boolean\x00a boolean\x1fjson.type.object\x00an object\x1fjson.type.array\x00an array\x1fjson.type.null\x00null\x1ferror.cross_site\x00cross-site request refused\x1ferror.authentication_required\x00authentication required\x1ferror.missing_permission\x00access denied: missing permission {{permission}}\x1f"
