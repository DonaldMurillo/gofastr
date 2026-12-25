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

// CodeSystemPrompt is the constant ChatML system prompt for Pass 2 (pure-Go GGUF
// Code Audit S1) matching the `code-audit-prompt-v1 -> code-audit-output-v1` protocol.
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

// NeuralCodeAuditor is implemented by auditgguf.LazyCodeAuditor (pure-Go Q4_0/Q8_0 GGUF).
type NeuralCodeAuditor interface {
	Name() string
	AuditCode(ctx context.Context, prompt string) (NeuralCodeResult, error)
}

// BuildNeuralCodePrompt builds a compact, masked `code-audit-prompt-v1` summarizing
// only candidate routes/files that need Pass 2 triage. Returns ("", 0) when Tier 0
// already settled everything cleanly so Pass 2 stays at 0 ms / 0 MB RAM.
func BuildNeuralCodePrompt(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) (string, int) {
	hasAuth := usage.Auth.Configured || usage.Auth.Mounted
	hasTenant := usage.Entities.TenantScoped > 0

	var slotLines []string

	// 1. Unguarded non-root GET routes not already caught by Tier 0.
	routeSlots := make([]string, 0, len(mask.Routes))
	for s := range mask.Routes {
		routeSlots = append(routeSlots, s)
	}
	sort.Strings(routeSlots)
	for _, slot := range routeSlots {
		r := mask.Routes[slot]
		if strings.ToUpper(r.Method) != "GET" || r.Guarded || r.Pattern == "/" {
			continue
		}
		if alreadyFlagged[r.File+"|"+r.Pattern] {
			continue
		}
		clean := path.Clean("/" + strings.TrimSpace(r.Pattern))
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
		if len(signals) == 0 && !hasAuth && !hasTenant {
			continue
		}
		sigStr := "none"
		if len(signals) > 0 {
			sigStr = strings.Join(signals, ",")
		}
		slotLines = append(slotLines, fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, clean, sigStr))
		if len(slotLines) >= 6 {
			break
		}
	}

	// 2. Files with notable raw-SQL, UI-kit under-use, or domain signals.
	fileSlots := make([]string, 0, len(mask.Files))
	for s := range mask.Files {
		fileSlots = append(fileSlots, s)
	}
	sort.Strings(fileSlots)
	for _, slot := range fileSlots {
		if len(slotLines) >= 8 {
			break
		}
		rel := mask.Files[slot]
		body, ok := p.Source(rel)
		if !ok {
			continue
		}
		af, hasAST := p.AST(rel)
		src := string(body)
		htmlCalls := strings.Count(src, "html.")
		kitCalls := strings.Count(src, "ui.")
		sqlSignal := "none"
		if hasAST {
			sqlSignal = inspectFileSQLSignal(af, src, hasTenant)
		}
		if (htmlCalls >= 8 && kitCalls == 0) || sqlSignal != "none" {
			slotLines = append(slotLines, fmt.Sprintf("SLOT %s kind=file html_calls=%d kit_calls=%d sql=%s", slot, htmlCalls, kitCalls, sqlSignal))
		}
	}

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

func inspectFileSQLSignal(af *ast.File, src string, hasTenant bool) string {
	lowFile := strings.ToLower(src)
	hasTenantHelper := strings.Contains(lowFile, "applytenantfilter") || strings.Contains(lowFile, "allowcrosstenant")
	signal := "none"
	ast.Inspect(af, func(n ast.Node) bool {
		if signal == "interpolated" {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "Query", "QueryContext", "QueryRow", "QueryRowContext", "Exec", "ExecContext":
		default:
			return true
		}
		for _, arg := range call.Args {
			if isInterpolatedSQL(arg) {
				signal = "interpolated"
				return false
			}
			if hasTenant && !hasTenantHelper {
				if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					low := strings.ToLower(lit.Value)
					if strings.Contains(low, "select ") &&
						!strings.Contains(low, "tenant_id") &&
						!strings.Contains(low, "org_id") &&
						!strings.Contains(low, "workspace_id") {
						signal = "unscoped_tenant_select"
					}
				}
			}
		}
		return true
	})
	return signal
}

// RunNeuralCodePass invokes Pass 2 (pure-Go GGUF) over the masked code prompt and
// passes every emitted line through the deterministic AST verifier gate.
// Returns settled=false when no valid verified tag was produced so callers cleanly
// fall back to built-in Calibrated Local S1.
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
	validCount := 0
	rejected := 0
	for _, dec := range parsed {
		f, esc, verr := VerifyCodeDecision(dec, mask, StageNeuralGGUF, round3(conf))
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
	if validCount == 0 {
		return nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      nonEmpty(res.ModelName, aud.Name()),
			Decision:   fmt.Sprintf("FALLBACK(all_%d_rejected)", rejected),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "verifier rejected all neural decisions; falling back to calibrated S1",
		}, false
	}
	if len(findings) == 0 && len(escalations) == 0 && conf < 0.80 {
		return nil, nil, CodeTrace{
			Stage:      StageNeuralGGUF,
			Model:      nonEmpty(res.ModelName, aud.Name()),
			Decision:   fmt.Sprintf("FALLBACK(low_conf_pass=%.2f)", conf),
			Confidence: round3(conf),
			LatencyMs:  res.LatencyMs,
			Reason:     "low-confidence PASS on candidate slots; falling back to calibrated S1",
		}, false
	}
	return findings, escalations, CodeTrace{
		Stage:      StageNeuralGGUF,
		Model:      nonEmpty(res.ModelName, aud.Name()),
		Decision:   fmt.Sprintf("VERIFIED(%d_findings,%d_escalations,%d_rejected)", len(findings), len(escalations), rejected),
		Confidence: round3(conf),
		LatencyMs:  res.LatencyMs,
		Reason:     fmt.Sprintf("slots=%d valid=%d", nSlots, validCount),
	}, true
}
