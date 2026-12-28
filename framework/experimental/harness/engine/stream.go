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
const DefaultMaxStreamBytesPerTurn = 8 << 20

var (
	// ErrStreamCapExceeded is returned, with the partial summary, when a round passes its byte cap.
	ErrStreamCapExceeded = errors.New("engine: provider turn exceeded the stream buffer cap")
	// ErrStreamClosed is returned when the provider stream closed without a stop event.
	ErrStreamClosed = errors.New("engine: provider stream closed unexpectedly")
)

// CollectStream is CollectStreamWithCap with DefaultMaxStreamBytesPerTurn.
func CollectStream(ctx context.Context, bus *Bus, originator ids.ClientID, stream <-chan provider.StreamEvent) (StreamSummary, error) {
	return CollectStreamWithCap(ctx, bus, originator, stream, DefaultMaxStreamBytesPerTurn)
}

// CollectStreamWithCap publishes a provider stream to bus and returns its summary; maxBytes <= 0 means DefaultMaxStreamBytesPerTurn.
func CollectStreamWithCap(ctx context.Context, bus *Bus, originator ids.ClientID, stream <-chan provider.StreamEvent, maxBytes int) (StreamSummary, error) {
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
				c.flushTool()
				c.summary.Text = c.textBuf.String()
				if !c.sawTerminal {
					return c.summary, ErrStreamClosed
				}
				return c.summary, nil
			}
			if err := c.handleEvent(ev); err != nil || c.stopped {
				return c.summary, err
			}
		}
	}
}

type streamCollector struct {
	bus                  *Bus
	originator           ids.ClientID
	maxBytes, buffered   int
	summary              StreamSummary
	textBuf, curToolJSON strings.Builder
	curTool              *control.ToolUse
	sawTerminal, stopped bool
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

func (c *streamCollector) fail(msg string, err error) error {
	publishErr(c.bus, c.originator, control.ReasonInvalidCommand, msg)
	c.flushTool()
	c.summary.Text, c.stopped = c.textBuf.String(), true
	return err
}

func (c *streamCollector) charge(n int) error {
	if c.buffered+n <= c.maxBytes {
		c.buffered += n
		return nil
	}
	msg := fmt.Sprintf("provider turn exceeded the per-turn stream buffer cap of %d bytes; failing the turn to bound memory (partial output kept)", c.maxBytes)
	return c.fail(msg, fmt.Errorf("%w: %d bytes cap", ErrStreamCapExceeded, c.maxBytes))
}

func (c *streamCollector) handleEvent(ev provider.StreamEvent) error {
	switch ev.Kind {
	case provider.KindTextDelta, provider.KindThinkingDelta:
		return c.handleContent(ev)
	case provider.KindToolUseStart, provider.KindToolUseDelta, provider.KindToolUseStop:
		return c.handleTool(ev)
	case provider.KindUsage:
		if ev.Usage != nil {
			c.summary.Usage = *ev.Usage
		}
	case provider.KindStop:
		c.summary.FinishReason, c.sawTerminal = ev.FinishReason, true
	case provider.KindError:
		return c.fail(fmt.Sprint(ev.Err), ev.Err)
	}
	return nil
}

func (c *streamCollector) handleContent(ev provider.StreamEvent) error {
	if ev.Kind == provider.KindTextDelta {
		if ev.Text == "" {
			return nil
		}
		if err := c.charge(len(ev.Text)); err != nil {
			return err
		}
		c.textBuf.WriteString(ev.Text)
		_, _ = c.bus.Publish(control.TextDelta{Text: ev.Text}, c.originator)
		return nil
	}
	if len(ev.Thinking) == 0 {
		return nil
	}
	block := validJSONOrWrapped(ev.Thinking)
	if err := c.charge(len(block)); err != nil {
		return err
	}
	c.summary.Thinking = append(c.summary.Thinking, block)
	_, _ = c.bus.Publish(control.ThinkingDelta{Block: block}, c.originator)
	return nil
}

func (c *streamCollector) handleTool(ev provider.StreamEvent) error {
	switch ev.Kind {
	case provider.KindToolUseStart:
		c.flushTool()
		if ev.ToolUse == nil {
			return nil
		}
		if err := c.charge(len(ev.ToolUse.ID) + len(ev.ToolUse.Name) + 2); err != nil {
			return err
		}
		cp := *ev.ToolUse
		c.curTool = &cp
	case provider.KindToolUseDelta:
		if c.curTool == nil {
			return nil
		}
		if err := c.charge(len(ev.InputDelta)); err != nil {
			return err
		}
		c.curToolJSON.WriteString(ev.InputDelta)
	case provider.KindToolUseStop:
		c.flushTool()
	}
	return nil
}

func validJSONOrWrapped(raw []byte) json.RawMessage {
	if json.Valid(raw) {
		return json.RawMessage(raw)
	}
	if wrapped, err := json.Marshal(map[string]string{"__gofastr_truncated_input": string(raw)}); err == nil {
		return json.RawMessage(wrapped)
	}
	return json.RawMessage("{}")
}
