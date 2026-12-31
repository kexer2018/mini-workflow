package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ProcessRuntime runs commands on the host in a per-run workspace directory.
// It is a local development fallback and is NOT a security boundary: commands
// run with the host user's permissions and network access.
type ProcessRuntime struct {
	opts           Options
	fallbackReason string
	mu             sync.Mutex
	cancels        map[string]context.CancelFunc
}

func newProcessRuntime(opts Options, fallbackReason string) *ProcessRuntime {
	if fallbackReason == "" {
		fallbackReason = "process mode: 仅工作区目录隔离,非容器沙箱(开发兜底)"
	}
	return &ProcessRuntime{opts: opts, fallbackReason: fallbackReason, cancels: map[string]context.CancelFunc{}}
}

func (r *ProcessRuntime) Mode() string { return "process" }

func (r *ProcessRuntime) Info(context.Context) RuntimeInfo {
	return RuntimeInfo{
		Mode: "process", Image: "host-process", Digest: "process-dev", Version: "local-process",
		FallbackReason: r.fallbackReason, SandboxReady: true,
	}
}

func (r *ProcessRuntime) Acquire(_ context.Context, req AcquireRequest) (*Lease, error) {
	dir, err := prepareWorkspace(r.opts.WorkspaceRoot, req.RunID)
	if err != nil {
		return nil, err
	}
	return &Lease{
		ID: sanitizeRunID(req.RunID), RunID: req.RunID, Mode: "process",
		Workspace: dir, Image: "host-process", CreatedAt: time.Now().UTC(),
	}, nil
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buf.Write(p[:remaining])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.truncated {
		s += "\n... (output truncated)"
	}
	return s
}

var processEnvAllow = map[string]bool{
	"PATH": true, "HOME": true, "TMPDIR": true, "TEMP": true, "TMP": true,
	"LANG": true, "LC_ALL": true, "USER": true, "SHELL": true,
	"GOCACHE": true, "GOPATH": true, "GOMODCACHE": true, "GOPROXY": true,
}

func allowlistedEnv(overrides map[string]string) []string {
	out := make([]string, 0, 32)
	seen := map[string]bool{}
	for _, kv := range os.Environ() {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		key := kv[:idx]
		if processEnvAllow[key] {
			out = append(out, kv)
			seen[key] = true
		}
	}
	if !seen["PATH"] {
		out = append(out, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	for k, v := range overrides {
		// Remove any earlier duplicate, then append the override.
		filtered := out[:0]
		for _, kv := range out {
			if strings.HasPrefix(kv, k+"=") {
				continue
			}
			filtered = append(filtered, kv)
		}
		out = append(filtered, k+"="+v)
	}
	return out
}

func (r *ProcessRuntime) Exec(ctx context.Context, lease *Lease, req ExecRequest) (ExecResult, error) {
	var res ExecResult
	if lease == nil || lease.Workspace == "" {
		return res, errors.New("invalid sandbox lease")
	}
	if len(req.Command) == 0 {
		return res, errors.New("empty command")
	}
	workDir, err := resolveWorkDir(lease.Workspace, req.WorkDir)
	if err != nil {
		return res, err
	}
	timeout := defaultExecTimeout(r.opts, req)
	leaseKey := lease.ID
	abortCtx, abortCancel := context.WithCancel(ctx)
	defer abortCancel()
	r.mu.Lock()
	r.cancels[leaseKey] = abortCancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.cancels, leaseKey)
		r.mu.Unlock()
	}()
	execCtx, timeoutCancel := context.WithTimeout(abortCtx, timeout)
	defer timeoutCancel()

	cmd := exec.CommandContext(execCtx, req.Command[0], req.Command[1:]...)
	cmd.Dir = workDir
	cmd.Env = allowlistedEnv(req.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	limit := maxOutput(req)
	stdout := &limitedBuffer{limit: limit}
	stderr := &limitedBuffer{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	runErr := cmd.Run()
	res.Duration = time.Since(start)
	res.Stdout = stdout.String()
	res.Stderr = stderr.String()
	res.ExitCode = 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	if execCtx.Err() != nil {
		if abortCtx.Err() == context.Canceled {
			res.Aborted = true
		} else if execCtx.Err() == context.DeadlineExceeded {
			res.TimedOut = true
		} else {
			res.Aborted = true
		}
		res.ExitCode = -1
	}
	if res.Aborted {
		return res, ErrAborted
	}
	if res.TimedOut {
		return res, ErrTimeout
	}
	return res, nil
}

func (r *ProcessRuntime) Abort(_ context.Context, lease *Lease) error {
	if lease == nil {
		return nil
	}
	r.mu.Lock()
	cancel := r.cancels[lease.ID]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (r *ProcessRuntime) Release(ctx context.Context, lease *Lease) error {
	if lease == nil {
		return nil
	}
	_ = r.Abort(ctx, lease)
	if lease.Workspace != "" {
		if err := os.RemoveAll(lease.Workspace); err != nil {
			return err
		}
	}
	return nil
}

func (r *ProcessRuntime) Stats(_ context.Context) (Stats, error) {
	st, err := ProbeHost(r.opts.WorkspaceRoot)
	if err != nil {
		return st, err
	}
	st.Mode = "process"
	st.Image = "host-process"
	st.Digest = "process-dev"
	st.Version = "local-process"
	st.FallbackReason = r.fallbackReason
	return st, nil
}

func (r *ProcessRuntime) Reconcile(_ context.Context, activeRunIDs map[string]bool) error {
	entries, err := os.ReadDir(r.opts.WorkspaceRoot)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "run-") || activeRunIDs[name] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(r.opts.WorkspaceRoot, name))
	}
	return nil
}
