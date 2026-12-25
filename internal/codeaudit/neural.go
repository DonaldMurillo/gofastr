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

// BuildNeuralCodePrompt builds a masked prompt for candidate routes and files needing Pass 2 triage.
func BuildNeuralCodePrompt(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (string, int) {
	hasAuth := usage.Auth.Configured || usage.Auth.Mounted
	hasTenant := usage.Entities.TenantScoped > 0

	slotLines := collectNeuralRouteSlots(mask, alreadyFlagged, hasAuth, hasTenant)
	slotLines = append(slotLines, collectNeuralFileSlots(p, mask, hasTenant, 8-len(slotLines))...)
	if len(slotLines) == 0 {
		return "", 0
	}

	var b strings.Builder
	b.WriteString("code-audit-prompt-v1\n")
	fmt.Fprintf(&b, "APP auth=%t tenant=%t entities=%d(tenant=%d,owner=%d) routes=%d(guarded_writes=%d) ui(kit=%d,html=%d)\n",
		hasAuth, hasTenant,
		usage.Entities.Declared, usage.Entities.TenantScoped, usage.Entities.OwnerScoped,
		len(mask.Routes), usage.Routes.GuardedWrites,
		usage.UI.Kit, usage.UI.Elements)
	for _, ln := range slotLines {
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String()), len(slotLines)
}

func collectNeuralRouteSlots(mask *CodeMask, alreadyFlagged map[string]bool, hasAuth, hasTenant bool) []string {
	routeSlots := sortedMapKeys(mask.Routes)
	var lines []string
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
		lines = append(lines, fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, clean, sigStr))
		if len(lines) >= 6 {
			break
		}
	}
	return lines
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

func collectNeuralFileSlots(p *contracts.Pass, mask *CodeMask, hasTenant bool, limit int) []string {
	if limit <= 0 {
		return nil
	}
	fileSlots := sortedMapKeys(mask.Files)
	var lines []string
	for _, slot := range fileSlots {
		if len(lines) >= limit {
			break
		}
		if line, ok := buildNeuralFileSlotLine(p, slot, mask.Files[slot], hasTenant); ok {
			lines = append(lines, line)
		}
	}
	return lines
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
	lowFile := strings.ToLower(src)
	checkTenant := hasTenant && !strings.Contains(lowFile, "applytenantfilter") && !strings.Contains(lowFile, "allowcrosstenant")
	signal := "none"
	ast.Inspect(af, func(n ast.Node) bool {
		if signal == "interpolated" {
			return false
		}
		call, _, ok := sqlExecOrQueryCall(n)
		if !ok {
			return true
		}
		if next := sqlArgsSignal(call.Args, checkTenant); next != "" {
			signal = next
			return next != "interpolated"
		}
		return true
	})
	return signal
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

func sqlArgsSignal(args []ast.Expr, checkTenant bool) string {
	signal := ""
	for _, arg := range args {
		if isInterpolatedSQL(arg) {
			return "interpolated"
		}
		if checkTenant && isUnscopedTenantSelectArg(arg) != "" {
			signal = "unscoped_tenant_select"
		}
	}
	return signal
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
	t0 := time.Now()
	if aud == nil {
		return nil, nil, CodeTrace{}, false
	}
	prompt, nSlots := BuildNeuralCodePrompt(p, mask, usage, alreadyFlagged)
	if nSlots == 0 {
		return nil, nil, CodeTrace{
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
		return nil, nil, CodeTrace{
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
		return nil, nil, CodeTrace{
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
	findings, escalations, validCount, rejected := verifyNeuralDecisions(parsed, mask, round3(conf))
	model := nonEmpty(res.ModelName, aud.Name())
	if validCount == 0 {
		return nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      model,
			Decision:   fmt.Sprintf("FALLBACK(all_%d_rejected)", rejected),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "verifier rejected all neural decisions; falling back to calibrated S1",
		}, false
	}
	if len(findings) == 0 && len(escalations) == 0 && conf < 0.80 {
		return nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      model,
			Decision:   fmt.Sprintf("FALLBACK(low_conf_pass=%.2f)", conf),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "low-confidence PASS on candidate slots; falling back to calibrated S1",
		}, false
	}
	return findings, escalations, CodeTrace{
		Stage:      StageNeuralGGUF,
		Model:      model,
		Decision:   fmt.Sprintf("VERIFIED(%d_findings,%d_escalations,%d_rejected)", len(findings), len(escalations), rejected),
		Confidence: round3(conf),
		LatencyMs:  res.LatencyMs,
		Reason:     fmt.Sprintf("slots=%d valid=%d", nSlots, validCount),
	}, true
}

func verifyNeuralDecisions(parsed []ParsedCodeDecision, mask *CodeMask, conf float64) (findings []CodeFinding, escalations []CodeEscalation, validCount, rejected int) {
	for _, dec := range parsed {
		f, esc, verr := VerifyCodeDecision(dec, mask, StageNeuralGGUF, conf)
		if verr != nil {
			rejected++
			continue
		}
		validCount++
		if f != nil {
			findings = append(findings, *f)
		}
		if esc != nil {
			escalations = append(escalations, *esc)
		}
	}
	return findings, escalations, validCount, rejected
}
