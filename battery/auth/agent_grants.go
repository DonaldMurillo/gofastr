package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	coremigrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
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
	err = coremigrate.WithAdvisoryLock(ctx, p.DB, dialect, func(conn *sql.Conn) error {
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
	if err != nil {
		return err
	}
	if err := addColumnIfMissing(ctx, p.DB, dialect, "auth_agent_grants", "resource", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(ctx, p.DB, dialect, "auth_agent_grants", "token_expires_at", "BIGINT NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return p.cleanupGrants(ctx, time.Now().Unix())
}

// agentIssuance journals the token digest before the store can commit it.
// A stopped process leaves enough information to revoke just that token.
type agentIssuance struct {
	APITokenStore
	db    *sql.DB
	grant string
}

func (s *agentIssuance) Create(ctx context.Context, rec APIToken, hash string) error {
	var expires int64
	err := s.db.QueryRowContext(ctx, `UPDATE auth_agent_grants SET delivery=$1, token_expires_at=$4
		WHERE grant_id=$2 AND status='issuing' AND expires_at>$3 RETURNING expires_at`,
		hash, s.grant, time.Now().Unix(), rec.ExpiresAt.Unix()+1).Scan(&expires)
	if err != nil {
		return err
	}
	// Stop the write before a cleanup worker can claim the grant.
	ctx, cancel := context.WithDeadline(ctx, time.Unix(expires, 0))
	defer cancel()
	return s.APITokenStore.Create(ctx, rec, hash)
}

func (p *AgentPlugin) abortIssuance(ctx context.Context, id string) error {
	if _, err := p.DB.ExecContext(ctx, "UPDATE auth_agent_grants SET status='aborted', expires_at=0 WHERE grant_id=$1 AND status='issuing'", id); err != nil {
		return err
	}
	return p.revokeAborted(ctx, time.Now().Unix())
}

func (p *AgentPlugin) cleanupGrants(ctx context.Context, now int64) error {
	// Claim interrupted approvals before any deletion. Never delete a journal
	// entry until the matching token is absent or successfully revoked.
	if _, err := p.DB.ExecContext(ctx, "UPDATE auth_agent_grants SET status='aborted' WHERE status='issuing' AND expires_at<=$1 AND resource IN ('',$2)", now, p.Resource); err != nil {
		return err
	}
	if err := p.revokeAborted(ctx, now); err != nil {
		return err
	}
	//gofastr:allow(txmultiwrite) abort marker must commit before out-of-band token revocation and final purge
	_, err := p.DB.ExecContext(ctx, "DELETE FROM auth_agent_grants WHERE expires_at <= $1 AND resource IN ('',$2) AND status NOT IN ('issuing','aborted')", now, p.Resource)
	return err
}

func (p *AgentPlugin) revokeAborted(ctx context.Context, now int64) error {
	for {
		var id, hash string
		var expiry int64
		err := p.DB.QueryRowContext(ctx, `SELECT grant_id, delivery, token_expires_at FROM auth_agent_grants
			WHERE status='aborted' AND resource IN ('',$1) AND expires_at<=$2 LIMIT 1`, p.Resource, now).Scan(&id, &hash, &expiry)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		done, err := p.revokeDigest(ctx, hash)
		if err != nil {
			return err
		}
		if done || now >= expiry {
			_, err = p.DB.ExecContext(ctx, "DELETE FROM auth_agent_grants WHERE grant_id=$1 AND status='aborted'", id)
		} else {
			// An interrupted store write can commit after its caller timed out.
			// Keep checking until it becomes visible or the token expires.
			_, err = p.DB.ExecContext(ctx, "UPDATE auth_agent_grants SET expires_at=$1 WHERE grant_id=$2 AND status='aborted'", now+30, id)
		}
		if err != nil {
			return err
		}
	}
}

func (p *AgentPlugin) revokeDigest(ctx context.Context, hash string) (done bool, err error) {
	if hash == "" {
		return true, nil
	}
	defer func() {
		if v := recover(); v != nil {
			log.Printf("auth: recovering interrupted approval: %s", textsafe.Recovered(v))
			err = errors.New("auth: token store failed during grant cleanup")
		}
	}()
	rec, err := p.tokens.tokens.FindByHash(ctx, hash)
	if err != nil || rec == nil {
		return false, err
	}
	if rec.RevokedAt != nil {
		return true, nil
	}
	err = p.tokens.tokens.Revoke(ctx, rec.ID, rec.OwnerKind, rec.OwnerID)
	if errors.Is(err, ErrTokenNotFound) {
		return false, nil
	}
	return err == nil, err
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
	if err = p.cleanupGrants(ctx, now); err != nil {
		return g, "", err
	}
	_, err = p.DB.ExecContext(ctx, `INSERT INTO auth_agent_grants (grant_id,user_hash,request_data,expires_at,status,resource)
 VALUES ($1,$2,$3,$4,'pending',$5)`, g.ID, lookup, string(data), g.Expires, p.Resource)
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
	err := p.DB.QueryRowContext(ctx, `SELECT request_data,status,delivery,expires_at FROM auth_agent_grants WHERE grant_id=$1 AND status<>'aborted'`, id).Scan(&data, &status, &delivery, &expires)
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
	if status == "issuing" && expires <= time.Now().Unix() {
		if err := p.cleanupGrants(ctx, time.Now().Unix()); err != nil {
			agentError(w, r, "server_error")
			return
		}
	}
	if g.device() && g.Expires <= time.Now().Unix() {
		agentError(w, r, "expired_token")
		return
	}
	if !p.activeGrant(g) || !g.device() && !g.matchesPKCE(q) {
		agentError(w, r, "invalid_grant")
		return
	}
	p.exchangeStatus(w, r, g, status, delivery)
}

func (p *AgentPlugin) exchangeStatus(w http.ResponseWriter, r *http.Request, g agentGrant, status, delivery string) {
	if g.device() && (status == "pending" || status == "issuing" || status == "ready") {
		if code := p.poll(r.Context(), g.ID); code != "" {
			agentError(w, r, code)
			return
		}
	}
	switch status {
	case "denied":
		agentError(w, r, "access_denied")
	case "ready":
		p.deliver(w, r, g, delivery)
	case "pending", "issuing":
		if g.device() {
			agentError(w, r, "authorization_pending")
			return
		}
		agentError(w, r, "invalid_grant")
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
  WHERE grant_id=$2 AND (status IN ('pending','issuing') OR (status='ready' AND poll_after>$1)) RETURNING slow`, now, id).Scan(&slow)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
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
