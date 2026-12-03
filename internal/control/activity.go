// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

const activityBatchSize = 80
const maxActivityBatches = 5

type activityCursor struct {
	CreatedAt time.Time
	ID        string
}

type activityItem struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	State      string     `json:"state"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	CanCancel  bool       `json:"canCancel"`
}

func (c activityCursor) encode() string {
	return c.CreatedAt.UTC().Format(time.RFC3339Nano) + "/" + c.ID
}

func (s *Control) listJobs(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("serverId")
	if _, err := s.Store.Server(r.Context(), server); err != nil {
		s.fail(w, r, err)
		return
	}

	token, limit, err := s.page(w, r)
	if err != nil {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid activity cursor or limit.")
		return
	}
	var cursor activityCursor
	if token != "" {
		stamp, id, ok := strings.Cut(token, "/")
		cursor.CreatedAt, err = time.Parse(time.RFC3339Nano, stamp)
		if !ok || err != nil || !uuid.MatchString(id) {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid activity cursor.")
			return
		}
		cursor.ID = id
	}

	caller := who(r)
	items := make([]activityItem, 0, limit)
	var nextCursor *string
	for range maxActivityBatches {
		jobs, err := s.activityBatch(r.Context(), server, cursor)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, job := range jobs {
			if s.jobAllowed(r.Context(), caller, job) {
				if len(items) == limit {
					next := s.cursor(r, cursor.encode())
					jsonResponse(w, 200, map[string]any{"items": items, "nextCursor": next})
					return
				}
				items = append(items, activityItem{ID: job.ID, Kind: job.Kind, State: job.State, CreatedAt: job.Created, FinishedAt: job.Finished,
					CanCancel: mayCancelJob(caller, job) && job.State == "queued"})
			}
			cursor = activityCursor{CreatedAt: job.Created, ID: job.ID}
		}
		if len(jobs) < activityBatchSize {
			jsonResponse(w, 200, map[string]any{"items": items, "nextCursor": nextCursor})
			return
		}
	}
	next := s.cursor(r, cursor.encode())
	jsonResponse(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func mayCancelJob(caller principal, job model.Job) bool {
	if job.Kind == "provision" || job.Kind == "clone" {
		return false
	}
	return caller.Admin || caller.Session != "" && job.ActorID != nil && *job.ActorID == caller.ID
}

func (s *Control) activityBatch(ctx context.Context, server string, after activityCursor) ([]model.Job, error) {
	var before *time.Time
	var lastID *string
	if after.ID != "" {
		before, lastID = &after.CreatedAt, &after.ID
	}
	rows, err := s.Store.DB.Query(ctx, `
  SELECT id::text, server_id::text, actor_id::text, kind, state::text, created_at, finished_at
  FROM clxtch.jobs
  WHERE server_id=$1 AND ($2::timestamptz IS NULL OR (created_at,id)<($2,$3::uuid))
  ORDER BY created_at DESC, id DESC LIMIT $4`, server, before, lastID, activityBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	jobs := make([]model.Job, 0, activityBatchSize)
	for rows.Next() {
		var job model.Job
		if err := rows.Scan(&job.ID, &job.ServerID, &job.ActorID, &job.Kind, &job.State, &job.Created, &job.Finished); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Control) cancelJob(w http.ResponseWriter, r *http.Request) {
	server, id := r.PathValue("serverId"), r.PathValue("jobId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	job, err := s.Store.Job(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	caller := who(r)
	if job.ServerID == nil || *job.ServerID != server ||
		(!caller.Admin && (caller.Session == "" || job.ActorID == nil || *job.ActorID != caller.ID)) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	// A provisioning or clone job has already reserved a server and its port.
	// Those allocations are released via the instance deletion path.
	if !mayCancelJob(caller, job) {
		problem(w, r, 409, "CONFLICT", "This operation cannot be cancelled from Activity.")
		return
	}
	ctx := r.Context()
	tx, err := s.Store.DB.Begin(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// Updating only queued rows makes this race safely with a worker claiming the job.
	tag, err := tx.Exec(ctx, `UPDATE clxtch.jobs SET state='cancelled',finished_at=now()
  WHERE id=$1 AND server_id=$2 AND state='queued'`, id, server)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		problem(w, r, 409, "CONFLICT", "Only queued operations can be cancelled.")
		return
	}
	_, err = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,request_id,action,outcome)
  VALUES($1,$2,$3,'job.cancel','succeeded')`, caller.ID, server, id)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
