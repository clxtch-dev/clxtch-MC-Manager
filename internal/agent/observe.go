// Copyright (c) 2026 clxtch.dev
package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func packet(w io.Writer, id, kind int32, value string) error {
	data := make([]byte, 14+len(value))
	binary.LittleEndian.PutUint32(data, uint32(len(data)-4))
	binary.LittleEndian.PutUint32(data[4:], uint32(id))
	binary.LittleEndian.PutUint32(data[8:], uint32(kind))
	copy(data[12:], value)
	_, e := w.Write(data)
	return e
}
func readPacket(r io.Reader) (int32, int32, string, error) {
	var length int32
	if e := binary.Read(r, binary.LittleEndian, &length); e != nil {
		return 0, 0, "", e
	}
	if length < 10 || length > 64<<10 {
		return 0, 0, "", errors.New("invalid RCON packet")
	}
	data := make([]byte, length)
	if _, e := io.ReadFull(r, data); e != nil {
		return 0, 0, "", e
	}
	if data[length-2] != 0 || data[length-1] != 0 {
		return 0, 0, "", errors.New("invalid RCON terminator")
	}
	return int32(binary.LittleEndian.Uint32(data)), int32(binary.LittleEndian.Uint32(data[4:])), string(data[8 : length-2]), nil
}
func (a *Agent) rcon(ctx context.Context, id, input string) (string, error) {
	if input == "" || len(input) > 2048 || strings.ContainsAny(input, "\x00\r\n") {
		return "", errors.New("invalid Minecraft command")
	}
	token, e := os.ReadFile(filepath.Join(a.home(id), "rcon.token"))
	if e != nil {
		return "", errors.New("RCON is unavailable for this loader")
	}
	address, e := docker(ctx, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name(id))
	if e != nil || net.ParseIP(address) == nil {
		return "", errors.New("Minecraft control network unavailable")
	}
	dial := net.Dialer{Timeout: 2 * time.Second}
	conn, e := dial.DialContext(ctx, "tcp", net.JoinHostPort(address, "25575"))
	if e != nil {
		return "", errors.New("Minecraft control connection unavailable")
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	if e = packet(conn, 1, 3, string(token)); e != nil {
		return "", errors.New("RCON authentication failed")
	}
	authenticated := false
	for range 2 {
		id, kind, _, e := readPacket(conn)
		if e != nil || id != 1 {
			return "", errors.New("RCON authentication failed")
		}
		if kind == 2 {
			authenticated = true
			break
		}
		if kind != 0 {
			return "", errors.New("invalid RCON authentication response")
		}
	}
	if !authenticated {
		return "", errors.New("RCON authentication could not be confirmed")
	}
	if e = packet(conn, 2, 2, input); e != nil {
		return "", errors.New("Minecraft command delivery could not be confirmed")
	}
	identifier, _, response, e := readPacket(conn)
	if e != nil || identifier != 2 {
		if input == "stop" && errors.Is(e, io.EOF) {
			return "", nil
		}
		return "", errors.New("Minecraft command delivery could not be confirmed")
	}
	return response, nil
}

func (a *Agent) telemetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	state, e := a.inspect(r.Context(), id)
	if e != nil {
		http.Error(w, "engine unavailable", 503)
		return
	}
	if state == "running" {
		out, _ := docker(r.Context(), "stats", "--no-stream", "--format", "{{.CPUPerc}}|{{.MemUsage}}", name(id))
		cpu, mem, _ := strings.Cut(out, "|")
		memory, _, _ := strings.Cut(mem, "/")
		var players *int
		if count, e := a.onlineCount(r.Context(), id); e == nil {
			players = &count
		}
		tps, mspt := a.tickMetrics(r.Context(), id)
		writeJSON(w, 200, map[string]any{"state": "running", "rawCpu": strings.TrimSpace(cpu), "rawMemory": strings.TrimSpace(memory), "onlinePlayers": players, "diskBytes": a.diskUse(id), "tps": tps, "mspt": mspt})
		return
	}
	phase := "stopped"
	if state == "restarting" {
		phase = "starting"
	}
	a.mu.Lock()
	g := a.gates[id]
	a.mu.Unlock()
	if phase == "stopped" && g != nil {
		g.mu.RLock()
		if g.sleeping {
			phase = "sleeping"
		}
		g.mu.RUnlock()
	}
	writeJSON(w, 200, map[string]any{"state": phase, "diskBytes": a.diskUse(id)})
}

var listCount = regexp.MustCompile(`(?i)there are ([0-9]+) of a max(?:imum)? of [0-9]+ players online`)

func (a *Agent) onlineCount(ctx context.Context, id string) (int, error) {
	result, e := a.rcon(ctx, id, "list")
	if e != nil {
		return 0, e
	}
	data := listCount.FindStringSubmatch(result)
	if data == nil {
		return 0, errors.New("could not read online player count")
	}
	return strconv.Atoi(data[1])
}

var statusNumber = regexp.MustCompile(`^[ ]*\*?([0-9]+(?:\.[0-9]+)?)`)
var minecraftColour = regexp.MustCompile(`§.`)

func (a *Agent) tickMetrics(ctx context.Context, id string) (*float64, *float64) {
	loader, e := docker(ctx, "inspect", "--format", "{{index .Config.Labels \"dev.clxtch.loader\"}}", name(id))
	if e != nil || loader != "paper" && loader != "purpur" {
		return nil, nil
	}
	read := func(command string) *float64 {
		s, e := a.rcon(ctx, id, command)
		if e != nil {
			return nil
		}
		s = minecraftColour.ReplaceAllString(s, "")
		_, column, ok := strings.Cut(s, ":")
		if !ok {
			return nil
		}
		line := statusNumber.FindStringSubmatch(column)
		if line == nil {
			return nil
		}
		result, e := strconv.ParseFloat(line[1], 64)
		if e != nil || result < 0 {
			return nil
		}
		return &result
	}
	return read("tps"), read("mspt")
}
func (a *Agent) readState(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	state, err := a.inspect(r.Context(), id)
	if err != nil {
		http.Error(w, "engine unavailable", 503)
		return
	}
	if state == "" || state == "exited" || state == "created" || state == "dead" {
		state = "stopped"
	}
	writeJSON(w, 200, map[string]string{"state": state})
}
func (a *Agent) diskUse(id string) *int64 {
	var sum int64
	if filepath.WalkDir(a.data(id), func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.Type().IsRegular() {
			v, e := d.Info()
			if e != nil {
				return e
			}
			sum += v.Size()
		}
		return nil
	}) != nil {
		return nil
	}
	return &sum
}

var playerName = regexp.MustCompile("^[A-Za-z0-9_]{1,16}$")

func nameID(s string) string {
	h := sha256.Sum256([]byte("clxtch-player:" + strings.ToLower(s)))
	h[6] = h[6]&15 | 64
	h[8] = h[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}
func (a *Agent) playerFile(id, file string) ([]model.Player, error) {
	root, e := os.OpenRoot(a.data(id))
	if e != nil {
		return nil, e
	}
	defer root.Close()
	data, e := readContents(root, file, 2<<20)
	if errors.Is(e, os.ErrNotExist) {
		return []model.Player{}, nil
	}
	if e != nil {
		return nil, e
	}
	var entries []struct{ UUID, Name string }
	if e = json.Unmarshal(data, &entries); e != nil {
		return nil, e
	}
	out := make([]model.Player, 0, len(entries))
	for _, p := range entries {
		if playerName.MatchString(p.Name) && uuid.MatchString(strings.ToLower(p.UUID)) {
			out = append(out, model.Player{ID: strings.ToLower(p.UUID), Name: p.Name})
		}
	}
	return out, nil
}
func (a *Agent) players(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	listType := r.URL.Query().Get("list")
	filenames := map[string]string{"banned": "banned-players.json", "operators": "ops.json", "allowlist": "whitelist.json"}
	if filename := filenames[listType]; filename != "" {
		players, e := a.playerFile(id, filename)
		if e != nil {
			http.Error(w, "player roster unavailable", 503)
			return
		}
		writeJSON(w, 200, players)
		return
	}
	var managed []model.Player
	if e := a.managementCall(r.Context(), id, "minecraft:players", &managed); e == nil {
		valid := make([]model.Player, 0, len(managed))
		for _, p := range managed {
			if playerName.MatchString(p.Name) && uuid.MatchString(p.ID) {
				valid = append(valid, p)
			}
		}
		if len(valid) == len(managed) {
			writeJSON(w, 200, valid)
			return
		}
	}
	output, e := a.rcon(r.Context(), id, "list")
	if e != nil {
		http.Error(w, e.Error(), 503)
		return
	}
	_, list, ok := strings.Cut(output, ":")
	players := make([]model.Player, 0)
	cache, _ := a.playerFile(id, "usercache.json")
	ids := map[string]string{}
	for _, p := range cache {
		ids[strings.ToLower(p.Name)] = p.ID
	}
	if ok {
		for _, name := range strings.Split(list, ",") {
			if name = strings.TrimSpace(name); playerName.MatchString(name) {
				identifier := ids[strings.ToLower(name)]
				if identifier == "" {
					identifier = nameID(name)
				}
				players = append(players, model.Player{ID: identifier, Name: name})
			}
		}
	}
	writeJSON(w, 200, players)
}
func (a *Agent) console(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	state, e := a.inspect(r.Context(), id)
	if e != nil || state == "" {
		http.Error(w, "console unavailable", 503)
		return
	}
	args := []string{"logs", "--timestamps", "--tail", "250"}
	if r.URL.Query().Get("follow") == "true" {
		args = append(args, "--follow")
	}
	cmd := exec.CommandContext(r.Context(), "docker", append(args, name(id))...)
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	cmd.Stderr = writer
	if e = cmd.Start(); e != nil {
		http.Error(w, "console unavailable", 503)
		return
	}
	defer reader.Close()
	go func() { writer.CloseWithError(cmd.Wait()) }()
	flush, ok := w.(http.Flusher)
	if !ok {
		cmd.Process.Kill()
		http.Error(w, "stream unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(200)
	flush.Flush()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 8192), 1<<20)
	encoder := json.NewEncoder(w)
	for scanner.Scan() {
		line := strings.ToValidUTF8(scanner.Text(), "�")
		at, body, ok := strings.Cut(line, " ")
		stamp, e := time.Parse(time.RFC3339Nano, at)
		if !ok || e != nil {
			continue
		}
		body = strings.Map(func(r rune) rune {
			if r < 32 && r != '\t' || r == 127 {
				return -1
			}
			return r
		}, body)
		trunc := len(body) > 8192
		if trunc {
			body = strings.ToValidUTF8(body[:8192], "�")
		}
		if encoder.Encode(map[string]any{"at": stamp.UTC(), "line": body, "truncated": trunc}) != nil {
			cmd.Process.Kill()
			return
		}
		flush.Flush()
	}
	if scanner.Err() != nil {
		cmd.Process.Kill()
	}
}
