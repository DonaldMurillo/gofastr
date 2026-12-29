package codeaudit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

// CodeMask maps files, routes, and entities to canonical masked slots ($FILEk, $ROUTEk, $ENTITYk).
type CodeMask struct {
	Files       map[string]string
	Routes      map[string]analyzers.Route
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

// ParsedCodeDecision represents one strict 4-tag PASS/RECIPE/HYGIENE/ESCALATE output line.
type ParsedCodeDecision struct {
	Tag      string
	Slot     string
	RuleID   string
	RecipeID string
	Reason   string
	FixHint  string
}

// VerifyCodeDecision validates a masked decision against CodeMask and canonical recipes.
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

// EvaluateCodeLocalS1 runs the calibrated Local S1 semantic engine over borderline surfaces.
func EvaluateCodeLocalS1(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged map[string]bool) ([]CodeFinding, []CodeEscalation, []CodeTrace) {
	return evaluateCodeLocalS1(p, mask, usage, alreadyFlagged, nil)
}

func evaluateCodeLocalS1(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, alreadyFlagged, settledSlots map[string]bool) ([]CodeFinding, []CodeEscalation, []CodeTrace) {
	t0 := time.Now()
	hasAuth := usage.Auth.Configured || usage.Auth.Mounted
	hasTenant := usage.Entities.TenantScoped > 0

	findings, escalations := evalBorderlineRoutes(mask, hasAuth, hasTenant, alreadyFlagged, settledSlots)
	if f := evalUIKitUnderuse(p, mask, usage, settledSlots); f != nil {
		findings = append(findings, *f)
	}
	findings = append(findings, evalDeterministicSQL(p, mask, hasTenant)...)

	traces := []CodeTrace{{
		Stage:      StageCalibratedS1,
		Model:      "codeaudit:calibrated-s1",
		Decision:   fmt.Sprintf("SETTLED(%d_findings,%d_escalations)", len(findings), len(escalations)),
		Confidence: 0.90,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     fmt.Sprintf("routes=%d entities=%d auth=%t tenant=%t", len(mask.Routes), len(mask.Entities), hasAuth, hasTenant),
	}}
	return findings, escalations, traces
}

func evalDeterministicSQL(p *contracts.Pass, mask *CodeMask, hasTenant bool) []CodeFinding {
	var out []CodeFinding
	for _, slot := range sortedMapKeys(mask.Files) {
		rel := mask.Files[slot]
		af, ok := p.AST(rel)
		if !ok {
			continue
		}
		body, _ := p.Source(rel)
		for _, hit := range fileSQLSignals(af, string(body), hasTenant) {
			out = appendSQLFindings(out, mask, slot, hit, p.Position(hit.pos).Line)
		}
	}
	return out
}

func evalBorderlineRoutes(mask *CodeMask, hasAuth, hasTenant bool, alreadyFlagged, settledSlots map[string]bool) ([]CodeFinding, []CodeEscalation) {
	if !hasAuth && !hasTenant {
		return nil, nil
	}
	var findings []CodeFinding
	var escalations []CodeEscalation
	for _, slot := range sortedMapKeys(mask.Routes) {
		r := mask.Routes[slot]
		if settledSlots[slot] || !isCandidateGETRoute(r, alreadyFlagged) {
			continue
		}
		f, esc := classifyBorderlineRoute(slot, r, mask, hasAuth, hasTenant)
		if f != nil {
			findings = append(findings, *f)
		}
		if esc != nil {
			escalations = append(escalations, *esc)
		}
	}
	return findings, escalations
}

func classifyBorderlineRoute(slot string, r analyzers.Route, mask *CodeMask, hasAuth, hasTenant bool) (*CodeFinding, *CodeEscalation) {
	probPrivate, matchedWords := scoreRouteVisibility(r.Pattern, hasAuth, hasTenant)
	if len(matchedWords) == 0 {
		return nil, nil
	}
	if probPrivate >= 0.78 {
		dec := ParsedCodeDecision{
			Tag:     "HYGIENE",
			Slot:    slot,
			RuleID:  "code.s1.unguarded_private_get",
			Reason:  fmt.Sprintf("GET %s looks like an internal/customer route (%s) with no access guard in an authenticated app", r.Pattern, strings.Join(matchedWords, ", ")),
			FixHint: "Mount this route under an access-guarded group (routegroup.WithAccess(auth.RequireSession())) or mark intentionally public routes explicitly.",
		}
		if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, round3(probPrivate)); err == nil {
			return f, nil
		}
		return nil, nil
	}
	if probPrivate >= 0.45 {
		dec := ParsedCodeDecision{
			Tag:    "ESCALATE",
			Slot:   slot,
			Reason: fmt.Sprintf("borderline route visibility for GET %s (p_private=%.2f, signals=%s)", r.Pattern, probPrivate, strings.Join(matchedWords, ",")),
		}
		if _, esc, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, round3(probPrivate)); err == nil {
			return nil, esc
		}
	}
	return nil, nil
}

func scoreRouteVisibility(pattern string, hasAuth, hasTenant bool) (float64, []string) {
	logit := -0.6
	if hasAuth {
		logit += 0.55
	}
	if hasTenant {
		logit += 0.45
	}
	clean := path.Clean("/" + strings.TrimSpace(pattern))
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	var matchedWords []string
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
	return 1.0 / (1.0 + math.Exp(-logit)), matchedWords
}

func evalUIKitUnderuse(p *contracts.Pass, mask *CodeMask, usage analyzers.Usage, settledSlots map[string]bool) *CodeFinding {
	if usage.UI.Elements < 15 || usage.UI.Kit != 0 || len(mask.Files) == 0 {
		return nil
	}
	bestSlot, bestScore := densestHTMLFileSlot(p, mask, settledSlots)
	if bestSlot == "" || bestScore < 8 {
		return nil
	}
	dec := ParsedCodeDecision{
		Tag:      "RECIPE",
		Slot:     bestSlot,
		RecipeID: "ui-components",
		Reason:   fmt.Sprintf("File builds UI with %d low-level core-ui/html calls and zero framework/ui kit components", bestScore),
		FixHint:  "Compose framework/ui primitives (ui.Stack, ui.PageHeader, ui.Card, ui.DataTable, ui.FilterToolbar, ui.Form) so responsive breakpoints, dark mode, and ARIA semantics come built-in.",
	}
	if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.88); err == nil {
		return f
	}
	return nil
}

func densestHTMLFileSlot(p *contracts.Pass, mask *CodeMask, settledSlots map[string]bool) (string, int) {
	bestSlot := ""
	bestScore := 0
	for _, slot := range sortedMapKeys(mask.Files) {
		if settledSlots[slot] {
			continue
		}
		body, ok := p.Source(mask.Files[slot])
		if !ok {
			continue
		}
		if cnt := strings.Count(string(body), "html."); cnt > bestScore {
			bestScore = cnt
			bestSlot = slot
		}
	}
	return bestSlot, bestScore
}

func appendSQLFindings(findings []CodeFinding, mask *CodeMask, slot string, hit sqlCallSignal, line int) []CodeFinding {
	if hit.unscoped != "" && !strings.HasPrefix(hit.method, "Exec") {
		dec := ParsedCodeDecision{
			Tag:     "HYGIENE",
			Slot:    slot,
			RuleID:  "code.s1.unscoped_tenant_query",
			Reason:  fmt.Sprintf("Direct SQL SELECT (%q) in a multi-tenant app has no tenant_id filter or tenant.ApplyTenantFilter", hit.unscoped),
			FixHint: "Use the entity's typed repository (auto-scoped by tenant) or call tenant.ApplyTenantFilter / filter explicitly by tenant.GetTenantID(ctx).",
		}
		if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.86); err == nil && f != nil {
			f.Line = line
			findings = append(findings, *f)
		}
	}
	if hit.interpolated {
		dec := ParsedCodeDecision{
			Tag:     "HYGIENE",
			Slot:    slot,
			RuleID:  "code.s1.raw_sql_interpolation",
			Reason:  fmt.Sprintf("Direct %s call builds a SQL statement via string concatenation or fmt.Sprintf", hit.method),
			FixHint: "Use parameterized placeholders (?, $1) or the entity's typed repository (app.Reader) to prevent SQL injection.",
		}
		if f, _, err := VerifyCodeDecision(dec, mask, StageCalibratedS1, 0.94); err == nil && f != nil {
			f.Line = line
			f.RecipeID = "raw-sql-hygiene"
			findings = append(findings, *f)
		}
	}
	return findings
}

func isInterpolatedSQL(expr ast.Expr, queryPkg string) bool {
	switch x := expr.(type) {
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return false
		}
		hasSQL, hasNonConst := inspectConcatSQL(x, queryPkg)
		return hasSQL && hasNonConst
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) >= 2 {
			return exprHasSQLKeyword(x.Args[0])
		}
	}
	return false
}

// inspectConcatSQL reads the parts of a concatenation from left to right. A name quoted by core/query,
// imported as queryPkg, is safe unless it lands inside a quoted string.
func inspectConcatSQL(expr ast.Expr, queryPkg string) (hasSQL, hasNonConst bool) {
	var open rune
	for _, part := range concatParts(expr) {
		if lit, ok := part.(*ast.BasicLit); ok {
			hasSQL = hasSQL || exprHasSQLKeyword(lit)
			open = openQuote(open, lit)
			continue
		}
		hasNonConst = hasNonConst || open != 0 || !isQuotedName(part, queryPkg)
	}
	return hasSQL, hasNonConst
}

func concatParts(expr ast.Expr) []ast.Expr {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return concatParts(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return append(concatParts(x.X), concatParts(x.Y)...)
		}
	}
	return []ast.Expr{expr}
}

// openQuote returns the SQL quote still open after lit, or 0.
func openQuote(open rune, lit *ast.BasicLit) rune {
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		return open
	}
	for _, c := range text {
		switch {
		case open == c:
			open = 0
		case open == 0 && (c == '\'' || c == '"'):
			open = c
		}
	}
	return open
}

func isQuotedName(expr ast.Expr, queryPkg string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || queryPkg == "" {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "QuoteIdent" && sel.Sel.Name != "QuoteFolded" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == queryPkg
}

// queryImportName is the name a file uses for core/query, or "" when it does not import it.
func queryImportName(af *ast.File) string {
	for _, imp := range af.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err != nil || path != "github.com/DonaldMurillo/gofastr/core/query" {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "query"
	}
	return ""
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

// BYOLLMConfig configures optional Tier 2 external LLM escalation for ESCALATE items.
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

// ResolveBYOLLMConfig merges flags with GOFASTR_AUDIT_LLM_* env vars via uiaudit.
func ResolveBYOLLMConfig(endpoint, model, keyEnv string) BYOLLMConfig {
	shared := uiaudit.ResolveLLMConfig(endpoint, model, "", keyEnv, false)
	return BYOLLMConfig{
		Endpoint: shared.Endpoint,
		Model:    shared.Model,
		APIKey:   shared.APIKey,
		Timeout:  25 * time.Second,
	}
}

// EscalateBorderlineToBYOLLM adjudicates escalated masked slots via an OpenAI-compatible LLM.
func EscalateBorderlineToBYOLLM(ctx context.Context, cfg BYOLLMConfig, escalations []CodeEscalation, mask *CodeMask) ([]CodeFinding, []CodeEscalation, CodeTrace) {
	if !cfg.Enabled() || len(escalations) == 0 {
		return nil, escalations, CodeTrace{}
	}
	t0 := time.Now()
	content, err := callBYOLLM(ctx, cfg, buildBYOLLMPrompt(escalations))
	if err != nil {
		return nil, escalations, CodeTrace{
			Stage:    StageBYOLLM,
			Model:    "byo:" + cfg.Model,
			Decision: "ERROR",
			Reason:   err.Error(),
		}
	}
	findings, remaining, rejected := adjudicateBYOLLMDecisions(content, escalations, mask)
	trace := CodeTrace{
		Stage:      StageBYOLLM,
		Model:      "byo:" + cfg.Model,
		Decision:   fmt.Sprintf("ADJUDICATED(%d_verified,%d_rejected)", len(findings), rejected),
		Confidence: 0.85,
		LatencyMs:  time.Since(t0).Milliseconds(),
	}
	return findings, remaining, trace
}

func byoLLMClient(cfg BYOLLMConfig) *http.Client {
	if cfg.Client == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = 25 * time.Second
		}
		return &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if cfg.APIKey == "" {
		return cfg.Client
	}
	c := *cfg.Client
	orig := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("byo-llm: refusing non-HTTPS redirect with API key")
		}
		if orig != nil {
			return orig(req, via)
		}
		return http.ErrUseLastResponse
	}
	return &c
}

func buildBYOLLMPrompt(escalations []CodeEscalation) string {
	var sb strings.Builder
	sb.WriteString("Review these borderline GoFastr app surfaces and reply with ONE line per slot using ONLY:\n")
	sb.WriteString("  PASS: slot=<$SLOT> reason=<short>\n")
	sb.WriteString("  HYGIENE: slot=<$SLOT> rule=code.llm.unguarded_route reason=<short> fix=<short>\n")
	sb.WriteString("  RECIPE: slot=<$SLOT> recipe=<screens-layout|auth|multi-tenant|entities-crud|middleware|ui-components|testing-hygiene|batteries> reason=<short> fix=<short>\n\n")
	for _, e := range escalations {
		fmt.Fprintf(&sb, "- %s (%s): %s\n", e.Slot, e.Target, e.Reason)
	}
	return sb.String()
}

func callBYOLLM(ctx context.Context, cfg BYOLLMConfig, prompt string) (string, error) {
	payload := map[string]any{
		"model":       cfg.Model,
		"temperature": 0.0,
		"max_tokens":  260,
		"messages": []map[string]any{
			{"role": "system", "content": "You are GoFastr's strict architectural auditor. Output only PASS/HYGIENE/RECIPE lines referencing the given $SLOT tokens."},
			{"role": "user", "content": prompt},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		if !strings.EqualFold(req.URL.Scheme, "https") {
			return "", errors.New("byo-llm: API key requires an https endpoint")
		}
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := byoLLMClient(cfg).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	return decodeBYOLLMResponse(raw)
}

func decodeBYOLLMResponse(raw []byte) (string, error) {
	var out struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", errors.New("empty response")
	}
	choice := out.Choices[0]
	if choice.FinishReason != "stop" {
		reason := nonEmpty(choice.FinishReason, "missing")
		return "", fmt.Errorf("incomplete response (finish_reason=%s)", reason)
	}
	return choice.Message.Content, nil
}

func adjudicateBYOLLMDecisions(content string, escalations []CodeEscalation, mask *CodeMask) ([]CodeFinding, []CodeEscalation, int) {
	allowedSlots := make(map[string]bool, len(escalations))
	for _, e := range escalations {
		allowedSlots[e.Slot] = true
	}
	settledSlots := map[string]bool{}
	var findings []CodeFinding
	rejected := 0
	for _, dec := range ParseCodeDecisions(content) {
		finding, wasRejected := adjudicateBYOLLMDecision(dec, allowedSlots, mask, settledSlots)
		if wasRejected {
			rejected++
		}
		if finding != nil {
			findings = append(findings, *finding)
		}
	}
	var remaining []CodeEscalation
	for _, e := range escalations {
		if !settledSlots[e.Slot] {
			remaining = append(remaining, e)
		}
	}
	return findings, remaining, rejected
}

func adjudicateBYOLLMDecision(dec ParsedCodeDecision, allowedSlots map[string]bool, mask *CodeMask, settledSlots map[string]bool) (*CodeFinding, bool) {
	if !allowedSlots[dec.Slot] {
		return nil, true
	}
	switch dec.Tag {
	case "PASS":
		if _, _, _, ok := lookupMaskedSlot(dec.Slot, mask); ok {
			settledSlots[dec.Slot] = true
			return nil, false
		}
		return nil, true
	case "ESCALATE":
		return nil, false
	default:
		f, _, verr := VerifyCodeDecision(dec, mask, StageBYOLLM, 0.85)
		if verr != nil {
			return nil, true
		}
		if f != nil {
			settledSlots[dec.Slot] = true
		}
		return f, false
	}
}

// ParseCodeDecisions parses strict 4-tag PASS/RECIPE/HYGIENE/ESCALATE lines.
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

var decisionKVKeys = []string{"slot", "rule", "recipe", "reason", "fix"}

func parseKV(s string) map[string]string {
	type kvSpan struct {
		key   string
		start int
		valAt int
	}
	spans := make([]kvSpan, 0, len(decisionKVKeys))
	for _, key := range decisionKVKeys {
		if idx := strings.Index(s, key+"="); idx >= 0 {
			spans = append(spans, kvSpan{key: key, start: idx, valAt: idx + len(key) + 1})
		}
	}
	slices.SortFunc(spans, func(a, b kvSpan) int { return cmp.Compare(a.start, b.start) })
	out := make(map[string]string, len(spans))
	for i, sp := range spans {
		end := len(s)
		if i+1 < len(spans) {
			end = spans[i+1].start
		}
		out[sp.key] = strings.TrimSpace(s[sp.valAt:end])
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
