package auth

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	confirmTitle       i18n.Phrase
	confirmAs          i18n.Phrase
	confirmThisAccount i18n.Phrase
	confirmWarning     i18n.Phrase
	confirmSubmit      i18n.Phrase
)

var (
	oauthHopTitle    i18n.Phrase
	oauthSignInTitle i18n.Phrase
	verifyHopTitle   i18n.Phrase
	sessionHopTitle  i18n.Phrase
	oauthHopContinue i18n.Phrase
)

var (
	resetNoticeDone     i18n.Phrase
	resetNoticeUnlinked i18n.Phrase
	resetNoticeWarning  i18n.Phrase
)

var (
	reasonSessionRequired                i18n.Phrase
	reasonLoginRequired                  i18n.Phrase
	reasonBadAuthorization               i18n.Phrase
	reasonInvalidToken                   i18n.Phrase
	reasonEmbedRoleGated                 i18n.Phrase
	reasonBearerDisabled                 i18n.Phrase
	reason2faConflict                    i18n.Phrase
	reason2faEnabled                     i18n.Phrase
	reason2faGone                        i18n.Phrase
	reason2faLookupFailed                i18n.Phrase
	reason2faNotEnabled                  i18n.Phrase
	reason2faNotEnrolled                 i18n.Phrase
	reason2faReenroll                    i18n.Phrase
	reason2faRequired                    i18n.Phrase
	reason2faRevokeFailed                i18n.Phrase
	reasonAccountClaimFailed             i18n.Phrase
	reasonAccountNotLinked               i18n.Phrase
	reasonBackupCodeCheckFailed          i18n.Phrase
	reasonChallengeCreateFailed          i18n.Phrase
	reasonCodeExchangeFailed             i18n.Phrase
	reasonCodeRequired                   i18n.Phrase
	reasonCouldNotCompleteTheStepUp      i18n.Phrase
	reasonCouldNotCreateToken            i18n.Phrase
	reasonCouldNotCreateUser             i18n.Phrase
	reasonCouldNotEndTheSignIn           i18n.Phrase
	reasonCouldNotRead2faState           i18n.Phrase
	reasonCredentialsRequired            i18n.Phrase
	reasonEmailDeliveryNotConfigured     i18n.Phrase
	reasonEmailIsRequired                i18n.Phrase
	reasonEmailSendFailed                i18n.Phrase
	reasonEmailTaken                     i18n.Phrase
	reasonFailedToCreateToken            i18n.Phrase
	reasonNotInvited                     i18n.Phrase
	reasonFailedToCreateUser             i18n.Phrase
	reasonFailedToDisable2fa             i18n.Phrase
	reasonFailedToFetchUserInfo          i18n.Phrase
	reasonFailedToGenerateBackupCodes    i18n.Phrase
	reasonFailedToMarkEmailVerified      i18n.Phrase
	reasonFailedToRecordVerification     i18n.Phrase
	reasonFailedToSave2faState           i18n.Phrase
	reasonFailedToSaveBackupCodes        i18n.Phrase
	reasonFailedToSendEmail              i18n.Phrase
	reasonHashFailed                     i18n.Phrase
	reasonInsufficientTokenScope         i18n.Phrase
	reasonInvalidCode                    i18n.Phrase
	reasonInvalidEmail                   i18n.Phrase
	reasonInvalidOrExpiredState          i18n.Phrase
	reasonInvalidSession                 i18n.Phrase
	reasonLastLoginMethod                i18n.Phrase
	reasonLinkFailed                     i18n.Phrase
	reasonLinkLookupFailed               i18n.Phrase
	reasonLinkSessionMismatch            i18n.Phrase
	reasonListAccountsFailed             i18n.Phrase
	reasonListTokensFailed               i18n.Phrase
	reasonMagicLinkDeliveryNotConfigured i18n.Phrase
	reasonMarkVerifiedFailed             i18n.Phrase
	reasonMissingAuthorisationCode       i18n.Phrase
	reasonNameTooLong                    i18n.Phrase
	reasonNoSession                      i18n.Phrase
	reasonNotAuthenticated               i18n.Phrase
	reasonOauthNotConfigured             i18n.Phrase
	reasonOauthWrongBrowser              i18n.Phrase
	reasonOauthLinkRemoved               i18n.Phrase
	reasonPasskeyAlreadyRegistered       i18n.Phrase
	reasonPasskeyConflict                i18n.Phrase
	reasonPasskeyDeleteFailed            i18n.Phrase
	reasonPasskeyLast                    i18n.Phrase
	reasonPasskeyLimit                   i18n.Phrase
	reasonPasskeyLookupFailed            i18n.Phrase
	reasonPasskeyNotFound                i18n.Phrase
	reasonPasskeyRegistrationFailed      i18n.Phrase
	reasonPasskeySaveFailed              i18n.Phrase
	reasonPasskeyUpdateFailed            i18n.Phrase
	reasonPasswordChangeEmbed            i18n.Phrase
	reasonPasswordChangeToken            i18n.Phrase
	reasonPasswordCheckFailed            i18n.Phrase
	reasonPasswordHashingFailed          i18n.Phrase
	reasonPasswordTooLong                i18n.Phrase
	reasonPasswordTooShort               i18n.Phrase
	reasonProviderLinkedElsewhere        i18n.Phrase
	reasonProviderRequired               i18n.Phrase
	reasonRateLimit                      i18n.Phrase
	reasonRegistrationFailed             i18n.Phrase
	reasonRevokeFailed                   i18n.Phrase
	reasonSessionCreateFailed            i18n.Phrase
	reasonSetPasswordFailed              i18n.Phrase
	reasonSignOutFailed                  i18n.Phrase
	reasonStateGenerationFailed          i18n.Phrase
	reasonStoreNoAccountLister           i18n.Phrase
	reasonStoreNoEmailVerifier           i18n.Phrase
	reasonStoreNoLinking                 i18n.Phrase
	reasonStoreNoPasswordSetter          i18n.Phrase
	reasonStoreNoUnlinker                i18n.Phrase
	reasonStoreNoVerifiedChecker         i18n.Phrase
	reasonTokenAndPasswordRequired       i18n.Phrase
	reasonTokenCreateFailed              i18n.Phrase
	reasonTokenIdRequired                i18n.Phrase
	reasonTokenIsRequired                i18n.Phrase
	reasonTokenNotFound                  i18n.Phrase
	reasonTokenRequired                  i18n.Phrase
	reasonTokensNeedSession              i18n.Phrase
	reasonTokensNeedSessionEmbed         i18n.Phrase
	reasonTooManyAttempts                i18n.Phrase
	reasonTryAgainShortly                i18n.Phrase
	reasonTwoFactorUnavailable           i18n.Phrase
	reasonNotBase64URL                   i18n.Phrase
	reasonInvalidTokenName               i18n.Phrase
	reasonInvalidTokenOwnerID            i18n.Phrase
	reasonTokenNameRequired              i18n.Phrase
	reasonInvalidOwnerKind               i18n.Phrase
	reasonOwnerIDRequired                i18n.Phrase
	reasonTooManyScopes                  i18n.Phrase
	reasonInvalidScope                   i18n.Phrase
	reasonNegativeTokenTTL               i18n.Phrase
	reasonTokenTTLOutOfRange             i18n.Phrase
	reasonInvalidTokenPrefix             i18n.Phrase
	reasonCurrentPasswordRequired        i18n.Phrase
	reasonNewPasswordRequired            i18n.Phrase
	reasonPasswordTooShortField          i18n.Phrase
	reasonPasswordEmpty                  i18n.Phrase
	reasonPasswordsMismatch              i18n.Phrase
	reasonConfirmMismatch                i18n.Phrase
	reasonCurrentPasswordIncorrect       i18n.Phrase
	reasonCurrentMismatch                i18n.Phrase
	reasonPasswordUnchanged              i18n.Phrase
	reasonMustDiffer                     i18n.Phrase
	reasonMagicLinkSent                  i18n.Phrase
	reasonEmailCodeSent                  i18n.Phrase
	reasonEmailCodeDeliveryNotConfigured i18n.Phrase
	reasonCodeAttemptsSpent              i18n.Phrase
	reasonInvalidCredentials             i18n.Phrase
	reasonCrossSiteRequest               i18n.Phrase
	reasonComposedEmail                  i18n.Phrase
	reasonPasskeySignIn                  i18n.Phrase
	reasonPasskeyUnknown                 i18n.Phrase
	reasonPasskeySignInAgain             i18n.Phrase
	reasonPasskeyReauthRequired          i18n.Phrase
	reasonPasskeyTooNew                  i18n.Phrase
	reasonResetIncomplete                i18n.Phrase
	reasonChangeIncomplete               i18n.Phrase
	reasonChangeLinksRemain              i18n.Phrase
	reasonTwoFactorStateLookupFailed     i18n.Phrase
	reasonUnknownOauthProvider           i18n.Phrase
	reasonUnlinkFailed                   i18n.Phrase
	reasonUnlinkRevokeFailed             i18n.Phrase
	reasonUserIdTooLong                  i18n.Phrase
	reasonUserLookupFailed               i18n.Phrase
	reasonUserNotFound                   i18n.Phrase
	reasonUserStoreNotConfigured         i18n.Phrase
	reasonVerifyOtherAccount             i18n.Phrase
	reasonVerifySignIn                   i18n.Phrase
)

var reasonOauthNoEmail i18n.Phrase

func init() {
	i18n.DefineTable(phraseDsts_auth_phrases[:], packedPhrases_auth_phrases)
	ErrPasswordEmpty = i18n.NewError(reasonPasswordEmpty)
	ErrPasswordTooShort = i18n.NewError(reasonPasswordTooShortField)
}

var phraseDsts_auth_phrases = [...]*i18n.Phrase{
	&confirmTitle,
	&confirmAs,
	&confirmThisAccount,
	&confirmWarning,
	&confirmSubmit,
	&oauthHopTitle,
	&oauthSignInTitle,
	&verifyHopTitle,
	&sessionHopTitle,
	&oauthHopContinue,
	&resetNoticeDone,
	&resetNoticeUnlinked,
	&resetNoticeWarning,
	&reasonSessionRequired,
	&reasonLoginRequired,
	&reasonBadAuthorization,
	&reasonInvalidToken,
	&reasonEmbedRoleGated,
	&reasonBearerDisabled,
	&reason2faConflict,
	&reason2faEnabled,
	&reason2faGone,
	&reason2faLookupFailed,
	&reason2faNotEnabled,
	&reason2faNotEnrolled,
	&reason2faReenroll,
	&reason2faRequired,
	&reason2faRevokeFailed,
	&reasonAccountClaimFailed,
	&reasonAccountNotLinked,
	&reasonBackupCodeCheckFailed,
	&reasonChallengeCreateFailed,
	&reasonCodeExchangeFailed,
	&reasonCodeRequired,
	&reasonCouldNotCompleteTheStepUp,
	&reasonCouldNotCreateToken,
	&reasonCouldNotCreateUser,
	&reasonCouldNotEndTheSignIn,
	&reasonCouldNotRead2faState,
	&reasonCredentialsRequired,
	&reasonEmailDeliveryNotConfigured,
	&reasonEmailIsRequired,
	&reasonEmailSendFailed,
	&reasonEmailTaken,
	&reasonFailedToCreateToken,
	&reasonNotInvited,
	&reasonFailedToCreateUser,
	&reasonFailedToDisable2fa,
	&reasonFailedToFetchUserInfo,
	&reasonFailedToGenerateBackupCodes,
	&reasonFailedToMarkEmailVerified,
	&reasonFailedToRecordVerification,
	&reasonFailedToSave2faState,
	&reasonFailedToSaveBackupCodes,
	&reasonFailedToSendEmail,
	&reasonHashFailed,
	&reasonInsufficientTokenScope,
	&reasonInvalidCode,
	&reasonInvalidEmail,
	&reasonInvalidOrExpiredState,
	&reasonInvalidSession,
	&reasonLastLoginMethod,
	&reasonLinkFailed,
	&reasonLinkLookupFailed,
	&reasonLinkSessionMismatch,
	&reasonListAccountsFailed,
	&reasonListTokensFailed,
	&reasonMagicLinkDeliveryNotConfigured,
	&reasonMarkVerifiedFailed,
	&reasonMissingAuthorisationCode,
	&reasonNameTooLong,
	&reasonNoSession,
	&reasonNotAuthenticated,
	&reasonOauthNotConfigured,
	&reasonOauthWrongBrowser,
	&reasonOauthLinkRemoved,
	&reasonPasskeyAlreadyRegistered,
	&reasonPasskeyConflict,
	&reasonPasskeyDeleteFailed,
	&reasonPasskeyLast,
	&reasonPasskeyLimit,
	&reasonPasskeyLookupFailed,
	&reasonPasskeyNotFound,
	&reasonPasskeyRegistrationFailed,
	&reasonPasskeySaveFailed,
	&reasonPasskeyUpdateFailed,
	&reasonPasswordChangeEmbed,
	&reasonPasswordChangeToken,
	&reasonPasswordCheckFailed,
	&reasonPasswordHashingFailed,
	&reasonPasswordTooLong,
	&reasonPasswordTooShort,
	&reasonProviderLinkedElsewhere,
	&reasonProviderRequired,
	&reasonRateLimit,
	&reasonRegistrationFailed,
	&reasonRevokeFailed,
	&reasonSessionCreateFailed,
	&reasonSetPasswordFailed,
	&reasonSignOutFailed,
	&reasonStateGenerationFailed,
	&reasonStoreNoAccountLister,
	&reasonStoreNoEmailVerifier,
	&reasonStoreNoLinking,
	&reasonStoreNoPasswordSetter,
	&reasonStoreNoUnlinker,
	&reasonStoreNoVerifiedChecker,
	&reasonTokenAndPasswordRequired,
	&reasonTokenCreateFailed,
	&reasonTokenIdRequired,
	&reasonTokenIsRequired,
	&reasonTokenNotFound,
	&reasonTokenRequired,
	&reasonTokensNeedSession,
	&reasonTokensNeedSessionEmbed,
	&reasonTooManyAttempts,
	&reasonTryAgainShortly,
	&reasonTwoFactorUnavailable,
	&reasonNotBase64URL,
	&reasonInvalidTokenName,
	&reasonInvalidTokenOwnerID,
	&reasonTokenNameRequired,
	&reasonInvalidOwnerKind,
	&reasonOwnerIDRequired,
	&reasonTooManyScopes,
	&reasonInvalidScope,
	&reasonNegativeTokenTTL,
	&reasonTokenTTLOutOfRange,
	&reasonInvalidTokenPrefix,
	&reasonCurrentPasswordRequired,
	&reasonNewPasswordRequired,
	&reasonPasswordTooShortField,
	&reasonPasswordEmpty,
	&reasonPasswordsMismatch,
	&reasonConfirmMismatch,
	&reasonCurrentPasswordIncorrect,
	&reasonCurrentMismatch,
	&reasonPasswordUnchanged,
	&reasonMustDiffer,
	&reasonMagicLinkSent,
	&reasonEmailCodeSent,
	&reasonEmailCodeDeliveryNotConfigured,
	&reasonCodeAttemptsSpent,
	&reasonInvalidCredentials,
	&reasonCrossSiteRequest,
	&reasonComposedEmail,
	&reasonPasskeySignIn,
	&reasonPasskeyUnknown,
	&reasonPasskeySignInAgain,
	&reasonPasskeyReauthRequired,
	&reasonPasskeyTooNew,
	&reasonResetIncomplete,
	&reasonChangeIncomplete,
	&reasonChangeLinksRemain,
	&reasonTwoFactorStateLookupFailed,
	&reasonUnknownOauthProvider,
	&reasonUnlinkFailed,
	&reasonUnlinkRevokeFailed,
	&reasonUserIdTooLong,
	&reasonUserLookupFailed,
	&reasonUserNotFound,
	&reasonUserStoreNotConfigured,
	&reasonVerifyOtherAccount,
	&reasonVerifySignIn,
	&reasonOauthNoEmail,
}

const packedPhrases_auth_phrases = "\x1fauth.confirm_title\x00Confirm sign-in\x1fauth.confirm_as\x00Continue to sign in as {{who}}?\x1fauth.confirm_this_account\x00this account\x1fauth.confirm_warning\x00If you did not request this link, close this page: someone else may be trying to sign you into their account.\x1fauth.confirm_submit\x00Sign in\x1fauth.oauth_hop_title\x00Finishing the link\x1fauth.oauth_signin_hop_title\x00Signing you in\x1fauth.verify_hop_title\x00Verifying your email\x1fauth.session_hop_title\x00Opening the page\x1fauth.oauth_hop_continue\x00Continue\x1fauth.reset_notice_done\x00Your password was reset, and every device signed in to your account was signed out.\x1fauth.reset_notice_unlinked\x00These sign-in providers were unlinked from your account. Link them again in your account settings if you use them: {{providers}}.\x1fauth.reset_notice_warning\x00If you did not reset your password, contact support now.\x1fauth.session_required\x00interactive session required, not an API token\x1fauth.login_required\x00login required\x1fauth.bad_authorization\x00missing or invalid authorization header\x1fauth.invalid_token\x00invalid or expired token\x1fauth.embed_role_gated\x00role-gated routes are not reachable from an embedded surface\x1fauth.bearer_disabled\x00bearer JWTs are disabled for the BFF API\x1fauth.2fa_conflict\x002FA state changed concurrently; retry\x1fauth.2fa_enabled\x002FA already enabled\x1fauth.2fa_gone\x002FA is no longer enabled\x1fauth.2fa_lookup_failed\x002FA state lookup failed\x1fauth.2fa_not_enabled\x002FA not enabled\x1fauth.2fa_not_enrolled\x002FA not enrolled\x1fauth.2fa_reenroll\x002FA already enabled; disable it before re-enrolling\x1fauth.2fa_required\x00two-factor verification required\x1fauth.2fa_revoke_failed\x002FA disabled, but pending sign-ins could not be revoked\x1fauth.account_claim_failed\x00account claim failed\x1fauth.account_not_linked\x00account not linked\x1fauth.backup_code_check_failed\x00backup code check failed\x1fauth.challenge_create_failed\x00challenge create failed\x1fauth.code_exchange_failed\x00code exchange failed\x1fauth.code_required\x00code required\x1fauth.could_not_complete_the_step_up\x00could not complete the step-up\x1fauth.could_not_create_token\x00could not create token\x1fauth.could_not_create_user\x00could not create user\x1fauth.could_not_end_the_sign_in\x00could not end the sign-in\x1fauth.could_not_read_2fa_state\x00could not read 2FA state\x1fauth.credentials_required\x00email and password required\x1fauth.email_delivery_not_configured\x00email delivery not configured\x1fauth.email_is_required\x00email is required\x1fauth.email_send_failed\x00email send failed\x1fauth.email_taken\x00an account with this email already exists: log in with your existing credentials and link from account settings\x1fauth.failed_to_create_token\x00failed to create token\x1fauth.not_invited\x00no account here uses this email: ask the person who invited you\x1fauth.failed_to_create_user\x00failed to create user\x1fauth.failed_to_disable_2fa\x00failed to disable 2FA\x1fauth.failed_to_fetch_user_info\x00failed to fetch user info\x1fauth.failed_to_generate_backup_codes\x00failed to generate backup codes\x1fauth.failed_to_mark_email_verified\x00failed to mark email verified\x1fauth.failed_to_record_verification\x00failed to record verification\x1fauth.failed_to_save_2fa_state\x00failed to save 2FA state\x1fauth.failed_to_save_backup_codes\x00failed to save backup codes\x1fauth.failed_to_send_email\x00failed to send email\x1fauth.hash_failed\x00hash failed\x1fauth.insufficient_token_scope\x00insufficient token scope\x1fauth.invalid_code\x00invalid code\x1fauth.invalid_email\x00invalid email\x1fauth.invalid_or_expired_state\x00invalid or expired state\x1fauth.invalid_session\x00invalid session\x1fauth.last_login_method\x00cannot unlink the last login method: set a password first or link another provider\x1fauth.link_failed\x00link failed\x1fauth.link_lookup_failed\x00link lookup failed\x1fauth.link_session_mismatch\x00session does not match the link request\x1fauth.list_accounts_failed\x00list accounts failed\x1fauth.list_tokens_failed\x00list tokens failed\x1fauth.magic_link_delivery_not_configured\x00magic link delivery not configured\x1fauth.mark_verified_failed\x00mark verified failed\x1fauth.missing_authorisation_code\x00missing authorisation code\x1fauth.name_too_long\x00name must be at most 64 printable characters\x1fauth.no_session\x00no session\x1fauth.not_authenticated\x00not authenticated\x1fauth.oauth_not_configured\x00OAuth login is not configured on this server\x1fauth.oauth_wrong_browser\x00oauth flow was not started in this browser\x1fauth.oauth_link_removed\x00this provider was unlinked from the account during sign-in\x1fauth.passkey_already_registered\x00passkey already registered\x1fauth.passkey_conflict\x00passkey used concurrently; retry\x1fauth.passkey_delete_failed\x00passkey delete failed\x1fauth.passkey_last\x00this account needs a passkey; add another before removing this one\x1fauth.passkey_limit\x00passkey limit reached; remove one first\x1fauth.passkey_lookup_failed\x00passkey lookup failed\x1fauth.passkey_not_found\x00passkey not found\x1fauth.passkey_registration_failed\x00passkey registration failed\x1fauth.passkey_save_failed\x00passkey save failed\x1fauth.passkey_update_failed\x00passkey update failed\x1fauth.password_change_embed\x00changing the password requires an interactive session, not an embedded surface\x1fauth.password_change_token\x00changing the password requires an interactive session, not an API token\x1fauth.password_check_failed\x00password check failed\x1fauth.password_hashing_failed\x00password hashing failed\x1fauth.password_too_long\x00password too long\x1fauth.weak_password\x00password must be at least 8 characters\x1fauth.provider_linked_elsewhere\x00this provider account is already linked to a different user\x1fauth.provider_required\x00provider required\x1fauth.rate_limit\x00rate limit exceeded\x1fauth.registration_failed\x00registration failed\x1fauth.revoke_failed\x00revoke failed\x1fauth.session_create_failed\x00session create failed\x1fauth.set_password_failed\x00set password failed\x1fauth.sign_out_failed\x00could not sign out; the session is still active\x1fauth.state_generation_failed\x00state generation failed\x1fauth.store_no_account_lister\x00user store does not implement AccountLister\x1fauth.store_no_email_verifier\x00user store does not implement EmailVerifier\x1fauth.store_no_linking\x00user store does not support linking\x1fauth.store_no_password_setter\x00user store does not implement PasswordSetter\x1fauth.store_no_unlinker\x00user store must implement AccountLister and AccountUnlinker\x1fauth.store_no_verified_checker\x00user store does not implement EmailVerifiedChecker\x1fauth.token_and_password_required\x00token and password required\x1fauth.token_create_failed\x00token create failed\x1fauth.token_id_required\x00token id required\x1fauth.token_is_required\x00token is required\x1fauth.token_not_found\x00token not found\x1fauth.token_required\x00token required\x1fauth.tokens_need_session\x00token management requires an interactive session, not an API token\x1fauth.tokens_need_session_embed\x00token management requires an interactive session, not an embedded surface\x1fauth.too_many_attempts\x00too many attempts: sign in again\x1fauth.try_again_shortly\x00try again shortly\x1fauth.two_factor_unavailable\x00two-factor enforcement unavailable\x1fauth.not_base64url\x00{{field}} must be unpadded base64url\x1fauth.invalid_token_name\x00token name must be valid UTF-8 without NUL and at most {{max}} bytes\x1fauth.invalid_token_owner_id\x00token owner_id must be valid UTF-8 without NUL\x1fauth.token_name_required\x00token name is required\x1fauth.invalid_owner_kind\x00invalid owner_kind {{kind}} (want \"user\" or \"service\")\x1fauth.owner_id_required\x00owner_id is required\x1fauth.too_many_scopes\x00too many scopes ({{count}} > {{max}})\x1fauth.invalid_scope\x00invalid scope {{scope}} (want resource:verb)\x1fauth.negative_token_ttl\x00token ttl must be positive (got {{ttl}}); omit it for a token that does not expire\x1fauth.token_ttl_out_of_range\x00ttl_seconds must be between 1 and {{max}} (got {{ttl}}); omit it for a token that does not expire\x1fauth.invalid_token_prefix\x00invalid token prefix {{prefix}} (want lowercase alnum starting with a letter, 2-16 chars, trailing underscore, e.g. {{example}})\x1fauth.current_password_required\x00current password required\x1fauth.new_password_required\x00new password required\x1fauth.password_too_short\x00password too short\x1fauth.password_empty\x00password is empty\x1fauth.passwords_mismatch\x00passwords do not match\x1fauth.confirm_mismatch\x00does not match the new password\x1fauth.current_password_incorrect\x00current password is incorrect\x1fauth.current_mismatch\x00does not match your current password\x1fauth.password_unchanged\x00new password matches the current one\x1fauth.must_differ\x00must differ from the current password\x1fauth.magic_link_sent\x00magic link sent\x1fauth.email_code_sent\x00sign-in code sent\x1fauth.email_code_delivery_not_configured\x00sign-in code delivery not configured\x1fauth.code_attempts_spent\x00too many attempts: request a new code\x1fauth.invalid_credentials\x00invalid credentials\x1fauth.cross_site_request\x00cross-site request refused\x1fauth.composed_email\x00email must be in composed Unicode form (NFC)\x1fauth.passkey_sign_in\x00passkey sign-in failed\x1fauth.passkey_unknown_credential\x00passkey sign-in failed\x1fauth.passkey_signin_required\x00sign in again with a passkey you already have to change your passkeys\x1fauth.passkey_reauth_required\x00confirm with a passkey you already have first\x1fauth.passkey_too_new\x00that passkey is too new to confirm this; use one added earlier, or sign in again later\x1fauth.reset_incomplete\x00password updated, but securing the account failed: request another reset link\x1fauth.change_incomplete\x00password updated, but signing out your other sessions failed: change it again\x1fauth.change_links_remain\x00password updated, but dropping your outstanding sign-in mails failed: change it again\x1fauth.two_factor_state_lookup_failed\x00two-factor state lookup failed\x1fauth.unknown_oauth_provider\x00unknown oauth provider\x1fauth.unlink_failed\x00unlink failed\x1fauth.unlink_revoke_failed\x00unlink succeeded but the stored provider token could not be revoked\x1fauth.user_id_too_long\x00user id is longer than a WebAuthn user handle allows\x1fauth.user_lookup_failed\x00user lookup failed\x1fauth.user_not_found\x00user not found\x1fauth.user_store_not_configured\x00user store not configured\x1fauth.verify_other_account\x00this verification link belongs to another account\x1fauth.verify_sign_in\x00sign in, then open the verification link again\x1fauth.oauth_no_email\x00this provider account shares no email address: let the app see your email at the provider, or sign up another way\x1f"
