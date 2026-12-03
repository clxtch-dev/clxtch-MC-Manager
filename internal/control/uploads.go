// Copyright (c) 2026 clxtch.dev
package control

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func (s *Control) uploadContent(w http.ResponseWriter, r *http.Request) {
	if s.UploadDir == "" {
		problem(w, r, 503, "TEMPORARY_UNAVAILABLE", "Upload storage is unavailable.")
		return
	}
	defer r.Body.Close()
	r.Body = http.MaxBytesReader(w, r.Body, 24<<20)
	data, e := io.ReadAll(r.Body)
	if e != nil {
		problem(w, r, 413, "LIMIT_EXCEEDED", "Artifact exceeds the 24 MiB upload limit.")
		return
	}
	if _, e = zip.NewReader(bytes.NewReader(data), int64(len(data))); e != nil {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || len(data) > 1<<20 || cfg.Width != 64 || cfg.Height != 64 {
			problem(w, r, 422, "VALIDATION_FAILED", "Provide a valid JAR, ZIP archive or 64×64 PNG.")
			return
		}
		if _, err = png.Decode(bytes.NewReader(data)); err != nil {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid PNG image.")
			return
		}
	}
	strong := sha512.Sum512(data)
	legacy := sha1.Sum(data)
	name := hex.EncodeToString(strong[:])
	target := filepath.Join(s.UploadDir, name)
	f, e := os.CreateTemp(s.UploadDir, ".upload-*")
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer f.Close()
	defer os.Remove(f.Name())
	if _, e = f.Write(data); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = f.Sync(); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = f.Close(); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = os.Rename(f.Name(), target); e != nil {
		if existing, read := os.ReadFile(target); read != nil || sha512.Sum512(existing) != strong {
			s.fail(w, r, e)
			return
		}
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	id := r.PathValue("serverId")
	p := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.artifacts(digest,legacy_digest,bytes,storage_key) VALUES($1,$2,$3,$4)
 ON CONFLICT(digest) DO NOTHING`, strong[:], legacy[:], len(data), "upload/"+name); e != nil {
		s.fail(w, r, e)
		return
	}
	var upload string
	var expiry time.Time
	e = tx.QueryRow(ctx, `INSERT INTO clxtch.uploads(server_id,user_id,digest,expires_at) VALUES($1,$2,$3,now()+interval '1 hour')
 RETURNING id::text,expires_at`, id, p.ID, strong[:]).Scan(&upload, &expiry)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 201, map[string]any{"id": upload, "sha512": name, "bytes": strconv.Itoa(len(data)), "expiresAt": expiry})
}

func (s *Control) uploaded(ctx context.Context, v model.Server, job model.Job, in installRequest) (string, string, error) {
	if s.UploadDir == "" || job.ActorID == nil || !uuid.MatchString(in.UploadID) {
		return "", "", errors.New("invalid upload reference")
	}
	var digest string
	e := s.Store.DB.QueryRow(ctx, `SELECT encode(u.digest,'hex') FROM clxtch.uploads u
 WHERE u.id=$1 AND u.server_id=$2 AND u.user_id=$3 AND (u.expires_at>now() OR u.consumed_at IS NOT NULL)
 AND (u.consumed_at IS NULL OR EXISTS(SELECT 1 FROM clxtch.jobs j WHERE j.id=$4 AND j.payload->>'UploadID'=u.id::text
 AND j.created_at=u.consumed_at))`, in.UploadID, v.ID, *job.ActorID, job.ID).Scan(&digest)
	if e != nil || !sha512Pattern.MatchString(digest) {
		return "", "", errors.New("upload is expired, consumed, or unavailable")
	}
	b, e := os.ReadFile(filepath.Join(s.UploadDir, digest))
	if e != nil || len(b) > 24<<20 {
		return "", "", errors.New("upload file unavailable")
	}
	h := sha512.Sum512(b)
	if hex.EncodeToString(h[:]) != digest {
		return "", "", errors.New("upload digest mismatch")
	}
	tag, e := s.Store.DB.Exec(ctx, `UPDATE clxtch.uploads SET consumed_at=$2 WHERE id=$1 AND
 (consumed_at=$2 OR (consumed_at IS NULL AND expires_at>now()))`, in.UploadID, job.Created)
	if e != nil || tag.RowsAffected() != 1 {
		return "", "", errors.New("upload cannot be consumed")
	}
	return digest, base64.StdEncoding.EncodeToString(b), nil
}
