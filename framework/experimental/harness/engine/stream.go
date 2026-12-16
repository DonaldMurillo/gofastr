package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

// StreamSummary is what the model sent in one provider round.
type StreamSummary struct {
	Text         string            // concatenated TextDelta payloads
	Thinking     []json.RawMessage // provider-stamped thinking blocks
	ToolUses     []control.ToolUse // any tool_use blocks the model emitted
	Usage        provider.Usage    // final accounting at message_stop
	FinishReason string            // raw provider finish_reason
}

// DefaultMaxStreamBytesPerTurn caps the text, thinking and tool-argument bytes one provider round may buffer.
const DefaultMaxStreamBytesPerTurn = 8 << 20 // 8 MiB

// ErrStreamCapExceeded is returned, with the partial summary, when a round passes its byte cap.
var ErrStreamCapExceeded = errors.New("engine: provider turn exceeded the stream buffer cap")

// CollectStream is CollectStreamWithCap with DefaultMaxStreamBytesPerTurn.
func CollectStream(
	ctx context.Context,
	bus *Bus,
	originator ids.ClientID,
	stream <-chan provider.StreamEvent,
) (StreamSummary, error) {
	return CollectStreamWithCap(ctx, bus, originator, stream, DefaultMaxStreamBytesPerTurn)
}

// CollectStreamWithCap publishes a provider stream to bus and returns its summary; maxBytes <= 0 means DefaultMaxStreamBytesPerTurn.
func CollectStreamWithCap(
	ctx context.Context,
	bus *Bus,
	originator ids.ClientID,
	stream <-chan provider.StreamEvent,
	maxBytes int,
) (StreamSummary, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxStreamBytesPerTurn
	}
	c := &streamCollector{bus: bus, originator: originator, maxBytes: maxBytes}
	for {
		select {
		case <-ctx.Done():
			c.flushTool()
			return c.summary, ctx.Err()
		case ev, ok := <-stream:
			if !ok {
				return c.finishClosed()
			}
			if done, err := c.handleEvent(ev); done {
				return c.summary, err
			}
		}
	}
}

type streamCollector struct {
	bus         *Bus
	originator  ids.ClientID
	maxBytes    int
	summary     StreamSummary
	textBuf     strings.Builder
	curTool     *control.ToolUse
	curToolJSON strings.Builder
	buffered    int
	sawTerminal bool
}

func (c *streamCollector) flushTool() {
	if c.curTool == nil {
		return
	}
	s := strings.TrimSpace(c.curToolJSON.String())
	if s == "" {
		s = "{}"
	}
	c.curTool.Input = validJSONOrWrapped([]byte(s))
	c.summary.ToolUses = append(c.summary.ToolUses, *c.curTool)
	c.curTool = nil
	c.curToolJSON.Reset()
}

func (c *streamCollector) finishClosed() (StreamSummary, error) {
	c.flushTool()
	c.summary.Text = c.textBuf.String()
	if !c.sawTerminal {
		return c.summary, ErrStreamClosed
	}
	return c.summary, nil
}

func (c *streamCollector) capExceeded() (bool, error) {
	msg := fmt.Sprintf("provider turn exceeded the per-turn stream buffer cap of %d bytes; failing the turn to bound memory (partial output kept)", c.maxBytes)
	_, _ = c.bus.Publish(control.Error{
		Reason:  control.ReasonInvalidCommand,
		Message: msg,
	}, c.originator)
	c.flushTool()
	c.summary.Text = c.textBuf.String()
	return true, fmt.Errorf("%w: %d bytes cap", ErrStreamCapExceeded, c.maxBytes)
}

func (c *streamCollector) charge(n int) bool {
	if c.buffered+n > c.maxBytes {
		return false
	}
	c.buffered += n
	return true
}

func (c *streamCollector) handleEvent(ev provider.StreamEvent) (done bool, err error) {
	switch ev.Kind {
	case provider.KindTextDelta:
		return c.handleText(ev.Text)
	case provider.KindThinkingDelta:
		return c.handleThinking(ev.Thinking)
	case provider.KindToolUseStart:
		return c.handleToolStart(ev.ToolUse)
	case provider.KindToolUseDelta:
		return c.handleToolDelta(ev.InputDelta)
	case provider.KindToolUseStop:
		c.flushTool()
	case provider.KindUsage:
		if ev.Usage != nil {
			c.summary.Usage = *ev.Usage
		}
	case provider.KindStop:
		c.summary.FinishReason = ev.FinishReason
		c.sawTerminal = true
	case provider.KindError:
		_, _ = c.bus.Publish(control.Error{
			Reason:  control.ReasonInvalidCommand,
			Message: errOrEmpty(ev.Err),
		}, c.originator)
		c.flushTool()
		c.summary.Text = c.textBuf.String()
		return true, ev.Err
	}
	return false, nil
}

func (c *streamCollector) handleText(text string) (bool, error) {
	if text == "" {
		return false, nil
	}
	if !c.charge(len(text)) {
		return c.capExceeded()
	}
	c.textBuf.WriteString(text)
	_, _ = c.bus.Publish(control.TextDelta{Text: text}, c.originator)
	return false, nil
}

func (c *streamCollector) handleThinking(raw []byte) (bool, error) {
	if len(raw) == 0 {
		return false, nil
	}
	block := validJSONOrWrapped(raw)
	if !c.charge(len(block)) {
		return c.capExceeded()
	}
	c.summary.Thinking = append(c.summary.Thinking, block)
	_, _ = c.bus.Publish(control.ThinkingDelta{Block: block}, c.originator)
	return false, nil
}

func (c *streamCollector) handleToolStart(tu *control.ToolUse) (bool, error) {
	c.flushTool()
	if tu == nil {
		return false, nil
	}
	if !c.charge(len(tu.ID) + len(tu.Name) + 2) {
		return c.capExceeded()
	}
	cp := *tu
	c.curTool = &cp
	return false, nil
}

func (c *streamCollector) handleToolDelta(delta string) (bool, error) {
	if c.curTool == nil {
		return false, nil
	}
	if !c.charge(len(delta)) {
		return c.capExceeded()
	}
	c.curToolJSON.WriteString(delta)
	return false, nil
}

func validJSONOrWrapped(raw []byte) json.RawMessage {
	if json.Valid(raw) {
		return json.RawMessage(raw)
	}
	wrapped, err := json.Marshal(map[string]string{truncatedInputKey: string(raw)})
	if err != nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(wrapped)
}

func errOrEmpty(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

const truncatedInputKey = "__gofastr_truncated_input"

// ErrStreamClosed is returned when the provider stream closed without a stop event.
var ErrStreamClosed = errors.New("engine: provider stream closed unexpectedly")
