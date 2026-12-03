// Copyright (c) 2026 clxtch.dev
package store

import (
	"context"
	"encoding/json"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

type packEvidence struct {
	Source, Project, Version, Ref, Label, Policy, Format, FormatVersion, SHA512, SHA1, GameVersion, Loader, LoaderVersion string
	Bytes                                                                                                                 int64
	Manifest                                                                                                              json.RawMessage
	Entries                                                                                                               []struct {
		Path, Type, SHA512, SHA1 string
		Bytes                    int64
	}
}

func recordPack(ctx context.Context, tx pgx.Tx, job model.Job, data any) error {
	var p packEvidence
	if e := remap(data, &p); e != nil {
		return e
	}
	if e := artifact(ctx, tx, p.SHA512, p.SHA1, p.Bytes); e != nil {
		return e
	}
	var release string
	sql := `INSERT INTO clxtch.artifact_releases(source,project_ref,version_ref,file_ref,version_label,release_channel,kind,digest,server_side)
 VALUES($1,$2,$3,$4,$5,'unknown','modpack',decode($6,'hex'),'required')
 ON CONFLICT(source,project_ref,version_ref,file_ref) DO UPDATE SET version_label=excluded.version_label
 WHERE clxtch.artifact_releases.digest=excluded.digest RETURNING id::text`
	if e := tx.QueryRow(ctx, sql, p.Source, p.Project, p.Version, p.Ref, p.Label, p.SHA512).Scan(&release); e != nil {
		return e
	}
	var manifest string
	if e := tx.QueryRow(ctx, `INSERT INTO clxtch.pack_manifests(release_id,format,format_version,raw_manifest,minecraft_version,loader,loader_version)
 VALUES($1,$2,$3,$4,$5,$6,nullif($7,'')) ON CONFLICT(release_id) DO UPDATE SET release_id=excluded.release_id RETURNING id::text`,
		release, p.Format, p.FormatVersion, p.Manifest, p.GameVersion, p.Loader, p.LoaderVersion).Scan(&manifest); e != nil {
		return e
	}
	for _, entry := range p.Entries {
		if e := artifact(ctx, tx, entry.SHA512, entry.SHA1, entry.Bytes); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `INSERT INTO clxtch.pack_manifest_files(manifest_id,path,entry_type,server_side,digest)
  VALUES($1,$2,$3,'required',decode($4,'hex')) ON CONFLICT(manifest_id,path) DO NOTHING`, manifest, entry.Path, entry.Type, entry.SHA512); e != nil {
			return e
		}
	}
	_, e := tx.Exec(ctx, `INSERT INTO clxtch.server_packs(server_id,manifest_id,policy) VALUES($1,$2,$3)
 ON CONFLICT(server_id) DO UPDATE SET manifest_id=excluded.manifest_id,policy=excluded.policy,updated_at=now()`, job.ServerID, manifest, p.Policy)
	return e
}
func artifact(ctx context.Context, tx pgx.Tx, digest, sha1 string, size int64) error {
	_, e := tx.Exec(ctx, `INSERT INTO clxtch.artifacts(digest,legacy_digest,bytes,storage_key)
 VALUES(decode($1,'hex'),decode($2,'hex'),$3,$4) ON CONFLICT(digest) DO NOTHING`, digest, sha1, size, "node-artifact/"+digest)
	return e
}
