package auditcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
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
	validateCodeArgs(opts)

	if err := uiaudit.ResolveLLMConfig(opts.llmURL, opts.llmModel, "", opts.llmKeyEnv, false).Validate(); err != nil {
		auditFail(2, "audit code: %v", err)
	}

	dir := opts.dir
	if dir == "" {
		dir = "."
	}
	graph, err := codeaudit.Run(context.Background(), codeaudit.RunConfig{
		Root:          dir,
		Strict:        opts.strict,
		DisableS1:     opts.noS1 || isDisabledModelSpec(opts.model),
		RulesFile:     opts.rules,
		Promote:       opts.promote,
		Demote:        opts.demote,
		NeuralAuditor: resolveCodeNeuralAuditor(opts),
		BYOLLM:        codeaudit.ResolveBYOLLMConfig(opts.llmURL, opts.llmModel, opts.llmKeyEnv),
	})
	if err != nil {
		auditFail(1, "audit code: %v", err)
	}

	if opts.jsonOut {
		encodeJSONStdout(graph)
	} else {
		cli.Print(codeaudit.FormatReport(graph))
	}
	if graph.HasBlockingFailures() {
		cli.OsExit(1)
	}
}

func validateCodeArgs(opts codeArgs) {
	if opts.help {
		printAuditCodeHelp()
		cli.OsExit(0)
	}
	if opts.badFlag != "" {
		auditFail(2, "audit code: unknown flag %s", opts.badFlag)
	}
	if opts.missingValue != "" {
		auditFail(2, "audit code: %v", cli.NeedsValue(opts.missingValue))
	}
}

func resolveCodeNeuralAuditor(opts codeArgs) codeaudit.NeuralCodeAuditor {
	if opts.noS1 {
		return nil
	}
	if auditor := auditgguf.ResolveCodeAuditor(opts.model); auditor != nil {
		return auditor
	}
	if isExplicitModelPath(opts.model) {
		auditFail(2, "audit code: --model %q not found or unreadable", opts.model)
	}
	return nil
}

func runAuditCodeRecipes(args []string) {
	query, jsonOut, help, badFlag := parseCodeRecipesArgs(args)
	if help {
		printAuditCodeRecipesHelp()
		cli.OsExit(0)
	}
	if badFlag != "" {
		auditFail(2, "audit code recipes: unknown flag %s", badFlag)
	}
	recipes := codeaudit.MatchRecipes(query)
	if jsonOut {
		encodeJSONStdout(recipes)
		return
	}
	printCodeRecipes(recipes)
}

func parseCodeRecipesArgs(args []string) (query string, jsonOut, help bool, badFlag string) {
	var parts []string
	for _, arg := range args {
		switch {
		case arg == "--help" || arg == "-h":
			help = true
		case arg == "--json":
			jsonOut = true
		case strings.HasPrefix(arg, "-"):
			if badFlag == "" {
				badFlag = arg
			}
		default:
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " "), jsonOut, help, badFlag
}

func printAuditCodeRecipesHelp() {
	fmt.Println("Usage: gofastr audit code recipes [topic] [--json]")
	fmt.Println()
	fmt.Println("Lists canonical GoFastr recipes (screens-layout, auth, multi-tenant, entities-crud,")
	fmt.Println("middleware, ui-components, testing-hygiene, batteries) so you pick the right")
	fmt.Println("framework primitive BEFORE writing code.")
}

func printCodeRecipes(recipes []codeaudit.Recipe) {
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
	Cwd       string `json:"cwd"`
	ToolInput struct {
		FilePath   string `json:"file_path"`
		TargetFile string `json:"TargetFile"`
		Path       string `json:"path"`
		Command    string `json:"command"`
	} `json:"tool_input"`
}

type hookAuditGroup struct {
	root    string
	targets []string
}

func runAuditCodeHook(stdin io.Reader, stdout io.Writer, fallbackRoot string) {
	payload, ok := readAuditHookPayload(stdin)
	if !ok {
		return
	}
	groups := resolveHookAuditGroups(payload, fallbackRoot)
	if len(groups) == 0 {
		_ = primitives.WriteHookOutput(stdout, payload.HookEvent, "")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	allTargets, notes := auditHookGroups(ctx, groups, auditgguf.ResolveCodeAuditor(""))
	if len(notes) == 0 {
		_ = primitives.WriteHookOutput(stdout, payload.HookEvent, "")
		return
	}
	if len(notes) > 6 {
		notes = append(notes[:6], fmt.Sprintf("- ... and %d more (run `gofastr audit code`)", len(notes)-6))
	}
	msg := "GoFastr recipe & hygiene check on " + strings.Join(allTargets, ", ") + ":\n" + strings.Join(notes, "\n")
	_ = primitives.WriteHookOutput(stdout, payload.HookEvent, msg)
}

func auditHookGroups(ctx context.Context, groups []hookAuditGroup, auditor codeaudit.NeuralCodeAuditor) (targets, notes []string) {
	for _, grp := range groups {
		targets = append(targets, grp.targets...)
		graph, err := codeaudit.Run(ctx, codeaudit.RunConfig{
			Root:          grp.root,
			TargetFiles:   grp.targets,
			NeuralAuditor: auditor,
		})
		if err != nil {
			if ctx.Err() != nil {
				notes = append(notes, fmt.Sprintf("- [hook timeout] audit skipped after deadline on %s; run `gofastr audit code`", strings.Join(grp.targets, ", ")))
			}
			continue
		}
		for _, relEdited := range grp.targets {
			notes = append(notes, collectHookNotes(graph, relEdited)...)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			notes = append(notes, fmt.Sprintf("- [hook timeout] audit hit deadline on %s; run `gofastr audit code`", strings.Join(grp.targets, ", ")))
		}
	}
	return targets, notes
}

func readAuditHookPayload(stdin io.Reader) (auditHookPayload, bool) {
	var payload auditHookPayload
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return payload, false
	}
	if err := json.Unmarshal(raw, &payload); err != nil { //gofastr:allow(GOFASTR1407) decodes local CLI agent hook stdin JSON, not an HTTP or WebSocket request
		return payload, false
	}
	return payload, true
}

func resolveHookAuditGroups(payload auditHookPayload, fallbackRoot string) []hookAuditGroup {
	rawPaths := extractHookEditedPaths(payload)
	if len(rawPaths) == 0 {
		return nil
	}
	baseDir := firstNonEmptyTrimmed(payload.Cwd, fallbackRoot, ".")
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return nil
	}
	absBase = canonicalHookPath(absBase)
	baseMod := findGoModuleRootOrEmpty(absBase)
	baseRoot := baseMod
	if baseRoot == "" {
		baseRoot = absBase
	}
	type hookTargetKey struct {
		root, rel string
	}
	var groups []hookAuditGroup
	groupIdx := map[string]int{}
	seen := map[hookTargetKey]bool{}
	for _, edited := range rawPaths {
		ownerRoot, rel, ok := resolveEditedHookTarget(baseRoot, baseMod == "", absBase, edited)
		if !ok {
			continue
		}
		key := hookTargetKey{root: ownerRoot, rel: rel}
		if seen[key] {
			continue
		}
		seen[key] = true
		idx, exists := groupIdx[ownerRoot]
		if !exists {
			idx = len(groups)
			groupIdx[ownerRoot] = idx
			groups = append(groups, hookAuditGroup{root: ownerRoot})
		}
		groups[idx].targets = append(groups[idx].targets, rel)
	}
	return groups
}

func extractHookEditedPaths(payload auditHookPayload) []string {
	if edited := firstNonEmptyTrimmed(payload.ToolInput.FilePath, payload.ToolInput.TargetFile, payload.ToolInput.Path); edited != "" {
		return []string{edited}
	}
	return parseApplyPatchPaths(payload.ToolInput.Command)
}

func parseApplyPatchPaths(command string) []string {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	prefixes := []string{"*** Add File:", "*** Update File:", "*** Move to:"}
	var paths []string
	for _, line := range strings.Split(command, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, pref := range prefixes {
			if rest, ok := strings.CutPrefix(trimmed, pref); ok {
				if p := strings.TrimSpace(rest); p != "" {
					paths = append(paths, p)
				}
				break
			}
		}
	}
	return paths
}

func resolveEditedHookTarget(baseRoot string, allowNestedMod bool, absBase, edited string) (string, string, bool) {
	if edited == "" || !strings.HasSuffix(edited, ".go") || strings.HasSuffix(edited, "_test.go") {
		return "", "", false
	}
	absEdited := edited
	if !filepath.IsAbs(absEdited) {
		absEdited = filepath.Join(absBase, absEdited)
	}
	absEdited = canonicalHookPath(absEdited)
	if !isWithinDir(baseRoot, absEdited) {
		return "", "", false
	}
	ownerRoot := baseRoot
	if allowNestedMod {
		if fileMod := findGoModuleRootOrEmpty(filepath.Dir(absEdited)); fileMod != "" && isWithinDir(baseRoot, fileMod) {
			ownerRoot = fileMod
		}
	}
	relEdited, err := filepath.Rel(ownerRoot, absEdited)
	if err != nil || relEdited == ".." || strings.HasPrefix(relEdited, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	return ownerRoot, filepath.ToSlash(relEdited), true
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonicalHookPath(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	dir := filepath.Dir(cleaned)
	if dir != cleaned {
		if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(filepath.Clean(resolvedDir), filepath.Base(cleaned))
		}
	}
	return cleaned
}

func findGoModuleRootOrEmpty(startDir string) string {
	cur := startDir
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func collectHookNotes(graph *codeaudit.CodeGraph, relEdited string) []string {
	var notes []string
	notes = appendHookLaneNotes(notes, graph.VerifyFindings, "verify", relEdited)
	notes = appendHookLaneNotes(notes, graph.AuditFindings, "audit", relEdited)
	return notes
}

func appendHookLaneNotes(notes []string, list []codeaudit.CodeFinding, label, relEdited string) []string {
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
	return notes
}

func printAuditCodeHelp() {
	fmt.Println("Usage: gofastr audit code [recipes [topic]] [flags]")
	fmt.Println()
	fmt.Println("Runs GoFastr's 3-tier recipe-nudge and app-hygiene auditor against a project:")
	fmt.Println("  - Shares the exact AST contract engine with `gofastr verify` (zero duplicate rules)")
	fmt.Println("  - Separates blocking errors (`verify` lane, exit 1) from optional best practices")
	fmt.Println("    and recipe nudges (`audit code` advisory lane, exit 0)")
	fmt.Println("  - Exits 1 when an analyzer did not run, and names it")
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
	fmt.Println("  --strict                 Treat warn-level rules as blocking too")
	fmt.Println("  --no-s1                  Disable Tier 1 calibrated Local S1 semantic triage")
	fmt.Println("  --model <auto|gguf|off|path>  auto checks GOFASTR_CODE_AUDIT_MODEL then the cache, with Local S1 fallback")
	fmt.Println("  --llm-url <url>          Optional Tier 2 BYO-LLM endpoint for ESCALATE items only")
	fmt.Println("  --llm-model <name>       Optional Tier 2 BYO-LLM model name")
	fmt.Println("  --llm-key-env <VAR>      Env var holding BYO-LLM API key (default: GOFASTR_AUDIT_LLM_API_KEY)")
	fmt.Println("  --json                   Print full CodeGraph JSON to stdout")
}

type codeArgs struct {
	dir, rules, model           string
	llmURL, llmModel, llmKeyEnv string
	promote, demote             []string
	strict, noS1                bool
	jsonOut, help               bool
	badFlag, missingValue       string
}

func parseCodeArgs(args []string) codeArgs {
	out := codeArgs{}
	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{
			"--dir":         &out.dir,
			"--rules":       &out.rules,
			"--model":       &out.model,
			"--llm-url":     &out.llmURL,
			"--llm-model":   &out.llmModel,
			"--llm-key-env": &out.llmKeyEnv,
		},
		lists: map[string]*[]string{
			"--promote": &out.promote,
			"--demote":  &out.demote,
		},
		bools: map[string]*bool{
			"--help":   &out.help,
			"-h":       &out.help,
			"--strict": &out.strict,
			"--no-s1":  &out.noS1,
			"--json":   &out.jsonOut,
		},
	})
	out.badFlag = res.badFlag
	out.missingValue = res.missingValue
	return out
}
