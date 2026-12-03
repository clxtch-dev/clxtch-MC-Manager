// Copyright (c) 2026 clxtch.dev
package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var uuid = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")
var sha512Pattern = regexp.MustCompile("^[a-f0-9]{128}$")

type Control struct {
	Store        *store.Store
	Key          []byte
	Origin       string
	LocalPreview bool
	previewHost  string
	WebDir       string
	Client       *http.Client
	Nodes        map[string]string
	Starter      *StarterConfig
	Catalog      *http.Client
	SecretKey    []byte
	UploadDir    string
	dummyHash    string
	hashSlots    chan struct{}
	streamSlots  chan struct{}
	hubMu        sync.Mutex
	hubs         map[string]*consoleHub
}

func (s *Control) Initialize() error {
	origin, e := url.Parse(s.Origin)
	if e != nil || origin.Host == "" || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || origin.User != nil {
		return errors.New("CLXTCH_ORIGIN must be an origin without a path, query or fragment")
	}
	if s.LocalPreview {
		port, err := strconv.Atoi(origin.Port())
		if err != nil || port < 1 || port > 65535 || s.Origin != "http://localhost:"+strconv.Itoa(port) {
			return errors.New("local preview requires an explicit http://localhost port")
		}
		s.previewHost = origin.Host
	} else if origin.Scheme != "https" {
		return errors.New("CLXTCH_ORIGIN must use HTTPS")
	}
	if len(s.Key) != 32 {
		return errors.New("CLXTCH_SESSION_KEY must decode to 32 bytes")
	}
	for id, address := range s.Nodes {
		u, e := url.Parse(address)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || !uuid.MatchString(id) {
			return errors.New("invalid configured agent URL or node ID")
		}
	}
	if err := s.validateStarter(); err != nil {
		return err
	}
	s.dummyHash, _ = auth.Hash(auth.Token())
	s.hashSlots = make(chan struct{}, 4)
	s.streamSlots = make(chan struct{}, 128)
	if s.Catalog == nil {
		s.Catalog = catalog.NewClient()
	}
	return nil
}
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code, "detail": detail, "requestId": w.Header().Get("X-Request-ID")})
}
func (s *Control) fail(w http.ResponseWriter, r *http.Request, e error) {
	var pg *pgconn.PgError
	switch {
	case errors.Is(e, pgx.ErrNoRows):
		problem(w, r, 404, "NOT_FOUND", "Resource not found.")
	case errors.Is(e, store.ErrConflict):
		problem(w, r, 409, "CONFLICT", e.Error())
	case errors.Is(e, store.ErrCapacity):
		problem(w, r, 409, "NODE_CAPACITY", e.Error())
	case errors.As(e, &pg) && (pg.Code == "23505" || pg.Code == "23503" || pg.Code == "23514"):
		problem(w, r, 409, "CONFLICT", "The request conflicts with a resource constraint.")
	default:
		log.Printf("request %s failed: %T", w.Header().Get("X-Request-ID"), e)
		problem(w, r, 503, "TEMPORARY_UNAVAILABLE", "This operation is temporarily unavailable.")
	}
}
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid request body.")
		return false
	}
	var extra any
	if e := d.Decode(&extra); !errors.Is(e, io.EOF) {
		problem(w, r, 422, "VALIDATION_FAILED", "Expected one JSON value.")
		return false
	}
	return true
}
func (s *Control) Handler() http.Handler {
	mux := http.NewServeMux()
	add := func(route, permission string, method http.HandlerFunc) {
		mux.HandleFunc(route, s.guarded(permission, method))
	}
	addServer := func(method, path, permission string, fn http.HandlerFunc) {
		add(method+" /api/v1/servers/{serverId}"+path, permission, fn)
	}
	mux.HandleFunc("GET /api/v1/health/live", func(w http.ResponseWriter, r *http.Request) { jsonResponse(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /api/v1/health/ready", func(w http.ResponseWriter, r *http.Request) {
		if e := s.Store.DB.Ping(r.Context()); e != nil {
			s.fail(w, r, e)
			return
		}
		jsonResponse(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/v1/session", s.login)
	mux.HandleFunc("POST /api/v1/session/refresh", s.refresh)
	mux.HandleFunc("DELETE /api/v1/session", s.refresh)
	add("GET /api/v1/session", "browser", func(w http.ResponseWriter, r *http.Request) { p := who(r); sessionResponse(w, p, s.csrf(p.Session)) })
	add("GET /api/v1/nodes", "platform-admin", s.nodes)
	add("POST /api/v1/nodes", "platform-admin", s.registerNode)
	add("PATCH /api/v1/nodes/{nodeId}", "platform-admin", s.patchNode)
	add("GET /api/v1/servers", "authenticated", s.servers)
	add("POST /api/v1/servers", "platform-admin", s.create)
	add("GET /api/v1/jobs/{jobId}", "authenticated", s.job)
	add("GET /api/v1/users", "platform-admin", s.users)
	add("POST /api/v1/users", "platform-admin", s.createUser)
	add("PATCH /api/v1/users/{userId}", "platform-admin", s.patchUser)
	add("PUT /api/v1/account/password", "browser", s.password)
	add("GET /api/v1/account/api-credentials", "browser", s.tokens)
	add("POST /api/v1/account/api-credentials", "browser", s.createToken)
	add("DELETE /api/v1/account/api-credentials/{credentialId}", "browser", s.revokeToken)
	add("GET /api/v1/audit", "platform-admin", s.audit)
	add("PUT /api/v1/settings/curseforge", "platform-admin", s.changeCurseKey)
	add("DELETE /api/v1/settings/curseforge", "platform-admin", s.changeCurseKey)
	addServer("GET", "", "server.read", s.getServer)
	addServer("PATCH", "", "server.configure", s.patchServer)
	addServer("DELETE", "", "server.delete", s.removeServer)
	addServer("POST", "/clone", "server.clone", s.clone)
	addServer("POST", "/power", "power.write", s.power)
	addServer("GET", "/telemetry", "telemetry.read", s.telemetry)
	addServer("GET", "/jobs", "server.read", s.listJobs)
	addServer("DELETE", "/jobs/{jobId}", "server.read", s.cancelJob)
	addServer("POST", "/console/commands", "console.write", s.consoleCommand)
	addServer("POST", "/ws-ticket", "browser", s.ticket)
	mux.HandleFunc("GET /api/v1/servers/{serverId}/stream", s.stream)
	addServer("GET", "/files", "files.read", s.files)
	addServer("GET", "/files/content", "files.read", s.file)
	addServer("PUT", "/files/content", "files.write", s.writeFile)
	addServer("POST", "/files/actions", "files.write", s.fileActions)
	addServer("GET", "/sftp", "sftp.manage", s.sftpList)
	addServer("POST", "/sftp", "sftp.manage", s.sftpCreate)
	addServer("DELETE", "/sftp/{credentialId}", "sftp.manage", s.sftpRevoke)
	addServer("GET", "/backups", "backups.read", s.backups)
	addServer("POST", "/backups", "backups.write", func(w http.ResponseWriter, r *http.Request) { s.accept(w, r, "backup", "", map[string]any{}) })
	addServer("POST", "/backups/{backupId}/restore", "backups.restore", s.restore)
	addServer("DELETE", "/backups/{backupId}", "backups.write", s.removeBackup)
	addServer("GET", "/backup-policy", "backups.read", s.backupPolicy)
	addServer("PUT", "/backup-policy", "backups.write", s.setBackupPolicy)
	addServer("GET", "/schedules", "schedule.read", s.schedules)
	addServer("POST", "/schedules", "schedule.write", s.setSchedule)
	addServer("PUT", "/schedules/{scheduleId}", "schedule.write", s.setSchedule)
	addServer("DELETE", "/schedules/{scheduleId}", "schedule.write", s.removeSchedule)
	addServer("GET", "/members", "members.manage", s.members)
	addServer("PUT", "/members/{userId}", "members.manage", s.setMember)
	addServer("DELETE", "/members/{userId}", "members.manage", s.setMember)
	addServer("GET", "/audit", "audit.read", s.audit)
	addServer("GET", "/players", "players.read", s.players)
	addServer("POST", "/players/{playerId}/actions", "players.moderate", s.playerAction)
	addServer("PUT", "/presentation", "server.configure", s.presentation)
	addServer("GET", "/catalog", "content.read", s.catalogSearch)
	addServer("GET", "/catalog/releases", "content.read", s.catalogReleases)
	addServer("GET", "/content", "content.read", s.contentList)
	addServer("POST", "/content/uploads", "content.write", s.uploadContent)
	addServer("POST", "/content/install", "content.write", s.contentInstall)
	addServer("POST", "/content/reconcile", "content.write", func(w http.ResponseWriter, r *http.Request) { s.accept(w, r, "reconcile", "", map[string]any{}) })
	addServer("DELETE", "/content/{fileId}", "content.write", s.contentRemove)
	addServer("PUT", "/content/{fileId}/policy", "updates.write", s.contentPolicy)
	addServer("GET", "/pack", "content.read", s.getPack)
	addServer("PUT", "/pack/policy", "updates.write", s.setPackPolicy)
	addServer("GET", "/updates", "updates.read", s.updates)
	addServer("GET", "/updates/{jobId}", "updates.read", s.updateRun)
	addServer("GET", "/updates/{jobId}/items", "updates.read", s.updateItems)
	addServer("POST", "/updates", "updates.write", s.runUpdate)
	addServer("GET", "/webhooks", "webhooks.manage", s.webhooks)
	addServer("POST", "/webhooks", "webhooks.manage", s.createWebhook)
	addServer("DELETE", "/webhooks/{webhookId}", "webhooks.manage", s.deleteWebhook)
	static := http.FileServer(http.Dir(s.WebDir))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			problem(w, r, 404, "NOT_FOUND", "API route not found.")
			return
		}
		if s.WebDir == "" || r.Method != "GET" && r.Method != "HEAD" {
			http.NotFound(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", model.ID())
		if s.LocalPreview && r.Host != s.previewHost {
			problem(w, r, http.StatusBadRequest, "INVALID_HOST", "Open the localhost address printed by the launcher.")
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		connect := "'self' wss:"
		if s.LocalPreview {
			connect = "'self' ws://" + s.previewHost
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self' data:; connect-src "+connect+"; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

func key(w http.ResponseWriter, r *http.Request) string {
	result := r.Header.Get("Idempotency-Key")
	if len(result) == 0 || len(result) > 128 {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide an Idempotency-Key header.")
		return ""
	}
	return result
}
func jobResponse(w http.ResponseWriter, job model.Job) {
	w.Header().Set("Location", "/api/v1/jobs/"+job.ID)
	jsonResponse(w, 202, job)
}
func (s *Control) accept(w http.ResponseWriter, r *http.Request, kind, condition string, args any) {
	supplied := key(w, r)
	if supplied == "" {
		return
	}
	s.enqueue(w, r, supplied, kind, condition, args)
}
func (s *Control) enqueue(w http.ResponseWriter, r *http.Request, k, kind, condition string, args any) {
	b, e := json.Marshal(args)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	job, e := s.Store.Enqueue(r.Context(), who(r).ID, r.PathValue("serverId"), kind, k, condition, b)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jobResponse(w, job)
}
func getCondition(w http.ResponseWriter, r *http.Request) string {
	v := r.Header.Get("If-Match")
	if v == "" {
		problem(w, r, 428, "PRECONDITION_REQUIRED", "Supply the current ETag in If-Match.")
	}
	return v
}
func (s *Control) page(w http.ResponseWriter, r *http.Request) (string, int, error) {
	limit := 40
	if v := r.URL.Query().Get("limit"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 || n > 100 {
			return "", 0, errors.New("invalid limit")
		}
		limit = n
	}
	value := r.URL.Query().Get("cursor")
	if value == "" {
		return "", limit, nil
	}
	encoded, mac, ok := strings.Cut(value, ".")
	scope := s.pageScope(r)
	if !ok || !same(mac, base64.RawURLEncoding.EncodeToString(auth.Digest(s.Key, "cursor", scope+"|"+encoded))) {
		return "", 0, errors.New("invalid cursor")
	}
	decoded, e := base64.RawURLEncoding.DecodeString(encoded)
	return string(decoded), limit, e
}
func (s *Control) pageScope(r *http.Request) string {
	values := r.URL.Query()
	values.Del("cursor")
	values.Del("limit")
	return who(r).ID + "|" + r.URL.Path + "|" + values.Encode()
}
func (s *Control) cursor(r *http.Request, value string) string {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(value))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(auth.Digest(s.Key, "cursor", s.pageScope(r)+"|"+encoded))
}
func respondPage[T any](s *Control, w http.ResponseWriter, r *http.Request, items []T, limit int, entry func(T) string) {
	var next *string
	if len(items) > limit {
		items = items[:limit]
		token := s.cursor(r, entry(items[limit-1]))
		next = &token
	}
	if items == nil {
		items = make([]T, 0)
	}
	jsonResponse(w, 200, map[string]any{"items": items, "nextCursor": next})
}
func (s *Control) servers(w http.ResponseWriter, r *http.Request) {
	p := who(r)
	if p.Scopes != nil {
		allowed := false
		for _, scope := range p.Scopes {
			if scope == "server.read" {
				allowed = true
			}
		}
		if !allowed {
			problem(w, r, 403, "FORBIDDEN", "Token needs server.read.")
			return
		}
	}
	after, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	results, e := s.Store.Servers(r.Context(), p.ID, p.Admin, after, limit+1)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	respondPage(s, w, r, results, limit, func(v model.Server) string { return v.ID })
}
func (s *Control) getServer(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	w.Header().Set("ETag", store.ETag(v))
	jsonResponse(w, 200, v)
}
func (s *Control) jobAllowed(ctx context.Context, p principal, j model.Job) bool {
	if p.Admin || j.ActorID != nil && *j.ActorID == p.ID && p.Scopes == nil {
		return true
	}
	if j.ServerID == nil || !s.permits(ctx, p, *j.ServerID, "server.read") {
		return false
	}
	grant := "server.read"
	switch j.Kind {
	case "command":
		grant = "console.read"
	case "player":
		grant = "players.read"
	case "backup", "restore", "backup_delete":
		grant = "backups.read"
	case "content_install", "content_remove", "reconcile":
		grant = "content.read"
	case "update_check", "update_apply":
		grant = "updates.read"
	case "file_write", "file_actions":
		grant = "files.read"
	}
	return s.permits(ctx, p, *j.ServerID, grant)
}
func (s *Control) job(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("jobId")
	if !uuid.MatchString(id) {
		problem(w, r, 404, "NOT_FOUND", "Job not found.")
		return
	}
	v, e := s.Store.Job(r.Context(), id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if !s.jobAllowed(r.Context(), who(r), v) {
		problem(w, r, 404, "NOT_FOUND", "Job not found.")
		return
	}
	jsonResponse(w, 200, v)
}
func validLimits(l model.Limits) bool {
	return l.CPU >= 100 && l.CPU <= 1000000 && l.Memory >= 256<<20 && l.Heap >= 128<<20 && l.Heap <= l.Memory-128<<20 && l.Disk >= 64<<20
}
func (s *Control) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		model.Server
		EULAAccepted        bool
		StartAfterProvision bool
	}
	in.RestartOnCrash = true
	in.Preset = "balanced"
	if !readJSON(w, r, &in) {
		return
	}
	k := key(w, r)
	if k == "" {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !in.EULAAccepted || len(in.Name) < 1 || len(in.Name) > 100 || !uuid.MatchString(in.NodeID) || !validLimits(in.Limits) ||
		(in.Preset != "balanced" && in.Preset != "aikar") ||
		(in.SleepAfter != nil && (*in.SleepAfter < 60 || *in.SleepAfter > 86400 || in.Loader == "velocity" || in.Loader == "bungeecord")) {
		problem(w, r, 422, "VALIDATION_FAILED", "Choose a node, accept the EULA and provide valid CPU, heap, memory and disk limits.")
		return
	}
	release, e := catalog.Core(r.Context(), s.Catalog, in.Loader, in.Version, in.LoaderVersion)
	if e != nil {
		problem(w, r, 422, "UNSUPPORTED_CAPABILITY", e.Error())
		return
	}
	in.Java = release.Java
	args, _ := json.Marshal(in)
	j, e := s.Store.Create(r.Context(), who(r).ID, k, in.Server, args, store.CreateOptions{StartAfterProvision: in.StartAfterProvision})
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jobResponse(w, j)
}
func (s *Control) clone(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, TargetNodeID string
		EULAAccepted       bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	k := key(w, r)
	if k == "" {
		return
	}
	id := r.PathValue("serverId")
	source, e := s.Store.Server(r.Context(), id)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !in.EULAAccepted || in.TargetNodeID != source.NodeID || len(in.Name) < 1 || len(in.Name) > 100 {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a name, accept the EULA and select the same node as the source.")
		return
	}
	source.Name = in.Name
	args, _ := json.Marshal(in)
	j, e := s.Store.Create(r.Context(), who(r).ID, k, source, args, store.CreateOptions{CloneSource: id})
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jobResponse(w, j)
}
func (s *Control) power(w http.ResponseWriter, r *http.Request) {
	var in struct{ Action string }
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Action {
	case "start", "stop", "restart":
	case "kill":
		if !s.permits(r.Context(), who(r), r.PathValue("serverId"), "power.kill") {
			problem(w, r, 403, "FORBIDDEN", "Kill requires power.kill.")
			return
		}
	default:
		problem(w, r, 422, "VALIDATION_FAILED", "Unknown power action.")
		return
	}
	s.accept(w, r, "power", "", in)
}
func (s *Control) removeServer(w http.ResponseWriter, r *http.Request) {
	if tag := getCondition(w, r); tag != "" {
		s.accept(w, r, "delete", tag, map[string]any{})
	}
}
func (s *Control) consoleCommand(w http.ResponseWriter, r *http.Request) {
	var in struct{ Command string }
	if !readJSON(w, r, &in) {
		return
	}
	if in.Command == "" || len(in.Command) > 2048 || strings.ContainsAny(in.Command, "\r\n\x00") {
		problem(w, r, 422, "VALIDATION_FAILED", "Enter one valid Minecraft command.")
		return
	}
	s.accept(w, r, "command", "", in)
}

func (s *Control) agentRequest(ctx context.Context, node, method, route string, body []byte) (*http.Response, error) {
	address := s.Nodes[node]
	if address == "" || s.Client == nil {
		return nil, errors.New("node has no configured endpoint")
	}
	var pinned []byte
	if e := s.Store.DB.QueryRow(ctx, "SELECT identity_fingerprint FROM clxtch.nodes WHERE id=$1 AND revoked_at IS NULL", node).Scan(&pinned); e != nil {
		return nil, e
	}
	request, e := http.NewRequestWithContext(ctx, method, address+route, bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	transport, ok := s.Client.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("invalid node transport")
	}
	dial := transport.Clone()
	dial.DisableKeepAlives = true
	if dial.TLSClientConfig == nil {
		return nil, errors.New("node transport requires TLS")
	}
	config := dial.TLSClientConfig.Clone()
	prior := config.VerifyConnection
	config.VerifyConnection = func(connection tls.ConnectionState) error {
		if prior != nil {
			if err := prior(connection); err != nil {
				return err
			}
		}
		if len(connection.PeerCertificates) == 0 {
			return errors.New("node certificate missing")
		}
		digest := sha256.Sum256(connection.PeerCertificates[0].Raw)
		if !bytes.Equal(pinned, digest[:]) {
			return errors.New("node certificate fingerprint mismatch")
		}
		return nil
	}
	dial.TLSClientConfig = config
	client := *s.Client
	client.Transport = dial
	response, e := client.Do(request)
	if e != nil {
		return nil, errors.New("node agent unavailable")
	}
	if response.TLS == nil || len(response.TLS.PeerCertificates) == 0 {
		response.Body.Close()
		return nil, errors.New("node peer identity missing")
	}
	digest := sha256.Sum256(response.TLS.PeerCertificates[0].Raw)
	if !bytes.Equal(pinned, digest[:]) {
		response.Body.Close()
		return nil, errors.New("node certificate fingerprint mismatch")
	}
	return response, nil
}

func agentRead[T any](s *Control, r *http.Request, suffix string) (T, error) {
	var result T
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		return result, e
	}
	response, e := s.agentRequest(r.Context(), v.NodeID, http.MethodGet, "/instances/"+v.ID+suffix, nil)
	if e != nil {
		return result, e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return result, fmt.Errorf("node response %d", response.StatusCode)
	}
	return result, json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&result)
}
func (s *Control) nodes(w http.ResponseWriter, r *http.Request) {
	after, limit, e := s.page(w, r)
	if e != nil {
		problem(w, r, 422, "VALIDATION_FAILED", e.Error())
		return
	}
	rows, e := s.Store.DB.Query(r.Context(), `SELECT id::text,name,last_seen_at,draining,revoked_at IS NOT NULL,
 capacity_cpu_millis,capacity_memory_bytes,capacity_disk_bytes,capabilities
 FROM clxtch.nodes WHERE id::text>$1 ORDER BY id::text LIMIT $2`, after, limit+1)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, name string
		var last *time.Time
		var draining, revoked bool
		var cpu *int
		var ram, disk *int64
		var capabilities json.RawMessage
		if e = rows.Scan(&id, &name, &last, &draining, &revoked, &cpu, &ram, &disk, &capabilities); e != nil {
			s.fail(w, r, e)
			return
		}
		var capacity map[string]any
		if cpu != nil {
			capacity = map[string]any{"cpuMillis": *cpu, "memoryBytes": strconv.FormatInt(*ram, 10), "diskBytes": strconv.FormatInt(*disk, 10)}
		}
		items = append(items, map[string]any{"id": id, "name": name, "lastSeenAt": last, "draining": draining, "revoked": revoked, "capacity": capacity, "capabilities": capabilities})
	}
	if e = rows.Err(); e != nil {
		s.fail(w, r, e)
		return
	}
	respondPage(s, w, r, items, limit, func(v map[string]any) string { return v["id"].(string) })
}
func (s *Control) registerNode(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, IdentitySHA256 string }
	if !readJSON(w, r, &in) {
		return
	}
	data, e := hex.DecodeString(in.IdentitySHA256)
	if e != nil || len(data) != 32 || strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 {
		problem(w, r, 422, "VALIDATION_FAILED", "Invalid node name or certificate fingerprint.")
		return
	}
	// Use the agent's configured UUID if it is the single available enrollment slot.
	var id string
	for candidate := range s.Nodes {
		var existing bool
		if e = s.Store.DB.QueryRow(r.Context(), "SELECT EXISTS (SELECT 1 FROM clxtch.nodes WHERE id=$1)", candidate).Scan(&existing); e != nil {
			s.fail(w, r, e)
			return
		}
		if !existing {
			if id != "" {
				problem(w, r, 409, "CONFLICT", "Enroll one configured node at a time.")
				return
			}
			id = candidate
		}
	}
	if id == "" {
		problem(w, r, 409, "CONFLICT", "Configure an unused node UUID and endpoint first.")
		return
	}
	if _, e = s.Store.DB.Exec(r.Context(), "INSERT INTO clxtch.nodes (id,name,identity_fingerprint) VALUES ($1,$2,$3)", id, in.Name, data); e != nil {
		s.fail(w, r, e)
		return
	}
	p := who(r)
	s.Store.Audit(r.Context(), &p.ID, nil, "node.register", "succeeded")
	jsonResponse(w, 201, map[string]any{"id": id, "name": in.Name, "lastSeenAt": nil, "draining": false, "revoked": false, "capacity": nil, "capabilities": map[string]any{}})
}
func (s *Control) patchNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("nodeId")
	if !uuid.MatchString(id) {
		problem(w, r, 404, "NOT_FOUND", "Node not found.")
		return
	}
	var in struct{ Draining, Revoked *bool }
	if !readJSON(w, r, &in) {
		return
	}
	var name string
	var last *time.Time
	var draining, revoked bool
	var cpu *int
	var ram, disk *int64
	var capabilities json.RawMessage
	e := s.Store.DB.QueryRow(r.Context(), `UPDATE clxtch.nodes SET draining=coalesce($2,draining),
 revoked_at=CASE WHEN $3::boolean IS NULL THEN revoked_at WHEN $3 THEN now() ELSE NULL END WHERE id=$1
 RETURNING name,last_seen_at,draining,revoked_at IS NOT NULL,capacity_cpu_millis,capacity_memory_bytes,capacity_disk_bytes,capabilities`, id, in.Draining, in.Revoked).
		Scan(&name, &last, &draining, &revoked, &cpu, &ram, &disk, &capabilities)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	var capacity map[string]any
	if cpu != nil {
		capacity = map[string]any{"cpuMillis": *cpu, "memoryBytes": strconv.FormatInt(*ram, 10), "diskBytes": strconv.FormatInt(*disk, 10)}
	}
	p := who(r)
	s.Store.Audit(r.Context(), &p.ID, nil, "node.configure", "succeeded")
	jsonResponse(w, 200, map[string]any{"id": id, "name": name, "lastSeenAt": last, "draining": draining, "revoked": revoked, "capacity": capacity, "capabilities": capabilities})
}

var _ = os.ErrNotExist
