// Copyright (c) 2026 clxtch.dev
package agent

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

type packIndex struct {
	FormatVersion int               `json:"formatVersion"`
	Game          string            `json:"game"`
	Dependencies  map[string]string `json:"dependencies"`
	Files         []struct {
		Path      string
		Hashes    map[string]string
		Env       map[string]string
		Downloads []string
		FileSize  int64 `json:"fileSize"`
	}
}
type packFile struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Digest string `json:"sha512"`
	Legacy string `json:"sha1"`
	Size   int64  `json:"bytes"`
	stage  string
}
type packEvidence struct {
	Source, Project, Version, Ref, Label, Policy, Format, FormatVersion, SHA512, SHA1, GameVersion, Loader, LoaderVersion string
	Bytes                                                                                                                 int64
	Manifest                                                                                                              json.RawMessage
	Entries                                                                                                               []packFile
}

func safePackPath(p string) bool {
	if !safePath(p) || protected(p) || strings.HasPrefix(p, ".") {
		return false
	}
	top, _, nested := strings.Cut(p, "/")
	if !nested {
		return false
	}
	switch top {
	case "mods", "plugins", "config", "defaultconfigs", "kubejs", "scripts", "datapacks", "global_packs", "resourcepacks", "worldgen":
		return true
	}
	return false
}
func (a *Agent) stagePack(ctx context.Context, s model.Server, base string, plan catalog.PackPlan) (packEvidence, error) {
	var empty packEvidence
	if plan.Format != "mrpack" && plan.Format != "curseforge_server_zip" {
		return empty, errors.New("unsupported pack format")
	}
	archive := filepath.Join(base, "pack.zip")
	var e error
	if plan.Asset.SHA1 == "" && plan.Asset.SHA256 == "" && plan.Asset.SHA512 == "" {
		return empty, errors.New("pack has no provider hash")
	}
	if _, e = catalog.Save(ctx, a.http, plan.Asset, archive, min(s.Disk/3, 1<<30)); e != nil {
		return empty, e
	}
	strong, legacy, size, e := measureArtifact(archive)
	if e != nil {
		return empty, e
	}
	pack := packEvidence{Source: plan.Source, Project: plan.Project, Version: plan.Version, Ref: plan.Ref, Label: plan.Label,
		Policy: plan.Policy, Format: plan.Format, FormatVersion: "1", SHA512: strong, SHA1: legacy, Bytes: size, GameVersion: s.Version, Loader: s.Loader, Entries: []packFile{}}
	reader, e := zip.OpenReader(archive)
	if e != nil {
		return empty, e
	}
	defer reader.Close()
	if len(reader.File) > 32768 {
		return empty, errors.New("pack archive contains too many entries")
	}
	files := map[string]packFile{}
	budget := min(s.Disk/2, 3<<30)
	index := 0
	stageFile := func(relative, kind string, reader io.Reader, declared int64, release *catalog.Release) error {
		if index >= 1024 || declared < 0 || declared > budget || declared > 512<<20 {
			return errors.New("pack entry exceeds staging limits")
		}
		budget -= declared
		filename := filepath.Join(base, "entry-"+strconv.Itoa(index))
		index++
		if release != nil {
			if _, e := catalog.Save(ctx, a.http, *release, filename, declared); e != nil {
				return e
			}
		} else {
			file, e := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
			if e != nil {
				return e
			}
			n, e := io.Copy(file, io.LimitReader(reader, declared+1))
			closeErr := file.Close()
			if e != nil {
				return e
			}
			if closeErr != nil {
				return closeErr
			}
			if n != declared {
				return errors.New("pack entry length mismatch")
			}
		}
		digest, sha1, actual, e := measureArtifact(filename)
		if e != nil {
			return e
		}
		if declared != actual {
			return errors.New("pack entry length mismatch")
		}
		files[relative] = packFile{Path: relative, Type: kind, Digest: digest, Legacy: sha1, Size: actual, stage: filename}
		return nil
	}
	if plan.Format == "mrpack" {
		for _, entry := range reader.File {
			if entry.Name != "modrinth.index.json" {
				continue
			}
			if pack.Manifest != nil || entry.UncompressedSize64 > 2<<20 {
				return empty, errors.New("invalid Modrinth manifest")
			}
			f, e := entry.Open()
			if e != nil {
				return empty, e
			}
			pack.Manifest, e = io.ReadAll(io.LimitReader(f, 2<<20+1))
			f.Close()
			if e != nil || len(pack.Manifest) > 2<<20 {
				return empty, errors.New("could not read Modrinth manifest")
			}
		}
		var metadata packIndex
		if json.Unmarshal(pack.Manifest, &metadata) != nil || metadata.Game != "minecraft" || metadata.FormatVersion != 1 || metadata.Dependencies["minecraft"] != s.Version {
			return empty, errors.New("pack requires a different Minecraft version or an unsupported manifest format")
		}
		expected := map[string]string{"fabric": "fabric-loader", "forge": "forge", "neoforge": "neoforge"}[s.Loader]
		if expected == "" || metadata.Dependencies[expected] == "" {
			return empty, errors.New("pack requires a different loader")
		}
		pack.LoaderVersion = metadata.Dependencies[expected]
		if s.LoaderVersion == nil || *s.LoaderVersion != pack.LoaderVersion {
			return empty, errors.New("pin the server loader to the exact pack loader version before installing")
		}
		for _, entry := range metadata.Files {
			if entry.Env["server"] == "unsupported" || entry.Env["server"] == "optional" {
				continue
			}
			if !safePackPath(entry.Path) || files[entry.Path].Path != "" || len(entry.Hashes["sha512"]) != 128 || len(entry.Downloads) == 0 {
				return empty, errors.New("invalid required pack file")
			}
			asset := catalog.Release{URL: entry.Downloads[0], SHA512: entry.Hashes["sha512"], SHA1: entry.Hashes["sha1"]}
			if e = stageFile(entry.Path, "download", nil, entry.FileSize, &asset); e != nil {
				return empty, e
			}
		}
	} else {
		manifest, e := json.Marshal(map[string]string{"source": "curseforge", "serverPackFile": plan.Ref})
		if e != nil {
			return empty, e
		}
		pack.Manifest = manifest
		if s.LoaderVersion != nil {
			pack.LoaderVersion = *s.LoaderVersion
		}
	}
	order := []string{"overrides/", "server-overrides/"}
	if plan.Format == "curseforge_server_zip" {
		order = []string{""}
	}
	for _, prefix := range order {
		seen := map[string]bool{}
		for _, entry := range reader.File {
			relative, ok := strings.CutPrefix(entry.Name, prefix)
			if !ok || entry.FileInfo().IsDir() || !safePackPath(relative) {
				continue
			}
			if !entry.Mode().IsRegular() || seen[relative] || entry.UncompressedSize64 > 512<<20 {
				return empty, errors.New("unsupported or duplicate pack override")
			}
			seen[relative] = true
			kind := "override"
			if prefix == "server-overrides/" {
				kind = "server_override"
			}
			file, e := entry.Open()
			if e != nil {
				return empty, e
			}
			e = stageFile(relative, kind, file, int64(entry.UncompressedSize64), nil)
			file.Close()
			if e != nil {
				return empty, e
			}
		}
	}
	if len(files) == 0 {
		return empty, errors.New("pack contains no supported server content")
	}
	for _, file := range files {
		pack.Entries = append(pack.Entries, file)
	}
	sort.Slice(pack.Entries, func(i, j int) bool { return pack.Entries[i].Path < pack.Entries[j].Path })
	return pack, nil
}

func applyPack(root *os.Root, plan catalog.PackPlan, pack packEvidence) error {
	next := map[string]bool{}
	for _, item := range pack.Entries {
		next[item.Path] = true
		if _, e := root.Lstat(item.Path); e == nil {
			if plan.Previous[item.Path] == "" {
				return errors.New("pack path conflicts with an existing unmanaged file: " + item.Path)
			}
			actual, e := fileDigest(root, item.Path)
			if e != nil || actual != plan.Previous[item.Path] {
				return errors.New("pack path has local changes: " + item.Path)
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	for p, prior := range plan.Previous {
		if next[p] || !safePackPath(p) {
			continue
		}
		actual, e := fileDigest(root, p)
		if e == nil && actual == prior {
			if e = root.Remove(p); e != nil {
				return e
			}
		}
	}
	for _, file := range pack.Entries {
		if e := mkdirOwned(root, filepath.ToSlash(filepath.Dir(file.Path))); e != nil {
			return e
		}
		input, e := os.Open(file.stage)
		if e != nil {
			return e
		}
		e = writeRoot(root, file.Path, input, file.Size)
		input.Close()
		if e != nil {
			return e
		}
	}
	return nil
}

func fileDigest(root *os.Root, p string) (string, error) {
	if e := filePath(root, p, false); e != nil {
		return "", e
	}
	file, e := root.Open(p)
	if e != nil {
		return "", e
	}
	defer file.Close()
	digest, _, e := readDigest(file)
	return digest, e
}
