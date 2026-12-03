// Copyright (c) 2026 clxtch.dev
package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

var channelPerm = map[string]string{"console": "console.read", "telemetry": "telemetry.read", "state": "server.read", "players": "players.read", "jobs": "server.read"}

func (s *Control) ticket(w http.ResponseWriter, r *http.Request) {
	var request struct{ Channels []string }
	if !readJSON(w, r, &request) {
		return
	}
	if len(request.Channels) < 1 || len(request.Channels) > 5 {
		problem(w, r, 422, "VALIDATION_FAILED", "Choose one or more channels.")
		return
	}
	p := who(r)
	id := r.PathValue("serverId")
	seen := map[string]bool{}
	if _, e := s.Store.Server(r.Context(), id); e != nil {
		s.fail(w, r, e)
		return
	}
	for _, channel := range request.Channels {
		permission := channelPerm[channel]
		if permission == "" || seen[channel] {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid channel selection.")
			return
		}
		if !s.permits(r.Context(), p, id, permission) {
			problem(w, r, 404, "NOT_FOUND", "Stream channel unavailable.")
			return
		}
		seen[channel] = true
	}
	token := auth.Token()
	var expires time.Time
	e := s.Store.DB.QueryRow(r.Context(), `INSERT INTO clxtch.stream_tickets (token_digest,session_id,server_id,channels,expires_at)
 VALUES($1,$2,$3,$4,now()+interval '30 seconds') RETURNING expires_at`, auth.Digest(s.Key, "ws-ticket", token), p.Session, id, request.Channels).Scan(&expires)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 201, map[string]any{"ticket": token, "expiresAt": expires, "subprotocol": "clxtch.v1"})
}

type logLine struct {
	At        time.Time
	Line      string
	Truncated bool
	Sequence  int64
}
type consoleHub struct {
	mu       sync.Mutex
	ID       string
	Sequence int64
	lines    []logLine
	last     time.Time
	cancel   context.CancelFunc
	refs     int
}

func (s *Control) getHub(v model.Server) (*consoleHub, func()) {
	s.hubMu.Lock()
	if s.hubs == nil {
		s.hubs = map[string]*consoleHub{}
	}
	hub := s.hubs[v.ID]
	if hub == nil {
		hub = &consoleHub{ID: model.ID()}
		s.hubs[v.ID] = hub
		ctx, cancel := context.WithCancel(context.Background())
		hub.cancel = cancel
		go s.readConsole(ctx, v, hub)
	}
	hub.refs++
	s.hubMu.Unlock()
	return hub, func() {
		s.hubMu.Lock()
		defer s.hubMu.Unlock()
		hub.refs--
		if hub.refs != 0 {
			return
		}
		time.AfterFunc(time.Minute, func() {
			s.hubMu.Lock()
			defer s.hubMu.Unlock()
			if s.hubs[v.ID] == hub && hub.refs == 0 {
				hub.cancel()
				delete(s.hubs, v.ID)
			}
		})
	}
}
func (s *Control) readConsole(ctx context.Context, v model.Server, h *consoleHub) {
	for ctx.Err() == nil {
		func() {
			response, e := s.agentRequest(ctx, v.NodeID, http.MethodGet, "/instances/"+v.ID+"/console?follow=true", nil)
			if e != nil {
				return
			}
			defer response.Body.Close()
			if response.StatusCode != 200 {
				return
			}
			scanner := bufio.NewScanner(response.Body)
			scanner.Buffer(make([]byte, 16384), 32768)
			h.mu.Lock()
			baseline := h.last
			h.mu.Unlock()
			for scanner.Scan() {
				var line logLine
				if json.Unmarshal(scanner.Bytes(), &line) != nil || !line.At.After(baseline) {
					continue
				}
				h.mu.Lock()
				h.Sequence++
				line.Sequence = h.Sequence
				if line.At.After(h.last) {
					h.last = line.At
				}
				if len(h.lines) == 512 {
					copy(h.lines, h.lines[1:])
					h.lines = h.lines[:511]
				}
				h.lines = append(h.lines, line)
				h.mu.Unlock()
			}
		}()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
func (s *Control) stream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("serverId")
	if !uuid.MatchString(id) || !s.trusted(r) {
		problem(w, r, 403, "FORBIDDEN", "Stream origin or target is invalid.")
		return
	}
	p, e := s.authenticate(r)
	if e != nil || p.Session == "" {
		problem(w, r, 401, "AUTH_REQUIRED", "Sign in to stream events.")
		return
	}
	var token string
	protocol := false
	for _, part := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		part = strings.TrimSpace(part)
		if part == "clxtch.v1" {
			protocol = true
		}
		if t, ok := strings.CutPrefix(part, "ticket."); ok {
			token = t
		}
	}
	if !protocol || len(token) != 43 {
		problem(w, r, 401, "AUTH_REQUIRED", "A valid stream ticket is required.")
		return
	}
	select {
	case s.streamSlots <- struct{}{}:
		defer func() { <-s.streamSlots }()
	default:
		problem(w, r, 429, "RATE_LIMITED", "Too many open streams.")
		return
	}
	var channels []string
	e = s.Store.DB.QueryRow(r.Context(), `UPDATE clxtch.stream_tickets SET consumed_at=now()
 WHERE token_digest=$1 AND session_id=$2 AND server_id=$3 AND expires_at>now() AND consumed_at IS NULL RETURNING channels`,
		auth.Digest(s.Key, "ws-ticket", token), p.Session, id).Scan(&channels)
	if e != nil {
		problem(w, r, 401, "AUTH_REQUIRED", "Ticket expired or was already used.")
		return
	}
	for _, channel := range channels {
		if !s.permits(r.Context(), p, id, channelPerm[channel]) {
			problem(w, r, 404, "NOT_FOUND", "Stream channel unavailable.")
			return
		}
	}
	conn, e := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"clxtch.v1"}, InsecureSkipVerify: true})
	if e != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4096)
	parent, cancel := context.WithCancel(r.Context())
	defer cancel()
	send := func(message any) error {
		ctx, stop := context.WithTimeout(parent, 4*time.Second)
		defer stop()
		return wsjson.Write(ctx, conn, message)
	}
	if send(map[string]any{"type": "hello", "serverId": id, "channels": channels, "heartbeatSeconds": 25}) != nil {
		return
	}
	var resume struct {
		Type         string
		ConsoleAfter *struct{ StreamID, Sequence string }
	}
	first, stop := context.WithTimeout(parent, 5*time.Second)
	e = wsjson.Read(first, conn, &resume)
	stop()
	if e != nil || resume.Type != "resume" {
		conn.Close(websocket.StatusPolicyViolation, "resume required")
		return
	}
	readCtx := conn.CloseRead(parent)
	go func() {
		timer := time.NewTicker(25 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-readCtx.Done():
				return
			case <-timer.C:
				ctx, done := context.WithTimeout(readCtx, 10*time.Second)
				e := conn.Ping(ctx)
				done()
				if e != nil {
					cancel()
					return
				}
			}
		}
	}()
	has := map[string]bool{}
	for _, channel := range channels {
		has[channel] = true
	}
	if resume.ConsoleAfter != nil && !has["console"] {
		conn.Close(websocket.StatusPolicyViolation, "console cursor denied")
		return
	}
	var hub *consoleHub
	var cursor int64
	streamID := ""
	if has["console"] {
		v, e := s.Store.Server(parent, id)
		if e != nil {
			return
		}
		var release func()
		hub, release = s.getHub(v)
		defer release()
		streamID = hub.ID
		if resume.ConsoleAfter != nil {
			cursor, e = strconv.ParseInt(resume.ConsoleAfter.Sequence, 10, 64)
			if e != nil || cursor < 0 || !uuid.MatchString(resume.ConsoleAfter.StreamID) {
				conn.Close(websocket.StatusPolicyViolation, "invalid console cursor")
				return
			}
			streamID = resume.ConsoleAfter.StreamID
		}
	}
	emit := func(kind, channel string, payload any) error {
		return send(map[string]any{"type": kind, "channel": channel, "at": time.Now().UTC(), "payload": payload})
	}
	lastState := ""
	lastJobs := map[string]string{}
	logs := time.NewTicker(200 * time.Millisecond)
	defer logs.Stop()
	metrics := time.NewTicker(3 * time.Second)
	defer metrics.Stop()
	authorize := time.NewTicker(10 * time.Second)
	defer authorize.Stop()
	observations := func() error {
		v, e := s.Store.Server(parent, id)
		if e != nil {
			return e
		}
		if has["telemetry"] {
			ctx, done := context.WithTimeout(parent, 4*time.Second)
			sample := s.sample(ctx, v)
			done()
			if emit("telemetry.sample", "telemetry", sample) != nil {
				return errors.New("stream unavailable")
			}
		}
		if has["state"] && lastState != v.State+strconv.FormatBool(v.Running) {
			lastState = v.State + strconv.FormatBool(v.Running)
			if e = emit("server.state", "state", map[string]any{"state": v.State, "desiredRunning": v.Running, "reason": nil}); e != nil {
				return e
			}
		}
		if has["players"] {
			playerCtx, done := context.WithTimeout(parent, 4*time.Second)
			res, e := s.agentRequest(playerCtx, v.NodeID, "GET", "/instances/"+id+"/players", nil)
			if e == nil {
				var names []model.Player
				e = json.NewDecoder(res.Body).Decode(&names)
				res.Body.Close()
				if e == nil && res.StatusCode == 200 {
					players := make([]model.Player, 0, min(len(names), 500))
					for _, player := range names {
						if len(players) < 500 && namePattern.MatchString(player.Name) && uuid.MatchString(player.ID) {
							players = append(players, player)
						}
					}
					if e = emit("players.online", "players", map[string]any{"players": players, "total": len(names), "complete": len(names) == len(players)}); e != nil {
						done()
						return e
					}
				}
			}
			done()
		}
		if has["jobs"] {
			rows, e := s.Store.DB.Query(parent, `SELECT id::text FROM clxtch.jobs WHERE server_id=$1 AND created_at>now()-interval '10 minutes'
   ORDER BY created_at DESC LIMIT 25`, id)
			if e != nil {
				return e
			}
			jobIDs := make([]string, 0)
			for rows.Next() {
				var key string
				if rows.Scan(&key) == nil {
					jobIDs = append(jobIDs, key)
				}
			}
			rows.Close()
			updated := map[string]string{}
			for _, key := range jobIDs {
				job, e := s.Store.Job(parent, key)
				if e == nil && s.jobAllowed(parent, p, job) {
					updated[key] = job.State
					if lastJobs[key] != job.State {
						if e = emit("job.state", "jobs", map[string]string{"id": key, "state": job.State, "kind": job.Kind}); e != nil {
							return e
						}
					}
				}
			}
			lastJobs = updated
		}
		return nil
	}
	if e = observations(); e != nil {
		return
	}
	for {
		select {
		case <-readCtx.Done():
			return
		case <-parent.Done():
			return
		case <-metrics.C:
			if observations() != nil {
				return
			}
		case <-authorize.C:
			now, e := s.authenticate(r)
			if e != nil {
				conn.Close(websocket.StatusPolicyViolation, "session expired")
				return
			}
			for _, channel := range channels {
				if !s.permits(parent, now, id, channelPerm[channel]) {
					conn.Close(websocket.StatusPolicyViolation, "access revoked")
					return
				}
			}
		case <-logs.C:
			if hub == nil {
				continue
			}
			hub.mu.Lock()
			oldest := hub.Sequence + 1
			if len(hub.lines) > 0 {
				oldest = hub.lines[0].Sequence
			}
			reason := ""
			if streamID != hub.ID || cursor > hub.Sequence {
				reason = "reset"
				cursor = oldest - 1
				streamID = hub.ID
			} else if cursor < oldest-1 {
				reason = "expired"
				cursor = oldest - 1
			}
			lines := make([]logLine, 0)
			for _, line := range hub.lines {
				if line.Sequence > cursor {
					lines = append(lines, line)
				}
				if len(lines) >= 50 {
					break
				}
			}
			hub.mu.Unlock()
			if reason != "" && emit("console.gap", "console", map[string]any{"reason": reason, "streamId": hub.ID, "oldestSequence": strconv.FormatInt(oldest, 10)}) != nil {
				return
			}
			for _, line := range lines {
				if send(map[string]any{"type": "console.line", "channel": "console", "at": line.At, "streamId": hub.ID,
					"sequence": strconv.FormatInt(line.Sequence, 10), "payload": map[string]any{"source": "stdout", "line": line.Line, "truncated": line.Truncated}}) != nil {
					return
				}
				cursor = line.Sequence
			}
		}
	}
}
