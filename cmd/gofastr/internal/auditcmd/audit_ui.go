package auditcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func runAuditUI(args []string) {
	opts := parseUIArgs(args)
	if opts.help {
		printAuditUIHelp()
		cli.OsExit(0)
	}
	if opts.badFlag != "" {
		cli.Fprintf(os.Stderr, "audit ui: unknown flag %s\n", opts.badFlag)
		cli.OsExit(2)
	}
	if opts.missingValue != "" {
		cli.Fprintf(os.Stderr, "audit ui: %v\n", cli.NeedsValue(opts.missingValue))
		cli.OsExit(2)
	}
	if (opts.email == "") != (opts.password == "") {
		fmt.Fprintln(os.Stderr, "audit ui: --email and --password must be provided together")
		cli.OsExit(2)
	}
	if opts.baseURL == "" && opts.dir == "" {
		fmt.Fprintln(os.Stderr, "audit ui: pass --url <http://...> or --dir <project-dir> of a running gofastr dev app")
		cli.OsExit(2)
	}
	if opts.baseURL != "" {
		base, err := url.Parse(opts.baseURL)
		if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") {
			fmt.Fprintln(os.Stderr, "audit ui: --url must be an absolute HTTP or HTTPS URL")
			cli.OsExit(2)
		}
	}

	var password string
	if opts.password != "" {
		password = resolveAuditPassword(opts.password)
		if password == "" {
			fmt.Fprintln(os.Stderr, "audit ui: --password requires a non-empty secret")
			cli.OsExit(2)
		}
	}

	viewports, err := parseViewportList(opts.viewports)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit ui: %v\n", err)
		cli.OsExit(2)
	}
	schemes := opts.schemes
	if len(schemes) == 0 {
		schemes = []string{"light"}
	}

	// Wire optional Pass 2 lazy GGUF model if installed or explicitly specified.
	var localNeural uiaudit.NeuralAuditor
	if modelPath := auditgguf.ResolveModelPath(opts.model); modelPath != "" {
		localNeural = auditgguf.NewLazyAuditor(modelPath)
	}

	// Wire optional Tier 2 BYO-LLM escalation for flagged/ESCALATE nodes.
	var byoLLM uiaudit.NeuralAuditor
	llmCfg := uiaudit.ResolveLLMConfig(opts.llmURL, opts.llmModel, opts.llmProvider, opts.llmKeyEnv, opts.llmImages)
	if llmCfg.Enabled() {
		byoLLM = uiaudit.NewBYOLLMAuditor(llmCfg)
	}

	// Wire optional Tier 1b local vision embedding sidecar (--vision-url / GOFASTR_AUDIT_VISION_URL)
	// paired with a trained Bradley-Terry linear head (--vision-head / GOFASTR_AUDIT_VISION_HEAD).
	var visionEmbedder uiaudit.VisionEmbedder
	var visionProbe *uiaudit.VisionLinearProbe
	vCfg := uiaudit.ResolveVisionConfig(opts.visionURL, opts.visionModel)
	if vCfg.Enabled() {
		headPath := uiaudit.ResolveVisionHeadPath(opts.visionHead)
		if headPath == "" {
			cli.Fprintf(os.Stderr, "audit ui: --vision-url requires --vision-head <weights.json> (or GOFASTR_AUDIT_VISION_HEAD) so vision embeddings can be scored\n")
			cli.OsExit(2)
		}
		vp, verr := uiaudit.LoadVisionLinearProbe(headPath)
		if verr != nil {
			cli.Fprintf(os.Stderr, "audit ui: %v\n", verr)
			cli.OsExit(2)
		}
		visionEmbedder = uiaudit.NewHTTPVisionEmbedder(vCfg)
		visionProbe = vp
	}

	// Load user-defined custom UI rules (--rules <file> or project gofastr.settings.yml `ui_audit:`).
	var ruleSet *uiaudit.RuleSetConfig
	if opts.rules != "" {
		rs, rerr := uiaudit.LoadRuleSetFile(opts.rules)
		if rerr != nil {
			cli.Fprintf(os.Stderr, "audit ui: %v\n", rerr)
			cli.OsExit(1)
		}
		ruleSet = rs
	} else {
		rs, _, rerr := uiaudit.LoadRuleSetFromProject(opts.dir)
		if rerr != nil {
			cli.Fprintf(os.Stderr, "audit ui: %v\n", rerr)
			cli.OsExit(1)
		}
		ruleSet = rs
	}

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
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
		DisableS1:         strings.EqualFold(opts.model, "off"),
		BYOLLM:            byoLLM,
		BaselinePath:      opts.baseline,
		WriteBaselinePath: opts.writeBaseline,
		RuleSet:           ruleSet,
		DisableTaste:      opts.noTaste,
		TasteProfileSpec:  opts.tasteProfile,
		VisionEmbedder:    visionEmbedder,
		VisionProbe:       visionProbe,
	})
	if err != nil {
		cli.Fprintf(os.Stderr, "audit ui: %v\n", err)
		cli.OsExit(1)
	}

	if opts.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(graph); err != nil {
			cli.Fprintf(os.Stderr, "audit ui: encode json: %v\n", err)
			cli.OsExit(1)
		}
	} else {
		cli.Print(uiaudit.FormatReport(graph))
	}

	if graph.HasBlockingFailures() {
		cli.OsExit(1)
	}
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
	firstErr := func() bool { return out.badFlag == "" && out.missingValue == "" }
	missing := func(flag string) {
		if firstErr() {
			out.missingValue = flag
		}
	}
	stringFlags := map[string]*string{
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
	}
	listFlags := map[string]*[]string{
		"--pages":     &out.pages,
		"--viewports": &out.viewports,
		"--schemes":   &out.schemes,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if _, isStr := stringFlags[arg]; isStr {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missing(arg)
				continue
			}
			arg = arg + "=" + args[i+1]
			i++
		} else if _, isList := listFlags[arg]; isList {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missing(arg)
				continue
			}
			arg = arg + "=" + args[i+1]
			i++
		}
		if name, val, ok := strings.Cut(arg, "="); ok {
			if dst := stringFlags[name]; dst != nil {
				if *dst = val; val == "" {
					missing(name)
				}
				continue
			}
			if dst := listFlags[name]; dst != nil {
				before := len(*dst)
				for _, item := range strings.Split(val, ",") {
					if item = strings.TrimSpace(item); item != "" {
						*dst = append(*dst, item)
					}
				}
				if len(*dst) == before {
					missing(name)
				}
				continue
			}
		}
		switch arg {
		case "--help", "-h":
			out.help = true
		case "--a11y":
			out.a11y = true
		case "--probe-mutations":
			out.probeMutations = true
		case "--llm-images":
			out.llmImages = true
		case "--no-taste":
			out.noTaste = true
		case "--json":
			out.jsonOut = true
		default:
			if firstErr() {
				out.badFlag = arg
			}
		}
	}
	return out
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
		k := strings.ToLower(strings.TrimSpace(n))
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
