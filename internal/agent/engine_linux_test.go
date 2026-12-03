// Copyright (c) 2026 clxtch.dev
package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func TestDockerMinecraft(t *testing.T) {
	root, image := os.Getenv("CLXTCH_ENGINE_TEST_ROOT"), os.Getenv("CLXTCH_ENGINE_TEST_IMAGE")
	if root == "" || image == "" {
		t.Skip("requires a disposable XFS project quota mount and pinned Java image")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	node, id := model.ID(), model.ID()
	v := model.Server{ID: id, NodeID: node, Name: "CI runtime", Loader: "vanilla", Version: "1.21.9", Java: 21, Port: 25565, Preset: "balanced",
		Limits: model.Limits{CPU: 2000, Memory: 2 << 30, Heap: 1 << 30, Disk: 4 << 30}}
	a := &Agent{Root: root, Backups: os.Getenv("CLXTCH_ENGINE_TEST_BACKUPS"), ID: node, Name: "CI", BindIP: "127.0.0.1", Limits: v.Limits, Images: map[int]string{21: image}}
	if e := a.Prepare(ctx); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		docker(c, "rm", "-f", name(id))
		docker(c, "network", "rm", name(id))
	})
	if _, e := a.provision(ctx, v, a.home(id)); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(a.data(id), "server.jar")); e != nil {
		t.Fatal(e)
	}
	if e := a.start(ctx, v); e != nil {
		t.Fatal(e)
	}
	if _, e := a.rcon(ctx, id, "list"); e != nil {
		t.Fatal(e)
	}
	snapshot := model.ID()
	if _, e := a.backup(ctx, v, snapshot); e != nil {
		t.Fatal(e)
	}
	digest, _, e := digestFile(a.backupPath(id, snapshot))
	if e != nil {
		t.Fatal(e)
	}
	if e = a.stop(ctx, v, false); e != nil {
		t.Fatal(e)
	}
	if _, e = a.restore(ctx, v, model.ID(), snapshot, digest); e != nil {
		t.Fatal(e)
	}
}
