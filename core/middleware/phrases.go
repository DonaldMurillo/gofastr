package middleware

import "github.com/DonaldMurillo/gofastr/core/i18n"

// The refusals this package writes, under their catalog keys.
var (
	reasonRateLimited       i18n.Phrase
	reasonCSRFBadSignature  i18n.Phrase
	reasonCSRFFormTooLarge  i18n.Phrase
	reasonCSRFMissingCookie i18n.Phrase
	reasonCSRFTokenMismatch i18n.Phrase
	reasonIdemInFlight      i18n.Phrase
	reasonIdemKeyMissing    i18n.Phrase
	reasonIdemKeyReused     i18n.Phrase
	reasonIdemKeyTooLong    i18n.Phrase
	reasonIdemKeyInvalid    i18n.Phrase
	reasonIdemStoreDown     i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&reasonRateLimited,
	&reasonCSRFBadSignature,
	&reasonCSRFFormTooLarge,
	&reasonCSRFMissingCookie,
	&reasonCSRFTokenMismatch,
	&reasonIdemInFlight,
	&reasonIdemKeyMissing,
	&reasonIdemKeyReused,
	&reasonIdemKeyTooLong,
	&reasonIdemKeyInvalid,
	&reasonIdemStoreDown,
}

const packedPhrases_phrases = "\x1ferror.rate_limited\x00rate limit exceeded\x1fcsrf.bad_signature\x00csrf: invalid token signature\x1fcsrf.form_too_large\x00csrf: form body too large\x1fcsrf.missing_cookie\x00csrf: missing cookie\x1fcsrf.token_mismatch\x00csrf: token mismatch\x1fidempotency.in_flight\x00concurrent request for this Idempotency-Key\x1fidempotency.key_missing\x00missing Idempotency-Key header\x1fidempotency.key_reused\x00Idempotency-Key reused with different request\x1fidempotency.key_too_long\x00Idempotency-Key too long\x1fidempotency.key_invalid\x00Idempotency-Key must be printable ASCII\x1fidempotency.store_unavailable\x00idempotency store unavailable\x1f"
