package appgen

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/openapi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func statesFixtureDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{
		{
			Name:  "invoices",
			Table: "invoices",
			Fields: []framework.FieldDeclaration{
				{Name: "number", Type: "string", Required: true},
				{Name: "amount", Type: "decimal"},
				{Name: "status", Type: "enum", Values: []string{"draft", "open", "paid", "void"}, Default: "draft"},
				{Name: "paid_on", Type: "date"},
			},
			States: &framework.StatesConfig{
				Field:   "status",
				Initial: []string{"draft", "open"},
				Transitions: []framework.Transition{
					{Key: "issue", From: []string{"draft"}, To: "open"},
					{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
					{Key: "void", From: []string{"draft", "open"}, To: "void"},
					{Key: "mark_overdue", From: []string{"open"}, To: "open", System: true},
				},
			},
		},
	}
}

func TestCLIRendersTransitionCommands(t *testing.T) {
	t.Parallel()
	spec, err := buildCLISpec(statesFixtureDecls(), CliOptions{Binary: "myapp"}, "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	files := RenderCLIFiles(spec)
	joined := filesByName(files)
	assertFileContains(t, joined, "invoices.gen.go",
		`{name: "invoices pay", summary: "move status from open to paid, stamps paid_on", run: runInvoicesPay}`,
		`{name: "invoices issue", summary: "move status from draft to open", run: runInvoicesIssue}`,
		`{name: "invoices void", summary: "move status from draft or open to void", run: runInvoicesVoid}`,
		"func runInvoicesPay(args []string) int {\n\treturn runTransitionVerb(\"invoices pay\", \"/invoices\", \"pay\", []string{\"id\"}, args)\n}",
	)
	assertFileNotContains(t, joined, "invoices.gen.go", "mark_overdue", "markOverdue")
	assertFileContains(t, joined, "verbs.gen.go",
		"func runTransitionVerb(cmd, base, key string, keys, args []string) int {",
		`path := base + "/" + tail + "/transitions/" + url.PathEscape(key)`,
		"g.client.Do(g.ctx, http.MethodPost, path, map[string]any{}, &out)",
	)
	if _, err := FileSetFromGeneratedFiles(files, "cli"); err != nil {
		t.Fatalf("generated CLI does not parse: %v", err)
	}
}

func TestTypedClientRendersTransitionMethods(t *testing.T) {
	t.Parallel()
	out := renderClient(statesFixtureDecls())
	assertContains(t, out,
		"func (c *Client) PayInvoices(ctx context.Context, id string) (Invoices, error) {",
		`path := "/invoices/"+url.PathEscape(id)+"/transitions/"+url.PathEscape("pay")`,
		"return singleAs[Invoices](ctx, c, http.MethodPost, path, moveBody)",
		"func (c *Client) VoidInvoices(ctx context.Context, id string) (Invoices, error) {",
		"func (c *Client) IssueInvoices(ctx context.Context, id string) (Invoices, error) {",
		"var moveBody = map[string]any{}",
	)
	assertNotContains(t, out, "MarkOverdue")
}

func TestTypedClientNoMovesNoMoveBody(t *testing.T) {
	t.Parallel()
	decls := statesFixtureDecls()
	decls[0].States = nil
	assertNotContains(t, renderClient(decls), "moveBody")
}

func TestJSSDKRendersTransitionBindings(t *testing.T) {
	t.Parallel()
	opts := SdkOptions{name: "myapp", sdkVersion: "1.2.3"}
	spec, err := buildSDKSpec(statesFixtureDecls(), &opts)
	mustNoErr(t, err, "buildSDKSpec")
	files := filesByName(renderSDKJSFiles(spec))
	assertFileContains(t, files, "client.js",
		`this["invoices"]["pay"] = (id) => this["invoices"].transition(id, "pay");`,
		`this["invoices"]["void"] = (id) => this["invoices"].transition(id, "void");`,
		"async transition(id, key) {",
	)
	assertFileNotContains(t, files, "client.js", `"mark_overdue"`)
	assertFileContains(t, files, "client.d.ts",
		"transition(id: TKey, key: string): Promise<T>;",
		"export interface InvoicesMoves {",
		"pay(id: string): Promise<Invoices>;",
		"readonly invoices: Resource<Invoices, InvoicesInput, InvoicesPatch> & InvoicesMoves;",
	)
}

func TestOpenAPICLIRendersMovesFromSpec(t *testing.T) {
	t.Parallel()
	ent := entity.Define("invoices", entity.EntityConfig{
		Name:  "invoices",
		Table: "invoices",
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "paid", "void"}, Default: "draft"},
			{Name: "paid_on", Type: schema.Date},
		},
		States: &entity.StatesConfig{
			Field:   "status",
			Initial: []string{"draft", "open"},
			Transitions: []entity.Transition{
				{Key: "issue", From: []string{"draft"}, To: "open"},
				{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
				{Key: "mark_overdue", From: []string{"open"}, To: "open", System: true},
			},
		},
	}.WithTimestamps(false))
	raw, err := json.Marshal(openapi.EntityOpenAPI(staticRegistry{ent}, "Test", "1.0.0", nil).Build())
	mustNoErr(t, err, "marshal spec")
	var doc map[string]any
	mustNoErr(t, json.Unmarshal(raw, &doc), "unmarshal spec")
	spec, err := BuildOpenAPICLISpec(doc, cliGateOptions(), "example.com/app/cli/internal/client")
	mustNoErr(t, err, "buildOpenAPICLISpec over the emitted spec")
	var pay *cliOp
	for i, op := range spec.Ops {
		if op.ID == "pay_invoices" {
			pay = &spec.Ops[i]
		}
		if op.ID == "mark_overdue_invoices" {
			t.Error("from-openapi CLI derived a command for the System move; the spec documents none")
		}
	}
	if pay == nil {
		t.Fatal("from-openapi CLI has no pay operation")
	}
	if pay.PathTemplate != "/invoices/{id}/transitions/pay" || pay.Method != "POST" {
		t.Errorf("pay op = %s %s, want POST /invoices/{id}/transitions/pay", pay.Method, pay.PathTemplate)
	}
	if len(pay.PathParams) != 1 || pay.PathParams[0].Name != "id" {
		t.Errorf("pay path params = %+v, want the id", pay.PathParams)
	}
}

type staticRegistry struct{ ent *entity.Entity }

func (r staticRegistry) All() map[string]*entity.Entity {
	return map[string]*entity.Entity{r.ent.GetName(): r.ent}
}

func (r staticRegistry) AllSorted() []*entity.Entity { return []*entity.Entity{r.ent} }

func (r staticRegistry) Get(name string) (*entity.Entity, error) {
	if name == r.ent.GetName() {
		return r.ent, nil
	}
	return nil, fmt.Errorf("entity not found: %s", name)
}

func TestCLIMoveSummaryDropsControlBytes(t *testing.T) {
	t.Parallel()
	decls := statesFixtureDecls()
	decls[0].Fields[2].Values = []string{"draft", "open\x1b[2J", "paid\u009b31m", "void\u202e\n"}
	decls[0].States.Initial = []string{"draft"}
	decls[0].States.Transitions = []framework.Transition{
		{Key: "pay", From: []string{"open\x1b[2J"}, To: "paid\u009b31m"},
		{Key: "void", From: []string{"draft"}, To: "void\u202e\n"},
	}
	spec, err := buildCLISpec(decls, CliOptions{Binary: "myapp"}, "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	got := map[string]string{}
	for _, tr := range spec.Entities[0].Transitions {
		got[tr.Key] = tr.Summary
	}
	if got["pay"] != "move status from open[2J to paid31m" || got["void"] != "move status from draft to void" {
		t.Fatalf("summaries = %q", got)
	}
}

func TestGeneratorsRefuseBadTransitionKeys(t *testing.T) {
	t.Parallel()
	cases := map[string][]framework.Transition{
		"uppercase key":         {{Key: "Pay", From: []string{"draft"}, To: "paid"}},
		"double underscore key": {{Key: "mark__paid", From: []string{"draft"}, To: "paid"}},
		"verb key":              {{Key: "patch", From: []string{"draft"}, To: "paid"}},
		"batch verb key":        {{Key: "batch_update", From: []string{"draft"}, To: "paid"}},
		"duplicate key":         {{Key: "pay", From: []string{"draft"}, To: "paid"}, {Key: "pay", From: []string{"draft"}, To: "void"}},
		"js member key":         {{Key: "transition", From: []string{"draft"}, To: "paid"}},
		"openapi id key":        {{Key: "events", From: []string{"draft"}, To: "paid"}},
	}
	for name, moves := range cases {
		decls := statesFixtureDecls()
		decls[0].States.Transitions = moves
		if _, err := buildCLISpec(decls, CliOptions{Binary: "myapp"}, "example.com/app/entities/client"); err == nil {
			t.Errorf("CLI accepted %s", name)
		}
		opts := SdkOptions{name: "myapp"}
		if _, err := buildSDKSpec(decls, &opts); err == nil {
			t.Errorf("SDK accepted %s", name)
		}
	}
}

func TestRenderGeneratedProjectRefusesBadStates(t *testing.T) {
	t.Parallel()
	decls := statesFixtureDecls()
	decls[0].States.Transitions[0].Key = "patch"
	_, err := RenderGeneratedProject(decls)
	assertErrContains(t, err, "RenderGeneratedProject", `key "patch" is reserved`)
}

func TestGeneratedCommentsKeepDeclarationDataInert(t *testing.T) {
	const goProbe = "paid\nfunc init() { panic(\"pwned-go\") } //"
	const closeProbe = "void*/"
	decls := []framework.EntityDeclaration{{
		Name:  "invoices",
		Table: "invoices",
		Fields: []framework.FieldDeclaration{
			{Name: "number", Type: "string", Required: true},
			{Name: "status", Type: "enum", Values: []string{"draft", "open", goProbe, closeProbe}, Default: "draft"},
			{Name: "paid_on", Type: "date"},
		},
		States: &framework.StatesConfig{
			Field:   "status",
			Initial: []string{"draft"},
			Transitions: []framework.Transition{
				{Key: "pay", Label: "Pay\nfunc init() { panic(\"pwned-label\") } //", From: []string{"open"}, To: goProbe, Stamp: "paid_on"},
				{Key: "close", From: []string{"open"}, To: closeProbe},
			},
		},
	}}
	clientSrc := renderClient(decls)
	assertContains(t, clientSrc, `func init() { panic("pwned-go") }`)
	assertNoLivePayload(t, "client.go", clientSrc)
	buildProbeClient(t, clientSrc)
	spec, err := buildCLISpec(decls, CliOptions{Binary: "myapp"}, "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	for _, f := range RenderCLIFiles(spec) {
		assertNoLivePayload(t, f.Name, f.Content)
	}
	opts := SdkOptions{name: "myapp"}
	sdkSpec, err := buildSDKSpec(decls, &opts)
	mustNoErr(t, err, "buildSDKSpec")
	jsFiles := renderSDKJSFiles(sdkSpec)
	for _, f := range jsFiles {
		assertNoLivePayload(t, f.Name, f.Content)
	}
	assertFileContains(t, filesByName(jsFiles), "client.d.ts",
		"void* /",
		"close(id: string): Promise<Invoices>;",
	)
}

func buildProbeClient(t *testing.T, clientSrc string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("no go toolchain: %v", err)
	}
	dir := t.TempDir()
	initStandaloneGoMod(t, dir, "probe")
	mustWriteFile(t, filepath.Join(dir, "client", "client.go"), clientSrc)
	build := exec.Command("go", "build", "./...")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("sanitized client does not compile:\n%s", out)
	}
}

func assertNoLivePayload(t *testing.T, name, src string) {
	t.Helper()
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "func init()") {
			t.Errorf("%s: payload escaped the comment and compiles as live code:\n%s", name, line)
		}
		if strings.HasPrefix(trimmed, "/**") {
			if i := strings.Index(trimmed, "*/"); i >= 0 && i != len(trimmed)-2 {
				t.Errorf("%s: block comment closed early by declaration data:\n%s", name, line)
			}
		}
	}
}

func shapeBody(t *testing.T, src, open string) string {
	t.Helper()
	i := strings.Index(src, open)
	if i < 0 {
		t.Fatalf("missing %q", open)
	}
	rest := src[i:]
	if strings.HasSuffix(open, "{") {
		if j := strings.Index(rest, "\n}\n"); j >= 0 {
			return rest[:j]
		}
	}
	return rest[:strings.Index(rest, "\n")]
}

func renderStatesShapes(t *testing.T, advisory bool) (goSrc, dts string) {
	t.Helper()
	decls := statesFixtureDecls()
	decls[0].States.Advisory = advisory
	goSrc = renderClient(decls)
	opts := SdkOptions{name: "myapp", sdkVersion: "1.2.3"}
	spec, err := buildSDKSpec(decls, &opts)
	mustNoErr(t, err, "buildSDKSpec")
	return goSrc, filesByName(renderSDKJSFiles(spec))["client.d.ts"]
}

func TestTypedWriteShapesDropGuarded(t *testing.T) {
	t.Parallel()
	goSrc, dts := renderStatesShapes(t, false)
	input := shapeBody(t, goSrc, "type InvoicesInput struct {")
	assertContains(t, input, "Status ")
	assertNotContains(t, input, "PaidOn")
	for _, open := range []string{"type InvoicesPatch struct {", "type InvoicesBatchPatch struct {"} {
		body := shapeBody(t, goSrc, open)
		assertNotContains(t, body, "Status ", "PaidOn")
		assertContains(t, body, "Number ")
	}
	tsInput := shapeBody(t, dts, "export interface InvoicesInput {")
	assertContains(t, tsInput, "status?:")
	assertNotContains(t, tsInput, "paidOn")
	assertContains(t, dts, `export type InvoicesPatch = Partial<Omit<InvoicesInput, "status">>;`)
}

func TestCLIFlagsDropStamp(t *testing.T) {
	t.Parallel()
	for _, advisory := range []bool{false, true} {
		decls := statesFixtureDecls()
		decls[0].States.Advisory = advisory
		spec, err := buildCLISpec(decls, CliOptions{Binary: "myapp"}, "example.com/app/entities/client")
		mustNoErr(t, err, "buildCLISpec")
		src := filesByName(RenderCLIFiles(spec))["invoices.gen.go"]
		table := shapeBody(t, src, "var invoicesMutationFields = []mutationField{")
		assertContains(t, table, `{flag: "status"`)
		if got := strings.Contains(table, `{flag: "paid-on"`); got != advisory {
			t.Errorf("advisory=%v: paid-on flag present=%v:\n%s", advisory, got, table)
		}
	}
}

func TestAdvisoryWriteShapesKeepAll(t *testing.T) {
	t.Parallel()
	goSrc, dts := renderStatesShapes(t, true)
	for _, open := range []string{"type InvoicesInput struct {", "type InvoicesPatch struct {", "type InvoicesBatchPatch struct {"} {
		assertContains(t, shapeBody(t, goSrc, open), "Status ", "PaidOn")
	}
	assertContains(t, dts, "export type InvoicesPatch = Partial<InvoicesInput>;")
}

//gofastr:test-reads internal/analyzers/ cmd/vettool/
func TestGeneratedCLIWithStatesPassesRepoVettool(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("no go toolchain: %v", err)
	}
	spec, err := buildCLISpec(statesFixtureDecls(), CliOptions{Binary: "myapp"}, "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	dir := t.TempDir()
	initLocalGoMod(t, dir, "example.com/app")
	mustWriteFile(t, filepath.Join(dir, "entities", "client", "client.go"), renderClient(statesFixtureDecls()))
	for _, f := range RenderCLIFiles(spec) {
		mustWriteFile(t, filepath.Join(dir, "cli", f.Name), f.Content)
	}
	runRepoVettool(t, dir, "states-fixture generated CLI")
}
