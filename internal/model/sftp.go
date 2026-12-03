// Copyright (c) 2026 clxtch.dev
package model

import "time"

type SFTPIdentity struct {
	Host               string `json:"host"`
	Port               int    `json:"port"`
	HostKeyFingerprint string `json:"hostKeyFingerprint"`
}
type SFTPGrant struct {
	ID           string
	ServerID     string
	PublicKey    *string
	PasswordHash *string
	Writable     bool
	ExpiresAt    time.Time
}
