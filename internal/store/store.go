// Copyright (c) 2026 clxtch.dev
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrConflict = errors.New("request conflicts with current state")
var ErrCapacity = errors.New("node does not have capacity for this allocation")

type Store struct {
	DB       *pgxpool.Pool
	GameHost string
}

const serverColumns = `s.id::text,s.node_id::text,s.name,s.loader::text,s.minecraft_version,s.loader_version,
 s.java_major,s.jvm_preset,s.cpu_millis,s.memory_bytes,s.heap_bytes,s.disk_bytes,
 coalesce(p.port,0),s.observed_state::text,s.desired_running,s.restart_on_crash,s.update_on_restart,
 s.sleep_after_seconds,s.spec_revision,s.content_revision,s.created_at`
const serverSource = ` FROM clxtch.servers s LEFT JOIN clxtch.port_allocations p
 ON p.server_id=s.id AND p.purpose='game' AND p.transport='tcp' `

type scanner interface{ Scan(...any) error }

func (s *Store) server(row scanner) (model.Server, error) {
	var v model.Server
	err := row.Scan(&v.ID, &v.NodeID, &v.Name, &v.Loader, &v.Version, &v.LoaderVersion, &v.Java, &v.Preset,
		&v.CPU, &v.Memory, &v.Heap, &v.Disk, &v.Port, &v.State, &v.Running, &v.RestartOnCrash, &v.UpdateOnRestart,
		&v.SleepAfter, &v.Revision, &v.ContentRevision, &v.Created)
	if v.Port > 0 && s.GameHost != "" {
		address := net.JoinHostPort(s.GameHost, strconv.Itoa(v.Port))
		v.Address = &address
	}
	return v, err
}

func (s *Store) Server(ctx context.Context, id string) (model.Server, error) {
	return s.server(s.DB.QueryRow(ctx, "SELECT "+serverColumns+serverSource+"WHERE s.id=$1 AND s.deleted_at IS NULL", id))
}

func (s *Store) Servers(ctx context.Context, user string, admin bool, after string, limit int) ([]model.Server, error) {
	rows, err := s.DB.Query(ctx, "SELECT "+serverColumns+serverSource+`WHERE s.deleted_at IS NULL AND s.id::text>$3
 AND ($2 OR EXISTS (SELECT 1 FROM clxtch.server_memberships m WHERE m.server_id=s.id AND m.user_id=$1
 AND (m.role<>'custom' OR EXISTS (SELECT 1 FROM clxtch.member_permissions p
 WHERE p.server_id=s.id AND p.user_id=$1 AND p.permission='server.read'))))
 ORDER BY s.id::text LIMIT $4`, user, admin, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.Server, 0)
	for rows.Next() {
		v, e := s.server(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const jobColumns = `id::text,server_id::text,actor_id::text,kind,state::text,created_at,finished_at,payload,
 CASE WHEN state='succeeded' THEN result END,CASE WHEN state='failed' THEN result END,coalesce(fencing_epoch,0)`

func readJob(row scanner) (model.Job, error) {
	var v model.Job
	err := row.Scan(&v.ID, &v.ServerID, &v.ActorID, &v.Kind, &v.State, &v.Created, &v.Finished, &v.Arguments, &v.Result, &v.Failure, &v.Epoch)
	return v, err
}
func (s *Store) Job(ctx context.Context, id string) (model.Job, error) {
	return readJob(s.DB.QueryRow(ctx, "SELECT "+jobColumns+" FROM clxtch.jobs WHERE id=$1", id))
}

func lookupKey(ctx context.Context, tx pgx.Tx, actor, scope, key string, digest []byte) (model.Job, bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, actor+"|"+scope+"|"+key); err != nil {
		return model.Job{}, false, err
	}
	_, err := tx.Exec(ctx, `DELETE FROM clxtch.idempotency_keys WHERE actor_id=$1 AND scope=$2 AND key=$3 AND expires_at<=now()`, actor, scope, key)
	if err != nil {
		return model.Job{}, false, err
	}
	var stored []byte
	var jobID string
	err = tx.QueryRow(ctx, `SELECT request_digest,job_id::text FROM clxtch.idempotency_keys
 WHERE actor_id=$1 AND scope=$2 AND key=$3`, actor, scope, key).Scan(&stored, &jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Job{}, false, nil
	}
	if err != nil {
		return model.Job{}, false, err
	}
	if !bytes.Equal(stored, digest) {
		return model.Job{}, false, ErrConflict
	}
	job, err := readJob(tx.QueryRow(ctx, "SELECT "+jobColumns+" FROM clxtch.jobs WHERE id=$1", jobID))
	return job, true, err
}

func enqueue(ctx context.Context, tx pgx.Tx, actor, server, kind string, args []byte) (model.Job, error) {
	return readJob(tx.QueryRow(ctx, `INSERT INTO clxtch.jobs (server_id,actor_id,kind,payload)
 VALUES ($1,$2,$3,$4) RETURNING `+jobColumns, server, actor, kind, args))
}

func recordKey(ctx context.Context, tx pgx.Tx, actor, server, scope, key, job, kind string, digest []byte) error {
	_, err := tx.Exec(ctx, `INSERT INTO clxtch.idempotency_keys (actor_id,scope,key,request_digest,job_id,expires_at)
 VALUES ($1,$2,$3,$4,$5,now()+interval '24 hours')`, actor, scope, key, digest, job)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO clxtch.audit_events (actor_id,server_id,request_id,action,outcome)
 VALUES ($1,$2,$3,$4,'allowed')`, actor, server, job, kind)
	return err
}

func (s *Store) Enqueue(ctx context.Context, actor, server, kind, key, condition string, args []byte) (model.Job, error) {
	var empty model.Job
	scope := server + "/" + kind
	digest := sha256.Sum256(append([]byte(condition+"\x00"), args...))
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	if old, found, e := lookupKey(ctx, tx, actor, scope, key, digest[:]); found || e != nil {
		if e != nil {
			return empty, e
		}
		return old, tx.Commit(ctx)
	}
	if condition != "" {
		if _, err = tx.Exec(ctx, "SELECT id FROM clxtch.servers WHERE id=$1 FOR UPDATE", server); err != nil {
			return empty, err
		}
		current, e := s.server(tx.QueryRow(ctx, "SELECT "+serverColumns+serverSource+"WHERE s.id=$1 AND s.deleted_at IS NULL", server))
		if e != nil {
			return empty, e
		}
		if ETag(current) != condition {
			return empty, ErrConflict
		}
	}
	if kind == "power" {
		var command struct{ Action string }
		if json.Unmarshal(args, &command) == nil && command.Action == "restart" {
			if _, err = tx.Exec(ctx, `INSERT INTO clxtch.jobs(server_id,actor_id,kind,payload,available_at)
				SELECT id,$2,'update_apply','{"mode":"apply","trigger":"restart"}',now()-interval '1 microsecond'
				FROM clxtch.servers WHERE id=$1 AND update_on_restart AND deleted_at IS NULL`, server, actor); err != nil {
				return empty, err
			}
		}
	}
	job, err := enqueue(ctx, tx, actor, server, kind, args)
	if err != nil {
		return empty, err
	}
	if err = recordKey(ctx, tx, actor, server, scope, key, job.ID, kind, digest[:]); err != nil {
		return empty, err
	}
	return job, tx.Commit(ctx)
}

func ETag(v model.Server) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("\"%x\"", sha256.Sum256(data))
}

type CreateOptions struct {
	CloneSource         string
	StartAfterProvision bool
	Starter             bool
}

var ErrStarterAlreadyHandled = errors.New("the starter instance was already configured or the database has servers")

func (s *Store) Create(ctx context.Context, actor, key string, v model.Server, args []byte, options CreateOptions) (model.Job, error) {
	var empty model.Job
	scope := "servers/create"
	kind := "provision"
	if options.CloneSource != "" {
		scope = options.CloneSource + "/clone"
		kind = "clone"
	}
	digest := sha256.Sum256(args)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(ctx)
	// Serialize first-server checks with regular creation so a concurrent request
	// cannot add a second instance during first-run setup.
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(635128532030)"); err != nil {
		return empty, err
	}
	if old, found, e := lookupKey(ctx, tx, actor, scope, key, digest[:]); found || e != nil {
		if e != nil {
			return empty, e
		}
		return old, tx.Commit(ctx)
	}
	if options.Starter {
		var handled bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clxtch.servers WHERE deleted_at IS NULL)
			OR EXISTS (SELECT 1 FROM clxtch.jobs WHERE kind='provision' AND payload @> '{"starter":true}')`).Scan(&handled)
		if err != nil {
			return empty, err
		}
		if handled {
			return empty, ErrStarterAlreadyHandled
		}
	}
	var cpu, memory, disk int64
	err = tx.QueryRow(ctx, `SELECT capacity_cpu_millis,capacity_memory_bytes,capacity_disk_bytes FROM clxtch.nodes
 WHERE id=$1 AND NOT draining AND revoked_at IS NULL AND last_seen_at>now()-interval '45 seconds'
 AND capacity_cpu_millis IS NOT NULL FOR UPDATE`, v.NodeID).Scan(&cpu, &memory, &disk)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, ErrCapacity
	}
	if err != nil {
		return empty, err
	}
	var usedCPU, usedMemory, usedDisk int64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(cpu_millis),0),coalesce(sum(memory_bytes),0)::bigint,coalesce(sum(disk_bytes),0)::bigint
 FROM clxtch.servers WHERE node_id=$1 AND deleted_at IS NULL`, v.NodeID).Scan(&usedCPU, &usedMemory, &usedDisk)
	if err != nil {
		return empty, err
	}
	if int64(v.CPU) > cpu-usedCPU || v.Memory > memory-usedMemory || v.Disk > disk-usedDisk {
		return empty, ErrCapacity
	}
	var port int
	err = tx.QueryRow(ctx, `SELECT n FROM generate_series(25565,25664) n WHERE NOT EXISTS
 (SELECT 1 FROM clxtch.port_allocations WHERE node_id=$1 AND port=n AND transport='tcp') ORDER BY n LIMIT 1`, v.NodeID).Scan(&port)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, ErrCapacity
	}
	if err != nil {
		return empty, err
	}
	id := model.ID()
	_, err = tx.Exec(ctx, `INSERT INTO clxtch.servers (id,node_id,created_by,name,loader,minecraft_version,loader_version,
 java_major,jvm_preset,cpu_millis,memory_bytes,heap_bytes,disk_bytes,eula_accepted_at,eula_accepted_by,
 restart_on_crash,update_on_restart,sleep_after_seconds)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now(),$3,$14,$15,$16)`, id, v.NodeID, actor, v.Name,
		v.Loader, v.Version, v.LoaderVersion, v.Java, v.Preset, v.CPU, v.Memory, v.Heap, v.Disk, v.RestartOnCrash, v.UpdateOnRestart, v.SleepAfter)
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO clxtch.port_allocations (node_id,port,transport,server_id,purpose)
 VALUES ($1,$2,'tcp',$3,'game')`, v.NodeID, port, id)
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO clxtch.server_memberships VALUES ($1,$2,'owner')`, id, actor)
	if err != nil {
		return empty, err
	}
	opArgs, _ := json.Marshal(map[string]any{"sourceServerId": options.CloneSource, "startAfterProvision": options.StartAfterProvision, "starter": options.Starter})
	job, err := enqueue(ctx, tx, actor, id, kind, opArgs)
	if err != nil {
		return empty, err
	}
	if err = recordKey(ctx, tx, actor, id, scope, key, job.ID, kind, digest[:]); err != nil {
		return empty, err
	}
	return job, tx.Commit(ctx)
}

func (s *Store) Claim(ctx context.Context, worker string) (model.Job, error) {
	var empty model.Job
	tx, e := s.DB.Begin(ctx)
	if e != nil {
		return empty, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(635128532027)"); e != nil {
		return empty, e
	}
	query := `SELECT ` + jobColumns + ` FROM clxtch.jobs j
 WHERE server_id IS NOT NULL AND (
  (state='running' AND lease_until<now()) OR
  (state='queued' AND available_at<=now() AND NOT EXISTS
   (SELECT 1 FROM clxtch.jobs active WHERE active.server_id=j.server_id AND active.state='running'))
  ) AND NOT EXISTS (SELECT 1 FROM clxtch.servers s WHERE s.id=j.server_id AND s.deleted_at IS NOT NULL)
 ORDER BY CASE WHEN state='running' THEN 0 ELSE 1 END,available_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`
	job, e := readJob(tx.QueryRow(ctx, query))
	if e != nil {
		return empty, e
	}
	if job.Epoch == 0 {
		e = tx.QueryRow(ctx, `UPDATE clxtch.servers SET control_epoch=control_epoch+1 WHERE id=$1 RETURNING control_epoch`, job.ServerID).Scan(&job.Epoch)
		if e != nil {
			return empty, e
		}
	}
	_, e = tx.Exec(ctx, `UPDATE clxtch.jobs SET state='running',lease_owner=$2,
 lease_until=now()+interval '75 seconds',fencing_epoch=$3,attempts=attempts+1 WHERE id=$1`, job.ID, worker, job.Epoch)
	if e != nil {
		return empty, e
	}
	return job, tx.Commit(ctx)
}

func (s *Store) Renew(ctx context.Context, job, worker string) bool {
	tag, err := s.DB.Exec(ctx, `UPDATE clxtch.jobs SET lease_until=now()+interval '75 seconds' WHERE id=$1 AND lease_owner=$2 AND state='running'`, job, worker)
	return err == nil && tag.RowsAffected() == 1
}

func (s *Store) Finish(ctx context.Context, job model.Job, worker string, result model.Result, failure string) error {
	tx, e := s.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	status := "succeeded"
	var payload []byte
	if result.Data != nil {
		public := make(map[string]any, len(result.Data))
		for key, value := range result.Data {
			if key == "pack" {
				public["packChanged"] = true
				continue
			}
			public[key] = value
		}
		payload, _ = json.Marshal(public)
	}
	if failure != "" {
		status = "failed"
		payload, _ = json.Marshal(map[string]any{"type": "about:blank", "title": "Operation failed", "status": 503,
			"code": "OPERATION_FAILED", "detail": failure, "requestId": job.ID})
	}
	tag, e := tx.Exec(ctx, `UPDATE clxtch.jobs SET state=$3,result=$4,lease_owner=NULL,lease_until=NULL,finished_at=now()
 WHERE id=$1 AND lease_owner=$2 AND state='running'`, job.ID, worker, status, payload)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	if e = s.effect(ctx, tx, job, result, failure); e != nil {
		return e
	}
	if job.Kind == "provision" && failure == "" && result.State == "stopped" && job.ServerID != nil && job.ActorID != nil {
		var request struct{ StartAfterProvision bool }
		if json.Unmarshal(job.Arguments, &request) == nil && request.StartAfterProvision {
			if _, e = enqueue(ctx, tx, *job.ActorID, *job.ServerID, "power", []byte(`{"action":"start"}`)); e != nil {
				return e
			}
		}
	}
	notification := ""
	if job.Kind == "backup" && failure != "" {
		notification = "backup.failed"
	}
	if job.Kind == "update_apply" || job.Kind == "content_install" {
		if result.Data["rolledBack"] == true {
			notification = "update.rolled_back"
		} else if result.Data["restoreFailed"] == true {
			notification = "update.restore_failed"
		} else if failure == "" && result.Data["files"] != nil {
			notification = "update.committed"
		}
	}
	if notification != "" {
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.outbox (server_id,event_type,payload) VALUES($1,$2,jsonb_build_object('jobId',$3::uuid))`,
			job.ServerID, notification, job.ID); e != nil {
			return e
		}
	}
	if result.State != "" {
		_, e = tx.Exec(ctx, `UPDATE clxtch.servers SET observed_state=$2::clxtch.server_state,
  desired_running=CASE WHEN $3='succeeded' AND $2::clxtch.server_state='running' THEN true
    WHEN $3='succeeded' AND $2::clxtch.server_state IN ('stopped','deleting') THEN false ELSE desired_running END
  WHERE id=$1 AND control_epoch=$4`, job.ServerID, result.State, status, job.Epoch)
		if e != nil {
			return e
		}
	}
	if job.Kind == "delete" && failure == "" {
		_, e = tx.Exec(ctx, `UPDATE clxtch.servers SET deleted_at=now() WHERE id=$1`, job.ServerID)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `DELETE FROM clxtch.port_allocations WHERE server_id=$1`, job.ServerID)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `UPDATE clxtch.jobs SET state='cancelled',finished_at=now() WHERE server_id=$1 AND state='queued'`, job.ServerID)
		if e != nil {
			return e
		}
	}
	_, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events (server_id,actor_id,request_id,action,outcome)
 VALUES ($1,$2,$3,$4,$5)`, job.ServerID, job.ActorID, job.ID, job.Kind, status)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func (s *Store) NodeHeartbeat(ctx context.Context, id, name string, fingerprint []byte, l model.Limits) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO clxtch.nodes (id,name,identity_fingerprint,capacity_cpu_millis,capacity_memory_bytes,
 capacity_disk_bytes,last_seen_at) VALUES ($1,$2,$3,$4,$5,$6,now())
 ON CONFLICT (id) DO UPDATE SET last_seen_at=now(),capacity_cpu_millis=$4,capacity_memory_bytes=$5,capacity_disk_bytes=$6
 WHERE clxtch.nodes.identity_fingerprint=$3 AND clxtch.nodes.revoked_at IS NULL`, id, name, fingerprint, l.CPU, l.Memory, l.Disk)
	return err
}

func (s *Store) Audit(ctx context.Context, user *string, server *string, action, outcome string) {
	if _, err := s.DB.Exec(ctx, `INSERT INTO clxtch.audit_events (actor_id,server_id,action,outcome) VALUES ($1,$2,$3,$4)`, user, server, action, outcome); err != nil {
		fmt.Printf("audit insert failed for action %q\n", strings.TrimSpace(action))
	}
}

func (s *Store) ScheduleRetry(ctx context.Context, job, worker string, delay time.Duration) error {
	_, err := s.DB.Exec(ctx, `UPDATE clxtch.jobs SET lease_until=now()+$3*interval '1 second' WHERE id=$1 AND lease_owner=$2`, job, worker, delay.Seconds())
	return err
}
