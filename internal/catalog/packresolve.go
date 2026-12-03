// Copyright (c) 2026 clxtch.dev
package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func ResolvePack(ctx context.Context, c *http.Client, v model.Server, source, project, version, ref, policy, key string) (*PackPlan, error) {
	if source != "modrinth" && source != "curseforge" {
		return nil, nil
	}
	choices, e := Releases(ctx, c, source, project, v, key)
	if e != nil {
		return nil, e
	}
	for _, entry := range choices {
		if entry.Kind != "modpack" || entry.Version != version || entry.Ref != ref {
			continue
		}
		plan := &PackPlan{Source: source, Project: entry.Project, Version: entry.Version, Ref: entry.Ref, Label: entry.Label, Policy: policy, Asset: entry.Asset}
		if !entry.Available {
			return nil, errors.New("pack release is not distributable")
		}
		if source == "modrinth" {
			if !strings.HasSuffix(entry.Name, ".mrpack") {
				return nil, errors.New("unsupported Modrinth pack archive")
			}
			plan.Format = "mrpack"
			return plan, nil
		}
		api := CurseForge + "/mods/" + url.PathEscape(project) + "/files/"
		var original struct {
			Data struct{ ServerPackFileID int }
		}
		if e = JSON(ctx, c, api+url.PathEscape(entry.Ref), key, &original); e != nil {
			return nil, e
		}
		if original.Data.ServerPackFileID <= 0 {
			return nil, errors.New("CurseForge release has no published server pack")
		}
		id := strconv.Itoa(original.Data.ServerPackFileID)
		var server struct {
			Data struct {
				DownloadURL, FileName string
				IsAvailable           bool
				Hashes                []struct {
					Value string
					Algo  int
				}
			}
		}
		if e = JSON(ctx, c, api+id, key, &server); e != nil {
			return nil, e
		}
		if !server.Data.IsAvailable || server.Data.DownloadURL == "" || !strings.HasSuffix(strings.ToLower(server.Data.FileName), ".zip") {
			return nil, errors.New("CurseForge server pack download unavailable")
		}
		plan.Format = "curseforge_server_zip"
		plan.Ref = id
		plan.Asset = Release{URL: server.Data.DownloadURL}
		for _, hash := range server.Data.Hashes {
			if hash.Algo == 1 {
				plan.Asset.SHA1 = hash.Value
			}
		}
		if len(plan.Asset.SHA1) != 40 {
			return nil, errors.New("CurseForge server pack has no valid digest")
		}
		return plan, nil
	}
	return nil, nil
}
