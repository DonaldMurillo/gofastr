package crud

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonMissingID        i18n.Phrase
	reasonItemsEmpty       i18n.Phrase
	reasonIDsEmpty         i18n.Phrase
	reasonBatchTooLarge    i18n.Phrase
	reasonBatchItem        i18n.Phrase
	reasonStreamAfterList  i18n.Phrase
	reasonStreamInclude    i18n.Phrase
	reasonTenantRequired   i18n.Phrase
	reasonNoFieldsToUpdate i18n.Phrase
	reasonEventBusMissing  i18n.Phrase
	reasonBadDirection     i18n.Phrase
	reasonReferenced       i18n.Phrase
	reasonIncludeForbidden i18n.Phrase
	reasonIncludeBudget    i18n.Phrase
	reasonInvalidCursor    i18n.Phrase
	reasonInvalidFilters   i18n.Phrase
	reasonInvalidWhere     i18n.Phrase
	reasonInvalidQuery     i18n.Phrase
	reasonInvalidBody      i18n.Phrase
	reasonOffsetTooLarge   i18n.Phrase
	reasonItemMissingKey   i18n.Phrase
	reasonDupFormKey       i18n.Phrase
	reasonDupFilePart      i18n.Phrase
	reasonBadMultipart     i18n.Phrase
	reasonOpRefused        i18n.Phrase

	reasonEnvelopeNotObject    i18n.Phrase
	reasonEnvelopeBadKey       i18n.Phrase
	reasonEnvelopeDuplicateKey i18n.Phrase
	reasonEnvelopeUnknownKey   i18n.Phrase
	reasonUnknownBodyField     i18n.Phrase
	reasonInvalidPagination    i18n.Phrase
	reasonInvalidOffset        i18n.Phrase

	reasonUnknownProjection i18n.Phrase

	reasonNestedTooManyHops    i18n.Phrase
	reasonNestedUnknownRel     i18n.Phrase
	reasonNestedTargetFailed   i18n.Phrase
	reasonNestedTargetMissing  i18n.Phrase
	reasonNestedUnsafeField    i18n.Phrase
	reasonNestedNotFilterable  i18n.Phrase
	reasonNestedUnknownField   i18n.Phrase
	reasonNestedFilter         i18n.Phrase
	reasonNestedCompositeKey   i18n.Phrase
	reasonIncludeCompositeKey  i18n.Phrase
	reasonIncludePivot         i18n.Phrase
	reasonNestedInListOverCap  i18n.Phrase
	reasonIncludeNoRegistry    i18n.Phrase
	reasonIncludeRepeated      i18n.Phrase
	reasonQueryKeyRepeated     i18n.Phrase
	reasonIncludeTooManyPaths  i18n.Phrase
	reasonIncludeTooDeep       i18n.Phrase
	reasonUnknownIncludeHint   i18n.Phrase
	reasonUnknownInclude       i18n.Phrase
	reasonIncludeUnregistered  i18n.Phrase
	reasonScopedMissingEq      i18n.Phrase
	reasonScopedNotFilterable  i18n.Phrase
	reasonScopedUnknownField   i18n.Phrase
	reasonScopedFilter         i18n.Phrase
	reasonScopedInListOverCap  i18n.Phrase
	reasonCursorComposite      i18n.Phrase
	reasonCursorFieldCount     i18n.Phrase
	reasonCursorUnknownField   i18n.Phrase
	reasonCursorDuplicateField i18n.Phrase
	reasonCursorNotComposite   i18n.Phrase
	reasonCursorFieldMismatch  i18n.Phrase
	reasonCursorFormat         i18n.Phrase
	reasonCursorAnchorGone     i18n.Phrase
	reasonCursorKeyTooLong     i18n.Phrase
	reasonTimestampLayout      i18n.Phrase

	reasonStateSetByMove i18n.Phrase
	reasonStateInitial   i18n.Phrase
	reasonStateMoveOnly  i18n.Phrase
	reasonStateNoMoves   i18n.Phrase
	reasonStateMovesOpen i18n.Phrase
	reasonMoveNotOpen    i18n.Phrase
	reasonMoveNoneOpen   i18n.Phrase
	reasonMoveOthersOpen i18n.Phrase
	reasonMissingTarget  i18n.Phrase
	reasonPartialKey     i18n.Phrase
	reasonKeptKey        i18n.Phrase
	reasonAccessDenied   i18n.Phrase

	reasonCascadeKeyFixed  i18n.Phrase
	reasonCascadeHidden    i18n.Phrase
	reasonCascadeUpsertKey i18n.Phrase
	reasonNotObject        i18n.Phrase
	reasonKeysFold         i18n.Phrase
	reasonNotArray         i18n.Phrase
	reasonNotObjectOrID    i18n.Phrase
	reasonBeyondPrecision  i18n.Phrase
	reasonKeyMalformed     i18n.Phrase
	reasonKeyNotExact      i18n.Phrase
	reasonUnsafeURL        i18n.Phrase
	reasonKeyNotUploaded   i18n.Phrase
)

var reasonSearchNotConfigured i18n.Phrase

func init() {
	i18n.DefineTable(phraseDsts_reasons[:], packedPhrases_reasons)
	errIncludeBudget = i18n.NewError(reasonIncludeBudget)
}

var phraseDsts_reasons = [...]*i18n.Phrase{
	&reasonMissingID,
	&reasonItemsEmpty,
	&reasonIDsEmpty,
	&reasonBatchTooLarge,
	&reasonBatchItem,
	&reasonStreamAfterList,
	&reasonStreamInclude,
	&reasonTenantRequired,
	&reasonNoFieldsToUpdate,
	&reasonEventBusMissing,
	&reasonBadDirection,
	&reasonReferenced,
	&reasonIncludeForbidden,
	&reasonIncludeBudget,
	&reasonInvalidCursor,
	&reasonInvalidFilters,
	&reasonInvalidWhere,
	&reasonInvalidQuery,
	&reasonInvalidBody,
	&reasonOffsetTooLarge,
	&reasonItemMissingKey,
	&reasonDupFormKey,
	&reasonDupFilePart,
	&reasonBadMultipart,
	&reasonOpRefused,
	&reasonEnvelopeNotObject,
	&reasonEnvelopeBadKey,
	&reasonEnvelopeDuplicateKey,
	&reasonEnvelopeUnknownKey,
	&reasonUnknownBodyField,
	&reasonInvalidPagination,
	&reasonInvalidOffset,
	&reasonUnknownProjection,
	&reasonNestedTooManyHops,
	&reasonNestedUnknownRel,
	&reasonNestedTargetFailed,
	&reasonNestedTargetMissing,
	&reasonNestedUnsafeField,
	&reasonNestedNotFilterable,
	&reasonNestedUnknownField,
	&reasonNestedFilter,
	&reasonNestedCompositeKey,
	&reasonIncludeCompositeKey,
	&reasonIncludePivot,
	&reasonNestedInListOverCap,
	&reasonIncludeNoRegistry,
	&reasonIncludeRepeated,
	&reasonQueryKeyRepeated,
	&reasonIncludeTooManyPaths,
	&reasonIncludeTooDeep,
	&reasonUnknownIncludeHint,
	&reasonUnknownInclude,
	&reasonIncludeUnregistered,
	&reasonScopedMissingEq,
	&reasonScopedNotFilterable,
	&reasonScopedUnknownField,
	&reasonScopedFilter,
	&reasonScopedInListOverCap,
	&reasonCursorComposite,
	&reasonCursorFieldCount,
	&reasonCursorUnknownField,
	&reasonCursorDuplicateField,
	&reasonCursorNotComposite,
	&reasonCursorFieldMismatch,
	&reasonCursorFormat,
	&reasonCursorAnchorGone,
	&reasonCursorKeyTooLong,
	&reasonTimestampLayout,
	&reasonStateSetByMove,
	&reasonStateInitial,
	&reasonStateMoveOnly,
	&reasonStateNoMoves,
	&reasonStateMovesOpen,
	&reasonMoveNotOpen,
	&reasonMoveNoneOpen,
	&reasonMoveOthersOpen,
	&reasonMissingTarget,
	&reasonPartialKey,
	&reasonKeptKey,
	&reasonAccessDenied,
	&reasonCascadeKeyFixed,
	&reasonCascadeHidden,
	&reasonCascadeUpsertKey,
	&reasonNotObject,
	&reasonKeysFold,
	&reasonNotArray,
	&reasonNotObjectOrID,
	&reasonBeyondPrecision,
	&reasonKeyMalformed,
	&reasonKeyNotExact,
	&reasonUnsafeURL,
	&reasonKeyNotUploaded,
	&reasonSearchNotConfigured,
}

const packedPhrases_reasons = "\x1ferror.missing_id\x00missing id\x1ferror.items_empty\x00items must be non-empty\x1ferror.ids_empty\x00ids must be non-empty\x1ferror.batch_too_large\x00batch size {{size}} exceeds max {{max}}\x1ferror.batch_item\x00items[{{index}}]: {{detail}}\x1ferror.stream_after_list\x00streaming list does not support AfterList hooks; drop ?stream=true\x1ferror.stream_include\x00streaming list does not support include; drop ?include= or ?stream=true\x1ferror.tenant_required\x00tenant context required for multi-tenant entity\x1ferror.no_fields_to_update\x00no fields to update\x1ferror.event_bus_missing\x00event bus not configured\x1ferror.bad_direction\x00direction must be 'forward' or 'backward'\x1ferror.referenced\x00conflict: the record is referenced by, or references, another record\x1ferror.include_forbidden\x00access denied: include targets entity {{entity}}, which you may not read\x1ferror.include_budget\x00include exceeds the maximum number of related rows; narrow the include or reduce the page size\x1ferror.invalid_cursor\x00invalid cursor: {{detail}}\x1ferror.invalid_filters\x00invalid filters: {{detail}}\x1ferror.invalid_where\x00invalid where: {{detail}}\x1ferror.invalid_query\x00invalid query: {{detail}}\x1ferror.invalid_body\x00invalid request body: {{detail}}\x1ferror.offset_too_large\x00offset {{offset}} exceeds the maximum {{max}}\x1ferror.missing_key\x00missing {{key}}\x1ferror.duplicate_form_key\x00form key {{key}} is repeated for a single-valued field\x1ferror.duplicate_file_part\x00file part {{key}} is repeated: an image or file field holds one upload\x1ferror.malformed_multipart\x00malformed multipart body\x1ferror.operation_refused\x00access denied: this entity declares no permission for the operation\x1ferror.envelope.not_object\x00the body must be a JSON object\x1ferror.envelope.malformed_key\x00malformed object key\x1ferror.envelope.duplicate_key\x00duplicate key {{key}}\x1ferror.envelope.unknown_key\x00unknown key {{key}} (expected {{expected}})\x1ferror.unknown_field\x00unknown field {{field}}\x1ferror.invalid_pagination\x00{{param}} must be a positive integer\x1ferror.invalid_offset\x00offset must be a non-negative integer\x1ferror.unknown_projection_field\x00unknown projection field\x1ferror.nested_too_many_hops\x00nested filter {{key}}: too many relation hops (max {{max}})\x1ferror.nested_unknown_relation\x00nested filter {{key}}: unknown relation {{relation}}\x1ferror.nested_target_unresolved\x00nested filter {{key}}: cannot resolve relation target {{target}}: {{detail}}\x1ferror.nested_target_missing\x00nested filter {{key}}: relation target {{target}} resolved to no entity\x1ferror.nested_unsafe_field\x00nested filter {{key}}: unsafe field name\x1ferror.nested_not_filterable\x00nested filter {{key}}: field {{field}} cannot be filtered\x1ferror.nested_unknown_field\x00nested filter {{key}}: field {{field}} not declared on {{entity}}\x1ferror.nested_filter\x00nested filter {{key}}: {{detail}}\x1ferror.nested_composite_key\x00nested filter {{key}}: {{detail}}\x1ferror.include_composite_key\x00include {{include}}: {{detail}}\x1ferror.include_pivot\x00include {{include}}: {{detail}}\x1ferror.nested_in_over_cap\x00nested filter {{key}}: in-list on {{field}} has {{count}} entries (max {{max}})\x1ferror.include_no_registry\x00include {{include}} requires an entity registry: set CrudHandler.Registry (framework apps do this automatically)\x1ferror.include_repeated\x00include is sent {{count}} times; send it once with comma-separated paths\x1ferror.query_key_repeated\x00{{key}} is sent {{count}} times; send it once\x1ferror.include_too_many_paths\x00too many include paths: {{count}} (max {{max}})\x1ferror.include_too_deep\x00include {{include}} is {{depth}} relations deep; the maximum is {{max}}\x1ferror.unknown_include_hint\x00unknown include {{include}} (segment {{segment}} has no relation on entity {{entity}}; did you mean {{suggestion}}?)\x1ferror.unknown_include\x00unknown include {{include}} (segment {{segment}} has no relation on entity {{entity}})\x1ferror.include_target_unregistered\x00include {{include}}: relation {{relation}} targets entity {{entity}}, which is not registered: {{detail}}\x1ferror.include_scoped_missing_eq\x00include {{include}}: scoped filter {{filter}} missing =\x1ferror.include_scoped_not_filterable\x00include {{include}}: scoped field {{field}} cannot be filtered\x1ferror.include_scoped_unknown_field\x00include {{include}}: scoped field {{field}} not on target entity\x1ferror.include_scoped_filter\x00include {{include}}: scoped {{detail}}\x1ferror.include_scoped_in_over_cap\x00include {{include}}: scoped IN list on {{field}} has {{count}} entries (max {{max}})\x1ferror.cursor_not_single\x00cursor shape mismatch: composite cursor with {{count}} fields, expected single-field\x1ferror.cursor_field_count\x00cursor shape mismatch: {{count}} fields decoded, expected {{expected}}\x1ferror.cursor_unknown_field\x00cursor field {{field}} not in expected set\x1ferror.cursor_duplicate_field\x00cursor field {{field}} appears more than once\x1ferror.cursor_not_composite\x00cursor shape mismatch: single-field cursor, expected {{expected}} fields\x1ferror.cursor_field_mismatch\x00cursor field {{field}} does not match expected keyset field {{expected}}\x1ferror.cursor_format\x00cursor format not recognised\x1ferror.cursor_anchor_gone\x00the row this cursor continues from is gone; start again from the first page\x1ferror.cursor_key_too_long\x00the last row's key is too long to carry in a cursor; page this list with ?page= instead\x1ferror.timestamp_layout\x00{{field}} stores timestamps in a layout this filter cannot compare\x1ferror.state_set_by_move\x00{{field}} is set by a move, not on create\x1ferror.state_initial\x00a new record starts at {{initial}}\x1ferror.state_move_only\x00{{field}} changes only through a move\x1ferror.state_no_moves\x00{{field}} changes only through a move, and none is open from {{current}}\x1ferror.state_moves_open\x00{{field}} changes only through a move; open from {{current}}: {{moves}}\x1ferror.move_not_open\x00move {{key}} is not open\x1ferror.move_none_open\x00move {{key}} is not open from {{current}}, and no move is\x1ferror.move_others_open\x00move {{key}} is not open from {{current}}; open: {{moves}}\x1fvalidation.missing_target\x00refers to a record that does not exist\x1fvalidation.partial_foreign_key\x00is one column of the reference {{relation}}; set {{columns}} together\x1fvalidation.kept_foreign_key\x00is one column of the reference {{relation}}, and this write keeps {{kept}} as stored, so the reference cannot move here\x1ferror.access_denied\x00access denied\x1fvalidation.cascade_key_not_writable\x00links through {{column}}, which this write cannot set\x1fvalidation.cascade_relation_hidden\x00is hidden and takes no nested write\x1fvalidation.cascade_upsert_key\x00sets {{column}}, the key an upsert matches on; send the key instead\x1fvalidation.not_object\x00must be an object\x1fvalidation.keys_fold\x00keys {{first}} and {{second}} both name the field {{column}}\x1fvalidation.not_array\x00must be an array\x1fvalidation.not_object_or_id\x00must be an object or ID\x1fvalidation.beyond_precision\x00number is beyond exact float64 precision; send the integer as a JSON integer literal or a string\x1fvalidation.key_malformed\x00not an id this record can have\x1fvalidation.key_not_exact\x00primary key number is not exactly representable; send it as a JSON integer literal or a string\x1fvalidation.unsafe_url\x00unsafe URL or path\x1fvalidation.key_not_uploaded\x00storage key was not uploaded by this request\x1ferror.search_not_configured\x00?q= search is not configured for this entity: it declares no search fields\x1f"
