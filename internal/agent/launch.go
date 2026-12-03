// Copyright (c) 2026 clxtch.dev
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

const launcherFile = ".clxtch-launch"

var installerCoordinate = regexp.MustCompile("^[A-Za-z0-9._+-]{1,128}$")

func proxy(s model.Server) bool     { return s.Loader == "velocity" || s.Loader == "bungeecord" }
func installer(s model.Server) bool { return s.Loader == "forge" || s.Loader == "neoforge" }
func (a *Agent) runInstaller(ctx context.Context, s model.Server, root string, release catalog.Release) error {
	if !installer(s) || !release.Installer || !installerCoordinate.MatchString(release.Coordinate) {
		return errors.New("invalid installer recipe")
	}
	image := a.Images[s.Java]
	if image == "" {
		return errors.New("Java image is unavailable")
	}
	label := name(s.ID) + "-installer"
	existing, e := docker(ctx, "container", "ls", "-a", "--filter", "name=^/"+label+"$", "--format", "{{.Names}}")
	if e != nil {
		return e
	}
	if existing != "" {
		if _, e = docker(ctx, "rm", "-f", label); e != nil {
			return e
		}
	}
	args := []string{"run", "--rm", "--name", label, "--user", "10001:10001",
		"--label", "dev.clxtch.instance=" + s.ID, "--cap-drop", "ALL", "--security-opt", "no-new-privileges=true",
		"--read-only", "--pids-limit", "384", "--cpus", fmt.Sprintf("%.3f", float64(s.CPU)/1000), "--memory", fmt.Sprint(s.Memory),
		"--memory-swap", fmt.Sprint(s.Memory), "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m",
		"--mount", "type=bind,src=" + root + ",dst=/data", "-w", "/data", "--entrypoint", "java", image,
		"-Xmx" + fmt.Sprint(s.Heap), "-jar", "server.jar", "--installServer"}
	if _, e = docker(ctx, args...); e != nil {
		return e
	}
	folder := "libraries/net/minecraftforge/forge"
	if s.Loader == "neoforge" {
		folder = "libraries/net/neoforged/neoforge"
	}
	workspace, e := os.OpenRoot(root)
	if e != nil {
		return e
	}
	defer workspace.Close()
	candidates := []string{folder + "/" + release.Coordinate + "/unix_args.txt"}
	if s.Loader == "forge" {
		candidates = append(candidates, "forge-"+release.Coordinate+".jar", "forge-"+release.Coordinate+"-universal.jar")
	}
	for _, candidate := range candidates {
		if filePath(workspace, candidate, false) != nil {
			continue
		}
		info, e := workspace.Stat(candidate)
		if e != nil || !info.Mode().IsRegular() {
			continue
		}
		return stableFile(filepath.Join(root, launcherFile), []byte(candidate+"\n"), 0644)
	}
	return errors.New("installer did not produce a supported launch file")
}

func launchArgs(rootPath string, s model.Server) ([]string, error) {
	if !installer(s) {
		return []string{"-jar", "server.jar"}, nil
	}
	root, e := os.OpenRoot(rootPath)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if e = filePath(root, launcherFile, false); e != nil {
		return nil, e
	}
	marker, e := root.Open(launcherFile)
	if e != nil {
		return nil, e
	}
	defer marker.Close()
	data, e := io.ReadAll(io.LimitReader(marker, 1025))
	if e != nil || len(data) > 1024 {
		return nil, errors.New("invalid installer launch file")
	}
	p := strings.TrimSpace(string(data))
	if filePath(root, p, false) != nil {
		return nil, errors.New("missing installed launcher")
	}
	if strings.HasPrefix(p, "libraries/net/") && strings.HasSuffix(p, "/unix_args.txt") {
		return []string{"@" + p}, nil
	}
	if !strings.Contains(p, "/") && strings.HasPrefix(p, "forge-") && strings.HasSuffix(p, ".jar") {
		return []string{"-jar", p}, nil
	}
	return nil, errors.New("unsupported installer launch file")
}
