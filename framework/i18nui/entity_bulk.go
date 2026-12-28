package i18nui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	EntityBulkSelect, EntityBulkBar, EntityBulkAction        i18n.Phrase
	EntityBulkScope, EntityBulkSelected, EntityBulkPage      i18n.Phrase
	EntityBulkEvery, EntityBulkApply, EntityBulkTitle        i18n.Phrase
	EntityBulkConfirm, EntityBulkDelete, EntityBulkSet       i18n.Phrase
	EntityBulkMove, EntityBulkExport, EntityBulkDone         i18n.Phrase
	EntityBulkDeleted, EntityBulkRestored, EntityBulkUpdated i18n.Phrase
	EntityBulkQueued                                         i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_entity_bulk[:], packedPhrases_entity_bulk)
}

var phraseDsts_entity_bulk = [...]*i18n.Phrase{
	&EntityBulkSelect,
	&EntityBulkBar,
	&EntityBulkAction,
	&EntityBulkScope,
	&EntityBulkSelected,
	&EntityBulkPage,
	&EntityBulkEvery,
	&EntityBulkApply,
	&EntityBulkTitle,
	&EntityBulkConfirm,
	&EntityBulkDelete,
	&EntityBulkSet,
	&EntityBulkMove,
	&EntityBulkExport,
	&EntityBulkDone,
	&EntityBulkDeleted,
	&EntityBulkRestored,
	&EntityBulkUpdated,
	&EntityBulkQueued,
}

const packedPhrases_entity_bulk = "\x1fui.entity.bulkSelect\x00Select {{title}}\x1fui.entity.bulkBar\x00Bulk actions\x1fui.entity.bulkAction\x00Action\x1fui.entity.bulkScope\x00Apply to\x1fui.entity.bulkSelected\x00Selected rows\x1fui.entity.bulkPage\x00This page ({{count}})\x1fui.entity.bulkEvery\x00Every match ({{count}})\x1fui.entity.bulkApply\x00Apply\x1fui.entity.bulkTitle\x00Apply to the chosen {{entity}}?\x1fui.entity.bulkConfirm\x00The action runs on every row the scope names.\x1fui.entity.bulkDelete\x00Delete\x1fui.entity.bulkSet\x00Set {{field}} to {{value}}\x1fui.entity.bulkMove\x00Move: {{move}}\x1fui.entity.bulkExport\x00Export CSV\x1fui.entity.bulkDone\x00{{done}} done, {{skipped}} skipped, {{failed}} failed\x1fui.entity.bulkDeleted\x00{{count}} {{entity}} deleted\x1fui.entity.bulkRestored\x00{{count}} {{entity}} restored\x1fui.entity.bulkUpdated\x00{{count}} {{entity}} updated\x1fui.entity.bulkQueued\x00{{count}} {{entity}} queued\x1f"
