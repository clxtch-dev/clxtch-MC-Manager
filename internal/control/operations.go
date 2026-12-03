// Copyright (c) 2026 clxtch.dev
package control

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

var namePattern = regexp.MustCompile("^[A-Za-z0-9_]{1,16}$")

func (s *Control) playerAction(w http.ResponseWriter, r *http.Request) {
	var in struct{ Action, Reason string }
	if !readJSON(w, r, &in) {
		return
	}
	cmd := map[string]string{"kick": "kick", "ban": "ban", "pardon": "pardon", "allowlist_add": "whitelist add", "allowlist_remove": "whitelist remove", "op": "op", "deop": "deop"}[in.Action]
	if cmd == "" || len(in.Reason) > 512 || strings.ContainsAny(in.Reason, "\x00\r\n") {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid player action.")
		return
	}
	if (cmd == "op" || cmd == "deop") && !s.permits(r.Context(), who(r), r.PathValue("serverId"), "players.op") {
		problem(w, r, 403, "FORBIDDEN", "Operator changes require players.op.")
		return
	}
	roster := map[string]string{"pardon": "banned", "allowlist_remove": "allowlist", "deop": "operators"}[in.Action]
	players, e := agentRead[[]model.Player](s, r, "/players?list="+roster)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	for _, player := range players {
		if namePattern.MatchString(player.Name) && player.ID == r.PathValue("playerId") {
			command := cmd + " " + player.Name
			if in.Reason != "" && (cmd == "kick" || cmd == "ban") {
				command += " " + in.Reason
			}
			s.accept(w, r, "player", "", map[string]string{"command": command})
			return
		}
	}
	s.fail(w, r, pgx.ErrNoRows)
}

func (s *Control) files(w http.ResponseWriter, r *http.Request) {
	after, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	q := url.Values{"after": {after}, "limit": {strconv.Itoa(limit + 1)}, "directory": {r.URL.Query().Get("directory")}}
	items, e := agentRead[[]map[string]any](s, r, "/files?"+q.Encode())
	if e != nil {
		s.fail(w, r, e)
		return
	}
	respondPage(s, w, r, items, limit, func(v map[string]any) string { p, _ := v["path"].(string); return p })
}
func (s *Control) file(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("path")
	if target == "" {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a file path.")
		return
	}
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	response, e := s.agentRequest(r.Context(), v.NodeID, "GET", "/instances/"+v.ID+"/file?"+url.Values{"path": {target}}.Encode(), nil)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		problem(w, r, response.StatusCode, "FILE_UNAVAILABLE", "File is unavailable.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("ETag", response.Header.Get("ETag"))
	io.Copy(w, response.Body)
}
func (s *Control) writeFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a file path.")
		return
	}
	create := r.Header.Get("If-None-Match") == "*"
	condition := r.Header.Get("If-Match")
	if (condition == "") == !create {
		problem(w, r, 428, "PRECONDITION_REQUIRED", "Provide exactly one write precondition.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 24<<20)
	data, e := io.ReadAll(r.Body)
	if e != nil {
		problem(w, r, 413, "LIMIT_EXCEEDED", "File exceeds the transfer limit.")
		return
	}
	k := r.Header.Get("Idempotency-Key")
	if k == "" {
		k = model.ID()
	}
	if len(k) > 128 {
		problem(w, r, 422, "VALIDATION_FAILED", "Idempotency key is too long.")
		return
	}
	job, e := s.Store.Enqueue(r.Context(), who(r).ID, r.PathValue("serverId"), "file_write", k, "", mustJSON(map[string]any{
		"path": path, "data": base64.StdEncoding.EncodeToString(data), "ifMatch": condition, "create": create,
	}))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	timeout := time.NewTimer(20 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-timeout.C:
			jobResponse(w, job)
			return
		case <-tick.C:
			current, e := s.Store.Job(r.Context(), job.ID)
			if e != nil {
				s.fail(w, r, e)
				return
			}
			if current.State == "succeeded" {
				var result struct {
					File json.RawMessage
					ETag string
				}
				if json.Unmarshal(current.Result, &result) != nil {
					s.fail(w, r, fmt.Errorf("invalid file result"))
					return
				}
				w.Header().Set("ETag", result.ETag)
				jsonResponse(w, 200, result.File)
				return
			}
			if current.State == "failed" {
				var failure struct{ Detail string }
				json.Unmarshal(current.Failure, &failure)
				status := 422
				code := "VALIDATION_FAILED"
				if strings.Contains(failure.Detail, "changed") || strings.Contains(failure.Detail, "already exists") {
					status = 412
					code = "PRECONDITION_FAILED"
				}
				problem(w, r, status, code, failure.Detail)
				return
			}
		}
	}
}
func (s *Control) fileActions(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Actions []struct {
			Action, Path, Destination, Mode, Format string
			Paths                                   []string
		}
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Actions) < 1 || len(body.Actions) > 100 {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide 1 to 100 file actions.")
		return
	}
	s.accept(w, r, "file_actions", "", body)
}
func mustJSON(data any) []byte { b, _ := json.Marshal(data); return b }

func (s *Control) backups(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id,'kind',kind,'state',state,'contentRevision',content_revision::text,
 'sha512',encode(digest,'hex'),'bytes',bytes::text,'createdAt',created_at,'retainUntil',retain_until)
 FROM clxtch.snapshots WHERE server_id=$3 AND state<>'deleted' AND id::text>$1 ORDER BY id::text LIMIT $2`, "", r.PathValue("serverId"))
}
func (s *Control) restore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("backupId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	if tag := getCondition(w, r); tag != "" {
		s.accept(w, r, "restore", tag, map[string]any{"backupId": id})
	}
}
func (s *Control) removeBackup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("backupId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	s.accept(w, r, "backup_delete", "", map[string]any{"backupId": id})
}

type policy struct {
	KeepLast      int `json:"keepLast"`
	RetentionDays int `json:"retentionDays"`
}

func (s *Control) backupPolicy(w http.ResponseWriter, r *http.Request) {
	var p policy
	e := s.Store.DB.QueryRow(r.Context(), `SELECT coalesce(p.keep_last,7),coalesce(p.retention_days,30)
 FROM clxtch.servers s LEFT JOIN clxtch.backup_policies p ON p.server_id=s.id WHERE s.id=$1 AND s.deleted_at IS NULL`,
		r.PathValue("serverId")).Scan(&p.KeepLast, &p.RetentionDays)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 200, p)
}
func (s *Control) setBackupPolicy(w http.ResponseWriter, r *http.Request) {
	var p policy
	if !readJSON(w, r, &p) {
		return
	}
	if p.KeepLast < 1 || p.KeepLast > 1000 || p.RetentionDays < 1 || p.RetentionDays > 3650 {
		problem(w, r, 422, "VALIDATION_FAILED", "Retention limits are out of range.")
		return
	}
	id := r.PathValue("serverId")
	_, e := s.Store.DB.Exec(r.Context(), `INSERT INTO clxtch.backup_policies VALUES($1,$2,$3) ON CONFLICT(server_id)
 DO UPDATE SET keep_last=$2,retention_days=$3`, id, p.KeepLast, p.RetentionDays)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	caller := who(r)
	s.Store.Audit(r.Context(), &caller.ID, &id, "backup.policy", "succeeded")
	jsonResponse(w, 200, p)
}
