// Copyright (c) 2026 clxtch.dev
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/auth"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/catalog"
	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

var uuid = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")
var safeRoot = regexp.MustCompile("^/[A-Za-z0-9/_-]+$")
var digestImage = regexp.MustCompile("^[A-Za-z0-9._:/-]+@sha256:[a-f0-9]{64}$")

type Agent struct {
	Root       string
	Backups    string
	ID         string
	Name       string
	Limits     model.Limits
	Images     map[int]string
	BindIP     string
	http       *http.Client
	mu         sync.Mutex
	locks      map[string]*sync.Mutex
	sftp       *sftpAccess
	gates      map[string]*gateway
	quotaMount string
}

type record struct {
	ID       string
	Epoch    int64
	Digest   string
	Finished bool
	Result   model.Result
	Failure  string
}

func (a *Agent) Prepare(ctx context.Context) error {
	if !uuid.MatchString(a.ID) || strings.TrimSpace(a.Name) == "" || len(a.Name) > 100 ||
		a.Limits.CPU <= 0 || a.Limits.Memory <= 0 || a.Limits.Disk <= 0 {
		return errors.New("invalid node identity or limits")
	}
	if !safeRoot.MatchString(a.Root) || filepath.Clean(a.Root) != a.Root || !safeRoot.MatchString(a.Backups) ||
		filepath.Clean(a.Backups) != a.Backups || a.Root == a.Backups {
		return errors.New("use distinct absolute Linux paths for instance and backup storage")
	}
	if parsed := net.ParseIP(a.BindIP); parsed == nil || parsed.To4() == nil {
		return errors.New("an IPv4 game bind address is required")
	}
	if len(a.Images) == 0 {
		return errors.New("configure at least one digest-pinned Java image")
	}
	for java, img := range a.Images {
		if java < 8 || !digestImage.MatchString(img) {
			return errors.New("invalid Java image digest")
		}
	}
	if e := os.MkdirAll(a.Root, 0700); e != nil {
		return e
	}
	if e := os.MkdirAll(a.Backups, 0700); e != nil {
		return e
	}
	if _, e := docker(ctx, "info", "--format", "{{.CgroupVersion}}"); e != nil {
		return e
	}
	out, e := docker(ctx, "info", "--format", "{{.CgroupVersion}}/{{.MemoryLimit}}/{{.SwapLimit}}/{{.CPUCfsQuota}}/{{.PidsLimit}}")
	if e != nil {
		return e
	}
	if out != "2/true/true/true/true" {
		return errors.New("Docker requires cgroup v2 and memory, swap, CPU quota and PID controllers")
	}
	mount, e := command(ctx, "findmnt", "--noheadings", "--raw", "--output", "TARGET", "--target", a.Root)
	if e != nil || !filepath.IsAbs(mount) || strings.Contains(mount, "\n") {
		return errors.New("instance filesystem mount could not be resolved")
	}
	state, e := command(ctx, "xfs_quota", "-x", "-c", "state -p", mount)
	if e != nil || !strings.Contains(state, "Accounting: ON") || !strings.Contains(state, "Enforcement: ON") {
		log.Printf("XFS project quota state at %s: %q", mount, state)
		return errors.New("instance root requires XFS project quota accounting and enforcement")
	}
	a.quotaMount = mount
	a.http = catalog.NewClient()
	a.locks = make(map[string]*sync.Mutex)
	return a.restoreGateways(ctx)
}

func command(ctx context.Context, binary string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, binary, args...)
	out, e := c.CombinedOutput()
	if e != nil {
		output := strings.TrimSpace(string(out))
		if len(output) > 4096 {
			output = output[len(output)-4096:]
		}
		log.Printf("%s returned %v: %s", binary, e, output)
		return "", fmt.Errorf("%s operation failed", binary)
	}
	return strings.TrimSpace(string(out)), nil
}
func docker(ctx context.Context, args ...string) (string, error) {
	return command(ctx, "docker", args...)
}
func (a *Agent) lock(id string) func() {
	a.mu.Lock()
	l := a.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		a.locks[id] = l
	}
	a.mu.Unlock()
	l.Lock()
	return l.Unlock
}
func name(id string) string            { return "clxtch-" + id }
func (a *Agent) home(id string) string { return filepath.Join(a.Root, id) }
func (a *Agent) data(id string) string { return filepath.Join(a.home(id), "data") }
func pathExists(path string) bool      { _, e := os.Stat(path); return e == nil }

func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /identity", func(w http.ResponseWriter, r *http.Request) {
		info := map[string]any{"id": a.ID, "name": a.Name, "limits": a.Limits}
		if a.sftp != nil {
			info["sftp"] = a.sftp.Info
		}
		writeJSON(w, 200, info)
	})
	mux.HandleFunc("PUT /sftp/credentials", a.updateSFTP)
	mux.HandleFunc("GET /wakes", a.wakes)
	mux.HandleFunc("POST /operations", a.operation)
	mux.HandleFunc("GET /instances/{id}/telemetry", a.telemetry)
	mux.HandleFunc("GET /instances/{id}/state", a.readState)
	mux.HandleFunc("GET /instances/{id}/console", a.console)
	mux.HandleFunc("GET /instances/{id}/files", a.listFiles)
	mux.HandleFunc("GET /instances/{id}/file", a.readFile)
	mux.HandleFunc("GET /instances/{id}/players", a.players)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func atomicJSON(path string, v any) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".state-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = json.NewEncoder(f).Encode(v); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

func (a *Agent) operation(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 40<<20)
	var op model.Operation
	if json.NewDecoder(r.Body).Decode(&op) != nil || !uuid.MatchString(op.Server.ID) || !uuid.MatchString(op.ID) ||
		op.Server.NodeID != a.ID || op.Port < 25565 || op.Port > 25664 || op.Epoch < 1 {
		http.Error(w, "invalid operation", 400)
		return
	}
	unlock := a.lock(op.Server.ID)
	defer unlock()
	a.runOperation(w, r, op)
}

func (a *Agent) runOperation(w http.ResponseWriter, r *http.Request, op model.Operation) {
	dir := a.home(op.Server.ID)
	journals := filepath.Join(a.Root, ".journal")
	if e := os.MkdirAll(journals, 0700); e != nil {
		http.Error(w, "journal unavailable", 503)
		return
	}
	journal := filepath.Join(journals, op.Server.ID+".json")
	// The control plane may refresh observed state while retrying. Fence the request type and payload.
	hash := sha256.Sum256(append([]byte(op.Kind+"|"+op.ID+"|"), op.Arguments...))
	digest := hex.EncodeToString(hash[:])
	var previous record
	if saved, e := os.ReadFile(journal); e == nil {
		if json.Unmarshal(saved, &previous) != nil {
			http.Error(w, "journal is damaged", 503)
			return
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		http.Error(w, "journal unavailable", 503)
		return
	}
	if op.Epoch < previous.Epoch || op.Epoch == previous.Epoch && (op.ID != previous.ID || digest != previous.Digest) {
		http.Error(w, "stale or conflicting operation", 409)
		return
	}
	if previous.ID == op.ID && previous.Finished {
		writeJSON(w, 200, previous)
		return
	}
	if previous.ID == op.ID && (op.Kind == "command" || op.Kind == "player") {
		previous.Finished = true
		previous.Failure = "delivery could not be confirmed"
		if atomicJSON(journal, previous) != nil {
			http.Error(w, "journal unavailable", 503)
			return
		}
		writeJSON(w, 200, previous)
		return
	}
	if previous.ID != "" && previous.ID != op.ID && !previous.Finished {
		http.Error(w, "earlier operation requires reconciliation", 409)
		return
	}
	current := record{ID: op.ID, Epoch: op.Epoch, Digest: digest}
	if e := atomicJSON(journal, current); e != nil {
		http.Error(w, "journal unavailable", 503)
		return
	}
	timeout, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 12*time.Minute)
	defer cancel()
	if previous.ID == op.ID && (op.Kind == "content_install" || op.Kind == "content_remove" || op.Kind == "update_apply") &&
		pathExists(a.backupPath(op.Server.ID, op.ID)) {
		server := op.Server
		server.Port = op.Port
		if _, e := a.replaceTree(timeout, server, op.ID, a.backupPath(server.ID, op.ID)); e != nil {
			http.Error(w, "interrupted update requires recovery", 503)
			return
		}
	}
	result, err := a.execute(timeout, op, dir)
	current.Result = result
	current.Finished = true
	if err != nil {
		current.Failure = err.Error()
	}
	if e := atomicJSON(journal, current); e != nil {
		http.Error(w, "result could not be committed", 503)
		return
	}
	writeJSON(w, 200, current)
}

func (a *Agent) quota(ctx context.Context, path string, port int, disk int64) error {
	if disk < 64<<20 || disk > a.Limits.Disk {
		return errors.New("disk allocation outside node limits")
	}
	project := strconv.Itoa(100000 + port)
	if _, e := command(ctx, "xfs_quota", "-x", "-c", "project -s -p "+path+" "+project, a.quotaMount); e != nil {
		return e
	}
	if _, e := command(ctx, "xfs_quota", "-x", "-c", fmt.Sprintf("limit -p bhard=%dk ihard=262144 %s", disk/1024, project), a.quotaMount); e != nil {
		return e
	}
	return nil
}

func (a *Agent) readyStorage(ctx context.Context, s model.Server, dir string) error {
	if s.CPU <= 0 || s.CPU > a.Limits.CPU || s.Memory < 256<<20 || s.Memory > a.Limits.Memory ||
		s.Heap < 128<<20 || s.Memory-s.Heap < 128<<20 {
		return errors.New("invalid memory or CPU allocation")
	}
	if _, ok := a.Images[s.Java]; !ok {
		return fmt.Errorf("Java %d image is unavailable", s.Java)
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	if e := a.quota(ctx, dir, s.Port, s.Disk); e != nil {
		return e
	}
	data := filepath.Join(dir, "data")
	if e := os.MkdirAll(data, 0750); e != nil {
		return e
	}
	return os.Chown(data, 10001, 10001)
}

func stableFile(path string, content []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = f.Chmod(mode); e != nil {
		return e
	}
	if _, e = f.Write(content); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

func (a *Agent) provision(ctx context.Context, s model.Server, dir string) (model.Result, error) {
	fail := model.Result{State: "failed"}
	if e := a.readyStorage(ctx, s, dir); e != nil {
		return fail, e
	}
	data := a.data(s.ID)
	target := filepath.Join(data, "server.jar")
	var metadata struct{ Version string }
	if saved, e := os.ReadFile(filepath.Join(dir, "core.json")); e == nil {
		if json.Unmarshal(saved, &metadata) != nil {
			return fail, errors.New("runtime metadata is damaged")
		}
	}
	if !pathExists(target) {
		release, e := catalog.Core(ctx, a.http, s.Loader, s.Version, s.LoaderVersion)
		if e != nil {
			return fail, e
		}
		if release.Java != s.Java {
			return fail, errors.New("requested Java major does not match artifact metadata")
		}
		if _, e = catalog.Save(ctx, a.http, release, target, min(s.Disk/2, 1<<30)); e != nil {
			return fail, e
		}
		if release.Installer {
			if e = os.Chmod(target, 0644); e == nil {
				e = a.runInstaller(ctx, s, data, release)
			}
			if e != nil {
				os.Remove(target)
				return fail, e
			}
		}
		metadata.Version = release.Version
		if e = atomicJSON(filepath.Join(dir, "core.json"), metadata); e != nil {
			return fail, e
		}
	}
	if !proxy(s) {
		if e := stableFile(filepath.Join(data, "eula.txt"), []byte("eula=true\n"), 0644); e != nil {
			return fail, e
		}
		if !pathExists(filepath.Join(dir, "rcon.token")) {
			if e := stableFile(filepath.Join(dir, "rcon.token"), []byte(auth.Token()), 0600); e != nil {
				return fail, e
			}
		}
		if e := a.properties(s); e != nil {
			return fail, e
		}
	}
	if e := os.Chmod(filepath.Join(data, "server.jar"), 0644); e != nil {
		return fail, e
	}
	result := model.Result{State: "stopped"}
	if err := a.setGateway(s, false, ""); err != nil {
		return fail, err
	}
	if metadata.Version != "" {
		strong, legacy, size, e := measureArtifact(target)
		if e != nil {
			return fail, e
		}
		source := s.Loader
		if source == "vanilla" {
			source = "mojang"
		}
		result.Data = map[string]any{"files": []map[string]any{{"path": "server.jar", "source": source, "project": s.Version,
			"version": metadata.Version, "ref": strong, "label": metadata.Version, "kind": "core", "policy": "notify_only",
			"sha512": strong, "sha1": legacy, "bytes": size}}}
	}
	return result, nil
}

func (a *Agent) properties(s model.Server) error {
	token, e := os.ReadFile(filepath.Join(a.home(s.ID), "rcon.token"))
	if e != nil {
		return e
	}
	root, e := os.OpenRoot(a.data(s.ID))
	if e != nil {
		return e
	}
	defer root.Close()
	var existing string
	if f, e := root.Open("server.properties"); e == nil {
		data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
		f.Close()
		if err != nil || len(data) > 1<<20 {
			return errors.New("invalid server.properties")
		}
		existing = string(data)
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	lines := strings.Split(existing, "\n")
	output := make([]string, 0, len(lines)+5)
	protected := map[string]bool{"enable-rcon": true, "rcon.port": true, "rcon.password": true, "server-ip": true, "server-port": true}
	for _, line := range lines {
		key, _, _ := strings.Cut(strings.TrimSpace(line), "=")
		if line != "" && !protected[key] && !strings.HasPrefix(key, "management-server-") {
			output = append(output, line)
		}
	}
	output = append(output, "enable-rcon=true", "rcon.port=25575", "rcon.password="+string(token), "server-ip=", "server-port=25565")
	if management(s) {
		output = append(output, "management-server-enabled=true", "management-server-host=0.0.0.0", "management-server-port=25576",
			"management-server-tls-enabled=false", "management-server-secret="+managementToken(token))
	}
	filename := filepath.Join(a.data(s.ID), "server.properties")
	if e = stableFile(filename, []byte(strings.Join(output, "\n")+"\n"), 0600); e != nil {
		return e
	}
	return os.Chown(filename, 10001, 10001)
}

func (a *Agent) inspect(ctx context.Context, id string) (string, error) {
	out, e := docker(ctx, "container", "ls", "-a", "--filter", "name=^/"+name(id)+"$", "--format", "{{.State}}")
	if e != nil {
		return "", e
	}
	if strings.Contains(out, "\n") {
		return "", errors.New("ambiguous container identity")
	}
	return out, nil
}

func (a *Agent) start(ctx context.Context, s model.Server) error {
	return a.startMode(ctx, s, true)
}

func (a *Agent) startMode(ctx context.Context, s model.Server, publish bool) error {
	if !publish {
		a.clearGameTarget(s.ID)
	}
	running, e := a.inspect(ctx, s.ID)
	if e != nil {
		return e
	}
	if running == "running" {
		if !publish || s.SleepAfter == nil {
			return nil
		}
		address, err := a.gatewayTarget(ctx, s.ID)
		if err != nil {
			return err
		}
		return a.setGateway(s, false, address)
	}
	if !pathExists(filepath.Join(a.data(s.ID), "server.jar")) {
		return errors.New("server has not been provisioned")
	}
	if !proxy(s) {
		if e = a.properties(s); e != nil {
			return e
		}
	}
	if running != "" {
		if _, e = docker(ctx, "rm", name(s.ID)); e != nil {
			return e
		}
	}
	network := name(s.ID)
	networks, e := docker(ctx, "network", "ls", "--filter", "name=^"+network+"$", "--format", "{{.Name}}")
	if e != nil {
		return e
	}
	if networks == "" {
		if _, e = docker(ctx, "network", "create", "--label", "dev.clxtch.instance="+s.ID, network); e != nil {
			return e
		}
	}
	gamePort := 25565
	if proxy(s) {
		gamePort = 25577
	}
	image := a.Images[s.Java]
	args := []string{"run", "-di", "--name", name(s.ID), "--label", "org.opencontainers.image.vendor=clxtch.dev",
		"--label", "dev.clxtch.trial=" + strconv.FormatBool(!publish),
		"--label", "dev.clxtch.loader=" + s.Loader,
		"--label", "dev.clxtch.instance=" + s.ID, "--network", network, "--user", "10001:10001", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges=true", "--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m",
		"--pids-limit", "384", "--cpus", fmt.Sprintf("%.3f", float64(s.CPU)/1000), "--memory", strconv.FormatInt(s.Memory, 10),
		"--memory-swap", strconv.FormatInt(s.Memory, 10), "--log-driver", "local", "--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--mount", "type=bind,src=" + a.data(s.ID) + ",dst=/data"}
	if publish && s.SleepAfter == nil {
		args = append(args, "-p", fmt.Sprintf("%s:%d:%d", a.BindIP, s.Port, gamePort))
	}
	args = append(args, "-w", "/data", "--entrypoint", "java", image, "-Xms128m", fmt.Sprintf("-Xmx%d", s.Heap), "-XX:+UseG1GC")
	if s.Preset == "aikar" && s.Java >= 17 {
		args = append(args, "-XX:+ParallelRefProcEnabled", "-XX:MaxGCPauseMillis=200", "-XX:+DisableExplicitGC", "-XX:G1ReservePercent=20")
	}
	launch, e := launchArgs(a.data(s.ID), s)
	if e != nil {
		return e
	}
	args = append(args, launch...)
	if !proxy(s) {
		args = append(args, "nogui")
	}
	_, e = docker(ctx, args...)
	if e != nil {
		return e
	}
	if e = a.waitReady(ctx, s); e != nil {
		return e
	}
	if publish && s.SleepAfter != nil {
		address, e := a.gatewayTarget(ctx, s.ID)
		if e != nil {
			return e
		}
		return a.setGateway(s, false, address)
	}
	return nil
}

func (a *Agent) waitReady(ctx context.Context, s model.Server) error {
	wait, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			return errors.New("Minecraft readiness deadline exceeded")
		case <-tick.C:
			state, e := a.inspect(wait, s.ID)
			if e != nil {
				return e
			}
			if state != "running" {
				return errors.New("Minecraft exited during startup")
			}
			if proxy(s) {
				host, e := docker(wait, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name(s.ID))
				if e != nil || net.ParseIP(host) == nil {
					continue
				}
				conn, e := net.DialTimeout("tcp", net.JoinHostPort(host, "25577"), time.Second)
				if e == nil {
					conn.Close()
					return nil
				}
			} else if _, e = a.rcon(wait, s.ID, "list"); e == nil {
				return nil
			}
		}
	}
}

func (a *Agent) stop(ctx context.Context, s model.Server, force bool) error {
	state, e := a.inspect(ctx, s.ID)
	if e != nil || state != "running" {
		return e
	}
	if force {
		_, e = docker(ctx, "kill", name(s.ID))
		return e
	}
	if proxy(s) {
		_, e = docker(ctx, "kill", "--signal", "SIGTERM", name(s.ID))
	} else {
		_, e = a.rcon(ctx, s.ID, "stop")
	}
	if e != nil {
		state, check := a.inspect(ctx, s.ID)
		if check != nil || state == "running" {
			return errors.New("graceful stop could not be dispatched")
		}
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		state, e = a.inspect(wait, s.ID)
		if e == nil && state != "running" {
			return nil
		}
		select {
		case <-wait.Done():
			return errors.New("graceful stop deadline exceeded")
		case <-tick.C:
		}
	}
}

func (a *Agent) execute(ctx context.Context, op model.Operation, dir string) (model.Result, error) {
	s := op.Server
	s.Port = op.Port
	var args struct {
		Action, Command, SourceServerID, BackupID, Path, Data, IfMatch, SHA512 string
		Create                                                                 bool
	}
	if e := json.Unmarshal(op.Arguments, &args); e != nil {
		return model.Result{}, errors.New("invalid operation arguments")
	}
	switch op.Kind {
	case "provision":
		return a.provision(ctx, s, dir)
	case "clone":
		return a.clone(ctx, s, op.ID, args.SourceServerID)
	case "power":
		switch args.Action {
		case "start":
			if s.State == "provisioning" || !pathExists(filepath.Join(a.data(s.ID), "server.jar")) {
				res, e := a.provision(ctx, s, dir)
				if e != nil {
					return res, e
				}
			}
			if e := a.start(ctx, s); e != nil {
				return model.Result{State: "failed"}, e
			}
			return model.Result{State: "running"}, nil
		case "stop", "kill":
			if e := a.stop(ctx, s, args.Action == "kill"); e != nil {
				return model.Result{}, e
			}
			if e := a.setGateway(s, false, ""); e != nil {
				return model.Result{}, e
			}
			return model.Result{State: "stopped"}, nil
		case "sleep":
			if s.SleepAfter == nil || proxy(s) {
				return model.Result{}, errors.New("sleep is unsupported")
			}
			count, e := a.onlineCount(ctx, s.ID)
			if e != nil || count != 0 {
				return model.Result{}, errors.New("players remain online or cannot be counted")
			}
			if e := a.stop(ctx, s, false); e != nil {
				return model.Result{}, e
			}
			if e := a.setGateway(s, true, ""); e != nil {
				return model.Result{}, e
			}
			return model.Result{State: "sleeping"}, nil
		case "restart":
			if e := a.stop(ctx, s, false); e != nil {
				return model.Result{}, e
			}
			if e := a.start(ctx, s); e != nil {
				return model.Result{State: "failed"}, e
			}
			return model.Result{State: "running"}, nil
		}
	case "delete":
		if e := a.stop(ctx, s, false); e != nil {
			return model.Result{}, e
		}
		state, e := a.inspect(ctx, s.ID)
		if e != nil {
			return model.Result{}, e
		}
		if state != "" {
			if _, e = docker(ctx, "rm", name(s.ID)); e != nil {
				return model.Result{}, e
			}
		}
		networks, e := docker(ctx, "network", "ls", "--filter", "name=^"+name(s.ID)+"$", "--format", "{{.Name}}")
		if e != nil {
			return model.Result{}, e
		}
		if networks != "" {
			if _, e = docker(ctx, "network", "rm", name(s.ID)); e != nil {
				return model.Result{}, e
			}
		}
		a.closeGateway(s.ID)
		return model.Result{State: "deleting"}, os.RemoveAll(dir)
	case "command", "player":
		if proxy(s) && op.Kind == "command" {
			return model.Result{Data: map[string]any{"output": "Command sent to the proxy console."}}, a.stdin(ctx, s.ID, args.Command)
		}
		output, e := a.rcon(ctx, s.ID, args.Command)
		if e != nil {
			return model.Result{}, e
		}
		if len(output) > 16000 {
			output = output[:16000]
		}
		return model.Result{Data: map[string]any{"output": strings.ToValidUTF8(output, "�")}}, nil
	case "backup":
		return a.backup(ctx, s, op.ID)
	case "restore":
		return a.restore(ctx, s, op.ID, args.BackupID, args.SHA512)
	case "backup_delete":
		if !uuid.MatchString(args.BackupID) {
			return model.Result{}, errors.New("invalid backup ID")
		}
		e := os.Remove(a.backupPath(s.ID, args.BackupID))
		if errors.Is(e, os.ErrNotExist) {
			e = nil
		}
		return model.Result{}, e
	case "file_write":
		return a.writeFile(ctx, s, args.Path, args.Data, args.IfMatch, args.Create)
	case "file_actions":
		return a.fileActions(ctx, s, op.Arguments)
	case "content_install", "content_remove", "update_apply":
		return a.installContent(ctx, s, op.ID, op.Arguments)
	case "reconcile":
		return a.reconcile(s.ID)
	case "presentation":
		return a.presentation(ctx, s, op.Arguments)
	}
	return model.Result{}, errors.New("unsupported operation")
}
