package auditcmd

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func runAuditUI(args []string) {
	opts := parseUIArgs(args)
	validateUIArgs(opts)

	graph, err := uiaudit.Run(context.Background(), buildUIRunConfig(opts))
	if err != nil {
		auditFail(1, "audit ui: %v", err)
	}

	if opts.jsonOut {
		encodeJSONStdout(graph)
	} else {
		cli.Print(uiaudit.FormatReport(graph))
	}

	if graph.HasBlockingFailures() {
		cli.OsExit(1)
	}
}

func validateUIArgs(opts uiArgs) {
	if opts.help {
		printAuditUIHelp()
		cli.OsExit(0)
	}
	if opts.badFlag != "" {
		auditFail(2, "audit ui: unknown flag %s", opts.badFlag)
	}
	if opts.missingValue != "" {
		auditFail(2, "audit ui: %v", cli.NeedsValue(opts.missingValue))
	}
	if (opts.email == "") != (opts.password == "") {
		auditFail(2, "audit ui: --email and --password must be provided together")
	}
	if opts.asUser != "" && opts.dir == "" {
		auditFail(2, "audit ui: --as requires --dir <project-dir>")
	}
	if opts.baseURL == "" && opts.dir == "" {
		auditFail(2, "audit ui: pass --url <http://...> or --dir <project-dir> of a running gofastr dev app")
	}
	if opts.baseURL != "" {
		validateHTTPBaseURL(opts.baseURL)
	}
}

func validateHTTPBaseURL(raw string) {
	base, err := url.Parse(raw)
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") {
		auditFail(2, "audit ui: --url must be an absolute HTTP or HTTPS URL")
	}
}

func buildUIRunConfig(opts uiArgs) uiaudit.RunConfig {
	password := resolveUIPassword(opts.password)
	viewports, err := parseViewportList(opts.viewports)
	if err != nil {
		auditFail(2, "audit ui: %v", err)
	}
	schemes, err := parseSchemeList(opts.schemes)
	if err != nil {
		auditFail(2, "audit ui: %v", err)
	}

	var localNeural uiaudit.NeuralAuditor
	if modelPath := auditgguf.ResolveModelPath(opts.model); modelPath != "" {
		localNeural = auditgguf.NewLazyAuditor(modelPath)
	} else if isExplicitModelPath(opts.model) {
		auditFail(2, "audit ui: --model %q not found or unreadable", opts.model)
	}

	// Wire optional Tier 2 BYO-LLM escalation for flagged/ESCALATE nodes.
	var byoLLM uiaudit.NeuralAuditor
	llmCfg := uiaudit.ResolveLLMConfig(opts.llmURL, opts.llmModel, opts.llmProvider, opts.llmKeyEnv, opts.llmImages)
	if err := llmCfg.Validate(); err != nil {
		auditFail(2, "audit ui: %v", err)
	}
	if llmCfg.Enabled() {
		byoLLM = uiaudit.NewBYOLLMAuditor(llmCfg)
	}

	visionEmbedder, visionProbe := resolveUIVision(opts)
	ruleSet := loadUIRuleSet(opts)

	return uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL:    opts.baseURL,
			ProjectDir: opts.dir,
			AsUser:     opts.asUser,
			Pages:      opts.pages,
		},
		Viewports:         viewports,
		Schemes:           schemes,
		Email:             opts.email,
		Password:          password,
		IncludeA11y:       opts.a11y,
		ProbeMutations:    opts.probeMutations,
		ScreenshotDir:     opts.screenshots,
		LocalNeural:       localNeural,
		DisableS1:         isDisabledModelSpec(opts.model),
		BYOLLM:            byoLLM,
		BaselinePath:      opts.baseline,
		WriteBaselinePath: opts.writeBaseline,
		RuleSet:           ruleSet,
		DisableTaste:      opts.noTaste,
		TasteProfileSpec:  opts.tasteProfile,
		VisionEmbedder:    visionEmbedder,
		VisionProbe:       visionProbe,
	}
}

func resolveUIPassword(raw string) string {
	if raw == "" {
		return ""
	}
	password := resolveAuditPassword(raw)
	if password == "" {
		auditFail(2, "audit ui: --password requires a non-empty secret")
	}
	return password
}

// resolveUIVision wires the optional Tier 1b local vision embedding sidecar
// (--vision-url / GOFASTR_AUDIT_VISION_URL) paired with a trained Bradley-Terry
// linear head (--vision-head / GOFASTR_AUDIT_VISION_HEAD).
func resolveUIVision(opts uiArgs) (uiaudit.VisionEmbedder, *uiaudit.VisionLinearProbe) {
	vCfg := uiaudit.ResolveVisionConfig(opts.visionURL, opts.visionModel)
	if !vCfg.Enabled() {
		if opts.visionHead != "" {
			auditFail(2, "audit ui: --vision-head requires --vision-url (or GOFASTR_AUDIT_VISION_URL)")
		}
		return nil, nil
	}
	headPath := uiaudit.ResolveVisionHeadPath(opts.visionHead)
	if headPath == "" {
		auditFail(2, "audit ui: --vision-url requires --vision-head <weights.json> (or GOFASTR_AUDIT_VISION_HEAD) so vision embeddings can be scored")
	}
	vp, verr := uiaudit.LoadVisionLinearProbe(headPath)
	if verr != nil {
		auditFail(2, "audit ui: %v", verr)
	}
	return uiaudit.NewHTTPVisionEmbedder(vCfg), vp
}

// loadUIRuleSet loads user-defined custom UI rules (--rules <file> or project
// gofastr.settings.yml `ui_audit:`).
func loadUIRuleSet(opts uiArgs) *uiaudit.RuleSetConfig {
	if opts.rules != "" {
		rs, rerr := uiaudit.LoadRuleSetFile(opts.rules)
		if rerr != nil {
			auditFail(1, "audit ui: %v", rerr)
		}
		return rs
	}
	rs, _, rerr := uiaudit.LoadRuleSetFromProject(opts.dir)
	if rerr != nil {
		auditFail(1, "audit ui: %v", rerr)
	}
	return rs
}

func printAuditUIHelp() {
	fmt.Println("Usage: gofastr audit ui [--url <base> | --dir <project>] [flags]")
	fmt.Println()
	fmt.Println("Runs GoFastr's 3-tier UI/UX layout, interaction, and taste auditor against a live app:")
	fmt.Println("  Tier 0:   Deterministic introspection + Chrome geometry probes (horizontal overflow,")
	fmt.Println("            layout shift on validation/feedback, sidebar scroll-out, visual hierarchy,")
	fmt.Println("            orphan wraps, mobile touch targets, iOS zoom, custom rules, optional axe-core)")
	fmt.Println("  Tier 0.5: Deterministic DOM + OKLab/APCA + PNG pixel taste engine (advisory by default)")
	fmt.Println("  Tier 1:   Pure-Go Bradley-Terry taste ranker + lazy GGUF local S1 layout model")
	fmt.Println("  Tier 2:   Optional BYO-LLM escalation & composite contact-sheet critic ONLY on ESCALATE")
	fmt.Println()
	fmt.Println("Flags:")
	fmt.Println("  --url <base>               Base HTTP/HTTPS URL of the running app")
	fmt.Println("  --dir <path>               Project directory running `gofastr dev` (auto-reads URL & MCP key)")
	fmt.Println("  --pages </a,/b>            Comma-separated routes (default: MCP app_pages -> /sitemap.xml)")
	fmt.Println("  --as <user>                Sign in via dev_session MCP tool (requires --dir)")
	fmt.Println("  --email <e> --password -   Authenticate via /login (reads password from env/stdin)")
	fmt.Println("  --viewports <list>         Comma-separated: desktop,tablet,mobile,narrow (default: all 4)")
	fmt.Println("  --schemes <list>           Comma-separated: light,dark (default: light)")
	fmt.Println("  --a11y                     Also run axe-core accessibility scan on each page")
	fmt.Println("  --probe-mutations          Also probe valid form submissions (local/dev only)")
	fmt.Println("  --rules <file>             Load custom UI rules YAML (default: `ui_audit:` in gofastr.settings.yml)")
	fmt.Println("  --taste-profile <name|yml> Preset (default-product, swiss-editorial, dense-terminal, warm-tactile, brutal) or YAML file")
	fmt.Println("  --no-taste                 Disable Tier 0.5/1a advisory taste scoring")
	fmt.Println("  --model <spec>             auto|gguf|local|off|<path.gguf> (default: auto)")
	fmt.Println("  --vision-url <url>         Optional local vision embedding endpoint (or GOFASTR_AUDIT_VISION_URL)")
	fmt.Println("  --vision-model <name>      Optional vision embedding model name (default: siglip-base)")
	fmt.Println("  --vision-head <file.json>  Trained VisionLinearProbe JSON weights required with --vision-url (or GOFASTR_AUDIT_VISION_HEAD)")
	fmt.Println("  --llm-url <url>            Optional BYO-LLM endpoint (or GOFASTR_AUDIT_LLM_URL)")
	fmt.Println("  --llm-model <name>         Optional BYO-LLM model (or GOFASTR_AUDIT_LLM_MODEL)")
	fmt.Println("  --llm-provider <kind>      openai|anthropic (default: inferred from URL)")
	fmt.Println("  --llm-key-env <VAR>        Env var holding BYO-LLM API key (default: GOFASTR_AUDIT_LLM_API_KEY)")
	fmt.Println("  --llm-images               Attach viewport PNG screenshots to BYO-LLM escalations")
	fmt.Println("  --baseline <file>          Waive findings matching a hash-pinned baseline JSON file")
	fmt.Println("  --write-baseline <file>    Write current findings to a baseline JSON file")
	fmt.Println("  --screenshots <dir>        Save viewport PNG screenshots into <dir>")
	fmt.Println("  --json                     Print full AuditGraph JSON to stdout")
}

type uiArgs struct {
	baseURL, dir, asUser, email, password string
	model, rules, tasteProfile            string
	visionURL, visionModel, visionHead    string
	llmURL, llmModel, llmProvider         string
	llmKeyEnv                             string
	baseline, writeBaseline, screenshots  string
	pages, viewports, schemes             []string
	a11y, probeMutations, llmImages       bool
	noTaste                               bool
	jsonOut, help                         bool
	badFlag, missingValue                 string
}

func parseUIArgs(args []string) uiArgs {
	out := uiArgs{}
	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{
			"--url":            &out.baseURL,
			"--dir":            &out.dir,
			"--as":             &out.asUser,
			"--email":          &out.email,
			"--password":       &out.password,
			"--model":          &out.model,
			"--rules":          &out.rules,
			"--taste-profile":  &out.tasteProfile,
			"--vision-url":     &out.visionURL,
			"--vision-model":   &out.visionModel,
			"--vision-head":    &out.visionHead,
			"--llm-url":        &out.llmURL,
			"--llm-model":      &out.llmModel,
			"--llm-provider":   &out.llmProvider,
			"--llm-key-env":    &out.llmKeyEnv,
			"--baseline":       &out.baseline,
			"--write-baseline": &out.writeBaseline,
			"--screenshots":    &out.screenshots,
		},
		lists: map[string]*[]string{
			"--pages":     &out.pages,
			"--viewports": &out.viewports,
			"--schemes":   &out.schemes,
		},
		bools: map[string]*bool{
			"--help":            &out.help,
			"-h":                &out.help,
			"--a11y":            &out.a11y,
			"--probe-mutations": &out.probeMutations,
			"--llm-images":      &out.llmImages,
			"--no-taste":        &out.noTaste,
			"--json":            &out.jsonOut,
		},
	})
	out.badFlag = res.badFlag
	out.missingValue = res.missingValue
	return out
}

type flagParseSpec struct {
	strings map[string]*string
	lists   map[string]*[]string
	bools   map[string]*bool
}

type flagParseResult struct {
	badFlag      string
	missingValue string
}

func (r *flagParseResult) setBad(flag string) {
	if r.badFlag == "" && r.missingValue == "" {
		r.badFlag = flag
	}
}

func (r *flagParseResult) setMissing(flag string) {
	if r.badFlag == "" && r.missingValue == "" {
		r.missingValue = flag
	}
}

func parseAuditFlags(args []string, spec flagParseSpec) flagParseResult {
	var res flagParseResult
	for i := 0; i < len(args); i++ {
		arg, consumed, missing := expandFlagToken(args, i, spec)
		if missing {
			res.setMissing(args[i])
			continue
		}
		i += consumed
		applyFlagToken(arg, spec, &res)
	}
	return res
}

func expandFlagToken(args []string, i int, spec flagParseSpec) (string, int, bool) {
	arg := args[i]
	if spec.strings[arg] == nil && spec.lists[arg] == nil {
		return arg, 0, false
	}
	if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
		return arg, 0, true
	}
	return arg + "=" + args[i+1], 1, false
}

func applyFlagToken(arg string, spec flagParseSpec, res *flagParseResult) {
	if name, val, ok := strings.Cut(arg, "="); ok {
		if applyKeyValueFlag(name, val, spec, res) {
			return
		}
	}
	if dst := spec.bools[arg]; dst != nil {
		*dst = true
		return
	}
	res.setBad(arg)
}

func applyKeyValueFlag(name, val string, spec flagParseSpec, res *flagParseResult) bool {
	if dst := spec.strings[name]; dst != nil {
		*dst = val
		if val == "" {
			res.setMissing(name)
		}
		return true
	}
	if dst := spec.lists[name]; dst != nil {
		appendListItems(dst, val, name, res)
		return true
	}
	return false
}

func appendListItems(dst *[]string, val, name string, res *flagParseResult) {
	before := len(*dst)
	for _, item := range strings.Split(val, ",") {
		if item = strings.TrimSpace(item); item != "" {
			*dst = append(*dst, item)
		}
	}
	if len(*dst) == before {
		res.setMissing(name)
	}
}

func parseViewportList(names []string) ([]uiaudit.ViewportSpec, error) {
	if len(names) == 0 {
		return uiaudit.DefaultViewports(), nil
	}
	byName := map[string]uiaudit.ViewportSpec{
		"desktop": {Name: "desktop", Width: 1280, Height: 900, Mobile: false},
		"mobile":  {Name: "mobile", Width: 390, Height: 844, Mobile: true},
		"narrow":  {Name: "narrow", Width: 320, Height: 568, Mobile: true},
		"tablet":  {Name: "tablet", Width: 768, Height: 1024, Mobile: true},
	}
	var out []uiaudit.ViewportSpec
	seen := map[string]bool{}
	for _, n := range names {
		k, okASCII := asciiLower(strings.TrimSpace(n))
		if !okASCII {
			return nil, fmt.Errorf("unknown viewport %q (want desktop, mobile, narrow, or tablet)", n)
		}
		vp, ok := byName[k]
		if !ok {
			return nil, fmt.Errorf("unknown viewport %q (want desktop, mobile, narrow, or tablet)", n)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, vp)
		}
	}
	return out, nil
}

func parseSchemeList(names []string) ([]string, error) {
	if len(names) == 0 {
		return []string{"light"}, nil
	}
	var out []string
	for _, n := range names {
		scheme, ok := asciiLower(strings.TrimSpace(n))
		if !ok || (scheme != "light" && scheme != "dark") {
			return nil, fmt.Errorf("unknown color scheme %q (want light or dark)", n)
		}
		if !slices.Contains(out, scheme) {
			out = append(out, scheme)
		}
	}
	return out, nil
}

func asciiLower(s string) (string, bool) {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return "", false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b), true
}
