// Copyright (c) 2026 clxtch.dev
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

var modernVersion = regexp.MustCompile(`^([0-9]+)\\.([0-9]+)(?:\\.([0-9]+))?$`)

func management(s model.Server) bool {
	if proxy(s) {
		return false
	}
	parts := modernVersion.FindStringSubmatch(s.Version)
	if parts == nil {
		return false
	}
	major, _ := strconv.Atoi(parts[1])
	minor, _ := strconv.Atoi(parts[2])
	patch, _ := strconv.Atoi(parts[3])
	return major >= 26 || major == 1 && (minor > 21 || minor == 21 && patch >= 9)
}
func managementToken(rcon []byte) string {
	hash := sha256.Sum256(append([]byte("minecraft-management:"), rcon...))
	return hex.EncodeToString(hash[:])[:40]
}
func (a *Agent) managementCall(ctx context.Context, id, method string, out any) error {
	secret, e := os.ReadFile(filepath.Join(a.home(id), "rcon.token"))
	if e != nil {
		return e
	}
	address, e := docker(ctx, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name(id))
	if e != nil || net.ParseIP(address) == nil {
		return errors.New("private Minecraft network unavailable")
	}
	ctx, finish := context.WithTimeout(ctx, 2*time.Second)
	defer finish()
	conn, _, e := websocket.Dial(ctx, "ws://"+net.JoinHostPort(address, "25576"),
		&websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{}}, HTTPHeader: http.Header{"Authorization": {"Bearer " + managementToken(secret)}}})
	if e != nil {
		return errors.New("Minecraft management protocol unavailable")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(2 << 20)
	call := func(id int, method string) (json.RawMessage, error) {
		if e := wsjson.Write(ctx, conn, map[string]any{"jsonrpc": "2.0", "id": id, "method": method}); e != nil {
			return nil, e
		}
		for range 15 {
			var answer struct {
				ID     int
				Result json.RawMessage
				Error  json.RawMessage
			}
			if e := wsjson.Read(ctx, conn, &answer); e != nil {
				return nil, e
			}
			if answer.ID != id {
				continue
			}
			if len(answer.Error) > 0 && string(answer.Error) != "null" {
				return nil, errors.New("management method returned an error")
			}
			return answer.Result, nil
		}
		return nil, errors.New("management response unavailable")
	}
	schema, e := call(1, "rpc.discover")
	if e != nil {
		return e
	}
	if !strings.Contains(string(schema), fmt.Sprintf("%q", method)) {
		return errors.New("management method is unsupported")
	}
	result, e := call(2, method)
	if e != nil {
		return e
	}
	return json.Unmarshal(result, out)
}
