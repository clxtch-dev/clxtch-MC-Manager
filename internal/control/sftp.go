// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"
)

func (s *Control) syncSFTP(ctx context.Context, node nodeIdentity) error {
	if node.SFTP == nil {
		return nil
	}
	rows, e := s.Store.DB.Query(ctx, `SELECT v.id::text,v.server_id::text,v.public_key,v.password_hash,v.writable,v.expires_at
 FROM clxtch.sftp_credentials v JOIN clxtch.servers s ON s.id=v.server_id JOIN clxtch.users u ON u.id=v.user_id
 JOIN clxtch.server_memberships m ON m.server_id=v.server_id AND m.user_id=v.user_id
 WHERE s.node_id=$1 AND s.deleted_at IS NULL AND u.disabled_at IS NULL AND v.revoked_at IS NULL AND v.expires_at>now()
 AND (u.platform_admin OR m.role IN('owner','operator') OR m.role='custom' AND EXISTS(
  SELECT 1 FROM clxtch.member_permissions WHERE server_id=s.id AND user_id=u.id AND permission='files.read'))
 AND (NOT v.writable OR u.platform_admin OR m.role='owner' OR m.role='custom' AND EXISTS(
  SELECT 1 FROM clxtch.member_permissions WHERE server_id=s.id AND user_id=u.id AND permission='files.write'))
 ORDER BY v.id LIMIT 2001`, node.ID)
	if e != nil {
		return e
	}
	defer rows.Close()
	grants := make([]model.SFTPGrant, 0)
	for rows.Next() {
		var g model.SFTPGrant
		if e = rows.Scan(&g.ID, &g.ServerID, &g.PublicKey, &g.PasswordHash, &g.Writable, &g.ExpiresAt); e != nil {
			return e
		}
		grants = append(grants, g)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	rows.Close()
	if len(grants) > 2000 {
		return errors.New("SFTP credential limit")
	}
	response, e := s.agentRequest(ctx, node.ID, http.MethodPut, "/sftp/credentials", mustJSON(grants))
	if e != nil {
		return e
	}
	defer response.Body.Close()
	if response.StatusCode != 204 {
		return errors.New("SFTP grant refresh failed")
	}
	return nil
}

func (s *Control) sftpIdentity(ctx context.Context, server string) (model.SFTPIdentity, error) {
	var identity model.SFTPIdentity
	var raw json.RawMessage
	e := s.Store.DB.QueryRow(ctx, `SELECT n.capabilities->'sftp' FROM clxtch.servers s JOIN clxtch.nodes n ON n.id=s.node_id
 WHERE s.id=$1 AND s.deleted_at IS NULL AND n.revoked_at IS NULL`, server).Scan(&raw)
	if e != nil {
		return identity, e
	}
	if json.Unmarshal(raw, &identity) != nil || identity.Port < 1 || identity.Port > 65535 || identity.Host == "" || identity.HostKeyFingerprint == "" {
		return identity, errors.New("SFTP is not enabled on this node")
	}
	return identity, nil
}
func (s *Control) sftpList(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("serverId")
	identity, e := s.sftpIdentity(r.Context(), server)
	if e != nil {
		problem(w, r, 422, "UNSUPPORTED_CAPABILITY", "SFTP is unavailable on this node.")
		return
	}
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id,'userId',user_id,'username','clxtch-'||id::text,
 'host',$4::text,'port',$5::integer,'hostKeyFingerprint',$6::text,'writable',writable,'expiresAt',expires_at)
 FROM clxtch.sftp_credentials WHERE server_id=$3 AND revoked_at IS NULL AND id::text>$1 ORDER BY id::text LIMIT $2`, "",
		server, identity.Host, identity.Port, identity.HostKeyFingerprint)
}
func (s *Control) sftpCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID, PublicKey string
		Writable          bool
		ExpiresAt         time.Time
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !uuid.MatchString(in.UserID) || time.Until(in.ExpiresAt) < time.Minute || time.Until(in.ExpiresAt) > 24*time.Hour || len(in.PublicKey) > 8192 {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a member, optional SSH public key and an expiry within 24 hours.")
		return
	}
	ctx := r.Context()
	server := r.PathValue("serverId")
	identity, e := s.sftpIdentity(ctx, server)
	if e != nil {
		problem(w, r, 422, "UNSUPPORTED_CAPABILITY", "SFTP is unavailable on this node.")
		return
	}
	var target principal
	e = s.Store.DB.QueryRow(ctx, `SELECT u.id::text,u.platform_admin FROM clxtch.users u JOIN clxtch.server_memberships m ON m.user_id=u.id
 WHERE u.id=$1 AND m.server_id=$2 AND u.disabled_at IS NULL`, in.UserID, server).Scan(&target.ID, &target.Admin)
	if e != nil || !s.permits(ctx, target, server, "files.read") || in.Writable && !s.permits(ctx, target, server, "files.write") {
		problem(w, r, 422, "VALIDATION_FAILED", "That member lacks the requested file permissions.")
		return
	}
	var pub, hash, password *string
	if in.PublicKey != "" {
		key, _, options, rest, e := ssh.ParseAuthorizedKey([]byte(in.PublicKey))
		if e != nil || len(strings.TrimSpace(string(rest))) > 0 || len(options) > 0 {
			problem(w, r, 422, "VALIDATION_FAILED", "Provide one plain OpenSSH public key.")
			return
		}
		canonical := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		pub = &canonical
	} else {
		select {
		case s.hashSlots <- struct{}{}:
			defer func() { <-s.hashSlots }()
		default:
			problem(w, r, 429, "RATE_LIMITED", "Try again shortly.")
			return
		}
		plain := auth.Token()
		hashed, e := auth.Hash(plain)
		if e != nil {
			s.fail(w, r, e)
			return
		}
		password = &plain
		hash = &hashed
	}
	id := model.ID()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.sftp_credentials(id,server_id,user_id,public_key,password_hash,writable,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, id, server, in.UserID, pub, hash, in.Writable, in.ExpiresAt); e != nil {
		s.fail(w, r, e)
		return
	}
	caller := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'sftp.create','succeeded')`, caller.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 201, map[string]any{"credential": map[string]any{"id": id, "userId": in.UserID, "username": "clxtch-" + id, "writable": in.Writable,
		"expiresAt": in.ExpiresAt, "host": identity.Host, "port": identity.Port, "hostKeyFingerprint": identity.HostKeyFingerprint}, "password": password})
}
func (s *Control) sftpRevoke(w http.ResponseWriter, r *http.Request) {
	id, server := r.PathValue("credentialId"), r.PathValue("serverId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE clxtch.sftp_credentials SET revoked_at=coalesce(revoked_at,now()) WHERE server_id=$1 AND id=$2`, server, id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag.RowsAffected() != 1 {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	caller := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'sftp.revoke','succeeded')`, caller.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	w.WriteHeader(204)
}
