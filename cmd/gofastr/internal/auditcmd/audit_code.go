package auditcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func runAuditCode(args []string) {
	if len(args) > 0 && args[0] == "recipes" {
		runAuditCodeRecipes(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "hook" {
		runAuditCodeHook(os.Stdin, os.Stdout, ".")
		return
	}
	opts := parseCodeArgs(args)
	if opts.help {
		printAuditCodeHelp()
		cli.OsExit(0)
	}
	if opts.badFlag != "" {
		cli.Fprintf(os.Stderr, "audit code: unknown flag %s\n", opts.badFlag)
		cli.OsExit(2)
	}
	if opts.missingValue != "" {
		cli.Fprintf(os.Stderr, "audit code: %v\n", cli.NeedsValue(opts.missingValue))
		cli.OsExit(2)
	}
	dir := opts.dir
	if dir == "" {
		dir = "."
	}

	var neuralAud codeaudit.NeuralCodeAuditor
	if !opts.noS1 {
		if modelPath := auditgguf.ResolveCodeModelPath(opts.model); modelPath != "" {
			neuralAud = auditgguf.NewLazyCodeAuditor(modelPath)
		}
	}

	graph, err := codeaudit.Run(context.Background(), codeaudit.RunConfig{
		Root:          dir,
		Strict:        opts.strict,
		DisableS1:     opts.noS1,
		RulesFile:     opts.rules,
		Promote:       opts.promote,
		Demote:        opts.demote,
		NeuralAuditor: neuralAud,
		BYOLLM:        codeaudit.ResolveBYOLLMConfig(opts.llmURL, opts.llmModel, opts.llmKeyEnv),
	})
	if err != nil {
		cli.Fprintf(os.Stderr, "audit code: %v\n", err)
		cli.OsExit(1)
	}

	if opts.jsonOut {
		encodeJSONStdout(graph)
	} else {
		cli.Print(codeaudit.FormatReport(graph))
	}

	if (opts.failOnVerify || opts.strict) && graph.HasBlockingFailures() {
		cli.OsExit(1)
	}
}

func runAuditCodeRecipes(args []string) {
	var query string
	var jsonOut, help bool
	var badFlag string
	for _, arg := range args {
		switch arg {
		case "--help", "-h":
			help = true
		case "--json":
			jsonOut = true
		default:
			if strings.HasPrefix(arg, "-") {
				if badFlag == "" {
					badFlag = arg
				}
			} else if query == "" {
				query = arg
			} else {
				query += " " + arg
			}
		}
	}
	if help {
		fmt.Println("Usage: gofastr audit code recipes [topic] [--json]")
		fmt.Println()
		fmt.Println("Lists canonical GoFastr recipes (screens-layout, auth, multi-tenant, entities-crud,")
		fmt.Println("middleware, ui-components, testing-hygiene, batteries) so you pick the right")
		fmt.Println("framework primitive BEFORE writing code.")
		cli.OsExit(0)
	}
	if badFlag != "" {
		cli.Fprintf(os.Stderr, "audit code recipes: unknown flag %s\n", badFlag)
		cli.OsExit(2)
	}
	recipes := codeaudit.MatchRecipes(query)
	if jsonOut {
		encodeJSONStdout(recipes)
		return
	}
	for _, r := range recipes {
		cli.Printf("=== %s (%s) ===\n", r.Title, r.ID)
		cli.Printf("  Packages: %s\n", strings.Join(r.Packages, ", "))
		cli.Printf("  Use when: %s\n", r.WhenToUse)
		cli.Printf("  Avoid:    %s\n", r.Avoid)
		if len(r.ContractIDs) > 0 {
			cli.Printf("  Rules:    %s\n", strings.Join(r.ContractIDs, ", "))
		}
		cli.Printf("  Snippet:\n")
		for _, ln := range strings.Split(r.Snippet, "\n") {
			cli.Printf("    %s\n", ln)
		}
		fmt.Println()
	}
}

type auditHookPayload struct {
	primitives.HookEvent
	ToolInput struct {
		FilePath   string `json:"file_path"`
		TargetFile string `json:"TargetFile"`
		Path       string `json:"path"`
	} `json:"tool_input"`
}

// runAuditCodeHook handles PostToolUse hooks from Claude Code, Codex, and Antigravity.
// It inspects only edited non-test .go files and emits compact non-blocking recipe/hygiene
// nudges (always exiting 0 with zero noise when the edited file is clean).
func runAuditCodeHook(stdin io.Reader, stdout io.Writer, fallbackRoot string) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	var payload auditHookPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	edited := strings.TrimSpace(payload.ToolInput.FilePath)
	if edited == "" {
		edited = strings.TrimSpace(payload.ToolInput.TargetFile)
	}
	if edited == "" {
		edited = strings.TrimSpace(payload.ToolInput.Path)
	}
	if edited == "" || !strings.HasSuffix(edited, ".go") || strings.HasSuffix(edited, "_test.go") {
		_ = primitives.WriteHookOutput(stdout, payload.HookEvent, "")
		return
	}
	root := fallbackRoot
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return
	}
	absEdited := edited
	if !filepath.IsAbs(absEdited) {
		absEdited = filepath.Join(absRoot, absEdited)
	}
	relEdited, err := filepath.Rel(absRoot, absEdited)
	if err != nil || strings.HasPrefix(relEdited, "..") {
		_ = primitives.WriteHookOutput(stdout, payload.HookEvent, "")
		return
	}
	relEdited = filepath.ToSlash(relEdited)

	graph, err := codeaudit.Run(context.Background(), codeaudit.RunConfig{Root: absRoot})
	if err != nil {
		return
	}
	var notes []string
	collect := func(list []codeaudit.CodeFinding, label string) {
		for _, f := range list {
			if filepath.ToSlash(f.File) != relEdited {
				continue
			}
			line := fmt.Sprintf("- [%s %s] %s:%d: %s", label, f.RuleID, f.File, f.Line, f.Summary)
			if f.RecipeID != "" {
				line += fmt.Sprintf(" (recipe: %s — run `gofastr audit code recipes %s`)", f.RecipeID, f.RecipeID)
			}
			notes = append(notes, line)
		}
	}
	collect(graph.VerifyFindings, "verify")
	collect(graph.AuditFindings, "audit")

	if len(notes) == 0 {
		_ = primitives.WriteHookOutput(stdout, payload.HookEvent, "")
		return
	}
	if len(notes) > 6 {
		notes = append(notes[:6], fmt.Sprintf("- ... and %d more (run `gofastr audit code`)", len(notes)-6))
	}
	msg := "GoFastr recipe & hygiene check on " + relEdited + ":\n" + strings.Join(notes, "\n")
	_ = primitives.WriteHookOutput(stdout, payload.HookEvent, msg)
}

func printAuditCodeHelp() {
	fmt.Println("Usage: gofastr audit code [recipes [topic]] [flags]")
	fmt.Println()
	fmt.Println("Runs GoFastr's 3-tier recipe-nudge and app-hygiene auditor against a project:")
	fmt.Println("  - Shares the exact AST contract engine with `gofastr verify` (zero duplicate rules)")
	fmt.Println("  - Separates blocking contract errors (`verify` lane) from optional best practices")
	fmt.Println("    and recipe nudges (`audit code` advisory lane, exit 0 by default)")
	fmt.Println("  - Move any rule between `audit code` and `verify` via gofastr.settings.yml")
	fmt.Println("    (`contracts.rules.<ID>: error|advisory` or `code_audit.promote`/`demote`)")
	fmt.Println("  - Adds built-in zero-download Local S1 triage for borderline unguarded GET routes,")
	fmt.Println("    UI-kit under-use, and multi-tenant SQL boundaries (+ optional BYO-LLM on ESCALATE)")
	fmt.Println()
	fmt.Println("Flags:")
	fmt.Println("  --dir <path>             Project root directory (default: .)")
	fmt.Println("  --rules <file>           Load custom code_audit YAML (default: `code_audit:` in gofastr.settings.yml)")
	fmt.Println("  --promote <ID,...>       Temporarily promote advisory rule(s) into the blocking verify lane")
	fmt.Println("  --demote <ID,...>        Temporarily demote verify rule(s) into the advisory audit lane")
	fmt.Println("  --fail-on-verify         Exit 1 if any blocking verify-lane findings exist")
	fmt.Println("  --strict                 Treat warn-level rules as blocking and exit 1 on blocking findings")
	fmt.Println("  --no-s1                  Disable Tier 1 calibrated Local S1 semantic triage")
	fmt.Println("  --model <auto|gguf|off|path>  Pass 2 local model (default: auto = instant calibrated S1; gguf or path = pure-Go GGUF)")
	fmt.Println("  --llm-url <url>          Optional Tier 2 BYO-LLM endpoint for ESCALATE items only")
	fmt.Println("  --llm-model <name>       Optional Tier 2 BYO-LLM model name")
	fmt.Println("  --llm-key-env <VAR>      Env var holding BYO-LLM API key (default: GOFASTR_AUDIT_LLM_API_KEY)")
	fmt.Println("  --json                   Print full CodeGraph JSON to stdout")
}

type codeArgs struct {
	dir, rules, model           string
	llmURL, llmModel, llmKeyEnv string
	promote, demote             []string
	strict, failOnVerify, noS1  bool
	jsonOut, help               bool
	badFlag, missingValue       string
}

func parseCodeArgs(args []string) codeArgs {
	out := codeArgs{}
	firstErr := func() bool { return out.badFlag == "" && out.missingValue == "" }
	missing := func(flag string) {
		if firstErr() {
			out.missingValue = flag
		}
	}
	strFlags := map[string]*string{
		"--dir":         &out.dir,
		"--rules":       &out.rules,
		"--model":       &out.model,
		"--llm-url":     &out.llmURL,
		"--llm-model":   &out.llmModel,
		"--llm-key-env": &out.llmKeyEnv,
	}
	listFlags := map[string]*[]string{
		"--promote": &out.promote,
		"--demote":  &out.demote,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if _, ok := strFlags[arg]; ok {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missing(arg)
				continue
			}
			arg = arg + "=" + args[i+1]
			i++
		} else if _, ok := listFlags[arg]; ok {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missing(arg)
				continue
			}
			arg = arg + "=" + args[i+1]
			i++
		}
		if name, val, ok := strings.Cut(arg, "="); ok {
			if dst := strFlags[name]; dst != nil {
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
		case "--strict":
			out.strict = true
		case "--fail-on-verify":
			out.failOnVerify = true
		case "--no-s1":
			out.noS1 = true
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
