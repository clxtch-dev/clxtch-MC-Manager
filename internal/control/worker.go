// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

type nodeIdentity struct {
	ID, Name string
	Limits   model.Limits
	SFTP     *model.SFTPIdentity
}

func (s *Control) Run(ctx context.Context) {
	go s.pollNodes(ctx)
	go s.startFirstServer(ctx)
	go s.runSchedules(ctx)
	go s.runWebhooks(ctx)
	go s.observeInstances(ctx)
	go s.observeSleep(ctx)
	for range 4 {
		go s.worker(ctx)
	}
}
func (s *Control) pollNodes(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		for id := range s.Nodes {
			if ctx.Err() != nil {
				return
			}
			func() {
				timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				res, e := s.agentRequest(timeout, id, "GET", "/identity", nil)
				if e != nil {
					return
				}
				defer res.Body.Close()
				if res.StatusCode != 200 {
					return
				}
				var n nodeIdentity
				if json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&n) != nil || n.ID != id || n.Limits.CPU <= 0 || n.Limits.Memory <= 0 || n.Limits.Disk <= 0 {
					return
				}
				fingerprint := sha256.Sum256(res.TLS.PeerCertificates[0].Raw)
				if e = s.Store.NodeHeartbeat(timeout, id, n.Name, fingerprint[:], n.Limits); e != nil {
					log.Printf("heartbeat database error for %s", id)
					return
				}
				if _, e = s.Store.DB.Exec(timeout, `UPDATE clxtch.nodes SET capabilities=jsonb_build_object('sftp',$2::jsonb) WHERE id=$1 AND revoked_at IS NULL`, id, mustJSON(n.SFTP)); e != nil {
					return
				}
				if e = s.syncSFTP(timeout, n); e != nil {
					log.Printf("SFTP grant sync failed for %s", id)
				}
				s.wakeRequests(timeout, id)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *Control) worker(ctx context.Context) {
	worker := model.ID()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			j, e := s.Store.Claim(ctx, worker)
			if errors.Is(e, pgx.ErrNoRows) {
				continue
			}
			if e != nil {
				log.Printf("job claim error: %v", e)
				continue
			}
			s.process(ctx, worker, j)
		}
	}
}
func (s *Control) process(ctx context.Context, worker string, j model.Job) {
	if j.ServerID == nil {
		return
	}
	c, cancel := context.WithTimeout(ctx, 13*time.Minute)
	defer cancel()
	go func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-c.Done():
				return
			case <-tick.C:
				if !s.Store.Renew(c, j.ID, worker) {
					cancel()
					return
				}
			}
		}
	}()
	finish := func(result model.Result, failure string) {
		finishCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if e := s.Store.Finish(finishCtx, j, worker, result, failure); e != nil {
			log.Printf("job %s completion failed: %v", j.ID, e)
		}
	}
	v, e := s.Store.Server(c, *j.ServerID)
	if e != nil {
		finish(model.Result{}, "Server allocation is unavailable.")
		return
	}
	var arguments struct {
		BackupID  string
		Condition string
	}
	json.Unmarshal(j.Arguments, &arguments)
	if j.Kind == "restore" || j.Kind == "backup_delete" {
		var hash string
		e = s.Store.DB.QueryRow(c, `SELECT encode(digest,'hex') FROM clxtch.snapshots WHERE id=$1 AND server_id=$2 AND state='ready'`, arguments.BackupID, v.ID).Scan(&hash)
		if e != nil {
			finish(model.Result{}, "The verified backup is unavailable.")
			return
		}
		if j.Kind == "restore" {
			var args map[string]any
			json.Unmarshal(j.Arguments, &args)
			args["sha512"] = hash
			j.Arguments = mustJSON(args)
		} else {
			var pinned bool
			if e = s.Store.DB.QueryRow(c, `SELECT EXISTS(SELECT 1 FROM clxtch.update_runs WHERE snapshot_id=$1
   AND stage NOT IN('committed','rolled_back','failed','no_changes'))`, arguments.BackupID).Scan(&pinned); e != nil || pinned {
				finish(model.Result{}, "Snapshot is pinned by an update.")
				return
			}
		}
	}
	if j.Kind == "update_check" || j.Kind == "update_apply" {
		jobArgs, e := s.planUpdate(c, v, j)
		if e != nil {
			finish(model.Result{}, "Update planning failed: "+e.Error())
			return
		}
		if jobArgs == nil {
			finish(model.Result{Data: map[string]any{"changed": false}}, "")
			return
		}
		j.Arguments = jobArgs
	}
	if j.Kind == "content_install" {
		jobArgs, e := s.resolveInstall(c, v, j)
		if e != nil {
			finish(model.Result{}, "Content planning failed: "+e.Error())
			return
		}
		if jobArgs == nil {
			finish(model.Result{Data: map[string]any{"changed": false}}, "")
			return
		}
		j.Arguments = jobArgs
	}
	if j.Kind == "content_remove" {
		args, e := s.removalPlan(c, v.ID, j.Arguments)
		if e != nil {
			finish(model.Result{}, e.Error())
			return
		}
		j.Arguments = args
	}
	if j.Kind == "presentation" {
		args, e := s.presentationPlan(c, v, j)
		if e != nil {
			finish(model.Result{}, e.Error())
			return
		}
		j.Arguments = args
	}
	res, e := s.agentRequest(c, v.NodeID, http.MethodPost, "/operations", mustJSON(model.Operation{
		ID: j.ID, Epoch: j.Epoch, Kind: j.Kind, Server: v, Port: v.Port, Arguments: j.Arguments,
	}))
	if e != nil {
		retryCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		s.Store.ScheduleRetry(retryCtx, j.ID, worker, 20*time.Second)
		return
	}
	defer res.Body.Close()
	if res.StatusCode == 409 || res.StatusCode == 503 {
		s.Store.ScheduleRetry(c, j.ID, worker, 20*time.Second)
		return
	}
	if res.StatusCode != 200 {
		finish(model.Result{}, "The agent rejected the operation.")
		return
	}
	var response struct {
		ID       string
		Epoch    int64
		Finished bool
		Result   model.Result
		Failure  string
	}
	decoder := json.NewDecoder(io.LimitReader(res.Body, 6<<20))
	decoder.UseNumber()
	if e = decoder.Decode(&response); e != nil || response.ID != j.ID || response.Epoch != j.Epoch || !response.Finished {
		s.Store.ScheduleRetry(c, j.ID, worker, 20*time.Second)
		return
	}
	if j.Kind == "reconcile" && response.Failure == "" {
		s.identifyFiles(c, v, &response.Result)
	}
	finish(response.Result, response.Failure)
}
func intString(n *int64) *string {
	if n == nil {
		return nil
	}
	out := strconv.FormatInt(*n, 10)
	return &out
}
func (s *Control) sample(ctx context.Context, v model.Server) map[string]any {
	result := map[string]any{"sampledAt": time.Now().UTC(), "state": "unknown", "cpuPercent": nil, "memoryBytes": nil,
		"memoryLimitBytes": strconv.FormatInt(v.Memory, 10), "diskBytes": nil, "diskLimitBytes": strconv.FormatInt(v.Disk, 10),
		"tps": nil, "mspt": nil, "onlinePlayers": nil, "stale": true}
	response, e := s.agentRequest(ctx, v.NodeID, http.MethodGet, "/instances/"+v.ID+"/telemetry", nil)
	if e != nil {
		return result
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return result
	}
	var info struct {
		State, RawCpu, RawMemory string
		DiskBytes                *int64
		OnlinePlayers            *int
		TPS, MSPT                *float64
	}
	if json.NewDecoder(io.LimitReader(response.Body, 16384)).Decode(&info) != nil {
		return result
	}
	if info.State != "running" && info.State != "stopped" && info.State != "starting" && info.State != "sleeping" {
		return result
	}
	state := info.State
	if state == "stopped" && v.State == "provisioning" {
		state = v.State
	}
	if state == "stopped" && v.Running {
		state = "failed"
	}
	result["state"] = state
	result["stale"] = false
	result["diskBytes"] = intString(info.DiskBytes)
	result["onlinePlayers"] = info.OnlinePlayers
	result["tps"], result["mspt"] = info.TPS, info.MSPT
	if cpu, e := strconv.ParseFloat(strings.TrimSuffix(info.RawCpu, "%"), 64); e == nil && v.CPU > 0 {
		result["cpuPercent"] = min(100, max(0, cpu/(float64(v.CPU)/1000)))
	}
	for suffix, factor := range map[string]float64{"TiB": 1 << 40, "GiB": 1 << 30, "MiB": 1 << 20, "KiB": 1 << 10, "B": 1} {
		if strings.HasSuffix(info.RawMemory, suffix) {
			if n, e := strconv.ParseFloat(strings.TrimSuffix(info.RawMemory, suffix), 64); e == nil {
				num := int64(n * factor)
				result["memoryBytes"] = intString(&num)
				break
			}
		}
	}
	return result
}
func (s *Control) telemetry(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.Server(r.Context(), r.PathValue("serverId"))
	if e != nil {
		s.fail(w, r, e)
		return
	}
	timeout, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	jsonResponse(w, 200, s.sample(timeout, v))
}
