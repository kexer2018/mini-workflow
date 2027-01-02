package sandbox

import (
	"bufio"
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
	"sort"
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

func (d *DockerRuntime) containerEnvMap() map[string]string {
	out := map[string]string{}
	for _, kv := range d.containerEnv() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out
}

func dockerEnvList(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func (d *DockerRuntime) execEnvList(lease *Lease, extra map[string]string) []string {
	env := map[string]string{}
	if lease != nil && len(lease.Env) > 0 {
		for k, v := range lease.Env {
			env[k] = v
		}
	} else {
		env = d.containerEnvMap()
	}
	for k, v := range extra {
		env[k] = v
	}
	return dockerEnvList(env)
}

func proxyEnv(proxyURL string) map[string]string {
	return map[string]string{
		"HTTP_PROXY":         proxyURL,
		"HTTPS_PROXY":        proxyURL,
		"ALL_PROXY":          proxyURL,
		"http_proxy":         proxyURL,
		"https_proxy":        proxyURL,
		"all_proxy":          proxyURL,
		"NO_PROXY":           "",
		"no_proxy":           "",
		"NODE_USE_ENV_PROXY": "1",
	}
}

func (d *DockerRuntime) ensureEgressNetwork(ctx context.Context, name string) (string, error) {
	pfx := d.prefix(ctx)
	path := pfx + "/networks/" + url.PathEscape(name)
	var info struct {
		ID       string `json:"Id"`
		Internal bool   `json:"Internal"`
	}
	if _, _, err := d.do(ctx, http.MethodGet, path, nil, &info); err == nil && info.ID != "" {
		if !info.Internal {
			return "", fmt.Errorf("egress network %q already exists but is not internal", name)
		}
		return info.ID, nil
	}
	var created struct {
		ID string `json:"Id"`
	}
	_, _, createErr := d.do(ctx, http.MethodPost, pfx+"/networks/create", map[string]any{
		"Name": name, "Driver": "bridge", "Internal": true, "CheckDuplicate": true,
		"Labels": map[string]string{"wb.managed": "true", "wb.role": "dsh-egress-network"},
	}, &created)
	if createErr == nil && created.ID != "" {
		return created.ID, nil
	}
	if _, _, err := d.do(ctx, http.MethodGet, path, nil, &info); err == nil && info.ID != "" {
		if !info.Internal {
			return "", fmt.Errorf("egress network %q already exists but is not internal", name)
		}
		return info.ID, nil
	}
	if createErr != nil {
		return "", createErr
	}
	return "", errors.New("docker egress network create returned no id")
}

func (d *DockerRuntime) waitEgressProxyReady(ctx context.Context, containerID string, port int) error {
	deadline := time.Now().Add(6 * time.Second)
	for {
		if d.probeEgressProxy(ctx, containerID, port) {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return errors.New("egress proxy did not become ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(60 * time.Millisecond):
		}
	}
}

func (d *DockerRuntime) probeEgressProxy(ctx context.Context, containerID string, port int) bool {
	pfx := d.prefix(ctx)
	script := fmt.Sprintf(`const s=require("net").connect(%d,"127.0.0.1",()=>{s.end();process.exit(0)});s.on("error",()=>process.exit(1));`, port)
	body := map[string]any{
		"AttachStdout": false, "AttachStderr": false, "AttachStdin": false, "Tty": false,
		"Cmd": []string{"/usr/local/bin/node", "-e", script}, "User": d.uidGID(),
	}
	var ex struct {
		ID string `json:"Id"`
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/containers/"+url.PathEscape(containerID)+"/exec", body, &ex); err != nil {
		return false
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/exec/"+url.PathEscape(ex.ID)+"/start", map[string]any{"Detach": true, "Tty": false}, nil); err != nil {
		return false
	}
	for range 30 {
		var ins struct {
			Running  bool `json:"Running"`
			ExitCode int  `json:"ExitCode"`
		}
		if _, _, err := d.do(ctx, http.MethodGet, pfx+"/exec/"+url.PathEscape(ex.ID)+"/json", nil, &ins); err == nil && !ins.Running {
			return ins.ExitCode == 0
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(25 * time.Millisecond):
		}
	}
	return false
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
	workspace := strings.TrimSpace(req.WorkspaceHostPath)
	if workspace != "" {
		abs, aerr := filepath.Abs(workspace)
		if aerr != nil {
			return nil, aerr
		}
		rootAbs, rerr := filepath.Abs(d.opts.WorkspaceRoot)
		if rerr != nil {
			return nil, rerr
		}
		rel, rerr := filepath.Rel(rootAbs, abs)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("workspace host path escapes workspace root")
		}
		workspace = abs
	} else {
		var err error
		workspace, err = prepareWorkspace(d.opts.WorkspaceRoot, req.RunID)
		if err != nil {
			return nil, err
		}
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
	envMap := d.containerEnvMap()
	for k, v := range req.Env {
		envMap[k] = v
	}
	proxyID, proxyName := "", ""
	if len(req.EgressAllow) > 0 {
		networkName := strings.TrimSpace(req.EgressNetwork)
		if networkName == "" {
			networkName = "wb-dsh-egress"
		}
		networkID, nerr := d.ensureEgressNetwork(ctx, networkName)
		if nerr != nil {
			if req.WorkspaceHostPath == "" {
				_ = os.RemoveAll(workspace)
			}
			return nil, fmt.Errorf("create egress network: %w", nerr)
		}
		proxyID, proxyName, nerr = d.startEgressProxy(ctx, req, image, networkName, networkID)
		if nerr != nil {
			if req.WorkspaceHostPath == "" {
				_ = os.RemoveAll(workspace)
			}
			return nil, fmt.Errorf("start egress proxy: %w", nerr)
		}
		network = networkName
		for k, v := range proxyEnv("http://" + proxyName + ":3128") {
			envMap[k] = v
		}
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
	tmpfs := "rw,noexec,nosuid,size=256m,mode=1777"
	if req.ExecTmpfs {
		sizeMB := req.TmpfsMB
		if sizeMB <= 0 {
			sizeMB = 256
		}
		tmpfs = fmt.Sprintf("rw,exec,nosuid,size=%dm,mode=1777", sizeMB)
	}
	containerName := "wb-run-" + sanitizeRunID(req.RunID) + "-" + randomSuffix(6)
	binds := []string{absWS + ":/workspace"}
	if req.ReadOnlyWorkspace {
		binds[0] += ":ro"
	}
	for _, bind := range req.ExtraBinds {
		if strings.TrimSpace(bind) != "" {
			binds = append(binds, bind)
		}
	}
	body := map[string]any{
		"Image":        image,
		"Cmd":          []string{"sh", "-c", "mkdir -p /tmp/wb-home /tmp/go-cache /tmp/go-mod /tmp/go-path /tmp/npm-cache && exec sleep infinity"},
		"WorkingDir":   "/workspace",
		"User":         d.uidGID(),
		"Env":          dockerEnvList(envMap),
		"Labels":       labels,
		"AttachStdout": false,
		"AttachStderr": false,
		"OpenStdin":    false,
		"Tty":          false,
		"HostConfig": map[string]any{
			"Binds":          binds,
			"NetworkMode":    network,
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": tmpfs},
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
		if req.WorkspaceHostPath == "" {
			_ = os.RemoveAll(workspace)
		}
		if proxyID != "" {
			_, _, _ = d.do(context.Background(), http.MethodDelete, pfx+"/containers/"+url.PathEscape(proxyID)+"?force=1&v=1", nil, nil)
		}
		return nil, err
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/containers/"+url.PathEscape(created.ID)+"/start", nil, nil); err != nil {
		_, _, _ = d.do(context.Background(), http.MethodDelete, pfx+"/containers/"+url.PathEscape(created.ID)+"?force=1&v=1", nil, nil)
		if proxyID != "" {
			_, _, _ = d.do(context.Background(), http.MethodDelete, pfx+"/containers/"+url.PathEscape(proxyID)+"?force=1&v=1", nil, nil)
		}
		if req.WorkspaceHostPath == "" {
			_ = os.RemoveAll(workspace)
		}
		return nil, err
	}
	return &Lease{
		ID: sanitizeRunID(req.RunID), RunID: req.RunID, Mode: "docker",
		Workspace: workspace, ContainerID: created.ID, ContainerName: containerName,
		Image: image, CreatedAt: time.Now().UTC(),
		Env: envMap, EgressProxyContainerID: proxyID, EgressProxyContainerName: proxyName,
	}, nil
}

func (d *DockerRuntime) startEgressProxy(ctx context.Context, req AcquireRequest, image, networkName, networkID string) (string, string, error) {
	proxyName := "wb-egress-" + sanitizeRunID(req.RunID) + "-" + randomSuffix(6)
	args := []string{"/usr/local/bin/node", "/usr/local/bin/wb-egress-proxy.mjs", "--port", "3128", "--allow", strings.Join(req.EgressAllow, ",")}
	if req.EgressAllowPrivate {
		args = append(args, "--allow-private")
	}
	labels := map[string]string{
		"wb.managed": "true", "wb.role": "egress-proxy", "wb.run_id": req.RunID,
	}
	body := map[string]any{
		"Image": image, "Cmd": args, "WorkingDir": "/", "User": d.uidGID(),
		"Env": []string{"NODE_NO_WARNINGS=1"}, "Labels": labels,
		"AttachStdout": false, "AttachStderr": false, "OpenStdin": false, "Tty": false,
		"HostConfig": map[string]any{
			"NetworkMode":    "bridge",
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": "rw,nosuid,size=32m,mode=1777"},
			"Memory":         128 * 1024 * 1024,
			"NanoCpus":       250_000_000,
			"PidsLimit":      64,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges"},
			"IpcMode":        "private",
			"AutoRemove":     false,
		},
	}
	pfx := d.prefix(ctx)
	var created struct {
		ID string `json:"Id"`
	}
	path := pfx + "/containers/create?name=" + url.QueryEscape(proxyName)
	if _, _, err := d.do(ctx, http.MethodPost, path, body, &created); err != nil {
		return "", "", err
	}
	removeProxy := func() {
		_, _, _ = d.do(context.Background(), http.MethodDelete, pfx+"/containers/"+url.PathEscape(created.ID)+"?force=1&v=1", nil, nil)
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/containers/"+url.PathEscape(created.ID)+"/start", nil, nil); err != nil {
		removeProxy()
		return "", "", err
	}
	if _, _, err := d.do(ctx, http.MethodPost, pfx+"/networks/"+url.PathEscape(networkID)+"/connect", map[string]any{
		"Container": created.ID, "EndpointConfig": map[string]any{"Aliases": []string{proxyName}},
	}, nil); err != nil {
		removeProxy()
		return "", "", fmt.Errorf("connect proxy to internal network %s: %w", networkName, err)
	}
	if err := d.waitEgressProxyReady(ctx, created.ID, 3128); err != nil {
		removeProxy()
		return "", "", err
	}
	return created.ID, proxyName, nil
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
	envs := d.execEnvList(lease, req.Env)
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

// StreamExec runs a command in the container and streams complete stdout/stderr
// lines to handlers while capturing bounded output. The Docker attach stream
// is demultiplexed frame-by-frame; a callback error aborts the container.
func (d *DockerRuntime) StreamExec(ctx context.Context, lease *Lease, req ExecRequest, handlers ExecStreamHandlers) (ExecResult, error) {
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
	envs := d.execEnvList(lease, req.Env)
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
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return res, fmt.Errorf("docker exec start HTTP %d: %s", resp.StatusCode, truncateOutput(string(raw), 400))
	}
	// Kill the container promptly if the caller cancels or the timeout fires
	// while the attach stream is still open.
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-execCtx.Done():
			_ = d.Abort(context.Background(), lease)
		case <-watchDone:
		}
	}()

	limit := maxOutput(req)
	stdoutCapture := &limitedBuffer{limit: limit}
	stderrCapture := &limitedBuffer{limit: limit}
	lineBuf := map[byte][]byte{}
	lineErr := error(nil)
	var lineErrMu sync.Mutex
	const maxLine = 8 << 20
	recordLineErr := func(e error) {
		if e == nil {
			return
		}
		lineErrMu.Lock()
		if lineErr == nil {
			lineErr = e
		}
		lineErrMu.Unlock()
	}
	emitLine := func(streamType byte, line []byte) error {
		if len(line) > maxLine {
			err := fmt.Errorf("stream line exceeds %d bytes", maxLine)
			recordLineErr(err)
			return err
		}
		handler := handlers.OnStdoutLine
		capture := stdoutCapture
		if streamType == 2 {
			handler = handlers.OnStderrLine
			capture = stderrCapture
		}
		if handler != nil {
			if err := handler(line); err != nil {
				recordLineErr(err)
				return err
			}
		}
		_, _ = capture.Write(line)
		_, _ = capture.Write([]byte("\n"))
		return nil
	}
	consume := func(streamType byte, payload []byte) error {
		if len(payload) == 0 {
			return nil
		}
		buf := append(lineBuf[streamType], payload...)
		lineBuf[streamType] = buf
		for {
			idx := bytes.IndexByte(lineBuf[streamType], '\n')
			if idx < 0 {
				if len(lineBuf[streamType]) > maxLine {
					err := fmt.Errorf("stream line exceeds %d bytes", maxLine)
					recordLineErr(err)
					return err
				}
				break
			}
			line := append([]byte(nil), lineBuf[streamType][:idx]...)
			lineBuf[streamType] = lineBuf[streamType][idx+1:]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			if err := emitLine(streamType, line); err != nil {
				return err
			}
		}
		return nil
	}

	br := bufio.NewReaderSize(resp.Body, 64<<10)
	var readErr error
	for {
		var hdr [8]byte
		_, err := io.ReadFull(br, hdr[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			readErr = err
			break
		}
		if hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 || hdr[0] > 2 {
			readErr = errors.New("invalid docker attach stream frame")
			break
		}
		size := binary.BigEndian.Uint32(hdr[4:8])
		if size > maxLine+1 {
			readErr = fmt.Errorf("docker stream frame too large: %d", size)
			break
		}
		payload := make([]byte, int(size))
		if _, err := io.ReadFull(br, payload); err != nil {
			readErr = err
			break
		}
		if err := consume(hdr[0], payload); err != nil {
			readErr = err
			break
		}
	}
	for streamType, rest := range lineBuf {
		if len(rest) > 0 && readErr == nil {
			if err := emitLine(streamType, rest); err != nil {
				readErr = err
				break
			}
		}
	}
	_ = resp.Body.Close()
	res.Duration = time.Since(start)
	res.Stdout = stdoutCapture.String()
	res.Stderr = stderrCapture.String()
	lineErrMu.Lock()
	cbErr := lineErr
	lineErrMu.Unlock()
	if cbErr != nil {
		_ = d.Abort(context.Background(), lease)
		res.Aborted = true
		res.ExitCode = -1
		return res, cbErr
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
	if readErr != nil {
		return res, readErr
	}
	var exitCode int
	inspected := false
	for range 40 {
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
	if lease.EgressProxyContainerID != "" {
		_, _, _ = d.do(rmCtx, http.MethodDelete, pfx+"/containers/"+url.PathEscape(lease.EgressProxyContainerID)+"?force=1&v=1", nil, nil)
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
