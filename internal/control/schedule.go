// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"
)

type timing struct {
	Cron, Timezone  string
	IntervalSeconds int
}
type task struct {
	Action    string
	Arguments json.RawMessage
}
type scheduleInput struct {
	Timing  timing
	Task    task
	Enabled bool
}

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
var requiredAction = map[string]string{"restart": "power.write", "backup": "backups.write", "update_check": "updates.write", "broadcast": "console.write", "command": "console.write"}

func occurrence(t timing, after time.Time) (time.Time, error) {
	if t.IntervalSeconds >= 60 && t.Cron == "" && t.Timezone == "" {
		return after.Add(time.Duration(t.IntervalSeconds) * time.Second), nil
	}
	if t.Cron == "" || t.IntervalSeconds != 0 || len(t.Cron) > 120 || strings.Contains(t.Cron, "=") {
		return time.Time{}, errors.New("choose one cron expression or interval")
	}
	loc, e := time.LoadLocation(t.Timezone)
	if e != nil || t.Timezone == "" || t.Timezone == "Local" {
		return time.Time{}, errors.New("invalid IANA time zone")
	}
	schedule, e := cronParser.Parse("CRON_TZ=" + loc.String() + " " + t.Cron)
	if e != nil {
		return time.Time{}, errors.New("invalid cron expression")
	}
	next := schedule.Next(after)
	if next.IsZero() {
		return time.Time{}, errors.New("cron expression never runs")
	}
	// When calculating from a prior scheduled occurrence, avoid the repeated fall-back wall time.
	if next.In(loc).Format("2006-01-02 15:04") == after.In(loc).Format("2006-01-02 15:04") {
		next = schedule.Next(next)
	}
	return next.UTC(), nil
}
func scheduleArgs(x task) (string, []byte, error) {
	var in struct {
		Message, Command string
		Apply            bool
	}
	if len(x.Arguments) == 0 {
		x.Arguments = []byte("{}")
	}
	if e := json.Unmarshal(x.Arguments, &in); e != nil {
		return "", nil, e
	}
	switch x.Action {
	case "restart":
		return "power", mustJSON(map[string]string{"action": "restart"}), nil
	case "backup":
		return "backup", []byte("{}"), nil
	case "update_check":
		if in.Apply {
			return "update_apply", []byte(`{"mode":"apply"}`), nil
		}
		return "update_check", []byte(`{"mode":"check"}`), nil
	case "broadcast":
		command := "say " + in.Message
		if strings.TrimSpace(in.Message) != "" && len(in.Message) <= 512 && !strings.ContainsAny(in.Message, "\x00\r\n") {
			return "command", mustJSON(map[string]string{"command": command}), nil
		}
	case "command":
		if strings.TrimSpace(in.Command) != "" && len(in.Command) <= 2048 && !strings.ContainsAny(in.Command, "\x00\r\n") {
			return "command", mustJSON(map[string]string{"command": in.Command}), nil
		}
	}
	return "", nil, errors.New("invalid schedule task")
}

const scheduleJSON = `jsonb_build_object('id',id,'timing',CASE WHEN cron IS NULL THEN jsonb_build_object('intervalSeconds',interval_seconds)
 ELSE jsonb_build_object('cron',cron,'timezone',timezone) END,'task',jsonb_build_object('action',action,'arguments',arguments),
 'enabled',enabled,'nextRunAt',next_run_at)`

func (s *Control) schedules(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT id::text,`+scheduleJSON+` FROM clxtch.schedules WHERE server_id=$3 AND deleted_at IS NULL
 AND id::text>$1 ORDER BY id::text LIMIT $2`, "", r.PathValue("serverId"))
}
func (s *Control) setSchedule(w http.ResponseWriter, r *http.Request) {
	var in scheduleInput
	if !readJSON(w, r, &in) {
		return
	}
	server := r.PathValue("serverId")
	p := who(r)
	if _, _, e := scheduleArgs(in.Task); e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid schedule action.")
		return
	}
	if !s.permits(r.Context(), p, server, requiredAction[in.Task.Action]) {
		problem(w, r, 403, "FORBIDDEN", "Missing permission for the scheduled task.")
		return
	}
	next, e := occurrence(in.Timing, time.Now())
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	var run *time.Time
	if in.Enabled {
		run = &next
	}
	var cron *string
	var interval *int
	if in.Timing.Cron != "" {
		cron = &in.Timing.Cron
	} else {
		interval = &in.Timing.IntervalSeconds
		in.Timing.Timezone = "UTC"
	}
	if len(in.Task.Arguments) == 0 {
		in.Task.Arguments = []byte("{}")
	}
	id := r.PathValue("scheduleId")
	status := 200
	sql := `UPDATE clxtch.schedules SET action=$4,arguments=$5,cron=$6,interval_seconds=$7,timezone=$8,
 enabled=$9,next_run_at=$10,created_by=$3 WHERE id=$1 AND server_id=$2 AND deleted_at IS NULL RETURNING ` + scheduleJSON
	if id == "" {
		id = model.ID()
		status = 201
		sql = `INSERT INTO clxtch.schedules(id,server_id,created_by,action,arguments,cron,interval_seconds,timezone,enabled,next_run_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING ` + scheduleJSON
	}
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	var data json.RawMessage
	e = s.Store.DB.QueryRow(r.Context(), sql, id, server, p.ID, in.Task.Action, in.Task.Arguments, cron, interval, in.Timing.Timezone, in.Enabled, run).Scan(&data)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	s.Store.Audit(r.Context(), &p.ID, &server, "schedule.save", "succeeded")
	jsonResponse(w, status, data)
}
func (s *Control) removeSchedule(w http.ResponseWriter, r *http.Request) {
	id, server := r.PathValue("scheduleId"), r.PathValue("serverId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	tag, e := s.Store.DB.Exec(r.Context(), `UPDATE clxtch.schedules SET enabled=false,next_run_at=NULL,deleted_at=now() WHERE id=$1 AND server_id=$2 AND deleted_at IS NULL`, id, server)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag.RowsAffected() == 0 {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	p := who(r)
	s.Store.Audit(r.Context(), &p.ID, &server, "schedule.delete", "succeeded")
	w.WriteHeader(204)
}
func (s *Control) runSchedules(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	maintenance := time.NewTicker(30 * time.Second)
	defer maintenance.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for range 20 {
				if e := s.dispatch(ctx); e != nil {
					if !errors.Is(e, pgx.ErrNoRows) {
						log.Printf("schedule dispatch failed: %v", e)
					}
					break
				}
			}
		case <-maintenance.C:
			if e := s.maintain(ctx); e != nil {
				log.Printf("maintenance failed: %v", e)
			}
		}
	}
}
func (s *Control) dispatch(ctx context.Context) error {
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var id, server string
	var p principal
	var t timing
	var action task
	var prior time.Time
	var cron *string
	var interval *int
	var enabled bool
	e = tx.QueryRow(ctx, `SELECT v.id::text,v.server_id::text,u.id::text,u.platform_admin,u.disabled_at IS NULL,
 v.cron,v.interval_seconds,v.timezone,v.action,v.arguments,v.next_run_at
 FROM clxtch.schedules v JOIN clxtch.users u ON u.id=v.created_by JOIN clxtch.servers s ON s.id=v.server_id
 WHERE v.enabled AND v.next_run_at<=now() AND s.deleted_at IS NULL ORDER BY v.next_run_at,v.id LIMIT 1 FOR UPDATE OF v SKIP LOCKED`).
		Scan(&id, &server, &p.ID, &p.Admin, &enabled, &cron, &interval, &t.Timezone, &action.Action, &action.Arguments, &prior)
	if e != nil {
		return e
	}
	if cron != nil {
		t.Cron = *cron
	} else {
		t.IntervalSeconds = *interval
		t.Timezone = ""
	}
	next, e := occurrence(t, prior)
	if e != nil {
		return e
	}
	if next.Before(time.Now()) {
		next, e = occurrence(t, time.Now())
		if e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.schedules SET next_run_at=$2 WHERE id=$1`, id, next); e != nil {
		return e
	}
	kind, args, e := scheduleArgs(action)
	allowed := e == nil && enabled && s.permits(ctx, p, server, "schedule.write") && s.permits(ctx, p, server, requiredAction[action.Action])
	if !allowed {
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events (actor_id,server_id,action,outcome,details)
  VALUES($1,$2,'schedule.dispatch','denied',jsonb_build_object('scheduleId',$3::uuid))`, p.ID, server, id); e != nil {
			return e
		}
		return tx.Commit(ctx)
	}
	job := model.ID()
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.jobs (id,server_id,actor_id,kind,payload) VALUES($1,$2,$3,$4,$5)`, job, server, p.ID, kind, args); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.schedule_runs VALUES($1,$2,$3,$4)`, server, id, prior, job); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,request_id,action,outcome)
 VALUES($1,$2,$3,'schedule.dispatch','allowed')`, p.ID, server, job); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Control) maintain(ctx context.Context) error {
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var locked bool
	if e = tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(635128532029)").Scan(&locked); e != nil || !locked {
		return e
	}
	for _, query := range []string{
		`DELETE FROM clxtch.stream_tickets WHERE expires_at<now()-interval '5 minutes'`,
		`DELETE FROM clxtch.access_tokens WHERE expires_at<now()-interval '5 minutes'`,
		`DELETE FROM clxtch.auth_throttles WHERE window_ends_at<now()-interval '1 hour'`,
		`INSERT INTO clxtch.jobs (server_id,kind,payload)
   SELECT expired.server_id,'backup_delete',jsonb_build_object('backupId',expired.id) FROM (
    SELECT b.id,b.server_id,b.created_at,coalesce(p.retention_days,30) AS days,coalesce(p.keep_last,7) AS keep,
     row_number() over(PARTITION BY b.server_id ORDER BY b.created_at DESC,b.id DESC) AS rank
    FROM clxtch.snapshots b LEFT JOIN clxtch.backup_policies p ON p.server_id=b.server_id
    JOIN clxtch.servers s ON s.id=b.server_id WHERE b.state='ready' AND b.kind IN ('manual','scheduled') AND s.deleted_at IS NULL
   ) expired WHERE expired.rank>expired.keep AND expired.created_at<now()-expired.days*interval '1 day'
   AND NOT EXISTS(SELECT 1 FROM clxtch.jobs j WHERE j.server_id=expired.server_id AND j.kind='backup_delete'
    AND j.state IN('queued','running') AND j.payload->>'backupId'=expired.id::text) LIMIT 30`,
	} {
		if _, e = tx.Exec(ctx, query); e != nil {
			return fmt.Errorf("maintenance operation: %w", e)
		}
	}
	return tx.Commit(ctx)
}
