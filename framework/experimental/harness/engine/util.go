package engine

import (
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

func publishErr(bus *Bus, origin ids.ClientID, reason, msg string) {
	_, _ = bus.Publish(control.Error{Reason: reason, Message: msg}, origin)
}

func errResult(msg string) *tool.ToolResult {
	return &tool.ToolResult{IsError: true, Content: SimpleInput(msg)}
}
