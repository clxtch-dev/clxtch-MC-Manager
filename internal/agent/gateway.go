// Copyright (c) 2026 clxtch.dev
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

type gateSpec struct {
	Server   model.Server
	Port     int
	Sleeping bool
}
type gateway struct {
	listener  net.Listener
	mu        sync.RWMutex
	target    string
	sleeping  bool
	pendingAt time.Time
	slots     chan struct{}
}

func (a *Agent) restoreGateways(ctx context.Context) error {
	dir := filepath.Join(a.Root, ".gateways")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	for _, entry := range files {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, e := os.ReadFile(filepath.Join(dir, entry.Name()))
		if e != nil {
			return e
		}
		var spec gateSpec
		if json.Unmarshal(data, &spec) != nil || !uuid.MatchString(spec.Server.ID) || spec.Port < 25565 || spec.Port > 25664 {
			return errors.New("invalid persisted gateway")
		}
		spec.Server.Port = spec.Port
		g, e := a.openGateway(spec.Server)
		if e != nil {
			return e
		}
		g.mu.Lock()
		g.sleeping = spec.Sleeping
		g.mu.Unlock()
		if !spec.Sleeping {
			address, e := a.gatewayTarget(ctx, spec.Server.ID)
			if e == nil {
				g.mu.Lock()
				g.target = address
				g.mu.Unlock()
			}
		}
	}
	return nil
}
func (a *Agent) openGateway(s model.Server) (*gateway, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gates == nil {
		a.gates = map[string]*gateway{}
	}
	if g := a.gates[s.ID]; g != nil {
		return g, nil
	}
	socket, e := net.Listen("tcp", net.JoinHostPort(a.BindIP, strconv.Itoa(s.Port)))
	if e != nil {
		return nil, errors.New("game gateway port unavailable")
	}
	g := &gateway{listener: socket, slots: make(chan struct{}, 64)}
	a.gates[s.ID] = g
	go g.serve()
	return g, nil
}
func (a *Agent) closeGateway(id string) {
	a.mu.Lock()
	g := a.gates[id]
	delete(a.gates, id)
	a.mu.Unlock()
	if g != nil {
		g.listener.Close()
	}
	os.Remove(filepath.Join(a.Root, ".gateways", id+".json"))
}
func (a *Agent) clearGameTarget(id string) {
	a.mu.Lock()
	g := a.gates[id]
	a.mu.Unlock()
	if g != nil {
		g.mu.Lock()
		g.target = ""
		g.mu.Unlock()
	}
}
func (a *Agent) setGateway(s model.Server, sleeping bool, target string) error {
	if s.SleepAfter == nil || proxy(s) {
		return nil
	}
	g, e := a.openGateway(s)
	if e != nil {
		return e
	}
	if e = atomicJSON(filepath.Join(a.Root, ".gateways", s.ID+".json"), gateSpec{s, s.Port, sleeping}); e != nil {
		return e
	}
	g.mu.Lock()
	g.sleeping = sleeping
	g.target = target
	if target != "" || !sleeping {
		g.pendingAt = time.Time{}
	}
	g.mu.Unlock()
	return nil
}
func (a *Agent) gatewayTarget(ctx context.Context, id string) (string, error) {
	format := "{{.State.Running}}|{{index .Config.Labels \"dev.clxtch.trial\"}}|{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"
	result, e := docker(ctx, "inspect", "--format", format, name(id))
	if e != nil {
		return "", e
	}
	values := strings.Split(result, "|")
	if len(values) != 3 || values[0] != "true" || values[1] != "false" || net.ParseIP(values[2]) == nil {
		return "", errors.New("game target unavailable")
	}
	return net.JoinHostPort(values[2], "25565"), nil
}
func (a *Agent) wakes(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	waiting := make([]string, 0)
	for id, g := range a.gates {
		g.mu.RLock()
		active := g.sleeping && time.Since(g.pendingAt) <= 30*time.Second
		g.mu.RUnlock()
		if active {
			waiting = append(waiting, id)
		}
	}
	writeJSON(w, 200, waiting)
}
func (g *gateway) serve() {
	for {
		conn, e := g.listener.Accept()
		if e != nil {
			return
		}
		select {
		case g.slots <- struct{}{}:
			go func() { defer func() { <-g.slots }(); g.handle(conn) }()
		default:
			conn.Close()
		}
	}
}
func (g *gateway) handle(client net.Conn) {
	defer client.Close()
	client.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(client)
	prefix, state, e := readHandshake(reader)
	if e != nil {
		return
	}
	g.mu.RLock()
	target, sleeping := g.target, g.sleeping
	g.mu.RUnlock()
	if target != "" {
		g.forward(client, reader, prefix, target)
		return
	}
	if state == 1 {
		g.status(client, reader, sleeping)
		return
	}
	if !sleeping {
		g.disconnect(client, "This server is offline.")
		return
	}
	g.mu.Lock()
	if g.target == "" && g.sleeping && time.Since(g.pendingAt) > 2*time.Second {
		g.pendingAt = time.Now()
	}
	g.mu.Unlock()
	deadline := time.Now().Add(24 * time.Second)
	client.SetDeadline(deadline)
	timer := time.NewTicker(350 * time.Millisecond)
	defer timer.Stop()
	for time.Now().Before(deadline) {
		<-timer.C
		g.mu.RLock()
		target = g.target
		active := g.sleeping
		g.mu.RUnlock()
		if target != "" {
			g.forward(client, reader, prefix, target)
			return
		}
		if !active {
			break
		}
	}
	g.disconnect(client, "The server is starting. Please reconnect shortly.")
}
func (g *gateway) forward(client net.Conn, reader io.Reader, prefix []byte, target string) {
	backend, e := net.DialTimeout("tcp", target, 2*time.Second)
	if e != nil {
		g.disconnect(client, "The server is unavailable.")
		return
	}
	defer backend.Close()
	client.SetDeadline(time.Time{})
	finished := make(chan struct{}, 1)
	go func() {
		io.Copy(backend, io.MultiReader(bytes.NewReader(prefix), reader))
		if tcp, ok := backend.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
		finished <- struct{}{}
	}()
	io.Copy(client, backend)
	client.SetDeadline(time.Now())
	select {
	case <-finished:
	case <-time.After(time.Second):
	}
}
func (g *gateway) disconnect(client net.Conn, notice string) {
	client.SetWriteDeadline(time.Now().Add(time.Second))
	raw, _ := json.Marshal(map[string]string{"text": notice})
	writeFrame(client, append([]byte{0}, encodeString(raw)...))
}
func (g *gateway) status(client net.Conn, reader *bufio.Reader, sleeping bool) {
	frame, e := readFrame(reader, 128)
	if e != nil || len(frame) != 1 || frame[0] != 0 {
		return
	}
	label := "Offline"
	if sleeping {
		label = "Sleeping. Join to wake."
	}
	raw, _ := json.Marshal(map[string]any{"version": map[string]any{"name": "clxtch MC-Manager", "protocol": -1},
		"description": map[string]string{"text": label}, "players": map[string]int{"online": 0, "max": 0}})
	writeFrame(client, append([]byte{0}, encodeString(raw)...))
	frame, e = readFrame(reader, 32)
	if e == nil && len(frame) == 9 && frame[0] == 1 {
		writeFrame(client, frame)
	}
}
func readHandshake(reader *bufio.Reader) ([]byte, int, error) {
	frame, e := readFrame(reader, 1024)
	if e != nil {
		return nil, 0, e
	}
	input := bytes.NewReader(frame)
	id, e := readVarint(input)
	if e != nil || id != 0 {
		return nil, 0, errors.New("invalid handshake packet")
	}
	if _, e = readVarint(input); e != nil {
		return nil, 0, e
	}
	size, e := readVarint(input)
	if e != nil || size < 1 || size > 768 || size > input.Len()-3 {
		return nil, 0, errors.New("invalid hostname in handshake")
	}
	input.Seek(int64(size), io.SeekCurrent)
	var port uint16
	if binary.Read(input, binary.BigEndian, &port) != nil {
		return nil, 0, errors.New("invalid game port")
	}
	next, e := readVarint(input)
	if e != nil || input.Len() != 0 || next < 1 || next > 2 {
		return nil, 0, errors.New("unsupported handshake state")
	}
	return append(varint(len(frame)), frame...), next, nil
}
func readVarint(r io.ByteReader) (int, error) {
	var result uint32
	for n := 0; n < 5; n++ {
		b, e := r.ReadByte()
		if e != nil {
			return 0, e
		}
		if n == 4 && b > 15 {
			return 0, errors.New("VarInt overflow")
		}
		result |= uint32(b&127) << uint(n*7)
		if b&128 == 0 {
			return int(int32(result)), nil
		}
	}
	return 0, errors.New("VarInt overflow")
}
func readFrame(r *bufio.Reader, max int) ([]byte, error) {
	length, e := readVarint(r)
	if e != nil || length < 1 || length > max {
		return nil, errors.New("invalid bounded frame")
	}
	result := make([]byte, length)
	_, e = io.ReadFull(r, result)
	return result, e
}
func varint(n int) []byte {
	out := make([]byte, 0, 5)
	for n >= 128 {
		out = append(out, byte(n&127)|128)
		n >>= 7
	}
	return append(out, byte(n))
}
func encodeString(raw []byte) []byte   { return append(varint(len(raw)), raw...) }
func writeFrame(w io.Writer, p []byte) { w.Write(append(varint(len(p)), p...)) }
