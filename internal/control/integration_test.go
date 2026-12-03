// Copyright (c) 2026 clxtch.dev
package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestControlWithPostgres(t *testing.T) {
	dsn := os.Getenv("CLXTCH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CLXTCH_TEST_DATABASE_URL to a disposable migrated PostgreSQL database")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	nodeID := model.ID()
	name := "integration-" + nodeID
	serverAgent := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/operations" {
			http.NotFound(w, r)
			return
		}
		var op model.Operation
		if json.NewDecoder(r.Body).Decode(&op) != nil {
			t.Error("invalid agent operation")
			http.Error(w, "bad body", 400)
			return
		}
		if op.Server.NodeID != nodeID || op.Port < 25565 || op.Epoch < 1 {
			t.Error("incorrect agent operation envelope")
		}
		result := model.Result{}
		switch op.Kind {
		case "provision":
			result.State = "stopped"
		case "power":
			result.State = "running"
		case "backup":
			result.Data = map[string]any{"id": op.ID, "sha512": strings.Repeat("a", 128), "bytes": 1234, "storageKey": op.Server.ID + "/" + op.ID + ".tar.gz"}
		default:
			t.Errorf("unexpected operation %q", op.Kind)
		}
		json.NewEncoder(w).Encode(map[string]any{"id": op.ID, "epoch": op.Epoch, "finished": true, "result": result})
	}))
	defer serverAgent.Close()
	fingerprint := sha256.Sum256(serverAgent.Certificate().Raw)
	backend := &Control{Store: &store.Store{DB: pool, GameHost: "play.example.invalid"}, Key: bytes.Repeat([]byte{123}, 32),
		Origin: "https://panel.example.invalid", Client: serverAgent.Client(), Nodes: map[string]string{nodeID: serverAgent.URL}}
	var source roundTrip = func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Path {
		case "/mc/game/version_manifest_v2.json":
			body = `{"versions":[{"id":"1.21.9","url":"https://piston-meta.mojang.com/fixture.json"}]}`
		case "/fixture.json":
			body = `{"downloads":{"server":{"url":"https://piston-data.mojang.com/fixture.jar","sha1":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},"javaVersion":{"majorVersion":21}}`
		default:
			t.Errorf("unexpected catalog route %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}
	backend.Catalog = &http.Client{Transport: source}
	if e = backend.Initialize(); e != nil {
		t.Fatal(e)
	}
	if e = backend.Bootstrap(ctx, name+"@example.invalid", "integration test password"); e != nil {
		t.Fatal(e)
	}
	backend.WebDir = t.TempDir()
	if e = os.WriteFile(filepath.Join(backend.WebDir, "index.html"), []byte("clxtch dashboard"), 0600); e != nil {
		t.Fatal(e)
	}
	h := backend.Handler()
	static := httptest.NewRecorder()
	h.ServeHTTP(static, httptest.NewRequest("GET", backend.Origin+"/", nil))
	if static.Code != 200 || static.Body.String() != "clxtch dashboard" {
		t.Fatal("dashboard static route unavailable")
	}
	var access, refresh *http.Cookie
	var csrf string
	call := func(method, route string, body any, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, backend.Origin+"/api/v1"+route, bytes.NewReader(mustJSON(body)))
		req.Header.Set("Origin", backend.Origin)
		req.Header.Set("X-CSRF-Token", csrf)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if access != nil {
			req.AddCookie(access)
		}
		if refresh != nil {
			req.AddCookie(refresh)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	require := func(w *httptest.ResponseRecorder, n int) {
		t.Helper()
		if w.Code != n {
			t.Fatalf("got HTTP %d, want %d: %s", w.Code, n, w.Body.String())
		}
	}
	require(call("GET", "/servers", nil, nil), 401)
	login := call("POST", "/session", map[string]string{"email": name + "@example.invalid", "password": "integration test password"}, nil)
	require(login, 200)
	for _, cookie := range login.Result().Cookies() {
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatal("invalid session cookie attributes")
		}
		switch cookie.Name {
		case accessCookie:
			access = cookie
		case refreshCookie:
			refresh = cookie
		}
	}
	var session struct{ CSRFToken string }
	if json.Unmarshal(login.Body.Bytes(), &session) != nil {
		t.Fatal("invalid session")
	}
	csrf = session.CSRFToken
	enroll := map[string]string{"name": name, "identitySha256": hex.EncodeToString(fingerprint[:])}
	require(call("POST", "/nodes", enroll, map[string]string{"X-CSRF-Token": "invalid"}), 403)
	require(call("POST", "/nodes", enroll, nil), 201)
	if e = backend.Store.NodeHeartbeat(ctx, nodeID, name, fingerprint[:], model.Limits{CPU: 8000, Memory: 32 << 30, Disk: 128 << 30}); e != nil {
		t.Fatal(e)
	}
	spec := map[string]any{"nodeId": nodeID, "name": "Test world", "loader": "vanilla", "minecraftVersion": "1.21.9",
		"cpuMillis": 2000, "heapBytes": "1073741824", "memoryBytes": "2147483648", "diskBytes": "10737418240", "eulaAccepted": true}
	headers := map[string]string{"Idempotency-Key": "create-1"}
	created := call("POST", "/servers", spec, headers)
	require(created, 202)
	replay := call("POST", "/servers", spec, headers)
	require(replay, 202)
	if created.Header().Get("Location") != replay.Header().Get("Location") {
		t.Fatal("idempotent create returned a different job")
	}
	spec["name"] = "Changed"
	require(call("POST", "/servers", spec, headers), 409)
	var provision model.Job
	if json.Unmarshal(created.Body.Bytes(), &provision) != nil || provision.ServerID == nil {
		t.Fatal("invalid provision response")
	}
	worker := model.ID()
	runJob := func(expected string) {
		t.Helper()
		job, e := backend.Store.Claim(ctx, worker)
		if e != nil || job.ID != expected {
			t.Fatalf("claim expected %s, got %s: %v", expected, job.ID, e)
		}
		backend.process(ctx, worker, job)
		job, e = backend.Store.Job(ctx, expected)
		if e != nil || job.State != "succeeded" {
			t.Fatalf("job %s state %s result %s failure %s error %v", expected, job.State, job.Result, job.Failure, e)
		}
	}
	runJob(provision.ID)
	path := "/servers/" + *provision.ServerID
	state := call("GET", path, nil, nil)
	require(state, 200)
	if state.Header().Get("ETag") == "" {
		t.Fatal("server ETag missing")
	}
	next := call("POST", path+"/power", map[string]string{"action": "start"}, map[string]string{"Idempotency-Key": "start-1"})
	require(next, 202)
	var power model.Job
	json.Unmarshal(next.Body.Bytes(), &power)
	runJob(power.ID)
	spec["name"] = "Auto-start test world"
	spec["startAfterProvision"] = true
	auto := call("POST", "/servers", spec, map[string]string{"Idempotency-Key": "create-auto"})
	require(auto, 202)
	var automatic model.Job
	if e := json.Unmarshal(auto.Body.Bytes(), &automatic); e != nil || automatic.ServerID == nil {
		t.Fatalf("invalid auto-start provisioning response: %v", e)
	}
	runJob(automatic.ID)
	var startJob string
	e = pool.QueryRow(ctx, `SELECT id::text FROM clxtch.jobs
		WHERE server_id=$1 AND kind='power' AND state='queued' AND payload->>'action'='start'`,
		automatic.ServerID).Scan(&startJob)
	if e != nil {
		t.Fatalf("successful provisioning did not queue a start: %v", e)
	}
	runJob(startJob)
	instance, e := backend.Store.Server(ctx, *automatic.ServerID)
	if e != nil || instance.State != "running" {
		t.Fatalf("provisioned server did not reach running state: %v", e)
	}
	backend.Starter = &StarterConfig{NodeID: nodeID, Fingerprint: hex.EncodeToString(fingerprint[:]), AdminEmail: name + "@example.invalid", AcceptEULA: true}
	if e = backend.ensureStarter(ctx); !errors.Is(e, store.ErrStarterAlreadyHandled) {
		t.Fatalf("starter must leave an existing setup alone: %v", e)
	}
	backup := call("POST", path+"/backups", nil, map[string]string{"Idempotency-Key": "backup-1"})
	require(backup, 202)
	var backupJob model.Job
	json.Unmarshal(backup.Body.Bytes(), &backupJob)
	runJob(backupJob.ID)
	queued := call("POST", path+"/backups", nil, map[string]string{"Idempotency-Key": "backup-cancel"})
	require(queued, 202)
	var cancelled model.Job
	if e := json.Unmarshal(queued.Body.Bytes(), &cancelled); e != nil {
		t.Fatal(e)
	}
	activity := call("GET", path+"/jobs?limit=1", nil, nil)
	require(activity, 200)
	var page struct {
		Items      []activityItem
		NextCursor string
	}
	if e := json.Unmarshal(activity.Body.Bytes(), &page); e != nil {
		t.Fatal(e)
	}
	if len(page.Items) != 1 || page.Items[0].ID != cancelled.ID || !page.Items[0].CanCancel || page.NextCursor == "" {
		t.Fatalf("unexpected activity page: %+v", page)
	}
	require(call("GET", path+"/jobs?limit=1&cursor="+page.NextCursor, nil, nil), 200)
	require(call("DELETE", path+"/jobs/"+cancelled.ID, nil, nil), 204)
	require(call("DELETE", path+"/jobs/"+cancelled.ID, nil, nil), 409)
	require(call("DELETE", path+"/jobs/"+provision.ID, nil, nil), 409)
	cancelled, e = backend.Store.Job(ctx, cancelled.ID)
	if e != nil || cancelled.State != "cancelled" || cancelled.Finished == nil {
		t.Fatalf("queued job was not cancelled: %+v: %v", cancelled, e)
	}
	list := call("GET", path+"/backups", nil, nil)
	require(list, 200)
	if !strings.Contains(list.Body.String(), backupJob.ID) {
		t.Fatal("committed snapshot missing")
	}
	schedule := map[string]any{"timing": map[string]any{"intervalSeconds": 60}, "task": map[string]any{"action": "backup", "arguments": map[string]any{}}, "enabled": true}
	ready := call("POST", path+"/schedules", schedule, nil)
	require(ready, 201)
	if _, e = pool.Exec(ctx, "UPDATE clxtch.schedules SET next_run_at=$1 WHERE server_id=$2", time.Now().Add(-time.Second), provision.ServerID); e != nil {
		t.Fatal(e)
	}
	if e = backend.dispatch(ctx); e != nil {
		t.Fatal(e)
	}
	var count int
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM clxtch.schedule_runs WHERE server_id=$1", provision.ServerID).Scan(&count); e != nil || count != 1 {
		t.Fatalf("schedule run count %d: %v", count, e)
	}
	require(call("POST", path+"/ws-ticket", map[string]any{"channels": []string{"state"}}, nil), 201)
	// Simulate an empty workspace on the already authenticated fixture worker.
	if _, e = pool.Exec(ctx, "UPDATE clxtch.servers SET deleted_at=now()"); e != nil {
		t.Fatal(e)
	}
	if e = backend.ensureStarter(ctx); e != nil {
		t.Fatalf("starter setup failed: %v", e)
	}
	var starterJob, starterServer string
	e = pool.QueryRow(ctx, `SELECT id::text,server_id::text FROM clxtch.jobs
		WHERE kind='provision' AND payload @> '{"starter":true}'`).Scan(&starterJob, &starterServer)
	if e != nil {
		t.Fatal(e)
	}
	runJob(starterJob)
	e = pool.QueryRow(ctx, `SELECT id::text FROM clxtch.jobs
		WHERE server_id=$1 AND kind='power' AND state='queued'`, starterServer).Scan(&startJob)
	if e != nil {
		t.Fatal(e)
	}
	runJob(startJob)
	if _, e = pool.Exec(ctx, "UPDATE clxtch.servers SET deleted_at=now() WHERE id=$1", starterServer); e != nil {
		t.Fatal(e)
	}
	if e = backend.ensureStarter(ctx); !errors.Is(e, store.ErrStarterAlreadyHandled) {
		t.Fatalf("the starter should not be recreated after deletion: %v", e)
	}
	require(call("POST", "/session/refresh", nil, nil), 200)
	require(call("POST", "/session/refresh", nil, nil), 401)
	require(call("GET", path, nil, nil), 401)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
