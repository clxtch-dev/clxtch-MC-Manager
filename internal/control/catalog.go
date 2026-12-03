// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

func (s *Control) provider(ctx context.Context, name string) string {
	if name != "curseforge" {
		return ""
	}
	key, _ := s.curseKey(ctx)
	return key
}
func (s *Control) catalogSearch(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	q := r.URL.Query()
	source := q.Get("source")
	if source == "" {
		source = "modrinth"
	}
	cursor, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	offset := 0
	if cursor != "" {
		offset, e = strconv.Atoi(cursor)
	}
	if e != nil || offset < 0 || offset > 9700 || len(q.Get("q")) > 256 {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid catalog query.")
		return
	}
	limit = min(limit, 24)
	items, e := catalog.Search(r.Context(), s.Catalog, source, q.Get("q"), q.Get("kind"), v, offset, limit+1, s.provider(r.Context(), source))
	if e != nil {
		problem(w, r, 422, "CATALOG_UNAVAILABLE", e.Error())
		return
	}
	respondPage(s, w, r, items, limit, func(catalog.Project) string { return strconv.Itoa(offset + limit) })
}
func (s *Control) catalogReleases(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source, project := q.Get("source"), q.Get("projectRef")
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	after, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	found, e := catalog.Releases(r.Context(), s.Catalog, source, project, v, s.provider(r.Context(), source))
	if e != nil {
		problem(w, r, 422, "CATALOG_UNAVAILABLE", e.Error())
		return
	}
	items := make([]catalog.File, 0, limit+1)
	skip := after != ""
	for _, release := range found {
		if release.Channel != "stable" && q.Get("includePrerelease") != "true" {
			continue
		}
		if skip {
			if after == release.Version+"/"+release.Ref {
				skip = false
			}
			continue
		}
		items = append(items, release)
		if len(items) > limit {
			break
		}
	}
	respondPage(s, w, r, items, limit, func(v catalog.File) string { return v.Version + "/" + v.Ref })
}

func (s *Control) contentList(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT f.id::text,jsonb_build_object('id',f.id,'path',f.path,'kind',f.kind,'source',v.source,
 'versionLabel',v.version_label,'sha1',encode(a.legacy_digest,'hex'),'sha512',encode(f.digest,'hex'),'ownership',f.ownership,'policy',f.policy)
 FROM clxtch.tracked_files f JOIN clxtch.artifacts a ON a.digest=f.digest LEFT JOIN clxtch.artifact_releases v ON v.id=f.release_id
 WHERE f.server_id=$3 AND f.id::text>$1 ORDER BY f.id::text LIMIT $2`, "", r.PathValue("serverId"))
}

func validPolicy(p string) bool {
	return p == "patch_minor" || p == "all_compatible" || p == "notify_only" || p == "pinned"
}

type installRequest struct{ Source, Provider, ProjectRef, VersionRef, FileRef, Policy, TargetWorld, URL, Kind, SHA512, UploadID, FileName string }

func (s *Control) contentInstall(w http.ResponseWriter, r *http.Request) {
	var in installRequest
	if !readJSON(w, r, &in) {
		return
	}
	if !validPolicy(in.Policy) {
		problem(w, r, 422, "VALIDATION_FAILED", "Choose an update policy.")
		return
	}
	if in.Source == "catalog" {
		if in.ProjectRef == "" || in.VersionRef == "" || in.FileRef == "" {
			problem(w, r, 422, "VALIDATION_FAILED", "Select an exact catalog release.")
			return
		}
	} else if in.Source == "url" {
		u, e := url.Parse(in.URL)
		if e != nil || u.Scheme != "https" || u.User != nil || !sha512Pattern.MatchString(in.SHA512) {
			problem(w, r, 422, "VALIDATION_FAILED", "URL imports require HTTPS and a verified SHA-512 digest.")
			return
		}
	} else if in.Source != "upload" || !uuid.MatchString(in.UploadID) {
		problem(w, r, 422, "VALIDATION_FAILED", "Select a catalog release, a staged upload or a verified URL.")
		return
	}
	s.accept(w, r, "content_install", "", in)
}

func (s *Control) contentPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct{ Policy string }
	if !readJSON(w, r, &in) {
		return
	}
	id, server := r.PathValue("fileId"), r.PathValue("serverId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	if !validPolicy(in.Policy) {
		problem(w, r, 422, "VALIDATION_FAILED", "Unknown update policy.")
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT id FROM clxtch.servers WHERE id=$1 FOR UPDATE`, server); e != nil {
		s.fail(w, r, e)
		return
	}
	var busy bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.jobs WHERE server_id=$1 AND state='running')`, server).Scan(&busy); e != nil {
		s.fail(w, r, e)
		return
	}
	if busy {
		problem(w, r, 409, "CONFLICT", "Wait for the current server operation to finish.")
		return
	}
	var result json.RawMessage
	e = tx.QueryRow(ctx, `WITH f AS (UPDATE clxtch.tracked_files SET policy=$3 WHERE id=$1 AND server_id=$2 RETURNING *)
 SELECT jsonb_build_object('id',f.id,'path',f.path,'kind',f.kind,'source',rel.source,'versionLabel',rel.version_label,
 'sha1',encode(a.legacy_digest,'hex'),'sha512',encode(f.digest,'hex'),'ownership',f.ownership,'policy',f.policy)
 FROM f JOIN clxtch.artifacts a ON a.digest=f.digest LEFT JOIN clxtch.artifact_releases rel ON rel.id=f.release_id`, id, server, in.Policy).Scan(&result)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.servers SET content_revision=content_revision+1 WHERE id=$1`, server); e != nil {
		s.fail(w, r, e)
		return
	}
	p := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events (actor_id,server_id,action,outcome) VALUES($1,$2,'content.policy','succeeded')`, p.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 200, result)
}

type tracked struct{ Path, Digest, Source, Project, Version, Label, Kind, Policy string }

func (s *Control) tracked(ctx context.Context, id string) ([]tracked, error) {
	rows, e := s.Store.DB.Query(ctx, `SELECT f.path,encode(f.digest,'hex'),coalesce(v.source::text,''),coalesce(v.project_ref,''),
 coalesce(v.version_ref,''),coalesce(v.version_label,''),f.kind::text,f.policy::text
 FROM clxtch.tracked_files f LEFT JOIN clxtch.artifact_releases v ON v.id=f.release_id WHERE f.server_id=$1 ORDER BY f.path`, id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]tracked, 0)
	for rows.Next() {
		var f tracked
		if e = rows.Scan(&f.Path, &f.Digest, &f.Source, &f.Project, &f.Version, &f.Label, &f.Kind, &f.Policy); e != nil {
			return nil, e
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
func (s *Control) resolveInstall(ctx context.Context, v model.Server, job model.Job) ([]byte, error) {
	var in installRequest
	if e := json.Unmarshal(job.Arguments, &in); e != nil {
		return nil, e
	}
	var out []catalog.InstallFile
	if in.Source == "catalog" {
		pack, e := catalog.ResolvePack(ctx, s.Catalog, v, in.Provider, in.ProjectRef, in.VersionRef, in.FileRef, in.Policy, s.provider(ctx, in.Provider))
		if e != nil {
			return nil, e
		}
		if pack != nil {
			return s.installPack(ctx, v, pack)
		}
		chosen, e := catalog.Resolve(ctx, s.Catalog, v, in.Provider, in.ProjectRef, in.VersionRef, in.FileRef, in.TargetWorld, in.Policy, s.provider(ctx, in.Provider))
		if e != nil {
			return nil, e
		}
		out = chosen
	} else if in.Source == "url" {
		u, e := url.Parse(in.URL)
		if e != nil || !sha512Pattern.MatchString(in.SHA512) {
			return nil, errors.New("URL or digest is invalid")
		}
		if in.Kind == "plugin" && v.Loader != "paper" && v.Loader != "purpur" && v.Loader != "velocity" ||
			in.Kind == "mod" && v.Loader != "fabric" && v.Loader != "forge" && v.Loader != "neoforge" {
			return nil, errors.New("incompatible loader")
		}
		target, e := catalog.Destination(in.Kind, v.Loader, in.TargetWorld, path.Base(u.Path))
		if e != nil {
			return nil, e
		}
		out = []catalog.InstallFile{{Path: target, Source: "url", Project: target, Version: in.SHA512, Ref: in.SHA512, Label: path.Base(target),
			Kind: in.Kind, Policy: "notify_only", Asset: catalog.Release{URL: in.URL, SHA512: in.SHA512}}}
	} else if in.Source == "upload" {
		if in.Kind == "plugin" && v.Loader != "paper" && v.Loader != "purpur" && v.Loader != "velocity" ||
			in.Kind == "mod" && v.Loader != "fabric" && v.Loader != "forge" && v.Loader != "neoforge" {
			return nil, errors.New("incompatible loader")
		}
		name := in.FileName
		if name == "" {
			ext := ".jar"
			if in.Kind == "datapack" {
				ext = ".zip"
			}
			name = in.UploadID + ext
		}
		target, e := catalog.Destination(in.Kind, v.Loader, in.TargetWorld, name)
		if e != nil {
			return nil, e
		}
		digest, blob, e := s.uploaded(ctx, v, job, in)
		if e != nil {
			return nil, e
		}
		out = []catalog.InstallFile{{Path: target, Source: "upload", Project: target, Version: digest, Ref: digest,
			Label: path.Base(target), Kind: in.Kind, Policy: "notify_only", Asset: catalog.Release{SHA512: digest}, Blob: blob}}
	} else {
		return nil, errors.New("unsupported import")
	}
	known, e := s.tracked(ctx, v.ID)
	if e != nil {
		return nil, e
	}
	result := make([]catalog.InstallFile, 0, len(out))
	for index, item := range out {
		isRoot := index == len(out)-1
		skip := false
		for _, existing := range known {
			if existing.Source == item.Source && existing.Project == item.Project {
				if existing.Version == item.Version {
					skip = true
					break
				}
				if !isRoot {
					return nil, errors.New("installed dependency has a different version; review before changing it")
				}
				if existing.Policy == "pinned" {
					return nil, errors.New("the current release is pinned")
				}
				item.PreviousPath = existing.Path
				item.PreviousDigest = existing.Digest
			} else if existing.Path == item.Path {
				return nil, errors.New("managed release uses this path")
			}
		}
		if !skip {
			result = append(result, item)
		}
	}
	if len(result) == 0 {
		return nil, nil
	}
	return mustJSON(map[string]any{"files": result}), nil
}

const updateJSON = `jsonb_build_object('jobId',job_id,'snapshotId',snapshot_id,'mode',mode,'trigger',trigger,'stage',stage,
 'baselineRevision',baseline_revision::text,'planSha512',encode(plan_digest,'hex'),'failureCode',failure_code,'updatedAt',updated_at)`

func (s *Control) updates(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT job_id::text,`+updateJSON+` FROM clxtch.update_runs WHERE server_id=$3 AND job_id::text>$1
 ORDER BY job_id::text LIMIT $2`, "", r.PathValue("serverId"))
}
func (s *Control) updateRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("jobId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	var body json.RawMessage
	if e := s.Store.DB.QueryRow(r.Context(), "SELECT "+updateJSON+" FROM clxtch.update_runs WHERE server_id=$1 AND job_id=$2",
		r.PathValue("serverId"), id).Scan(&body); e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 200, body)
}
func (s *Control) updateItems(w http.ResponseWriter, r *http.Request) {
	if !uuid.MatchString(r.PathValue("jobId")) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	s.listJSON(w, r, `SELECT i.path::text,jsonb_build_object('path',i.path,'oldSha512',encode(i.old_digest,'hex'),'newSha512',encode(i.new_digest,'hex'),
 'policy',i.policy,'decision',i.decision,'reason',i.reason) FROM clxtch.update_items i JOIN clxtch.update_runs r ON r.job_id=i.job_id
 WHERE r.server_id=$3 AND r.job_id=$4 AND i.path>$1 ORDER BY i.path LIMIT $2`, "", r.PathValue("serverId"), r.PathValue("jobId"))
}
func (s *Control) runUpdate(w http.ResponseWriter, r *http.Request) {
	var request struct{ Mode, ExpectedPlanSha512 string }
	if !readJSON(w, r, &request) {
		return
	}
	if request.Mode != "check" && request.Mode != "apply" || request.ExpectedPlanSha512 != "" && !sha512Pattern.MatchString(request.ExpectedPlanSha512) {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid update mode or plan digest.")
		return
	}
	s.accept(w, r, "update_"+request.Mode, "", request)
}

var semantic = regexp.MustCompile(`^v?([0-9]+)\\.([0-9]+)(?:\\.([0-9]+))?(?:[+].*)?$`)

func versionParts(v string) []int {
	match := semantic.FindStringSubmatch(v)
	if match == nil {
		return nil
	}
	out := make([]int, 3)
	for i, item := range match[1:] {
		if item == "" {
			continue
		}
		n, e := strconv.Atoi(item)
		if e != nil {
			return nil
		}
		out[i] = n
	}
	return out
}
func newer(current, candidate string, sameMajor bool) bool {
	old, next := versionParts(current), versionParts(candidate)
	if old == nil || next == nil {
		return false
	}
	if sameMajor && old[0] != next[0] {
		return false
	}
	for i := range old {
		if old[i] != next[i] {
			return next[i] > old[i]
		}
	}
	return false
}
func (s *Control) planUpdate(ctx context.Context, v model.Server, j model.Job) ([]byte, error) {
	var cached json.RawMessage
	e := s.Store.DB.QueryRow(ctx, `SELECT target_inventory FROM clxtch.update_runs WHERE job_id=$1`, j.ID).Scan(&cached)
	if e == nil {
		var known struct{ Files []catalog.InstallFile }
		if json.Unmarshal(cached, &known) != nil {
			return nil, errors.New("saved update plan is invalid")
		}
		var next struct{ Pack *catalog.PackPlan }
		json.Unmarshal(cached, &next)
		if j.Kind == "update_apply" && (len(known.Files) > 0 || next.Pack != nil) {
			return cached, nil
		}
		return nil, nil
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return nil, e
	}
	inventory, e := s.tracked(ctx, v.ID)
	if e != nil {
		return nil, e
	}
	files := make([]catalog.InstallFile, 0)
	type decision struct {
		tracked
		Action, Reason string
	}
	decisions := make([]decision, 0, len(inventory))
	for _, existing := range inventory {
		if existing.Policy == "pinned" {
			decisions = append(decisions, decision{existing, "skip", "version pinned"})
			continue
		}
		if existing.Kind == "world" {
			decisions = append(decisions, decision{existing, "skip", "world imports never replace an existing world"})
			continue
		}
		if existing.Kind == "core" {
			if v.Loader == "vanilla" || v.LoaderVersion != nil {
				decisions = append(decisions, decision{existing, "skip", "game version or core build is explicitly selected"})
				continue
			}
			candidate, e := catalog.Core(ctx, s.Catalog, v.Loader, v.Version, nil)
			if e != nil {
				return nil, e
			}
			if candidate.Java != v.Java || candidate.Version == existing.Version {
				decisions = append(decisions, decision{existing, "skip", "no newer core for this runtime"})
				continue
			}
			if !newerCore(existing.Version, candidate.Version, existing.Policy == "patch_minor") {
				decisions = append(decisions, decision{existing, "notify", "new core build " + candidate.Version + " requires review"})
				continue
			}
			decisions = append(decisions, decision{existing, "notify", "eligible core build " + candidate.Version})
			if existing.Policy != "notify_only" {
				files = append(files, catalog.InstallFile{Path: existing.Path, PreviousPath: existing.Path, PreviousDigest: existing.Digest,
					Source: existing.Source, Project: existing.Project, Version: candidate.Version, Ref: candidate.Version, Label: candidate.Version,
					Kind: existing.Kind, Policy: existing.Policy, Asset: candidate})
			}
			continue
		}
		switch existing.Source {
		case "modrinth", "hangar", "curseforge":
		default:
			decisions = append(decisions, decision{existing, "skip", "source has no automatic resolver"})
			continue
		}
		upstream, e := catalog.Releases(ctx, s.Catalog, existing.Source, existing.Project, v, s.provider(ctx, existing.Source))
		if e != nil {
			return nil, e
		}
		found := false
		for _, release := range upstream {
			if !release.Available || release.Channel != "stable" || release.Version == existing.Version {
				continue
			}
			if !newer(existing.Label, release.Label, existing.Policy == "patch_minor") {
				continue
			}
			found = true
			if existing.Policy == "notify_only" {
				decisions = append(decisions, decision{existing, "notify", "compatible version " + release.Label})
				break
			}
			if len(release.Dependencies) > 0 {
				decisions = append(decisions, decision{existing, "notify", "dependency graph requires review"})
				break
			}
			world := "world"
			if existing.Kind == "datapack" {
				world = strings.Split(existing.Path, "/")[0]
			}
			target, e := catalog.Destination(existing.Kind, v.Loader, world, release.Name)
			if e != nil {
				decisions = append(decisions, decision{existing, "conflict", e.Error()})
				break
			}
			files = append(files, catalog.InstallFile{Path: target, Source: existing.Source, Project: existing.Project, Version: release.Version,
				Ref: release.Ref, Label: release.Label, Kind: existing.Kind, Policy: existing.Policy, Asset: release.Asset, PreviousPath: existing.Path, PreviousDigest: existing.Digest})
			decisions = append(decisions, decision{existing, "notify", "eligible replacement " + release.Label})
			break
		}
		if !found {
			decisions = append(decisions, decision{existing, "skip", "no newer verified compatible version"})
		}
	}
	pack, e := s.nextPack(ctx, v)
	if e != nil {
		return nil, e
	}
	body := mustJSON(map[string]any{"files": files, "pack": pack})
	stable := make([]catalog.InstallFile, len(files))
	copy(stable, files)
	for i := range stable {
		stable[i].Asset.URL = ""
	}
	var stablePack *catalog.PackPlan
	if pack != nil {
		value := *pack
		value.Asset.URL = ""
		stablePack = &value
	}
	planHash := sha512.Sum512(mustJSON(struct {
		Server   string
		Revision int64
		Files    []catalog.InstallFile
		Pack     *catalog.PackPlan
	}{v.ID, v.ContentRevision, stable, stablePack}))
	var request struct{ ExpectedPlanSha512, Trigger string }
	json.Unmarshal(j.Arguments, &request)
	if request.ExpectedPlanSha512 != "" && request.ExpectedPlanSha512 != hex.EncodeToString(planHash[:]) {
		return nil, errors.New("the reviewed plan is stale")
	}
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	mode := "check"
	stage := "planned"
	if j.Kind == "update_apply" {
		mode = "apply"
		if len(files) == 0 && pack == nil {
			stage = "no_changes"
		}
	}
	trigger := "manual"
	if e = tx.QueryRow(ctx, `SELECT CASE WHEN EXISTS(SELECT 1 FROM clxtch.schedule_runs WHERE job_id=$1) THEN 'schedule' ELSE 'manual' END`, j.ID).Scan(&trigger); e != nil {
		return nil, e
	}
	if request.Trigger == "restart" {
		trigger = "restart"
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.update_runs(job_id,server_id,baseline_revision,trigger,mode,stage,plan_digest,previous_inventory,target_inventory)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, j.ID, v.ID, v.ContentRevision, trigger, mode, stage, planHash[:],
		mustJSON(map[string]any{"files": inventory}), body); e != nil {
		return nil, e
	}
	for _, item := range decisions {
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.update_items(job_id,path,old_digest,policy,decision,reason)
  VALUES($1,$2,decode($3,'hex'),$4,$5,$6)`, j.ID, item.Path, item.Digest, item.Policy, item.Action, item.Reason); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return nil, e
	}
	if mode == "check" || (len(files) == 0 && pack == nil) {
		return nil, nil
	}
	return body, nil
}

func newerCore(current, candidate string, sameMajor bool) bool {
	old, e1 := strconv.Atoi(current)
	next, e2 := strconv.Atoi(candidate)
	if e1 == nil && e2 == nil {
		return next > old
	}
	return newer(current, candidate, sameMajor)
}
