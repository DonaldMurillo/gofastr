package livehub

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

// fanoutTopic carries committed topic sets between replicas. A message
// names entities, ids and By column values, never a row's other data.
const fanoutTopic = "gofastr.live"

type fanoutLane struct {
	mu       sync.Mutex
	f        fanout.Fanout
	send     func([]byte)
	nodeID   string
	cancel   func() // the subscription, once a UI host is attached
	attached bool
}

type wireChange struct {
	Entity  string              `json:"e"`
	ID      string              `json:"i,omitempty"`
	Values  map[string][]string `json:"v,omitempty"`
	Unknown []string            `json:"u,omitempty"`
	Wide    bool                `json:"w,omitempty"`
	Origin  string              `json:"o,omitempty"`
}

type wireBatch struct {
	Changes []wireChange `json:"c"`
	Flush   bool         `json:"f,omitempty"`
}

func (l *fanoutLane) publish(changes []change, flush bool) {
	l.mu.Lock()
	send, node := l.send, l.nodeID
	l.mu.Unlock()
	if send == nil {
		return
	}
	msg := wireBatch{Flush: flush, Changes: make([]wireChange, len(changes))}
	for i, c := range changes {
		msg.Changes[i] = wireChange{c.entity, c.id, c.values, c.unknown, c.wide, c.origin}
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	send(fanout.Wrap(node, body))
}

// SetFanout attaches the cross-replica lane: changes committed here go out
// on it, and once a UI host is attached (Attach) changes from other
// replicas mark this replica's connections. A replica with no UI host only
// publishes. It returns the stop that detaches it.
func (h *Hub) SetFanout(f fanout.Fanout) (stop func(), err error) {
	if f == nil {
		return nil, errors.New("live: SetFanout: nil fanout")
	}
	node := fanout.NewNodeID()
	send, stopQueue := fanout.PublishQueue(f, fanoutTopic, 0)
	h.fan.mu.Lock()
	h.fan.f, h.fan.send, h.fan.nodeID = f, send, node
	listen := h.fan.attached
	h.fan.mu.Unlock()
	if listen {
		if err := h.listen(); err != nil {
			h.fan.mu.Lock()
			h.fan.f, h.fan.send = nil, nil
			h.fan.mu.Unlock()
			stopQueue()
			return nil, err
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			h.fan.mu.Lock()
			cancel := h.fan.cancel
			h.fan.f, h.fan.send, h.fan.cancel = nil, nil, nil
			h.fan.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			stopQueue()
		})
	}, nil
}

// listen subscribes to the other replicas' changes, once.
func (h *Hub) listen() error {
	h.fan.mu.Lock()
	f, node := h.fan.f, h.fan.nodeID
	h.fan.attached = true
	if f == nil || h.fan.cancel != nil {
		h.fan.mu.Unlock()
		return nil
	}
	h.fan.mu.Unlock()
	cancel, err := f.Subscribe(fanoutTopic, func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(node, raw)
		if !ok {
			return
		}
		var msg wireBatch
		if json.Unmarshal(body, &msg) != nil {
			return
		}
		changes := make([]change, 0, len(msg.Changes))
		for _, w := range msg.Changes {
			if w.Entity == "" {
				continue
			}
			changes = append(changes, change{entity: w.Entity, id: w.ID, values: w.Values, unknown: w.Unknown, wide: w.Wide, origin: w.Origin})
		}
		h.deliver(changes, msg.Flush)
	})
	if err != nil {
		return err
	}
	h.fan.mu.Lock()
	defer h.fan.mu.Unlock()
	if h.fan.f != f || h.fan.cancel != nil {
		cancel()
		return nil
	}
	h.fan.cancel = cancel
	return nil
}

// deliver applies changes on this replica only.
func (h *Hub) deliver(changes []change, flush bool) {
	if len(changes) == 0 {
		if flush {
			h.flushAll()
		}
		return
	}
	h.publish(changes, flush)
}
