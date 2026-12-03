// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

func (s *Control) contentRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("fileId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	s.accept(w, r, "content_remove", "", map[string]string{"fileId": id})
}
func (s *Control) removalPlan(ctx context.Context, server string, args []byte) ([]byte, error) {
	var request struct{ FileID string }
	if json.Unmarshal(args, &request) != nil || !uuid.MatchString(request.FileID) {
		return nil, errors.New("invalid managed file")
	}
	var p, kind, digest, policy, ownership string
	e := s.Store.DB.QueryRow(ctx, `SELECT path::text,kind::text,encode(digest,'hex'),policy::text,ownership
 FROM clxtch.tracked_files WHERE server_id=$1 AND id=$2`, server, request.FileID).Scan(&p, &kind, &digest, &policy, &ownership)
	if e != nil {
		return nil, errors.New("tracked file unavailable")
	}
	if policy == "pinned" || kind == "core" || kind == "world" || ownership == "pack" {
		return nil, errors.New("this item cannot be removed by the managed updater")
	}
	return mustJSON(map[string]any{"files": []catalog.InstallFile{{Path: p, Kind: kind, PreviousPath: p, PreviousDigest: digest, Remove: true}}}), nil
}

func (s *Control) identifyFiles(ctx context.Context, v model.Server, result *model.Result) {
	var items []struct {
		Path, Kind, SHA512, SHA1 string
		Bytes                    int64
	}
	if json.Unmarshal(mustJSON(result.Data["files"]), &items) != nil {
		return
	}
	existing, e := s.tracked(ctx, v.ID)
	if e != nil {
		return
	}
	known := map[string]bool{}
	for _, file := range existing {
		known[file.Path] = true
	}
	adopted := make([]map[string]any, 0)
	lookups := 0
	for _, item := range items {
		if known[item.Path] || !sha512Pattern.MatchString(item.SHA512) {
			continue
		}
		row := map[string]any{"path": item.Path, "kind": item.Kind, "sha512": item.SHA512, "sha1": item.SHA1, "bytes": item.Bytes,
			"policy": "notify_only", "ownership": "user"}
		if lookups < 20 {
			lookups++
			var matched struct {
				ID      string
				Project string `json:"project_id"`
			}
			endpoint := catalog.Modrinth + "/version_file/" + item.SHA512 + "?algorithm=sha512"
			if e = catalog.JSON(ctx, s.Catalog, endpoint, "", &matched); e == nil && matched.Project != "" && matched.ID != "" {
				entries, e := catalog.Releases(ctx, s.Catalog, "modrinth", matched.Project, v, "")
				if e == nil {
					for _, release := range entries {
						if release.Available && release.Kind == item.Kind && release.Ref == item.SHA512 && release.Version == matched.ID {
							row["source"] = "modrinth"
							row["project"] = release.Project
							row["version"] = release.Version
							row["label"] = release.Label
							row["ref"] = release.Ref
							break
						}
					}
				}
			}
		}
		adopted = append(adopted, row)
	}
	result.Data["files"] = adopted
}
