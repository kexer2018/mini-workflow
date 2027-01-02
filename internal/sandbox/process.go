package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// streamLineWriter captures bounded output while delivering complete lines to
// a callback. It is used by StreamExec so long-running agent processes can
// update run steps without buffering their full output in memory.
type streamLineWriter struct {
	mu      sync.Mutex
	buf     []byte
	capture limitedBuffer
	handler func([]byte) error
	onError func(error)
	maxLine int
}

func newStreamLineWriter(limit, maxLine int, handler func([]byte) error, onError func(error)) *streamLineWriter {
	return &streamLineWriter{
		capture: limitedBuffer{limit: limit},
		handler: handler,
		onError: onError,
		maxLine: maxLine,
	}
}

func (w *streamLineWriter) Write(p []byte) (int, error) {
	_, _ = w.capture.Write(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), w.buf[:idx]...)
		w.buf = w.buf[idx+1:]
		if w.maxLine > 0 && len(line) > w.maxLine {
			err := fmt.Errorf("stream line exceeds %d bytes", w.maxLine)
			if w.onError != nil {
				w.onError(err)
			}
			return len(p), err
		}
		if w.handler != nil {
			if err := w.handler(line); err != nil {
				if w.onError != nil {
					w.onError(err)
				}
				return len(p), err
			}
		}
	}
	if w.maxLine > 0 && len(w.buf) > w.maxLine {
		err := fmt.Errorf("stream line exceeds %d bytes", w.maxLine)
		if w.onError != nil {
			w.onError(err)
		}
		return len(p), err
	}
	return len(p), nil
}

func (w *streamLineWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) == 0 {
		return nil
	}
	line := append([]byte(nil), w.buf...)
	w.buf = nil
	if w.handler != nil {
		return w.handler(line)
	}
	return nil
}

func (w *streamLineWriter) String() string { return w.capture.String() }

func (r *ProcessRuntime) StreamExec(ctx context.Context, lease *Lease, req ExecRequest, handlers ExecStreamHandlers) (ExecResult, error) {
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
	abortCtx, abortCancel := context.WithCancel(ctx)
	defer abortCancel()
	r.mu.Lock()
	r.cancels[lease.ID] = abortCancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.cancels, lease.ID)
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

	var streamErr error
	var streamErrMu sync.Mutex
	recordErr := func(e error) {
		if e == nil {
			return
		}
		streamErrMu.Lock()
		if streamErr == nil {
			streamErr = e
		}
		streamErrMu.Unlock()
		abortCancel()
	}
	limit := maxOutput(req)
	stdout := newStreamLineWriter(limit, 8<<20, handlers.OnStdoutLine, recordErr)
	stderr := newStreamLineWriter(limit, 8<<20, handlers.OnStderrLine, recordErr)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	runErr := cmd.Run()
	res.Duration = time.Since(start)
	_ = stdout.Flush()
	_ = stderr.Flush()
	streamErrMu.Lock()
	callbackErr := streamErr
	streamErrMu.Unlock()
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
	if callbackErr != nil {
		res.Aborted = true
		res.ExitCode = -1
		return res, callbackErr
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
