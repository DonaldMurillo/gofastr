package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Each default a guide quotes is the value the code assigns, and test names
// the test that runs the code at that value. A row fails when either side
// changes alone: correct the other side, then the row and the test.
//
//gofastr:test-reads /battery/
//gofastr:test-reads /cmd/gofastr/internal/verifycmd/
//gofastr:test-reads /core/middleware/
//gofastr:test-reads /core-ui/island/
//gofastr:test-reads /core-ui/live/
//gofastr:test-reads /framework/
//gofastr:test-reads /internal/telemetry/
//gofastr:test-reads /internal/uiaudit/
func TestDocumentedDefaultsMatchTheCode(t *testing.T) {
	space := regexp.MustCompile(`\s+`)
	squash := func(s string) string { return space.ReplaceAllString(s, " ") }
	for _, c := range []struct{ page, says, file, code, test string }{
		{"contracts", "go test -count=1 -timeout=60m ./...", "cmd/gofastr/internal/verifycmd/app.go", `const appTestTimeout = "60m"`, "cmd/gofastr/internal/verifycmd.TestAppTestsRefreshEvidenceAndPropagateFailures"},
		{"contracts", "max: 15", "framework/contracts/config.go", "const DefaultMaxComplexity = 15", "framework/contracts/analyzers.TestCognitiveComplexityRules"},
		{"contracts", "tokens: 80", "framework/contracts/config.go", "const DefaultDuplicationTokens = 80", "framework/contracts/analyzers.TestDuplicateCodeRules"},
		{"auth", "`auth.Argon2Hasher{}` (64 MiB, t=3, p=2)", "battery/auth/password.go", "if time == 0 { time = 3 } if memory == 0 { memory = 64 * 1024 } if threads == 0 { threads = 2 }", "battery/auth.TestDefaultArgon2Cost"},
		{"auth", "`ChallengeTTL` (5m)", "battery/auth/passkey.go", "cfg.ChallengeTTL = 5 * time.Minute", "battery/auth.TestDefaultPasskeyChallengeLasts5Minutes"},
		{"auth", "`MaxPerUser` (20,", "battery/auth/passkey.go", "cfg.MaxPerUser = 20", "battery/auth.TestDefaultPasskeyCapIs20"},
		{"auth", "`ReauthTTL` (5m)", "battery/auth/passkey.go", "cfg.ReauthTTL = 5 * time.Minute", "battery/auth.TestDefaultReauthProofLasts5Minutes"},
		{"auth", "`ReauthMinAge` (1h)", "battery/auth/passkey.go", "case cfg.ReauthMinAge == 0: cfg.ReauthMinAge = time.Hour", "battery/auth.TestDefaultReauthNeedsAPasskeyOneHourOld"},
		{"access-control", "30s default TTL", "framework/access/resolver.go", "defaultResolverTTL = 30 * time.Second", "framework/access.TestDefaultResolverCachesFor30Seconds"},
		{"access-control", "bounded to 100,000 keys", "framework/access/resolver.go", "maxResolverEntries = 100_000", "framework/access.TestDefaultResolverHolds100000Keys"},
		{"webhooks", "`Options.MaxAttempts` (default `6`)", "battery/webhook/webhook.go", "opts.MaxAttempts = 6", "battery/webhook.TestDefaultRetrySchedule"},
		{"webhooks", "(defaults: `30s`, `1m`, `5m`, `15m`, `1h`, `3h`)", "battery/webhook/webhook.go", "opts.Backoff = []time.Duration{ 30 * time.Second, 1 * time.Minute, 5 * time.Minute, 15 * time.Minute, 1 * time.Hour, 3 * time.Hour, }", "battery/webhook.TestDefaultRetrySchedule"},
		{"webhooks", "`MaxPerOwner` (default 10)", "battery/webhook/webhookapi/webhookapi.go", "cfg.MaxPerOwner = 10", "battery/webhook/webhookapi.TestDefaultWebhookCaps"},
		{"webhooks", "`MaxPerTenant` (default 25)", "battery/webhook/webhookapi/webhookapi.go", "cfg.MaxPerTenant = 25", "battery/webhook/webhookapi.TestDefaultWebhookCaps"},
		{"idempotency", "(100,000 entries, 1 MiB max per cached response, 24h TTL)", "core/middleware/idempotency.go", "const defaultMaxIdemEntries = 100_000", "core/middleware.TestDefaultIdempotencyStoreHolds100000Entries"},
		{"idempotency", "(100,000 entries, 1 MiB max per cached response, 24h TTL)", "core/middleware/idempotency.go", "const defaultMaxIdemEntryBytes = 1 << 20", "core/middleware.TestDefaultIdempotencyStoreKeeps1MiBFor24Hours"},
		{"idempotency", "(100,000 entries, 1 MiB max per cached response, 24h TTL)", "core/middleware/idempotency.go", "if ttl == 0 { ttl = 24 * time.Hour }", "core/middleware.TestDefaultIdempotencyStoreKeeps1MiBFor24Hours"},
		{"idempotency", "24h TTL", "core/middleware/idempotency.go", "cfg.TTL = 24 * time.Hour", "core/middleware.TestDefaultIdempotencyLimits"},
		{"idempotency", "`MaxResponseBytes` (default 1 MiB)", "core/middleware/idempotency.go", "cfg.MaxResponseBytes = 1 << 20", "core/middleware.TestDefaultIdempotencyLimits"},
		{"idempotency", "`MaxBodyBytes` (default 1 MiB)", "core/middleware/idempotency.go", "cfg.MaxBodyBytes = 1 << 20", "core/middleware.TestDefaultIdempotencyLimits"},
		{"email", "`DialTimeout` (default 10s)", "battery/email/smtp.go", "defaultSMTPDialTimeout = 10 * time.Second", "battery/email.TestDefaultDialTimeoutIs10Seconds"},
		{"rtc", "`MaxPeers` defaults to `8`", "battery/rtc/rtc.go", "defaultMaxPeers = 8", "battery/rtc.TestDefaultRoomHolds8Peers"},
		{"rtc", "`MaxSignalBytes` defaults to `48 KiB`", "battery/rtc/rtc.go", "defaultMaxSignalBytes = 48 * 1024", "battery/rtc.TestDefaultSignalIsUpTo48KiB"},
		{"telemetry", "default: 14 days", "internal/telemetry/config.go", "DefaultRetention = 14 * 24 * time.Hour", "internal/telemetry.TestDefaultRetentionIs14Days"},
		{"telemetry", "default: 5% of ordinary traces", "internal/telemetry/config.go", "DefaultSampleRate = 0.05", "internal/telemetry.TestDefaultSampleRateIs5Percent"},
		{"telemetry", "`MaxDiskBytes` (default 5 GiB)", "internal/telemetry/config.go", "DefaultMaxDiskBytes = 5 << 30", "internal/telemetry.TestDefaultDiskCapIs5GiB"},
		{"telemetry", "`MaxMemoryBytes` (default 32 MiB)", "internal/telemetry/config.go", "DefaultMaxMemoryBytes = 32 << 20", "internal/telemetry.TestDefaultMemoryCapIs32MiB"},
		{"telemetry", "checks `Config.Alerts` every 15s", "battery/telemetry/alerts.go", "const alertEvery = 15 * time.Second", "battery/telemetry.TestAlertsAreCheckedEvery15Seconds"},
		{"semantic-search", "10 failures in 15 minutes trigger a 30-minute lockout", "battery/semantic/routes.go", "authFailMaxAttempts = 10 authFailWindow = 15 * time.Minute authFailBlockDuration = 30 * time.Minute", "battery/semantic.TestTokenLockoutNumbers"},
		{"relay", "30s request budget", "battery/relay/proxy.go", "const requestDeadline = 30 * time.Second", "battery/relay.TestProxiedRequestGetsTheRequestDeadline"},
		{"cache", "max response size (default 8 MiB)", "battery/cache/middleware.go", "const DefaultMaxCacheableBytes = 8 << 20", "battery/cache.TestDefaultMiddlewareCaches8MiB"},
		{"observability", "with 5s deadline", "framework/health.go", "const defaultReadinessTimeout = 5 * time.Second", "framework.TestReadinessChecksHave5Seconds"},
		{"deploy", "`framework.WithReadinessDrain`, default 5s", "framework/health.go", "const productionReadinessDrain = 5 * time.Second", "framework.TestReadinessDrainIs5SecondsInProduction"},
		{"deploy", "`AppConfig.ShutdownTimeout` (default 15s", "framework/app.go", "const defaultShutdownTimeout = 15 * time.Second", "framework.TestShutdownHas15Seconds"},
		{"deploy", "`50` instead of Go's `100`", "framework/prodmem.go", "prodDefaultGCPercent = 50", "framework.TestProdMemoryPolicyCollectsAt50Percent"},
		{"deploy", "80% of the smallest cgroup limit on the process", "framework/prodmem.go", "prodCgroupMemFractionNum = 4 prodCgroupMemFractionDen = 5", "framework.TestProdMemoryLimitIs80PercentOfAContainerOf64MiBOrMore"},
		{"deploy", "when that limit is 64 MiB or more", "framework/prodmem.go", "minCgroupMemoryLimit = 64 << 20", "framework.TestProdMemoryLimitIs80PercentOfAContainerOf64MiBOrMore"},
		{"data-export", "`WithExportPageSize`, default 1000", "framework/export_data.go", "cfg := exportConfig{pageSize: 1000}", "framework.TestExportReads1000RowsAPage"},
		{"data-export", "at startup and once an hour", "framework/erase_retention.go", "const retentionSweepEvery = time.Hour", "framework.TestRetentionIsSweptHourly"},
		{"presence", "after ~45 seconds (3× heartbeat)", "core-ui/island/presence_fanout.go", "defaultPresenceHeartbeat = 15 * time.Second defaultPresenceTTL = 45 * time.Second", "core-ui/island.TestDefaultPresenceTimes"},
		{"live-data", "| Envelope sent per transaction | 64 KiB", "framework/internal/livehub/hub.go", "MaxEnvelope = 64 << 10", "framework/internal/livehub.TestEnvelopeIsUpTo64KiB"},
		{"live-data", "| Sync and mutation body | 64 KiB", "framework/internal/livehub/hub.go", "MaxSyncBody = 64 << 10", "framework/internal/livehub.TestSyncAndMutationBodiesAreUpTo64KiB"},
		{"live-data", "most 30 KiB of it", "core-ui/live/live.js", "BUD = 60 << 10, RB = BUD >> 1", "core-ui/live.TestLiveRecordsTakeUpTo30KiB"},
		{"runtime-contract", "1024 in all and 30 KiB of them", "core-ui/live/livefield.js", "ALL = 1024", "core-ui/live.TestLiveRecordsPerSyncAreBoundedAcrossEntities"},
		{"shared-pages", "nothing dropped. | 5 minutes |", "core-ui/app/shared.go", "const DefaultSharedMaxAge = 5 * time.Minute", "framework/uihost.TestSharedPageDefaults"},
		{"shared-pages", "At least a second. | 1 hour |", "framework/uihost/pagecdn.go", "defaultEdgeMaxAge = time.Hour", "framework/uihost.TestSharedPageDefaults"},
		{"shared-pages", "keeps up to 64 MiB of pages", "framework/uihost/sharedstore.go", "maxSharedBytes = 64 << 20", "framework/uihost.TestSharedStoreIsBounded"},
		{"shared-pages", "gathers purges for 50 ms, sends up to 100 tags in a call", "framework/uihost/pagecdn.go", "purgeGather = 50 * time.Millisecond", "framework/uihost.TestPurgerDefaults"},
		{"shared-pages", "gathers purges for 50 ms, sends up to 100 tags in a call", "framework/uihost/pagecdn.go", "const MaxPurgeTags = 100", "framework/uihost.TestPurgerDefaults"},
		{"shared-pages", "sends each purge again five seconds later", "framework/uihost/pagecdn.go", "purgeAgain = 5 * time.Second", "framework/uihost.TestPurgerDefaults"},
		{"shared-pages", "`s-maxage` of at most 60 seconds", "framework/uihost/pagecdn.go", "edgeMaxAgeFailing = time.Minute", "framework/uihost.TestPurgerDefaults"},
		{"audit-ui", "table_clip_min_viewport_px: 768 # default 1024;", "internal/uiaudit/custom_rules.go", "if t.TableClipMinViewportPx > 0 { return t.TableClipMinViewportPx } return 1024", "internal/uiaudit.TestDefaultAuditThresholds"},
		{"audit-ui", "max_controls_fold_ratio: 0.35 # default 0.42", "internal/uiaudit/custom_rules.go", "if t.MaxControlsFoldRatio > 0 { return t.MaxControlsFoldRatio } return 0.42", "internal/uiaudit.TestDefaultAuditThresholds"},
		{"temporal-testing", "`NoHorizontalOverflow(2)`", "framework/testkit/temporal/browser/properties.go", "NoHorizontalOverflow(2)", "framework/testkit/temporal/browser.TestGoFastrDefaultsLimits"},
		{"temporal-testing", "`BoundedEventListeners(3000)`", "framework/testkit/temporal/browser/properties.go", "BoundedEventListeners(3000)", "framework/testkit/temporal/browser.TestGoFastrDefaultsLimits"},
		{"temporal-testing", "`BoundedLiveDOMNodes(10000)`", "framework/testkit/temporal/browser/properties.go", "BoundedLiveDOMNodes(10000)", "framework/testkit/temporal/browser.TestGoFastrDefaultsLimits"},
	} {
		body, err := Get(c.page)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(squash(string(body)), c.says) {
			t.Errorf("%s.md no longer says %q", c.page, c.says)
		}
		src, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(c.file)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(squash(string(src)), c.code) {
			t.Errorf("%s.md says %q, but %s no longer has %q", c.page, c.says, c.file, c.code)
		}
		dir, name, _ := strings.Cut(c.test, ".")
		if !declaresTest(t, filepath.Join("..", "..", filepath.FromSlash(dir)), name) {
			t.Errorf("%s.md says %q, but %s has no %s", c.page, c.says, dir, name)
		}
	}
}

// declaresTest reports whether a test file in dir declares name.
func declaresTest(t *testing.T, dir, name string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(files, func(f string) bool {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(src), "\nfunc "+name+"(t *testing.T) {")
	})
}
