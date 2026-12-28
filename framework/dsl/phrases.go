package dsl

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonInputTooLong           i18n.Phrase
	reasonEmptyQuery             i18n.Phrase
	reasonEntityRequired         i18n.Phrase
	reasonInvalidEntity          i18n.Phrase
	reasonInvalidFilterField     i18n.Phrase
	reasonInvalidInclude         i18n.Phrase
	reasonInvalidOrderField      i18n.Phrase
	reasonLimitNotPositive       i18n.Phrase
	reasonLimitOverMax           i18n.Phrase
	reasonUnknownCall            i18n.Phrase
	reasonRelationNotFound       i18n.Phrase
	reasonFieldNotFound          i18n.Phrase
	reasonFieldNotFilterable     i18n.Phrase
	reasonFieldNotSortable       i18n.Phrase
	reasonAfterComposite         i18n.Phrase
	reasonAfterFieldNotFound     i18n.Phrase
	reasonAfterFieldNotQueryable i18n.Phrase
	reasonAfterNotUnique         i18n.Phrase
	reasonExpectedCall           i18n.Phrase
	reasonUnclosedCall           i18n.Phrase
	reasonInvalidFilter          i18n.Phrase
	reasonInvalidOrder           i18n.Phrase
	reasonInvalidDirection       i18n.Phrase
	reasonInNeedsValue           i18n.Phrase
	reasonUnsupportedOperator    i18n.Phrase
	reasonAfterOrderMismatch     i18n.Phrase
	reasonOrderTooMany           i18n.Phrase
	reasonInListOverCap          i18n.Phrase
	reasonUnbalancedBrackets     i18n.Phrase

	reasonFilterTooLong    i18n.Phrase
	reasonSortTooLong      i18n.Phrase
	reasonSortTooMany      i18n.Phrase
	reasonSortEmptyKey     i18n.Phrase
	reasonSortBadTerm      i18n.Phrase
	reasonSortBadFieldName i18n.Phrase
	reasonSortBadDirection i18n.Phrase
	reasonNotSortable      i18n.Phrase
	reasonInvalidSortField i18n.Phrase

	reasonUnexpectedInput    i18n.Phrase
	reasonExpectedParen      i18n.Phrase
	reasonExpectedFieldName  i18n.Phrase
	reasonExpectedValueWord  i18n.Phrase
	reasonExpectedOperator   i18n.Phrase
	reasonExpectedValue      i18n.Phrase
	reasonBareWord           i18n.Phrase
	reasonUnterminatedEscape i18n.Phrase
	reasonBadEscape          i18n.Phrase
	reasonUnterminatedString i18n.Phrase
	reasonExpectedNumber     i18n.Phrase
	reasonExpectedFraction   i18n.Phrase
	reasonExpectedExponent   i18n.Phrase
	reasonInNeedsList        i18n.Phrase
	reasonUnterminatedList   i18n.Phrase
	reasonExpectedListSep    i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&reasonInputTooLong,
	&reasonEmptyQuery,
	&reasonEntityRequired,
	&reasonInvalidEntity,
	&reasonInvalidFilterField,
	&reasonInvalidInclude,
	&reasonInvalidOrderField,
	&reasonLimitNotPositive,
	&reasonLimitOverMax,
	&reasonUnknownCall,
	&reasonRelationNotFound,
	&reasonFieldNotFound,
	&reasonFieldNotFilterable,
	&reasonFieldNotSortable,
	&reasonAfterComposite,
	&reasonAfterFieldNotFound,
	&reasonAfterFieldNotQueryable,
	&reasonAfterNotUnique,
	&reasonExpectedCall,
	&reasonUnclosedCall,
	&reasonInvalidFilter,
	&reasonInvalidOrder,
	&reasonInvalidDirection,
	&reasonInNeedsValue,
	&reasonUnsupportedOperator,
	&reasonAfterOrderMismatch,
	&reasonOrderTooMany,
	&reasonInListOverCap,
	&reasonUnbalancedBrackets,
	&reasonFilterTooLong,
	&reasonSortTooLong,
	&reasonSortTooMany,
	&reasonSortEmptyKey,
	&reasonSortBadTerm,
	&reasonSortBadFieldName,
	&reasonSortBadDirection,
	&reasonNotSortable,
	&reasonInvalidSortField,
	&reasonUnexpectedInput,
	&reasonExpectedParen,
	&reasonExpectedFieldName,
	&reasonExpectedValueWord,
	&reasonExpectedOperator,
	&reasonExpectedValue,
	&reasonBareWord,
	&reasonUnterminatedEscape,
	&reasonBadEscape,
	&reasonUnterminatedString,
	&reasonExpectedNumber,
	&reasonExpectedFraction,
	&reasonExpectedExponent,
	&reasonInNeedsList,
	&reasonUnterminatedList,
	&reasonExpectedListSep,
}

const packedPhrases_phrases = "\x1fdsl.input_too_long\x00dsl: input exceeds {{max}} bytes\x1fdsl.empty_query\x00dsl: query is empty\x1fdsl.entity_required\x00dsl: entity is required\x1fdsl.invalid_entity\x00dsl: invalid entity name {{name}}\x1fdsl.invalid_filter_field\x00dsl: invalid filter field name {{name}}\x1fdsl.invalid_include\x00dsl: invalid include name {{name}}\x1fdsl.invalid_order_field\x00dsl: invalid order field name {{name}}\x1fdsl.limit_not_positive\x00dsl: limit must be a positive integer\x1fdsl.limit_over_max\x00dsl: limit {{limit}} exceeds max {{max}}\x1fdsl.unknown_call\x00dsl: unknown call {{name}}\x1fdsl.relation_not_found\x00dsl: relation {{name}} not found on {{entity}}\x1fdsl.field_not_found\x00dsl: field {{field}} not found on {{entity}}\x1fdsl.field_not_filterable\x00dsl: field {{field}} on {{entity}} cannot be filtered\x1fdsl.field_not_sortable\x00dsl: field {{field}} on {{entity}} cannot be sorted on\x1fdsl.after_composite\x00dsl: after() is unsupported on {{entity}} (composite cursor); use the HTTP cursor API\x1fdsl.after_field_not_found\x00dsl: after() cursor field {{field}} not found on {{entity}}\x1fdsl.after_field_not_queryable\x00dsl: after() cursor field {{field}} on {{entity}} cannot be queried\x1fdsl.after_not_unique\x00dsl: after() cursor field {{field}} on {{entity}} is not unique, so rows tied on it would be skipped; mark the field Unique, cursor on the key, or use the HTTP cursor API\x1fdsl.expected_call\x00dsl: expected call in {{input}}\x1fdsl.unclosed_call\x00dsl: unclosed call {{name}}\x1fdsl.invalid_filter\x00dsl: invalid filter {{input}}\x1fdsl.invalid_order\x00dsl: invalid order {{input}}\x1fdsl.invalid_direction\x00dsl: invalid order direction {{dir}}\x1fdsl.in_needs_value\x00dsl: in operator requires at least one value\x1fdsl.unsupported_operator\x00dsl: unsupported operator {{op}}\x1fdsl.after_order_mismatch\x00dsl: after() pages on {{field}} ascending; order({{order}}) sorts the rows another way\x1fdsl.order_too_many\x00dsl: too many order() clauses: {{count}} (max {{max}})\x1fdsl.in_list_over_cap\x00dsl: in-list on {{field}} has {{count}} entries (max {{max}})\x1fdsl.unbalanced_brackets\x00dsl: unbalanced brackets in {{input}}; quote a value that holds a bracket\x1fdsl.filter_too_long\x00filter: input exceeds {{max}} bytes\x1fdsl.sort_too_long\x00sort: input exceeds {{max}} bytes\x1fdsl.sort_too_many\x00sort: too many sort keys: {{count}} (max {{max}})\x1fdsl.sort_empty_key\x00sort: empty sort key\x1fdsl.sort_bad_term\x00sort: {{term}} is not `field [ASC|DESC]`\x1fdsl.sort_bad_field_name\x00sort: invalid field name at {{name}}\x1fdsl.sort_bad_direction\x00sort: invalid direction {{dir}} (want ASC or DESC)\x1fdsl.not_sortable\x00field {{field}} cannot be sorted on\x1fdsl.invalid_sort_field\x00invalid sort field {{field}}\x1fdsl.unexpected_input\x00filter: offset {{offset}}: unexpected input after expression (near {{near}})\x1fdsl.expected_paren\x00filter: offset {{offset}}: expected ) (near {{near}})\x1fdsl.expected_field_name\x00filter: offset {{offset}}: expected field name (near {{near}})\x1fdsl.expected_value_word\x00filter: offset {{offset}}: expected value (near {{near}})\x1fdsl.expected_operator\x00filter: offset {{offset}}: expected an operator (=, !=, <, >, <=, >=, contains, in) (near {{near}})\x1fdsl.expected_value\x00filter: offset {{offset}}: expected a value (near {{near}})\x1fdsl.bare_word\x00filter: offset {{offset}}: bare words must be quoted; only numbers, true and false may go unquoted (near {{near}})\x1fdsl.unterminated_escape\x00filter: offset {{offset}}: unterminated escape in string (near {{near}})\x1fdsl.bad_escape\x00filter: offset {{offset}}: only \\\" and \\\\ may be escaped (near {{near}})\x1fdsl.unterminated_string\x00filter: offset {{offset}}: unterminated string (near {{near}})\x1fdsl.expected_number\x00filter: offset {{offset}}: expected a number (near {{near}})\x1fdsl.expected_fraction\x00filter: offset {{offset}}: expected digits after the decimal point (near {{near}})\x1fdsl.expected_exponent\x00filter: offset {{offset}}: expected digits in the exponent (near {{near}})\x1fdsl.in_needs_list\x00filter: offset {{offset}}: in requires a bracketed list like [\"a\", \"b\"] (near {{near}})\x1fdsl.unterminated_list\x00filter: offset {{offset}}: unterminated list, expected , or ] (near {{near}})\x1fdsl.expected_list_sep\x00filter: offset {{offset}}: expected , or ] in list (near {{near}})\x1f"
