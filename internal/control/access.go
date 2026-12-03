// Copyright (c) 2026 clxtch.dev
package control

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/store"
	"github.com/jackc/pgx/v5"
)

func (s *Control) listJSON(w http.ResponseWriter, r *http.Request, query, key string, args ...any) {
	after, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	if after == "" && key == "numeric" {
		after = "0"
	}
	rows, e := s.Store.DB.Query(r.Context(), query, append([]any{after, limit + 1}, args...)...)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer rows.Close()
	type element struct {
		ID   string
		Data json.RawMessage
	}
	items := make([]element, 0, limit+1)
	for rows.Next() {
		var row element
		if e = rows.Scan(&row.ID, &row.Data); e != nil {
			s.fail(w, r, e)
			return
		}
		items = append(items, row)
	}
	if e = rows.Err(); e != nil {
		s.fail(w, r, e)
		return
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		token := s.cursor(r, items[len(items)-1].ID)
		next = &token
	}
	data := make([]json.RawMessage, 0, len(items))
	for _, value := range items {
		data = append(data, value.Data)
	}
	jsonResponse(w, 200, map[string]any{"items": data, "nextCursor": next})
}

func (s *Control) users(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id,'email',email,'platformAdmin',platform_admin,'disabled',disabled_at IS NOT NULL)
 FROM clxtch.users WHERE id::text>$1 ORDER BY id::text LIMIT $2`, "")
}
func (s *Control) createUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email, Password string
		PlatformAdmin   bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	address, e := mail.ParseAddress(in.Email)
	if e != nil || address.Address != in.Email || len(in.Email) > 320 {
		problem(w, r, 422, "VALIDATION_FAILED", "Enter a valid email.")
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		problem(w, r, 429, "RATE_LIMITED", "Try again shortly.")
		return
	}
	hash, e := auth.Hash(in.Password)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	var id string
	e = s.Store.DB.QueryRow(r.Context(), `INSERT INTO clxtch.users(email,password_hash,platform_admin) VALUES($1,$2,$3) RETURNING id::text`,
		in.Email, hash, in.PlatformAdmin).Scan(&id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	p := who(r)
	s.Store.Audit(r.Context(), &p.ID, nil, "user.create", "succeeded")
	jsonResponse(w, 201, map[string]any{"id": id, "email": in.Email, "platformAdmin": in.PlatformAdmin, "disabled": false})
}
func (s *Control) patchUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("userId")
	if !uuid.MatchString(id) {
		problem(w, r, 404, "NOT_FOUND", "User not found.")
		return
	}
	var in struct{ Disabled, PlatformAdmin *bool }
	if !readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(635128532028)"); e != nil {
		s.fail(w, r, e)
		return
	}
	var email string
	var admin, disabled bool
	e = tx.QueryRow(ctx, `UPDATE clxtch.users SET platform_admin=coalesce($2,platform_admin),
 disabled_at=CASE WHEN $3::boolean IS NULL THEN disabled_at WHEN $3 THEN now() ELSE NULL END
 WHERE id=$1 RETURNING email,platform_admin,disabled_at IS NOT NULL`, id, in.PlatformAdmin, in.Disabled).Scan(&email, &admin, &disabled)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	var active bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.users WHERE platform_admin AND disabled_at IS NULL)`).Scan(&active); e != nil {
		s.fail(w, r, e)
		return
	}
	if !active {
		problem(w, r, 409, "CONFLICT", "Keep at least one active administrator.")
		return
	}
	if disabled {
		var orphan bool
		e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.server_memberships m JOIN clxtch.servers s ON s.id=m.server_id
  WHERE m.user_id=$1 AND m.role='owner' AND s.deleted_at IS NULL AND NOT EXISTS(
  SELECT 1 FROM clxtch.server_memberships n JOIN clxtch.users u ON u.id=n.user_id
  WHERE n.server_id=m.server_id AND n.role='owner' AND u.disabled_at IS NULL))`, id).Scan(&orphan)
		if e != nil {
			s.fail(w, r, e)
			return
		}
		if orphan {
			problem(w, r, 409, "CONFLICT", "Transfer owned servers before disabling this user.")
			return
		}
		if _, e = tx.Exec(ctx, `UPDATE clxtch.sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id); e != nil {
			s.fail(w, r, e)
			return
		}
		if _, e = tx.Exec(ctx, `UPDATE clxtch.api_credentials SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id); e != nil {
			s.fail(w, r, e)
			return
		}
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	p := who(r)
	s.Store.Audit(ctx, &p.ID, nil, "user.configure", "succeeded")
	jsonResponse(w, 200, map[string]any{"id": id, "email": email, "platformAdmin": admin, "disabled": disabled})
}
func (s *Control) password(w http.ResponseWriter, r *http.Request) {
	var in struct{ CurrentPassword, NewPassword string }
	if !readJSON(w, r, &in) {
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		problem(w, r, 429, "RATE_LIMITED", "Try again shortly.")
		return
	}
	ctx := r.Context()
	p := who(r)
	var old string
	if e := s.Store.DB.QueryRow(ctx, `SELECT password_hash FROM clxtch.users WHERE id=$1`, p.ID).Scan(&old); e != nil {
		s.fail(w, r, e)
		return
	}
	if !auth.Verify(old, in.CurrentPassword) {
		problem(w, r, 403, "FORBIDDEN", "Current password does not match.")
		return
	}
	hash, e := auth.Hash(in.NewPassword)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE clxtch.users SET password_hash=$2 WHERE id=$1 AND password_hash=$3`, p.ID, hash, old)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag.RowsAffected() == 0 {
		problem(w, r, 409, "CONFLICT", "Password changed during this request.")
		return
	}
	for _, table := range []string{"sessions", "api_credentials"} {
		if _, e = tx.Exec(ctx, `UPDATE clxtch.`+table+` SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, p.ID); e != nil {
			s.fail(w, r, e)
			return
		}
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	s.Store.Audit(ctx, &p.ID, nil, "account.password", "succeeded")
	cookie(w, accessCookie, "", -1)
	cookie(w, refreshCookie, "", -1)
	w.WriteHeader(204)
}

func (s *Control) tokens(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id,'scopes',scopes,'expiresAt',expires_at,'revokedAt',revoked_at)
 FROM clxtch.api_credentials WHERE user_id=$3 AND id::text>$1 ORDER BY id::text LIMIT $2`, "", who(r).ID)
}
func (s *Control) createToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Scopes    []string
		ExpiresAt time.Time
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Scopes) == 0 || len(in.Scopes) > 27 || time.Until(in.ExpiresAt) < time.Minute || time.Until(in.ExpiresAt) > 365*24*time.Hour {
		problem(w, r, 422, "VALIDATION_FAILED", "Choose valid scopes and an expiry within one year.")
		return
	}
	slices.Sort(in.Scopes)
	in.Scopes = slices.Compact(in.Scopes)
	var count int
	e := s.Store.DB.QueryRow(r.Context(), `SELECT count(*) FROM clxtch.permissions WHERE code=ANY($1)`, in.Scopes).Scan(&count)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if count != len(in.Scopes) {
		problem(w, r, 422, "VALIDATION_FAILED", "Unknown scope.")
		return
	}
	token := auth.Token()
	p := who(r)
	var id string
	e = s.Store.DB.QueryRow(r.Context(), `INSERT INTO clxtch.api_credentials (user_id,token_digest,scopes,expires_at) VALUES($1,$2,$3,$4)
 RETURNING id::text`, p.ID, auth.Digest(s.Key, "api", token), in.Scopes, in.ExpiresAt).Scan(&id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	s.Store.Audit(r.Context(), &p.ID, nil, "api_credential.create", "succeeded")
	jsonResponse(w, 201, map[string]any{"credential": map[string]any{"id": id, "scopes": in.Scopes, "expiresAt": in.ExpiresAt, "revokedAt": nil}, "token": token})
}
func (s *Control) revokeToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("credentialId")
	if !uuid.MatchString(id) {
		problem(w, r, 404, "NOT_FOUND", "Credential not found.")
		return
	}
	p := who(r)
	tag, e := s.Store.DB.Exec(r.Context(), `UPDATE clxtch.api_credentials SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 AND user_id=$2`, id, p.ID)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag.RowsAffected() == 0 {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	s.Store.Audit(r.Context(), &p.ID, nil, "api_credential.revoke", "succeeded")
	w.WriteHeader(204)
}
func (s *Control) members(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT m.user_id::text,jsonb_build_object('userId',m.user_id,'role',m.role,'permissions',
 coalesce((SELECT jsonb_agg(p.permission ORDER BY p.permission) FROM clxtch.member_permissions p WHERE p.server_id=m.server_id AND p.user_id=m.user_id),'[]'::jsonb))
 FROM clxtch.server_memberships m WHERE m.server_id=$3 AND m.user_id::text>$1 ORDER BY m.user_id::text LIMIT $2`, "", r.PathValue("serverId"))
}
func (s *Control) setMember(w http.ResponseWriter, r *http.Request) {
	server, user := r.PathValue("serverId"), r.PathValue("userId")
	if !uuid.MatchString(user) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	p := who(r)
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	// Serialize ownership adjustments with administrator user disabling.
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(635128532028)"); e != nil {
		s.fail(w, r, e)
		return
	}
	var currentRole, callerRole string
	current := tx.QueryRow(ctx, `SELECT role FROM clxtch.server_memberships WHERE server_id=$1 AND user_id=$2`, server, user).Scan(&currentRole)
	if current != nil && !errors.Is(current, pgx.ErrNoRows) {
		s.fail(w, r, current)
		return
	}
	if !p.Admin {
		if e = tx.QueryRow(ctx, `SELECT role FROM clxtch.server_memberships WHERE server_id=$1 AND user_id=$2`, server, p.ID).Scan(&callerRole); e != nil {
			s.fail(w, r, e)
			return
		}
		if callerRole != "owner" {
			problem(w, r, 403, "FORBIDDEN", "Only owners and administrators can change access.")
			return
		}
	}
	var in struct {
		Role        string
		Permissions []string
	}
	if r.Method != "DELETE" {
		if !readJSON(w, r, &in) {
			return
		}
		if !slices.Contains([]string{"owner", "operator", "viewer", "custom"}, in.Role) || len(in.Permissions) > 27 || (in.Role != "custom" && len(in.Permissions) > 0) {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid role or permissions.")
			return
		}
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.server_memberships(server_id,user_id,role) VALUES ($1,$2,$3)
  ON CONFLICT(server_id,user_id) DO UPDATE SET role=excluded.role`, server, user, in.Role); e != nil {
			s.fail(w, r, e)
			return
		}
		if _, e = tx.Exec(ctx, `DELETE FROM clxtch.member_permissions WHERE server_id=$1 AND user_id=$2`, server, user); e != nil {
			s.fail(w, r, e)
			return
		}
		if in.Permissions == nil {
			in.Permissions = []string{}
		}
		slices.Sort(in.Permissions)
		in.Permissions = slices.Compact(in.Permissions)
		for _, permission := range in.Permissions {
			if _, e = tx.Exec(ctx, `INSERT INTO clxtch.member_permissions VALUES($1,$2,$3)`, server, user, permission); e != nil {
				s.fail(w, r, e)
				return
			}
		}
	} else {
		if _, e = tx.Exec(ctx, `DELETE FROM clxtch.server_memberships WHERE server_id=$1 AND user_id=$2`, server, user); e != nil {
			s.fail(w, r, e)
			return
		}
	}
	var owner bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.server_memberships m JOIN clxtch.users u ON u.id=m.user_id
 WHERE m.server_id=$1 AND m.role='owner' AND u.disabled_at IS NULL)`, server).Scan(&owner)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if !owner {
		problem(w, r, 409, "CONFLICT", "Keep at least one active server owner.")
		return
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'members.change','succeeded')`, p.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	if r.Method == "DELETE" {
		w.WriteHeader(204)
		return
	}
	jsonResponse(w, 200, map[string]any{"userId": user, "role": in.Role, "permissions": in.Permissions})
}
func (s *Control) audit(w http.ResponseWriter, r *http.Request) {
	var target *string
	if id := r.PathValue("serverId"); id != "" {
		target = &id
	}
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id::text,'occurredAt',occurred_at,'actorId',actor_id,
 'requestId',request_id,'action',action,'outcome',outcome,'details',details) FROM clxtch.audit_events
 WHERE id>$1::bigint AND ($3::uuid IS NULL OR server_id=$3) ORDER BY id LIMIT $2`, "numeric", target)
}

func (s *Control) patchServer(w http.ResponseWriter, r *http.Request) {
	tag := getCondition(w, r)
	if tag == "" {
		return
	}
	var in struct {
		Name                              *string
		CPUMillis                         *int
		MemoryBytes, HeapBytes, DiskBytes *int64
		JVMPreset                         *string
		RestartOnCrash, UpdateOnRestart   *bool
	}
	// Resource changes require a node reservation and a separately reconciled container spec.
	var raw map[string]json.RawMessage
	if !readJSON(w, r, &raw) {
		return
	}
	if len(raw) == 0 {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a configuration change.")
		return
	}
	for k, data := range raw {
		var dest any
		switch k {
		case "name":
			dest = &in.Name
		case "jvmPreset":
			dest = &in.JVMPreset
		case "restartOnCrash":
			dest = &in.RestartOnCrash
		case "updateOnRestart":
			dest = &in.UpdateOnRestart
		default:
			problem(w, r, 422, "UNSUPPORTED_CAPABILITY", "This configuration field requires reprovisioning.")
			return
		}
		if string(data) == "null" || json.Unmarshal(data, dest) != nil {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid configuration value.")
			return
		}
	}
	id := r.PathValue("serverId")
	ctx := r.Context()
	v, e := s.Store.Server(ctx, id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag != store.ETag(v) {
		problem(w, r, 412, "PRECONDITION_FAILED", "Server configuration or state changed.")
		return
	}
	if in.Name != nil && (strings.TrimSpace(*in.Name) == "" || len(*in.Name) > 100) || in.JVMPreset != nil && *in.JVMPreset != "balanced" && *in.JVMPreset != "aikar" {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid name or JVM preset.")
		return
	}
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	changed, e := tx.Exec(ctx, `UPDATE clxtch.servers SET name=coalesce($2,name),jvm_preset=coalesce($3,jvm_preset),
 restart_on_crash=coalesce($4,restart_on_crash),update_on_restart=coalesce($5,update_on_restart),spec_revision=spec_revision+1
 WHERE id=$1 AND spec_revision=$6 AND content_revision=$7 AND observed_state=$8 AND desired_running=$9`, id, in.Name, in.JVMPreset, in.RestartOnCrash, in.UpdateOnRestart, v.Revision, v.ContentRevision, v.State, v.Running)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if changed.RowsAffected() == 0 {
		problem(w, r, 412, "PRECONDITION_FAILED", "Server configuration or state changed.")
		return
	}
	p := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'server.configure','succeeded')`, p.ID, id); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	s.getServer(w, r)
}
func (s *Control) players(w http.ResponseWriter, r *http.Request) {
	list := r.URL.Query().Get("list")
	if list != "" && !slices.Contains([]string{"online", "banned", "allowlist", "operators"}, list) {
		problem(w, r, 422, "VALIDATION_FAILED", "Unknown player roster.")
		return
	}
	players, e := agentRead[[]model.Player](s, r, "/players?list="+list)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	after, limit, err := s.page(w, r)
	if err != nil {
		problem(w, r, 422, "VALIDATION_FAILED", err.Error())
		return
	}
	slices.SortFunc(players, func(a, b model.Player) int { return strings.Compare(a.ID, b.ID) })
	items := make([]model.Player, 0, limit+1)
	for _, p := range players {
		if p.ID > after && uuid.MatchString(p.ID) && namePattern.MatchString(p.Name) {
			items = append(items, p)
			if len(items) > limit {
				break
			}
		}
	}
	respondPage(s, w, r, items, limit, func(p model.Player) string { return p.ID })
}
