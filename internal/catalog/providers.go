// Copyright (c) 2026 clxtch.dev
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

const Modrinth = "https://api.modrinth.com/v2"
const Hangar = "https://hangar.papermc.io/api/v1"
const CurseForge = "https://api.curseforge.com/v1"

type Project struct {
	Source  string `json:"source"`
	Ref     string `json:"projectRef"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Kind    string `json:"kind"`
}
type Dependency struct{ Project, Version, Type string }
type File struct {
	Source       string       `json:"source"`
	Project      string       `json:"projectRef"`
	Version      string       `json:"versionRef"`
	Ref          string       `json:"fileRef"`
	Label        string       `json:"versionLabel"`
	Channel      string       `json:"channel"`
	Game         []string     `json:"gameVersions"`
	Loaders      []string     `json:"loaders"`
	Side         string       `json:"serverSide"`
	Available    bool         `json:"downloadable"`
	Kind         string       `json:"-"`
	Name         string       `json:"-"`
	Asset        Release      `json:"-"`
	Dependencies []Dependency `json:"-"`
}

func eligible(v model.Server, loaders []string) bool {
	if v.Loader == "purpur" && slices.Contains(loaders, "paper") {
		return true
	}
	return slices.Contains(loaders, v.Loader)
}
func kindLoader(kind string, v model.Server) bool {
	switch kind {
	case "plugin":
		return slices.Contains([]string{"paper", "purpur", "velocity", "bungeecord"}, v.Loader)
	case "mod":
		return slices.Contains([]string{"fabric", "forge", "neoforge"}, v.Loader)
	case "modpack", "world", "datapack":
		return v.Loader != "velocity" && v.Loader != "bungeecord"
	}
	return false
}

func Search(ctx context.Context, c *http.Client, source, term, kind string, v model.Server, offset, limit int, key string) ([]Project, error) {
	result := make([]Project, 0, limit)
	switch source {
	case "modrinth":
		facets := [][]string{{"versions:" + v.Version}}
		if kind != "" {
			facets = append(facets, []string{"project_type:" + kind})
		}
		if kind == "mod" || kind == "plugin" {
			loaders := []string{"categories:" + v.Loader}
			if v.Loader == "purpur" {
				loaders = append(loaders, "categories:paper")
			}
			facets = append(facets, loaders)
		}
		encoded, _ := json.Marshal(facets)
		q := url.Values{"query": {term}, "limit": {strconv.Itoa(min(limit, 100))}, "offset": {strconv.Itoa(offset)}, "facets": {string(encoded)}}
		var data struct {
			Hits []struct {
				ID                 string `json:"project_id"`
				Title, Description string
				Kind               string `json:"project_type"`
				Side               string `json:"server_side"`
			}
		}
		if e := JSON(ctx, c, Modrinth+"/search?"+q.Encode(), "", &data); e != nil {
			return nil, e
		}
		for _, hit := range data.Hits {
			if hit.Side != "unsupported" && kindLoader(hit.Kind, v) {
				result = append(result, Project{source, hit.ID, hit.Title, hit.Description, hit.Kind})
			}
		}
	case "hangar":
		if kind != "" && kind != "plugin" || !kindLoader("plugin", v) {
			return result, nil
		}
		platform := v.Loader
		if platform == "purpur" {
			platform = "paper"
		}
		if platform == "bungeecord" {
			platform = "waterfall"
		}
		q := url.Values{"q": {term}, "limit": {strconv.Itoa(min(limit, 25))}, "offset": {strconv.Itoa(offset)}, "platform": {strings.ToUpper(platform)}}
		var data struct {
			Result []struct {
				Name, Description string
				Namespace         struct{ Owner, Slug string }
			}
		}
		if e := JSON(ctx, c, Hangar+"/projects?"+q.Encode(), "", &data); e != nil {
			return nil, e
		}
		for _, hit := range data.Result {
			result = append(result, Project{source, hit.Namespace.Slug, hit.Name, hit.Description, "plugin"})
		}
	case "curseforge":
		if key == "" {
			return nil, errors.New("configure a CurseForge key")
		}
		classes := map[string]int{"mod": 6, "modpack": 4471, "world": 17, "datapack": 6945, "plugin": 5}
		q := url.Values{"gameId": {"432"}, "gameVersion": {v.Version}, "searchFilter": {term}, "pageSize": {strconv.Itoa(min(limit, 50))}, "index": {strconv.Itoa(offset)}}
		if n := classes[kind]; n > 0 {
			q.Set("classId", strconv.Itoa(n))
		}
		if kind == "mod" && curseLoader(v.Loader) > 0 {
			q.Set("modLoaderType", strconv.Itoa(curseLoader(v.Loader)))
		}
		var data struct{ Data []curseProject }
		if e := JSON(ctx, c, CurseForge+"/mods/search?"+q.Encode(), key, &data); e != nil {
			return nil, e
		}
		for _, hit := range data.Data {
			kind := curseKind(hit.ClassID)
			if kindLoader(kind, v) {
				result = append(result, Project{source, strconv.Itoa(hit.ID), hit.Name, hit.Summary, kind})
			}
		}
	default:
		return nil, errors.New("unknown provider")
	}
	return result, nil
}

type curseProject struct {
	ID, ClassID          int
	Name, Summary        string
	AllowModDistribution *bool
}

func curseKind(class int) string {
	switch class {
	case 6:
		return "mod"
	case 4471:
		return "modpack"
	case 17:
		return "world"
	case 6945:
		return "datapack"
	case 5:
		return "plugin"
	}
	return ""
}
func curseLoader(loader string) int {
	switch loader {
	case "forge":
		return 1
	case "fabric":
		return 4
	case "neoforge":
		return 6
	}
	return 0
}

func Releases(ctx context.Context, c *http.Client, source, project string, v model.Server, key string) ([]File, error) {
	if project == "" || len(project) > 128 || invalidVersion.MatchString(project) {
		return nil, errors.New("invalid provider project reference")
	}
	result := make([]File, 0)
	switch source {
	case "modrinth":
		var parent struct {
			ID   string
			Kind string `json:"project_type"`
			Side string `json:"server_side"`
		}
		if e := JSON(ctx, c, Modrinth+"/project/"+url.PathEscape(project), "", &parent); e != nil {
			return nil, e
		}
		if parent.Side == "unsupported" || !kindLoader(parent.Kind, v) {
			return result, nil
		}
		q := url.Values{"game_versions": {`["` + v.Version + `"]`}}
		var versions []struct {
			ID           string
			Number       string   `json:"version_number"`
			Type         string   `json:"version_type"`
			Game         []string `json:"game_versions"`
			Loaders      []string
			Dependencies []struct {
				Project string `json:"project_id"`
				Version string `json:"version_id"`
				Type    string `json:"dependency_type"`
			}
			Files []struct {
				URL, Filename string
				Primary       bool
				Hashes        struct{ SHA1, SHA512 string }
			}
		}
		if e := JSON(ctx, c, Modrinth+"/project/"+url.PathEscape(parent.ID)+"/version?"+q.Encode(), "", &versions); e != nil {
			return nil, e
		}
		for _, version := range versions {
			if !slices.Contains(version.Game, v.Version) || parent.Kind != "world" && parent.Kind != "datapack" && !eligible(v, version.Loaders) {
				continue
			}
			deps := make([]Dependency, 0, len(version.Dependencies))
			for _, d := range version.Dependencies {
				deps = append(deps, Dependency{d.Project, d.Version, d.Type})
			}
			channel := version.Type
			if channel == "release" {
				channel = "stable"
			}
			if channel != "stable" && channel != "beta" && channel != "alpha" {
				channel = "unknown"
			}
			for _, f := range version.Files {
				ref := f.Hashes.SHA512
				result = append(result, File{source, parent.ID, version.ID, ref, version.Number, channel, version.Game, normalizeLoaders(version.Loaders), side(parent.Side),
					f.URL != "" && len(ref) == 128, parent.Kind, f.Filename, Release{URL: f.URL, SHA1: f.Hashes.SHA1, SHA512: ref}, deps})
			}
		}
	case "hangar":
		if !kindLoader("plugin", v) {
			return result, nil
		}
		platform := strings.ToUpper(v.Loader)
		if platform == "PURPUR" {
			platform = "PAPER"
		}
		if platform == "BUNGEECORD" {
			platform = "WATERFALL"
		}
		var data struct {
			Result []struct {
				Name      string
				Channel   struct{ Name string }
				Downloads map[string]struct {
					DownloadURL, ExternalURL string
					FileInfo                 struct{ Name, SHA256Hash string }
				}
				PlatformDependencies map[string][]string
				PluginDependencies   map[string][]struct {
					Name, Namespace string
					Required        bool
				}
			}
		}
		if e := JSON(ctx, c, Hangar+"/projects/"+url.PathEscape(project)+"/versions?limit=25", "", &data); e != nil {
			return nil, e
		}
		for _, item := range data.Result {
			f, ok := item.Downloads[platform]
			if !ok || !slices.Contains(item.PlatformDependencies[platform], v.Version) {
				continue
			}
			channel := "unknown"
			switch strings.ToLower(item.Channel.Name) {
			case "release", "stable":
				channel = "stable"
			case "beta", "alpha":
				channel = strings.ToLower(item.Channel.Name)
			}
			deps := make([]Dependency, 0)
			for _, d := range item.PluginDependencies[platform] {
				if d.Required {
					deps = append(deps, Dependency{Project: d.Name, Type: "required"})
				}
			}
			result = append(result, File{source, project, item.Name, strings.ToLower(platform), item.Name, channel, []string{v.Version}, []string{v.Loader}, "required",
				f.ExternalURL == "" && f.DownloadURL != "" && len(f.FileInfo.SHA256Hash) == 64, "plugin", f.FileInfo.Name, Release{URL: f.DownloadURL, SHA256: f.FileInfo.SHA256Hash}, deps})
		}
	case "curseforge":
		if key == "" {
			return nil, errors.New("configure a CurseForge key")
		}
		if n, e := strconv.Atoi(project); e != nil || n <= 0 {
			return nil, errors.New("invalid CurseForge project")
		}
		var parent struct{ Data curseProject }
		if e := JSON(ctx, c, CurseForge+"/mods/"+project, key, &parent); e != nil {
			return nil, e
		}
		kind := curseKind(parent.Data.ClassID)
		if !kindLoader(kind, v) {
			return result, nil
		}
		q := url.Values{"gameVersion": {v.Version}, "pageSize": {"50"}}
		if kind == "mod" && curseLoader(v.Loader) > 0 {
			q.Set("modLoaderType", strconv.Itoa(curseLoader(v.Loader)))
		}
		var versions struct {
			Data []struct {
				ID, ReleaseType, ServerPackFileID  int
				DisplayName, FileName, DownloadURL string
				IsAvailable                        bool
				GameVersions                       []string
				Hashes                             []struct {
					Value string
					Algo  int
				}
				Dependencies []struct{ ModID, RelationType int }
			}
		}
		if e := JSON(ctx, c, CurseForge+"/mods/"+project+"/files?"+q.Encode(), key, &versions); e != nil {
			return nil, e
		}
		for _, f := range versions.Data {
			if !slices.Contains(f.GameVersions, v.Version) {
				continue
			}
			ref := strconv.Itoa(f.ID)
			channel := map[int]string{1: "stable", 2: "beta", 3: "alpha"}[f.ReleaseType]
			if channel == "" {
				channel = "unknown"
			}
			asset := Release{URL: f.DownloadURL}
			for _, h := range f.Hashes {
				if h.Algo == 1 {
					asset.SHA1 = h.Value
				}
			}
			deps := make([]Dependency, 0)
			for _, d := range f.Dependencies {
				kind := map[int]string{3: "required", 5: "incompatible"}[d.RelationType]
				if kind != "" {
					deps = append(deps, Dependency{Project: strconv.Itoa(d.ModID), Type: kind})
				}
			}
			result = append(result, File{source, project, ref, ref, f.DisplayName, channel, []string{v.Version}, []string{v.Loader}, "unknown",
				parent.Data.AllowModDistribution != nil && *parent.Data.AllowModDistribution && f.IsAvailable && f.DownloadURL != "" && len(asset.SHA1) == 40, kind, f.FileName, asset, deps})
		}
	default:
		return nil, errors.New("unknown provider")
	}
	return result, nil
}
func side(value string) string {
	switch value {
	case "required", "optional", "unsupported":
		return value
	}
	return "unknown"
}
func normalizeLoaders(list []string) []string {
	allowed := []string{"vanilla", "paper", "purpur", "fabric", "forge", "neoforge", "velocity", "bungeecord"}
	result := make([]string, 0, len(list))
	for _, loader := range list {
		if slices.Contains(allowed, loader) {
			result = append(result, loader)
		}
	}
	return result
}

type InstallFile struct {
	Path           string  `json:"path"`
	Source         string  `json:"source"`
	Project        string  `json:"project"`
	Version        string  `json:"version"`
	Ref            string  `json:"ref"`
	Label          string  `json:"label"`
	Kind           string  `json:"kind"`
	Policy         string  `json:"policy"`
	Asset          Release `json:"asset"`
	Blob           string  `json:"blob,omitempty"`
	Remove         bool    `json:"remove,omitempty"`
	PreviousPath   string  `json:"previousPath,omitempty"`
	PreviousDigest string  `json:"previousDigest,omitempty"`
}

func Destination(kind, loader, world, name string) (string, error) {
	if name == "" || len(name) > 160 || invalidVersion.MatchString(name) || name == "." || name == ".." {
		return "", errors.New("artifact requires a safe filename")
	}
	lower := strings.ToLower(name)
	if kind == "mod" && strings.HasSuffix(lower, ".jar") {
		return "mods/" + name, nil
	}
	if kind == "plugin" && strings.HasSuffix(lower, ".jar") {
		return "plugins/" + name, nil
	}
	if kind == "datapack" && strings.HasSuffix(lower, ".zip") && world != "" && world != "." && world != ".." && !invalidVersion.MatchString(world) {
		return path.Join(world, "datapacks", name), nil
	}
	if kind == "world" && strings.HasSuffix(lower, ".zip") {
		if world == "" {
			world = "imported-" + strings.TrimSuffix(name, ".zip")
		}
		if world != "." && world != ".." && len(world) <= 80 && !invalidVersion.MatchString(world) {
			return world, nil
		}
	}
	return "", errors.New("choose a supported JAR or datapack target")
}

func Resolve(ctx context.Context, c *http.Client, v model.Server, source, project, version, ref, world, policy, key string) ([]InstallFile, error) {
	picks := map[string]File{}
	paths := map[string]bool{}
	result := make([]InstallFile, 0)
	var visit func(string, string, string, int) error
	visit = func(project, version, ref string, depth int) error {
		if project == "" || depth > 16 || len(picks) >= 32 {
			return errors.New("missing or excessive dependency chain")
		}
		if prior, ok := picks[project]; ok {
			if version != "" && version != prior.Version {
				return errors.New("conflicting dependency versions")
			}
			return nil
		}
		releases, e := Releases(ctx, c, source, project, v, key)
		if e != nil {
			return e
		}
		var selected *File
		for _, f := range releases {
			if f.Available && (version == "" && f.Channel == "stable" || version == f.Version) && (ref == "" || ref == f.Ref) {
				selected = &f
				break
			}
		}
		if selected == nil {
			return fmt.Errorf("compatible distributable release unavailable for %s", project)
		}
		picks[project] = *selected
		for _, d := range selected.Dependencies {
			if d.Type == "required" {
				if e = visit(d.Project, d.Version, "", depth+1); e != nil {
					return e
				}
			}
		}
		destination, e := Destination(selected.Kind, v.Loader, world, selected.Name)
		if e != nil {
			return e
		}
		if paths[destination] {
			return errors.New("two releases target the same path")
		}
		paths[destination] = true
		itemPolicy := "notify_only"
		if depth == 0 {
			itemPolicy = policy
		}
		result = append(result, InstallFile{Path: destination, Source: source, Project: selected.Project, Version: selected.Version, Ref: selected.Ref,
			Label: selected.Label, Kind: selected.Kind, Policy: itemPolicy, Asset: selected.Asset})
		return nil
	}
	if e := visit(project, version, ref, 0); e != nil {
		return nil, e
	}
	for _, p := range picks {
		for _, d := range p.Dependencies {
			if d.Type == "incompatible" {
				return nil, fmt.Errorf("release declares incompatibility with %s; review manually", d.Project)
			}
		}
	}
	return result, nil
}
