package devstate

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// Section is a long text of an answer, such as a page's body, sent as its own block so that no quoting makes it longer.
type Section struct{ Title, Text string }

// Answer is a tool result of facts as JSON and then each section that has text.
func Answer(facts any, sections ...Section) (mcp.ToolResult, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(facts); err != nil {
		return mcp.ToolResult{}, err
	}
	result := mcp.ToolResult{Content: []mcp.Content{mcp.TextContent(string(bytes.TrimSpace(out.Bytes())))}}
	for _, s := range sections {
		if s.Text != "" {
			result.Content = append(result.Content, mcp.TextContent(s.Title+":\n"+s.Text))
		}
	}
	return result, nil
}

// Refused is a tool result that tells the caller why the tool did nothing.
func Refused(why string) mcp.ToolResult {
	return mcp.ToolResult{IsError: true, Content: []mcp.Content{mcp.TextContent(why)}}
}

// Explained makes h answer an error with its text. core/mcp hides that text, which on a dev server is the developer's own.
func Explained(h mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, params map[string]any) (any, error) {
		out, err := h(ctx, params)
		if err != nil {
			return Refused(err.Error()), nil
		}
		return out, nil
	}
}
