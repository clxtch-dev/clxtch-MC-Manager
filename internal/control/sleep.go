// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

func (s *Control) observeSleep(ctx context.Context) {
	previous := map[string]time.Time{}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			seen := map[string]time.Time{}
			rows, e := s.Store.DB.Query(ctx, `SELECT id::text,sleep_after_seconds FROM clxtch.servers
   WHERE sleep_after_seconds IS NOT NULL AND desired_running AND observed_state='running' AND deleted_at IS NULL
   ORDER BY id LIMIT 100`)
			if e != nil {
				continue
			}
			type candidate struct {
				id      string
				timeout int
			}
			list := make([]candidate, 0)
			for rows.Next() {
				var item candidate
				if rows.Scan(&item.id, &item.timeout) == nil {
					list = append(list, item)
				}
			}
			rows.Close()
			for _, item := range list {
				v, e := s.Store.Server(ctx, item.id)
				if e != nil {
					continue
				}
				check, done := context.WithTimeout(ctx, 5*time.Second)
				sample := s.sample(check, v)
				done()
				count, ok := sample["onlinePlayers"].(*int)
				if sample["state"] != "running" || sample["stale"] == true || !ok || count == nil || *count != 0 {
					continue
				}
				first := previous[item.id]
				if first.IsZero() {
					first = time.Now()
				}
				seen[item.id] = first
				if time.Since(first) >= time.Duration(item.timeout)*time.Second {
					s.conditionalPower(ctx, item.id, v.NodeID, "running", "sleep")
				}
			}
			previous = seen
		}
	}
}
func (s *Control) wakeRequests(ctx context.Context, node string) error {
	response, e := s.agentRequest(ctx, node, http.MethodGet, "/wakes", nil)
	if e != nil {
		return e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return errors.New("wake requests unavailable")
	}
	var requests []string
	if e = json.NewDecoder(io.LimitReader(response.Body, 16384)).Decode(&requests); e != nil {
		return e
	}
	for _, id := range requests {
		if uuid.MatchString(id) {
			if e = s.conditionalPower(ctx, id, node, "sleeping", "start"); e != nil {
				return e
			}
		}
	}
	return nil
}
func (s *Control) conditionalPower(ctx context.Context, id, node, state, action string) error {
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var ready bool
	e = tx.QueryRow(ctx, `SELECT s.observed_state=$3::clxtch.server_state AND s.desired_running AND s.sleep_after_seconds IS NOT NULL
 FROM clxtch.servers s WHERE s.id=$1 AND s.node_id=$2 AND s.deleted_at IS NULL FOR UPDATE`, id, node, state).Scan(&ready)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	if e != nil || !ready {
		return e
	}
	var busy bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clxtch.jobs WHERE server_id=$1 AND state IN('queued','running'))`, id).Scan(&busy)
	if e != nil || busy {
		return e
	}
	reason := "idle"
	if state == "sleeping" {
		reason = "wake"
	}
	_, e = tx.Exec(ctx, `INSERT INTO clxtch.jobs(id,server_id,kind,payload) VALUES($1,$2,'power',$3)`, model.ID(), id,
		mustJSON(map[string]string{"action": action, "reason": reason}))
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}
