package docs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/sdk"
)

func readDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("content", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func readRepo(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func sectionAfter(t *testing.T, doc, anchor string, window int) string {
	t.Helper()
	i := strings.Index(doc, anchor)
	if i < 0 {
		t.Fatalf("%q anchor not found in doc", anchor)
	}
	return doc[i:min(i+window, len(doc))]
}

func TestAccessLogKeepsDefaultMiddleware(t *testing.T) {
	doc := mustGetDoc(t, "log")
	if strings.Contains(doc, "WithoutDefaultMiddleware()") || strings.Contains(doc, "middleware.LoggingFn(app.Logger)") {
		t.Fatal("log docs recommend disabling default middleware for a nonexistent duplicate access entry")
	}
}

func TestConfirmPageExampleEscapes(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "auth.md"), "To draw them some other way, implement `auth.Pages`", 2500)
	for _, bad := range []struct{ value, pattern string }{
		{"Email", `render.HTML("<p>Continue as "+d.Email+"?</p>")`},
		{"Token", "`+d.Token+`"},
	} {
		if strings.Contains(section, bad.pattern) {
			t.Fatalf("auth.md concatenates ConfirmPageData.%s into trusted render.HTML", bad.value)
		}
	}
}

func TestCronDocumentsDefaultErrorLog(t *testing.T) {
	doc := mustGetDoc(t, "cron")
	if strings.Contains(doc, "otherwise dropped") || !strings.Contains(doc, "otherwise logged to `slog.Default()`") {
		t.Fatal("cron docs must describe the default error logger")
	}
}

func TestCursorDocNamesBothDefaults(t *testing.T) {
	doc := strings.Join(strings.Fields(mustGetDoc(t, "cursor-pagination")), " ")
	listDefault, listMax := crud.ListLimits(0)
	for _, want := range []string{
		fmt.Sprintf("default to %d rows", listDefault),
		fmt.Sprintf("(%d when unset", listMax),
		fmt.Sprintf("`pagination.DefaultPageSize` is %d", pagination.DefaultPageSize),
		fmt.Sprintf("`pagination.MaxPageSize = %d`", pagination.MaxPageSize),
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("cursor-pagination.md does not say %q", want)
		}
	}
	if strings.Contains(doc, "DefaultPageSize = 20") {
		t.Error("cursor-pagination.md still calls DefaultPageSize 20")
	}
}

func TestDocsAvoidKnownWrongAPIs(t *testing.T) {
	banned := []struct{ bad, fix string }{
		{"app.Router.", "use app.Router().Method(...)"},
		{"Router.With(", "wrap handler: RequirePermission(perm)(h)"},
		{".HasRole(", "use slices.Contains(u.GetRoles(), role)"},
		{"Registry.Names()", "range over Registry.All()"},
		{`sched.Every("`, "use Register(CronJob{Spec: ...})"},
		{"migrate diff", "use migrate generate <name>"},
	}
	entries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read content dir: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, b := range banned {
			if strings.Contains(string(body), b.bad) {
				t.Errorf("%s contains known-wrong doc API %q — %s", e.Name(), b.bad, b.fix)
			}
		}
	}
}

func TestHealthDocsNameRootMiddleware(t *testing.T) {
	text := mustGetDoc(t, "health-checks")
	if strings.Contains(text, "sit ahead of") || strings.Contains(text, "mount\n  these endpoints before") || !strings.Contains(text, "root middleware chain") || !strings.Contains(text, "route groups") {
		t.Fatal("health probes run through root middleware")
	}
}

func TestMacSandboxDocumentsReadGaps(t *testing.T) {
	doc := mustGetDoc(t, "process-modules")
	for _, gap := range []string{"P2 (host secrets in temporary directories)", "P5 (host files such as `/etc/passwd`)"} {
		if !strings.Contains(doc, gap) {
			t.Errorf("macOS sandbox gaps omit %s", gap)
		}
	}
}

func TestMigrationsDocumentVarcharWidths(t *testing.T) {
	doc := mustGetDoc(t, "migrations")
	if strings.Contains(doc, "but NOT\nsize/precision changes") || !strings.Contains(doc, "compares character widths on Postgres") {
		t.Fatal("migrations must describe Postgres character-width detection separately")
	}
}

func TestOwnerDocsRequireExtractor(t *testing.T) {
	doc := mustGetDoc(t, "entity-declarations")
	for _, stale := range []string{"`OwnerField` is inert", "Without a registered extractor the field is inert"} {
		if strings.Contains(doc, stale) {
			t.Fatalf("owner docs incorrectly promise fail-open behavior: %s", stale)
		}
	}
	if strings.Count(doc, "401 until an owner extractor is registered") != 2 {
		t.Fatal("both owner passages must document fail-closed 401")
	}
}

func TestQueueDocumentsMemoryDeadLetterBrowsing(t *testing.T) {
	if !strings.Contains(mustGetDoc(t, "queue"), "| `Browsable` | Yes (dead-letter only) | Yes | Yes (dead-letter only) |") {
		t.Fatal("queue capability table must mark both MemoryQueue and RedisQueue as dead-letter-only")
	}
}

func TestAuthConfirmPageDocRendersCSRFField(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "auth.md"), "To draw them some other way, implement `auth.Pages`", 2500), "CSRFField") {
		t.Error("auth.md auth.Pages example missing CSRFField")
	}
}

func TestAuthCrossSiteGuardDocCoversTextPlain(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "auth.md"), "carry their own cross-site guard", 900), "text/plain") {
		t.Error("auth.md cross-site guard section omits text/plain")
	}
}

func TestAPIVersioningDocNamesRowIsolation(t *testing.T) {
	doc := readDoc(t, "api-versioning.md")
	if strings.Contains(doc, "four structural invariants") {
		t.Error(`api-versioning.md still says "four structural invariants"`)
	}
	for _, want := range []string{"MultiTenant", "OwnerField", "SoftDelete"} {
		if !strings.Contains(doc, want) {
			t.Errorf("api-versioning.md missing %s", want)
		}
	}
}

func TestRedirectDocCoversPatternOverExactScreen(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "ui-getting-started.md"), "Because redirects are consulted", 900)
	if !strings.Contains(section, "exact screen") && !strings.Contains(section, "literal path") {
		t.Errorf("ui-getting-started.md limits overlap panic to dynamic screens:\n%s", strings.TrimSpace(section))
	}
}

func TestSSEBrokerPrincipalDocumented(t *testing.T) {
	doc := readDoc(t, "live-dashboards.md")
	if !strings.Contains(doc, "SSEBrokerConfig") || !strings.Contains(doc, "Principal") {
		t.Error("live-dashboards.md missing SSEBrokerConfig or Principal")
	}
}

func TestSecurityDocStaticExportCSPCaveat(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "security.md"), "### Static exports", 900), "frame-ancestors") {
		t.Error("security.md Static exports section omits frame-ancestors caveat")
	}
}

func TestSecurityDocNoQueryCarvesOutTypedAPI(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "security.md"), "NoQuery", 1200)
	if strings.Contains(section, "every query surface refuses it") || !strings.Contains(section, "TypedQuery") {
		t.Error("security.md NoQuery section must carve out TypedQuery")
	}
}

func TestCoreUIArchitectureDocumentsTrustedRenderers(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "runtime-contract.md"), "core-ui/noderender", 1200)
	for _, want := range []string{"RenderTrustedNode", "RenderTrustedKind", "data-island", "data-action"} {
		if !strings.Contains(section, want) {
			t.Errorf("runtime-contract.md noderender bullet missing %s", want)
		}
	}
}

func TestHooksDocReadSurfacesIncludeTypedQuery(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "hooks-and-transactions.md"), "In-process reads", 600), "Find") {
		t.Error("hooks-and-transactions.md omits TypedQuery.Find/First")
	}
}

func TestStaticExportDocsNameMarkdownIndex(t *testing.T) {
	_, assets, found := strings.Cut(mustGetDoc(t, "static-export"), "**Assets & metadata:**")
	assets, _, _ = strings.Cut(assets, "\n")
	if !found || !strings.Contains(assets, "`/llm-pages.md`") || strings.Contains(assets, "`/llms.txt`") {
		t.Fatalf("generated asset list must name /llm-pages.md: %s", assets)
	}
}

func TestSDKStaticExportStagesDownloadURLs(t *testing.T) {
	doc := readDoc(t, "sdk.md")
	_, recipe, found := strings.Cut(sectionAfter(t, doc, "### Static export", 2000), "```sh\n")
	if !found {
		t.Fatal("static export needs a staging recipe")
	}
	recipe, _, _ = strings.Cut(recipe, "```")
	if !strings.Contains(doc, `"/docs/api/sdk": os.DirFS("gen/sdk/export")`) {
		t.Error("static builder must mount staged files under /docs/api/sdk")
	}
	t.Run("staging recipe", func(t *testing.T) { runSDKStagingRecipe(t, recipe) })
}

func runSDKStagingRecipe(t *testing.T, recipe string) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("staging recipe requires sh")
	}
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dist := filepath.Join(root, "gen/sdk/dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.zip": sdk.GoArtifact, sdk.JSArtifact: sdk.JSArtifact,
		sdk.JSTypesArtifact: sdk.JSTypesArtifact, sdk.ManifestFile: sdk.ManifestFile,
	}
	for _, source := range files {
		if err := os.WriteFile(filepath.Join(dist, source), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(shell, "-eu", "-c", recipe)
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("static SDK staging failed: %v\n%s", err, output)
	}
	for public, source := range files {
		if got, err := os.ReadFile(filepath.Join(root, "gen/sdk/export", public)); err != nil || string(got) != source {
			t.Errorf("staged %s = %q (%v), want %s", public, got, err, source)
		}
	}
}

func TestSDKDriftDocsDescribeMountLifetimeAndSchemaVersion(t *testing.T) {
	drift := strings.Join(strings.Fields(sectionAfter(t, readDoc(t, "sdk.md"), "### Drift detection", 800)), " ")
	for _, want := range []string{"first check per mount", "redeploy or remount", "`schemaVersion`", "`gofastrVersion`"} {
		if !strings.Contains(drift, want) {
			t.Errorf("SDK drift docs lack %q", want)
		}
	}
}

func TestAuthDocHashingClaimsMatchCode(t *testing.T) {
	doc := readDoc(t, "auth.md")
	if strings.Contains(doc, "framework/auth`") {
		t.Error("auth.md references nonexistent framework/auth package")
	}
	if strings.Contains(doc, "argon2") && !strings.Contains(readRepo(t, "battery/auth/password.go"), "Argon2Hasher") {
		t.Error("auth.md mentions argon2 without Argon2Hasher in battery/auth/password.go")
	}
	if _, err := os.Stat(filepath.Join("..", "auth")); err == nil {
		t.Error("framework/auth package exists; update gate and auth.md")
	}
}

func TestSecurityDocCORSAndTracingMatchCode(t *testing.T) {
	doc := readDoc(t, "security.md")
	for _, phantom := range []string{"AllowCredentials", "gofastr export", "Tracing(TracingConfig)"} {
		if strings.Contains(doc, phantom) {
			t.Errorf("security.md references nonexistent %q", phantom)
		}
	}
	if strings.Contains(readRepo(t, "core/middleware/cors.go"), "AllowCredentials") {
		t.Error("CORSConfig grew AllowCredentials; re-check gate")
	}
}

func TestSecurityDocUseDoesNotDisableDefaults(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "security.md"), "WithoutDefaultMiddleware()", 400)
	if strings.Contains(section, "app.Use(...)` before") && strings.Contains(section, "disables it") {
		t.Error("security.md claims app.Use disables default chain")
	}
}

func TestNotificationsDocFromOverrideRejected(t *testing.T) {
	code := readRepo(t, "battery/notify/email_channel.go")
	if !strings.Contains(code, `r.Extra["from"]`) || !strings.Contains(code, "not allowed") {
		t.Fatal("email_channel.go no longer rejects Extra[\"from\"]")
	}
	if !strings.Contains(sectionAfter(t, readDoc(t, "notifications.md"), `Extra["from"]`, 120), "rejected") {
		t.Error("notifications.md must state Extra[\"from\"] is rejected")
	}
}

func TestAgentReadyDocDoesNotHonorForwardedHost(t *testing.T) {
	if !declaresTest(t, filepath.Join("..", "..", "framework"), "TestSweepAgentsWellKnownIgnoresForwardedHost") {
		t.Fatal("the test pinning wellknown.go's X-Forwarded-Host policy is gone")
	}
	if !strings.Contains(strings.Join(strings.Fields(readDoc(t, "agent-ready.md")), " "), "X-Forwarded-Host` is deliberately **not**") {
		t.Error("agent-ready.md must state X-Forwarded-Host is not honored")
	}
}

func TestMigrationsDocNamesRealSeedLedger(t *testing.T) {
	if strings.Contains(readDoc(t, "migrations.md"), "`seed_ledger`") {
		t.Error("migrations.md names seed_ledger instead of _gofastr_seeded")
	}
}

func TestDocIndexHasNoAgentArtifacts(t *testing.T) {
	doc := readDoc(t, "README.md")
	for _, tell := range []string{"created by", "queue agent", "(page created"} {
		if strings.Contains(doc, tell) {
			t.Errorf("content/README.md embeds AI-authoring artifact %q", tell)
		}
	}
}

func TestWidgetsDocDoesNotTeachDeletedBuilderAPI(t *testing.T) {
	doc := readDoc(t, "widgets.md")
	for _, gone := range []string{"RPCWithSignal", "BootstrapMode", "Definition.Bootstrap"} {
		if strings.Contains(doc, gone) {
			t.Errorf("widgets.md still teaches deleted %q", gone)
		}
	}
	if strings.Contains(readRepo(t, "core-ui/widget/widget.go"), "func (b *Builder) RPCWithSignal") {
		t.Error("RPCWithSignal is back; restore widgets.md")
	}
}

func TestPresenceDocsUseTheSetters(t *testing.T) {
	for _, name := range []string{"presence.md", "live-dashboards.md"} {
		doc := readDoc(t, name)
		for _, assignment := range []string{"AuthorizeTopic = func", "OnPresenceChange = func"} {
			if strings.Contains(doc, assignment) {
				t.Errorf("%s assigns to removed field %q", name, assignment)
			}
		}
	}
	mgr := readRepo(t, "core-ui/island/manager.go")
	for _, setter := range []string{"func (m *Manager) SetAuthorizeTopic", "func (m *Manager) SetOnPresenceChange"} {
		if !strings.Contains(mgr, setter) {
			t.Errorf("missing %s", setter)
		}
	}
}

func TestSemanticDocStatesTheAuthRequirement(t *testing.T) {
	doc := readDoc(t, "semantic-search.md")
	for _, want := range []string{"WithAuthToken", "bearer token"} {
		if !strings.Contains(doc, want) {
			t.Errorf("semantic-search.md omits %q", want)
		}
	}
	if !strings.Contains(readRepo(t, "battery/semantic/routes.go"), `writeErr(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)`) {
		t.Error("semantic fail-closed path changed")
	}
}

func TestQueueDocDocumentsTheEmptySentinel(t *testing.T) {
	if !strings.Contains(readDoc(t, "queue.md"), "ErrRedisEmpty") {
		t.Error("queue.md omits ErrRedisEmpty")
	}
	if !strings.Contains(readRepo(t, "battery/queue/redis.go"), "ErrRedisEmpty") {
		t.Error("ErrRedisEmpty gone from battery/queue")
	}
}

func TestIsolationDocNamesTheRealConfigFile(t *testing.T) {
	if !strings.Contains(readDoc(t, "isolation.md"), "`gofastr.settings.yml`") {
		t.Error("isolation.md omits gofastr.settings.yml")
	}
	if !strings.Contains(readRepo(t, "core/settings/settings.go"), `FileName = "gofastr.settings.yml"`) {
		t.Error("settings filename changed")
	}
}

func TestQueryDSLDocUsesGroupedCursorPath(t *testing.T) {
	doc := readDoc(t, "query-dsl.md")
	if strings.Contains(doc, "EntityConfig.CursorFields") || !strings.Contains(doc, "EntityConfig.Pagination.CursorFields") {
		t.Error("query-dsl.md must use EntityConfig.Pagination.CursorFields")
	}
	if !strings.Contains(readRepo(t, "framework/entity/entity.go"), "CursorFields []string") {
		t.Error("PaginationConfig lost CursorFields")
	}
}

func TestDeployDocDotenvLoadIsUnconditional(t *testing.T) {
	doc := strings.Join(strings.Fields(readDoc(t, "deploy.md")), " ")
	for _, stale := range []string{"auto-loaded in development", "`.env.<APP_ENV>` in development"} {
		if strings.Contains(doc, stale) {
			t.Errorf("deploy.md still says %q", stale)
		}
	}
	for _, want := range []string{"every environment", "GOFASTR_DOTENV=off"} {
		if !strings.Contains(doc, want) {
			t.Errorf("deploy.md lacks %q", want)
		}
	}
	if !strings.Contains(readRepo(t, "framework/app.go"), `os.Getenv("GOFASTR_DOTENV") != "off"`) {
		t.Error("NewApp dotenv gate changed")
	}
}

func TestDeployDocNamesReleaseEnvironment(t *testing.T) {
	doc := readDoc(t, "deploy.md")
	if !strings.Contains(doc, "`/opt/<name>/current/env`") || !strings.Contains(doc, "`/opt/<name>/releases/<UTC-time>/env`") {
		t.Error("deploy.md must name release and current env paths")
	}
	if strings.Contains(doc, "`/etc/<name>/env` from `--env-file`") {
		t.Error("deploy.md still references legacy /etc/<name>/env destination")
	}
}

func TestAccessControlDocUsesTheRealWildcardPath(t *testing.T) {
	if strings.Contains(readDoc(t, "access-control.md"), "framework.Wildcard") {
		t.Error("access-control.md uses nonexistent framework.Wildcard")
	}
	if strings.Contains(readRepo(t, "framework/reexports_access.go"), "Wildcard") {
		t.Error("Wildcard is now re-exported on framework facade")
	}
}
