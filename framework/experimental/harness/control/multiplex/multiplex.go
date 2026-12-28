// Package multiplex routes control commands from attached clients to session engines.
package multiplex

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Mux routes every transport's commands to the session engines it holds, one per harness process.
type Mux struct {
	mu      sync.RWMutex
	engines map[ids.SessionID]*engineState
}

type engineState struct {
	engine         *engine.Engine
	clientsMu      sync.RWMutex
	clients        map[ids.ClientID]control.Client
	turnBusy       atomic.Bool
	turnOriginator atomic.Value
	turnMu, pendMu sync.Mutex
	turnCancel     context.CancelCauseFunc
	pendingPerms   map[ids.CallID]*pendingPermission
}

type pendingPermission struct {
	principal   ids.Principal
	answerCh    chan engine.PermissionAnswer
	autoApprove bool
}

type turnOwner struct {
	id        ids.ClientID
	principal ids.Principal
}

var (
	ErrUnknownSession         = errors.New("multiplex: unknown session")
	ErrNoPendingPermission    = errors.New("multiplex: no pending permission")
	ErrAgentCannotSelfApprove = errors.New("multiplex: agent cannot self-approve permission (rule 11)")
	ErrHumanAnswerRequired    = errors.New("multiplex: a human-class client must answer this prompt")
	ErrAnswerChannelFull      = errors.New("multiplex: permission answer channel full (race)")
	ErrUnhandledCommand       = errors.New("multiplex: command not handled at this layer")
	closedAnswers             = func() chan engine.PermissionAnswer { ch := make(chan engine.PermissionAnswer); close(ch); return ch }()
)

// TurnInProgressError matches control.ReasonTurnInProgress on the wire.
type TurnInProgressError struct{ OriginatorID ids.ClientID }

func (e *TurnInProgressError) Error() string { return "multiplex: another client is sending input" }

func New() *Mux { return &Mux{engines: map[ids.SessionID]*engineState{}} }

func (m *Mux) RegisterEngine(e *engine.Engine) {
	m.mu.Lock()
	m.engines[e.Session] = &engineState{engine: e, clients: map[ids.ClientID]control.Client{}, pendingPerms: map[ids.CallID]*pendingPermission{}}
	m.mu.Unlock()
}

// UnregisterEngine removes a session; it does not stop the engine.
func (m *Mux) UnregisterEngine(session ids.SessionID) {
	m.mu.Lock()
	delete(m.engines, session)
	m.mu.Unlock()
}

func (m *Mux) state(session ids.SessionID) (*engineState, bool) {
	m.mu.RLock()
	st, ok := m.engines[session]
	m.mu.RUnlock()
	return st, ok
}

func (m *Mux) EngineFor(session ids.SessionID) *engine.Engine {
	if st, ok := m.state(session); ok {
		return st.engine
	}
	return nil
}

// Attach adds a client to a session; it errors on an unknown session or a client already attached.
func (m *Mux) Attach(session ids.SessionID, c control.Client) error {
	st, ok := m.state(session)
	if !ok {
		return ErrUnknownSession
	}
	st.clientsMu.Lock()
	defer st.clientsMu.Unlock()
	if _, dup := st.clients[c.ID()]; dup {
		return errors.New("multiplex: client already attached")
	}
	st.clients[c.ID()] = c
	return nil
}

// Detach removes a client from a session; the engine keeps running.
func (m *Mux) Detach(session ids.SessionID, clientID ids.ClientID) {
	if st, ok := m.state(session); ok {
		st.clientsMu.Lock()
		delete(st.clients, clientID)
		st.clientsMu.Unlock()
	}
}

func (m *Mux) HasHumanAttached(session ids.SessionID) bool {
	st, ok := m.state(session)
	if !ok {
		return false
	}
	st.clientsMu.RLock()
	defer st.clientsMu.RUnlock()
	for _, c := range st.clients {
		if c.IdentityClass() == control.IdentityHuman {
			return true
		}
	}
	return false
}

// Dispatch runs SendInput, CancelTurn and AnswerPermission and returns ErrUnhandledCommand for any other command.
func (m *Mux) Dispatch(_ context.Context, c control.Client, cmd control.Command) error {
	switch cmd.(type) {
	case control.SendInput, control.CancelTurn, control.AnswerPermission:
	default:
		return ErrUnhandledCommand
	}
	sess, _ := control.CommandSession(cmd)
	m.mu.RLock()
	defer m.mu.RUnlock()
	st, ok := m.engines[sess]
	if !ok {
		return ErrUnknownSession
	}
	switch v := cmd.(type) {
	case control.SendInput:
		return startTurn(st, c, v)
	case control.CancelTurn:
		st.turnMu.Lock()
		cancel := st.turnCancel
		st.turnMu.Unlock()
		if cancel != nil {
			cancel(context.Canceled)
		}
		return nil
	default:
		return answerPermission(st, c, v.(control.AnswerPermission))
	}
}

func startTurn(st *engineState, c control.Client, cmd control.SendInput) error {
	if !st.turnBusy.CompareAndSwap(false, true) {
		return &TurnInProgressError{OriginatorID: st.owner().id}
	}
	st.turnOriginator.Store(turnOwner{c.ID(), c.Principal()})
	turnCtx, cancelTurn := context.WithCancelCause(st.engine.Tree.Context())
	st.turnMu.Lock()
	st.turnCancel = cancelTurn
	st.turnMu.Unlock()
	var released atomic.Bool
	release := func() {
		if released.CompareAndSwap(false, true) {
			st.turnOriginator.Store(turnOwner{})
			st.turnBusy.Store(false)
		}
	}
	st.engine.OnTurnEnd = release
	go func() {
		defer cancelTurn(nil)
		defer release()
		_ = st.engine.RunTurn(turnCtx, c.ID(), cmd.Content)
	}()
	return nil
}

func answerPermission(st *engineState, c control.Client, cmd control.AnswerPermission) error {
	st.pendMu.Lock()
	pend, ok := st.pendingPerms[cmd.CallID]
	st.pendMu.Unlock()
	if !ok {
		return ErrNoPendingPermission
	}
	if c.Principal() == pend.principal && c.IdentityClass() == control.IdentityAgent {
		return ErrAgentCannotSelfApprove
	}
	if !pend.autoApprove && c.IdentityClass() != control.IdentityHuman {
		return ErrHumanAnswerRequired
	}
	select {
	case pend.answerCh <- engine.PermissionAnswer{CallID: cmd.CallID, Allow: cmd.Decision == control.DecisionAllow, Scope: cmd.Scope, Source: c.ID()}:
		return nil
	default:
		return ErrAnswerChannelFull
	}
}

// Subscribe implements engine.AnswerRouter; a colliding CallID returns a closed channel and no-op unsubscribe.
func (m *Mux) Subscribe(session ids.SessionID, callID ids.CallID) (<-chan engine.PermissionAnswer, func()) {
	st, ok := m.state(session)
	if !ok {
		return closedAnswers, func() {}
	}
	st.pendMu.Lock()
	if _, exists := st.pendingPerms[callID]; exists {
		st.pendMu.Unlock()
		return closedAnswers, func() {}
	}
	ch := make(chan engine.PermissionAnswer, 1)
	pend := &pendingPermission{principal: st.owner().principal, answerCh: ch}
	st.pendingPerms[callID] = pend
	st.pendMu.Unlock()
	return ch, func() {
		st.pendMu.Lock()
		if st.pendingPerms[callID] == pend {
			delete(st.pendingPerms, callID)
		}
		st.pendMu.Unlock()
	}
}

func (st *engineState) owner() turnOwner {
	if v := st.turnOriginator.Load(); v != nil {
		return v.(turnOwner)
	}
	return turnOwner{}
}
