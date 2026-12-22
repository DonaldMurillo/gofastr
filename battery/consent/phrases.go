package consent

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonBadChoice = i18n.Define("consent.bad_choice", "not a choice this banner offers")

	phraseConsentTitle = i18n.Define("consent.title", "This site uses cookies")
	phraseConsentBody  = i18n.Define("consent.body", "Some cookies are needed for the site to work. The others stay off unless you allow them.")
	phraseNoticeTitle  = i18n.Define("consent.notice_title", "Cookies")
	phraseNoticeBody   = i18n.Define("consent.notice_body", "This site sets only the cookies it needs to work.")
	phraseNecessary    = i18n.Define("consent.necessary", "Strictly necessary")
	phraseSettings     = i18n.Define("consent.settings", "Cookie settings")
	phraseScreenTitle  = i18n.Define("consent.screen_title", "Cookies")
	phraseChoices      = i18n.Define("consent.choices", "Your cookie choices")
	phraseChoicesBody  = i18n.Define("consent.choices_body", "Change your choice at any time. If you turn a category off, it stops on the next page you load.")
	phraseSavedNote    = i18n.Define("consent.saved_note", "Your choice is saved.")
	phraseStaleNote    = i18n.Define("consent.stale_note", "Nothing was saved, because this page was out of date. Check the boxes below and save again.")
	phraseNotKeptNote  = i18n.Define("consent.not_kept_note", "Your choice was not saved. Your browser may be blocking cookies from this site.")
)
