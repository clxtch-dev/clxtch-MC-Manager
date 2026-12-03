// Copyright (c) 2026 clxtch.dev
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/agent"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/buildinfo"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/config"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

const version = buildinfo.Version

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version":
			fmt.Println("clxtch MC-Manager node agent " + version + " · clxtch.dev")
		case "help", "--help", "-h":
			fmt.Println("clxtch MC-Manager node agent · clxtch.dev\nRun with no arguments to load environment configuration and serve the node API.")
		default:
			log.Fatal("unknown command")
		}
		return
	}
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	images, e := config.Map[int, string]("CLXTCH_JAVA_IMAGES")
	if e != nil {
		return e
	}
	cpu, e := config.Integer("CLXTCH_NODE_CPU_MILLIS", 4000)
	if e != nil {
		return e
	}
	ram, e := config.Integer("CLXTCH_NODE_MEMORY_BYTES", 8<<30)
	if e != nil {
		return e
	}
	disk, e := config.Integer("CLXTCH_NODE_DISK_BYTES", 64<<30)
	if e != nil {
		return e
	}
	if cpu > 2147483647 {
		return errors.New("CPU allocation is too large")
	}
	node := agent.Agent{Root: config.Optional("CLXTCH_INSTANCE_ROOT", "/srv/clxtch/instances"), Backups: config.Optional("CLXTCH_BACKUP_ROOT", "/srv/clxtch/backups"),
		ID: os.Getenv("CLXTCH_NODE_ID"), Name: config.Optional("CLXTCH_NODE_NAME", "Minecraft node"), Limits: model.Limits{CPU: int(cpu), Memory: ram, Disk: disk},
		Images: images, BindIP: config.Optional("CLXTCH_GAME_BIND", "0.0.0.0")}
	tlsConfig, e := config.TLS(os.Getenv("CLXTCH_AGENT_CA"), os.Getenv("CLXTCH_AGENT_CERT"), os.Getenv("CLXTCH_AGENT_KEY"), true)
	if e != nil {
		return e
	}
	pin, e := hex.DecodeString(os.Getenv("CLXTCH_CONTROL_CERT_SHA256"))
	if e != nil || len(pin) != sha256.Size {
		return errors.New("configured control-plane client certificate SHA-256 is required")
	}
	tlsConfig.VerifyConnection = func(connection tls.ConnectionState) error {
		if len(connection.PeerCertificates) == 0 {
			return errors.New("control-plane client certificate missing")
		}
		actual := sha256.Sum256(connection.PeerCertificates[0].Raw)
		if subtle.ConstantTimeCompare(actual[:], pin) != 1 {
			return errors.New("control-plane client certificate fingerprint mismatch")
		}
		return nil
	}
	prep, done := context.WithTimeout(ctx, 30*time.Second)
	e = node.Prepare(prep)
	done()
	if e != nil {
		return e
	}
	if listen := os.Getenv("CLXTCH_SFTP_LISTEN"); listen != "" {
		if e = node.ServeSFTP(ctx, listen, os.Getenv("CLXTCH_SFTP_HOST"), os.Getenv("CLXTCH_SFTP_HOST_KEY")); e != nil {
			return e
		}
	}
	srv := &http.Server{Addr: config.Optional("CLXTCH_AGENT_LISTEN", "127.0.0.1:9443"), Handler: node.Handler(), TLSConfig: tlsConfig,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		<-ctx.Done()
		end, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		srv.Shutdown(end)
	}()
	log.Printf("clxtch MC-Manager node agent %s · clxtch.dev · listening on %s", version, srv.Addr)
	e = srv.ListenAndServeTLS("", "")
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
