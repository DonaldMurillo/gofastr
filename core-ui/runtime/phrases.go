package runtime

import (
	"sync"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

var (
	sayNotifications    i18n.Phrase
	sayDismissNotice    i18n.Phrase
	sayLoadFailedStatus i18n.Phrase
	sayLoadFailed       i18n.Phrase
	sayNeedsServer      i18n.Phrase
	sayPanelFailed      i18n.Phrase
	sayPanelLimit       i18n.Phrase
	sayPanelLimitHint   i18n.Phrase
	sayPartFailed       i18n.Phrase
)

// What the answer to a request says, or that there was none.
var (
	saySubmitFailed      i18n.Phrase
	sayRequestFailed     i18n.Phrase
	sayRequestFailedCode i18n.Phrase
	saySubmitOffline     i18n.Phrase
	saySubmitLost        i18n.Phrase
	sayNetworkError      i18n.Phrase
	sayAddressFailed     i18n.Phrase
	sayDone              i18n.Phrase
)

// What an embed says in the panel it is in.
var (
	sayEmbedFailed  i18n.Phrase
	sayEmbedNoLinks i18n.Phrase
	sayEmbedNoForms i18n.Phrase
)

// Numbers with their unit.
var (
	sayCharCount i18n.Phrase
	sayElapsedMS i18n.Phrase
	sayElapsedS  i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var builtinStringsOnce sync.Once

func ensureBuiltinStrings() {
	builtinStringsOnce.Do(func() {
		registerStringsDirect(sayNotifications, sayDismissNotice, sayLoadFailedStatus, sayLoadFailed,
			sayNeedsServer, sayPanelFailed, sayPanelLimit, sayPanelLimitHint, sayPartFailed, saySubmitFailed,
			sayRequestFailed, sayRequestFailedCode, saySubmitOffline, saySubmitLost, sayNetworkError, sayAddressFailed, sayDone, sayEmbedFailed,
			sayEmbedNoLinks, sayEmbedNoForms, sayCharCount, sayElapsedMS, sayElapsedS)
	})
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&sayNotifications,
	&sayDismissNotice,
	&sayLoadFailedStatus,
	&sayLoadFailed,
	&sayNeedsServer,
	&sayPanelFailed,
	&sayPanelLimit,
	&sayPanelLimitHint,
	&sayPartFailed,
	&saySubmitFailed,
	&sayRequestFailed,
	&sayRequestFailedCode,
	&saySubmitOffline,
	&saySubmitLost,
	&sayNetworkError,
	&sayAddressFailed,
	&sayDone,
	&sayEmbedFailed,
	&sayEmbedNoLinks,
	&sayEmbedNoForms,
	&sayCharCount,
	&sayElapsedMS,
	&sayElapsedS,
}

const packedPhrases_phrases = "\x1fruntime.notifications\x00Notifications\x1fruntime.dismiss_notification\x00Dismiss notification\x1fruntime.load_failed_status\x00Could not load this page ({{status}})\x1fruntime.load_failed\x00Could not load this page: check your connection\x1fruntime.needs_server\x00Needs the Go server.\x1fruntime.panel_failed\x00Could not open that panel.\x1fruntime.panel_limit\x00{{n}} panels is the limit\x1fruntime.panel_limit_hint\x00Open this one as a page, or close a panel first.\x1fruntime.part_failed\x00This section could not load.\x1fruntime.submit_failed\x00Could not complete that submission.\x1fruntime.request_failed\x00Request failed\x1fruntime.request_failed_status\x00Request failed ({{status}})\x1fruntime.submit_offline\x00You are offline, so nothing was sent.\x1fruntime.submit_lost\x00No answer came back. Check whether it went through before sending it again.\x1fruntime.network_error\x00Network error: please try again\x1fruntime.address_failed\x00Could not change the address: a reload shows an earlier state.\x1fruntime.done\x00Done\x1fruntime.embed_failed\x00This panel could not load. Error: {{code}}.\x1fruntime.embed_no_links\x00This panel cannot open links.\x1fruntime.embed_no_forms\x00This panel cannot submit this form.\x1fruntime.charcount\x00{{n}} chars\x1fruntime.elapsed_ms\x00{{n}}ms\x1fruntime.elapsed_s\x00{{n}}s\x1f"
