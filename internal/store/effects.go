// Copyright (c) 2026 clxtch.dev
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

type snapshotInfo struct {
	ID, SHA512, StorageKey string
	Bytes                  int64
}
type installedFile struct {
	Remove                                                                               bool
	Ownership                                                                            string
	Path, Source, Project, Version, Ref, Label, Kind, Policy, SHA1, SHA512, PreviousPath string
	Bytes                                                                                int64
}

func remap(from any, target any) error {
	data, e := json.Marshal(from)
	if e != nil {
		return e
	}
	return json.Unmarshal(data, target)
}

func saveSnapshot(ctx context.Context, tx pgx.Tx, snapshot snapshotInfo, job model.Job, kind string) error {
	if snapshot.ID == "" || snapshot.StorageKey == "" || len(snapshot.SHA512) != 128 || snapshot.Bytes <= 0 {
		return errors.New("invalid snapshot evidence")
	}
	_, e := tx.Exec(ctx, `INSERT INTO clxtch.snapshots (id,server_id,job_id,kind,state,content_revision,storage_key,digest,bytes,inventory,retain_until)
 SELECT $1,s.id,$2,$3,'ready',s.content_revision,$4,decode($5,'hex'),$6,jsonb_build_object(
 'tracked',coalesce((SELECT jsonb_agg(to_jsonb(f)) FROM clxtch.tracked_files f WHERE f.server_id=s.id),'[]'::jsonb),
 'pack',(SELECT to_jsonb(p) FROM clxtch.server_packs p WHERE p.server_id=s.id)
 ),now()+coalesce((SELECT retention_days FROM clxtch.backup_policies WHERE server_id=s.id),30)*interval '1 day'
 FROM clxtch.servers s WHERE s.id=$7 ON CONFLICT(id) DO NOTHING`, snapshot.ID, job.ID, kind, snapshot.StorageKey, snapshot.SHA512, snapshot.Bytes, job.ServerID)
	return e
}

func (s *Store) effect(ctx context.Context, tx pgx.Tx, job model.Job, result model.Result, failure string) error {
	var e error
	switch job.Kind {
	case "backup":
		if result.Data["sha512"] == nil {
			return nil
		}
		var snapshot snapshotInfo
		if e = remap(result.Data, &snapshot); e != nil {
			return e
		}
		kind := "manual"
		var scheduled bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.schedule_runs WHERE job_id=$1)`, job.ID).Scan(&scheduled); e != nil {
			return e
		}
		if scheduled {
			kind = "scheduled"
		}
		return saveSnapshot(ctx, tx, snapshot, job, kind)
	case "backup_delete":
		if failure != "" {
			return nil
		}
		var args struct{ BackupID string }
		json.Unmarshal(job.Arguments, &args)
		_, e = tx.Exec(ctx, `UPDATE clxtch.snapshots SET state='deleted' WHERE id=$1 AND server_id=$2`, args.BackupID, job.ServerID)
		return e
	case "restore":
		if result.Data["snapshot"] != nil {
			var snapshot snapshotInfo
			if e = remap(result.Data["snapshot"], &snapshot); e != nil {
				return e
			}
			if e = saveSnapshot(ctx, tx, snapshot, job, "pre_restore"); e != nil {
				return e
			}
		}
		if failure != "" {
			return nil
		}
		var args struct{ BackupID string }
		json.Unmarshal(job.Arguments, &args)
		if _, e = tx.Exec(ctx, `DELETE FROM clxtch.tracked_files WHERE server_id=$1`, job.ServerID); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `DELETE FROM clxtch.server_packs WHERE server_id=$1`, job.ServerID); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.tracked_files SELECT f.* FROM clxtch.snapshots b
   CROSS JOIN LATERAL jsonb_populate_recordset(NULL::clxtch.tracked_files,b.inventory->'tracked') f WHERE b.id=$1 AND b.server_id=$2`,
			args.BackupID, job.ServerID); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.server_packs SELECT p.* FROM clxtch.snapshots b
   CROSS JOIN LATERAL jsonb_populate_record(NULL::clxtch.server_packs,b.inventory->'pack') p
   WHERE b.id=$1 AND b.server_id=$2 AND jsonb_typeof(b.inventory->'pack')='object'`, args.BackupID, job.ServerID); e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `UPDATE clxtch.servers SET content_revision=content_revision+1 WHERE id=$1`, job.ServerID)
		return e
	case "provision", "content_install", "content_remove", "reconcile", "update_apply", "update_check":
		return s.finishContent(ctx, tx, job, result, failure)
	}
	return nil
}
func (s *Store) finishContent(ctx context.Context, tx pgx.Tx, job model.Job, result model.Result, failure string) error {
	var e error
	var snapshotID *string
	if result.Data["snapshot"] != nil {
		var snapshot snapshotInfo
		if e = remap(result.Data["snapshot"], &snapshot); e != nil {
			return e
		}
		if e = saveSnapshot(ctx, tx, snapshot, job, "pre_update"); e != nil {
			return e
		}
		snapshotID = &snapshot.ID
	}
	var files []installedFile
	if result.Data["files"] != nil {
		if e = remap(result.Data["files"], &files); e != nil {
			return e
		}
	}
	if failure == "" && (len(files) > 0 || result.Data["pack"] != nil) {
		for _, f := range files {
			if e = recordFile(ctx, tx, job, f); e != nil {
				return e
			}
		}
		if result.Data["pack"] != nil {
			if e = recordPack(ctx, tx, job, result.Data["pack"]); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, `UPDATE clxtch.servers SET content_revision=content_revision+1 WHERE id=$1`, job.ServerID); e != nil {
			return e
		}
	}
	if job.Kind != "update_apply" && job.Kind != "update_check" {
		return nil
	}
	stage := "no_changes"
	var failureCode *string
	if len(files) > 0 || result.Data["pack"] != nil {
		stage = "committed"
	}
	if failure != "" {
		stage = "failed"
		if result.Data["rolledBack"] == true {
			stage = "rolled_back"
		}
		if result.Data["restoreFailed"] == true {
			stage = "restore_failed"
		}
		value := "UPDATE_FAILED"
		failureCode = &value
	}
	_, e = tx.Exec(ctx, `UPDATE clxtch.update_runs SET stage=$2,snapshot_id=$3,failure_code=$4,updated_at=now() WHERE job_id=$1`, job.ID, stage, snapshotID, failureCode)
	return e
}
func recordFile(ctx context.Context, tx pgx.Tx, job model.Job, f installedFile) error {
	if f.Remove {
		_, e := tx.Exec(ctx, `DELETE FROM clxtch.tracked_files WHERE server_id=$1 AND path=$2 AND ownership<>'pack'`, job.ServerID, f.Path)
		return e
	}
	if e := artifact(ctx, tx, f.SHA512, f.SHA1, f.Bytes); e != nil {
		return e
	}
	if f.Ownership == "user" && f.Source == "" {
		_, e := tx.Exec(ctx, `INSERT INTO clxtch.tracked_files(server_id,path,kind,digest,ownership,policy)
			VALUES($1,$2,$3,decode($4,'hex'),'user','notify_only') ON CONFLICT(server_id,path) DO NOTHING`, job.ServerID, f.Path, f.Kind, f.SHA512)
		return e
	}
	var release string
	if e := tx.QueryRow(ctx, `INSERT INTO clxtch.artifact_releases(source,project_ref,version_ref,file_ref,version_label,release_channel,kind,digest,server_side)
 VALUES($1,$2,$3,$4,$5,'unknown',$6,decode($7,'hex'),'unknown')
 ON CONFLICT(source,project_ref,version_ref,file_ref) DO UPDATE SET version_label=excluded.version_label
 WHERE clxtch.artifact_releases.digest=excluded.digest RETURNING id::text`,
		f.Source, f.Project, f.Version, f.Ref, f.Label, f.Kind, f.SHA512).Scan(&release); e != nil {
		return fmt.Errorf("release identity collision: %w", e)
	}
	if f.PreviousPath != "" {
		if _, e := tx.Exec(ctx, `UPDATE clxtch.tracked_files SET path=$3,digest=decode($4,'hex'),release_id=$5,policy=$6
  WHERE server_id=$1 AND path=$2`, job.ServerID, f.PreviousPath, f.Path, f.SHA512, release, f.Policy); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `UPDATE clxtch.update_items SET decision='replace',new_digest=decode($3,'hex') WHERE job_id=$1 AND path=$2`,
			job.ID, f.PreviousPath, f.SHA512); e != nil {
			return e
		}
	} else {
		ownership := "manager"
		if f.Ownership == "user" {
			ownership = "user"
		}
		if _, e := tx.Exec(ctx, `INSERT INTO clxtch.tracked_files(server_id,path,kind,digest,release_id,ownership,policy)
  VALUES($1,$2,$3,decode($4,'hex'),$5,$7,$6) ON CONFLICT(server_id,path) DO NOTHING`, job.ServerID, f.Path, f.Kind, f.SHA512, release, f.Policy, ownership); e != nil {
			return e
		}
	}
	return nil
}
