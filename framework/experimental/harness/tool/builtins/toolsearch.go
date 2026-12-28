package builtins

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// ToolSearch ranks the dispatch context's registered tools against a query and returns the best matches with their schemas.
type ToolSearch struct{}

var searchStopWords = strings.Fields("a an the to for of in on with and or i want need")

func (ToolSearch) Name() string   { return "ToolSearch" }
func (ToolSearch) Mutating() bool { return false }
func (ToolSearch) Description() string {
	return "Discover tools available in this harness. Pass a query (a few words describing the capability you want, e.g. 'read file', 'spawn sub-agent', 'list directory'). Returns the top-matching tools with their schemas so you can call them directly. Use when you're unsure whether a capability exists or need a tool you don't see in your immediate context."
}
func (ToolSearch) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"query":{"type":"string","description":"Free-text description of the capability you want."},"limit":{"type":"integer","minimum":1,"maximum":50,"description":"Max results (default 8)."}},"required":["query"],"additionalProperties":false}`)
}
func (ToolSearch) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	args, err := decodeArgs[struct {
		Query string
		Limit int
	}]("ToolSearch", call.Input)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.Query) == "" {
		return errorResult("ToolSearch: query is required"), nil
	}
	reg, ok := tool.RegistryFromContext(ctx)
	if !ok || reg == nil {
		return errorResult("ToolSearch: no registry available in dispatch context"), nil
	}
	type toolMatch struct {
		Name        string          `json:"name"`
		Mutating    bool            `json:"mutating"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
		Score       int             `json:"score"`
	}
	terms := tokenize(args.Query)
	var matches []toolMatch
	for _, t := range reg.List() {
		if score := scoreMatch(terms, t.Name(), t.Description()); t.Name() != "ToolSearch" && score > 0 {
			matches = append(matches, toolMatch{t.Name(), t.Mutating(), t.Description(), t.InputSchema(), score})
		}
	}
	slices.SortStableFunc(matches, func(a, b toolMatch) int { return cmp.Compare(b.Score, a.Score) })
	if limit := cmp.Or(max(args.Limit, 0), 8); len(matches) > limit {
		matches = matches[:limit]
	}
	if len(matches) == 0 {
		return textf("ToolSearch: no tools matched %q. Try broader keywords (e.g. 'file', 'web', 'shell', 'plan', 'agent').", args.Query)
	}
	raw, err := json.MarshalIndent(matches, "", "  ")
	if err != nil {
		return nil, err
	}
	return textf("Found %d tool%s matching %q:\n%s", len(matches), plural(len(matches)), args.Query, raw)
}
func tokenize(q string) []string {
	var out []string
	for w := range strings.FieldsSeq(strings.ToLower(q)) {
		if w = strings.Trim(w, ".,!?:;()[]{}\"'"); w != "" && !slices.Contains(searchStopWords, w) {
			out = append(out, w)
		}
	}
	return out
}
func scoreMatch(terms []string, name, desc string) int {
	nameL, descL, score := strings.ToLower(name), strings.ToLower(desc), 0
	for _, t := range terms {
		if strings.Contains(nameL, t) {
			score += 10
		}
		if strings.Contains(descL, t) {
			score += 3
		}
	}
	return score
}
