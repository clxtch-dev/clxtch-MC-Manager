// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/store"
)

type StarterConfig struct {
	NodeID      string
	Fingerprint string
	AdminEmail  string
	AcceptEULA  bool
}

func (s *Control) validateStarter() error {
	c := s.Starter
	if c == nil {
		return nil
	}
	fingerprint, err := hex.DecodeString(c.Fingerprint)
	if err != nil || len(fingerprint) != 32 || !uuid.MatchString(c.NodeID) || s.Nodes[c.NodeID] == "" {
		return errors.New("starter worker needs a configured node UUID and a SHA-256 certificate fingerprint")
	}
	if !c.AcceptEULA || !strings.Contains(c.AdminEmail, "@") || len(c.AdminEmail) > 320 {
		return errors.New("starter setup requires an administrator email and explicit Minecraft EULA acceptance")
	}
	return nil
}

func (s *Control) startFirstServer(ctx context.Context) {
	if s.Starter == nil {
		return
	}
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for {
		attempt, stop := context.WithTimeout(ctx, 25*time.Second)
		err := s.ensureStarter(attempt)
		stop()
		if err == nil || errors.Is(err, store.ErrStarterAlreadyHandled) {
			return
		}
		log.Printf("automatic Minecraft setup waiting: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (s *Control) ensureStarter(ctx context.Context) error {
	cfg := s.Starter
	var handled bool
	err := s.Store.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clxtch.servers WHERE deleted_at IS NULL)
  OR EXISTS (SELECT 1 FROM clxtch.jobs WHERE kind='provision' AND payload @> '{"starter":true}')`).Scan(&handled)
	if err != nil {
		return errors.New("cannot check starter setup history")
	}
	if handled {
		return store.ErrStarterAlreadyHandled
	}

	var admin string
	err = s.Store.DB.QueryRow(ctx, `SELECT id::text FROM clxtch.users WHERE lower(email)=lower($1)
  AND platform_admin AND disabled_at IS NULL`, cfg.AdminEmail).Scan(&admin)
	if err != nil {
		return errors.New("the starter administrator is not available")
	}
	pin, _ := hex.DecodeString(cfg.Fingerprint)
	_, err = s.Store.DB.Exec(ctx, `INSERT INTO clxtch.nodes (id,name,identity_fingerprint) VALUES ($1,$2,$3)
  ON CONFLICT (id) DO NOTHING`, cfg.NodeID, "Starter worker "+cfg.NodeID[:8], pin)
	if err != nil {
		return errors.New("cannot register the starter worker")
	}
	var ready bool
	err = s.Store.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM clxtch.nodes WHERE id=$1 AND identity_fingerprint=$2
  AND revoked_at IS NULL AND NOT draining AND last_seen_at>now()-interval '45 seconds')`, cfg.NodeID, pin).Scan(&ready)
	if err != nil || !ready {
		return errors.New("waiting for a trusted worker heartbeat")
	}

	server := model.Server{
		NodeID: cfg.NodeID, Name: "My Minecraft Server", Loader: "vanilla", Version: "1.21.9",
		Preset: "balanced", RestartOnCrash: true,
		Limits: model.Limits{CPU: 2000, Memory: 2 << 30, Heap: 1 << 30, Disk: 8 << 30},
	}
	core, err := catalog.Core(ctx, s.Catalog, server.Loader, server.Version, nil)
	if err != nil {
		return fmt.Errorf("cannot resolve the starter Minecraft runtime: %w", err)
	}
	server.Java = core.Java
	args, _ := json.Marshal(server)
	job, err := s.Store.Create(ctx, admin, "first-launch-starter", server, args, store.CreateOptions{
		Starter: true, StartAfterProvision: true,
	})
	if errors.Is(err, store.ErrCapacity) {
		return errors.New("starter worker needs 2 vCPU, 2 GiB RAM, and 8 GiB free quota")
	}
	if err != nil {
		return err
	}
	log.Printf("queued starter Minecraft server (job %s)", job.ID)
	return nil
}
