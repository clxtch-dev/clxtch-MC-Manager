// Copyright (c) 2026 clxtch.dev
package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func (a *Agent) backupPath(server, id string) string {
	return filepath.Join(a.Backups, server, id+".tar.gz")
}
func digestFile(path string) (string, int64, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", 0, e
	}
	defer f.Close()
	return readDigest(f)
}
func readDigest(f io.Reader) (string, int64, error) {
	h := sha512.New()
	n, e := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, e
}
func (a *Agent) makeBackup(ctx context.Context, s model.Server, id string) (map[string]any, error) {
	target := a.backupPath(s.ID, id)
	if !pathExists(target) {
		if e := os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return nil, e
		}
		f, e := os.CreateTemp(filepath.Dir(target), ".backup-*")
		if e != nil {
			return nil, e
		}
		defer os.Remove(f.Name())
		defer f.Close()
		g := gzip.NewWriter(f)
		t := tar.NewWriter(g)
		root, e := os.OpenRoot(a.data(s.ID))
		if e != nil {
			return nil, e
		}
		defer root.Close()
		e = filepath.WalkDir(a.data(s.ID), func(path string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if e = ctx.Err(); e != nil {
				return e
			}
			rel, e := filepath.Rel(a.data(s.ID), path)
			if e != nil {
				return e
			}
			if rel == "." {
				return nil
			}
			if !safePath(filepath.ToSlash(rel)) {
				return errors.New("invalid snapshot path")
			}
			info, e := d.Info()
			if e != nil {
				return e
			}
			if !info.Mode().IsRegular() && !info.IsDir() {
				return errors.New("snapshot contains a link or special file")
			}
			header, e := tar.FileInfoHeader(info, "")
			if e != nil {
				return e
			}
			header.Name = filepath.ToSlash(rel)
			if e = t.WriteHeader(header); e != nil {
				return e
			}
			if !info.IsDir() {
				child, e := root.Open(rel)
				if e != nil {
					return e
				}
				defer child.Close()
				_, e = io.CopyN(t, child, info.Size())
				return e
			}
			return nil
		})
		if e != nil {
			return nil, e
		}
		if e = t.Close(); e != nil {
			return nil, e
		}
		if e = g.Close(); e != nil {
			return nil, e
		}
		if e = f.Sync(); e != nil {
			return nil, e
		}
		if e = f.Close(); e != nil {
			return nil, e
		}
		if e = os.Rename(f.Name(), target); e != nil {
			return nil, e
		}
	}
	digest, size, e := digestFile(target)
	if e != nil {
		return nil, e
	}
	return map[string]any{"id": id, "sha512": digest, "bytes": size, "storageKey": s.ID + "/" + id + ".tar.gz"}, nil
}
func (a *Agent) backup(ctx context.Context, s model.Server, id string) (model.Result, error) {
	running, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	resume := running == "running" || s.Running
	if e = a.stop(ctx, s, false); e != nil {
		return model.Result{}, e
	}
	data, e := a.makeBackup(ctx, s, id)
	if resume {
		if restart := a.start(ctx, s); restart != nil {
			return model.Result{State: "failed", Data: data}, restart
		}
	}
	return model.Result{Data: data}, e
}
func (a *Agent) unpack(ctx context.Context, archive, out string, budget int64) error {
	if e := os.Mkdir(out, 0750); e != nil {
		return e
	}
	if e := os.Chown(out, 10001, 10001); e != nil {
		return e
	}
	root, e := os.OpenRoot(out)
	if e != nil {
		return e
	}
	defer root.Close()
	f, e := os.Open(archive)
	if e != nil {
		return e
	}
	defer f.Close()
	gzipReader, e := gzip.NewReader(f)
	if e != nil {
		return e
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	for count := 0; ; count++ {
		if e = ctx.Err(); e != nil {
			return e
		}
		header, e := reader.Next()
		if errors.Is(e, io.EOF) {
			_, e = io.Copy(io.Discard, gzipReader)
			return e
		}
		if e != nil {
			return e
		}
		if count >= 262144 || !safePath(header.Name) || header.Size < 0 || header.Size > budget {
			return errors.New("snapshot exceeds extraction policy")
		}
		budget -= header.Size
		if header.Typeflag == tar.TypeDir {
			if e = root.MkdirAll(header.Name, 0750); e != nil {
				return e
			}
			if e = own(root, header.Name); e != nil {
				return e
			}
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return errors.New("snapshot contains unsupported entry")
		}
		parent := filepath.Dir(header.Name)
		if e = root.MkdirAll(parent, 0750); e != nil {
			return e
		}
		if parent != "." {
			if e = own(root, parent); e != nil {
				return e
			}
		}
		dest, e := root.OpenFile(header.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
		if e != nil {
			return e
		}
		_, e = io.CopyN(dest, reader, header.Size)
		if e == nil {
			e = dest.Chown(10001, 10001)
		}
		if closeErr := dest.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			return e
		}
	}
}
func own(root *os.Root, path string) error {
	f, e := root.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Chown(10001, 10001)
}
func (a *Agent) restore(ctx context.Context, s model.Server, job, backup, expected string) (model.Result, error) {
	if !uuid.MatchString(backup) {
		return model.Result{}, errors.New("invalid snapshot")
	}
	source := a.backupPath(s.ID, backup)
	if !pathExists(source) {
		return model.Result{}, errors.New("snapshot file unavailable")
	}
	digest, _, e := digestFile(source)
	if e != nil || expected == "" || digest != expected {
		return model.Result{}, errors.New("snapshot digest verification failed")
	}
	running, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	if e = a.stop(ctx, s, false); e != nil {
		return model.Result{}, e
	}
	s.Running = s.Running || running == "running"
	snapshot, e := a.makeBackup(ctx, s, job)
	if e != nil {
		if s.Running {
			a.start(ctx, s)
		}
		return model.Result{}, e
	}
	result, e := a.replaceTree(ctx, s, job, source)
	if result.Data == nil {
		result.Data = map[string]any{}
	}
	result.Data["snapshot"] = snapshot
	return result, e
}
func (a *Agent) replaceTree(ctx context.Context, s model.Server, job, source string) (model.Result, error) {
	running, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	resume := running == "running" || s.Running
	dir := a.home(s.ID)
	old := filepath.Join(dir, "rollback-"+job)
	stage := filepath.Join(dir, "stage-"+job)
	active := a.data(s.ID)
	if e = a.stop(ctx, s, false); e != nil {
		return model.Result{}, e
	}
	if pathExists(old) {
		// An interrupted activation leaves the original tree available.
		if pathExists(active) {
			if e = os.RemoveAll(active); e != nil {
				return model.Result{State: "failed"}, e
			}
		}
		if e = os.Rename(old, active); e != nil {
			return model.Result{State: "failed"}, e
		}
	}
	os.RemoveAll(stage)
	defer os.RemoveAll(stage)
	if e = a.unpack(ctx, source, stage, s.Disk); e != nil {
		if resume {
			a.start(ctx, s)
		}
		return model.Result{}, e
	}
	if e = os.Rename(active, old); e != nil {
		return model.Result{}, e
	}
	if e = os.Rename(stage, active); e != nil {
		recovery := os.Rename(old, active)
		if recovery == nil && resume {
			recovery = a.start(ctx, s)
		}
		if recovery != nil {
			return model.Result{State: "failed"}, errors.New("restore activation and recovery both failed")
		}
		return model.Result{}, e
	}
	if resume {
		if e = a.start(ctx, s); e != nil {
			// The trial process must exit before the original tree changes back.
			if stop := a.stop(ctx, s, true); stop != nil {
				return model.Result{State: "failed"}, errors.New("trial process could not be stopped")
			}
			if e = os.RemoveAll(active); e != nil {
				return model.Result{State: "failed"}, e
			}
			if e = os.Rename(old, active); e != nil {
				return model.Result{State: "failed"}, e
			}
			if e = a.start(ctx, s); e != nil {
				return model.Result{State: "failed"}, errors.New("restored and original generations both failed to start")
			}
			return model.Result{State: "running"}, errors.New("restored generation failed readiness; original restored")
		}
	}
	os.RemoveAll(old)
	state := "stopped"
	if resume {
		state = "running"
	}
	return model.Result{State: state, Data: map[string]any{"restoredAt": time.Now().UTC()}}, nil
}
func (a *Agent) clone(ctx context.Context, target model.Server, id, source string) (model.Result, error) {
	if !uuid.MatchString(source) || source == target.ID {
		return model.Result{}, errors.New("invalid clone source")
	}
	// Serialize the source briefly without waiting while holding the target lock.
	a.mu.Lock()
	lock := a.locks[source]
	a.mu.Unlock()
	if lock == nil {
		unlock := a.lock(source)
		unlock()
		a.mu.Lock()
		lock = a.locks[source]
		a.mu.Unlock()
	}
	if !lock.TryLock() {
		return model.Result{}, errors.New("source has a concurrent mutation; retry the clone")
	}
	defer lock.Unlock()
	state, e := a.inspect(ctx, source)
	if e != nil {
		return model.Result{}, e
	}
	if state == "running" {
		return model.Result{}, errors.New("stop the source before cloning")
	}
	if e = a.readyStorage(ctx, target, a.home(target.ID)); e != nil {
		return model.Result{}, e
	}
	sourceServer := target
	sourceServer.ID = source
	if _, e = a.makeBackup(ctx, sourceServer, id); e != nil {
		return model.Result{}, e
	}
	defer os.Remove(a.backupPath(source, id))
	result, e := a.replaceTree(ctx, target, id, a.backupPath(source, id))
	if e != nil {
		return result, e
	}
	return a.provision(ctx, target, a.home(target.ID))
}
