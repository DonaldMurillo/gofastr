package codeaudit

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// CodeSystemPrompt is the ChatML system prompt for Pass 2 local GGUF code auditing.
const CodeSystemPrompt = `You are GoFastr Code Audit S1. Inspect masked GoFastr app signals (slots $FILEk, $ROUTEk, $ENTITYk) and reply ONLY with strict 4-tag lines:
PASS: <short reason>
RECIPE: slot=<slot> recipe=<id> reason=<short> fix=<short>
HYGIENE: slot=<slot> rule=<id> reason=<short> fix=<short>
ESCALATE: slot=<slot> reason=<short>
Valid recipe IDs: screens-layout, auth, multi-tenant, entities-crud, middleware, ui-components, testing-hygiene, background-jobs, webhooks, email, uploads-storage, realtime-polling, raw-sql-hygiene, batteries.
Never invent slots or recipe IDs. Output ESCALATE when visibility or intent is genuinely ambiguous.`

// NeuralCodeResult is returned by Pass 2 local pure-Go GGUF inference.
type NeuralCodeResult struct {
	RawText    string
	Confidence float64
	ModelName  string
	LatencyMs  int64
}

// NeuralCodeAuditor is implemented by local GGUF code auditors.
type NeuralCodeAuditor interface {
	Name() string
	AuditCode(ctx context.Context, prompt string) (NeuralCodeResult, error)
}

type neuralSlot struct {
	slot string
	line string
}

const (
	maxNeuralRouteSlots = 6
	maxNeuralTotalSlots = 8
)

// BuildNeuralCodePrompt builds a masked prompt for candidate routes and files needing Pass 2 triage.
func BuildNeuralCodePrompt(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (string, int) {
	prompt, included, _ := buildNeuralPromptBatch(p, mask, usage, alreadyFlagged)
	return prompt, len(included)
}

func buildNeuralPromptBatch(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (string, map[string]bool, int) {
	hasAuth := usage.Auth.Configured || usage.Auth.Mounted
	hasTenant := usage.Entities.TenantScoped > 0

	allRoutes := collectAllNeuralRouteSlots(mask, alreadyFlagged, hasAuth, hasTenant)
	allFiles := collectAllNeuralFileSlots(p, mask, hasTenant)
	total := len(allRoutes) + len(allFiles)
	if total == 0 {
		return "", nil, 0
	}

	batch := selectNeuralBatch(allRoutes, allFiles)
	included := make(map[string]bool, len(batch))
	var b strings.Builder
	b.WriteString("code-audit-prompt-v1\n")
	fmt.Fprintf(&b, "APP auth=%t tenant=%t entities=%d(tenant=%d,owner=%d) routes=%d(guarded_writes=%d) ui(kit=%d,html=%d)\n",
		hasAuth, hasTenant,
		usage.Entities.Declared, usage.Entities.TenantScoped, usage.Entities.OwnerScoped,
		len(mask.Routes), usage.Routes.GuardedWrites,
		usage.UI.Kit, usage.UI.Elements)
	for _, item := range batch {
		included[item.slot] = true
		b.WriteString(item.line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String()), included, total - len(batch)
}

func selectNeuralBatch(routes, files []neuralSlot) []neuralSlot {
	nRoutes := min(len(routes), maxNeuralRouteSlots)
	nFiles := min(len(files), maxNeuralTotalSlots-nRoutes)
	batch := make([]neuralSlot, 0, nRoutes+nFiles)
	batch = append(batch, routes[:nRoutes]...)
	batch = append(batch, files[:nFiles]...)
	return batch
}

func collectAllNeuralRouteSlots(mask *CodeMask, alreadyFlagged map[string]bool, hasAuth, hasTenant bool) []neuralSlot {
	routeSlots := sortedMapKeys(mask.Routes)
	var out []neuralSlot
	for _, slot := range routeSlots {
		r := mask.Routes[slot]
		if !isCandidateGETRoute(r, alreadyFlagged) {
			continue
		}
		clean, signals := routeLexiconSignals(r.Pattern)
		if len(signals) == 0 && !hasAuth && !hasTenant {
			continue
		}
		sigStr := "none"
		if len(signals) > 0 {
			sigStr = strings.Join(signals, ",")
		}
		out = append(out, neuralSlot{
			slot: slot,
			line: fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, clean, sigStr),
		})
	}
	return out
}

func isCandidateGETRoute(r analyzers.Route, alreadyFlagged map[string]bool) bool {
	if strings.ToUpper(r.Method) != "GET" || r.Guarded || r.Pattern == "/" {
		return false
	}
	return !alreadyFlagged[r.File+"|"+r.Pattern]
}

func routeLexiconSignals(pattern string) (string, []string) {
	clean := path.Clean("/" + strings.TrimSpace(pattern))
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	var signals []string
	for _, seg := range parts {
		if strings.HasPrefix(seg, "{") || strings.HasPrefix(seg, ":") {
			continue
		}
		low := strings.ToLower(seg)
		if _, ok := publicRouteLexicon[low]; ok {
			signals = append(signals, low+"(pub)")
		}
		if _, ok := privateRouteLexicon[low]; ok {
			signals = append(signals, low+"(priv)")
		}
	}
	return clean, signals
}

func collectAllNeuralFileSlots(p *contracts.Pass, mask *CodeMask, hasTenant bool) []neuralSlot {
	fileSlots := sortedMapKeys(mask.Files)
	var out []neuralSlot
	for _, slot := range fileSlots {
		if line, ok := buildNeuralFileSlotLine(p, slot, mask.Files[slot], hasTenant); ok {
			out = append(out, neuralSlot{slot: slot, line: line})
		}
	}
	return out
}

func buildNeuralFileSlotLine(p *contracts.Pass, slot, rel string, hasTenant bool) (string, bool) {
	body, ok := p.Source(rel)
	if !ok {
		return "", false
	}
	src := string(body)
	htmlCalls := strings.Count(src, "html.")
	kitCalls := strings.Count(src, "ui.")
	sqlSignal := "none"
	if af, hasAST := p.AST(rel); hasAST {
		sqlSignal = inspectFileSQLSignal(af, src, hasTenant)
	}
	if (htmlCalls >= 8 && kitCalls == 0) || sqlSignal != "none" {
		return fmt.Sprintf("SLOT %s kind=file html_calls=%d kit_calls=%d sql=%s", slot, htmlCalls, kitCalls, sqlSignal), true
	}
	return "", false
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func inspectFileSQLSignal(af *ast.File, src string, hasTenant bool) string {
	signal := "none"
	for _, hit := range fileSQLSignals(af, src, hasTenant) {
		if hit.interpolated {
			return "interpolated"
		}
		signal = "unscoped_tenant_select"
	}
	return signal
}

type sqlCallSignal struct {
	pos          token.Pos
	method       string
	interpolated bool
	unscoped     string
}

func fileSQLSignals(af *ast.File, src string, hasTenant bool) []sqlCallSignal {
	lowFile := strings.ToLower(src)
	checkTenant := hasTenant && !strings.Contains(lowFile, "applytenantfilter") && !strings.Contains(lowFile, "allowcrosstenant")
	queryPkg := queryImportName(af)
	var hits []sqlCallSignal
	for n := range ast.Preorder(af) {
		call, name, ok := sqlExecOrQueryCall(n)
		if !ok {
			continue
		}
		hit := sqlCallSignal{pos: call.Pos(), method: name}
		for _, arg := range call.Args {
			hit.interpolated = hit.interpolated || isInterpolatedSQL(arg, queryPkg)
			if checkTenant && hit.unscoped == "" {
				hit.unscoped = isUnscopedTenantSelectArg(arg)
			}
		}
		if hit.interpolated || hit.unscoped != "" {
			hits = append(hits, hit)
		}
	}
	return hits
}

func sqlExecOrQueryCall(n ast.Node) (*ast.CallExpr, string, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return nil, "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	switch sel.Sel.Name {
	case "Query", "QueryContext", "QueryRow", "QueryRowContext", "Exec", "ExecContext":
		return call, sel.Sel.Name, true
	default:
		return nil, "", false
	}
}

func isUnscopedTenantSelectArg(arg ast.Expr) string {
	lit, ok := arg.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	low := strings.ToLower(lit.Value)
	if !strings.Contains(low, "select ") {
		return ""
	}
	if strings.Contains(low, "tenant_id") || strings.Contains(low, "org_id") || strings.Contains(low, "workspace_id") {
		return ""
	}
	return strings.Trim(lit.Value, "\"`")
}

// RunNeuralCodePass runs Pass 2 GGUF triage and verifies every tag via VerifyCodeDecision.
func RunNeuralCodePass(ctx context.Context, aud NeuralCodeAuditor, p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (findings []CodeFinding, escalations []CodeEscalation, trace CodeTrace, settled bool) {
	findings, escalations, _, trace, settled = runNeuralCodePass(ctx, aud, p, mask, usage, alreadyFlagged)
	return findings, escalations, trace, settled
}

func runNeuralCodePass(ctx context.Context, aud NeuralCodeAuditor, p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (findings []CodeFinding, escalations []CodeEscalation, settledSlots map[string]bool, trace CodeTrace, fullySettled bool) {
	t0 := time.Now()
	if aud == nil {
		return nil, nil, nil, CodeTrace{}, false
	}
	prompt, included, overflow := buildNeuralPromptBatch(p, mask, usage, alreadyFlagged)
	if len(included) == 0 && overflow == 0 {
		return nil, nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      aud.Name(),
			Decision:   "SKIPPED(0_candidates)",
			Confidence: 1.0,
			LatencyMs:  0,
			Reason:     "no borderline slots require Pass 2 GGUF inference",
		}, true
	}

	res, err := aud.AuditCode(ctx, prompt)
	if err != nil {
		return nil, nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      aud.Name(),
			Decision:   "FALLBACK(error)",
			Confidence: 0,
			LatencyMs:  time.Since(t0).Milliseconds(),
			Reason:     err.Error(),
		}, false
	}

	parsed := ParseCodeDecisions(res.RawText)
	if len(parsed) == 0 {
		return nil, nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      nonEmpty(res.ModelName, aud.Name()),
			Decision:   "FALLBACK(unparseable)",
			Confidence: round3(res.Confidence),
			LatencyMs:  res.LatencyMs,
			Reason:     "model output contained no valid 4-tag lines; falling back to calibrated S1",
		}, false
	}

	conf := res.Confidence
	if conf <= 0 {
		conf = 0.85
	}
	findings, escalations, settled, validCount, rejected := verifyNeuralDecisions(parsed, included, mask, round3(conf))
	model := nonEmpty(res.ModelName, aud.Name())
	if validCount == 0 {
		return nil, nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      model,
			Decision:   fmt.Sprintf("FALLBACK(all_%d_rejected)", rejected),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "verifier rejected all neural decisions; falling back to calibrated S1",
		}, false
	}
	if len(findings) == 0 && len(escalations) == 0 && conf < 0.80 {
		return nil, nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      model,
			Decision:   fmt.Sprintf("FALLBACK(low_conf_pass=%.2f)", conf),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "low-confidence PASS on candidate slots; falling back to calibrated S1",
		}, false
	}
	reason := fmt.Sprintf("slots=%d settled=%d valid=%d", len(included), len(settled), validCount)
	if overflow > 0 {
		reason = fmt.Sprintf("slots=%d settled=%d valid=%d overflow=%d", len(included), len(settled), validCount, overflow)
	}
	allSettled := overflow == 0 && len(settled) == len(included)
	return findings, escalations, settled, CodeTrace{
		Stage:      StageNeuralGGUF,
		Model:      model,
		Decision:   fmt.Sprintf("VERIFIED(%d_findings,%d_escalations,%d_rejected)", len(findings), len(escalations), rejected),
		Confidence: round3(conf),
		LatencyMs:  res.LatencyMs,
		Reason:     reason,
	}, allSettled
}

func verifyNeuralDecisions(parsed []ParsedCodeDecision, included map[string]bool, mask *CodeMask, conf float64) (findings []CodeFinding, escalations []CodeEscalation, settled map[string]bool, validCount, rejected int) {
	settled = make(map[string]bool, len(parsed))
	for _, dec := range parsed {
		if !neuralSlotAllowed(dec, included) {
			rejected++
			continue
		}
		f, esc, verr := VerifyCodeDecision(dec, mask, StageNeuralGGUF, conf)
		if verr != nil {
			rejected++
			continue
		}
		validCount++
		if dec.Slot != "" {
			settled[dec.Slot] = true
		}
		if f != nil {
			findings = append(findings, *f)
		}
		if esc != nil {
			escalations = append(escalations, *esc)
		}
	}
	return findings, escalations, settled, validCount, rejected
}

func neuralSlotAllowed(dec ParsedCodeDecision, included map[string]bool) bool {
	if dec.Tag == "PASS" {
		return dec.Slot == "" || included[dec.Slot]
	}
	return included[dec.Slot]
}
