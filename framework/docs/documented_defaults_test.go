package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each default a guide quotes is the value the code assigns. A row fails when
// either side changes alone: correct the other side, then the row.
//
//gofastr:test-reads /battery/
//gofastr:test-reads /core/middleware/idempotency.go
//gofastr:test-reads /core-ui/island/presence_fanout.go
//gofastr:test-reads /core-ui/live/live.js
//gofastr:test-reads /framework/
//gofastr:test-reads /internal/telemetry/config.go
func TestDocumentedDefaultsMatchTheCode(t *testing.T) {
	space := regexp.MustCompile(`\s+`)
	squash := func(s string) string { return space.ReplaceAllString(s, " ") }
	for _, c := range []struct{ page, says, file, code string }{
		{"auth", "`auth.Argon2Hasher{}` (64 MiB, t=3, p=2)", "battery/auth/password.go", "if time == 0 { time = 3 } if memory == 0 { memory = 64 * 1024 } if threads == 0 { threads = 2 }"},
		{"auth", "`ChallengeTTL` (5m)", "battery/auth/passkey.go", "cfg.ChallengeTTL = 5 * time.Minute"},
		{"auth", "`MaxPerUser` (20,", "battery/auth/passkey.go", "cfg.MaxPerUser = 20"},
		{"auth", "`ReauthTTL` (5m)", "battery/auth/passkey.go", "cfg.ReauthTTL = 5 * time.Minute"},
		{"auth", "`ReauthMinAge` (1h)", "battery/auth/passkey.go", "case cfg.ReauthMinAge == 0: cfg.ReauthMinAge = time.Hour"},
		{"access-control", "30s default TTL", "framework/access/resolver.go", "defaultResolverTTL = 30 * time.Second"},
		{"access-control", "bounded to 100,000 keys", "framework/access/resolver.go", "maxResolverEntries = 100_000"},
		{"webhooks", "`Options.MaxAttempts` (default `6`)", "battery/webhook/webhook.go", "opts.MaxAttempts = 6"},
		{"webhooks", "(defaults: `30s`, `1m`, `5m`, `15m`, `1h`, `3h`)", "battery/webhook/webhook.go", "opts.Backoff = []time.Duration{ 30 * time.Second, 1 * time.Minute, 5 * time.Minute, 15 * time.Minute, 1 * time.Hour, 3 * time.Hour, }"},
		{"webhooks", "`MaxPerOwner` (default 10)", "battery/webhook/webhookapi/webhookapi.go", "cfg.MaxPerOwner = 10"},
		{"webhooks", "`MaxPerTenant` (default 25)", "battery/webhook/webhookapi/webhookapi.go", "cfg.MaxPerTenant = 25"},
		{"idempotency", "(100,000 entries, 1 MiB max per cached response, 24h TTL)", "core/middleware/idempotency.go", "const defaultMaxIdemEntries = 100_000"},
		{"idempotency", "24h TTL", "core/middleware/idempotency.go", "cfg.TTL = 24 * time.Hour"},
		{"idempotency", "`MaxResponseBytes` (default 1 MiB)", "core/middleware/idempotency.go", "cfg.MaxResponseBytes = 1 << 20"},
		{"idempotency", "`MaxBodyBytes` (default 1 MiB)", "core/middleware/idempotency.go", "cfg.MaxBodyBytes = 1 << 20"},
		{"email", "`DialTimeout` (default 10s)", "battery/email/smtp.go", "defaultSMTPDialTimeout = 10 * time.Second"},
		{"rtc", "`MaxPeers` defaults to `8`", "battery/rtc/rtc.go", "defaultMaxPeers = 8"},
		{"rtc", "`MaxSignalBytes` defaults to `48 KiB`", "battery/rtc/rtc.go", "defaultMaxSignalBytes = 48 * 1024"},
		{"telemetry", "default: 14 days", "internal/telemetry/config.go", "DefaultRetention = 14 * 24 * time.Hour"},
		{"telemetry", "default: 5% of ordinary traces", "internal/telemetry/config.go", "DefaultSampleRate = 0.05"},
		{"telemetry", "`MaxDiskBytes` (default 5 GiB)", "internal/telemetry/config.go", "DefaultMaxDiskBytes = 5 << 30"},
		{"telemetry", "`MaxMemoryBytes` (default 32 MiB)", "internal/telemetry/config.go", "DefaultMaxMemoryBytes = 32 << 20"},
		{"telemetry", "checks `Config.Alerts` every 15s", "battery/telemetry/alerts.go", "const alertEvery = 15 * time.Second"},
		{"semantic-search", "10 failures in 15 minutes trigger a 30-minute lockout", "battery/semantic/routes.go", "authFailMaxAttempts = 10 authFailWindow = 15 * time.Minute authFailBlockDuration = 30 * time.Minute"},
		{"relay", "30s request budget", "battery/relay/proxy.go", "const requestDeadline = 30 * time.Second"},
		{"cache", "max response size (default 8 MiB)", "battery/cache/middleware.go", "const DefaultMaxCacheableBytes = 8 << 20"},
		{"observability", "with 5s deadline", "framework/health.go", "const defaultReadinessTimeout = 5 * time.Second"},
		{"deploy", "`framework.WithReadinessDrain`, default 5s", "framework/health.go", "const productionReadinessDrain = 5 * time.Second"},
		{"deploy", "`AppConfig.ShutdownTimeout` (default 15s", "framework/app.go", "const defaultShutdownTimeout = 15 * time.Second"},
		{"data-export", "`WithExportPageSize`, default 1000", "framework/export_data.go", "cfg.pageSize = 1000"},
		{"data-export", "at startup and once an hour", "framework/erase_retention.go", "const retentionSweepEvery = time.Hour"},
		{"presence", "after ~45 seconds (3× heartbeat)", "core-ui/island/presence_fanout.go", "defaultPresenceHeartbeat = 15 * time.Second defaultPresenceTTL = 45 * time.Second"},
		{"live-data", "| Envelope sent per transaction | 64 KiB", "framework/internal/livehub/hub.go", "MaxEnvelope = 64 << 10"},
		{"live-data", "| Sync and mutation body | 64 KiB", "framework/internal/livehub/hub.go", "MaxSyncBody = 64 << 10"},
		{"live-data", "most 30 KiB of it", "core-ui/live/live.js", "BUD = 60 << 10, RB = BUD >> 1"},
		{"runtime-contract", "1024 in all and 30 KiB of them", "core-ui/live/live.js", "BUD = 60 << 10, RB = BUD >> 1"},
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
	}
}
