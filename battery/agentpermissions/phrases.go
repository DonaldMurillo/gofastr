package agentpermissions

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	policyTitle   = i18n.Define("agent_permissions.policy", "Company agent policy")
	activityTitle = i18n.Define("agent_permissions.activity", "Agent activity")
	ownerTitle    = i18n.Define("agent_permissions.owner_title", "{{name}} permissions")
	tabTitle      = i18n.Define("agent_permissions.tab", "Agent permissions")
)

var (
	noAccess    = i18n.Define("agent_permissions.no_access", "Permissions unavailable for this account.")
	manage      = i18n.Define("agent_permissions.manage", "Manage permissions")
	recent      = i18n.Define("agent_permissions.recent", "Recent activity")
	granted     = i18n.Define("agent_permissions.granted", "Granted")
	notGranted  = i18n.Define("agent_permissions.not_granted", "Not granted")
	responsible = i18n.Define("agent_permissions.responsible", "Responsible account {{owner}} · {{resource}}")
)

var (
	policyIntro = i18n.Define("agent_permissions.policy_intro", "Choose what people at {{company}} may delegate. Removing a permission withdraws existing grants across this company.")
	allListed   = i18n.Define("agent_permissions.all_listed", "Allow all listed actions")
	disable     = i18n.Define("agent_permissions.disable", "Disable delegation")
	delegable   = i18n.Define("agent_permissions.delegable", "Delegable actions")
)

var (
	unavailableConsent = i18n.Define("agent_permissions.unavailable_consent", "Some approved actions are currently unavailable. Saving a new selection or revoking all access also removes those approvals.")
	allAvailable       = i18n.Define("agent_permissions.all_available", "Allow all available actions")
	revokeAll          = i18n.Define("agent_permissions.revoke_all", "Revoke all access")
	individual         = i18n.Define("agent_permissions.individual", "Choose individual permissions")
	saveSelection      = i18n.Define("agent_permissions.save_selection", "Save selection")
	newApproval        = i18n.Define("agent_permissions.new_approval", "New permissions always need a new approval.")
	enabledCount       = i18n.Define("agent_permissions.enabled_count", "{{enabled}} of {{total}} available actions enabled")
	blockedPolicy      = i18n.Define("agent_permissions.blocked_policy", "Blocked by company policy")
	blockedOwner       = i18n.Define("agent_permissions.blocked_owner", "Outside the owner’s permissions")
)

var (
	back         = i18n.Define("agent_permissions.back", "Back to permissions")
	viewActivity = i18n.Define("agent_permissions.view_activity", "View activity")
	noActivity   = i18n.Define("agent_permissions.no_activity", "No activity yet.")
	policyLabel  = i18n.Define("agent_permissions.policy_label", "Company policy")
	none         = i18n.Define("agent_permissions.none", "none")
	changeText   = i18n.Define("agent_permissions.change_text", "Before {{before}} → After {{after}}")
)

var (
	invalidChoice    = i18n.Define("agent_permissions.invalid_choice", "Invalid permission selection")
	staleChoice      = i18n.Define("agent_permissions.stale_choice", "Permissions changed. Review again.")
	unavailableTitle = i18n.Define("agent_permissions.unavailable_title", "Permissions unavailable")
)
