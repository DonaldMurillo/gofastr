package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type agentGrant struct {
	ID, Client, Resource, Scope, Redirect, Challenge string
	Expires                                          int64
}

func (g agentGrant) device() bool { return g.Redirect == "" }

func (p *AgentPlugin) initGrants() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dialect, err := migrate.DetectDialectStrictContext(ctx, p.DB)
	if err != nil {
		return err
	}
	p.sqlite = dialect == migrate.DialectSQLite
	return coremigrate.WithAdvisoryLock(ctx, p.DB, dialect, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS auth_agent_grants (
   grant_id TEXT PRIMARY KEY NOT NULL, user_hash TEXT UNIQUE, request_data TEXT NOT NULL,
   expires_at BIGINT NOT NULL, status TEXT NOT NULL, delivery TEXT NOT NULL DEFAULT '',
   slow BIGINT NOT NULL DEFAULT 0, poll_after BIGINT NOT NULL DEFAULT 0, poll_interval BIGINT NOT NULL DEFAULT 5)`)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS auth_agent_expiry ON auth_agent_grants (expires_at)")
		if err != nil || !p.sqlite {
			return err
		}
		return conn.QueryRowContext(ctx, `SELECT file = '' FROM pragma_database_list WHERE name = 'main'`).Scan(&p.inMemory)
	})
}

func (p *AgentPlugin) beginGrant(ctx context.Context, q url.Values, userCode string) (agentGrant, string, error) {
	code := agentCode()
	now := time.Now().Unix()
	g := agentGrant{ID: sha256hex(code), Client: q.Get("client_id"), Resource: p.Resource, Scope: q.Get("scope"), Expires: now + agentLifetime}
	var lookup any
	if userCode != "" {
		lookup = sha256hex(userCode)
	} else {
		g.Redirect = q.Get("redirect_uri")
		g.Challenge = q.Get("code_challenge")
	}
	data, err := json.Marshal(g)
	if err != nil {
		return g, "", err
	}
	if _, err = p.DB.ExecContext(ctx, "DELETE FROM auth_agent_grants WHERE expires_at <= $1", now); err != nil {
		return g, "", err
	}
	_, err = p.DB.ExecContext(ctx, `INSERT INTO auth_agent_grants (grant_id,user_hash,request_data,expires_at,status)
 VALUES ($1,$2,$3,$4,'pending')`, g.ID, lookup, string(data), g.Expires)
	return g, code, err
}

func (p *AgentPlugin) device(w http.ResponseWriter, r *http.Request) {
	if reason := p.checkRequest(r.PostForm, true); reason != "" {
		agentError(w, r, reason)
		return
	}
	b := make([]byte, 5)
	rand.Read(b)
	userCode := base32.StdEncoding.EncodeToString(b)
	_, code, err := p.beginGrant(r.Context(), r.PostForm, userCode)
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	agentJSON(w, r, http.StatusOK, map[string]any{
		"device_code": code, "user_code": userCode[:4] + "-" + userCode[4:],
		"verification_uri": p.issuer + p.base + "/activate", "expires_in": agentLifetime, "interval": pollSeconds,
	})
}

func (p *AgentPlugin) activeGrant(g agentGrant) bool {
	c, ok := p.Clients[g.Client]
	if !ok || g.Resource != p.Resource || g.Expires <= time.Now().Unix() {
		return false
	}
	if g.device() && !c.Device || !g.device() && !slices.Contains(c.RedirectURIs, g.Redirect) {
		return false
	}
	for _, sc := range strings.Split(g.Scope, " ") {
		if !slices.Contains(c.Scopes, sc) {
			return false
		}
	}
	return true
}

func (p *AgentPlugin) exchange(w http.ResponseWriter, r *http.Request) {
	q := r.PostForm
	if q.Has("client_secret") || q.Has("client_assertion") {
		agentError(w, r, "invalid_client")
		return
	}
	if q.Get("resource") != p.Resource && !(q.Get("grant_type") == deviceGrant && !q.Has("resource")) {
		agentError(w, r, "invalid_target")
		return
	}
	code := q.Get("code")
	switch q.Get("grant_type") {
	case deviceGrant:
		code = q.Get("device_code")
	case "authorization_code":
	default:
		agentError(w, r, "unsupported_grant_type")
		return
	}
	if len(code) != 43 || q.Get("client_id") == "" {
		agentError(w, r, "invalid_request")
		return
	}
	p.exchangeGrant(w, r, sha256hex(code))
}

func (p *AgentPlugin) exchangeGrant(w http.ResponseWriter, r *http.Request, id string) {
	ctx := r.Context()
	q := r.PostForm
	var data, status, delivery string
	var expires int64
	err := p.DB.QueryRowContext(ctx, `SELECT request_data,status,delivery,expires_at FROM auth_agent_grants WHERE grant_id=$1`, id).Scan(&data, &status, &delivery, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		agentError(w, r, "invalid_grant")
		return
	}
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	var g agentGrant
	if json.Unmarshal([]byte(data), &g) != nil || g.ID != id || g.Client != q.Get("client_id") || g.device() != (q.Get("grant_type") == deviceGrant) {
		agentError(w, r, "invalid_grant")
		return
	}
	g.Expires = expires
	if g.device() && g.Expires <= time.Now().Unix() {
		agentError(w, r, "expired_token")
		return
	}
	if !p.activeGrant(g) || !g.device() && !g.matchesPKCE(q) {
		agentError(w, r, "invalid_grant")
		return
	}
	switch status {
	case "denied":
		agentError(w, r, "access_denied")
	case "pending", "issuing":
		if g.device() {
			agentError(w, r, p.poll(ctx, id))
		} else {
			agentError(w, r, "invalid_grant")
		}
	case "ready":
		p.deliver(w, r, g, delivery)
	default:
		agentError(w, r, "invalid_grant")
	}
}

func (g agentGrant) matchesPKCE(q url.Values) bool {
	v := q.Get("code_verifier")
	return g.Redirect == q.Get("redirect_uri") && agentVerifier.MatchString(v) && subtle.ConstantTimeCompare([]byte(pkceChallenge(v)), []byte(g.Challenge)) == 1
}

func (p *AgentPlugin) poll(ctx context.Context, id string) string {
	var slow int64
	now := time.Now().Unix()
	err := p.DB.QueryRowContext(ctx, `UPDATE auth_agent_grants SET
  poll_interval=poll_interval+CASE WHEN poll_after>$1 THEN 5 ELSE 0 END,
  slow=CASE WHEN poll_after>$1 THEN 1 ELSE 0 END,
  poll_after=$1+poll_interval+CASE WHEN poll_after>$1 THEN 5 ELSE 0 END
  WHERE grant_id=$2 AND status IN ('pending','issuing') RETURNING slow`, now, id).Scan(&slow)
	if errors.Is(err, sql.ErrNoRows) {
		return "authorization_pending"
	}
	if err != nil {
		return "server_error"
	}
	if slow > 0 {
		return "slow_down"
	}
	return "authorization_pending"
}

func (p *AgentPlugin) deliver(w http.ResponseWriter, r *http.Request, g agentGrant, delivery string) {
	ctx := r.Context()
	plain, ok := p.sealer.open(delivery)
	token, bound := strings.CutPrefix(plain, g.ID+":")
	if !ok || !bound || !strings.HasPrefix(token, p.prefix) {
		agentError(w, r, "invalid_grant")
		return
	}
	rec, err := p.tokens.tokens.FindByHash(ctx, sha256hex(token))
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	if rec == nil || rec.RevokedAt != nil || rec.ExpiresAt == nil || !rec.ExpiresAt.After(time.Now()) || strings.Join(rec.Scopes, " ") != g.Scope {
		agentError(w, r, "invalid_grant")
		return
	}
	result, err := p.DB.ExecContext(ctx, `DELETE FROM auth_agent_grants WHERE grant_id=$1 AND status='ready' AND expires_at>$2`, g.ID, time.Now().Unix())
	if err != nil {
		agentError(w, r, "server_error")
		return
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		agentError(w, r, "invalid_grant")
		return
	}
	remaining := time.Until(*rec.ExpiresAt)
	if remaining <= 0 {
		agentError(w, r, "invalid_grant")
		return
	}
	agentJSON(w, r, http.StatusOK, map[string]any{
		"access_token": token, "token_type": "Bearer", "scope": g.Scope,
		"expires_in": int64((remaining + time.Second - 1) / time.Second),
	})
}
