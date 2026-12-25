package codeaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// CodeMask maps real files, routes, and entities to canonical masked slots ($FILEk, $ROUTEk, $ENTITYk)
// so Tier 1 Local-S1 and Tier 2 BYO-LLM can NEVER hallucinate paths, routes, or packages.
type CodeMask struct {
	Files       map[string]string          // $FILE0 -> rel path
	Routes      map[string]analyzers.Route // $ROUTE0 -> Route
	Entities    map[string]analyzers.EntityInfo
	FileToSlot  map[string]string
	RouteToSlot map[string]string
}

// BuildCodeMask constructs a deterministic masked symbol table over the contracts Pass.
func BuildCodeMask(p *contracts.Pass) *CodeMask {
	m := &CodeMask{
		Files:       map[string]string{},
		Routes:      map[string]analyzers.Route{},
		Entities:    map[string]analyzers.EntityInfo{},
		FileToSlot:  map[string]string{},
		RouteToSlot: map[string]string{},
	}
	for i, f := range p.AppFiles() {
		slot := fmt.Sprintf("$FILE%d", i)
		m.Files[slot] = f.Rel
		m.FileToSlot[f.Rel] = slot
	}
	for i, r := range analyzers.Routes(p).Routes {
		slot := fmt.Sprintf("$ROUTE%d", i)
		m.Routes[slot] = r
		m.RouteToSlot[r.Method+" "+r.Pattern] = slot
	}
	for i, e := range analyzers.Entities(p) {
		slot := fmt.Sprintf("$ENTITY%d", i)
		m.Entities[slot] = e
	}
	return m
}

// ParsedCodeDecision represents one strict 4-tag Tier 1/2 output line:
//
//	PASS: <reason>
//	RECIPE: slot=<$FILEk|$ROUTEk|$ENTITYk> recipe=<id> reason=<short> fix=<short>
//	HYGIENE: slot=<$FILEk|$ROUTEk|$ENTITYk> rule=<id> reason=<short> fix=<short>
//	ESCALATE: slot=<$FILEk|$ROUTEk|$ENTITYk> reason=<short>
type ParsedCodeDecision struct {
	Tag      string // PASS | RECIPE | HYGIENE | ESCALATE
	Slot     string
	RuleID   string
	RecipeID string
	Reason   string
	FixHint  string
}

// VerifyCodeDecision is the single deterministic AST truth gate shared by Pass 2 (GGUF),
// Pass 3 (Calibrated Local S1), and Tier 2 (BYO-LLM). Rejects unknown slots or invalid recipe IDs.
func VerifyCodeDecision(d ParsedCodeDecision, mask *CodeMask, stage ProvenanceStage, conf float64) (*CodeFinding, *CodeEscalation, error) {
	if mask == nil {
		return nil, nil, errors.New("verifier requires non-nil CodeMask")
	}
	switch d.Tag {
	case "PASS":
		return nil, nil, nil
	case "ESCALATE":
		file, line, target, ok := lookupMaskedSlot(d.Slot, mask)
		if !ok {
			return nil, nil, fmt.Errorf("ESCALATE references unknown slot %q", d.Slot)
		}
		return nil, &CodeEscalation{
			Slot:   d.Slot,
			File:   file,
			Line:   line,
			Target: target,
			Reason: d.Reason,
		}, nil
	case "RECIPE":
		file, line, target, ok := lookupMaskedSlot(d.Slot, mask)
		if !ok {
			return nil, nil, fmt.Errorf("RECIPE references unknown slot %q", d.Slot)
		}
		rec, ok := LookupRecipe(d.RecipeID)
		if !ok {
			return nil, nil, fmt.Errorf("RECIPE references unknown GoFastr recipe %q", d.RecipeID)
		}
		return &CodeFinding{
			RuleID:     "code.s1.recipe." + rec.ID,
			Lane:       LaneAudit,
			Kind:       "recipe",
			Advisory:   true,
			Severity:   "info",
			File:       file,
			Line:       line,
			SymbolSlot: d.Slot,
			RecipeID:   rec.ID,
			Summary:    nonEmpty(d.Reason, fmt.Sprintf("Consider GoFastr recipe %q (%s) for %s", rec.Title, strings.Join(rec.Packages, ", "), target)),
			Evidence:   fmt.Sprintf("slot=%s target=%s recommended_packages=[%s]", d.Slot, target, strings.Join(rec.Packages, ", ")),
			FixHint:    nonEmpty(d.FixHint, rec.WhenToUse+" "+rec.Avoid),
			Stage:      stage,
			Confidence: conf,
		}, nil, nil
	case "HYGIENE":
		file, line, target, ok := lookupMaskedSlot(d.Slot, mask)
		if !ok {
			return nil, nil, fmt.Errorf("HYGIENE references unknown slot %q", d.Slot)
		}
		rule := nonEmpty(d.RuleID, "code.s1.hygiene")
		return &CodeFinding{
			RuleID:     rule,
			Lane:       LaneAudit,
			Kind:       "hygiene",
			Advisory:   true,
			Severity:   "warn",
			File:       file,
			Line:       line,
			SymbolSlot: d.Slot,
			Summary:    nonEmpty(d.Reason, fmt.Sprintf("Hygiene review recommended on %s", target)),
			Evidence:   fmt.Sprintf("slot=%s target=%s", d.Slot, target),
			FixHint:    nonEmpty(d.FixHint, "Verify access guards, tenant scoping, and test coverage on this surface."),
			Stage:      stage,
			Confidence: conf,
		}, nil, nil
	default:
		return nil, nil, fmt.Errorf("unsupported code decision tag %q", d.Tag)
	}
}

func lookupMaskedSlot(slot string, mask *CodeMask) (file string, line int, target string, ok bool) {
	if f, hit := mask.Files[slot]; hit {
		return f, 1, f, true
	}
	if r, hit := mask.Routes[slot]; hit {
		return r.File, r.Line, r.Method + " " + r.Pattern, true
	}
	if e, hit := mask.Entities[slot]; hit {
		return e.File, e.Line, "entity " + e.Name, true
	}
	return "", 0, "", false
}

// Built-in zero-download calibrated Local S1 semantic lexicons for borderline route/file triage.
var (
	publicRouteLexicon = map[string]float64{
		"health": -3.0, "healthz": -3.0, "ready": -3.0, "metrics": -2.5, "ping": -3.0,
		"login": -3.0, "signin": -3.0, "signup": -3.0, "register": -3.0, "logout": -3.0,
		"auth": -1.5, "oauth": -2.0, "callback": -2.0, "verify": -1.8, "reset": -1.5,
		"pricing": -2.4, "about": -2.6, "contact": -2.5, "blog": -2.4, "docs": -2.6,
		"catalog": -2.0, "products": -1.6, "items": -1.2, "search": -1.5, "home": -2.6,
		"static": -3.0, "assets": -3.0, "favicon": -3.0, "robots": -3.0, "sitemap": -3.0,
		"status": -1.8, "terms": -2.8, "privacy": -2.8, "help": -2.2, "faq": -2.5,
	}
	privateRouteLexicon = map[string]float64{
		"orders": 1.6, "customers": 1.9, "clients": 1.8, "members": 2.1, "team": 1.9,
		"teams": 1.8, "org": 1.8, "orgs": 1.9, "organization": 2.0, "workspaces": 1.8,
		"dashboard": 1.5, "analytics": 1.4, "reports": 1.3, "exports": 2.2, "export": 2.1,
		"payments": 2.5, "payouts": 2.6, "subscriptions": 2.2, "transactions": 2.4,
		"messages": 2.1, "inbox": 2.2, "notifications": 1.7, "profile": 1.9,
		"tokens": 2.6, "keys": 2.4, "credentials": 2.8, "webhooks": 2.1, "logs": 2.0,
		"internal": 2.5, "staff": 2.5, "console": 2.0, "manage": 2.1, "backoffice": 2.6,
		"patients": 2.6, "claims": 2.3, "records": 1.7, "hr": 2.4, "payroll": 2.8,
	}
)

// EvaluateCodeLocalS1 runs the zero-download calibrated Local S1 semantic engine (<2 ms)
// over borderline routes, files, and multi-tenant boundaries not already settled by Tier 0.
func EvaluateCodeLocalS1(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) ([]CodeFinding, []CodeEscalation, []CodeTrace) {
	t0 := time.Now()
	var findings []CodeFinding
	var escalations []CodeEscalation
	var traces []CodeTrace

	hasAuth := usage.Auth.Configured || usage.Auth.Mounted
	hasTenant := usage.Entities.TenantScoped > 0

	// 1. Borderline unguarded GET routes: separate clearly public pages vs likely leaked internal routes vs ESCALATE.
	for slot, r := range mask.Routes {
		if strings.ToUpper(r.Method) != "GET" || r.Guarded || r.Pattern == "/" {
			continue
		}
		if alreadyFlagged[r.File+"|"+r.Pattern] {
			continue
		}
		logit := -0.6 // prior slightly leans public unless evidence accumulates
		if hasAuth {
			logit += 0.55
		}
		if hasTenant {
			logit += 0.45
		}
		clean := path.Clean("/" + strings.TrimSpace(r.Pattern))
		parts := strings.Split(strings.Trim(clean, "/"), "/")
		matchedWords := []string{}
		for _, seg := range parts {
			if strings.HasPrefix(seg, "{") || strings.HasPrefix(seg, ":") {
				continue
			}
			low := strings.ToLower(seg)
			if w, ok := publicRouteLexicon[low]; ok {
				logit += w
				matchedWords = append(matchedWords, low+"(pub)")
			}
			if w, ok := privateRouteLexicon[low]; ok {
				logit += w
				matchedWords = append(matchedWords, low+"(priv)")
			}
		}
		if len(matchedWords) == 0 {
			continue
		}
		probPrivate := 1.0 / (1.0 + math.Exp(-logit))
		if probPrivate >= 0.78 && (hasAuth || hasTenant) {
			dec := ParsedCodeDecision{
				Tag:     "HYGIENE",
				Slot:    slot,
				RuleID:  "code.s1.unguarded_private_get",
				Reason:  fmt.Sprintf("GET %s looks like an internal/customer route (%s) with no access guard in an authenticated app", r.Pattern, strings.Join(matchedWords, ", ")),
				FixHint: "Mount this route under an access-guarded group (routegroup.WithAccess / auth.RequireAuth) or mark intentionally public routes explicitly.",
			}
			if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, round3(probPrivate)); err == nil && f != nil {
				findings = append(findings, *f)
			}
		} else if probPrivate >= 0.45 && probPrivate < 0.78 && (hasAuth || hasTenant) {
			dec := ParsedCodeDecision{
				Tag:    "ESCALATE",
				Slot:   slot,
				Reason: fmt.Sprintf("borderline route visibility for GET %s (p_private=%.2f, signals=%s)", r.Pattern, probPrivate, strings.Join(matchedWords, ",")),
			}
			if _, esc, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, round3(probPrivate)); err == nil && esc != nil {
				escalations = append(escalations, *esc)
			}
		}
	}

	// 2. Borderline UI kit under-utilization: app writes many raw core-ui/html calls with zero framework/ui kit usage.
	if usage.UI.Elements >= 15 && usage.UI.Kit == 0 && len(mask.Files) > 0 {
		// Find the file with the highest core-ui/html call density.
		bestSlot := ""
		bestScore := 0
		for slot, rel := range mask.Files {
			if body, ok := p.Source(rel); ok {
				src := string(body)
				cnt := strings.Count(src, "html.")
				if cnt > bestScore {
					bestScore = cnt
					bestSlot = slot
				}
			}
		}
		if bestSlot != "" && bestScore >= 8 {
			dec := ParsedCodeDecision{
				Tag:      "RECIPE",
				Slot:     bestSlot,
				RecipeID: "ui-components",
				Reason:   fmt.Sprintf("File builds UI with %d low-level core-ui/html calls and zero framework/ui kit components", bestScore),
				FixHint:  "Compose framework/ui primitives (ui.Layout, ui.PageHeader, ui.Card, ui.DataTable, ui.FilterToolbar, ui.Form) so responsive breakpoints, dark mode, and ARIA semantics come built-in.",
			}
			if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.88); err == nil && f != nil {
				findings = append(findings, *f)
			}
		}
	}

	// 3. Multi-tenant app raw SQL / DB query boundary hygiene (inspects actual Query* call literals via AST).
	if hasTenant {
		for slot, rel := range mask.Files {
			af, ok := p.AST(rel)
			if !ok {
				continue
			}
			body, ok := p.Source(rel)
			if !ok {
				continue
			}
			lowFile := strings.ToLower(string(body))
			if strings.Contains(lowFile, "applytenantfilter") || strings.Contains(lowFile, "allowcrosstenant") {
				continue
			}
			unscopedSQL := ""
			ast.Inspect(af, func(n ast.Node) bool {
				if unscopedSQL != "" {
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
				case "Query", "QueryContext", "QueryRow", "QueryRowContext":
				default:
					return true
				}
				for _, arg := range call.Args {
					lit, ok := arg.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					sqlText := strings.ToLower(lit.Value)
					if !strings.Contains(sqlText, "select ") {
						continue
					}
					if !strings.Contains(sqlText, "tenant_id") && !strings.Contains(sqlText, "org_id") && !strings.Contains(sqlText, "workspace_id") {
						unscopedSQL = strings.Trim(lit.Value, "\"`")
						return false
					}
				}
				return true
			})
			if unscopedSQL != "" {
				dec := ParsedCodeDecision{
					Tag:     "HYGIENE",
					Slot:    slot,
					RuleID:  "code.s1.unscoped_tenant_query",
					Reason:  fmt.Sprintf("Direct SQL SELECT (%q) in a multi-tenant app has no tenant_id filter or tenant.ApplyTenantFilter", unscopedSQL),
					FixHint: "Use the entity's typed repository (auto-scoped by tenant) or call tenant.ApplyTenantFilter / filter explicitly by tenant.GetTenantID(ctx).",
				}
				if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.86); err == nil && f != nil {
					findings = append(findings, *f)
				}
			}
		}
	}

	// 4. Raw SQL string concatenation / fmt.Sprintf interpolation hygiene across all apps.
	for slot, rel := range mask.Files {
		af, ok := p.AST(rel)
		if !ok {
			continue
		}
		interpolated := ""
		ast.Inspect(af, func(n ast.Node) bool {
			if interpolated != "" {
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
					interpolated = sel.Sel.Name
					return false
				}
			}
			return true
		})
		if interpolated != "" {
			dec := ParsedCodeDecision{
				Tag:     "HYGIENE",
				Slot:    slot,
				RuleID:  "code.s1.raw_sql_interpolation",
				Reason:  fmt.Sprintf("Direct %s call builds a SQL statement via string concatenation or fmt.Sprintf", interpolated),
				FixHint: "Use parameterized placeholders (?, $1) or the entity's typed repository (app.Reader) to prevent SQL injection.",
			}
			if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.94); err == nil && f != nil {
				f.RecipeID = "raw-sql-hygiene"
				findings = append(findings, *f)
			}
		}
	}

	traces = append(traces, CodeTrace{
		Stage:      StageCalibratedS1,
		Model:      "codeaudit:calibrated-s1",
		Decision:   fmt.Sprintf("SETTLED(%d_findings,%d_escalations)", len(findings), len(escalations)),
		Confidence: 0.90,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     fmt.Sprintf("routes=%d entities=%d auth=%t tenant=%t", len(mask.Routes), len(mask.Entities), hasAuth, hasTenant),
	})
	return findings, escalations, traces
}

func isInterpolatedSQL(expr ast.Expr) bool {
	switch x := expr.(type) {
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return false
		}
		return exprHasSQLKeyword(x.X) || exprHasSQLKeyword(x.Y)
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) >= 2 {
			return exprHasSQLKeyword(x.Args[0])
		}
	}
	return false
}

func exprHasSQLKeyword(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	low := strings.ToLower(lit.Value)
	return strings.Contains(low, "select ") ||
		strings.Contains(low, "update ") ||
		strings.Contains(low, "delete from") ||
		strings.Contains(low, "insert into")
}

// BYOLLMConfig configures optional Tier 2 external LLM escalation ONLY for ESCALATE items.
type BYOLLMConfig struct {
	Endpoint string
	Model    string
	APIKey   string
	Timeout  time.Duration
	Client   *http.Client
}

// Enabled reports whether a BYO-LLM endpoint and model are configured.
func (c BYOLLMConfig) Enabled() bool {
	return strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Model) != ""
}

// ResolveBYOLLMConfig merges flags with GOFASTR_AUDIT_LLM_* env vars.
func ResolveBYOLLMConfig(endpoint, model, keyEnv string) BYOLLMConfig {
	if endpoint == "" {
		endpoint = os.Getenv("GOFASTR_AUDIT_LLM_URL")
	}
	if model == "" {
		model = os.Getenv("GOFASTR_AUDIT_LLM_MODEL")
	}
	if keyEnv == "" {
		keyEnv = "GOFASTR_AUDIT_LLM_API_KEY"
	}
	return BYOLLMConfig{
		Endpoint: strings.TrimSpace(endpoint),
		Model:    strings.TrimSpace(model),
		APIKey:   strings.TrimSpace(os.Getenv(keyEnv)),
		Timeout:  25 * time.Second,
	}
}

// EscalateBorderlineToBYOLLM asks an optional OpenAI-compatible LLM to adjudicate ONLY
// escalated masked slots using strict 4-tag syntax verified by VerifyCodeDecision.
func EscalateBorderlineToBYOLLM(ctx context.Context, cfg BYOLLMConfig, escalations []CodeEscalation, mask *CodeMask) ([]CodeFinding, []CodeEscalation, CodeTrace) {
	if !cfg.Enabled() || len(escalations) == 0 {
		return nil, escalations, CodeTrace{}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 25 * time.Second
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: cfg.Timeout}
	}
	t0 := time.Now()
	var sb strings.Builder
	sb.WriteString("Review these borderline GoFastr app surfaces and reply with ONE line per slot using ONLY:\n")
	sb.WriteString("  PASS: slot=<$SLOT> reason=<short>\n")
	sb.WriteString("  HYGIENE: slot=<$SLOT> rule=code.llm.unguarded_route reason=<short> fix=<short>\n")
	sb.WriteString("  RECIPE: slot=<$SLOT> recipe=<screens-layout|auth|multi-tenant|entities-crud|middleware|ui-components|testing-hygiene|batteries> reason=<short> fix=<short>\n\n")
	for _, e := range escalations {
		fmt.Fprintf(&sb, "- %s (%s): %s\n", e.Slot, e.Target, e.Reason)
	}

	payload := map[string]any{
		"model":       cfg.Model,
		"temperature": 0.0,
		"max_tokens":  260,
		"messages": []map[string]any{
			{"role": "system", "content": "You are GoFastr's strict architectural auditor. Output only PASS/HYGIENE/RECIPE lines referencing the given $SLOT tokens."},
			{"role": "user", "content": sb.String()},
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, escalations, CodeTrace{Stage: StageBYOLLM, Model: "byo:" + cfg.Model, Decision: "ERROR", Reason: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := cfg.Client.Do(req)
	if err != nil {
		return nil, escalations, CodeTrace{Stage: StageBYOLLM, Model: "byo:" + cfg.Model, Decision: "ERROR", Reason: err.Error()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, escalations, CodeTrace{Stage: StageBYOLLM, Model: "byo:" + cfg.Model, Decision: "ERROR", Reason: fmt.Sprintf("status %d", resp.StatusCode)}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return nil, escalations, CodeTrace{Stage: StageBYOLLM, Model: "byo:" + cfg.Model, Decision: "ERROR", Reason: "empty response"}
	}

	settledSlots := map[string]bool{}
	var findings []CodeFinding
	rejected := 0
	for _, dec := range ParseCodeDecisions(out.Choices[0].Message.Content) {
		if dec.Tag == "PASS" {
			if _, _, _, ok := lookupMaskedSlot(dec.Slot, mask); ok {
				settledSlots[dec.Slot] = true
			} else {
				rejected++
			}
			continue
		}
		if dec.Tag == "ESCALATE" {
			continue
		}
		f, _, verr := VerifyCodeDecision(dec, mask, StageBYOLLM, 0.85)
		if verr != nil {
			rejected++
			continue
		}
		if f != nil {
			findings = append(findings, *f)
			settledSlots[dec.Slot] = true
		}
	}

	var remaining []CodeEscalation
	for _, e := range escalations {
		if !settledSlots[e.Slot] {
			remaining = append(remaining, e)
		}
	}
	trace := CodeTrace{
		Stage:      StageBYOLLM,
		Model:      "byo:" + cfg.Model,
		Decision:   fmt.Sprintf("ADJUDICATED(%d_verified,%d_rejected)", len(findings), rejected),
		Confidence: 0.85,
		LatencyMs:  time.Since(t0).Milliseconds(),
	}
	return findings, remaining, trace
}

// ParseCodeDecisions parses strict 4-tag code-audit-output-v1 lines
// (PASS / RECIPE / HYGIENE / ESCALATE) emitted by Pass 2 GGUF or Tier 2 BYO-LLM.
func ParseCodeDecisions(raw string) []ParsedCodeDecision {
	var out []ParsedCodeDecision
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		var tag, rest string
		switch {
		case strings.HasPrefix(line, "PASS:"):
			tag, rest = "PASS", strings.TrimSpace(strings.TrimPrefix(line, "PASS:"))
		case strings.HasPrefix(line, "HYGIENE:"):
			tag, rest = "HYGIENE", strings.TrimSpace(strings.TrimPrefix(line, "HYGIENE:"))
		case strings.HasPrefix(line, "RECIPE:"):
			tag, rest = "RECIPE", strings.TrimSpace(strings.TrimPrefix(line, "RECIPE:"))
		case strings.HasPrefix(line, "ESCALATE:"):
			tag, rest = "ESCALATE", strings.TrimSpace(strings.TrimPrefix(line, "ESCALATE:"))
		default:
			continue
		}
		kv := parseKV(rest)
		reason := kv["reason"]
		if tag == "PASS" && reason == "" {
			reason = rest
		}
		out = append(out, ParsedCodeDecision{
			Tag:      tag,
			Slot:     kv["slot"],
			RuleID:   kv["rule"],
			RecipeID: kv["recipe"],
			Reason:   reason,
			FixHint:  kv["fix"],
		})
	}
	return out
}

func parseKV(s string) map[string]string {
	out := map[string]string{}
	keys := []string{"slot=", "rule=", "recipe=", "reason=", "fix="}
	type pos struct {
		idx int
		key string
	}
	var found []pos
	for _, k := range keys {
		if i := strings.Index(s, k); i >= 0 {
			found = append(found, pos{idx: i, key: strings.TrimSuffix(k, "=")})
		}
	}
	for i := 0; i < len(found); i++ {
		for j := i + 1; j < len(found); j++ {
			if found[j].idx < found[i].idx {
				found[i], found[j] = found[j], found[i]
			}
		}
	}
	for i, f := range found {
		start := f.idx + len(f.key) + 1
		end := len(s)
		if i+1 < len(found) {
			end = found[i+1].idx
		}
		out[f.key] = strings.TrimSpace(s[start:end])
	}
	return out
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}
