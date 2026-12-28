package event

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const fanoutTopic = "gofastr.events"

const bridgeQueueDepth = 256

const bridgePublishTimeout = 5 * time.Second

// AttachFanout publishes bus's events to f and re-emits other replicas' events
// on bus, lossy and never blocking an emitter. It errors on a nil fanout or a
// second attach; stop detaches it and is idempotent.
func AttachFanout(bus *EventBus, f fanout.Fanout) (stop func(), err error) {
	if f == nil {
		return nil, fmt.Errorf("event: AttachFanout: nil fanout")
	}
	nodeID, ok := bus.claimFanoutAttach()
	if !ok {
		return nil, fmt.Errorf("event: AttachFanout: fanout already attached")
	}

	cancel, err := subscribeFanout(bus, f, nodeID)
	if err != nil {
		bus.releaseFanoutAttach()
		return nil, fmt.Errorf("event: AttachFanout: subscribe %q: %w", fanoutTopic, err)
	}

	queue, publisherDone, stopPublisher := startFanoutPublisher(f)
	clearTap := bus.setTap(newFanoutTap(nodeID, queue))

	var once sync.Once
	return func() {
		once.Do(func() {
			clearTap()
			stopPublisher()
			// Detach before waiting for the publisher, so a publish still in
			// flight cannot hold the stop past its deadline.
			cancel()
			<-publisherDone
			bus.releaseFanoutAttach()
		})
	}, nil
}

func (eb *EventBus) claimFanoutAttach() (string, bool) {
	eb.mu.Lock()
	defer eb.mu.Unlock()
	if eb.fanoutAttached {
		return "", false
	}
	eb.fanoutAttached = true
	if eb.fanoutNodeID == "" {
		eb.fanoutNodeID = fanout.NewNodeID()
	}
	return eb.fanoutNodeID, true
}

func (eb *EventBus) releaseFanoutAttach() {
	eb.mu.Lock()
	eb.fanoutAttached = false
	eb.mu.Unlock()
}

func subscribeFanout(bus *EventBus, f fanout.Fanout, nodeID string) (func(), error) {
	return f.Subscribe(fanoutTopic, func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(nodeID, raw)
		if !ok {
			return
		}
		var ev Event
		if err := jsonexact.UnmarshalFullRange(body, &ev); err != nil {
			return
		}
		// Re-emit locally with the tap suppressed so this is not rebroadcast.
		bus.EmitAsync(withRemoteReemit(context.Background()), ev)
	})
}

// startFanoutPublisher starts the goroutine that publishes queued envelopes.
// stopPublisher only signals it; publisherDone closes once it has returned.
func startFanoutPublisher(f fanout.Fanout) (queue chan []byte, publisherDone chan struct{}, stopPublisher func()) {
	queue = make(chan []byte, bridgeQueueDepth)
	publisherCtx, stopPublisher := context.WithCancel(context.Background())
	publisherDone = make(chan struct{})
	go func() {
		defer close(publisherDone)
		for publisherCtx.Err() == nil {
			select {
			case <-publisherCtx.Done():
				return
			case data := <-queue:
				ctx, cancel := context.WithTimeout(publisherCtx, bridgePublishTimeout)
				publishSafely(ctx, f, data)
				cancel()
			}
		}
	}()
	return queue, publisherDone, stopPublisher
}

func newFanoutTap(nodeID string, queue chan []byte) func(context.Context, Event) {
	var marshalOnce sync.Once
	var overflowOnce sync.Once
	logOverflow := func() {
		overflowOnce.Do(func() {
			slog.Default().Warn("event: fanout bridge publish queue overflowed; dropping envelopes (lossy real-time lane)", "topic", fanoutTopic)
		})
	}
	return func(ctx context.Context, ev Event) {
		if IsRemote(ctx) {
			return
		}
		data, err := marshalEvent(ev)
		if err != nil {
			marshalOnce.Do(func() {
				slog.Default().Error(
					"event: fanout bridge skipped non-marshalable event data; later events still publish (logging once; later marshal failures are silent)",
					"topic", fanoutTopic, "type", textsafe.ScrubControlBytes(ev.Type), "err", err,
				)
			})
			return
		}
		enqueueFanout(queue, fanout.Wrap(nodeID, data), logOverflow)
	}
}

func enqueueFanout(queue chan []byte, wrapped []byte, logOverflow func()) {
	select {
	case queue <- wrapped:
		return
	default:
	}
	select {
	case <-queue:
		logOverflow()
	default:
	}
	select {
	case queue <- wrapped:
	default:
		logOverflow()
	}
}

func marshalEvent(ev Event) (data []byte, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			data, err = nil, fmt.Errorf("event data marshaler panicked: %s", textsafe.Recovered(rec))
		}
	}()
	return json.Marshal(ev)
}

func publishSafely(ctx context.Context, f fanout.Fanout, data []byte) {
	defer func() {
		if r := recover(); r != nil {
			slog.Default().Error("event: fanout publish panicked (best-effort lane; continuing)",
				"topic", fanoutTopic, "panic", textsafe.Recovered(r), "stack", string(debug.Stack()))
		}
	}()
	if perr := f.Publish(ctx, fanoutTopic, data); perr != nil {
		slog.Default().Debug("event: fanout publish failed (best-effort)", "topic", fanoutTopic, "err", perr)
	}
}
