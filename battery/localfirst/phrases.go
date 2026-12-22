package localfirst

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	reasonScopedToken  = i18n.Define("localfirst.scoped_token", "a token with scopes cannot sync; sign in with a browser session")
	reasonTooManyRows  = i18n.Define("localfirst.too_many_rows", "you can read more than {{max}} rows of {{entity}}, which is more than a browser copy holds")
	reasonTooManyBytes = i18n.Define("localfirst.too_many_bytes", "the rows of {{entity}} that you can read take more than {{max}} MB, which is more than a browser copy holds")
	reasonTooDeep      = i18n.Define("localfirst.too_deep", "a row of {{entity}} holds too many lists or objects inside each other to be sent")
	reasonUnread       = i18n.Define("localfirst.unread", "the server failed to read {{entity}}")
	reasonNotSynced    = i18n.Define("localfirst.not_synced", "This kind of record is not synced.")
	reasonTooLarge     = i18n.Define("localfirst.too_large", "This change is too large to send.")
	reasonGone         = i18n.Define("localfirst.gone", "The record was deleted, or you can no longer see it.")
	reasonOtherVersion = i18n.Define("localfirst.other_version", "This change was made with another version of the app. Reload the page, then try again.")
	reasonUnknownField = i18n.Define("localfirst.unknown_field", "The server does not take this field.")
	reasonTaken        = i18n.Define("localfirst.taken", "Another record holds the same value.")
	reasonNewBuild     = i18n.Define("localfirst.new_build", "This change does not fit the new version of the app.")
	reasonFailed       = i18n.Define("localfirst.failed", "The server failed while saving this change. Each sync tries it again.")
	reasonForbidden    = i18n.Define("localfirst.forbidden", "You are not allowed to make this change.")

	phraseSaved       = i18n.Define("localfirst.status.saved", "All changes saved")
	phraseSaving      = i18n.Define("localfirst.status.saving", "Unsent changes: {{count}}")
	phraseOffline     = i18n.Define("localfirst.status.offline", "Offline")
	phraseOfflineWith = i18n.Define("localfirst.status.offline_with", "Offline. Unsent changes: {{count}}")
	phraseRefused     = i18n.Define("localfirst.status.refused", "Changes the server refused: {{count}}")
	phraseSignIn      = i18n.Define("localfirst.status.sign_in", "Sign in to sync")
	phraseTrouble     = i18n.Define("localfirst.status.trouble", "Not synced. Trying again soon.")

	phraseOfflineTitle = i18n.Define("localfirst.offline.title", "You are offline")
	phraseOfflineBody  = i18n.Define("localfirst.offline.body", "This page needs a connection. Connect and reload it.")
	phraseOfflineHome  = i18n.Define("localfirst.offline.home", "Go to the start page")

	phraseSignedOutTitle = i18n.Define("localfirst.signed_out.title", "You are signed out")
	phraseSignedOutBody  = i18n.Define("localfirst.signed_out.body", "Your records are deleted from this browser. Connect and reload this page to end the session on the server too.")

	phraseUnsureTitle = i18n.Define("localfirst.unsure.title", "Who is signed in is not known")
	phraseUnsureBody  = i18n.Define("localfirst.unsure.body", "Someone may have signed in or out in this browser, and the server has not answered since. Connect and reload this page.")

	phraseUnsentTitle = i18n.Define("localfirst.unsent.title", "Some changes are only in this browser")
	phraseUnsentBody  = i18n.Define("localfirst.unsent.body", "Unsent changes: {{count}}. Signing out deletes them. To keep them, go back and wait until they are saved.")
	phraseUnsentLine  = i18n.Define("localfirst.unsent.line", "Some changes are only in this browser. Signing out would delete them.")
	phraseUnsentGo    = i18n.Define("localfirst.unsent.go", "Sign out and delete them")
	phraseUnsentStay  = i18n.Define("localfirst.unsent.stay", "Stay signed in")

	phraseBlockedTitle  = i18n.Define("localfirst.blocked.title", "This browser holds unsent changes")
	phraseBlockedOther  = i18n.Define("localfirst.blocked.other", "They belong to {{owner}}, and you are signed in as {{user}}. Unsent changes: {{count}}.")
	phraseBlockedNobody = i18n.Define("localfirst.blocked.nobody", "They belong to {{owner}}, who is signed out. Unsent changes: {{count}}.")
	phraseBlockedTenant = i18n.Define("localfirst.blocked.tenant", "You made them in another organization of this account. Switch back to it to save them. Unsent changes: {{count}}.")
	phraseBlockedLine   = i18n.Define("localfirst.blocked.line", "This browser holds unsent changes of another account or organization.")
	phraseBlockedSignIn = i18n.Define("localfirst.blocked.sign_in", "Sign in as {{owner}}")
	phraseBlockedForget = i18n.Define("localfirst.blocked.forget", "Delete the changes")

	phraseChangesTitle  = i18n.Define("localfirst.changes.title", "Refused changes")
	phraseChangesBody   = i18n.Define("localfirst.changes.body", "The server did not accept these. They are kept in this browser until you decide.")
	phraseChangesNone   = i18n.Define("localfirst.changes.none", "No refused changes")
	phraseChangesUnread = i18n.Define("localfirst.changes.unread", "The list could not be read. Reload the page to try again.")
	phraseRetry         = i18n.Define("localfirst.changes.retry", "Try again")
	phraseUndo          = i18n.Define("localfirst.changes.undo", "Undo my change")
	phraseDismiss       = i18n.Define("localfirst.changes.dismiss", "Dismiss")
	phraseDeleted       = i18n.Define("localfirst.changes.deleted", "You deleted this record.")
)
