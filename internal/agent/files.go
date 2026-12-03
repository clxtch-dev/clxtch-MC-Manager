// Copyright (c) 2026 clxtch.dev
package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func safePath(p string) bool {
	if p == "" || len(p) > 1024 || strings.ContainsAny(p, "\\:") || strings.HasPrefix(p, "/") {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
func filePath(root *os.Root, p string, mayCreate bool) error {
	if !safePath(p) {
		return errors.New("invalid path")
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		info, e := root.Lstat(strings.Join(parts[:i+1], "/"))
		if errors.Is(e, os.ErrNotExist) && mayCreate && i == len(parts)-1 {
			return nil
		}
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("links and special files are unsupported")
		}
		if i < len(parts)-1 && !info.IsDir() {
			return errors.New("parent is not a directory")
		}
	}
	return nil
}

func protected(p string) bool {
	key := strings.ToLower(strings.Split(p, "/")[0])
	switch key {
	case "server.jar", "server.properties", "eula.txt", launcherFile:
		return true
	}
	return false
}
func fileInfo(path string, info os.FileInfo) map[string]any {
	kind := "other"
	if info.IsDir() {
		kind = "directory"
	} else if info.Mode().IsRegular() {
		kind = "file"
	} else if info.Mode()&os.ModeSymlink != 0 {
		kind = "symlink"
	}
	return map[string]any{"path": path, "kind": kind, "bytes": strconv.FormatInt(info.Size(), 10),
		"modifiedAt": info.ModTime().UTC(), "mode": fmt.Sprintf("%04o", info.Mode().Perm())}
}

func (a *Agent) listFiles(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	root, e := os.OpenRoot(a.data(id))
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	dir := r.URL.Query().Get("directory")
	prefix := ""
	if dir == "" {
		dir = "."
	} else {
		if filePath(root, dir, false) != nil {
			http.NotFound(w, r)
			return
		}
		prefix = dir + "/"
	}
	f, e := root.Open(dir)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	children, e := f.ReadDir(65537)
	if e != nil && !errors.Is(e, io.EOF) {
		http.Error(w, "cannot list directory", 503)
		return
	}
	if len(children) > 65536 {
		http.Error(w, "directory exceeds list limit", 413)
		return
	}
	sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
	after := r.URL.Query().Get("after")
	limit, e := strconv.Atoi(r.URL.Query().Get("limit"))
	if e != nil || limit < 1 || limit > 101 {
		limit = 101
	}
	items := make([]map[string]any, 0, limit)
	for _, child := range children {
		p := prefix + child.Name()
		if p <= after || !safePath(p) {
			continue
		}
		info, e := root.Lstat(p)
		if e != nil {
			continue
		}
		items = append(items, fileInfo(p, info))
		if len(items) == limit {
			break
		}
	}
	writeJSON(w, 200, items)
}
func redactProperties(data []byte) []byte {
	lines := strings.Split(string(data), "\n")
	kept := lines[:0]
	for _, line := range lines {
		text := strings.TrimSpace(line)
		if !strings.HasPrefix(text, "rcon.password=") && !strings.HasPrefix(text, "management-server-secret=") &&
			!strings.HasPrefix(text, "management-server-tls-keystore-password=") {
			kept = append(kept, line)
		}
	}
	return []byte(strings.Join(kept, "\n"))
}
func sensitiveAlias(root *os.Root, f *os.File) bool {
	info, e := f.Stat()
	if e != nil {
		return true
	}
	original, e := root.Stat("server.properties")
	return e == nil && os.SameFile(info, original)
}
func readContents(root *os.Root, p string, limit int64) ([]byte, error) {
	if e := filePath(root, p, false); e != nil {
		return nil, e
	}
	f, e := root.Open(p)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil {
		return nil, e
	}
	if int64(len(data)) > limit {
		return nil, errors.New("file exceeds transfer limit")
	}
	if sensitiveAlias(root, f) {
		if p != "server.properties" {
			return nil, errors.New("protected file alias")
		}
		data = redactProperties(data)
	}
	return data, nil
}
func etag(data []byte) string { return fmt.Sprintf("\"%x\"", sha256.Sum256(data)) }
func (a *Agent) readFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	root, e := os.OpenRoot(a.data(id))
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	data, e := readContents(root, r.URL.Query().Get("path"), 24<<20)
	if e != nil {
		http.Error(w, "file unavailable", 404)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", etag(data))
	w.Write(data)
}

func writeRoot(root *os.Root, p string, reader io.Reader, max int64) error {
	temp := path.Join(path.Dir(p), ".clxtch-"+model.ID())
	f, e := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if e != nil {
		return e
	}
	defer root.Remove(temp)
	defer f.Close()
	n, e := io.Copy(f, io.LimitReader(reader, max+1))
	if e != nil {
		return e
	}
	if n > max {
		return errors.New("write exceeds limit")
	}
	if e = f.Chown(10001, 10001); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return root.Rename(temp, p)
}
func (a *Agent) writeFile(ctx context.Context, s model.Server, p, encoded, condition string, create bool) (model.Result, error) {
	state, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	if state == "running" {
		return model.Result{}, errors.New("stop the server to mutate files")
	}
	root, e := os.OpenRoot(a.data(s.ID))
	if e != nil {
		return model.Result{}, e
	}
	defer root.Close()
	if p == "server.jar" || p == "eula.txt" {
		return model.Result{}, errors.New("manager-owned path")
	}
	if e = filePath(root, p, create); e != nil {
		return model.Result{}, e
	}
	if create {
		if _, e = root.Lstat(p); !errors.Is(e, os.ErrNotExist) {
			return model.Result{}, errors.New("destination already exists")
		}
	} else {
		data, e := readContents(root, p, 24<<20)
		if e != nil || etag(data) != condition {
			return model.Result{}, errors.New("file changed since the last read")
		}
	}
	data, e := base64.StdEncoding.DecodeString(encoded)
	if e != nil {
		return model.Result{}, errors.New("invalid file payload")
	}
	if p == "server.properties" {
		// Accept ordinary key=value lines only so the stored RCON settings cannot be overridden
		// through alternative Java-properties separators, escapes, or continuation lines.
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, _, ok := strings.Cut(line, "=")
			if !ok || strings.ContainsAny(key, "\\: \t") || strings.HasSuffix(line, "\\") {
				return model.Result{}, errors.New("use unescaped key=value properties")
			}
		}
	}
	if e = writeRoot(root, p, bytes.NewReader(data), 24<<20); e != nil {
		return model.Result{}, e
	}
	if p == "server.properties" {
		if e = a.properties(s); e != nil {
			return model.Result{}, e
		}
	}
	info, e := root.Lstat(p)
	if e != nil {
		return model.Result{}, e
	}
	visible, e := readContents(root, p, 24<<20)
	if e != nil {
		return model.Result{}, e
	}
	return model.Result{Data: map[string]any{"file": fileInfo(p, info), "etag": etag(visible)}}, nil
}

type fileAction struct {
	Action, Path, Destination, Mode, Format string
	Paths                                   []string
}

func (a *Agent) fileActions(ctx context.Context, s model.Server, payload []byte) (model.Result, error) {
	state, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	if state == "running" {
		return model.Result{}, errors.New("stop the server to mutate files")
	}
	root, e := os.OpenRoot(a.data(s.ID))
	if e != nil {
		return model.Result{}, e
	}
	defer root.Close()
	var request struct{ Actions []fileAction }
	if json.Unmarshal(payload, &request) != nil || len(request.Actions) < 1 || len(request.Actions) > 100 {
		return model.Result{}, errors.New("invalid file actions")
	}
	results := make([]map[string]any, 0, len(request.Actions))
	for _, op := range request.Actions {
		result := map[string]any{"path": op.Path, "action": op.Action, "status": "succeeded"}
		if e = applyFileAction(root, op, min(4<<30, s.Disk)); e != nil {
			result["status"] = "failed"
			result["detail"] = e.Error()
		}
		results = append(results, result)
	}
	return model.Result{Data: map[string]any{"actions": results}}, nil
}
func applyFileAction(root *os.Root, op fileAction, budget int64) error {
	if protected(op.Path) || protected(op.Destination) {
		return errors.New("manager-owned path")
	}
	if e := filePath(root, op.Path, op.Action == "mkdir" || op.Action == "archive"); e != nil {
		return e
	}
	switch op.Action {
	case "mkdir":
		if e := root.Mkdir(op.Path, 0750); e != nil {
			return e
		}
		return own(root, op.Path)
	case "move":
		if e := filePath(root, op.Destination, true); e != nil {
			return e
		}
		if _, e := root.Lstat(op.Destination); !errors.Is(e, os.ErrNotExist) {
			return errors.New("destination already exists")
		}
		return root.Rename(op.Path, op.Destination)
	case "delete":
		return root.RemoveAll(op.Path)
	case "chmod":
		mode, e := strconv.ParseUint(op.Mode, 8, 9)
		if e != nil || mode&0007 != 0 {
			return errors.New("mode must be octal without world access")
		}
		return root.Chmod(op.Path, os.FileMode(mode))
	case "archive":
		return archiveFiles(root, op)
	case "extract":
		if e := filePath(root, op.Destination, true); e != nil {
			return e
		}
		if _, e := root.Lstat(op.Destination); !errors.Is(e, os.ErrNotExist) {
			return errors.New("extraction needs a new directory")
		}
		stage := path.Join(path.Dir(op.Destination), ".clxtch-"+model.ID())
		if e := root.Mkdir(stage, 0750); e != nil {
			return e
		}
		defer root.RemoveAll(stage)
		target, e := root.OpenRoot(stage)
		if e != nil {
			return e
		}
		e = extractFiles(root, op.Path, target, budget)
		target.Close()
		if e != nil {
			return e
		}
		if e = own(root, stage); e != nil {
			return e
		}
		return root.Rename(stage, op.Destination)
	}
	return errors.New("unsupported file action")
}

func archiveFiles(root *os.Root, op fileAction) error {
	if len(op.Paths) < 1 || len(op.Paths) > 100 {
		return errors.New("archive requires 1 to 100 regular files")
	}
	if _, e := root.Lstat(op.Path); !errors.Is(e, os.ErrNotExist) {
		return errors.New("archive destination already exists")
	}
	stage := path.Join(path.Dir(op.Path), ".clxtch-"+model.ID())
	f, e := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if e != nil {
		return e
	}
	defer f.Close()
	defer root.Remove(stage)
	var add func(string, *os.File, os.FileInfo) error
	var finish func() error
	switch op.Format {
	case "zip":
		writer := zip.NewWriter(f)
		add = func(p string, input *os.File, info os.FileInfo) error {
			dst, e := writer.Create(p)
			if e != nil {
				return e
			}
			_, e = io.CopyN(dst, input, info.Size())
			return e
		}
		finish = writer.Close
	case "tar.gz":
		compressed := gzip.NewWriter(f)
		writer := tar.NewWriter(compressed)
		add = func(p string, input *os.File, info os.FileInfo) error {
			header, e := tar.FileInfoHeader(info, "")
			if e != nil {
				return e
			}
			header.Name = p
			if e = writer.WriteHeader(header); e != nil {
				return e
			}
			_, e = io.CopyN(writer, input, info.Size())
			return e
		}
		finish = func() error {
			if e := writer.Close(); e != nil {
				return e
			}
			return compressed.Close()
		}
	default:
		return errors.New("invalid archive format")
	}
	for _, p := range op.Paths {
		if protected(p) || filePath(root, p, false) != nil {
			return errors.New("invalid archive entry")
		}
		input, e := root.Open(p)
		if e != nil {
			return e
		}
		info, e := input.Stat()
		if e == nil && info.Mode().IsRegular() && !sensitiveAlias(root, input) {
			e = add(p, input, info)
		} else {
			e = errors.New("archive entries must be regular files")
		}
		input.Close()
		if e != nil {
			return e
		}
	}
	if e = finish(); e != nil {
		return e
	}
	if e = f.Chown(10001, 10001); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return root.Rename(stage, op.Path)
}

func extractFiles(root *os.Root, filename string, target *os.Root, budget int64) error {
	input, e := root.Open(filename)
	if e != nil {
		return e
	}
	defer input.Close()
	info, e := input.Stat()
	if e != nil || !info.Mode().IsRegular() || sensitiveAlias(root, input) {
		return errors.New("archive must be a regular file")
	}
	budget = min(budget, info.Size()*200+1<<20)
	count := 0
	seen := map[string]bool{}
	add := func(p string, isDir bool, size int64, data io.Reader) error {
		p = strings.TrimSuffix(p, "/")
		count++
		if !safePath(p) || seen[p] || protected(p) || count > 32768 || size < 0 || size > budget {
			return errors.New("archive exceeds extraction policy")
		}
		seen[p] = true
		budget -= size
		if isDir {
			return mkdirOwned(target, p)
		}
		if e := mkdirOwned(target, path.Dir(p)); e != nil {
			return e
		}
		if _, e := target.Lstat(p); !errors.Is(e, os.ErrNotExist) {
			return errors.New("duplicate archive path")
		}
		return writeRoot(target, p, io.LimitReader(data, size), size)
	}
	if strings.HasSuffix(strings.ToLower(filename), ".zip") {
		zr, e := zip.NewReader(input, info.Size())
		if e != nil {
			return e
		}
		for _, file := range zr.File {
			if !file.Mode().IsRegular() && !file.FileInfo().IsDir() {
				return errors.New("archive has unsupported entry")
			}
			if file.UncompressedSize64 > uint64(budget) {
				return errors.New("archive exceeds extraction budget")
			}
			reader, e := file.Open()
			if e != nil {
				return e
			}
			e = add(file.Name, file.FileInfo().IsDir(), int64(file.UncompressedSize64), reader)
			if e == nil {
				_, e = io.Copy(io.Discard, io.LimitReader(reader, 1))
			}
			reader.Close()
			if e != nil {
				return e
			}
		}
		return nil
	}
	if !strings.HasSuffix(strings.ToLower(filename), ".tar.gz") {
		return errors.New("supported formats are zip and tar.gz")
	}
	gz, e := gzip.NewReader(input)
	if e != nil {
		return e
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, e := tr.Next()
		if errors.Is(e, io.EOF) {
			_, e = io.Copy(io.Discard, io.LimitReader(gz, 1<<20))
			return e
		}
		if e != nil {
			return e
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir {
			return errors.New("archive has unsupported entry")
		}
		if e = add(header.Name, header.Typeflag == tar.TypeDir, header.Size, tr); e != nil {
			return e
		}
	}
}
func mkdirOwned(root *os.Root, dir string) error {
	if dir == "." {
		return nil
	}
	parts := strings.Split(dir, "/")
	for i := range parts {
		entry := strings.Join(parts[:i+1], "/")
		if e := root.Mkdir(entry, 0750); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		if e := own(root, entry); e != nil {
			return e
		}
	}
	return nil
}

var _ = filepath.Separator
