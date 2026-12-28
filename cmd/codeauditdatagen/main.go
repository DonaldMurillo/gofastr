// Command codeauditdatagen generates balanced ChatML fine-tuning data and
// held-out evaluation prompts for GoFastr Code Audit S1 (`code-audit-prompt-v1`
// -> `code-audit-output-v1`), used to train the pure-Go GGUF Pass 2 model.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRow struct {
	Messages []chatMessage `json:"messages"`
}

type evalPrompt struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	System   string   `json:"system"`
	Prompt   string   `json:"prompt"`
	Expected []string `json:"expected"`
}

var (
	publicRoutes = []struct {
		pattern string
		signal  string
	}{
		{"/health", "health(pub)"},
		{"/healthz", "healthz(pub)"},
		{"/ready", "ready(pub)"},
		{"/pricing", "pricing(pub)"},
		{"/about", "about(pub)"},
		{"/contact", "contact(pub)"},
		{"/docs", "docs(pub)"},
		{"/docs/getting-started", "docs(pub)"},
		{"/blog", "blog(pub)"},
		{"/blog/changelog", "blog(pub)"},
		{"/login", "login(pub)"},
		{"/signin", "signin(pub)"},
		{"/signup", "signup(pub)"},
		{"/terms", "terms(pub)"},
		{"/privacy", "privacy(pub)"},
		{"/faq", "faq(pub)"},
		{"/catalog", "catalog(pub)"},
		{"/catalog/items", "catalog(pub),items(pub)"},
		{"/status", "status(pub)"},
	}

	privateRoutes = []struct {
		pattern string
		signal  string
	}{
		{"/customers", "customers(priv)"},
		{"/customers/{id}", "customers(priv)"},
		{"/orders", "orders(priv)"},
		{"/orders/{id}", "orders(priv)"},
		{"/payments", "payments(priv)"},
		{"/payouts", "payouts(priv)"},
		{"/transactions", "transactions(priv)"},
		{"/subscriptions", "subscriptions(priv)"},
		{"/members", "members(priv)"},
		{"/team", "team(priv)"},
		{"/teams/{id}", "teams(priv)"},
		{"/org/members", "org(priv),members(priv)"},
		{"/workspaces", "workspaces(priv)"},
		{"/exports", "exports(priv)"},
		{"/export/csv", "export(priv)"},
		{"/messages", "messages(priv)"},
		{"/inbox", "inbox(priv)"},
		{"/profile", "profile(priv)"},
		{"/tokens", "tokens(priv)"},
		{"/credentials", "credentials(priv)"},
		{"/webhooks", "webhooks(priv)"},
		{"/logs", "logs(priv)"},
		{"/internal/ops", "internal(priv)"},
		{"/staff/queue", "staff(priv)"},
		{"/backoffice", "backoffice(priv)"},
		{"/patients", "patients(priv)"},
		{"/claims", "claims(priv)"},
		{"/payroll", "payroll(priv)"},
		{"/hr/directory", "hr(priv)"},
	}

	ambiguousRoutes = []struct {
		pattern string
		signal  string
	}{
		{"/reports", "reports(priv)"},
		{"/reports/weekly", "reports(priv)"},
		{"/analytics", "analytics(priv)"},
		{"/analytics/overview", "analytics(priv)"},
		{"/dashboard", "dashboard(priv)"},
		{"/records", "records(priv)"},
		{"/notifications", "notifications(priv)"},
		{"/items/dashboard", "items(pub),dashboard(priv)"},
		{"/catalog/orders", "catalog(pub),orders(priv)"},
		{"/docs/internal", "docs(pub),internal(priv)"},
		{"/status/logs", "status(pub),logs(priv)"},
		{"/search/customers", "search(pub),customers(priv)"},
	}
)

func main() {
	outDir := flag.String("out", ".", "Output directory for train.jsonl, val.jsonl, and eval_prompts.jsonl")
	nTrain := flag.Int("train", 3600, "Number of training examples")
	nVal := flag.Int("val", 400, "Number of validation examples")
	nEval := flag.Int("eval", 100, "Number of held-out evaluation prompts")
	seed := flag.Int64("seed", 20261225, "Deterministic PRNG seed")
	flag.Parse()

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", *outDir, err)
		os.Exit(1)
	}

	rng := rand.New(rand.NewSource(*seed))
	trainRows, valRows, evalRows, err := generateSplits(rng, *nTrain, *nVal, *nEval)
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate splits: %v\n", err)
		os.Exit(1)
	}
	if err := writeJSONLFile(filepath.Join(*outDir, "train.jsonl"), trainRows); err != nil {
		fmt.Fprintf(os.Stderr, "write train.jsonl: %v\n", err)
		os.Exit(1)
	}
	if err := writeJSONLFile(filepath.Join(*outDir, "val.jsonl"), valRows); err != nil {
		fmt.Fprintf(os.Stderr, "write val.jsonl: %v\n", err)
		os.Exit(1)
	}
	if err := writeJSONLFile(filepath.Join(*outDir, "eval_prompts.jsonl"), evalRows); err != nil {
		fmt.Fprintf(os.Stderr, "write eval_prompts.jsonl: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Generated train=%d val=%d eval=%d in %s\n", len(trainRows), len(valRows), len(evalRows), *outDir)
}

func writeJSONLFile[T any](path string, rows []T) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

func generateSplits(rng *rand.Rand, nTrain, nVal, nEval int) ([]chatRow, []chatRow, []evalPrompt, error) {
	if nTrain < 0 || nVal < 0 || nEval < 0 {
		return nil, nil, nil, fmt.Errorf("split counts must be >= 0 (got train=%d val=%d eval=%d)", nTrain, nVal, nEval)
	}
	seen := map[string]bool{}
	evalRows := make([]evalPrompt, 0, nEval)
	for i := 0; i < nEval; i++ {
		prompt, expected, cat, err := sampleUniqueExample(rng, i, seen)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("eval[%d]: %w", i, err)
		}
		evalRows = append(evalRows, evalPrompt{
			ID:       fmt.Sprintf("code-eval-%03d", i+1),
			Category: cat,
			System:   codeaudit.CodeSystemPrompt,
			Prompt:   prompt,
			Expected: expected,
		})
	}
	valRows, err := sampleChatSplit(rng, nVal, seen)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("val: %w", err)
	}
	trainRows, err := sampleChatSplit(rng, nTrain, seen)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("train: %w", err)
	}
	return trainRows, valRows, evalRows, nil
}

func sampleChatSplit(rng *rand.Rand, n int, seen map[string]bool) ([]chatRow, error) {
	rows := make([]chatRow, 0, n)
	for i := 0; i < n; i++ {
		prompt, expected, _, err := sampleUniqueExample(rng, i, seen)
		if err != nil {
			return nil, err
		}
		rows = append(rows, chatRow{
			Messages: []chatMessage{
				{Role: "system", Content: codeaudit.CodeSystemPrompt},
				{Role: "user", Content: prompt},
				{Role: "assistant", Content: strings.Join(expected, "\n")},
			},
		})
	}
	return rows, nil
}

func sampleUniqueExample(rng *rand.Rand, idx int, seen map[string]bool) (string, []string, string, error) {
	for attempt := 0; attempt < 256; attempt++ {
		prompt, expected, cat := sampleExample(rng, idx)
		if !seen[prompt] {
			seen[prompt] = true
			return prompt, expected, cat, nil
		}
	}
	return "", nil, "", fmt.Errorf("unable to sample unique prompt for category index %d", idx%8)
}

func sampleExample(rng *rand.Rand, idx int) (prompt string, expected []string, category string) {
	// Balance across 8 distinct categories so the small model learns PASS, RECIPE, HYGIENE,
	// ESCALATE, and multi-slot combinations without class collapse.
	switch idx % 8 {
	case 0:
		return samplePublicPass(rng)
	case 1:
		return sampleUnguardedPrivateGet(rng)
	case 2:
		return sampleBorderlineEscalate(rng)
	case 3:
		return sampleUIKitUnderUse(rng)
	case 4:
		return sampleUnscopedTenantSQL(rng)
	case 5:
		return sampleInterpolatedSQL(rng)
	case 6:
		return sampleMultiSlotCombo(rng)
	default:
		return sampleMixedPassAndIssue(rng)
	}
}

func appHeader(hasAuth, hasTenant bool, entities, tenantEnt, ownerEnt, routes, guardedWrites, kit, html int) string {
	return fmt.Sprintf(
		"code-audit-prompt-v1\nAPP auth=%t tenant=%t entities=%d(tenant=%d,owner=%d) routes=%d(guarded_writes=%d) ui(kit=%d,html=%d)",
		hasAuth, hasTenant, entities, tenantEnt, ownerEnt, routes, guardedWrites, kit, html,
	)
}

func samplePublicPass(rng *rand.Rand) (string, []string, string) {
	hasAuth := rng.Intn(2) == 1
	hasTenant := hasAuth && rng.Intn(2) == 1
	pub := publicRoutes[rng.Intn(len(publicRoutes))]
	slot := fmt.Sprintf("$ROUTE%d", rng.Intn(4))
	kit := 12 + rng.Intn(60)
	html := 2 + rng.Intn(10)
	tenantEnt := 0
	if hasTenant {
		tenantEnt = 1 + rng.Intn(3)
	}
	hdr := appHeader(hasAuth, hasTenant, tenantEnt+1, tenantEnt, 0, 3+rng.Intn(5), 2, kit, html)
	line := fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, pub.pattern, pub.signal)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("PASS: %s is an intentionally public route and kit UI is in use", slot),
	}, "public_pass"
}

func sampleUnguardedPrivateGet(rng *rand.Rand) (string, []string, string) {
	hasAuth := true
	hasTenant := rng.Intn(2) == 1
	priv := privateRoutes[rng.Intn(len(privateRoutes))]
	slot := fmt.Sprintf("$ROUTE%d", rng.Intn(5))
	tenantEnt := 0
	if hasTenant {
		tenantEnt = 1 + rng.Intn(4)
	}
	hdr := appHeader(hasAuth, hasTenant, tenantEnt+2, tenantEnt, 1, 4+rng.Intn(6), 3, 20+rng.Intn(40), 4)
	line := fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, priv.pattern, priv.signal)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.unguarded_private_get reason=Unguarded internal or customer GET route in authenticated app fix=Mount %s inside a guarded route group with routegroup.WithAccess or auth.RequireAuth.", slot, slot),
	}, "private_get_hygiene"
}

func sampleBorderlineEscalate(rng *rand.Rand) (string, []string, string) {
	hasAuth := true
	hasTenant := rng.Intn(2) == 1
	amb := ambiguousRoutes[rng.Intn(len(ambiguousRoutes))]
	slot := fmt.Sprintf("$ROUTE%d", rng.Intn(5))
	tenantEnt := 0
	if hasTenant {
		tenantEnt = 1 + rng.Intn(2)
	}
	hdr := appHeader(hasAuth, hasTenant, tenantEnt+2, tenantEnt, 0, 3+rng.Intn(5), 2, 18+rng.Intn(30), 4)
	line := fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", slot, amb.pattern, amb.signal)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("ESCALATE: slot=%s reason=Borderline route visibility for %s requires confirming whether this view is public or authenticated", slot, amb.pattern),
	}, "borderline_escalate"
}

func sampleUIKitUnderUse(rng *rand.Rand) (string, []string, string) {
	hasAuth := rng.Intn(2) == 1
	slot := fmt.Sprintf("$FILE%d", rng.Intn(5))
	htmlCalls := 12 + rng.Intn(40)
	hdr := appHeader(hasAuth, false, 1+rng.Intn(3), 0, 0, 3+rng.Intn(4), 1, 0, htmlCalls+4)
	line := fmt.Sprintf("SLOT %s kind=file html_calls=%d kit_calls=0 sql=none", slot, htmlCalls)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("RECIPE: slot=%s recipe=ui-components reason=File builds UI with %d low-level core-ui/html calls and zero framework/ui kit components fix=Compose ui.Stack, ui.PageHeader, ui.Card, ui.DataTable, ui.FilterToolbar, and ui.Form from framework/ui.", slot, htmlCalls),
	}, "ui_kit_recipe"
}

func sampleUnscopedTenantSQL(rng *rand.Rand) (string, []string, string) {
	slot := fmt.Sprintf("$FILE%d", rng.Intn(5))
	tenantEnt := 1 + rng.Intn(4)
	hdr := appHeader(true, true, tenantEnt+1, tenantEnt, 0, 4+rng.Intn(4), 3, 25+rng.Intn(30), 3)
	line := fmt.Sprintf("SLOT %s kind=file html_calls=0 kit_calls=0 sql=unscoped_tenant_select", slot)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.unscoped_tenant_query reason=Direct SQL SELECT in a multi-tenant app omits tenant_id filtering fix=Use app.Reader or the entity typed repository, or filter explicitly by tenant.GetTenantID(ctx).", slot),
	}, "unscoped_tenant_sql"
}

func sampleInterpolatedSQL(rng *rand.Rand) (string, []string, string) {
	hasAuth := rng.Intn(2) == 1
	hasTenant := hasAuth && rng.Intn(2) == 1
	slot := fmt.Sprintf("$FILE%d", rng.Intn(5))
	tenantEnt := 0
	if hasTenant {
		tenantEnt = 1 + rng.Intn(4)
	}
	ownerEnt := rng.Intn(3)
	entities := tenantEnt + ownerEnt + 1 + rng.Intn(4)
	routes := 3 + rng.Intn(10)
	guarded := 1 + rng.Intn(routes)
	hdr := appHeader(hasAuth, hasTenant, entities, tenantEnt, ownerEnt, routes, guarded, 10+rng.Intn(50), 2+rng.Intn(12))
	line := fmt.Sprintf("SLOT %s kind=file html_calls=0 kit_calls=0 sql=interpolated", slot)
	return hdr + "\n" + line, []string{
		fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.raw_sql_interpolation reason=Direct SQL query is constructed with string concatenation or fmt.Sprintf fix=Use parameterized query placeholders (?, $1) or the typed entity repository.", slot),
	}, "interpolated_sql"
}

func sampleMultiSlotCombo(rng *rand.Rand) (string, []string, string) {
	priv := privateRoutes[rng.Intn(len(privateRoutes))]
	amb := ambiguousRoutes[rng.Intn(len(ambiguousRoutes))]
	rSlot0 := "$ROUTE0"
	rSlot1 := "$ROUTE1"
	fSlot := fmt.Sprintf("$FILE%d", 1+rng.Intn(3))
	htmlCalls := 14 + rng.Intn(24)

	var lines []string
	var expected []string

	if rng.Intn(2) == 0 {
		tenantEnt := 1 + rng.Intn(4)
		routes := 4 + rng.Intn(8)
		hdr := appHeader(true, true, tenantEnt+1+rng.Intn(3), tenantEnt, rng.Intn(2), routes, 1+rng.Intn(routes), 0, htmlCalls+2+rng.Intn(10))
		lines = append(lines,
			hdr,
			fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", rSlot0, priv.pattern, priv.signal),
			fmt.Sprintf("SLOT %s kind=file html_calls=%d kit_calls=0 sql=unscoped_tenant_select", fSlot, htmlCalls),
		)
		expected = append(expected,
			fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.unguarded_private_get reason=Unguarded internal or customer GET route in authenticated app fix=Mount %s inside a guarded route group with routegroup.WithAccess or auth.RequireAuth.", rSlot0, rSlot0),
			fmt.Sprintf("RECIPE: slot=%s recipe=ui-components reason=File builds UI with %d low-level core-ui/html calls and zero framework/ui kit components fix=Compose ui.Stack, ui.PageHeader, ui.Card, ui.DataTable, ui.FilterToolbar, and ui.Form from framework/ui.", fSlot, htmlCalls),
			fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.unscoped_tenant_query reason=Direct SQL SELECT in a multi-tenant app omits tenant_id filtering fix=Use app.Reader or the entity typed repository, or filter explicitly by tenant.GetTenantID(ctx).", fSlot),
		)
	} else {
		routes := 4 + rng.Intn(8)
		hdr := appHeader(true, false, 2+rng.Intn(4), 0, 1+rng.Intn(3), routes, 1+rng.Intn(routes), 12+rng.Intn(40), 2+rng.Intn(10))
		lines = append(lines,
			hdr,
			fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", rSlot0, priv.pattern, priv.signal),
			fmt.Sprintf("SLOT %s kind=route method=GET pattern=%s guarded=false signals=%s", rSlot1, amb.pattern, amb.signal),
			fmt.Sprintf("SLOT %s kind=file html_calls=0 kit_calls=0 sql=interpolated", fSlot),
		)
		expected = append(expected,
			fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.unguarded_private_get reason=Unguarded internal or customer GET route in authenticated app fix=Mount %s inside a guarded route group with routegroup.WithAccess or auth.RequireAuth.", rSlot0, rSlot0),
			fmt.Sprintf("ESCALATE: slot=%s reason=Borderline route visibility for %s requires confirming whether this view is public or authenticated", rSlot1, amb.pattern),
			fmt.Sprintf("HYGIENE: slot=%s rule=code.s1.raw_sql_interpolation reason=Direct SQL query is constructed with string concatenation or fmt.Sprintf fix=Use parameterized query placeholders (?, $1) or the typed entity repository.", fSlot),
		)
	}
	return strings.Join(lines, "\n"), expected, "multi_slot_combo"
}

func sampleMixedPassAndIssue(rng *rand.Rand) (string, []string, string) {
	pub := publicRoutes[rng.Intn(len(publicRoutes))]
	priv := privateRoutes[rng.Intn(len(privateRoutes))]
	tenantEnt := 1 + rng.Intn(4)
	routes := 4 + rng.Intn(8)
	hdr := appHeader(true, true, tenantEnt+1+rng.Intn(3), tenantEnt, rng.Intn(2), routes, 1+rng.Intn(routes), 15+rng.Intn(45), 2+rng.Intn(10))
	lines := []string{
		hdr,
		fmt.Sprintf("SLOT $ROUTE0 kind=route method=GET pattern=%s guarded=false signals=%s", pub.pattern, pub.signal),
		fmt.Sprintf("SLOT $ROUTE1 kind=route method=GET pattern=%s guarded=false signals=%s", priv.pattern, priv.signal),
	}
	return strings.Join(lines, "\n"), []string{
		"HYGIENE: slot=$ROUTE1 rule=code.s1.unguarded_private_get reason=Unguarded internal or customer GET route in authenticated app fix=Mount $ROUTE1 inside a guarded route group with routegroup.WithAccess or auth.RequireAuth.",
	}, "mixed_pub_priv"
}
