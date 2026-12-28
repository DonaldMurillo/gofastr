package builtins

import (
	"cmp"
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Agent runs a sub-agent with the given prompt and returns its final assistant text.
type Agent struct{}

func (Agent) Name() string   { return "Agent" }
func (Agent) Mutating() bool { return true }
func (Agent) Description() string {
	return "Spawn a sub-agent with a focused prompt and return its final answer. Use for tasks that don't need the full conversation context, or to do parallelizable focused work. The sub-agent has the same tools but starts with an empty history. Inputs: prompt (required, what the sub-agent should do), description (short label for UI), system (optional extra system hint)."
}
func (Agent) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"prompt":{"type":"string","description":"The task the sub-agent should perform, phrased as a direct request."},"description":{"type":"string","description":"Short 3-5 word label shown in clients while the sub-agent runs."},"system":{"type":"string","description":"Optional extra system hint prepended to the sub-agent's history."}},"required":["prompt"],"additionalProperties":false}`)
}
func (Agent) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct{ Prompt, Description, System string }]("Agent", call.Input)
	if err != nil {
		return nil, err
	}
	if args.Prompt == "" {
		return errorResult("Agent: prompt is required"), nil
	}
	sp, ok := tool.SpawnerFromContext(ctx)
	if !ok {
		return errorResult("Agent: no spawner in dispatch context (engine wiring missing)"), nil
	}
	if depth := tool.SpawnDepthFromContext(ctx); depth >= tool.MaxSpawnDepth {
		return errf("Agent: refusing to spawn at depth %d (MaxSpawnDepth=%d). You are already inside a sub-agent: finish the work directly here instead of recursing further.", depth, tool.MaxSpawnDepth)
	}
	answer, err := sp.Spawn(ctx, args.System, args.Prompt)
	if err != nil {
		return errf("Agent: sub-agent failed: %v", err)
	}
	return textResult(cmp.Or(answer, "(sub-agent produced no final assistant text)")), nil
}
