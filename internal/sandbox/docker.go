package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DockerRuntime talks to the Docker Engine API over a unix socket and runs each
// run in a non-privileged container with a bind-mounted per-run workspace.
type DockerRuntime struct {
	opts       Options
	httpClient *http.Client
	mu         sync.Mutex
	apiVersion string
	digest     string
	imageReady bool
}

func newDockerRuntime(opts Options) *DockerRuntime {
	socket := resolveDockerSocket(opts.SocketPath)
	opts.SocketPath = socket
	if opts.NetworkMode == "" {
		opts.NetworkMode = "none"
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 2 * time.Second}
			return d.DialContext(ctx, "unix", socket)
		},
	}
	return &DockerRuntime{opts: opts, httpClient: &http.Client{Transport: tr}}
}

func (d *DockerRuntime) Mode() string { return "docker" }

// resolveDockerSocket finds a reachable unix socket across standard Docker and
// macOS/OrbStack/Docker Desktop/Colima layouts. Explicit config wins, followed
// by DOCKER_HOST, then auto-detected sockets.
func resolveDockerSocket(explicit string) string {
	if p := normalizeUnixSocket(explicit); p != "" {
		return p
	}
	if p := normalizeUnixSocket(os.Getenv("DOCKER_HOST")); p != "" {
		return p
	}
	candidates := []string{"/var/run/docker.sock"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".orbstack", "run", "docker.sock"),
			filepath.Join(home, ".docker", "run", "docker.sock"),
			filepath.Join(home, ".colima", "default", "docker.sock"),
		)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "docker.sock"))
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return c
		}
	}
	return "/var/run/docker.sock"
}

func normalizeUnixSocket(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "unix://") {
		return strings.TrimPrefix(s, "unix://")
	}
	// Reject unsupported remote schemes (tcp://, npipe://, ...) but accept raw
	// socket paths from explicit configuration or DOCKER_HOST.
	if strings.Contains(s, "://") {
		return ""
	}
	return s
}

func (d *DockerRuntime) prefix(ctx context.Context) string {
	d.mu.Lock()
	if d.apiVersion != "" {
		v := d.apiVersion
		d.mu.Unlock()
		return "/v" + v
	}
	d.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/version", nil)
	if err != nil {
		return ""
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var ver struct {
		APIVersion string `json:"ApiVersion"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ver) == nil && ver.APIVersion != "" {
		d.mu.Lock()
		d.apiVersion = ver.APIVersion
		d.mu.Unlock()
		return "/v" + ver.APIVersion
	}
	return ""
}

func (d *DockerRuntime) rawRequest(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return d.httpClient.Do(req)
}

func (d *DockerRuntime) do(ctx context.Context, method, path string, body any, out any) (int, []byte, error) {
	resp, err := d.rawRequest(ctx, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return resp.StatusCode, data, fmt.Errorf("docker %s %s HTTP %d: %s", method, path, resp.StatusCode, msg)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, data, err
		}
	}
	return resp.StatusCode, data, nil
}

func (d *DockerRuntime) imageDigest(ctx context.Context) (string, error) {
	pfx := d.prefix(ctx)
	path := pfx + "/images/" + url.PathEscape(d.opts.Image) + "/json"
	var info struct {
		ID string `json:"Id"`
	}
	status, _, err := d.do(ctx, http.MethodGet, path, nil, &info)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || info.ID == "" {
		return "", errors.New("image inspect returned no digest")
	}
	return info.ID, nil
}

func (d *DockerRuntime) probe(ctx context.Context) error {
	pfx := d.prefix(ctx)
	path := "/_ping"
	if pfx != "" {
		path = pfx + "/_ping"
	}
	status, _, err := d.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("docker ping status %d", status)
	}
	digest, err := d.imageDigest(ctx)
	if err != nil {
		return fmt.Errorf("sandbox image %q not available: %w", d.opts.Image, err)
	}
	d.mu.Lock()
	d.digest = digest
	d.imageReady = true
	d.mu.Unlock()
	return nil
}

func (d *DockerRuntime) Info(ctx context.Context) RuntimeInfo {
	info := RuntimeInfo{Mode: "docker", Image: d.opts.Image, Version: "docker-engine"}
	if err := d.probe(ctx); err != nil {
		info.FallbackReason = err.Error()
		return info
	}
	d.mu.Lock()
	info.Digest = d.digest
	info.SandboxReady = true
	d.mu.Unlock()
	return info
}

func (d *DockerRuntime) containerEnv() []string {
	return []string{
		"PATH=/usr/local/go/bin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/tmp/wb-home",
		"TMPDIR=/tmp",
		"GOCACHE=/tmp/go-cache",
		"GOMODCACHE=/tmp/go-mod",
		"GOPATH=/tmp/go-path",
		"NPM_CONFIG_CACHE=/tmp/npm-cache",
		"CI=true",
	}
}

func (d *DockerRuntime) uidGID() string {
	uid, gid := d.opts.UID, d.opts.GID
	if uid <= 0 {
		uid = os.Getuid()
	}
	if gid <= 0 {
		gid = os.Getgid()
	}
	return strconv.Itoa(uid) + ":" + strconv.Itoa(gid)
}

func (d *DockerRuntime) Acquire(ctx context.Context, req AcquireRequest) (*Lease, error) {
	if err := d.probe(ctx); err != nil {
		return nil, err
	}
	image := d.opts.Image
	if strings.TrimSpace(req.Image) != "" {
		image = d.opts.Image // sandbox image is configured by the operator, never by the model
	}
	workspace, err := prepareWorkspace(d.opts.WorkspaceRoot, req.RunID)
	if err != nil {
		return nil, err
	}
	absWS, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	network := strings.TrimSpace(req.NetworkMode)
	if network == "" {
		network = d.opts.NetworkMode
	}
	if network == "" {
		network = "none"
	}
	labels := map[string]string{"wb.managed": "true", "wb.run_id": req.RunID}
	for k, v := range req.Labels {
		labels[k] = v
	}
	cpu := req.CPUCores
	if cpu <= 0 {
		cpu = d.opts.CPUQuota
	}
	if cpu <= 0 {
		cpu = 1
	}
	memMB := req.MemoryMB
	if memMB <= 0 {
		memMB = d.opts.MemoryMB
	}
	if memMB <= 0 {
		memMB = 2048
	}
	containerName := "wb-run-" + sanitizeRunID(req.RunID) + "-" + randomSuffix(6)
	body := map[string]any{
		"Image":        image,
		"Cmd":          []string{"sh", "-c", "mkdir -p /tmp/wb-home /tmp/go-cache /tmp/go-mod /tmp/go-path /tmp/npm-cache && exec sleep infinity"},
		"WorkingDir":   "/workspace",
		"User":         d.uidGID(),
		"Env":          d.containerEnv(),
		"Labels":       labels,
		"AttachStdout": false,
		"AttachStderr": false,
		"OpenStdin":    false,
		"Tty":          false,
		"HostConfig": map[string]any{
			"Binds":          []string{absWS + ":/workspace"},
			"NetworkMode":    network,
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": "rw,noexec,nosuid,size=256m,mode=1777"},
			"Memory":         memMB * 1024 * 1024,
			"NanoCpus":       int64(cpu * 1e9),
			"PidsLimit":      256,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges"},
			"IpcMode":        "private",
			"AutoRemove":     false,
		},
	}
	pfx := d.prefix(ctx)
	var created struct {
		ID       string   `json:"Id"`
		Warnings []string `json:"Warnings"`
	}
	path := pfx + "/containers/create?name=" + url.QueryEscape(containerName)
	if _, _, err := d.do(ctx, http.MethodPost, path, body, &created); err != nil {
		_ = os.RemoveAll(workspace)
		return nil, err
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/containers/"+url.PathEscape(created.ID)+"/start", nil, nil); err != nil {
		_, _, _ = d.do(context.Background(), http.MethodDelete, pfx+"/containers/"+url.PathEscape(created.ID)+"?force=1&v=1", nil, nil)
		_ = os.RemoveAll(workspace)
		return nil, err
	}
	return &Lease{
		ID: sanitizeRunID(req.RunID), RunID: req.RunID, Mode: "docker",
		Workspace: workspace, ContainerID: created.ID, ContainerName: containerName,
		Image: image, CreatedAt: time.Now().UTC(),
	}, nil
}

func (d *DockerRuntime) containerPath(workDir string) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "/workspace", nil
	}
	if strings.HasPrefix(workDir, "/") {
		if workDir == "/workspace" || strings.HasPrefix(workDir, "/workspace/") {
			clean := filepath.ToSlash(filepath.Clean(workDir))
			if strings.Contains(clean, "..") {
				return "", errors.New("invalid workdir")
			}
			return clean, nil
		}
		return "", errors.New("workdir outside /workspace")
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.Join("/workspace", workDir)))
	if clean != "/workspace" && !strings.HasPrefix(clean, "/workspace/") {
		return "", errors.New("workdir escapes /workspace")
	}
	return clean, nil
}

func demuxDockerStream(raw []byte, max int) (stdout, stderr string) {
	if len(raw) == 0 {
		return "", ""
	}
	var outBuf, errBuf bytes.Buffer
	valid := len(raw) >= 8
	if valid {
		for off := 0; off+8 <= len(raw); {
			streamType := raw[off]
			if streamType > 2 || raw[off+1] != 0 || raw[off+2] != 0 || raw[off+3] != 0 {
				valid = false
				break
			}
			size := int(binary.BigEndian.Uint32(raw[off+4 : off+8]))
			off += 8
			if size < 0 || off+size > len(raw) {
				valid = false
				break
			}
			chunk := raw[off : off+size]
			if streamType == 2 {
				errBuf.Write(chunk)
			} else {
				outBuf.Write(chunk)
			}
			off += size
			if off == len(raw) {
				break
			}
		}
	}
	if !valid {
		return truncateOutput(string(raw), max), ""
	}
	return truncateOutput(outBuf.String(), max), truncateOutput(errBuf.String(), max)
}

func (d *DockerRuntime) Exec(ctx context.Context, lease *Lease, req ExecRequest) (ExecResult, error) {
	var res ExecResult
	if lease == nil || lease.ContainerID == "" {
		return res, errors.New("invalid docker lease")
	}
	if len(req.Command) == 0 {
		return res, errors.New("empty command")
	}
	workDir, err := d.containerPath(req.WorkDir)
	if err != nil {
		return res, err
	}
	timeout := defaultExecTimeout(d.opts, req)
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pfx := d.prefix(execCtx)
	envs := d.containerEnv()
	for k, v := range req.Env {
		envs = append(envs, k+"="+v)
	}
	createBody := map[string]any{
		"AttachStdout": true,
		"AttachStderr": true,
		"AttachStdin":  false,
		"Tty":          false,
		"Cmd":          req.Command,
		"WorkingDir":   workDir,
		"Env":          envs,
		"User":         d.uidGID(),
	}
	var ex struct {
		ID string `json:"Id"`
	}
	if _, _, err := d.do(execCtx, http.MethodPost, pfx+"/containers/"+url.PathEscape(lease.ContainerID)+"/exec", createBody, &ex); err != nil {
		return res, err
	}
	rawBody, _ := json.Marshal(map[string]any{"Detach": false, "Tty": false})
	startReq, err := http.NewRequestWithContext(execCtx, http.MethodPost, "http://docker"+pfx+"/exec/"+url.PathEscape(ex.ID)+"/start", bytes.NewReader(rawBody))
	if err != nil {
		return res, err
	}
	startReq.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := d.httpClient.Do(startReq)
	if err != nil {
		if execCtx.Err() != nil {
			_ = d.Abort(context.Background(), lease)
			if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				res.TimedOut = true
				return res, ErrTimeout
			}
			res.Aborted = true
			return res, ErrAborted
		}
		return res, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	res.Duration = time.Since(start)
	if readErr != nil && execCtx.Err() == nil {
		return res, readErr
	}
	if resp.StatusCode >= 400 {
		return res, fmt.Errorf("docker exec start HTTP %d: %s", resp.StatusCode, truncateOutput(string(raw), 400))
	}
	if execCtx.Err() != nil {
		_ = d.Abort(context.Background(), lease)
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			res.TimedOut = true
			return res, ErrTimeout
		}
		res.Aborted = true
		return res, ErrAborted
	}
	res.Stdout, res.Stderr = demuxDockerStream(raw, maxOutput(req))
	// Inspect exit code; poll briefly because stream EOF can race with status update.
	var exitCode int
	inspected := false
	for i := 0; i < 40; i++ {
		var inspect struct {
			Running  bool `json:"Running"`
			ExitCode int  `json:"ExitCode"`
		}
		if _, _, ierr := d.do(execCtx, http.MethodGet, pfx+"/exec/"+url.PathEscape(ex.ID)+"/json", nil, &inspect); ierr == nil {
			if !inspect.Running {
				exitCode = inspect.ExitCode
				inspected = true
				break
			}
		}
		select {
		case <-execCtx.Done():
			_ = d.Abort(context.Background(), lease)
			if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				res.TimedOut = true
				return res, ErrTimeout
			}
			res.Aborted = true
			return res, ErrAborted
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !inspected {
		return res, errors.New("docker exec status inspect timed out")
	}
	res.ExitCode = exitCode
	return res, nil
}

func (d *DockerRuntime) Abort(_ context.Context, lease *Lease) error {
	if lease == nil || lease.ContainerID == "" {
		return nil
	}
	killCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pfx := d.prefix(killCtx)
	_, _, err := d.do(killCtx, http.MethodPost, pfx+"/containers/"+url.PathEscape(lease.ContainerID)+"/kill?signal=SIGKILL", nil, nil)
	return err
}

func (d *DockerRuntime) Release(ctx context.Context, lease *Lease) error {
	if lease == nil {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	pfx := d.prefix(rmCtx)
	if lease.ContainerID != "" {
		_, _, _ = d.do(rmCtx, http.MethodDelete, pfx+"/containers/"+url.PathEscape(lease.ContainerID)+"?force=1&v=1", nil, nil)
	}
	if lease.Workspace != "" {
		_ = os.RemoveAll(lease.Workspace)
	}
	return nil
}

func (d *DockerRuntime) Stats(ctx context.Context) (Stats, error) {
	st, err := ProbeHost(d.opts.WorkspaceRoot)
	if err != nil {
		return st, err
	}
	info := d.Info(ctx)
	if !info.SandboxReady {
		return st, errors.New(info.FallbackReason)
	}
	// The Docker VM (especially OrbStack/Docker Desktop) may expose fewer CPU
	// and memory resources than the host OS; capacity calculations must use the
	// daemon's view so overcommit does not exceed the VM.
	pfx := d.prefix(ctx)
	var di struct {
		NCPU     int   `json:"NCPU"`
		MemTotal int64 `json:"MemTotal"`
	}
	if _, _, derr := d.do(ctx, http.MethodGet, pfx+"/info", nil, &di); derr == nil {
		if di.NCPU > 0 {
			st.CPUCores = di.NCPU
		}
		if di.MemTotal > 0 {
			st.MemGB = float64(di.MemTotal) / (1024 * 1024 * 1024)
		}
	}
	st.Mode = "docker"
	st.Image = info.Image
	st.Digest = info.Digest
	st.Version = info.Version
	return st, nil
}

func (d *DockerRuntime) Reconcile(ctx context.Context, activeRunIDs map[string]bool) error {
	pfx := d.prefix(ctx)
	filters := url.QueryEscape(`{"label":["wb.managed=true"]}`)
	var containers []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	if _, _, err := d.do(ctx, http.MethodGet, pfx+"/containers/json?all=1&filters="+filters, nil, &containers); err == nil {
		for _, c := range containers {
			runID := c.Labels["wb.run_id"]
			if runID != "" && activeRunIDs[runID] {
				continue
			}
			_, _, _ = d.do(ctx, http.MethodDelete, pfx+"/containers/"+url.PathEscape(c.ID)+"?force=1&v=1", nil, nil)
		}
	}
	return reconcileWorkspaceDirs(d.opts.WorkspaceRoot, activeRunIDs)
}

func reconcileWorkspaceDirs(root string, active map[string]bool) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "run-") || active[e.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(root, e.Name()))
	}
	return nil
}
