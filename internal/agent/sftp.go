// Copyright (c) 2026 clxtch.dev
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type sftpAccess struct {
	Info       model.SFTPIdentity
	config     *ssh.ServerConfig
	grants     map[string]model.SFTPGrant
	validUntil time.Time
	guard      sync.RWMutex
	limit      chan struct{}
	hashing    chan struct{}
}

func (a *Agent) ServeSFTP(ctx context.Context, listen, host, keyFile string) error {
	if host == "" || strings.ContainsAny(host, "\x00\r\n ") {
		return errors.New("invalid advertised SFTP hostname")
	}
	secret, e := os.ReadFile(keyFile)
	if e != nil {
		return e
	}
	key, e := ssh.ParsePrivateKey(secret)
	if e != nil {
		return e
	}
	listener, e := net.Listen("tcp", listen)
	if e != nil {
		return e
	}
	_, port, e := net.SplitHostPort(listener.Addr().String())
	if e != nil {
		listener.Close()
		return e
	}
	n, e := strconv.Atoi(port)
	if e != nil {
		listener.Close()
		return e
	}
	access := &sftpAccess{Info: model.SFTPIdentity{Host: host, Port: n, HostKeyFingerprint: ssh.FingerprintSHA256(key.PublicKey())},
		grants: map[string]model.SFTPGrant{}, limit: make(chan struct{}, 24), hashing: make(chan struct{}, 2)}
	access.config = &ssh.ServerConfig{MaxAuthTries: 4,
		PasswordCallback: func(conn ssh.ConnMetadata, secret []byte) (*ssh.Permissions, error) {
			grant, ok := access.allowed(conn.User())
			if !ok || grant.PasswordHash == nil {
				return nil, errors.New("credential rejected")
			}
			select {
			case access.hashing <- struct{}{}:
				defer func() { <-access.hashing }()
			default:
				return nil, errors.New("credential rejected")
			}
			if !auth.Verify(*grant.PasswordHash, string(secret)) {
				return nil, errors.New("credential rejected")
			}
			return &ssh.Permissions{}, nil
		},
		PublicKeyCallback: func(conn ssh.ConnMetadata, provided ssh.PublicKey) (*ssh.Permissions, error) {
			grant, ok := access.allowed(conn.User())
			if !ok || grant.PublicKey == nil {
				return nil, errors.New("credential rejected")
			}
			expected, _, _, _, e := ssh.ParseAuthorizedKey([]byte(*grant.PublicKey))
			if e != nil || !bytes.Equal(expected.Marshal(), provided.Marshal()) {
				return nil, errors.New("credential rejected")
			}
			return &ssh.Permissions{}, nil
		}}
	access.config.AddHostKey(key)
	a.sftp = access
	go func() { <-ctx.Done(); listener.Close() }()
	go func() {
		for {
			client, e := listener.Accept()
			if e != nil {
				return
			}
			select {
			case access.limit <- struct{}{}:
				go func() { defer func() { <-access.limit }(); a.handleSFTP(ctx, client, access) }()
			default:
				client.Close()
			}
		}
	}()
	return nil
}
func (a *Agent) handleSFTP(ctx context.Context, client net.Conn, access *sftpAccess) {
	defer client.Close()
	client.SetDeadline(time.Now().Add(20 * time.Second))
	session, channels, requests, e := ssh.NewServerConn(client, access.config)
	if e != nil {
		return
	}
	defer session.Close()
	client.SetDeadline(time.Now().Add(20 * time.Minute))
	go ssh.DiscardRequests(requests)
	target, ok := access.allowed(session.User())
	if !ok {
		return
	}
	for channel := range channels {
		if channel.ChannelType() != "session" {
			channel.Reject(ssh.UnknownChannelType, "only SFTP is enabled")
			continue
		}
		stream, subrequests, e := channel.Accept()
		if e != nil {
			return
		}
		defer stream.Close()
		for request := range subrequests {
			var args struct{ Service string }
			if request.Type != "subsystem" || ssh.Unmarshal(request.Payload, &args) != nil || args.Service != "sftp" {
				request.Reply(false, nil)
				continue
			}
			request.Reply(true, nil)
			go ssh.DiscardRequests(subrequests)
			current := sftpFiles{agent: a, access: access, username: session.User(), server: target.ServerID, session: ctx}
			service := sftp.NewRequestServer(stream, sftp.Handlers{FileGet: current, FilePut: current, FileCmd: current, FileList: current})
			defer service.Close()
			service.Serve()
			return
		}
	}
}
func (s *sftpAccess) allowed(name string) (model.SFTPGrant, bool) {
	key, valid := strings.CutPrefix(name, "clxtch-")
	if !valid || !uuid.MatchString(key) {
		return model.SFTPGrant{}, false
	}
	s.guard.RLock()
	defer s.guard.RUnlock()
	grant, ok := s.grants[key]
	return grant, ok && time.Now().Before(s.validUntil) && time.Now().Before(grant.ExpiresAt)
}
func (a *Agent) updateSFTP(w http.ResponseWriter, r *http.Request) {
	if a.sftp == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	var grants []model.SFTPGrant
	if json.NewDecoder(r.Body).Decode(&grants) != nil || len(grants) > 2000 {
		http.Error(w, "invalid credential set", 400)
		return
	}
	accepted := make(map[string]model.SFTPGrant, len(grants))
	for _, g := range grants {
		if !uuid.MatchString(g.ID) || !uuid.MatchString(g.ServerID) || (g.PublicKey == nil) == (g.PasswordHash == nil) || g.ExpiresAt.After(time.Now().Add(25*time.Hour)) {
			http.Error(w, "invalid credential", 400)
			return
		}
		if g.ExpiresAt.After(time.Now()) {
			accepted[g.ID] = g
		}
	}
	a.sftp.guard.Lock()
	a.sftp.grants = accepted
	a.sftp.validUntil = time.Now().Add(30 * time.Second)
	a.sftp.guard.Unlock()
	w.WriteHeader(204)
}

type sftpFiles struct {
	agent            *Agent
	access           *sftpAccess
	username, server string
	session          context.Context
}

func (s sftpFiles) authorized(write bool) error {
	grant, ok := s.access.allowed(s.username)
	if !ok || grant.ServerID != s.server || write && !grant.Writable {
		return os.ErrPermission
	}
	return nil
}
func sftpPath(input string) string          { return strings.TrimPrefix(input, "/") }
func (s sftpFiles) root() (*os.Root, error) { return os.OpenRoot(s.agent.data(s.server)) }
func (s sftpFiles) stopped(ctx context.Context) error {
	check, done := context.WithTimeout(ctx, 3*time.Second)
	defer done()
	state, e := s.agent.inspect(check, s.server)
	if e != nil || state == "running" || state == "paused" || state == "restarting" {
		return os.ErrPermission
	}
	return nil
}

type sftpHandle struct {
	owner      sftpFiles
	file       *os.File
	generation os.FileInfo
}

func (f *sftpHandle) current(write bool) error {
	if e := f.owner.authorized(write); e != nil {
		return e
	}
	generation, e := os.Stat(f.owner.agent.data(f.owner.server))
	if e != nil || !os.SameFile(f.generation, generation) {
		return os.ErrPermission
	}
	return nil
}
func (f *sftpHandle) ReadAt(p []byte, offset int64) (int, error) {
	if e := f.current(false); e != nil {
		return 0, e
	}
	return f.file.ReadAt(p, offset)
}
func (f *sftpHandle) WriteAt(p []byte, offset int64) (int, error) {
	unlock := f.owner.agent.lock(f.owner.server)
	defer unlock()
	if e := f.current(true); e != nil {
		return 0, e
	}
	if e := f.owner.stopped(f.owner.session); e != nil {
		return 0, e
	}
	return f.file.WriteAt(p, offset)
}
func (f *sftpHandle) Close() error { return f.file.Close() }
func (s sftpFiles) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	if e := s.authorized(false); e != nil {
		return nil, e
	}
	root, e := s.root()
	if e != nil {
		return nil, e
	}
	defer root.Close()
	relative := sftpPath(r.Filepath)
	if protected(relative) {
		return nil, os.ErrPermission
	}
	if e = filePath(root, relative, false); e != nil {
		return nil, e
	}
	file, e := root.Open(relative)
	if e != nil {
		return nil, e
	}
	info, e := file.Stat()
	if e != nil || !info.Mode().IsRegular() || sensitiveAlias(root, file) {
		file.Close()
		return nil, os.ErrPermission
	}
	gen, e := root.Stat(".")
	if e != nil {
		file.Close()
		return nil, e
	}
	return &sftpHandle{owner: s, file: file, generation: gen}, nil
}
func (s sftpFiles) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if e := s.authorized(true); e != nil {
		return nil, e
	}
	unlock := s.agent.lock(s.server)
	defer unlock()
	if e := s.stopped(r.Context()); e != nil {
		return nil, e
	}
	root, e := s.root()
	if e != nil {
		return nil, e
	}
	defer root.Close()
	relative := sftpPath(r.Filepath)
	flags := r.Pflags()
	if protected(relative) || flags.Read || flags.Append {
		return nil, os.ErrPermission
	}
	if e = filePath(root, relative, flags.Creat); e != nil {
		return nil, e
	}
	if old, e := root.Open(relative); e == nil {
		bad := sensitiveAlias(root, old)
		old.Close()
		if bad {
			return nil, os.ErrPermission
		}
	}
	options := os.O_WRONLY
	if flags.Creat {
		options |= os.O_CREATE
	}
	if flags.Trunc {
		options |= os.O_TRUNC
	}
	if flags.Excl {
		options |= os.O_EXCL
	}
	file, e := root.OpenFile(relative, options, 0640)
	if e != nil {
		return nil, e
	}
	if e = file.Chown(10001, 10001); e != nil {
		file.Close()
		return nil, e
	}
	gen, e := root.Stat(".")
	if e != nil {
		file.Close()
		return nil, e
	}
	return &sftpHandle{owner: s, file: file, generation: gen}, nil
}
func (s sftpFiles) Filecmd(r *sftp.Request) error {
	if e := s.authorized(true); e != nil {
		return e
	}
	unlock := s.agent.lock(s.server)
	defer unlock()
	if e := s.stopped(r.Context()); e != nil {
		return e
	}
	relative, to := sftpPath(r.Filepath), sftpPath(r.Target)
	root, e := s.root()
	if e != nil {
		return e
	}
	defer root.Close()
	if protected(relative) || protected(to) {
		return os.ErrPermission
	}
	if e = filePath(root, relative, r.Method == "Mkdir"); e != nil {
		return e
	}
	switch r.Method {
	case "Mkdir":
		if e = root.Mkdir(relative, 0750); e != nil {
			return e
		}
		return own(root, relative)
	case "Remove", "Rmdir":
		return root.Remove(relative)
	case "Rename":
		if e = filePath(root, to, true); e != nil {
			return e
		}
		if _, e = root.Lstat(to); !errors.Is(e, os.ErrNotExist) {
			return os.ErrExist
		}
		return root.Rename(relative, to)
	}
	return fmt.Errorf("unsupported SFTP operation")
}

type sftpFileList []os.FileInfo

func (l sftpFileList) ListAt(dst []os.FileInfo, offset int64) (int, error) {
	if offset < 0 || offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(dst, l[offset:])
	if n < len(dst) {
		return n, io.EOF
	}
	return n, nil
}
func (s sftpFiles) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if e := s.authorized(false); e != nil {
		return nil, e
	}
	relative := sftpPath(r.Filepath)
	root, e := s.root()
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if relative == "" {
		relative = "."
	} else if e = filePath(root, relative, false); e != nil {
		return nil, e
	}
	if protected(relative) {
		return nil, os.ErrPermission
	}
	switch r.Method {
	case "List":
		handle, e := root.Open(relative)
		if e != nil {
			return nil, e
		}
		defer handle.Close()
		entries, e := handle.ReadDir(32769)
		if len(entries) > 32768 {
			return nil, os.ErrPermission
		}
		if e != nil && !errors.Is(e, io.EOF) {
			return nil, e
		}
		output := make(sftpFileList, 0, len(entries))
		for _, entry := range entries {
			if protected(path.Join(relative, entry.Name())) || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			if info, err := entry.Info(); err == nil {
				output = append(output, info)
			}
		}
		return output, nil
	case "Stat", "Lstat":
		info, e := root.Lstat(relative)
		if e != nil {
			return nil, e
		}
		return sftpFileList{info}, nil
	}
	return nil, os.ErrPermission
}
