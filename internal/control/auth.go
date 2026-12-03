// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

const accessCookie = "__Host-clxtch-session"
const refreshCookie = "__Host-clxtch-refresh"

type principal struct {
	ID, Email, Session string
	Admin              bool
	Scopes             []string
	Expires            time.Time
}
type principalKey struct{}

func who(r *http.Request) principal { p, _ := r.Context().Value(principalKey{}).(principal); return p }
func (s *Control) csrf(id string) string {
	return base64.RawURLEncoding.EncodeToString(auth.Digest(s.Key, "csrf", id))
}
func same(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}
func (s *Control) authenticate(r *http.Request) (principal, error) {
	var p principal
	if header := r.Header.Get("Authorization"); header != "" {
		token, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || len(token) != 43 {
			return p, pgx.ErrNoRows
		}
		e := s.Store.DB.QueryRow(r.Context(), `SELECT u.id::text,u.email,c.scopes,c.expires_at
  FROM clxtch.api_credentials c JOIN clxtch.users u ON u.id=c.user_id
  WHERE c.token_digest=$1 AND c.revoked_at IS NULL AND c.expires_at>now() AND u.disabled_at IS NULL`,
			auth.Digest(s.Key, "api", token)).Scan(&p.ID, &p.Email, &p.Scopes, &p.Expires)
		return p, e
	}
	c, e := r.Cookie(accessCookie)
	if e != nil || len(c.Value) != 43 {
		return p, pgx.ErrNoRows
	}
	e = s.Store.DB.QueryRow(r.Context(), `SELECT u.id::text,u.email,u.platform_admin,v.id::text,t.expires_at
 FROM clxtch.access_tokens t JOIN clxtch.sessions v ON v.id=t.session_id JOIN clxtch.users u ON u.id=v.user_id
 WHERE t.token_digest=$1 AND t.expires_at>now() AND v.expires_at>now() AND v.revoked_at IS NULL AND u.disabled_at IS NULL`,
		auth.Digest(s.Key, "access", c.Value)).Scan(&p.ID, &p.Email, &p.Admin, &p.Session, &p.Expires)
	return p, e
}

var operator = map[string]bool{"server.read": true, "power.write": true, "console.read": true, "console.write": true,
	"telemetry.read": true, "files.read": true, "content.read": true, "updates.read": true, "backups.read": true,
	"schedule.read": true, "players.read": true, "players.moderate": true}
var viewer = map[string]bool{"server.read": true, "telemetry.read": true, "players.read": true}

func (s *Control) permits(ctx context.Context, p principal, id, permission string) bool {
	if p.ID == "" {
		return false
	}
	if p.Admin {
		return true
	}
	if p.Scopes != nil {
		allowed := false
		for _, scope := range p.Scopes {
			if scope == permission {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	var role string
	var supplied bool
	e := s.Store.DB.QueryRow(ctx, `SELECT m.role,EXISTS(SELECT 1 FROM clxtch.member_permissions v
 WHERE v.server_id=m.server_id AND v.user_id=m.user_id AND v.permission=$3)
 FROM clxtch.server_memberships m JOIN clxtch.servers s ON s.id=m.server_id
 WHERE m.server_id=$1 AND m.user_id=$2 AND s.deleted_at IS NULL`, id, p.ID, permission).Scan(&role, &supplied)
	if e != nil {
		return false
	}
	switch role {
	case "owner":
		return true
	case "operator":
		return operator[permission]
	case "viewer":
		return viewer[permission]
	case "custom":
		return supplied
	}
	return false
}

func (s *Control) guarded(guard string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, e := s.authenticate(r)
		if e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				problem(w, r, 401, "AUTH_REQUIRED", "Sign in to continue.")
			} else {
				problem(w, r, 503, "DATABASE_UNAVAILABLE", "Authentication is unavailable.")
			}
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		if p.Session != "" && r.Method != "GET" && (!s.trusted(r) || !same(r.Header.Get("X-CSRF-Token"), s.csrf(p.Session))) {
			problem(w, r, 403, "FORBIDDEN", "Request origin or verification token is invalid.")
			return
		}
		id := r.PathValue("serverId")
		if id != "" && !uuid.MatchString(id) {
			problem(w, r, 404, "NOT_FOUND", "Server not found.")
			return
		}
		if guard == "platform-admin" && !p.Admin || guard == "browser" && p.Session == "" {
			s.Store.Audit(r.Context(), &p.ID, nil, "access.denied", "denied")
			problem(w, r, 403, "FORBIDDEN", "This action requires an authorized browser session.")
			return
		}
		if guard != "platform-admin" && guard != "browser" && guard != "authenticated" && !s.permits(r.Context(), p, id, guard) {
			s.Store.Audit(r.Context(), &p.ID, nil, guard, "denied")
			problem(w, r, 404, "NOT_FOUND", "Server not found or access denied.")
			return
		}
		next(w, r)
	}
}
func (s *Control) trusted(r *http.Request) bool { return same(r.Header.Get("Origin"), s.Origin) }
func sessionResponse(w http.ResponseWriter, p principal, csrf string) {
	jsonResponse(w, 200, map[string]any{"user": map[string]any{"id": p.ID, "email": p.Email, "platformAdmin": p.Admin, "disabled": false}, "expiresAt": p.Expires, "csrfToken": csrf})
}
func cookie(w http.ResponseWriter, name, token string, lifetime int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: token, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: lifetime})
}
func (s *Control) newAccess(ctx context.Context, tx pgx.Tx, session string) (string, time.Time, error) {
	token := auth.Token()
	var expiry time.Time
	e := tx.QueryRow(ctx, `INSERT INTO clxtch.access_tokens (token_digest,session_id,expires_at)
 VALUES ($1,$2,now()+interval '10 minutes') RETURNING expires_at`,
		auth.Digest(s.Key, "access", token), session).Scan(&expiry)
	return token, expiry, e
}

func (s *Control) throttle(ctx context.Context, subject string, max int) bool {
	var n int
	e := s.Store.DB.QueryRow(ctx, `INSERT INTO clxtch.auth_throttles (subject_digest,attempts,window_ends_at)
 VALUES ($1,1,now()+interval '5 minutes') ON CONFLICT (subject_digest)
 DO UPDATE SET attempts=CASE WHEN clxtch.auth_throttles.window_ends_at<=now() THEN 1
 ELSE least(clxtch.auth_throttles.attempts,100000)+1 END,
 window_ends_at=CASE WHEN clxtch.auth_throttles.window_ends_at<=now() THEN excluded.window_ends_at
 ELSE clxtch.auth_throttles.window_ends_at END RETURNING attempts`, auth.Digest(s.Key, "throttle", subject)).Scan(&n)
	return e == nil && n <= max
}
func (s *Control) login(w http.ResponseWriter, r *http.Request) {
	if !s.trusted(r) {
		problem(w, r, 403, "FORBIDDEN", "Request origin is invalid.")
		return
	}
	var input struct{ Email, Password string }
	if !readJSON(w, r, &input) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(input.Email))
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if len(email) < 3 || len(email) > 320 || len(input.Password) > 256 {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid credentials format.")
		return
	}
	if !s.throttle(r.Context(), "ip:"+host, 100) || !s.throttle(r.Context(), "account:"+email, 12) {
		w.Header().Set("Retry-After", "300")
		problem(w, r, 429, "RATE_LIMITED", "Too many sign-in attempts.")
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		problem(w, r, 429, "RATE_LIMITED", "Try again shortly.")
		return
	}
	var p principal
	var hash string
	e := s.Store.DB.QueryRow(r.Context(), `SELECT id::text,email,password_hash,platform_admin FROM clxtch.users
 WHERE lower(email)=$1 AND disabled_at IS NULL`, email).Scan(&p.ID, &p.Email, &hash, &p.Admin)
	if e != nil {
		hash = s.dummyHash
	}
	valid := auth.Verify(hash, input.Password)
	if e != nil || !valid {
		problem(w, r, 401, "AUTH_REQUIRED", "Email or password is incorrect.")
		return
	}
	tx, e := s.Store.DB.Begin(r.Context())
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(r.Context())
	p.Session = model.ID()
	if _, e = tx.Exec(r.Context(), `INSERT INTO clxtch.sessions (id,user_id,expires_at) VALUES ($1,$2,now()+interval '30 days')`, p.Session, p.ID); e != nil {
		s.fail(w, r, e)
		return
	}
	refresh := auth.Token()
	if _, e = tx.Exec(r.Context(), `INSERT INTO clxtch.refresh_tokens (token_digest,session_id) VALUES ($1,$2)`, auth.Digest(s.Key, "refresh", refresh), p.Session); e != nil {
		s.fail(w, r, e)
		return
	}
	access, exp, e := s.newAccess(r.Context(), tx, p.Session)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	p.Expires = exp
	if e = tx.Commit(r.Context()); e != nil {
		s.fail(w, r, e)
		return
	}
	cookie(w, accessCookie, access, 600)
	cookie(w, refreshCookie, refresh, 2592000)
	sessionResponse(w, p, s.csrf(p.Session))
}
func (s *Control) refresh(w http.ResponseWriter, r *http.Request) {
	if !s.trusted(r) {
		problem(w, r, 403, "FORBIDDEN", "Request origin is invalid.")
		return
	}
	c, e := r.Cookie(refreshCookie)
	if e != nil || len(c.Value) != 43 {
		problem(w, r, 401, "AUTH_REQUIRED", "Sign in to continue.")
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	var p principal
	var used *time.Time
	var familyExpiry time.Time
	old := auth.Digest(s.Key, "refresh", c.Value)
	e = tx.QueryRow(ctx, `SELECT v.id::text,u.id::text,u.email,u.platform_admin,t.consumed_at,v.expires_at
 FROM clxtch.refresh_tokens t JOIN clxtch.sessions v ON v.id=t.session_id JOIN clxtch.users u ON u.id=v.user_id
 WHERE t.token_digest=$1 AND v.expires_at>now() AND v.revoked_at IS NULL AND u.disabled_at IS NULL FOR UPDATE OF v,t`, old).
		Scan(&p.Session, &p.ID, &p.Email, &p.Admin, &used, &familyExpiry)
	if e != nil || !same(r.Header.Get("X-CSRF-Token"), s.csrf(p.Session)) {
		problem(w, r, 401, "AUTH_REQUIRED", "Sign in to continue.")
		return
	}
	if used != nil || r.Method == "DELETE" {
		if _, e = tx.Exec(ctx, `UPDATE clxtch.sessions SET revoked_at=now() WHERE id=$1`, p.Session); e != nil {
			s.fail(w, r, e)
			return
		}
		if e = tx.Commit(ctx); e != nil {
			s.fail(w, r, e)
			return
		}
		cookie(w, accessCookie, "", -1)
		cookie(w, refreshCookie, "", -1)
		if r.Method == "DELETE" {
			w.WriteHeader(204)
		} else {
			problem(w, r, 401, "AUTH_REQUIRED", "Session revoked. Sign in again.")
		}
		return
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.refresh_tokens SET consumed_at=now() WHERE token_digest=$1`, old); e != nil {
		s.fail(w, r, e)
		return
	}
	refresh := auth.Token()
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.refresh_tokens (token_digest,session_id,parent_digest) VALUES ($1,$2,$3)`,
		auth.Digest(s.Key, "refresh", refresh), p.Session, old); e != nil {
		s.fail(w, r, e)
		return
	}
	access, exp, e := s.newAccess(ctx, tx, p.Session)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	p.Expires = exp
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	cookie(w, accessCookie, access, 600)
	cookie(w, refreshCookie, refresh, max(1, int(time.Until(familyExpiry).Seconds())))
	sessionResponse(w, p, s.csrf(p.Session))
}

func (s *Control) Bootstrap(ctx context.Context, email, password string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") || len(email) > 320 {
		return errors.New("invalid email")
	}
	parsed, e := auth.Hash(password)
	if e != nil {
		return e
	}
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(635128532028)"); e != nil {
		return e
	}
	var exists bool
	if e = tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM clxtch.users WHERE platform_admin)").Scan(&exists); e != nil {
		return e
	}
	if exists {
		return errors.New("administrator has already been initialized")
	}
	var id string
	if e = tx.QueryRow(ctx, `INSERT INTO clxtch.users (email,password_hash,platform_admin) VALUES ($1,$2,true) RETURNING id::text`, email, parsed).Scan(&id); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events (actor_id,action,outcome) VALUES ($1,'admin.bootstrap','succeeded')`, id); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

var _ = json.Valid
