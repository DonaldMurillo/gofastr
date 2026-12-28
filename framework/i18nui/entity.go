package i18nui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	EntityAccessDenied, EntitySlotFailed, EntitySlotFailedBody i18n.Phrase
	EntityLoadFailed, EntityNotFound, EntityNotFoundBody       i18n.Phrase
	EntityNew, EntityView, EntityCancel, EntityDelete          i18n.Phrase
	EntityDeleteTitle, EntityDeleteConfirm, EntityDeleteSoft   i18n.Phrase
	EntityUndo, EntityDeleteFailed, EntityDeleted              i18n.Phrase
	EntityDuplicate, EntityCopyLink, EntityOpen, EntitySelect  i18n.Phrase
	EntityYes, EntityNo, EntityCurrency                        i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_entity[:], packedPhrases_entity)
}

var phraseDsts_entity = [...]*i18n.Phrase{
	&EntityAccessDenied,
	&EntitySlotFailed,
	&EntitySlotFailedBody,
	&EntityLoadFailed,
	&EntityNotFound,
	&EntityNotFoundBody,
	&EntityNew,
	&EntityView,
	&EntityCancel,
	&EntityDelete,
	&EntityDeleteTitle,
	&EntityDeleteConfirm,
	&EntityDeleteSoft,
	&EntityUndo,
	&EntityDeleteFailed,
	&EntityDeleted,
	&EntityDuplicate,
	&EntityCopyLink,
	&EntityOpen,
	&EntitySelect,
	&EntityYes,
	&EntityNo,
	&EntityCurrency,
}

const packedPhrases_entity = "\x1fui.entity.accessDenied\x00You do not have permission to view {{entity}}.\x1fui.entity.slotFailed\x00Couldn't load this section\x1fui.entity.slotFailedBody\x00See server logs.\x1fui.entity.loadFailed\x00Couldn't load {{entity}}\x1fui.entity.notFound\x00Not found\x1fui.entity.notFoundBody\x00This {{entity}} does not exist.\x1fui.entity.new\x00New {{entity}}\x1fui.entity.view\x00View\x1fui.entity.cancel\x00Cancel\x1fui.entity.delete\x00Delete\x1fui.entity.deleteTitle\x00Delete this {{entity}}?\x1fui.entity.deleteConfirm\x00This cannot be undone.\x1fui.entity.deleteSoft\x00It can be restored afterwards.\x1fui.entity.undo\x00Undo\x1fui.entity.deleteFailed\x00Could not delete this {{entity}}.\x1fui.entity.deleted\x00{{entity}} deleted\x1fui.entity.duplicate\x00Duplicate\x1fui.entity.copyLink\x00Copy link\x1fui.entity.open\x00Open {{entity}}\x1fui.entity.select\x00— Select —\x1fui.entity.yes\x00Yes\x1fui.entity.no\x00No\x1fui.entity.currency\x00$\x1f"
