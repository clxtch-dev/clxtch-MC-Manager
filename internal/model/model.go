// Copyright (c) 2026 clxtch.dev
package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

func ID() string {
	data := make([]byte, 16)
	rand.Read(data)
	data[6] = data[6]&0x0f | 0x40
	data[8] = data[8]&0x3f | 0x80
	h := hex.EncodeToString(data)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

type Limits struct {
	CPU    int   `json:"cpuMillis"`
	Memory int64 `json:"memoryBytes,string"`
	Heap   int64 `json:"heapBytes,string"`
	Disk   int64 `json:"diskBytes,string"`
}

type Server struct {
	ID            string  `json:"id"`
	NodeID        string  `json:"nodeId"`
	Name          string  `json:"name"`
	Loader        string  `json:"loader"`
	Version       string  `json:"minecraftVersion"`
	LoaderVersion *string `json:"loaderVersion"`
	Java          int     `json:"javaMajor"`
	Preset        string  `json:"jvmPreset"`
	Limits
	Port            int       `json:"-"`
	State           string    `json:"state"`
	Running         bool      `json:"desiredRunning"`
	RestartOnCrash  bool      `json:"restartOnCrash"`
	UpdateOnRestart bool      `json:"updateOnRestart"`
	SleepAfter      *int      `json:"sleepAfterSeconds"`
	Revision        int64     `json:"specRevision,string"`
	ContentRevision int64     `json:"contentRevision,string"`
	Address         *string   `json:"gameAddress"`
	Created         time.Time `json:"createdAt"`
}

type Operation struct {
	ID        string          `json:"jobId"`
	Epoch     int64           `json:"epoch"`
	Kind      string          `json:"kind"`
	Server    Server          `json:"server"`
	Port      int             `json:"port"`
	Arguments json.RawMessage `json:"arguments"`
}

type Result struct {
	State string         `json:"state,omitempty"`
	Data  map[string]any `json:"data,omitempty"`
}

type Job struct {
	ID        string          `json:"id"`
	ServerID  *string         `json:"serverId"`
	ActorID   *string         `json:"-"`
	Kind      string          `json:"kind"`
	State     string          `json:"state"`
	Created   time.Time       `json:"createdAt"`
	Finished  *time.Time      `json:"finishedAt"`
	Arguments json.RawMessage `json:"-"`
	Result    json.RawMessage `json:"result"`
	Failure   json.RawMessage `json:"failure"`
	Epoch     int64           `json:"-"`
}

type Player struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
