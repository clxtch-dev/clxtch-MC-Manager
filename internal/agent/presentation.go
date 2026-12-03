// Copyright (c) 2026 clxtch.dev
package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"strings"
	"unicode/utf16"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func propertyText(label string) string {
	var out strings.Builder
	for _, unit := range utf16.Encode([]rune(label)) {
		if unit < 33 || unit > 126 || unit == '\\' || unit == ':' || unit == '=' || unit == '#' || unit == '!' {
			fmt.Fprintf(&out, "\\u%04x", unit)
		} else {
			out.WriteRune(rune(unit))
		}
	}
	return out.String()
}

func (a *Agent) presentation(ctx context.Context, s model.Server, args []byte) (model.Result, error) {
	var in struct{ MOTD, Icon string }
	if json.Unmarshal(args, &in) != nil || in.MOTD == "" || len(in.MOTD) > 512 || strings.ContainsAny(in.MOTD, "\x00\r\n") {
		return model.Result{}, errors.New("invalid MOTD")
	}
	if proxy(s) {
		return model.Result{}, errors.New("proxy presentation is configured through its native configuration file")
	}
	var icon []byte
	if in.Icon != "" {
		var e error
		icon, e = base64.StdEncoding.DecodeString(in.Icon)
		if e != nil || len(icon) > 1<<20 {
			return model.Result{}, errors.New("invalid server icon")
		}
		config, e := png.DecodeConfig(bytes.NewReader(icon))
		if e != nil || config.Width != 64 || config.Height != 64 {
			return model.Result{}, errors.New("server icon must be a 64×64 PNG")
		}
		if _, e = png.Decode(bytes.NewReader(icon)); e != nil {
			return model.Result{}, errors.New("invalid PNG")
		}
	}
	status, e := a.inspect(ctx, s.ID)
	if e != nil {
		return model.Result{}, e
	}
	if e = a.stop(ctx, s, false); e != nil {
		return model.Result{}, e
	}
	resume := status == "running" || s.Running
	root, e := os.OpenRoot(a.data(s.ID))
	if e != nil {
		return model.Result{}, e
	}
	defer root.Close()
	original, e := readContents(root, "server.properties", 1<<20)
	if e != nil {
		if resume {
			a.start(ctx, s)
		}
		return model.Result{}, e
	}
	lines := strings.Split(string(original), "\n")
	var updated []string
	for _, line := range lines {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "motd=") {
			updated = append(updated, line)
		}
	}
	updated = append(updated, "motd="+propertyText(in.MOTD))
	data := strings.NewReader(strings.Join(updated, "\n") + "\n")
	if e = writeRoot(root, "server.properties", data, 1<<20); e == nil {
		e = a.properties(s)
	}
	if e == nil && icon != nil {
		e = writeRoot(root, "server-icon.png", bytes.NewReader(icon), 1<<20)
	}
	if e != nil {
		writeRoot(root, "server.properties", bytes.NewReader(original), 1<<20)
		a.properties(s)
		if resume {
			a.start(ctx, s)
		}
		return model.Result{}, e
	}
	if resume {
		if e = a.start(ctx, s); e != nil {
			return model.Result{State: "failed"}, e
		}
		return model.Result{State: "running"}, nil
	}
	return model.Result{State: "stopped"}, nil
}
