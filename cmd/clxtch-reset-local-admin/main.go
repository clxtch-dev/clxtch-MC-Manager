// Copyright (c) 2026 clxtch.dev
package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/jackc/pgx/v5"
	"golang.org/x/term"
)

const email = "admin@localhost.test"

func main() {
	if err := reset(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Password updated. Sign in as " + email + ".")
}

func reset() error {
	local := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(local) {
		return fmt.Errorf("cannot locate the local preview")
	}
	secret, err := os.ReadFile(filepath.Join(local, "clxtch", "MC-Manager", "local-preview", "database-app-key"))
	if err != nil {
		return fmt.Errorf("local preview database credentials are unavailable")
	}
	cfg, err := pgx.ParseConfig("postgresql://clxtch_app@127.0.0.1:55432/postgres?sslmode=disable")
	if err != nil {
		return fmt.Errorf("cannot configure the local database connection")
	}
	cfg.Password = strings.TrimSpace(string(secret))
	connect, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	db, err := pgx.ConnectConfig(connect, cfg)
	cancel()
	if err != nil {
		return fmt.Errorf("start the local preview first and leave it running")
	}
	defer db.Close(context.Background())
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("run the reset command in a terminal")
	}
	first, err := readPassword("New password (at least 12 characters): ")
	if err != nil {
		return fmt.Errorf("could not read the password")
	}
	defer clear(first)
	second, err := readPassword("Confirm new password: ")
	if err != nil {
		return fmt.Errorf("could not read the confirmation")
	}
	defer clear(second)
	if !bytes.Equal(first, second) {
		return fmt.Errorf("passwords did not match")
	}
	hash, err := auth.Hash(string(first))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("cannot start the reset transaction")
	}
	defer tx.Rollback(context.Background())
	var id string
	err = tx.QueryRow(ctx, `UPDATE clxtch.users SET password_hash=$1 WHERE lower(email)=$2
  AND platform_admin AND disabled_at IS NULL RETURNING id::text`, hash, email).Scan(&id)
	if err != nil {
		return fmt.Errorf("the active preview administrator account was not found or could not be updated")
	}
	for _, query := range []string{
		`UPDATE clxtch.sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`,
		`UPDATE clxtch.api_credentials SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`,
		`INSERT INTO clxtch.audit_events (actor_id,action,outcome) VALUES ($1,'admin.local_password_reset','succeeded')`,
	} {
		if _, err = tx.Exec(ctx, query, id); err != nil {
			return fmt.Errorf("could not finish the reset transaction")
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("could not commit the reset")
	}
	return nil
}

func readPassword(prompt string) ([]byte, error) {
	fmt.Print(prompt)
	p, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	return p, err
}
