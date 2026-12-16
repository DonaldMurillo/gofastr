package island

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// Conn is one open SSE stream as the live data layer addresses it: an
// unguessable id the page learns from the stream's first live frame, the
// signed-in user the stream was opened for, and its mailbox.
type Conn struct {
	id     string
	userID string
	mb     *mailbox
}

// ID is the connection's live id, sent to the page as {"c":id}.
func (c *Conn) ID() string { return c.id }

// UserID is the signed-in user the stream was opened for, "" when anonymous.
func (c *Conn) UserID() string { return c.userID }

// Stale marks subscription numbers stale; the page re-reads them.
func (c *Conn) Stale(subs ...int) { c.mb.markStale(subs) }

// Resync tells the page to treat every subscription as stale.
func (c *Conn) Resync() { c.mb.markResync() }

// Flush sends what the connection holds without waiting out the window.
func (c *Conn) Flush() { c.mb.flush() }

func newConnID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

type connHooks struct {
	open, close func(*Conn)
}

// SetConnHooks installs the callbacks run when a stream opens and when it
// closes. With hooks installed, each stream's first frame is a live frame
// carrying its Conn ID. A nil open clears both.
func (m *Manager) SetConnHooks(open, close func(*Conn)) {
	if open == nil {
		m.connHooks.Store(nil)
		return
	}
	m.connHooks.Store(&connHooks{open: open, close: close})
}

// SetFlushWindow sets the bounds of the coalescing window each stream
// waits during a burst; a stream drains at once after an idle period.
// Non-positive or inverted bounds keep the defaults (100 ms to 400 ms).
func (m *Manager) SetFlushWindow(minWindow, maxWindow time.Duration) {
	if minWindow <= 0 || maxWindow < minWindow {
		return
	}
	m.flushMin.Store(int64(minWindow))
	m.flushMax.Store(int64(maxWindow))
}

func (m *Manager) flushWindow() (time.Duration, time.Duration) {
	lo, hi := time.Duration(m.flushMin.Load()), time.Duration(m.flushMax.Load())
	if lo <= 0 {
		return defaultFlushMin, defaultFlushMax
	}
	return lo, hi
}

// ErrReservedEvent refuses an app frame named like a framework frame.
var ErrReservedEvent = errors.New(`island: event names "island" and "live" are reserved, and a name must not be empty`)

func checkEvent(event string) error {
	if event == "" || event == islandEvent || event == liveEvent {
		return ErrReservedEvent
	}
	return nil
}

// PushEphemeral sends a frame of which only the latest per key matters,
// such as a cursor position, to a session's streams. It expires after
// five seconds undelivered and is the first frame dropped under pressure.
func (m *Manager) PushEphemeral(sessionID, key, event, data string) error {
	if err := checkEvent(event); err != nil {
		return err
	}
	m.deliverFrame(sessionID, frameMsg{Kind: frameEphemeral, Key: key, Event: event, Data: data})
	m.publishFrame(sessionID, frameMsg{Kind: frameEphemeral, Key: key, Event: event, Data: data})
	return nil
}

// PushOrdered sends a frame that must arrive in order to a session's
// streams. A stream that falls 64 frames behind gets a resync live frame
// in their place, never a silent gap.
func (m *Manager) PushOrdered(sessionID, event, data string) error {
	if err := checkEvent(event); err != nil {
		return err
	}
	m.deliverFrame(sessionID, frameMsg{Kind: frameOrdered, Event: event, Data: data})
	m.publishFrame(sessionID, frameMsg{Kind: frameOrdered, Event: event, Data: data})
	return nil
}

const (
	frameEphemeral = "e"
	frameOrdered   = "o"
)

// framesFanoutTopic carries ephemeral and ordered frames between replicas,
// apart from the island lane so an older replica never reads one as HTML.
const framesFanoutTopic = "gofastr.islands.frames"

type frameMsg struct {
	SessionID string `json:"s,omitempty"`
	Kind      string `json:"k"`
	Key       string `json:"y,omitempty"`
	Event     string `json:"e"`
	Data      string `json:"d"`
}

func (m *Manager) deliverFrame(sessionID string, f frameMsg) {
	for _, mb := range m.sessionMailboxes(sessionID) {
		switch f.Kind {
		case frameEphemeral:
			mb.putEphemeral(f.Key, f.Event, f.Data)
		case frameOrdered:
			mb.putOrdered(f.Event, f.Data)
		}
	}
}

func (m *Manager) publishFrame(sessionID string, f frameMsg) {
	m.mu.RLock()
	send := m.framesSend
	nodeID := m.nodeID
	m.mu.RUnlock()
	if send == nil {
		return
	}
	f.SessionID = sessionID
	body, err := json.Marshal(f)
	if err != nil {
		return
	}
	send(wrapFanout(nodeID, body))
}
