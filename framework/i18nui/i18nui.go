// Package i18nui holds the phrases framework UI surfaces show, each an
// [i18n.Phrase] a catalog entry under its key translates, and the Entity*
// helpers that resolve the strings an entity's Display config names.
package i18nui

import (
	"context"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/inflect"
)

var (
	PaginationPrevious i18n.Phrase
	PaginationNext     i18n.Phrase
	PaginationPage     i18n.Phrase
	PaginationOf       i18n.Phrase
	PaginationShowing  i18n.Phrase
	PaginationResults  i18n.Phrase
	PaginationLabel    i18n.Phrase

	EmptyStateTitle i18n.Phrase
	EmptyStateDesc  i18n.Phrase

	DialogConfirm i18n.Phrase
	DialogCancel  i18n.Phrase
	DialogClose   i18n.Phrase
	DialogSave    i18n.Phrase
	DialogDelete  i18n.Phrase
	// DialogConfirmTitle titles the confirm dialog a
	// data-cui-confirm control opens when it names no title.
	DialogConfirmTitle i18n.Phrase

	ToastSuccess i18n.Phrase
	ToastError   i18n.Phrase
	ToastWarning i18n.Phrase
	ToastInfo    i18n.Phrase

	BannerDismiss i18n.Phrase

	ConsentReject i18n.Phrase
	ConsentAccept i18n.Phrase
	ConsentChoose i18n.Phrase
	ConsentSave   i18n.Phrase
	ConsentOK     i18n.Phrase
	ConsentPolicy i18n.Phrase

	TableSortAsc   i18n.Phrase
	TableSortDesc  i18n.Phrase
	TableNoSort    i18n.Phrase
	TableFilter    i18n.Phrase
	TableNoResults i18n.Phrase
	TableLoading   i18n.Phrase

	FileUploadDrop   i18n.Phrase
	FileUploadBrowse i18n.Phrase
	FileUploadRemove i18n.Phrase

	FormSubmit  i18n.Phrase
	FormReset   i18n.Phrase
	FormSending i18n.Phrase
	FormSuccess i18n.Phrase
	FormError   i18n.Phrase
	FormYes     i18n.Phrase
	FormNo      i18n.Phrase

	SearchPlaceholder i18n.Phrase
	SearchNoResults   i18n.Phrase

	AuthLogin      i18n.Phrase
	AuthLogout     i18n.Phrase
	AuthSignup     i18n.Phrase
	AuthEmail      i18n.Phrase
	AuthPassword   i18n.Phrase // nosecret: UI label, not a credential
	AuthRememberMe i18n.Phrase
	// AuthOneTimeCode labels a ui.OneTimeCode field.
	AuthOneTimeCode i18n.Phrase
	// AuthForgotPassword is the sign-in form's link to the password reset.
	AuthForgotPassword i18n.Phrase // nosecret: UI label, not a credential

	RepeaterAdd    i18n.Phrase
	RepeaterRemove i18n.Phrase

	PasswordInputShow i18n.Phrase // nosecret: UI label, not a credential
	PasswordInputHide i18n.Phrase // nosecret: UI label, not a credential

	LightboxLabel    i18n.Phrase
	LightboxPrev     i18n.Phrase
	LightboxNext     i18n.Phrase
	LightboxDownload i18n.Phrase

	StepWizardBack   i18n.Phrase
	StepWizardNext   i18n.Phrase
	StepWizardSubmit i18n.Phrase

	TableEmptyDesc i18n.Phrase
	TableSortBy    i18n.Phrase
	TableSelectAll i18n.Phrase

	FilterToolbarLabel  i18n.Phrase
	FilterApply         i18n.Phrase
	FilterReset         i18n.Phrase
	ShortcutSheetTitle  i18n.Phrase
	TextAreaInvalidJSON i18n.Phrase
	InlineEditSave      i18n.Phrase
	InlineEditSaved     i18n.Phrase
	SelectionCount      i18n.Phrase
	SelectionClear      i18n.Phrase
	SelectionCopy       i18n.Phrase
	SelectionCopied     i18n.Phrase
	SelectionCopyFailed i18n.Phrase

	ColumnShow     i18n.Phrase
	ColumnHide     i18n.Phrase
	ColumnMoveUp   i18n.Phrase
	ColumnMoveDown i18n.Phrase
	FilterAll      i18n.Phrase
	FilterAllPlain i18n.Phrase
	FilterSortBy   i18n.Phrase

	FilterClearAll   i18n.Phrase
	FilterChipRemove i18n.Phrase

	SearchInputPlaceholder i18n.Phrase
	SearchLabel            i18n.Phrase
	SearchClear            i18n.Phrase

	SearchResultsCount i18n.Phrase
	SearchResultsOne   i18n.Phrase
	SearchResultsNone  i18n.Phrase
	SearchResultsLabel i18n.Phrase
	SearchResultsMore  i18n.Phrase
	SearchResultsAll   i18n.Phrase

	CommandPalettePlaceholder i18n.Phrase
	CommandPaletteOpen        i18n.Phrase
	CommandPaletteTitle       i18n.Phrase
	CommandPaletteNavigate    i18n.Phrase
	CommandPaletteSelect      i18n.Phrase
	CommandPaletteClose       i18n.Phrase

	DiffOld   i18n.Phrase
	DiffNew   i18n.Phrase
	DiffLabel i18n.Phrase

	FormErrorsSummary      i18n.Phrase
	FormHasErrors          i18n.Phrase
	FormSave               i18n.Phrase
	ValidationSummaryTitle i18n.Phrase

	CarouselPrevious   i18n.Phrase
	CarouselNext       i18n.Phrase
	CarouselGoTo       i18n.Phrase
	CarouselPagination i18n.Phrase

	CounterDecrement i18n.Phrase
	CounterIncrement i18n.Phrase
	CounterLabel     i18n.Phrase

	NumberDecrement i18n.Phrase
	NumberIncrement i18n.Phrase

	Loading i18n.Phrase

	SparklineNoData i18n.Phrase

	ChartNoData        i18n.Phrase
	ChartNotEnoughData i18n.Phrase
	ChartValue         i18n.Phrase
	GaugeNoData        i18n.Phrase
	ScatterPoint       i18n.Phrase
	ScatterPointBare   i18n.Phrase
	HeatmapCell        i18n.Phrase
	HeatmapNoData      i18n.Phrase
	HeatmapLess        i18n.Phrase
	HeatmapMore        i18n.Phrase

	WaterfallStep     i18n.Phrase
	WaterfallStart    i18n.Phrase
	WaterfallTook     i18n.Phrase
	WaterfallTimeline i18n.Phrase
	WaterfallEmpty    i18n.Phrase
	DurationMicros    i18n.Phrase
	DurationMillis    i18n.Phrase
	DurationSeconds   i18n.Phrase

	SignOut i18n.Phrase

	DropzoneDropFiles     i18n.Phrase
	DropzoneDropFile      i18n.Phrase
	DropzoneMaxSize       i18n.Phrase
	DropzoneMaxSizeSuffix i18n.Phrase

	FileUploadDropSingle i18n.Phrase
	FileMaxSize          i18n.Phrase

	SkipToMain i18n.Phrase

	NotificationDismiss i18n.Phrase
	NotificationEmpty   i18n.Phrase

	PollingLive i18n.Phrase

	CopyCopy        i18n.Phrase
	CopyCopied      i18n.Phrase
	CopyFailed      i18n.Phrase
	CopyNotCopied   i18n.Phrase
	CopyToClipboard i18n.Phrase
	CopyLink        i18n.Phrase
	DrawerOpenPage  i18n.Phrase
	DrawerOpenPanel i18n.Phrase
	DrawerPrev      i18n.Phrase
	DrawerNext      i18n.Phrase

	AgoNow     i18n.Phrase
	AgoMinutes i18n.Phrase
	AgoHours   i18n.Phrase
	AgoDays    i18n.Phrase

	ChangeFrom i18n.Phrase
	ChangeTo   i18n.Phrase

	ProgressLabel i18n.Phrase

	StepRailLabel i18n.Phrase

	AvatarStatusOnline  i18n.Phrase
	AvatarStatusAway    i18n.Phrase
	AvatarStatusBusy    i18n.Phrase
	AvatarStatusOffline i18n.Phrase

	AvatarGroupLabel    i18n.Phrase
	AvatarGroupMore     i18n.Phrase
	ContentRowSidebar   i18n.Phrase
	ContentRowToolbar   i18n.Phrase
	ToolbarMore         i18n.Phrase
	ContentRowAside     i18n.Phrase
	FilterChipBarLabel  i18n.Phrase
	GalleryLabel        i18n.Phrase
	ListDetailBack      i18n.Phrase
	SidebarOpenDrawer   i18n.Phrase
	SidebarCloseDrawer  i18n.Phrase
	SidebarDrawerLabel  i18n.Phrase
	NetworkRetryTitle   i18n.Phrase
	NetworkRetryText    i18n.Phrase
	NetworkRetryNowText i18n.Phrase

	TagRemove i18n.Phrase

	StepWizardStep   i18n.Phrase
	StepWizardStepOf i18n.Phrase

	Section i18n.Phrase

	ThemeToggle      i18n.Phrase
	ThemeLight       i18n.Phrase
	ThemeDark        i18n.Phrase
	ThemeAuto        i18n.Phrase
	ThemeColorScheme i18n.Phrase

	LanguageMenu i18n.Phrase

	ThemePicker  i18n.Phrase
	ThemeDefault i18n.Phrase

	NavPrimary       i18n.Phrase
	NavMobilePrimary i18n.Phrase
	NavToggle        i18n.Phrase

	NavMoreArticles i18n.Phrase

	RepeaterRemoveItem i18n.Phrase

	DismissTitled            i18n.Phrase
	TagRemoveLabelled        i18n.Phrase
	ActionFailed             i18n.Phrase
	ColorPick                i18n.Phrase
	PasswordRevealShow       i18n.Phrase
	PasswordRevealHide       i18n.Phrase
	ToneInfo                 i18n.Phrase
	ToneSuccess              i18n.Phrase
	ToneWarning              i18n.Phrase
	ToneDanger               i18n.Phrase
	FileSelected             i18n.Phrase
	FilesSelected            i18n.Phrase
	FileWrongType            i18n.Phrase
	FileTooBig               i18n.Phrase
	FileTooMany              i18n.Phrase
	FileTotalTooBig          i18n.Phrase
	FileRemoveOne            i18n.Phrase
	FileUploading            i18n.Phrase
	FileUploadDone           i18n.Phrase
	FileUploadPaused         i18n.Phrase
	FileUploadCanceled       i18n.Phrase
	FileUploadFailed         i18n.Phrase
	FilePause                i18n.Phrase
	FileResume               i18n.Phrase
	FileRetry                i18n.Phrase
	FileStartUpload          i18n.Phrase
	FileChange               i18n.Phrase
	ValidationProblem        i18n.Phrase
	TableSortedBy            i18n.Phrase
	TableDirAscending        i18n.Phrase
	TableDirDescending       i18n.Phrase
	HuiBackToTop             i18n.Phrase
	HuiCopyStatus            i18n.Phrase
	HuiNumberDecrement       i18n.Phrase
	HuiNumberIncrement       i18n.Phrase
	HuiRangeLow              i18n.Phrase
	HuiRangeHigh             i18n.Phrase
	HuiRangeValue            i18n.Phrase
	HuiRatingChoice          i18n.Phrase
	HuiTagInputAdd           i18n.Phrase
	HuiTagInputAdded         i18n.Phrase
	HuiTagInputRemoved       i18n.Phrase
	HuiRepeaterRemove        i18n.Phrase
	HuiNotificationCount     i18n.Phrase
	HuiStepOf                i18n.Phrase
	HuiStepName              i18n.Phrase
	HuiTableOfContentsLabel  i18n.Phrase
	HuiCarouselSlide         i18n.Phrase
	HuiCarouselGoToSlide     i18n.Phrase
	HuiCarouselRole          i18n.Phrase
	HuiCarouselSlideRole     i18n.Phrase
	HuiCarouselPause         i18n.Phrase
	HuiPaneSecondary         i18n.Phrase
	HuiPaneTertiary          i18n.Phrase
	HuiResizableHandle       i18n.Phrase
	HuiResizableHeightHandle i18n.Phrase
	HuiResizableFull         i18n.Phrase
	HuiFullscreenOpen        i18n.Phrase
	HuiFullscreenClose       i18n.Phrase
	HuiOverlayClose          i18n.Phrase
	HuiOverlayDialog         i18n.Phrase

	HuiJSONObject                i18n.Phrase
	HuiJSONArray                 i18n.Phrase
	HuiJSONNull                  i18n.Phrase
	HuiJSONTrue                  i18n.Phrase
	HuiJSONFalse                 i18n.Phrase
	HuiJSONEmptyObj              i18n.Phrase
	HuiJSONEmptyArr              i18n.Phrase
	HuiJSONTruncated             i18n.Phrase
	HuiComboboxLoading           i18n.Phrase
	HuiComboboxNoResults         i18n.Phrase
	HuiComboboxResultCount       i18n.Phrase
	HuiComboboxResultsLabel      i18n.Phrase
	HuiSidebarCollapse           i18n.Phrase
	HuiSidebarExpand             i18n.Phrase
	HuiSidebarCollapseText       i18n.Phrase
	HuiBreadcrumbsLabel          i18n.Phrase
	HuiSortableItemRole          i18n.Phrase
	HuiSortableDragLabel         i18n.Phrase
	HuiSortableGrabbed           i18n.Phrase
	HuiSortablePosition          i18n.Phrase
	HuiSortableMoved             i18n.Phrase
	HuiSortableSaved             i18n.Phrase
	HuiSortableReverted          i18n.Phrase
	HuiSortableCancelled         i18n.Phrase
	HuiSortableConflictReverted  i18n.Phrase
	HuiSortableConflictRefreshed i18n.Phrase
	HuiMultiSelectPlaceholder    i18n.Phrase
	HuiOneTimeCodeDigit          i18n.Phrase
)

var (
	HuiDatePickerPrevMonth i18n.Phrase
	HuiDatePickerNextMonth i18n.Phrase
	HuiDatePickerPrevYear  i18n.Phrase
	HuiDatePickerNextYear  i18n.Phrase
	HuiDatePickerStart     i18n.Phrase
	HuiDatePickerEnd       i18n.Phrase
	HuiDatePickerChosen    i18n.Phrase
	HuiDatePickerChooseEnd i18n.Phrase
	HuiDatePickerRange     i18n.Phrase
	HuiDatePickerFailed    i18n.Phrase
)

var (
	CodeBlockSource     i18n.Phrase
	CodeBlockLangSource i18n.Phrase
	CodeBlockLines      i18n.Phrase
	CodeBlockLinesOne   i18n.Phrase
	CodeBlockCopy       i18n.Phrase
	CodeBlockCopied     i18n.Phrase
	CodeBlockNotCopied  i18n.Phrase
	CodeBlockCopyOf     i18n.Phrase
)

var (
	PricingRecommended i18n.Phrase
	PricingChoose      i18n.Phrase
)

var (
	ShortcutLabel i18n.Phrase
	KeyCtrl       i18n.Phrase
	KeyMod        i18n.Phrase
	KeyShift      i18n.Phrase
	KeyAlt        i18n.Phrase
	KeyEnter      i18n.Phrase
	KeyEsc        i18n.Phrase
	KeyTab        i18n.Phrase
	KeySpace      i18n.Phrase
	KeyUp         i18n.Phrase
	KeyDown       i18n.Phrase
	KeyLeft       i18n.Phrase
	KeyRight      i18n.Phrase
)

// HTML is [i18n.Phrase.Text] for a line that carries markup: the
// translated text is escaped and each {{name}} becomes vars[name] as
// given. The caller escapes what it builds each value from.
func HTML(ctx context.Context, p i18n.Phrase, vars map[string]render.HTML) render.HTML {
	var b strings.Builder
	i18n.Expand(p.Text(ctx), func(text string) { b.WriteString(string(render.Text(text))) }, func(name string) bool {
		v, ok := vars[name]
		b.WriteString(string(v))
		return ok
	})
	return render.HTML(b.String())
}

// EntitySingular returns entity.<entity>.singular, else display, else the
// entity name singularized and title-cased. A nil tr reads the ctx's.
func EntitySingular(ctx context.Context, tr *i18n.Translator, entityName, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".singular", display, inflect.Singular(entityName))
}

// EntityPlural returns entity.<entity>.plural, else display, else the
// entity name title-cased.
func EntityPlural(ctx context.Context, tr *i18n.Translator, entityName, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".plural", display, entityName)
}

// EntityNoun returns the entity's name for use inside a sentence: the
// plural or singular catalog entry as written, else display or the derived
// name with each word capitalized only at its start lowercased.
func EntityNoun(ctx context.Context, tr *i18n.Translator, entityName, display string, plural bool) string {
	key, slug := "entity."+entityName+".singular", inflect.Singular(entityName)
	if plural {
		key, slug = "entity."+entityName+".plural", entityName
	}
	if got, ok := catalogString(ctx, tr, key); ok {
		return got
	}
	name := display
	if name == "" {
		name = titleCase(slug)
	}
	words := strings.Fields(name)
	for i, w := range words {
		runes := []rune(w)
		plain := true
		for _, r := range runes[1:] {
			if unicode.IsUpper(r) {
				plain = false
				break
			}
		}
		if plain {
			runes[0] = unicode.ToLower(runes[0])
			words[i] = string(runes)
		}
	}
	return fallback(ctx, tr, strings.Join(words, " "))
}

// EntityDescription returns entity.<entity>.description, else display,
// else "".
func EntityDescription(ctx context.Context, tr *i18n.Translator, entityName, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".description", display, "")
}

// FieldLabel returns entity.<entity>.fields.<field>.label, else display,
// else the humanized field name.
func FieldLabel(ctx context.Context, tr *i18n.Translator, entityName, fieldName, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".fields."+fieldName+".label", display, humanize(fieldName))
}

// RelationLabel is FieldLabel for a Relation field, whose humanized
// fallback drops a trailing "_id", "Id" or "ID".
func RelationLabel(ctx context.Context, tr *i18n.Translator, entityName, fieldName, display string) string {
	if display == "" {
		display = humanize(trimIDSuffix(fieldName))
	}
	return FieldLabel(ctx, tr, entityName, fieldName, display)
}

func trimIDSuffix(name string) string {
	for _, suf := range []string{"_id", "_Id", "_ID", "Id", "ID"} {
		if len(name) > len(suf) && strings.HasSuffix(name, suf) {
			return strings.TrimSuffix(name, suf)
		}
	}
	return name
}

// FieldHelp returns entity.<entity>.fields.<field>.help, else display,
// else "".
func FieldHelp(ctx context.Context, tr *i18n.Translator, entityName, fieldName, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".fields."+fieldName+".help", display, "")
}

// FieldValueLabel returns entity.<entity>.fields.<field>.values.<value>,
// else the value title-cased ("past_due" is "Past due").
func FieldValueLabel(ctx context.Context, tr *i18n.Translator, entityName, fieldName, value string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".fields."+fieldName+".values."+value, "", value)
}

// ViewLabel returns entity.<entity>.views.<key>, else display, else the
// key title-cased.
func ViewLabel(ctx context.Context, tr *i18n.Translator, entityName, key, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".views."+key, display, key)
}

// TransitionLabel returns entity.<entity>.transitions.<key>, else
// display, else the key title-cased.
func TransitionLabel(ctx context.Context, tr *i18n.Translator, entityName, key, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".transitions."+key, display, key)
}

// SectionLabel returns entity.<entity>.sections.<key>, else display, else
// the key title-cased.
func SectionLabel(ctx context.Context, tr *i18n.Translator, entityName, key, display string) string {
	return displayLabel(ctx, tr, "entity."+entityName+".sections."+key, display, key)
}

// NavGroupLabel returns nav.groups.<key>, else display, else the key
// title-cased.
func NavGroupLabel(ctx context.Context, tr *i18n.Translator, key, display string) string {
	return displayLabel(ctx, tr, "nav.groups."+key, display, key)
}

func displayLabel(ctx context.Context, tr *i18n.Translator, key, display, slug string) string {
	if got, ok := catalogString(ctx, tr, key); ok {
		return got
	}
	if display != "" {
		return fallback(ctx, tr, display)
	}
	return fallback(ctx, tr, titleCase(slug))
}

func catalogString(ctx context.Context, tr *i18n.Translator, key string) (string, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if tr == nil {
		tr = i18n.TranslatorFrom(ctx)
	}
	if tr == nil {
		return "", false
	}
	if val := tr.T(ctx, key); val != "" && val != key {
		return val, true
	}
	return "", false
}

func titleCase(slug string) string {
	if slug == "" {
		return ""
	}
	s := strings.NewReplacer("_", " ", "-", " ").Replace(slug)
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func humanize(s string) string {
	runes := []rune(s)
	var out []rune
	for i, ch := range runes {
		if ch == '_' || ch == '-' {
			out = append(out, ' ')
			continue
		}
		if i > 0 && out[len(out)-1] != ' ' && unicode.IsUpper(ch) && ((i+1 < len(runes) && unicode.IsLower(runes[i+1])) || unicode.IsLower(runes[i-1])) {
			out = append(out, ' ')
		}
		if i == 0 || len(out) == 0 || out[len(out)-1] == ' ' {
			out = append(out, unicode.ToUpper(ch))
		} else {
			out = append(out, unicode.ToLower(ch))
		}
	}
	return string(out)
}

func init() {
	i18n.DefineTable(phraseDsts_i18nui[:], packedPhrases_i18nui)
}

var phraseDsts_i18nui = [...]*i18n.Phrase{
	&PaginationPrevious,
	&PaginationNext,
	&PaginationPage,
	&PaginationOf,
	&PaginationShowing,
	&PaginationResults,
	&PaginationLabel,
	&EmptyStateTitle,
	&EmptyStateDesc,
	&DialogConfirm,
	&DialogCancel,
	&DialogClose,
	&DialogSave,
	&DialogDelete,
	&DialogConfirmTitle,
	&ToastSuccess,
	&ToastError,
	&ToastWarning,
	&ToastInfo,
	&BannerDismiss,
	&ConsentReject,
	&ConsentAccept,
	&ConsentChoose,
	&ConsentSave,
	&ConsentOK,
	&ConsentPolicy,
	&TableSortAsc,
	&TableSortDesc,
	&TableNoSort,
	&TableFilter,
	&TableNoResults,
	&TableLoading,
	&FileUploadDrop,
	&FileUploadBrowse,
	&FileUploadRemove,
	&FormSubmit,
	&FormReset,
	&FormSending,
	&FormSuccess,
	&FormError,
	&FormYes,
	&FormNo,
	&SearchPlaceholder,
	&SearchNoResults,
	&AuthLogin,
	&AuthLogout,
	&AuthSignup,
	&AuthEmail,
	&AuthPassword,
	&AuthRememberMe,
	&AuthOneTimeCode,
	&AuthForgotPassword,
	&RepeaterAdd,
	&RepeaterRemove,
	&PasswordInputShow,
	&PasswordInputHide,
	&LightboxLabel,
	&LightboxPrev,
	&LightboxNext,
	&LightboxDownload,
	&StepWizardBack,
	&StepWizardNext,
	&StepWizardSubmit,
	&TableEmptyDesc,
	&TableSortBy,
	&TableSelectAll,
	&FilterToolbarLabel,
	&FilterApply,
	&FilterReset,
	&ShortcutSheetTitle,
	&TextAreaInvalidJSON,
	&InlineEditSave,
	&InlineEditSaved,
	&SelectionCount,
	&SelectionClear,
	&SelectionCopy,
	&SelectionCopied,
	&SelectionCopyFailed,
	&ColumnShow,
	&ColumnHide,
	&ColumnMoveUp,
	&ColumnMoveDown,
	&FilterAll,
	&FilterAllPlain,
	&FilterSortBy,
	&FilterClearAll,
	&FilterChipRemove,
	&SearchInputPlaceholder,
	&SearchLabel,
	&SearchClear,
	&SearchResultsCount,
	&SearchResultsOne,
	&SearchResultsNone,
	&SearchResultsLabel,
	&SearchResultsMore,
	&SearchResultsAll,
	&CommandPalettePlaceholder,
	&CommandPaletteOpen,
	&CommandPaletteTitle,
	&CommandPaletteNavigate,
	&CommandPaletteSelect,
	&CommandPaletteClose,
	&DiffOld,
	&DiffNew,
	&DiffLabel,
	&FormErrorsSummary,
	&FormHasErrors,
	&FormSave,
	&ValidationSummaryTitle,
	&CarouselPrevious,
	&CarouselNext,
	&CarouselGoTo,
	&CarouselPagination,
	&CounterDecrement,
	&CounterIncrement,
	&CounterLabel,
	&NumberDecrement,
	&NumberIncrement,
	&Loading,
	&SparklineNoData,
	&ChartNoData,
	&ChartNotEnoughData,
	&ChartValue,
	&GaugeNoData,
	&ScatterPoint,
	&ScatterPointBare,
	&HeatmapCell,
	&HeatmapNoData,
	&HeatmapLess,
	&HeatmapMore,
	&WaterfallStep,
	&WaterfallStart,
	&WaterfallTook,
	&WaterfallTimeline,
	&WaterfallEmpty,
	&DurationMicros,
	&DurationMillis,
	&DurationSeconds,
	&SignOut,
	&DropzoneDropFiles,
	&DropzoneDropFile,
	&DropzoneMaxSize,
	&DropzoneMaxSizeSuffix,
	&FileUploadDropSingle,
	&FileMaxSize,
	&SkipToMain,
	&NotificationDismiss,
	&NotificationEmpty,
	&PollingLive,
	&CopyCopy,
	&CopyCopied,
	&CopyFailed,
	&CopyNotCopied,
	&CopyToClipboard,
	&CopyLink,
	&DrawerOpenPage,
	&DrawerOpenPanel,
	&DrawerPrev,
	&DrawerNext,
	&AgoNow,
	&AgoMinutes,
	&AgoHours,
	&AgoDays,
	&ChangeFrom,
	&ChangeTo,
	&ProgressLabel,
	&StepRailLabel,
	&AvatarStatusOnline,
	&AvatarStatusAway,
	&AvatarStatusBusy,
	&AvatarStatusOffline,
	&AvatarGroupLabel,
	&AvatarGroupMore,
	&ContentRowSidebar,
	&ContentRowToolbar,
	&ToolbarMore,
	&ContentRowAside,
	&FilterChipBarLabel,
	&GalleryLabel,
	&ListDetailBack,
	&SidebarOpenDrawer,
	&SidebarCloseDrawer,
	&SidebarDrawerLabel,
	&NetworkRetryTitle,
	&NetworkRetryText,
	&NetworkRetryNowText,
	&TagRemove,
	&StepWizardStep,
	&StepWizardStepOf,
	&Section,
	&ThemeToggle,
	&ThemeLight,
	&ThemeDark,
	&ThemeAuto,
	&ThemeColorScheme,
	&LanguageMenu,
	&ThemePicker,
	&ThemeDefault,
	&NavPrimary,
	&NavMobilePrimary,
	&NavToggle,
	&NavMoreArticles,
	&RepeaterRemoveItem,
	&DismissTitled,
	&TagRemoveLabelled,
	&ActionFailed,
	&ColorPick,
	&PasswordRevealShow,
	&PasswordRevealHide,
	&ToneInfo,
	&ToneSuccess,
	&ToneWarning,
	&ToneDanger,
	&FileSelected,
	&FilesSelected,
	&FileWrongType,
	&FileTooBig,
	&FileTooMany,
	&FileTotalTooBig,
	&FileRemoveOne,
	&FileUploading,
	&FileUploadDone,
	&FileUploadPaused,
	&FileUploadCanceled,
	&FileUploadFailed,
	&FilePause,
	&FileResume,
	&FileRetry,
	&FileStartUpload,
	&FileChange,
	&ValidationProblem,
	&TableSortedBy,
	&TableDirAscending,
	&TableDirDescending,
	&HuiBackToTop,
	&HuiCopyStatus,
	&HuiNumberDecrement,
	&HuiNumberIncrement,
	&HuiRangeLow,
	&HuiRangeHigh,
	&HuiRangeValue,
	&HuiRatingChoice,
	&HuiTagInputAdd,
	&HuiTagInputAdded,
	&HuiTagInputRemoved,
	&HuiRepeaterRemove,
	&HuiNotificationCount,
	&HuiStepOf,
	&HuiStepName,
	&HuiTableOfContentsLabel,
	&HuiCarouselSlide,
	&HuiCarouselGoToSlide,
	&HuiCarouselRole,
	&HuiCarouselSlideRole,
	&HuiCarouselPause,
	&HuiPaneSecondary,
	&HuiPaneTertiary,
	&HuiResizableHandle,
	&HuiResizableHeightHandle,
	&HuiResizableFull,
	&HuiFullscreenOpen,
	&HuiFullscreenClose,
	&HuiOverlayClose,
	&HuiOverlayDialog,
	&HuiJSONObject,
	&HuiJSONArray,
	&HuiJSONNull,
	&HuiJSONTrue,
	&HuiJSONFalse,
	&HuiJSONEmptyObj,
	&HuiJSONEmptyArr,
	&HuiJSONTruncated,
	&HuiComboboxLoading,
	&HuiComboboxNoResults,
	&HuiComboboxResultCount,
	&HuiComboboxResultsLabel,
	&HuiSidebarCollapse,
	&HuiSidebarExpand,
	&HuiSidebarCollapseText,
	&HuiBreadcrumbsLabel,
	&HuiSortableItemRole,
	&HuiSortableDragLabel,
	&HuiSortableGrabbed,
	&HuiSortablePosition,
	&HuiSortableMoved,
	&HuiSortableSaved,
	&HuiSortableReverted,
	&HuiSortableCancelled,
	&HuiSortableConflictReverted,
	&HuiSortableConflictRefreshed,
	&HuiMultiSelectPlaceholder,
	&HuiOneTimeCodeDigit,
	&HuiDatePickerPrevMonth,
	&HuiDatePickerNextMonth,
	&HuiDatePickerPrevYear,
	&HuiDatePickerNextYear,
	&HuiDatePickerStart,
	&HuiDatePickerEnd,
	&HuiDatePickerChosen,
	&HuiDatePickerChooseEnd,
	&HuiDatePickerRange,
	&HuiDatePickerFailed,
	&CodeBlockSource,
	&CodeBlockLangSource,
	&CodeBlockLines,
	&CodeBlockLinesOne,
	&CodeBlockCopy,
	&CodeBlockCopied,
	&CodeBlockNotCopied,
	&CodeBlockCopyOf,
	&PricingRecommended,
	&PricingChoose,
	&ShortcutLabel,
	&KeyCtrl,
	&KeyMod,
	&KeyShift,
	&KeyAlt,
	&KeyEnter,
	&KeyEsc,
	&KeyTab,
	&KeySpace,
	&KeyUp,
	&KeyDown,
	&KeyLeft,
	&KeyRight,
}

const packedPhrases_i18nui = "\x1fui.pagination.previous\x00Previous\x1fui.pagination.next\x00Next\x1fui.pagination.page\x00Page\x1fui.pagination.of\x00of\x1fui.pagination.showing\x00Showing\x1fui.pagination.results\x00results\x1fui.pagination.label\x00Pagination\x1fui.empty.title\x00Nothing here yet\x1fui.empty.description\x00No items to display.\x1fui.dialog.confirm\x00Confirm\x1fui.dialog.cancel\x00Cancel\x1fui.dialog.close\x00Close\x1fui.dialog.save\x00Save\x1fui.dialog.delete\x00Delete\x1fui.dialog.confirmTitle\x00Are you sure?\x1fui.toast.success\x00Success\x1fui.toast.error\x00Error\x1fui.toast.warning\x00Warning\x1fui.toast.info\x00Info\x1fui.banner.dismiss\x00Dismiss\x1fui.consent.reject\x00Reject all\x1fui.consent.accept\x00Accept all\x1fui.consent.choose\x00Choose cookies\x1fui.consent.save\x00Save choices\x1fui.consent.ok\x00OK\x1fui.consent.policy\x00Cookie policy\x1fui.table.sortAscending\x00Sort ascending\x1fui.table.sortDescending\x00Sort descending\x1fui.table.noSort\x00Remove sort\x1fui.table.filter\x00Filter\x1fui.table.noResults\x00No results\x1fui.table.loading\x00Loading…\x1fui.fileUpload.dropzone\x00Choose files, or drop them here\x1fui.fileUpload.browse\x00Browse\x1fui.fileUpload.remove\x00Remove\x1fui.form.submit\x00Submit\x1fui.form.reset\x00Reset\x1fui.form.sending\x00Sending…\x1fui.form.success\x00Saved successfully\x1fui.form.error\x00An error occurred\x1fui.form.yes\x00Yes\x1fui.form.no\x00No\x1fui.search.placeholder\x00Search…\x1fui.search.noResults\x00No results\x1fui.auth.login\x00Log in\x1fui.auth.logout\x00Log out\x1fui.auth.signup\x00Sign up\x1fui.auth.email\x00Email\x1fui.auth.password\x00Password\x1fui.auth.rememberMe\x00Remember me\x1fui.auth.oneTimeCode\x00Authentication code\x1fui.auth.forgotPassword\x00Forgot your password?\x1fui.repeater.add\x00Add item\x1fui.repeater.remove\x00Remove\x1fui.passwordInput.show\x00Show password\x1fui.passwordInput.hide\x00Hide password\x1fui.lightbox.label\x00Image viewer\x1fui.lightbox.previous\x00Previous image\x1fui.lightbox.next\x00Next image\x1fui.lightbox.download\x00Download image\x1fui.stepWizard.back\x00Back\x1fui.stepWizard.next\x00Continue\x1fui.stepWizard.submit\x00Submit\x1fui.table.emptyDescription\x00Adjust your filters or add new entries.\x1fui.table.sortBy\x00Sort by {{column}}\x1fui.table.selectAll\x00Select all rows\x1fui.filterToolbar.label\x00Filters\x1fui.filterToolbar.apply\x00Apply\x1fui.filterToolbar.reset\x00Reset\x1fui.shortcutSheet.title\x00Keyboard shortcuts\x1fui.textArea.invalidJSON\x00Enter valid JSON\x1fui.inlineEdit.save\x00Save\x1fui.inlineEdit.saved\x00Saved\x1fui.selection.count\x00{{n}} selected\x1fui.selection.clear\x00Clear selection\x1fui.selection.copy\x00Copy CSV\x1fui.selection.copied\x00Copied {{n}} rows as CSV\x1fui.selection.copyFailed\x00The rows could not be copied.\x1fui.columnPicker.show\x00Show {{column}}\x1fui.columnPicker.hide\x00Hide {{column}}\x1fui.columnPicker.moveUp\x00Move {{column}} earlier\x1fui.columnPicker.moveDown\x00Move {{column}} later\x1fui.filterToolbar.all\x00All {{label}}\x1fui.filterToolbar.allPlain\x00All\x1fui.filterToolbar.sortBy\x00Sort by\x1fui.filterChipBar.clearAll\x00Clear all\x1fui.filterChipBar.removeFilter\x00Remove filter {{label}}\x1fui.search.inputPlaceholder\x00Search...\x1fui.search.label\x00Search\x1fui.search.clear\x00Clear search\x1fui.searchResults.count\x00{{n}} results for “{{q}}”\x1fui.searchResults.one\x001 result for “{{q}}”\x1fui.searchResults.none\x00No pages match “{{q}}”\x1fui.searchResults.label\x00Search results\x1fui.searchResults.more\x00More results\x1fui.searchResults.all\x00See all results for “{{q}}”\x1fui.commandPalette.placeholder\x00Type a command or search…\x1fui.commandPalette.open\x00Open command palette\x1fui.commandPalette.title\x00Command palette\x1fui.commandPalette.navigate\x00Navigate\x1fui.commandPalette.select\x00Select\x1fui.commandPalette.close\x00Close\x1fui.diff.old\x00Old\x1fui.diff.new\x00New\x1fui.diff.label\x00Code changes\x1fui.form.errorsSummary\x00Please fix the highlighted fields and try again.\x1fui.form.hasErrors\x00Form has errors\x1fui.form.save\x00Save\x1fui.validationSummary.title\x00Please fix the following errors:\x1fui.carousel.previous\x00Previous slide\x1fui.carousel.next\x00Next slide\x1fui.carousel.goTo\x00Go to slide {{slide}}\x1fui.carousel.pagination\x00Slide pagination\x1fui.counter.decrement\x00Decrement\x1fui.counter.increment\x00Increment\x1fui.counter.label\x00Counter\x1fui.number.decrement\x00Decrement {{label}}\x1fui.number.increment\x00Increment {{label}}\x1fui.loading\x00Loading…\x1fui.sparkline.noData\x00No trend data\x1fui.chart.noData\x00No data yet\x1fui.chart.notEnoughData\x00Not enough data yet\x1fui.chart.value\x00{{label}}: {{value}}\x1fui.gauge.noData\x00{{label}}: no data yet\x1fui.scatter.point\x00{{series}}: {{label}} ({{x}}, {{y}})\x1fui.scatter.pointBare\x00{{series}}: ({{x}}, {{y}})\x1fui.heatmap.cell\x00{{row}}, {{col}}: {{value}}\x1fui.heatmap.noData\x00no data\x1fui.heatmap.less\x00Less\x1fui.heatmap.more\x00More\x1fui.waterfall.step\x00Step\x1fui.waterfall.start\x00Starts at\x1fui.waterfall.took\x00Took\x1fui.waterfall.timeline\x00Timeline\x1fui.waterfall.empty\x00No steps recorded\x1fui.duration.micros\x00{{n}} µs\x1fui.duration.millis\x00{{n}} ms\x1fui.duration.seconds\x00{{n}} s\x1fui.auth.signOut\x00Sign out\x1fui.dropzone.promptMultiple\x00Choose files, or drop them here\x1fui.dropzone.promptSingle\x00Choose a file, or drop it here\x1fui.dropzone.maxSize\x00Max {{n}} MB.\x1fui.dropzone.maxSizeSuffix\x00 (max {{n}} MB)\x1fui.fileUpload.dropzoneSingle\x00Choose a file, or drop it here\x1fui.fileUpload.maxSize\x00Max {{n}} MB\x1fui.skipLink.toMain\x00Skip to main content\x1fui.notification.dismiss\x00Dismiss notification\x1fui.notification.empty\x00No new notifications\x1fui.polling.live\x00Live\x1fui.copy.copy\x00Copy\x1fui.copy.copied\x00Copied\x1fui.copy.failed\x00Could not copy to the clipboard\x1fui.copy.notCopied\x00Not copied\x1fui.copy.toClipboard\x00Copy to clipboard\x1fui.copy.link\x00Copy link\x1fui.drawer.open_page\x00Open as page\x1fui.drawer.open_panel\x00Open in panel\x1fui.drawer.prev\x00Previous record\x1fui.drawer.next\x00Next record\x1fui.ago.now\x00just now\x1fui.ago.minutes\x00{{n}}m ago\x1fui.ago.hours\x00{{n}}h ago\x1fui.ago.days\x00{{n}}d ago\x1fui.change.from\x00from\x1fui.change.to\x00to\x1fui.progress.label\x00Progress\x1fui.stepRail.label\x00Page steps\x1fui.avatar.statusOnline\x00Online\x1fui.avatar.statusAway\x00Away\x1fui.avatar.statusBusy\x00Busy\x1fui.avatar.statusOffline\x00Offline\x1fui.avatarGroup.label\x00Avatars\x1fui.avatarGroup.more\x00{{count}} more\x1fui.contentRow.sidebar\x00Sidebar\x1fui.contentRow.toolbar\x00Toolbar\x1fui.toolbar.more\x00More actions\x1fui.contentRow.aside\x00Context\x1fui.filterChipBar.label\x00Active filters\x1fui.gallery.label\x00Image gallery\x1fui.listDetail.back\x00Back\x1fui.sidebar.openDrawer\x00Open navigation\x1fui.sidebar.closeDrawer\x00Close navigation\x1fui.sidebar.drawer\x00Navigation\x1fui.networkRetry.title\x00Connection lost\x1fui.networkRetry.text\x00We're having trouble reaching the server. Your changes are paused until the connection comes back.\x1fui.networkRetry.retry\x00Retry now\x1fui.tag.remove\x00Remove {{label}}\x1fui.stepWizard.step\x00Step {{step}}: {{heading}}\x1fui.stepWizard.stepOf\x00Step {{step}} of {{total}}\x1fui.section.label\x00Section\x1fui.themeToggle.toggle\x00Toggle color scheme\x1fui.themeToggle.light\x00Light\x1fui.themeToggle.dark\x00Dark\x1fui.themeToggle.auto\x00Auto\x1fui.themeToggle.colorScheme\x00Color scheme\x1fui.languageMenu.label\x00Language\x1fui.themePicker.label\x00Theme\x1fui.themePicker.default\x00Default\x1fui.nav.primary\x00Primary\x1fui.nav.mobilePrimary\x00Mobile primary\x1fui.nav.toggle\x00Toggle navigation\x1fui.nav.moreArticles\x00More articles\x1fui.repeater.removeItem\x00Remove item {{index}}\x1fui.dismiss.titled\x00Dismiss: {{title}}\x1fui.tag.removeLabelled\x00Remove {{label}}\x1fui.action.failed\x00Could not save. Try again.\x1fui.color.pick\x00Pick {{name}}\x1fui.passwordInput.revealShow\x00Show\x1fui.passwordInput.revealHide\x00Hide\x1fui.tone.info\x00Information\x1fui.tone.success\x00Success\x1fui.tone.warning\x00Warning\x1fui.tone.danger\x00Error\x1fui.fileUpload.fileSelected\x00{{name}} selected.\x1fui.fileUpload.filesSelected\x00{{n}} files selected: {{names}}.\x1fui.fileUpload.wrongType\x00{{name}} is not an accepted file type. Choose {{accept}}.\x1fui.fileUpload.tooBig\x00{{name}} is {{size}} MB, which is too large. Choose a smaller file.\x1fui.fileUpload.tooMany\x00Choose at most {{max}} files.\x1fui.fileUpload.totalTooBig\x00Selected files total {{size}} MB, over the {{max}} MB limit.\x1fui.fileUpload.removeOne\x00Remove {{name}}\x1fui.fileUpload.uploading\x00Uploading {{percent}}%\x1fui.fileUpload.done\x00Upload complete.\x1fui.fileUpload.paused\x00Upload paused at {{percent}}%.\x1fui.fileUpload.canceled\x00Upload canceled.\x1fui.fileUpload.failed\x00Upload failed.\x1fui.fileUpload.pause\x00Pause\x1fui.fileUpload.resume\x00Resume\x1fui.fileUpload.retry\x00Retry\x1fui.fileUpload.start\x00Upload\x1fui.fileUpload.change\x00Change\x1fui.validationSummary.problem\x00There is a problem\x1fui.table.sortedBy\x00Sorted by {{column}}, {{direction}}\x1fui.table.dirAscending\x00ascending\x1fui.table.dirDescending\x00descending\x1fui.backToTop.label\x00Back to top\x1fui.copy.status\x00Copied {{name}}\x1fui.number.decrementLabelled\x00Decrement {{label}}\x1fui.number.incrementLabelled\x00Increment {{label}}\x1fui.range.low\x00Minimum {{label}}\x1fui.range.high\x00Maximum {{label}}\x1fui.range.value\x00{{low}} to {{high}}\x1fui.rating.choice\x00{{n}} out of {{max}}\x1fui.tagInput.add\x00Add {{label}}\x1fui.tagInput.added\x00{{name}} added\x1fui.tagInput.removed\x00{{name}} removed\x1fui.repeater.removeItemIndex\x00Remove item {{n}}\x1fui.notification.countUnread\x00{{n}} unread notifications\x1fui.stepWizard.stepOfFormat\x00Step {{step}} of {{total}}\x1fui.stepWizard.stepNameFormat\x00Step {{step}}: {{heading}}\x1fui.toc.label\x00On this page\x1fui.carousel.slide\x00Slide {{n}} of {{total}}\x1fui.carousel.goToSlide\x00Go to slide {{n}}\x1fui.carousel.role\x00carousel\x1fui.carousel.slideRole\x00slide\x1fui.carousel.pause\x00Pause slides\x1fui.paneHost.secondary\x00Secondary\x1fui.paneHost.tertiary\x00Tertiary\x1fui.resizable.handle\x00Resize width\x1fui.resizable.heightHandle\x00Resize height\x1fui.resizable.full\x00Full\x1fui.fullscreen.open\x00Open fullscreen\x1fui.fullscreen.close\x00Exit fullscreen\x1fui.overlay.close\x00Close\x1fui.overlay.dialog\x00Dialog\x1fui.json.object\x00Object\x1fui.json.array\x00Array\x1fui.json.null\x00null\x1fui.json.true\x00true\x1fui.json.false\x00false\x1fui.json.emptyObj\x00{}\x1fui.json.emptyArr\x00[]\x1fui.json.truncated\x00…\x1fui.combobox.loading\x00Loading…\x1fui.combobox.noResults\x00No matches\x1fui.combobox.resultCount\x00{{n}} results\x1fui.combobox.resultsLabel\x00results\x1fui.sidebar.collapse\x00Collapse navigation\x1fui.sidebar.expand\x00Expand navigation\x1fui.sidebar.collapseText\x00Collapse\x1fui.breadcrumbs.label\x00Breadcrumb\x1fui.sortable.itemRole\x00sortable item\x1fui.sortable.dragLabel\x00Drag {{label}}\x1fui.sortable.grabbed\x00Grabbed {{label}}. Arrow keys to move, Space to drop.\x1fui.sortable.position\x00Position {{position}} in {{list}}.\x1fui.sortable.moved\x00Moved to {{list}}, position {{position}}.\x1fui.sortable.saved\x00Order saved.\x1fui.sortable.reverted\x00Save failed. Reverted.\x1fui.sortable.cancelled\x00Cancelled.\x1fui.sortable.conflictReverted\x00Conflict. Reverted.\x1fui.sortable.conflictRefreshed\x00Conflict. List refreshed from server.\x1fui.multiselect.placeholder\x00Choose…\x1fui.oneTimeCode.digit\x00Digit {{n}} of {{total}}\x1fui.datepicker.prevMonth\x00Previous month\x1fui.datepicker.nextMonth\x00Next month\x1fui.datepicker.prevYear\x00Previous year\x1fui.datepicker.nextYear\x00Next year\x1fui.datepicker.start\x00Start date\x1fui.datepicker.end\x00End date\x1fui.datepicker.chosen\x00{{date}} selected.\x1fui.datepicker.chooseEnd\x00{{date}} selected. Choose the end date.\x1fui.datepicker.range\x00{{start}} to {{end}} selected.\x1fui.datepicker.monthFailed\x00The month could not be loaded.\x1fui.codeBlock.source\x00source code\x1fui.codeBlock.langSource\x00{{language}} source\x1fui.codeBlock.lines\x00{{n}} lines\x1fui.codeBlock.linesOne\x001 line\x1fui.codeBlock.copy\x00copy\x1fui.codeBlock.copied\x00copied\x1fui.codeBlock.notCopied\x00not copied\x1fui.codeBlock.copyOf\x00copy {{what}}\x1fui.pricing.recommended\x00Recommended\x1fui.pricing.choose\x00Choose {{plan}}\x1fui.shortcut.label\x00Shortcut: {{keys}}\x1fui.key.ctrl\x00Ctrl\x1fui.key.mod\x00Mod\x1fui.key.shift\x00Shift\x1fui.key.alt\x00Alt\x1fui.key.enter\x00Enter\x1fui.key.esc\x00Esc\x1fui.key.tab\x00Tab\x1fui.key.space\x00Space\x1fui.key.up\x00Up\x1fui.key.down\x00Down\x1fui.key.left\x00Left\x1fui.key.right\x00Right\x1f"
