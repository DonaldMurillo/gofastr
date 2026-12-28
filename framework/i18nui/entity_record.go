package i18nui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	EntityCreate     i18n.Phrase
	EntitySave       i18n.Phrase
	EntityCreatedOn  i18n.Phrase
	EntityUpdatedOn  i18n.Phrase
	EntityDetails    i18n.Phrase
	EntityID         i18n.Phrase
	EntitySaved      i18n.Phrase
	EntityCreated    i18n.Phrase
	EntitySaveFailed i18n.Phrase
	EntityMoved      i18n.Phrase
	EntityMoveFailed i18n.Phrase
	EntityActionRan  i18n.Phrase

	EntityMoveConfirmTitle   i18n.Phrase
	EntityMoveConfirm        i18n.Phrase
	EntityMoveAccept         i18n.Phrase
	EntityActionConfirmTitle i18n.Phrase
	EntityActionConfirm      i18n.Phrase
	EntityTabEdit            i18n.Phrase
	EntityTabRelated         i18n.Phrase
	EntityTabActivity        i18n.Phrase
	EntityRecordSections     i18n.Phrase
	EntitySet                i18n.Phrase
	EntityNotSet             i18n.Phrase
	EntityKeepValue          i18n.Phrase
	EntityNoActivity         i18n.Phrase

	EntityCreateAnother    i18n.Phrase
	EntityCopyAPIURL       i18n.Phrase
	EntityPickerSearch     i18n.Phrase
	EntityPickerMore       i18n.Phrase
	EntityReadOnly         i18n.Phrase
	EntityLeaveGuard       i18n.Phrase
	EntityLeaveGuardTitle  i18n.Phrase
	EntityLeaveGuardAccept i18n.Phrase
	EntityUnchanged        i18n.Phrase
	EntityReplace          i18n.Phrase
	EntityReplaceHint      i18n.Phrase
	EntityNewValue         i18n.Phrase
	EntityTabApi           i18n.Phrase
	EntityApiJsonTitle     i18n.Phrase
	EntityApiRestTitle     i18n.Phrase
	EntityApiRestOff       i18n.Phrase
	EntityApiMcpTitle      i18n.Phrase
	EntityApiMcpOff        i18n.Phrase
	EntityApiResource      i18n.Phrase
	EntityApiRecord        i18n.Phrase
	EntityApiIndex         i18n.Phrase
	EntityOverride         i18n.Phrase
	EntityOverrideState    i18n.Phrase
	EntityOverrideReason   i18n.Phrase
	EntityOverrideHelp     i18n.Phrase
	EntityOverrideDone     i18n.Phrase
	EntityOverrideTitle    i18n.Phrase
	EntityOverrideConfirm  i18n.Phrase

	EntityActivityCreated  i18n.Phrase
	EntityActivityUpdated  i18n.Phrase
	EntityActivitySaved    i18n.Phrase
	EntityActivityDeleted  i18n.Phrase
	EntityActivityRestored i18n.Phrase
	EntityActivityMoved    i18n.Phrase
	EntityActivityOverride i18n.Phrase
	EntityActivityOther    i18n.Phrase
	EntityActivitySystem   i18n.Phrase
	EntityActivityReason   i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_entity_record[:], packedPhrases_entity_record)
}

var phraseDsts_entity_record = [...]*i18n.Phrase{
	&EntityCreate,
	&EntitySave,
	&EntityCreatedOn,
	&EntityUpdatedOn,
	&EntityDetails,
	&EntityID,
	&EntitySaved,
	&EntityCreated,
	&EntitySaveFailed,
	&EntityMoved,
	&EntityMoveFailed,
	&EntityActionRan,
	&EntityMoveConfirmTitle,
	&EntityMoveConfirm,
	&EntityMoveAccept,
	&EntityActionConfirmTitle,
	&EntityActionConfirm,
	&EntityTabEdit,
	&EntityTabRelated,
	&EntityTabActivity,
	&EntityRecordSections,
	&EntitySet,
	&EntityNotSet,
	&EntityKeepValue,
	&EntityNoActivity,
	&EntityCreateAnother,
	&EntityCopyAPIURL,
	&EntityPickerSearch,
	&EntityPickerMore,
	&EntityReadOnly,
	&EntityLeaveGuard,
	&EntityLeaveGuardTitle,
	&EntityLeaveGuardAccept,
	&EntityUnchanged,
	&EntityReplace,
	&EntityReplaceHint,
	&EntityNewValue,
	&EntityTabApi,
	&EntityApiJsonTitle,
	&EntityApiRestTitle,
	&EntityApiRestOff,
	&EntityApiMcpTitle,
	&EntityApiMcpOff,
	&EntityApiResource,
	&EntityApiRecord,
	&EntityApiIndex,
	&EntityOverride,
	&EntityOverrideState,
	&EntityOverrideReason,
	&EntityOverrideHelp,
	&EntityOverrideDone,
	&EntityOverrideTitle,
	&EntityOverrideConfirm,
	&EntityActivityCreated,
	&EntityActivityUpdated,
	&EntityActivitySaved,
	&EntityActivityDeleted,
	&EntityActivityRestored,
	&EntityActivityMoved,
	&EntityActivityOverride,
	&EntityActivityOther,
	&EntityActivitySystem,
	&EntityActivityReason,
}

const packedPhrases_entity_record = "\x1fui.entity.create\x00Create {{entity}}\x1fui.entity.save\x00Save\x1fui.entity.createdOn\x00Created {{date}}\x1fui.entity.updatedOn\x00Updated {{date}}\x1fui.entity.details\x00Details\x1fui.entity.id\x00ID\x1fui.entity.saved\x00Saved\x1fui.entity.created\x00{{entity}} created\x1fui.entity.saveFailed\x00Could not save.\x1fui.entity.moved\x00{{entity}} updated\x1fui.entity.moveFailed\x00Could not {{action}}.\x1fui.entity.actionRan\x00Ran {{action}}.\x1fui.entity.moveConfirmTitle\x00{{action}} this {{entity}}?\x1fui.entity.moveConfirm\x00It moves from {{from}} to {{to}}.\x1fui.entity.moveAccept\x00{{action}} {{entity}}\x1fui.entity.actionConfirmTitle\x00{{action}}?\x1fui.entity.actionConfirm\x00It runs on {{title}}.\x1fui.entity.tabEdit\x00Edit\x1fui.entity.tabRelated\x00Related\x1fui.entity.tabActivity\x00Activity\x1fui.entity.recordSections\x00Sections\x1fui.entity.set\x00Set\x1fui.entity.notSet\x00Not set\x1fui.entity.keepValue\x00Leave blank to keep the current value.\x1fui.entity.noActivity\x00No activity yet\x1fui.entity.createAnother\x00Create another\x1fui.entity.copyAPIURL\x00Copy API URL\x1fui.entity.pickerSearch\x00Search {{entities}}…\x1fui.entity.pickerMore\x00Showing the first {{n}}. Type to find others.\x1fui.entity.readOnly\x00This {{entity}} is read-only.\x1fui.entity.leaveGuard\x00You have unsaved changes. Leaving now discards them.\x1fui.entity.leaveGuardTitle\x00Discard unsaved changes?\x1fui.entity.leaveGuardAccept\x00Discard changes\x1fui.entity.unchanged\x00— unchanged —\x1fui.entity.replace\x00Replace\x1fui.entity.replaceHint\x00Saving the form keeps it. Type a new value and choose Replace to change it.\x1fui.entity.newValue\x00New value\x1fui.entity.tabApi\x00API\x1fui.entity.apiJsonTitle\x00This record as the API returns it\x1fui.entity.apiRestTitle\x00REST\x1fui.entity.apiRestOff\x00This entity is not exposed over REST.\x1fui.entity.apiMcpTitle\x00MCP tools\x1fui.entity.apiMcpOff\x00This entity is not exposed over MCP.\x1fui.entity.apiResource\x00Resource\x1fui.entity.apiRecord\x00This record\x1fui.entity.apiIndex\x00API index (llm.md)\x1fui.entity.override\x00Override status\x1fui.entity.overrideState\x00New status\x1fui.entity.overrideReason\x00Reason\x1fui.entity.overrideHelp\x00Required, at most 500 characters. Recorded in the audit log.\x1fui.entity.overrideDone\x00Status overridden\x1fui.entity.overrideTitle\x00Override the status of this {{entity}}?\x1fui.entity.overrideConfirm\x00The change skips the workflow and is recorded in the audit log with your reason.\x1fui.entity.activityCreated\x00{{actor}} created this {{entity}}\x1fui.entity.activityUpdated\x00{{actor}} made changes\x1fui.entity.activitySaved\x00{{actor}} saved this {{entity}}\x1fui.entity.activityDeleted\x00{{actor}} deleted this {{entity}}\x1fui.entity.activityRestored\x00{{actor}} restored this {{entity}}\x1fui.entity.activityMoved\x00{{actor}} ran {{action}}\x1fui.entity.activityOverride\x00{{actor}} overrode the status\x1fui.entity.activityOther\x00{{actor}}: {{action}}\x1fui.entity.activitySystem\x00System\x1fui.entity.activityReason\x00Reason: {{reason}}\x1f"
