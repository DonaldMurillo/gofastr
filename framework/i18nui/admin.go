package i18nui

import "github.com/DonaldMurillo/gofastr/core/i18n"

var (
	AdminTitle        i18n.Phrase
	AdminBrandSub     i18n.Phrase
	AdminNav          i18n.Phrase
	AdminSidebar      i18n.Phrase
	AdminToolbar      i18n.Phrase
	AdminDashboard    i18n.Phrase
	AdminSystemNav    i18n.Phrase
	AdminEntities     i18n.Phrase
	AdminSearch       i18n.Phrase
	AdminPaletteNew   i18n.Phrase
	AdminPalettePage  i18n.Phrase
	AdminPaletteEmpty i18n.Phrase
	AdminAccount      i18n.Phrase
	AdminSignedInAs   i18n.Phrase
	AdminYourRoles    i18n.Phrase
)

var (
	AdminAccountSettings i18n.Phrase
	AdminAccountSub      i18n.Phrase
	AdminProfile         i18n.Phrase
	AdminProfileSub      i18n.Phrase
	AdminName            i18n.Phrase
	AdminNameHelp        i18n.Phrase
	AdminSaveName        i18n.Phrase
	AdminNameSaved       i18n.Phrase
	AdminNameRefused     i18n.Phrase
	AdminEmail           i18n.Phrase
	AdminVerified        i18n.Phrase
	AdminUnverified      i18n.Phrase
	AdminAppearance      i18n.Phrase
	AdminAppearanceSub   i18n.Phrase
	AdminThemeLabel      i18n.Phrase
	AdminLook            i18n.Phrase
	AdminSecurity        i18n.Phrase
	AdminSecuritySub     i18n.Phrase
	AdminCurrentPassword i18n.Phrase // not-a-secret: UI label
	AdminNewPassword     i18n.Phrase // not-a-secret: UI label
	AdminNewPasswordHelp i18n.Phrase
	AdminChangePassword  i18n.Phrase // not-a-secret: UI label
	AdminPasswordChanged i18n.Phrase
	AdminNoPassword      i18n.Phrase // not-a-secret: UI label
)

var (
	AdminTimeZone        i18n.Phrase
	AdminTimeZoneBrowser i18n.Phrase
	AdminClock           i18n.Phrase
	AdminClockAuto       i18n.Phrase
	AdminClock12         i18n.Phrase
	AdminClock24         i18n.Phrase
)

var (
	AdminRefused      i18n.Phrase
	AdminFailed       i18n.Phrase
	AdminBadInput     i18n.Phrase
	AdminBodyTooLarge i18n.Phrase
	AdminDone         i18n.Phrase
)

var (
	AdminDashboardSub i18n.Phrase
	AdminCardNew      i18n.Phrase
	AdminCountMany    i18n.Phrase
	AdminFailedJobs   i18n.Phrase
	AdminNeedsReplay  i18n.Phrase
	AdminMetrics      i18n.Phrase
	AdminNoFailedJobs i18n.Phrase
	AdminRecent       i18n.Phrase
	AdminNoActivity   i18n.Phrase
	AdminViewAll      i18n.Phrase

	AdminAttention           i18n.Phrase
	AdminAttentionClear      i18n.Phrase
	AdminAttentionIncomplete i18n.Phrase
	AdminAttentionList       i18n.Phrase

	AdminActivityLine      i18n.Phrase
	AdminActivityBulkLine  i18n.Phrase
	AdminVerbCreate        i18n.Phrase
	AdminVerbUpdate        i18n.Phrase
	AdminVerbDelete        i18n.Phrase
	AdminVerbRestore       i18n.Phrase
	AdminVerbPurge         i18n.Phrase
	AdminVerbBulk          i18n.Phrase
	AdminVerbStateOverride i18n.Phrase
	AdminVerbTransition    i18n.Phrase
	AdminUpdatedAgo        i18n.Phrase
)

var (
	AdminKeyPalette    i18n.Phrase
	AdminKeySearch     i18n.Phrase
	AdminKeySave       i18n.Phrase
	AdminKeyClose      i18n.Phrase
	AdminKeyHelp       i18n.Phrase
	AdminColID         i18n.Phrase
	AdminColJob        i18n.Phrase
	AdminColUpdated    i18n.Phrase
	AdminColLastError  i18n.Phrase
	AdminColType       i18n.Phrase
	AdminColAttempts   i18n.Phrase
	AdminColPriority   i18n.Phrase
	AdminColCreated    i18n.Phrase
	AdminColScheduled  i18n.Phrase
	AdminColActions    i18n.Phrase
	AdminColTime       i18n.Phrase
	AdminColEntity     i18n.Phrase
	AdminColOperation  i18n.Phrase
	AdminColRecord     i18n.Phrase
	AdminColChanges    i18n.Phrase
	AdminColActor      i18n.Phrase
	AdminColUser       i18n.Phrase
	AdminColRoles      i18n.Phrase
	AdminColModule     i18n.Phrase
	AdminColTrust      i18n.Phrase
	AdminColState      i18n.Phrase
	AdminColGeneration i18n.Phrase
	AdminColRestarts   i18n.Phrase
	AdminColRoutes     i18n.Phrase
	AdminColLastExit   i18n.Phrase
)

var (
	AdminQueue             i18n.Phrase
	AdminQueueSub          i18n.Phrase
	AdminQueueStatus       i18n.Phrase
	AdminQueueAll          i18n.Phrase
	AdminQueuePending      i18n.Phrase
	AdminQueueClaimed      i18n.Phrase
	AdminQueueFailed       i18n.Phrase
	AdminQueueDone         i18n.Phrase
	AdminQueueLoadFailed   i18n.Phrase
	AdminQueueCountsFailed i18n.Phrase
	AdminQueueEmpty        i18n.Phrase
	AdminQueueEmptyDesc    i18n.Phrase
	AdminReplay            i18n.Phrase
	AdminReplayAll         i18n.Phrase
	AdminReplayAllConfirm  i18n.Phrase
	AdminReplayAllBounded  i18n.Phrase
	AdminReplayed          i18n.Phrase
	AdminReplayedAll       i18n.Phrase
	AdminReplayedSome      i18n.Phrase
	AdminReplayDuplicate   i18n.Phrase
	AdminReplayNothing     i18n.Phrase
	AdminReplayAllNothing  i18n.Phrase
)

var (
	AdminAudit           i18n.Phrase
	AdminAuditSub        i18n.Phrase
	AdminAuditLoadFailed i18n.Phrase
	AdminAuditEmpty      i18n.Phrase
	AdminAuditEmptyDesc  i18n.Phrase
	AdminAuditSystem     i18n.Phrase
	AdminAuditFrom       i18n.Phrase
	AdminAuditTo         i18n.Phrase
	AdminAuditAnyEntity  i18n.Phrase
	AdminAuditAnyOp      i18n.Phrase
	AdminAuditBadFilter  i18n.Phrase

	AdminAuditRole          i18n.Phrase
	AdminAuditUser          i18n.Phrase
	AdminAuditGranted       i18n.Phrase
	AdminAuditRevoked       i18n.Phrase
	AdminAuditGrantRefused  i18n.Phrase
	AdminAuditRevokeRefused i18n.Phrase
	AdminAuditAssignRefused i18n.Phrase
	AdminAuditNoRoles       i18n.Phrase
	AdminAuditBulkRecord    i18n.Phrase
	AdminAuditBulkDeleted   i18n.Phrase
	AdminAuditBulkRestored  i18n.Phrase
	AdminAuditBulkUpdated   i18n.Phrase
	AdminAuditBulkSkipped   i18n.Phrase
	AdminAuditBulkFailed    i18n.Phrase
)

var (
	AdminRoles             i18n.Phrase
	AdminRolesSub          i18n.Phrase
	AdminUserRoles         i18n.Phrase
	AdminUserRolesSub      i18n.Phrase
	AdminNoRoles           i18n.Phrase
	AdminNoRolesDesc       i18n.Phrase
	AdminNoUsers           i18n.Phrase
	AdminUsersLoadFailed   i18n.Phrase
	AdminPermission        i18n.Phrase
	AdminNewRole           i18n.Phrase
	AdminAddRole           i18n.Phrase
	AdminGrant             i18n.Phrase
	AdminRevoke            i18n.Phrase
	AdminGrantCell         i18n.Phrase
	AdminHoldsEvery        i18n.Phrase
	AdminSavePermissions   i18n.Phrase
	AdminPermissionsSaved  i18n.Phrase
	AdminNoPermissions     i18n.Phrase
	AdminNoPermissionsDesc i18n.Phrase
	AdminUndeclared        i18n.Phrase
	AdminSaveRoles         i18n.Phrase
	AdminEditRoles         i18n.Phrase
	AdminGranted           i18n.Phrase
	AdminRolesSaved        i18n.Phrase
	AdminGrantRefused      i18n.Phrase
	AdminAssignRefused     i18n.Phrase
	AdminOwnAdminRefused   i18n.Phrase
	AdminOwnPermRefused    i18n.Phrase
	AdminUnknownCapability i18n.Phrase
	AdminRevokedByWildcard i18n.Phrase
)

var (
	AdminModules        i18n.Phrase
	AdminModulesSub     i18n.Phrase
	AdminNoModules      i18n.Phrase
	AdminEnable         i18n.Phrase
	AdminDisable        i18n.Phrase
	AdminDisableConfirm i18n.Phrase
	AdminBump           i18n.Phrase
	AdminCapability     i18n.Phrase
	AdminRevokeConfirm  i18n.Phrase
	AdminModuleEnabled  i18n.Phrase
	AdminModuleDisabled i18n.Phrase
	AdminModuleBumped   i18n.Phrase
	AdminModuleRevoked  i18n.Phrase
	AdminModuleFailed   i18n.Phrase
	AdminModuleRefused  i18n.Phrase
	AdminServing        i18n.Phrase
	AdminServes404      i18n.Phrase
	AdminServes503      i18n.Phrase
	AdminCircuitOpen    i18n.Phrase
	AdminLeaseFailing   i18n.Phrase
)

var (
	AdminEmails         i18n.Phrase
	AdminEmailsSub      i18n.Phrase
	AdminEmailTemplates i18n.Phrase
	AdminEmailSubject   i18n.Phrase
	AdminEmailHTML      i18n.Phrase
	AdminEmailText      i18n.Phrase
	AdminEmailNoHTML    i18n.Phrase
	AdminEmailNoText    i18n.Phrase
	AdminEmailFailed    i18n.Phrase
)

func init() {
	i18n.DefineTable(phraseDsts_i18nui_admin[:], packedPhrases_i18nui_admin)
}

var phraseDsts_i18nui_admin = [...]*i18n.Phrase{
	&AdminTitle,
	&AdminBrandSub,
	&AdminNav,
	&AdminSidebar,
	&AdminToolbar,
	&AdminDashboard,
	&AdminSystemNav,
	&AdminEntities,
	&AdminSearch,
	&AdminPaletteNew,
	&AdminPalettePage,
	&AdminPaletteEmpty,
	&AdminAccount,
	&AdminSignedInAs,
	&AdminYourRoles,
	&AdminAccountSettings,
	&AdminAccountSub,
	&AdminProfile,
	&AdminProfileSub,
	&AdminName,
	&AdminNameHelp,
	&AdminSaveName,
	&AdminNameSaved,
	&AdminNameRefused,
	&AdminEmail,
	&AdminVerified,
	&AdminUnverified,
	&AdminAppearance,
	&AdminAppearanceSub,
	&AdminThemeLabel,
	&AdminLook,
	&AdminSecurity,
	&AdminSecuritySub,
	&AdminCurrentPassword,
	&AdminNewPassword,
	&AdminNewPasswordHelp,
	&AdminChangePassword,
	&AdminPasswordChanged,
	&AdminNoPassword,
	&AdminTimeZone,
	&AdminTimeZoneBrowser,
	&AdminClock,
	&AdminClockAuto,
	&AdminClock12,
	&AdminClock24,
	&AdminRefused,
	&AdminFailed,
	&AdminBadInput,
	&AdminBodyTooLarge,
	&AdminDone,
	&AdminDashboardSub,
	&AdminCardNew,
	&AdminCountMany,
	&AdminFailedJobs,
	&AdminNeedsReplay,
	&AdminMetrics,
	&AdminNoFailedJobs,
	&AdminRecent,
	&AdminNoActivity,
	&AdminViewAll,
	&AdminAttention,
	&AdminAttentionClear,
	&AdminAttentionIncomplete,
	&AdminAttentionList,
	&AdminActivityLine,
	&AdminActivityBulkLine,
	&AdminVerbCreate,
	&AdminVerbUpdate,
	&AdminVerbDelete,
	&AdminVerbRestore,
	&AdminVerbPurge,
	&AdminVerbBulk,
	&AdminVerbStateOverride,
	&AdminVerbTransition,
	&AdminUpdatedAgo,
	&AdminKeyPalette,
	&AdminKeySearch,
	&AdminKeySave,
	&AdminKeyClose,
	&AdminKeyHelp,
	&AdminColID,
	&AdminColJob,
	&AdminColUpdated,
	&AdminColLastError,
	&AdminColType,
	&AdminColAttempts,
	&AdminColPriority,
	&AdminColCreated,
	&AdminColScheduled,
	&AdminColActions,
	&AdminColTime,
	&AdminColEntity,
	&AdminColOperation,
	&AdminColRecord,
	&AdminColChanges,
	&AdminColActor,
	&AdminColUser,
	&AdminColRoles,
	&AdminColModule,
	&AdminColTrust,
	&AdminColState,
	&AdminColGeneration,
	&AdminColRestarts,
	&AdminColRoutes,
	&AdminColLastExit,
	&AdminQueue,
	&AdminQueueSub,
	&AdminQueueStatus,
	&AdminQueueAll,
	&AdminQueuePending,
	&AdminQueueClaimed,
	&AdminQueueFailed,
	&AdminQueueDone,
	&AdminQueueLoadFailed,
	&AdminQueueCountsFailed,
	&AdminQueueEmpty,
	&AdminQueueEmptyDesc,
	&AdminReplay,
	&AdminReplayAll,
	&AdminReplayAllConfirm,
	&AdminReplayAllBounded,
	&AdminReplayed,
	&AdminReplayedAll,
	&AdminReplayedSome,
	&AdminReplayDuplicate,
	&AdminReplayNothing,
	&AdminReplayAllNothing,
	&AdminAudit,
	&AdminAuditSub,
	&AdminAuditLoadFailed,
	&AdminAuditEmpty,
	&AdminAuditEmptyDesc,
	&AdminAuditSystem,
	&AdminAuditFrom,
	&AdminAuditTo,
	&AdminAuditAnyEntity,
	&AdminAuditAnyOp,
	&AdminAuditBadFilter,
	&AdminAuditRole,
	&AdminAuditUser,
	&AdminAuditGranted,
	&AdminAuditRevoked,
	&AdminAuditGrantRefused,
	&AdminAuditRevokeRefused,
	&AdminAuditAssignRefused,
	&AdminAuditNoRoles,
	&AdminAuditBulkRecord,
	&AdminAuditBulkDeleted,
	&AdminAuditBulkRestored,
	&AdminAuditBulkUpdated,
	&AdminAuditBulkSkipped,
	&AdminAuditBulkFailed,
	&AdminRoles,
	&AdminRolesSub,
	&AdminUserRoles,
	&AdminUserRolesSub,
	&AdminNoRoles,
	&AdminNoRolesDesc,
	&AdminNoUsers,
	&AdminUsersLoadFailed,
	&AdminPermission,
	&AdminNewRole,
	&AdminAddRole,
	&AdminGrant,
	&AdminRevoke,
	&AdminGrantCell,
	&AdminHoldsEvery,
	&AdminSavePermissions,
	&AdminPermissionsSaved,
	&AdminNoPermissions,
	&AdminNoPermissionsDesc,
	&AdminUndeclared,
	&AdminSaveRoles,
	&AdminEditRoles,
	&AdminGranted,
	&AdminRolesSaved,
	&AdminGrantRefused,
	&AdminAssignRefused,
	&AdminOwnAdminRefused,
	&AdminOwnPermRefused,
	&AdminUnknownCapability,
	&AdminRevokedByWildcard,
	&AdminModules,
	&AdminModulesSub,
	&AdminNoModules,
	&AdminEnable,
	&AdminDisable,
	&AdminDisableConfirm,
	&AdminBump,
	&AdminCapability,
	&AdminRevokeConfirm,
	&AdminModuleEnabled,
	&AdminModuleDisabled,
	&AdminModuleBumped,
	&AdminModuleRevoked,
	&AdminModuleFailed,
	&AdminModuleRefused,
	&AdminServing,
	&AdminServes404,
	&AdminServes503,
	&AdminCircuitOpen,
	&AdminLeaseFailing,
	&AdminEmails,
	&AdminEmailsSub,
	&AdminEmailTemplates,
	&AdminEmailSubject,
	&AdminEmailHTML,
	&AdminEmailText,
	&AdminEmailNoHTML,
	&AdminEmailNoText,
	&AdminEmailFailed,
}

const packedPhrases_i18nui_admin = "\x1fui.admin.title\x00Admin\x1fui.admin.brandSub\x00Back office\x1fui.admin.nav\x00Admin navigation\x1fui.admin.sidebar\x00Admin sidebar\x1fui.admin.toolbar\x00Admin toolbar\x1fui.admin.dashboard\x00Dashboard\x1fui.admin.systemNav\x00System\x1fui.admin.entities\x00Entities\x1fui.admin.search\x00Search or jump to…\x1fui.admin.paletteNew\x00New {{entity}}\x1fui.admin.palettePage\x00Page\x1fui.admin.paletteEmpty\x00No matches.\x1fui.admin.account\x00Account\x1fui.admin.signedInAs\x00Signed in as {{name}}\x1fui.admin.yourRoles\x00Roles: {{roles}}\x1fui.admin.accountSettings\x00Account settings\x1fui.admin.accountSub\x00Your profile, how the admin looks to you, and your password.\x1fui.admin.profile\x00Profile\x1fui.admin.profileSub\x00Who you are signed in as.\x1fui.admin.name\x00Name\x1fui.admin.nameHelp\x00Shown in the account menu. Leave it empty to show your email.\x1fui.admin.saveName\x00Save name\x1fui.admin.nameSaved\x00Name saved\x1fui.admin.nameRefused\x00Use a name of at most 100 characters, with no control characters.\x1fui.admin.email\x00Email\x1fui.admin.verified\x00Verified\x1fui.admin.unverified\x00Unverified\x1fui.admin.appearance\x00Appearance\x1fui.admin.appearanceSub\x00Applies in this browser.\x1fui.admin.themeLabel\x00Theme\x1fui.admin.look\x00Look\x1fui.admin.security\x00Password\x1fui.admin.securitySub\x00Changing it signs you out everywhere else.\x1fui.admin.currentPassword\x00Current password\x1fui.admin.newPassword\x00New password\x1fui.admin.newPasswordHelp\x00At least {{min}} characters.\x1fui.admin.changePassword\x00Change password\x1fui.admin.passwordChanged\x00Password changed\x1fui.admin.noPassword\x00Your account signs in without a password. Use \"Forgot password\" on the sign-in page to set one.\x1fui.admin.timeZone\x00Time zone\x1fui.admin.timeZoneBrowser\x00This browser ({{zone}})\x1fui.admin.clock\x00Clock\x1fui.admin.clockAuto\x00Automatic\x1fui.admin.clock12\x0012-hour\x1fui.admin.clock24\x0024-hour\x1fui.admin.refused\x00You may not do that.\x1fui.admin.failed\x00That did not work. Check the server logs for details.\x1fui.admin.badInput\x00Fill in every field the form asks for.\x1fui.admin.bodyTooLarge\x00The request body was too large.\x1fui.admin.done\x00Done.\x1fui.admin.dashboardSub\x00Everything this admin manages, at a glance.\x1fui.admin.cardNew\x00New\x1fui.admin.countMany\x00{{count}}+\x1fui.admin.failedJobs\x00Failed jobs\x1fui.admin.needsReplay\x00Needs a replay\x1fui.admin.metrics\x00Key figures\x1fui.admin.noFailedJobs\x00No failed jobs.\x1fui.admin.recent\x00Recent activity\x1fui.admin.noActivity\x00No activity yet.\x1fui.admin.viewAll\x00View all\x1fui.admin.attention\x00Needs attention\x1fui.admin.attentionClear\x00Nothing needs attention.\x1fui.admin.attentionIncomplete\x00Could not check every watched view.\x1fui.admin.attentionList\x00{{entity}} · {{view}}\x1fui.admin.activityLine\x00{{actor}} {{verb}} {{record}}\x1fui.admin.activityBulkLine\x00{{actor}} {{verb}} {{count}} {{entity}} in bulk\x1fui.admin.verbCreate\x00created\x1fui.admin.verbUpdate\x00updated\x1fui.admin.verbDelete\x00deleted\x1fui.admin.verbRestore\x00restored\x1fui.admin.verbPurge\x00purged\x1fui.admin.verbBulk\x00ran a bulk action on\x1fui.admin.verbStateOverride\x00overrode the state of\x1fui.admin.verbTransition\x00changed the state of\x1fui.admin.updatedAgo\x00Updated {{ago}}\x1fui.admin.keyPalette\x00Open the command palette\x1fui.admin.keySearch\x00Search the list\x1fui.admin.keySave\x00Save the record\x1fui.admin.keyClose\x00Close a drawer or dialog\x1fui.admin.keyHelp\x00Show these shortcuts\x1fui.admin.colID\x00ID\x1fui.admin.colJob\x00Job\x1fui.admin.colUpdated\x00Updated\x1fui.admin.colLastError\x00Last error\x1fui.admin.colType\x00Type\x1fui.admin.colAttempts\x00Attempts\x1fui.admin.colPriority\x00Priority\x1fui.admin.colCreated\x00Created\x1fui.admin.colScheduled\x00Scheduled\x1fui.admin.colActions\x00Actions\x1fui.admin.colTime\x00Time\x1fui.admin.colEntity\x00Entity\x1fui.admin.colOperation\x00Operation\x1fui.admin.colRecord\x00Record\x1fui.admin.colChanges\x00Changes\x1fui.admin.colActor\x00Actor\x1fui.admin.colUser\x00User\x1fui.admin.colRoles\x00Roles\x1fui.admin.colModule\x00Module\x1fui.admin.colTrust\x00Trust\x1fui.admin.colState\x00State\x1fui.admin.colGeneration\x00Generation\x1fui.admin.colRestarts\x00Restarts\x1fui.admin.colRoutes\x00Routes / tools\x1fui.admin.colLastExit\x00Last exit\x1fui.admin.queue\x00Jobs\x1fui.admin.queueSub\x00Background jobs. Failed jobs ran out of retries and wait for a replay.\x1fui.admin.queueStatus\x00Status\x1fui.admin.queueAll\x00All\x1fui.admin.queuePending\x00Pending\x1fui.admin.queueClaimed\x00Running\x1fui.admin.queueFailed\x00Failed\x1fui.admin.queueDone\x00Done\x1fui.admin.queueLoadFailed\x00Could not load jobs. Check the server logs for details.\x1fui.admin.queueCountsFailed\x00Job counts and page navigation are unavailable.\x1fui.admin.queueEmpty\x00No jobs\x1fui.admin.queueEmptyDesc\x00No jobs match this filter.\x1fui.admin.replay\x00Replay\x1fui.admin.replayAll\x00Replay {{n}} failed\x1fui.admin.replayAllConfirm\x00Replay every failed job?\x1fui.admin.replayAllBounded\x00Replay {{n}} failed jobs? More failed jobs will remain.\x1fui.admin.replayed\x00Job queued again.\x1fui.admin.replayedAll\x00Failed jobs queued again.\x1fui.admin.replayedSome\x00Failed jobs queued again, except those whose unique key a newer job holds.\x1fui.admin.replayDuplicate\x00A newer job with the same unique key is already queued.\x1fui.admin.replayNothing\x00That job is no longer failed. Nothing was queued.\x1fui.admin.replayAllNothing\x00No failed jobs were queued again.\x1fui.admin.audit\x00Audit log\x1fui.admin.auditSub\x00Who changed what, newest first.\x1fui.admin.auditLoadFailed\x00Could not load audit rows. Check the server logs for details.\x1fui.admin.auditEmpty\x00No audit entries\x1fui.admin.auditEmptyDesc\x00Audit events will appear here.\x1fui.admin.auditSystem\x00System\x1fui.admin.auditFrom\x00From\x1fui.admin.auditTo\x00To\x1fui.admin.auditAnyEntity\x00Any entity\x1fui.admin.auditAnyOp\x00Any operation\x1fui.admin.auditBadFilter\x00\"{{param}}\" was ignored. It is not a value the filter accepts.\x1fui.admin.auditRole\x00Role\x1fui.admin.auditUser\x00User\x1fui.admin.auditGranted\x00Granted {{permission}}\x1fui.admin.auditRevoked\x00Revoked {{permission}}\x1fui.admin.auditGrantRefused\x00Refused to grant {{permission}}\x1fui.admin.auditRevokeRefused\x00Refused to revoke {{permission}}\x1fui.admin.auditAssignRefused\x00Refused to assign {{role}}\x1fui.admin.auditNoRoles\x00No roles\x1fui.admin.auditBulkRecord\x00{{count}} {{entity}}\x1fui.admin.auditBulkDeleted\x00Deleted\x1fui.admin.auditBulkRestored\x00Restored\x1fui.admin.auditBulkUpdated\x00Updated\x1fui.admin.auditBulkSkipped\x00{{count}} skipped\x1fui.admin.auditBulkFailed\x00{{count}} failed\x1fui.admin.roles\x00Roles\x1fui.admin.rolesSub\x00What each role may do.\x1fui.admin.userRoles\x00User roles\x1fui.admin.userRolesSub\x00Which roles each user holds.\x1fui.admin.noRoles\x00No roles\x1fui.admin.noRolesDesc\x00Define roles in the app's access policy.\x1fui.admin.noUsers\x00No users\x1fui.admin.usersLoadFailed\x00Could not load users. Check the server logs for details.\x1fui.admin.permission\x00Permission\x1fui.admin.newRole\x00New role\x1fui.admin.addRole\x00Add a role\x1fui.admin.grant\x00Grant\x1fui.admin.revoke\x00Revoke\x1fui.admin.grantCell\x00{{role}} holds {{permission}}\x1fui.admin.holdsEvery\x00{{role}} holds every permission\x1fui.admin.savePermissions\x00Save permissions\x1fui.admin.permissionsSaved\x00Permissions saved.\x1fui.admin.noPermissions\x00No permissions to grant\x1fui.admin.noPermissionsDesc\x00Every role holds every permission. Register the app's capabilities on its policy to grant them one by one.\x1fui.admin.undeclared\x00Not declared\x1fui.admin.saveRoles\x00Save roles\x1fui.admin.editRoles\x00Edit roles\x1fui.admin.granted\x00Permission granted.\x1fui.admin.rolesSaved\x00Roles saved.\x1fui.admin.grantRefused\x00You can only grant or revoke a permission you hold.\x1fui.admin.assignRefused\x00You cannot assign a role above your own.\x1fui.admin.ownAdminRefused\x00You cannot remove your own admin role. Another admin can.\x1fui.admin.ownPermissionRefused\x00You cannot revoke a permission your own roles would then lose. Another admin can.\x1fui.admin.unknownCapability\x00That permission is not one the app declares.\x1fui.admin.revokedByWildcard\x00A wildcard revocation covers that permission. Grant the wildcard, then revoke what the role should not hold.\x1fui.admin.modules\x00Modules\x1fui.admin.modulesSub\x00Process modules and their lifecycle.\x1fui.admin.noModules\x00No process modules registered.\x1fui.admin.enable\x00Enable\x1fui.admin.disable\x00Disable\x1fui.admin.disableConfirm\x00Disable {{module}}? It drains and stops serving.\x1fui.admin.bump\x00Bump generation\x1fui.admin.capability\x00Capability\x1fui.admin.revokeConfirm\x00Revoke this capability from {{module}}? Its generation bumps and the child restarts.\x1fui.admin.moduleEnabled\x00Module enabled.\x1fui.admin.moduleDisabled\x00Module disabled.\x1fui.admin.moduleBumped\x00Generation bumped.\x1fui.admin.moduleRevoked\x00Capability revoked.\x1fui.admin.moduleFailed\x00The module did not accept that change. Check the server logs for details.\x1fui.admin.moduleRefused\x00You may not manage process modules.\x1fui.admin.serving\x00Serving\x1fui.admin.serves404\x00Serves 404\x1fui.admin.serves503\x00Serves 503\x1fui.admin.circuitOpen\x00Circuit open\x1fui.admin.leaseFailing\x00Lease failing\x1fui.admin.emails\x00Emails\x1fui.admin.emailsSub\x00Email templates rendered with sample data. Nothing is sent.\x1fui.admin.emailTemplates\x00Email templates\x1fui.admin.emailSubject\x00Subject\x1fui.admin.emailHTML\x00HTML body\x1fui.admin.emailText\x00Text body\x1fui.admin.emailNoHTML\x00This template has no HTML body.\x1fui.admin.emailNoText\x00This template has no text body.\x1fui.admin.emailFailed\x00This template did not render with its sample data. Check the server logs for details.\x1f"

// not-a-secret: UI label
// not-a-secret: UI label

// not-a-secret: UI label

// not-a-secret: UI label
