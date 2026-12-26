package i18nui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	EntityEmpty     i18n.Phrase
	EntityAdd       i18n.Phrase
	EntityEmptyBody i18n.Phrase

	EntityNoMatch       i18n.Phrase
	EntityNoMatchBody   i18n.Phrase
	EntityClearSearch   i18n.Phrase
	EntityViewEmpty     i18n.Phrase
	EntityViewEmptyBody i18n.Phrase
	EntityCount         i18n.Phrase
	EntityCountOne      i18n.Phrase
	EntitySearch        i18n.Phrase
	EntityViewAll       i18n.Phrase
	EntityRowActions    i18n.Phrase
	EntityPageSize      i18n.Phrase
	EntityRange         i18n.Phrase
	EntityViews         i18n.Phrase

	EntityFilterInvalidTitle i18n.Phrase
	EntityFilterInvalidBody  i18n.Phrase

	EntityQueryBoxField i18n.Phrase

	EntityInlineEdit     i18n.Phrase
	EntityInlineEditHint i18n.Phrase
	EntityLayout         i18n.Phrase
	EntityLayoutTable    i18n.Phrase
	EntityLayoutCards    i18n.Phrase
	EntityFilterRows     i18n.Phrase
	EntityFilterRowField i18n.Phrase
	EntityFilterRowOp    i18n.Phrase
	EntityFilterRowValue i18n.Phrase
	EntityFilterOpEq     i18n.Phrase
	EntityFilterOpNe     i18n.Phrase
	EntityFilterOpLike   i18n.Phrase
	EntityFilterOpGt     i18n.Phrase
	EntityFilterOpLt     i18n.Phrase
	EntityFilterOpGte    i18n.Phrase
	EntityFilterOpLte    i18n.Phrase

	EntityQueryBoxHelp      i18n.Phrase
	EntityQueryBoxExample   i18n.Phrase
	EntityQueryBoxOperators i18n.Phrase
	EntityQueryBoxJoin      i18n.Phrase
	EntityQueryBoxFields    i18n.Phrase

	EntityColumns i18n.Phrase

	EntityViewDeleted      i18n.Phrase
	EntityDeletedEmpty     i18n.Phrase
	EntityDeletedEmptyBody i18n.Phrase
	EntityRestore          i18n.Phrase
	EntityPurge            i18n.Phrase
	EntityPurgeTitle       i18n.Phrase
	EntityPurgeConfirm     i18n.Phrase
	EntityRestored         i18n.Phrase
	EntityPurged           i18n.Phrase
	EntityRestoreFailed    i18n.Phrase
	EntityPurgeFailed      i18n.Phrase

	EntitySavedGoneTitle     i18n.Phrase
	EntitySavedGoneBody      i18n.Phrase
	EntitySavedViews         i18n.Phrase
	EntitySavedName          i18n.Phrase
	EntitySavedSave          i18n.Phrase
	EntitySavedDelete        i18n.Phrase
	EntitySavedDeleteTitle   i18n.Phrase
	EntitySavedDeleteConfirm i18n.Phrase
	EntitySavedSaved         i18n.Phrase
	EntitySavedDeleted       i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_entity_list[:], packedPhrases_entity_list)
}

var phraseDsts_entity_list = [...]*i18n.Phrase{
	&EntityEmpty,
	&EntityAdd,
	&EntityEmptyBody,
	&EntityNoMatch,
	&EntityNoMatchBody,
	&EntityClearSearch,
	&EntityViewEmpty,
	&EntityViewEmptyBody,
	&EntityCount,
	&EntityCountOne,
	&EntitySearch,
	&EntityViewAll,
	&EntityRowActions,
	&EntityPageSize,
	&EntityRange,
	&EntityViews,
	&EntityFilterInvalidTitle,
	&EntityFilterInvalidBody,
	&EntityQueryBoxField,
	&EntityInlineEdit,
	&EntityInlineEditHint,
	&EntityLayout,
	&EntityLayoutTable,
	&EntityLayoutCards,
	&EntityFilterRows,
	&EntityFilterRowField,
	&EntityFilterRowOp,
	&EntityFilterRowValue,
	&EntityFilterOpEq,
	&EntityFilterOpNe,
	&EntityFilterOpLike,
	&EntityFilterOpGt,
	&EntityFilterOpLt,
	&EntityFilterOpGte,
	&EntityFilterOpLte,
	&EntityQueryBoxHelp,
	&EntityQueryBoxExample,
	&EntityQueryBoxOperators,
	&EntityQueryBoxJoin,
	&EntityQueryBoxFields,
	&EntityColumns,
	&EntityViewDeleted,
	&EntityDeletedEmpty,
	&EntityDeletedEmptyBody,
	&EntityRestore,
	&EntityPurge,
	&EntityPurgeTitle,
	&EntityPurgeConfirm,
	&EntityRestored,
	&EntityPurged,
	&EntityRestoreFailed,
	&EntityPurgeFailed,
	&EntitySavedGoneTitle,
	&EntitySavedGoneBody,
	&EntitySavedViews,
	&EntitySavedName,
	&EntitySavedSave,
	&EntitySavedDelete,
	&EntitySavedDeleteTitle,
	&EntitySavedDeleteConfirm,
	&EntitySavedSaved,
	&EntitySavedDeleted,
}

const packedPhrases_entity_list = "\x1fui.entity.empty\x00No {{entity}} yet\x1fui.entity.add\x00Add {{entity}}\x1fui.entity.emptyBody\x00They will appear here once created.\x1fui.entity.noMatch\x00No {{entity}} match\x1fui.entity.noMatchBody\x00Try another search, or clear the filters.\x1fui.entity.clearSearch\x00Clear search and filters\x1fui.entity.viewEmpty\x00No {{entity}} in this view\x1fui.entity.viewEmptyBody\x00The other views may hold some.\x1fui.entity.count\x00{{count}} {{entity}}\x1fui.entity.countOne\x001 {{entity}}\x1fui.entity.search\x00Search {{entity}}\x1fui.entity.viewAll\x00All\x1fui.entity.rowActions\x00Actions for {{title}}\x1fui.entity.pageSize\x00Rows per page\x1fui.entity.range\x00{{from}}–{{to}} of {{total}}\x1fui.entity.views\x00Views\x1fui.entity.filterInvalid\x00Filter not applied\x1fui.entity.filterInvalidBody\x00The filter could not be applied. Check its text and try again.\x1fui.entity.queryBoxField\x00Filter expression\x1fui.entity.inlineEdit\x00Edit {{field}} of {{title}}\x1fui.entity.inlineEditHint\x00Select a value to edit it in place.\x1fui.entity.layout\x00Layout\x1fui.entity.layoutTable\x00Table\x1fui.entity.layoutCards\x00Cards\x1fui.entity.filterRows\x00Filter where\x1fui.entity.filterRowField\x00Field\x1fui.entity.filterRowOp\x00Operator\x1fui.entity.filterRowValue\x00Value\x1fui.entity.filterOpEq\x00is\x1fui.entity.filterOpNe\x00is not\x1fui.entity.filterOpLike\x00contains\x1fui.entity.filterOpGt\x00more than\x1fui.entity.filterOpLt\x00less than\x1fui.entity.filterOpGte\x00at least\x1fui.entity.filterOpLte\x00at most\x1fui.entity.queryBoxHelp\x00Compare a field with a value. Quote text.\x1fui.entity.queryBoxExample\x00Example\x1fui.entity.queryBoxOperators\x00Operators\x1fui.entity.queryBoxJoin\x00Join\x1fui.entity.queryBoxFields\x00Fields\x1fui.entity.columns\x00Columns\x1fui.entity.viewDeleted\x00Deleted\x1fui.entity.deletedEmpty\x00No deleted {{entity}} yet\x1fui.entity.deletedEmptyBody\x00Rows you delete will appear here until they are restored or deleted permanently.\x1fui.entity.restore\x00Restore\x1fui.entity.purge\x00Delete permanently\x1fui.entity.purgeTitle\x00Delete this {{entity}} permanently?\x1fui.entity.purgeConfirm\x00It leaves the trash and cannot be restored.\x1fui.entity.restored\x00{{entity}} restored\x1fui.entity.purged\x00{{entity}} deleted permanently\x1fui.entity.restoreFailed\x00Could not restore.\x1fui.entity.purgeFailed\x00Could not delete permanently.\x1fui.entity.savedGone\x00This view no longer applies\x1fui.entity.savedGoneBody\x00Its filter or columns no longer match this list. Showing every row instead.\x1fui.entity.savedViews\x00Saved views\x1fui.entity.savedName\x00View name\x1fui.entity.savedSave\x00Save view\x1fui.entity.savedDelete\x00Delete view\x1fui.entity.savedDeleteTitle\x00Delete this saved view?\x1fui.entity.savedDeleteConfirm\x00The view's filters and columns go; the records stay.\x1fui.entity.savedSaved\x00View saved.\x1fui.entity.savedDeleted\x00View deleted.\x1f"
