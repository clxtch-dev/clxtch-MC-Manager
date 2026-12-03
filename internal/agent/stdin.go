// Copyright (c) 2026 clxtch.dev
package agent

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// stdin sends one line to the Docker attach stream. The outcome describes transport
// acceptance only. A connection loss after sending bytes may mean the command ran.
func (a *Agent) stdin(ctx context.Context, id, input string) error {
	if strings.TrimSpace(input) == "" || len(input) > 2048 || strings.ContainsAny(input, "\x00\r\n") {
		return errors.New("invalid Minecraft command")
	}
	dial := net.Dialer{Timeout: 2 * time.Second}
	conn, e := dial.DialContext(ctx, "unix", "/var/run/docker.sock")
	if e != nil {
		return errors.New("local Docker attach stream is unavailable")
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	url := "http://localhost/containers/" + name(id) + "/attach?stream=1&stdin=1&stdout=0&stderr=0"
	request, e := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if e != nil {
		return e
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "tcp")
	if e = request.Write(conn); e != nil {
		return errors.New("Minecraft command delivery could not be confirmed")
	}
	response, e := http.ReadResponse(bufio.NewReader(conn), request)
	if e != nil {
		return errors.New("Docker did not accept the attach stream")
	}
	if response.StatusCode != http.StatusSwitchingProtocols && response.StatusCode != http.StatusOK {
		response.Body.Close()
		return errors.New("Docker rejected the attach stream")
	}
	if _, e = io.WriteString(conn, input+"\n"); e != nil {
		return errors.New("Minecraft command delivery could not be confirmed")
	}
	return nil
}
