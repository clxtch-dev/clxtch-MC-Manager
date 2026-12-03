// Copyright (c) 2026 clxtch.dev
package agent

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func (a *Agent) reconcile(id string) (model.Result, error) {
	root, e := os.OpenRoot(a.data(id))
	if e != nil {
		return model.Result{}, e
	}
	defer root.Close()
	found := make([]map[string]any, 0)
	for _, folder := range []string{"mods", "plugins"} {
		if e = filePath(root, folder, false); e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return model.Result{}, e
		}
		files, e := fs.ReadDir(root.FS(), folder)
		if e != nil {
			return model.Result{}, e
		}
		slices.SortFunc(files, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
		for _, entry := range files {
			relative := path.Join(folder, entry.Name())
			if !strings.HasSuffix(strings.ToLower(relative), ".jar") || filePath(root, relative, false) != nil {
				continue
			}
			info, e := root.Stat(relative)
			if e != nil || !info.Mode().IsRegular() || info.Size() > 512<<20 {
				continue
			}
			file, e := root.Open(relative)
			if e != nil {
				continue
			}
			hashes, e := measureReader(file)
			file.Close()
			if e != nil {
				return model.Result{}, e
			}
			kind := "mod"
			if folder == "plugins" {
				kind = "plugin"
			}
			found = append(found, map[string]any{"path": relative, "kind": kind, "sha512": hashes.Strong, "sha1": hashes.Legacy, "bytes": hashes.Size})
			if len(found) >= 100 {
				return model.Result{Data: map[string]any{"files": found, "truncated": true}}, nil
			}
		}
	}
	return model.Result{Data: map[string]any{"files": found}}, nil
}
