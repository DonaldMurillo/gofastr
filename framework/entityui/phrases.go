package entityui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonAccessDenied      i18n.Phrase
	reasonDeleteFailed      i18n.Phrase
	reasonInvalidReturnPath i18n.Phrase
	reasonMissingReturnPath i18n.Phrase
	reasonNotDeleted        i18n.Phrase
	reasonSaveFailed        i18n.Phrase
	reasonTooManySavedViews i18n.Phrase
	reasonViewNameRequired  i18n.Phrase
	reasonViewNameTaken     i18n.Phrase
	reasonViewSignIn        i18n.Phrase
	reasonViewTooLong       i18n.Phrase
	reasonWriteFailed       i18n.Phrase

	reasonBulkNone         i18n.Phrase
	reasonBulkUnknown      i18n.Phrase
	reasonBulkOverCap      i18n.Phrase
	reasonBulkNeedsUser    i18n.Phrase
	reasonBulkNeedsSession i18n.Phrase
	reasonBulkBadFilter    i18n.Phrase
	reasonBulkFailed       i18n.Phrase
	reasonBulkBadScope     i18n.Phrase
	reasonBulkEveryOverCap i18n.Phrase
	reasonBulkStale        i18n.Phrase
	reasonSavedBadFilter   i18n.Phrase
	reasonSavedBadCols     i18n.Phrase
	reasonSavedBadText     i18n.Phrase
	reasonOverrideFailed   i18n.Phrase
	reasonOverrideBlank    i18n.Phrase
	reasonOverrideLong     i18n.Phrase
	reasonOverrideStateBad i18n.Phrase
	reasonOverrideNoAudit  i18n.Phrase
	reasonOverrideDenied   i18n.Phrase

	reasonExportUnknownParam i18n.Phrase
	reasonExportBadQuery     i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&reasonAccessDenied,
	&reasonDeleteFailed,
	&reasonInvalidReturnPath,
	&reasonMissingReturnPath,
	&reasonNotDeleted,
	&reasonSaveFailed,
	&reasonTooManySavedViews,
	&reasonViewNameRequired,
	&reasonViewNameTaken,
	&reasonViewSignIn,
	&reasonViewTooLong,
	&reasonWriteFailed,
	&reasonBulkNone,
	&reasonBulkUnknown,
	&reasonBulkOverCap,
	&reasonBulkNeedsUser,
	&reasonBulkNeedsSession,
	&reasonBulkBadFilter,
	&reasonBulkFailed,
	&reasonBulkBadScope,
	&reasonBulkEveryOverCap,
	&reasonBulkStale,
	&reasonSavedBadFilter,
	&reasonSavedBadCols,
	&reasonSavedBadText,
	&reasonOverrideFailed,
	&reasonOverrideBlank,
	&reasonOverrideLong,
	&reasonOverrideStateBad,
	&reasonOverrideNoAudit,
	&reasonOverrideDenied,
	&reasonExportUnknownParam,
	&reasonExportBadQuery,
}

const packedPhrases_phrases = "\x1ferror.access_denied\x00access denied\x1fentityui.delete_failed\x00delete failed\x1fentityui.invalid_return_path\x00invalid return path\x1fentityui.missing_return_path\x00missing return path\x1fentityui.not_deleted\x00not deleted\x1fentityui.save_failed\x00save failed\x1fentityui.too_many_saved_views\x00too many saved views\x1fentityui.view_name_required\x00a saved view needs a name\x1fentityui.view_name_taken\x00a saved view with that name exists\x1fentityui.view_sign_in\x00sign in to save views\x1fentityui.view_too_long\x00saved view name, filter or columns too long\x1fentityui.write_failed\x00write failed\x1fentityui.bulk_none\x00Nothing selected that you may change.\x1fentityui.bulk_unknown\x00That action is not available.\x1fentityui.bulk_over_cap\x00Select at most {{cap}} records at once.\x1fentityui.bulk_needs_user\x00Sign in to run an action over more than {{cap}} records.\x1fentityui.bulk_needs_session\x00Queued bulk actions require an interactive session, not a scoped token.\x1fentityui.bulk_bad_filter\x00The filter could not be applied, so every match is not available.\x1fentityui.bulk_failed\x00The action could not be run.\x1fentityui.bulk_bad_scope\x00Choose which records to apply it to.\x1fentityui.bulk_every_over_cap\x00Every match stops at {{cap}} records; narrow the list first.\x1fentityui.bulk_stale\x00The list changed since it was shown. Reload it and try again.\x1fentityui.saved_bad_filter\x00The filter does not apply to this list.\x1fentityui.saved_bad_cols\x00The columns do not apply to this list.\x1fentityui.saved_bad_text\x00The name or filter holds characters that cannot be stored.\x1fentityui.override_failed\x00Could not override the status.\x1fentityui.override_blank\x00A reason is required.\x1fentityui.override_long\x00The reason is longer than 500 characters.\x1fentityui.override_state_bad\x00That status is not one this entity declares.\x1fentityui.override_no_audit\x00A status override needs an audit log on this entity.\x1fentityui.override_denied\x00You may not override the status of this {{entity}}.\x1fentityui.export_unknown_param\x00{{name}} is not a parameter of this list, so the export cannot narrow to it.\x1fentityui.export_bad_query\x00the export query could not be read: {{detail}}\x1f"
