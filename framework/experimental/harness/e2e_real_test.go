//go:build e2e_real

package harness

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/openrouter"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/zai"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

type staticToolSource struct{ tools []tool.Tool }

func (staticToolSource) Name() string                                 { return "static-test" }
func (s staticToolSource) Tools(context.Context) ([]tool.Tool, error) { return s.tools, nil }

type liveTurnResult struct {
	session                                             ids.SessionID
	text, endReason                                     string
	textDeltas, inputTokens, outputTokens, cacheReadTok int
	postToolText                                        bool
	toolCounts                                          map[string]int
	errors                                              []control.Error
}

func requireZAI(t *testing.T) *zai.Provider {
	t.Helper()
	key := os.Getenv("ZAI_API_KEY")
	if key == "" {
		t.Skip("ZAI_API_KEY not set")
	}
	cp := os.Getenv("ZAI_CODING_PLAN")
	return &zai.Provider{APIKey: key, CodingPlan: cp == "1" || cp == "true"}
}

func requireOpenRouter(t *testing.T) (*openrouter.Provider, string) {
	t.Helper()
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Skip("OPENROUTER_API_KEY not set")
	}
	model := os.Getenv("OPENROUTER_MODEL")
	if model == "" {
		model = "anthropic/claude-3.5-haiku"
	}
	return &openrouter.Provider{APIKey: key}, model
}

func runLiveTurn(t *testing.T, prov provider.Provider, model string, tools []tool.Tool, sysPrompt, prompt string, timeout time.Duration) liveTurnResult {
	t.Helper()
	reg := tool.NewRegistry()
	if len(tools) > 0 {
		mustNoErr(t, reg.Register(context.Background(), staticToolSource{tools: tools}))
	}
	sess := ids.NewSessionID()
	t.Cleanup(func() { builtins.ResetTasks(sess) })
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	eng := engine.NewEngine(sess, bus, prov, model, engine.NewDispatcher(bus, reg))
	for _, tl := range reg.List() {
		eng.Tools = append(eng.Tools, provider.ToolSchema{Name: tl.Name(), Description: tl.Description(), InputSchema: tl.InputSchema()})
	}
	if sysPrompt != "" {
		eng.Middleware = []engine.RequestMiddleware{engine.SystemPromptMiddleware(sysPrompt)}
	}
	mux := multiplex.New()
	mux.RegisterEngine(eng)
	c := inproc.New(ids.NewClientID(), control.IdentityHuman, bus, mux)
	mustNoErr(t, mux.Attach(sess, c))
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	sub := c.Subscribe(ctx)
	mustNoErr(t, sendPrompt(ctx, c, sess, prompt))
	res := liveTurnResult{session: sess, toolCounts: map[string]int{}}
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out (text=%d tools=%v)", len(res.text), res.toolCounts)
		case env := <-sub:
			if recordLiveEvent(&res, env) {
				return res
			}
		}
	}
}

func recordLiveEvent(res *liveTurnResult, env control.EventEnvelope) bool {
	ev, _ := control.DecodeEvent(env)
	switch v := ev.(type) {
	case control.TextDelta:
		res.text += v.Text
		res.textDeltas++
		if len(res.toolCounts) > 0 && v.Text != "" {
			res.postToolText = true
		}
	case control.ToolCallStarted:
		res.toolCounts[v.Tool]++
	case control.CostIncremented:
		res.inputTokens += v.InputTokens
		res.outputTokens += v.OutputTokens
		res.cacheReadTok += v.CacheTokens
	case control.Error:
		res.errors = append(res.errors, v)
	case control.TurnEnded:
		res.endReason = v.Reason
		return true
	}
	return false
}

func hasErrorReason(errs []control.Error, reason string) bool {
	for _, e := range errs {
		if e.Reason == reason {
			return true
		}
	}
	return false
}

const autoUsedSystemPrompt = "You are a coding agent with tools available.\n\nPLANNING — use TaskList for multi-step work:\nFor any request that needs more than ~2 discrete steps, CALL the TaskList tool FIRST with the steps you intend to take. Mark one step in_progress at a time, set activeForm to the present-progressive, and re-call TaskList to mark each step completed as you finish it."

func TestE2EReal_ZAI_GLM51(t *testing.T) {
	r := runLiveTurn(t, requireZAI(t), "glm-5.1", nil, "", "Reply with exactly the word PONG, nothing else.", 2*time.Minute)
	if len(r.errors) > 0 || !strings.Contains(strings.ToUpper(r.text), "PONG") || r.textDeltas == 0 || r.endReason == "" {
		t.Errorf("ZAI PONG failed: %+v", r)
	}
}

func TestE2EReal_ZAI_Models(t *testing.T) {
	models, err := requireZAI(t).Models(context.Background())
	mustNoErr(t, err)
	if len(models) == 0 || models[0].ID != "glm-5.1" {
		t.Errorf("models[0] = %+v, want glm-5.1", models)
	}
}

func TestE2EReal_ZAI_TaskList(t *testing.T) {
	prompt := `Use the TaskList tool to record this plan: (1) audit imports, (2) fix race in bus, (3) write changelog. Mark the first as in_progress and the others as pending. Use activeForm "Auditing imports" for the in-progress one. After the tool call, briefly confirm with one sentence.`
	r := runLiveTurn(t, requireZAI(t), "glm-5.1", []tool.Tool{builtins.TaskList{}}, "", prompt, 2*time.Minute)
	if len(r.errors) > 0 || r.toolCounts["TaskList"] == 0 {
		t.Fatalf("TaskList failed: %+v", r)
	}
	snap, _ := builtins.TaskListSnapshot(r.session)
	var inProg, pending int
	for _, it := range snap {
		switch it.Status {
		case "in_progress":
			inProg++
		case "pending":
			pending++
		}
	}
	if len(snap) < 3 || inProg == 0 || pending < 2 {
		t.Errorf("snapshot counts total=%d in_progress=%d pending=%d: %+v", len(snap), inProg, pending, snap)
	}
}

func TestE2EReal_ZAI_TaskList_AutoUsed(t *testing.T) {
	prompt := "I want to add a new feature to my Go project: (1) add a Config struct with three fields, (2) write a parser that loads it from a TOML file, (3) write a test for the parser. Plan this out before doing anything."
	if r := runLiveTurn(t, requireZAI(t), "glm-5.1", []tool.Tool{builtins.TaskList{}}, autoUsedSystemPrompt, prompt, 2*time.Minute); len(r.errors) > 0 || r.toolCounts["TaskList"] == 0 {
		t.Errorf("model did not auto-call TaskList: %+v", r)
	}
}

func TestE2EReal_ZAI_ToolSearch_Discovers(t *testing.T) {
	sys := "You are a coding agent. Your built-in capabilities are limited. If you need any tool to accomplish the user's request and you don't see one obviously matching, CALL the ToolSearch tool first with a short keyword query — it will return matching tools you can then use."
	prompt := "Before doing anything else, use the ToolSearch tool with query 'plan track progress'. Then use whichever tool it returns to record a 3-step plan for refactoring three files."
	if r := runLiveTurn(t, requireZAI(t), "glm-5.1", []tool.Tool{builtins.ToolSearch{}, builtins.TaskList{}}, sys, prompt, 3*time.Minute); len(r.errors) > 0 || r.toolCounts["ToolSearch"] == 0 || r.toolCounts["TaskList"] == 0 {
		t.Errorf("discovery flow failed: %+v", r)
	}
}

func TestE2EReal_ZAI_NoSubAgentCascade(t *testing.T) {
	sys := "You have TaskList, Agent, and WebFetch. Plan multi-step work with TaskList. For each independent search-style task, spawn an Agent. Don't keep replanning."
	prompt := "Create 3 tasks to search about three AI agent harnesses (mention any three by name). Execute each via a sub-agent. Don't keep replanning."
	if r := runLiveTurn(t, requireZAI(t), "glm-5.1", []tool.Tool{builtins.TaskList{}, builtins.Agent{}, builtins.WebFetch{}}, sys, prompt, 5*time.Minute); hasErrorReason(r.errors, "IterationLimit") || r.toolCounts["Agent"] > 6 || r.endReason != "complete" {
		t.Errorf("sub-agent cascade check failed: %+v", r)
	}
}

func TestE2EReal_OpenRouter_Chat(t *testing.T) {
	prov, model := requireOpenRouter(t)
	if r := runLiveTurn(t, prov, model, nil, "", "Reply with exactly the word PONG, nothing else.", 2*time.Minute); len(r.errors) > 0 || !strings.Contains(strings.ToUpper(r.text), "PONG") || r.outputTokens == 0 {
		t.Errorf("OpenRouter chat failed: %+v", r)
	}
}

func TestE2EReal_OpenRouter_Catalog(t *testing.T) {
	prov, _ := requireOpenRouter(t)
	models, err := prov.Models(context.Background())
	mustNoErr(t, err)
	priced := 0
	for _, m := range models {
		if m.Pricing.InputPerMTok > 0 || m.Pricing.OutputPerMTok > 0 {
			priced++
		}
	}
	if len(models) < 10 || priced == 0 {
		t.Errorf("OpenRouter catalog: %d models, %d priced", len(models), priced)
	}
}

func TestE2EReal_OpenRouter_CacheParseNoCrash(t *testing.T) {
	prov, _ := requireOpenRouter(t)
	if r := runLiveTurn(t, prov, "anthropic/claude-3.5-haiku", nil, "", "Say 'ok'.", 2*time.Minute); len(r.errors) > 0 || r.endReason == "" {
		t.Errorf("OpenRouter cache parse failed: %+v", r)
	}
}

func TestE2EReal_OpenRouter_TaskList(t *testing.T) {
	prov, model := requireOpenRouter(t)
	if r := runLiveTurn(t, prov, model, []tool.Tool{builtins.TaskList{}}, "You have a TaskList tool. For multi-step requests call it FIRST with the plan.", "Plan three steps to add a Config struct, parse it from TOML, and write a test. Use the TaskList tool.", 2*time.Minute); r.toolCounts["TaskList"] == 0 {
		t.Errorf("OpenRouter did not call TaskList: %+v", r)
	}
}

func TestE2EReal_OpenRouter_AssistantOnlyToolCalls(t *testing.T) {
	prov, model := requireOpenRouter(t)
	if r := runLiveTurn(t, prov, model, []tool.Tool{builtins.Read{}}, "", "Use the Read tool to read /etc/hosts. Just call the tool, no extra explanation.", 90*time.Second); r.toolCounts["Read"] == 0 || hasErrorReason(r.errors, "EmptyResponse") || !r.postToolText {
		t.Errorf("OpenRouter assistant-only tool call failed: %+v", r)
	}
}
