package app

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	pageNotFoundDocTitle i18n.Phrase
	pageNotFoundTitle    i18n.Phrase
	pageNotFoundBody     i18n.Phrase
	pageErrorDocTitle    i18n.Phrase
	skipToMain           i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&pageNotFoundDocTitle,
	&pageNotFoundTitle,
	&pageNotFoundBody,
	&pageErrorDocTitle,
	&skipToMain,
}

const packedPhrases_phrases = "\x1fapp.not_found_doc_title\x00Page not found\x1fapp.not_found_title\x00404: Page not found\x1fapp.not_found_body\x00This page does not exist.\x1fapp.error_doc_title\x00Something went wrong\x1fapp.skip_to_main\x00Skip to main content\x1f"
