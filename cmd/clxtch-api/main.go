// Copyright (c) 2026 clxtch.dev
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/buildinfo"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/config"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/control"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

const version = buildinfo.Version

func main() {
	if len(os.Args) == 1 {
		active, err := runAsService()
		if err != nil {
			log.Fatal(err)
		}
		if active {
			return
		}
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version":
			fmt.Println("clxtch MC-Manager API " + version + " · clxtch.dev")
			return
		case "help", "--help", "-h":
			fmt.Println("clxtch MC-Manager API · clxtch.dev\n  clxtch-api admin bootstrap EMAIL  (reads the password from stdin)\n  clxtch-api                        (runs the control plane)")
			return
		}
		if len(os.Args) != 4 || os.Args[1] != "admin" || os.Args[2] != "bootstrap" {
			log.Fatal("unknown command")
		}
	}
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runContext(ctx)
}

func runContext(ctx context.Context) error {
	dsn, e := config.Secret("CLXTCH_DATABASE_URL")
	if e != nil {
		return e
	}
	settings, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		return errors.New("invalid database DSN")
	}
	settings.MaxConns = min(settings.MaxConns, 24)
	pool, e := pgxpool.NewWithConfig(ctx, settings)
	if e != nil {
		return errors.New("cannot initialize database pool")
	}
	defer pool.Close()
	connect, done := context.WithTimeout(ctx, 10*time.Second)
	e = pool.Ping(connect)
	done()
	if e != nil {
		return errors.New("database connection failed")
	}
	var migration int
	if e = pool.QueryRow(ctx, "SELECT max(version) FROM clxtch.schema_migrations").Scan(&migration); e != nil || migration < 1 {
		return errors.New("run the database migration first")
	}
	s := &control.Control{Store: &store.Store{DB: pool, GameHost: os.Getenv("CLXTCH_GAME_HOST")}}
	if len(os.Args) == 4 {
		fmt.Fprintln(os.Stderr, "Provide the initial administrator password on stdin.")
		input, e := io.ReadAll(io.LimitReader(os.Stdin, 1024))
		if e != nil {
			return e
		}
		if e = s.Bootstrap(ctx, os.Args[3], strings.TrimRight(string(input), "\r\n")); e != nil {
			return e
		}
		fmt.Println("clxtch MC-Manager administrator created · clxtch.dev")
		return nil
	}
	key, e := config.Secret("CLXTCH_SESSION_KEY")
	if e != nil {
		return e
	}
	s.Key, e = base64.StdEncoding.DecodeString(key)
	if e != nil {
		return errors.New("invalid session key encoding")
	}
	if os.Getenv("CLXTCH_SECRET_KEY") != "" || os.Getenv("CLXTCH_SECRET_KEY_FILE") != "" {
		secret, err := config.Secret("CLXTCH_SECRET_KEY")
		if err != nil {
			return err
		}
		s.SecretKey, err = base64.StdEncoding.DecodeString(secret)
		if err != nil || len(s.SecretKey) != 32 {
			return errors.New("invalid secret encryption key")
		}
	}
	s.UploadDir = os.Getenv("CLXTCH_UPLOAD_ROOT")
	if s.UploadDir != "" {
		if e = os.MkdirAll(s.UploadDir, 0700); e != nil {
			return errors.New("upload directory unavailable")
		}
	}
	s.Origin = config.Optional("CLXTCH_ORIGIN", "https://localhost:8443")
	s.LocalPreview = os.Getenv("CLXTCH_LOCAL_PREVIEW") == "true"
	s.WebDir = config.Optional("CLXTCH_WEB_DIR", "web/dist")
	s.Nodes, e = config.Map[string, string]("CLXTCH_NODES")
	if e != nil {
		return e
	}
	if settings := os.Getenv("CLXTCH_STARTER"); settings != "" {
		s.Starter = &control.StarterConfig{}
		if json.Unmarshal([]byte(settings), s.Starter) != nil {
			return errors.New("invalid CLXTCH_STARTER configuration")
		}
	}
	if len(s.Nodes) > 0 {
		tls, e := config.TLS(os.Getenv("CLXTCH_AGENT_CA"), os.Getenv("CLXTCH_AGENT_CLIENT_CERT"), os.Getenv("CLXTCH_AGENT_CLIENT_KEY"), false)
		if e != nil {
			return e
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = tls
		transport.Proxy = nil
		transport.ResponseHeaderTimeout = 12 * time.Minute
		s.Client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if e = s.Initialize(); e != nil {
		return e
	}
	cert, keyPath := os.Getenv("CLXTCH_HTTPS_CERT"), os.Getenv("CLXTCH_HTTPS_KEY")
	listen := config.Optional("CLXTCH_LISTEN", "127.0.0.1:8443")
	if s.LocalPreview {
		// Initialize validated an exact localhost origin. Never apply an external bind in preview mode.
		listen = "127.0.0.1:" + strings.TrimPrefix(s.Origin, "http://localhost:")
	}
	s.Run(ctx)
	srv := &http.Server{Addr: listen, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		<-ctx.Done()
		end, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		srv.Shutdown(end)
	}()
	log.Printf("clxtch MC-Manager API %s · clxtch.dev · listening on %s", version, srv.Addr)
	if s.LocalPreview {
		e = srv.ListenAndServe()
	} else if cert != "" && keyPath != "" {
		e = srv.ListenAndServeTLS(cert, keyPath)
	} else if os.Getenv("CLXTCH_BEHIND_TLS_PROXY") == "true" {
		e = srv.ListenAndServe()
	} else {
		return errors.New("configure an HTTPS certificate or an explicit TLS reverse proxy")
	}
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
