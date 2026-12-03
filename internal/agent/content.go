// Copyright (c) 2026 clxtch.dev
package agent

import (
	"archive/zip"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

type stagedFile struct {
	Entry                    catalog.InstallFile
	DiskPath, Digest, Legacy string
	Size                     int64
}

func measureArtifact(path string) (string, string, int64, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", "", 0, e
	}
	defer f.Close()
	m, e := measureReader(f)
	return m.Strong, m.Legacy, m.Size, e
}

type measurement struct {
	Strong, Legacy string
	Size           int64
}

func measureReader(r io.Reader) (measurement, error) {
	legacy, strong := sha1.New(), sha512.New()
	n, e := io.Copy(io.MultiWriter(legacy, strong), io.LimitReader(r, 1<<30+1))
	if e == nil && n > 1<<30 {
		e = errors.New("artifact exceeds measurement limit")
	}
	return measurement{hex.EncodeToString(strong.Sum(nil)), hex.EncodeToString(legacy.Sum(nil)), n}, e
}

func (a *Agent) installContent(ctx context.Context, s model.Server, job string, args []byte) (model.Result, error) {
	var request struct {
		Files []catalog.InstallFile
		Pack  *catalog.PackPlan
	}
	if json.Unmarshal(args, &request) != nil || (len(request.Files) == 0 && request.Pack == nil) || len(request.Files) > 32 {
		return model.Result{}, errors.New("invalid content plan")
	}
	datadir := a.data(s.ID)
	staging := filepath.Join(a.home(s.ID), "content-stage-"+job)
	if e := os.MkdirAll(staging, 0700); e != nil {
		return model.Result{}, e
	}
	defer os.RemoveAll(staging)
	var pack packEvidence
	if request.Pack != nil {
		var e error
		pack, e = a.stagePack(ctx, s, staging, *request.Pack)
		if e != nil {
			return model.Result{}, e
		}
	}
	files := make([]stagedFile, 0, len(request.Files))
	for i, item := range request.Files {
		if !safePath(item.Path) || protected(item.Path) && item.Kind != "core" ||
			item.PreviousPath != "" && (!safePath(item.PreviousPath) || protected(item.PreviousPath) && item.Kind != "core") {
			return model.Result{}, errors.New("invalid content path")
		}
		if item.Remove {
			if item.Path != item.PreviousPath || item.PreviousDigest == "" || protected(item.Path) || item.Kind == "world" {
				return model.Result{}, errors.New("unsafe managed removal")
			}
			files = append(files, stagedFile{Entry: item})
			continue
		}
		target := filepath.Join(staging, strconv.Itoa(i)+".zip")
		var strong string
		var e error
		if item.Blob == "" {
			strong, e = catalog.Save(ctx, a.http, item.Asset, target, min(s.Disk/3, 512<<20))
		} else {
			var decoded []byte
			decoded, e = base64.StdEncoding.DecodeString(item.Blob)
			digest := sha512.Sum512(decoded)
			strong = hex.EncodeToString(digest[:])
			if e != nil || strong != item.Asset.SHA512 || len(decoded) > 24<<20 {
				return model.Result{}, errors.New("uploaded artifact failed verification")
			}
			e = stableFile(target, decoded, 0600)
		}
		if e != nil {
			return model.Result{}, e
		}
		archive, e := zip.OpenReader(target)
		if e != nil {
			return model.Result{}, errors.New("artifact is not a valid JAR or ZIP")
		}
		archive.Close()
		f, e := os.Open(target)
		if e != nil {
			return model.Result{}, e
		}
		h := sha1.New()
		n, e := io.Copy(h, f)
		f.Close()
		if e != nil {
			return model.Result{}, e
		}
		files = append(files, stagedFile{item, target, strong, hex.EncodeToString(h.Sum(nil)), n})
	}
	running, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	resume := running == "running" || s.Running
	if running == "running" {
		if proxy(s) {
			e = a.stdin(ctx, s.ID, "alert Maintenance starts in 10 seconds.")
		} else {
			_, e = a.rcon(ctx, s.ID, "say Maintenance starts in 10 seconds. Your world will be saved.")
		}
		if e != nil {
			return model.Result{}, errors.New("could not notify online players")
		}
		select {
		case <-ctx.Done():
			return model.Result{}, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	if e = a.stop(ctx, s, false); e != nil {
		return model.Result{}, e
	}
	before, e := a.makeBackup(ctx, s, job)
	if e != nil {
		if resume {
			a.start(ctx, s)
		}
		return model.Result{}, e
	}
	result := model.Result{Data: map[string]any{"snapshot": before}}
	trial := filepath.Join(a.home(s.ID), "content-trial-"+job)
	if e = os.RemoveAll(trial); e != nil {
		return result, e
	}
	cleanUp := true
	defer func() {
		if cleanUp {
			os.RemoveAll(trial)
		}
	}()
	preflightFailure := func(cause error) (model.Result, error) {
		if resume {
			if err := a.start(ctx, s); err != nil {
				result.State = "failed"
				return result, err
			}
		}
		return result, cause
	}
	if e = a.unpack(ctx, a.backupPath(s.ID, job), trial, s.Disk); e != nil {
		return preflightFailure(e)
	}
	repo, e := os.OpenRoot(trial)
	if e != nil {
		return preflightFailure(e)
	}
	defer repo.Close()
	rollback := func(cause error) (model.Result, error) {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Minute)
		defer cancel()
		fail := func() (model.Result, error) {
			result.State = "failed"
			result.Data["restoreFailed"] = true
			return result, errors.New("content activation failed and the prior generation could not be restarted")
		}
		if e := a.stop(recovery, s, true); e != nil {
			return fail()
		}
		if e := exchangeDirectories(trial, datadir); e != nil {
			return fail()
		}
		cleanUp = true
		if e := syncParent(datadir); e != nil {
			return fail()
		}
		if resume {
			if e := a.start(recovery, s); e != nil {
				return fail()
			}
		}
		if resume {
			result.State = "running"
		} else {
			result.State = "stopped"
		}
		result.Data["rolledBack"] = true
		return result, cause
	}
	for _, f := range files {
		if f.Entry.Kind == "world" && f.Entry.PreviousPath != "" {
			return preflightFailure(errors.New("world imports require a new directory"))
		}
		if f.Entry.PreviousPath == "" {
			if _, e := repo.Lstat(f.Entry.Path); !errors.Is(e, os.ErrNotExist) {
				return preflightFailure(errors.New("content path already contains a file"))
			}
			continue
		}
		if e = filePath(repo, f.Entry.PreviousPath, false); e != nil {
			return preflightFailure(errors.New("tracked file is missing or inaccessible"))
		}
		current, e := repo.Open(f.Entry.PreviousPath)
		if e != nil {
			return preflightFailure(e)
		}
		actual, _, e := readDigest(current)
		current.Close()
		if e != nil || actual != f.Entry.PreviousDigest {
			return preflightFailure(errors.New("tracked file has local changes"))
		}
		if f.Entry.PreviousPath != f.Entry.Path {
			if _, e = repo.Lstat(f.Entry.Path); !errors.Is(e, os.ErrNotExist) {
				return preflightFailure(errors.New("replacement would overwrite another file"))
			}
		}
	}
	if request.Pack != nil {
		for _, entry := range pack.Entries {
			for _, file := range files {
				if entry.Path == file.Entry.Path || entry.Path == file.Entry.PreviousPath {
					return preflightFailure(errors.New("pack and standalone release target the same path"))
				}
			}
		}
		if e = applyPack(repo, *request.Pack, pack); e != nil {
			return preflightFailure(e)
		}
	}
	for _, f := range files {
		if f.Entry.Kind == "world" {
			if e = mkdirOwned(repo, f.Entry.Path); e != nil {
				return preflightFailure(e)
			}
			destination, e := repo.OpenRoot(f.Entry.Path)
			if e != nil {
				return preflightFailure(e)
			}
			root, e := os.OpenRoot(staging)
			if e == nil {
				e = extractFiles(root, filepath.Base(f.DiskPath), destination, s.Disk)
				root.Close()
			}
			destination.Close()
			if e != nil {
				return preflightFailure(e)
			}
			if info, e := repo.Stat(path.Join(f.Entry.Path, "level.dat")); e != nil || !info.Mode().IsRegular() {
				return preflightFailure(errors.New("world archive must have level.dat at its root"))
			}
			continue
		}
		if f.Entry.Remove {
			if e = repo.Remove(f.Entry.Path); e != nil {
				return preflightFailure(e)
			}
			continue
		}
		if e = mkdirOwned(repo, path.Dir(f.Entry.Path)); e != nil {
			return preflightFailure(e)
		}
		from, e := os.Open(f.DiskPath)
		if e != nil {
			return preflightFailure(e)
		}
		e = writeRoot(repo, f.Entry.Path, from, f.Size)
		from.Close()
		if e != nil {
			return preflightFailure(e)
		}
		if f.Entry.Kind == "core" && f.Entry.Asset.Installer {
			if e = a.runInstaller(ctx, s, trial, f.Entry.Asset); e != nil {
				return preflightFailure(e)
			}
		}
		if f.Entry.PreviousPath != "" && f.Entry.PreviousPath != f.Entry.Path {
			if e = repo.Remove(f.Entry.PreviousPath); e != nil {
				return preflightFailure(e)
			}
		}
	}
	if e = exchangeDirectories(trial, datadir); e != nil {
		return preflightFailure(e)
	}
	cleanUp = false
	if e = syncParent(datadir); e != nil {
		return rollback(e)
	}
	if e = a.startMode(ctx, s, false); e != nil {
		return rollback(errors.New("updated server failed private readiness"))
	}
	select {
	case <-ctx.Done():
		return rollback(errors.New("update stability check timed out"))
	case <-time.After(8 * time.Second):
	}
	observed, e := a.inspect(ctx, s.ID)
	if e != nil || observed != "running" {
		return rollback(errors.New("updated server exited during the stability check"))
	}
	if e = a.stop(ctx, s, false); e != nil {
		return rollback(e)
	}
	if resume {
		if e = a.start(ctx, s); e != nil {
			return rollback(errors.New("updated server failed public startup"))
		}
		result.State = "running"
	} else {
		result.State = "stopped"
	}
	written := make([]map[string]any, 0, len(files))
	for _, f := range files {
		d := f.Entry
		written = append(written, map[string]any{"path": d.Path, "source": d.Source, "project": d.Project, "version": d.Version, "ref": d.Ref, "label": d.Label, "remove": d.Remove,
			"kind": d.Kind, "policy": d.Policy, "sha1": f.Legacy, "sha512": f.Digest, "bytes": f.Size, "previousPath": d.PreviousPath})
	}
	result.Data["files"] = written
	if request.Pack != nil {
		result.Data["pack"] = pack
	}
	cleanUp = true
	return result, nil
}
