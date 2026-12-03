// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"errors"
	"net/http"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

type activePack struct {
	ID, Source, Project, Version, Ref, Label, Policy, Game, Loader string
	LoaderVersion                                                  *string
}

func (s *Control) livePack(ctx context.Context, id string) (activePack, error) {
	var p activePack
	e := s.Store.DB.QueryRow(ctx, `SELECT m.id::text,r.source::text,r.project_ref,r.version_ref,r.file_ref,r.version_label,p.policy::text,
 m.minecraft_version,m.loader::text,m.loader_version FROM clxtch.server_packs p JOIN clxtch.pack_manifests m ON m.id=p.manifest_id
 JOIN clxtch.artifact_releases r ON r.id=m.release_id WHERE p.server_id=$1`, id).
		Scan(&p.ID, &p.Source, &p.Project, &p.Version, &p.Ref, &p.Label, &p.Policy, &p.Game, &p.Loader, &p.LoaderVersion)
	return p, e
}
func (s *Control) packPaths(ctx context.Context, id string) (map[string]string, error) {
	rows, e := s.Store.DB.Query(ctx, `SELECT path::text,encode(digest,'hex') FROM clxtch.pack_manifest_files WHERE manifest_id=$1`, id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	files := map[string]string{}
	for rows.Next() {
		var p, d string
		if e = rows.Scan(&p, &d); e != nil {
			return nil, e
		}
		files[p] = d
	}
	return files, rows.Err()
}
func (s *Control) getPack(w http.ResponseWriter, r *http.Request) {
	p, e := s.livePack(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 200, map[string]any{"manifestId": p.ID, "source": p.Source, "versionLabel": p.Label, "minecraftVersion": p.Game, "loader": p.Loader, "loaderVersion": p.LoaderVersion, "policy": p.Policy})
}
func (s *Control) setPackPolicy(w http.ResponseWriter, r *http.Request) {
	var req struct{ Policy string }
	if !readJSON(w, r, &req) {
		return
	}
	if !validPolicy(req.Policy) {
		problem(w, r, 422, "VALIDATION_FAILED", "Unknown update policy.")
		return
	}
	ctx := r.Context()
	id := r.PathValue("serverId")
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT id FROM clxtch.servers WHERE id=$1 FOR UPDATE`, id); e != nil {
		s.fail(w, r, e)
		return
	}
	var busy bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.jobs WHERE server_id=$1 AND state='running')`, id).Scan(&busy); e != nil {
		s.fail(w, r, e)
		return
	}
	if busy {
		problem(w, r, 409, "CONFLICT", "Wait for the running operation.")
		return
	}
	tag, e := tx.Exec(ctx, `UPDATE clxtch.server_packs SET policy=$2,updated_at=now() WHERE server_id=$1`, id, req.Policy)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if tag.RowsAffected() != 1 {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.servers SET content_revision=content_revision+1 WHERE id=$1`, id); e != nil {
		s.fail(w, r, e)
		return
	}
	caller := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'pack.policy','succeeded')`, caller.ID, id); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	s.getPack(w, r)
}
func (s *Control) installPack(ctx context.Context, v model.Server, plan *catalog.PackPlan) ([]byte, error) {
	old, e := s.livePack(ctx, v.ID)
	if e == nil {
		if old.Policy == "pinned" {
			return nil, errors.New("the active pack is pinned")
		}
		if old.Source == plan.Source && old.Project == plan.Project && old.Version == plan.Version && old.Ref == plan.Ref {
			return nil, nil
		}
		plan.Previous, e = s.packPaths(ctx, old.ID)
		if e != nil {
			return nil, e
		}
	} else if !errors.Is(e, pgx.ErrNoRows) {
		return nil, e
	}
	return mustJSON(map[string]any{"pack": plan}), nil
}
func (s *Control) nextPack(ctx context.Context, v model.Server) (*catalog.PackPlan, error) {
	current, e := s.livePack(ctx, v.ID)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if current.Policy == "pinned" || current.Policy == "notify_only" {
		return nil, nil
	}
	key := s.provider(ctx, current.Source)
	choices, e := catalog.Releases(ctx, s.Catalog, current.Source, current.Project, v, key)
	if e != nil {
		return nil, e
	}
	for _, candidate := range choices {
		if candidate.Kind != "modpack" || candidate.Channel != "stable" || !candidate.Available || candidate.Version == current.Version || !newer(current.Label, candidate.Label, current.Policy == "patch_minor") {
			continue
		}
		p, e := catalog.ResolvePack(ctx, s.Catalog, v, current.Source, current.Project, candidate.Version, candidate.Ref, current.Policy, key)
		if e != nil || p == nil {
			return p, e
		}
		p.Previous, e = s.packPaths(ctx, current.ID)
		return p, e
	}
	return nil, nil
}
