package filter

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonInListOverCap       i18n.Phrase
	reasonNotFilterable       i18n.Phrase
	reasonNotSortable         i18n.Phrase
	reasonUnknownFilterHint   i18n.Phrase
	reasonUnknownFilter       i18n.Phrase
	reasonAmbiguousFilter     i18n.Phrase
	reasonUnknownBracketOp    i18n.Phrase
	reasonRepeatedFilter      i18n.Phrase
	reasonTooManySorts        i18n.Phrase
	reasonSortControlBytes    i18n.Phrase
	reasonInvalidSortField    i18n.Phrase
	reasonOpTypeMismatch      i18n.Phrase
	reasonValueType           i18n.Phrase
	reasonWhereInvalidJSON    i18n.Phrase
	reasonWhereTooDeep        i18n.Phrase
	reasonWhereTooManyNodes   i18n.Phrase
	reasonWhereInvalidNode    i18n.Phrase
	reasonWhereNodeShape      i18n.Phrase
	reasonWhereUnknownOp      i18n.Phrase
	reasonWhereInOverCap      i18n.Phrase
	reasonWhereNoField        i18n.Phrase
	reasonWhereNotFilterable  i18n.Phrase
	reasonWhereUnknownField   i18n.Phrase
	reasonWhereOpTypeMismatch i18n.Phrase
	reasonWhereStrayMember    i18n.Phrase
	reasonWhereInNeedsValues  i18n.Phrase
	reasonQueryUndecodable    i18n.Phrase
	reasonWhereNeedsValue     i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&reasonInListOverCap,
	&reasonNotFilterable,
	&reasonNotSortable,
	&reasonUnknownFilterHint,
	&reasonUnknownFilter,
	&reasonAmbiguousFilter,
	&reasonUnknownBracketOp,
	&reasonRepeatedFilter,
	&reasonTooManySorts,
	&reasonSortControlBytes,
	&reasonInvalidSortField,
	&reasonOpTypeMismatch,
	&reasonValueType,
	&reasonWhereInvalidJSON,
	&reasonWhereTooDeep,
	&reasonWhereTooManyNodes,
	&reasonWhereInvalidNode,
	&reasonWhereNodeShape,
	&reasonWhereUnknownOp,
	&reasonWhereInOverCap,
	&reasonWhereNoField,
	&reasonWhereNotFilterable,
	&reasonWhereUnknownField,
	&reasonWhereOpTypeMismatch,
	&reasonWhereStrayMember,
	&reasonWhereInNeedsValues,
	&reasonQueryUndecodable,
	&reasonWhereNeedsValue,
}

const packedPhrases_phrases = "\x1ffilter.in_list_over_cap\x00in-list on {{field}} has {{count}} entries (max {{max}})\x1ffilter.not_filterable\x00field {{field}} cannot be filtered\x1ffilter.not_sortable\x00field {{field}} cannot be sorted on\x1ffilter.unknown_filter_hint\x00unknown filter {{key}} (did you mean {{suggestion}}?)\x1ffilter.unknown_filter\x00unknown filter {{key}}\x1ffilter.ambiguous_filter\x00filter {{key}} reads two ways: equality on field {{key}}, or {{op}} on field {{field}}; send {{exact}} or {{split}} instead\x1ffilter.unknown_bracket_op\x00filter {{key}} names unknown operator {{op}}; use one of {{ops}}\x1ffilter.repeated_filter\x00filter {{key}} is sent {{count}} times; send it once (only an _in filter takes several values)\x1ffilter.too_many_sorts\x00too many sort fields: {{count}} (max {{max}})\x1ffilter.sort_control_bytes\x00invalid sort {{sort}}: control bytes not allowed\x1ffilter.invalid_sort_field\x00invalid sort field {{field}}\x1ffilter.op_type_mismatch\x00operator {{op}} cannot filter {{field}} (type {{type}})\x1ffilter.value_type\x00filter value for {{field}} is not a valid {{type}}\x1ffilter.where_invalid_json\x00where: invalid JSON: {{detail}}\x1ffilter.where_too_deep\x00where: nesting exceeds max depth {{max}}\x1ffilter.where_too_many_nodes\x00where: exceeds max node count {{max}}\x1ffilter.where_invalid_node\x00where: invalid node: {{detail}}\x1ffilter.where_node_shape\x00where: each node must be exactly one of and/or/field\x1ffilter.where_unknown_operator\x00where: unknown operator {{op}}\x1ffilter.where_in_over_cap\x00where: in-list exceeds {{max}} entries\x1ffilter.where_no_field\x00where: predicate leaf has no field\x1ffilter.where_not_filterable\x00where: field {{field}} cannot be filtered\x1ffilter.where_unknown_field\x00where: unknown filter field {{field}}\x1ffilter.where_op_type_mismatch\x00where: operator {{op}} cannot filter {{field}} (type {{type}})\x1ffilter.where_stray_member\x00where: op {{op}} does not read member {{member}}\x1ffilter.where_in_needs_values\x00where: {{field}} with op in requires values\x1ffilter.query_undecodable\x00a query parameter does not decode: a malformed percent escape or a ';' separator\x1ffilter.where_needs_value\x00where: {{field}} with op {{op}} requires a non-null value\x1f"
