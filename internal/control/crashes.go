// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func (s *Control) observeInstances(ctx context.Context) {
	interval := time.NewTicker(12 * time.Second)
	defer interval.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-interval.C:
			if e := s.scanCrashes(ctx); e != nil {
				log.Printf("instance reconciliation failed: %v", e)
			}
		}
	}
}
func (s *Control) scanCrashes(ctx context.Context) error {
	type target struct {
		ID, Node string
		Epoch    int64
	}
	rows, e := s.Store.DB.Query(ctx, `SELECT s.id::text,s.node_id::text,s.control_epoch FROM clxtch.servers s
 JOIN clxtch.nodes n ON n.id=s.node_id WHERE desired_running AND restart_on_crash AND deleted_at IS NULL
 AND s.observed_state<>'sleeping'
 AND n.last_seen_at>now()-interval '45 seconds' AND n.revoked_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM clxtch.jobs j WHERE j.server_id=s.id AND j.state IN('running','queued'))
 ORDER BY s.id LIMIT 100`)
	if e != nil {
		return e
	}
	nodes := make([]target, 0)
	for rows.Next() {
		var item target
		if e = rows.Scan(&item.ID, &item.Node, &item.Epoch); e != nil {
			rows.Close()
			return e
		}
		nodes = append(nodes, item)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	for _, item := range nodes {
		func() {
			deadline, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			response, e := s.agentRequest(deadline, item.Node, "GET", "/instances/"+item.ID+"/state", nil)
			if e != nil {
				return
			}
			defer response.Body.Close()
			var state struct{ State string }
			if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&state) != nil || state.State != "stopped" {
				return
			}
			if e = s.recoverCrash(deadline, item.ID, item.Epoch); e != nil {
				log.Printf("instance recovery record failed for %s: %v", item.ID, e)
			}
		}()
	}
	return nil
}
func (s *Control) recoverCrash(ctx context.Context, id string, epoch int64) error {
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var active bool
	e = tx.QueryRow(ctx, `SELECT desired_running AND restart_on_crash AND deleted_at IS NULL AND control_epoch=$2
 FROM clxtch.servers WHERE id=$1 FOR UPDATE`, id, epoch).Scan(&active)
	if e != nil || !active {
		return e
	}
	var busy bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.jobs WHERE server_id=$1 AND state IN('queued','running'))`, id).Scan(&busy); e != nil || busy {
		return e
	}
	var tries int
	e = tx.QueryRow(ctx, `SELECT count(*) FROM clxtch.jobs WHERE server_id=$1 AND kind='power' AND payload->>'reason'='crash'
 AND created_at>now()-interval '20 minutes'`, id).Scan(&tries)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.servers SET observed_state='failed',desired_running=(desired_running AND $2<3) WHERE id=$1`, id, tries); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.outbox(server_id,event_type,payload) VALUES($1,'server.crashed',jsonb_build_object('attempt',$2::integer))`, id, tries+1); e != nil {
		return e
	}
	if tries < 3 {
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.jobs(id,server_id,kind,payload,available_at)
  VALUES($1,$2,'power','{"action":"start","reason":"crash"}',now()+$3*interval '1 second')`, model.ID(), id, 15*(1<<tries)); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}
