// Package sandbox provides an isolated per-run workspace and command execution
// abstraction. It ships a Docker Runtime for real container isolation and a
// Process Runtime as an explicit local development fallback.
package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrAborted = errors.New("sandbox command aborted")
	ErrTimeout = errors.New("sandbox command timed out")
)

type Options struct {
	Mode          string // auto | docker | process
	WorkspaceRoot string
	Image         string
	SocketPath    string
	NetworkMode   string // none | bridge
	UID           int
	GID           int
	CPUQuota      float64
	MemoryMB      int64
	ExecTimeout   time.Duration
}

type AcquireRequest struct {
	RunID       string
	Image       string
	CPUCores    float64
	MemoryMB    int64
	NetworkMode string
	ExecTmpfs   bool
	TmpfsMB     int
	Labels      map[string]string
	// ReadOnlyWorkspace mounts /workspace read-only (used by read-only DSH).
	ReadOnlyWorkspace bool
	// ExtraBinds appends Docker bind specs such as "<host>:/config:ro".
	ExtraBinds []string
	// EgressAllow enables a per-run internal network + egress proxy sidecar.
	// Entries are host:port allowlist rules. When non-empty, NetworkMode is
	// ignored and the agent container cannot reach the outside directly.
	EgressAllow        []string
	EgressAllowPrivate bool
	EgressNetwork      string
	// Env adds container-level non-secret environment variables.
	Env map[string]string
	// WorkspaceHostPath optionally reuses a pre-populated workspace under the
	// configured WorkspaceRoot instead of creating an empty one.
	WorkspaceHostPath string
}

type Lease struct {
	ID            string
	RunID         string
	Mode          string
	Workspace     string
	ContainerID   string
	ContainerName string
	Image         string
	CreatedAt     time.Time

	// Container-level environment (including proxy settings) reused by Exec.
	Env map[string]string
	// Per-run egress proxy sidecar container (removed with the lease).
	EgressProxyContainerID   string
	EgressProxyContainerName string
}

type ExecRequest struct {
	Command   []string
	WorkDir   string
	Timeout   time.Duration
	Env       map[string]string
	MaxOutput int
}

type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
	Duration time.Duration
	TimedOut bool
	Aborted  bool
}

// ExecStreamHandlers receives line-oriented output while a command is still
// running. Returning an error from a handler aborts the command.
type ExecStreamHandlers struct {
	OnStdoutLine func(line []byte) error
	OnStderrLine func(line []byte) error
}

type RuntimeInfo struct {
	Mode           string `json:"mode"`
	Image          string `json:"image"`
	Digest         string `json:"digest"`
	Version        string `json:"version"`
	FallbackReason string `json:"fallback_reason,omitempty"`
	SandboxReady   bool   `json:"sandbox_ready"`
}

type Stats struct {
	CPUCores       int
	MemGB          float64
	DiskTotalGB    float64
	DiskUsedGB     float64
	Mode           string
	Image          string
	Digest         string
	Version        string
	FallbackReason string
}

type Runtime interface {
	Mode() string
	Info(ctx context.Context) RuntimeInfo
	Acquire(ctx context.Context, req AcquireRequest) (*Lease, error)
	Exec(ctx context.Context, lease *Lease, req ExecRequest) (ExecResult, error)
	StreamExec(ctx context.Context, lease *Lease, req ExecRequest, handlers ExecStreamHandlers) (ExecResult, error)
	Abort(ctx context.Context, lease *Lease) error
	Release(ctx context.Context, lease *Lease) error
	Stats(ctx context.Context) (Stats, error)
	Reconcile(ctx context.Context, activeRunIDs map[string]bool) error
}

func NewRuntime(opts Options) Runtime {
	if opts.WorkspaceRoot == "" {
		opts.WorkspaceRoot = "data/workspaces"
	}
	if abs, err := filepath.Abs(opts.WorkspaceRoot); err == nil {
		opts.WorkspaceRoot = abs
	}
	_ = os.MkdirAll(opts.WorkspaceRoot, 0o755)
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	switch mode {
	case "docker":
		return newDockerRuntime(opts)
	case "process":
		return newProcessRuntime(opts, "")
	default:
		dr := newDockerRuntime(opts)
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		if err := dr.probe(ctx); err == nil {
			return dr
		} else {
			return newProcessRuntime(opts, "docker unavailable: "+err.Error())
		}
	}
}

func sanitizeRunID(runID string) string {
	var b strings.Builder
	for _, r := range runID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		out = "run"
	}
	if len(out) > 96 {
		out = out[:96]
	}
	return out
}

func prepareWorkspace(root, runID string) (string, error) {
	dir := filepath.Join(root, sanitizeRunID(runID))
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func randomSuffix(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return "0000"
	}
	return hex.EncodeToString(b)[:n]
}

func resolveWorkDir(workspace, rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return workspace, nil
	}
	if filepath.IsAbs(rel) {
		return "", errors.New("absolute workdir not allowed")
	}
	clean := filepath.Clean(filepath.Join(workspace, rel))
	check, err := filepath.Rel(workspace, clean)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", errors.New("workdir escapes workspace")
	}
	return clean, nil
}

func maxOutput(req ExecRequest) int {
	if req.MaxOutput > 0 {
		return req.MaxOutput
	}
	return 64 << 10
}

func truncateOutput(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "\n... (output truncated)"
}

func defaultExecTimeout(opts Options, req ExecRequest) time.Duration {
	if req.Timeout > 0 {
		return req.Timeout
	}
	if opts.ExecTimeout > 0 {
		return opts.ExecTimeout
	}
	return 2 * time.Minute
}
