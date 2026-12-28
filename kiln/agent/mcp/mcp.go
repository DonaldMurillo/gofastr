package mcp

import (
	"context"
	"fmt"

	mcpcore "github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/kiln/agent"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

// Register registers every tool in tools onto srv.
func Register(srv *mcpcore.Server, tools *protocol.Tools) error {
	if srv == nil {
		return fmt.Errorf("kiln/agent/mcp: nil server")
	}
	if tools == nil {
		return fmt.Errorf("kiln/agent/mcp: nil tools")
	}
	for _, d := range tools.List() {
		desc := d
		err := srv.RegisterTool(desc.Name, desc.Description, desc.Schema, func(ctx context.Context, params map[string]any) (any, error) {
			res := agent.Dispatch(ctx, tools, agent.ToolCall{
				Name: desc.Name,
				Args: params,
			})
			return res, nil
		}, mcpcore.WithAnnotations(toolHints(desc)))
		if err != nil {
			return fmt.Errorf("kiln/agent/mcp: register %q: %w", desc.Name, err)
		}
	}
	return nil
}

// NewServer returns a fresh core/mcp.Server with all Kiln tools registered.
func NewServer(tools *protocol.Tools) (*mcpcore.Server, error) {
	srv := mcpcore.NewServer()
	if err := Register(srv, tools); err != nil {
		return nil, err
	}
	return srv, nil
}

func toolHints(d protocol.Descriptor) mcpcore.Annotations {
	hints := mcpcore.Annotations{
		ReadOnlyHint:    mcpcore.Bool(d.ReadOnly),
		DestructiveHint: mcpcore.Bool(d.Destructive),
		OpenWorldHint:   mcpcore.Bool(false),
	}
	if d.ReadOnly {
		hints.IdempotentHint = mcpcore.Bool(true)
	}
	return hints
}
