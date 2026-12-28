package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
)

// AgentPage describes device-code entry, a consent form (Ticket set), or a completed decision (Result set).
type AgentPage struct {
	Action, Ticket, Result                     string
	Client, Account, Resource, Scope, UserCode string
	TTL                                        time.Duration
}

type agentTicket struct {
	Grant                        agentGrant
	Code, State, Session, UserID string
	TTL                          time.Duration
}

func (p *AgentPlugin) browser(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method == http.MethodPost {
		if RejectCrossSiteForm(w, r) {
			return "", false
		}
		if _, _, ok := middleware.VerifiedCSRFSubmission(r.Context()); !ok {
			w.WriteHeader(http.StatusForbidden)
			return "", false
		}
	}
	id, ok := p.tokens.requireSessionUserID(w, r)
	if !ok {
		return "", false
	}
	mgr, _ := SessionManager(r.Context())
	if mgr != p.tokens.mgr || handler.Credential(r.Context()) == "" || !sessionStillHolds(r.Context()) {
		w.WriteHeader(http.StatusUnauthorized)
		return "", false
	}
	if middleware.TokenFromContext(r.Context()) == "" {
		w.WriteHeader(http.StatusForbidden)
		return "", false
	}
	return id, true
}

func (p *AgentPlugin) authorize(w http.ResponseWriter, r *http.Request) {
	id, ok := p.browser(w, r)
	if !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > 4096 || !uniqueParams(q) || !agentStateValid(q.Get("state")) {
		agentError(w, r, "invalid_request")
		return
	}
	if reason := p.checkRequest(q, false); reason != "" {
		if c, ok := p.Clients[q.Get("client_id")]; ok && slices.Contains(c.RedirectURIs, q.Get("redirect_uri")) {
			agentRedirect(w, r, q.Get("redirect_uri"), q.Get("state"), "error", reason)
		} else {
			agentError(w, r, reason)
		}
		return
	}
	g, code, err := p.beginGrant(r.Context(), q, "")
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	p.review(w, r, agentTicket{Grant: g, Code: code, UserID: id, State: q.Get("state")}, "")
}

func agentStateValid(state string) bool {
	for _, c := range state {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func agentRedirect(w http.ResponseWriter, r *http.Request, uri, state, field, value string) {
	http.Redirect(w, r, agentCallbackURL(uri, state, field, value), http.StatusSeeOther)
}

func agentCallbackURL(uri, state, field, value string) string {
	q := url.Values{field: {value}}
	if state != "" {
		q.Set("state", state)
	}
	return uri + "?" + q.Encode()
}

// sendOn answers a decision with a page of this origin that takes the browser
// to the client's callback. The decision is a form post, and a browser holds
// the redirect of a form post to form-action, which the default headers set
// to 'self': a 303 to the client would be blocked and the client told nothing.
func (p *AgentPlugin) sendOn(w http.ResponseWriter, r *http.Request, uri, state, field, value string) {
	writeSameSiteHop(w, r, p.tokens.mgr.config.Pages, agentCallbackURL(uri, state, field, value), sessionHopTitle)
}

func (p *AgentPlugin) activate(w http.ResponseWriter, r *http.Request) {
	id, ok := p.browser(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		p.Render(w, r, AgentPage{Action: p.base + "/activate"})
		return
	}
	code := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(r.PostForm.Get("user_code")), "-", ""))
	if len(code) != 8 {
		agentError(w, r, "invalid_request")
		return
	}
	var data string
	err := p.DB.QueryRowContext(r.Context(), `SELECT request_data FROM auth_agent_grants WHERE user_hash=$1 AND status='pending' AND expires_at>$2`, sha256hex(code), time.Now().Unix()).Scan(&data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		agentError(w, r, "server_error")
		return
	}
	var g agentGrant
	if err != nil || json.Unmarshal([]byte(data), &g) != nil || !g.device() || !p.activeGrant(g) {
		agentError(w, r, "invalid_grant")
		return
	}
	p.review(w, r, agentTicket{Grant: g, UserID: id}, code[:4]+"-"+code[4:])
}

func (p *AgentPlugin) review(w http.ResponseWriter, r *http.Request, t agentTicket, userCode string) {
	t.Session = handler.Credential(r.Context())
	t.TTL = p.MaxTTL
	data, err := json.Marshal(t)
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	ticket, err := p.sealer.seal(string(data))
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	account := GetCurrentUser(r.Context()).GetEmail()
	if account == "" {
		account = t.UserID
	}
	p.Render(w, r, AgentPage{Action: p.base + "/decision", Ticket: ticket, Account: account, Client: p.Clients[t.Grant.Client].Name, Resource: t.Grant.Resource, Scope: t.Grant.Scope, TTL: t.TTL, UserCode: userCode})
}

func (p *AgentPlugin) decide(w http.ResponseWriter, r *http.Request) {
	id, ok := p.browser(w, r)
	if !ok {
		return
	}
	data, ok := p.sealer.open(r.PostForm.Get("ticket"))
	var t agentTicket
	decision := r.PostForm.Get("decision")
	if !ok || json.Unmarshal([]byte(data), &t) != nil || t.UserID != id || t.Session != handler.Credential(r.Context()) || t.TTL != p.MaxTTL || !p.activeGrant(t.Grant) || (decision != "allow" && decision != "deny") {
		agentError(w, r, "invalid_request")
		return
	}
	g := t.Grant
	status, event := "denied", "agent.deny"
	expires := g.Expires
	if decision == "allow" {
		status, event = "issuing", "agent.allow"
		// Allow a short lease for issuance. Success restores the original grant deadline.
		expires = min(expires, time.Now().Unix()+60)
	}
	res, err := p.DB.ExecContext(r.Context(), `UPDATE auth_agent_grants SET status=$1, expires_at=$2, resource=$3 WHERE grant_id=$4 AND status='pending' AND expires_at>$5`, status, expires, p.Resource, g.ID, time.Now().Unix())
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		agentError(w, r, "invalid_grant")
		return
	}
	if decision == "allow" && !p.approve(w, r, id, g) {
		// No worker can finish an abandoned issuance. End device polling even if the browser disconnected.
		ctx, cancel := undoContext(r.Context())
		defer cancel()
		if err := p.abortIssuance(ctx, g.ID); err != nil {
			log.Printf("auth: clearing failed agent approval: %v", err)
		}
		return
	}
	p.tokens.mgr.emitSecurity(r.Context(), SecurityEvent{Kind: event, UserID: id, Remote: remoteHost(r), Meta: map[string]string{"client_id": g.Client, "scope": g.Scope, "resource": g.Resource}})
	switch {
	case g.device():
		p.Render(w, r, AgentPage{Result: decision})
	case decision == "deny":
		p.sendOn(w, r, g.Redirect, t.State, "error", "access_denied")
	default:
		p.sendOn(w, r, g.Redirect, t.State, "code", t.Code)
	}
}

func (p *AgentPlugin) approve(w http.ResponseWriter, r *http.Request, id string, g agentGrant) bool {
	ctx := r.Context()
	snap, err := p.tokens.mgr.snapshotCredential(ctx, id)
	if err != nil {
		agentError(w, r, "server_error")
		return false
	}
	spec := TokenSpec{Name: "Agent " + p.Clients[g.Client].Name + " (" + g.Client + ")", Scopes: strings.Split(g.Scope, " "), TTL: p.MaxTTL, Prefix: p.prefix}
	store := &agentIssuance{APITokenStore: p.tokens.tokens, db: p.DB, grant: g.ID}
	token, rec, ok := p.tokens.issueForSession(w, r, id, snap, spec, store)
	if !ok {
		return false
	}
	delivery, err := p.sealer.seal(g.ID + ":" + token)
	if err == nil {
		res, err := p.DB.ExecContext(ctx, `UPDATE auth_agent_grants SET status='ready', delivery=$1, expires_at=$2 WHERE grant_id=$3 AND status='issuing' AND expires_at>$4`, delivery, g.Expires, g.ID, time.Now().Unix())
		if err == nil {
			if n, err := res.RowsAffected(); err == nil && n == 1 {
				p.tokens.tokenCreated(r, rec)
				return true
			}
		}
	}
	undo, cancel := undoContext(ctx)
	defer cancel()
	if err := p.tokens.tokens.Revoke(undo, rec.ID, OwnerKindUser, id); err != nil {
		log.Printf("auth: revoking undelivered agent token: %v", err)
	}
	agentError(w, r, "server_error")
	return false
}
