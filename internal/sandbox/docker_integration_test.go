package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDockerRuntimeIntegration exercises the real Docker Engine API path.
// Run with: WB_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerRuntimeIntegration -v
func TestDockerRuntimeIntegration(t *testing.T) {
	if os.Getenv("WB_TEST_DOCKER") != "1" {
		t.Skip("set WB_TEST_DOCKER=1 with a running Docker daemon and wb-sandbox image")
	}
	image := os.Getenv("WB_SANDBOX_IMAGE")
	if image == "" {
		image = "wb-sandbox:v1.5.0"
	}
	root := t.TempDir()
	rt := NewRuntime(Options{
		Mode:          "docker",
		WorkspaceRoot: root,
		Image:         image,
		NetworkMode:   "none",
		UID:           os.Getuid(),
		GID:           os.Getgid(),
		CPUQuota:      1,
		MemoryMB:      1024,
		ExecTimeout:   20 * time.Second,
	})
	if rt.Mode() != "docker" {
		t.Fatalf("runtime mode = %q, want docker; info=%+v", rt.Mode(), rt.Info(context.Background()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	lease, err := rt.Acquire(ctx, AcquireRequest{
		RunID: "run-docker-integration", Image: image, CPUCores: 1, MemoryMB: 1024, NetworkMode: "none",
		ExecTmpfs: true, TmpfsMB: 128,
		Labels: map[string]string{"wb.managed": "true", "wb.run_id": "run-docker-integration"},
	})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	released := false
	defer func() {
		if !released {
			_ = rt.Release(context.Background(), lease)
		}
	}()

	res, err := rt.Exec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "echo hello; echo oops >&2; exit 7"},
		Timeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("exec exit-code command: %v", err)
	}
	if res.ExitCode != 7 || !strings.Contains(res.Stdout, "hello") || !strings.Contains(res.Stderr, "oops") {
		t.Fatalf("unexpected exec result: %+v", res)
	}

	res, err = rt.Exec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "echo from-container > /workspace/host-check.txt && go version && node -v"},
		Timeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("exec workspace write: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "go version") || !strings.Contains(res.Stdout, "v") {
		t.Fatalf("unexpected tool output: %+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(lease.Workspace, "host-check.txt"))

	// StreamExec must deliver complete lines while capturing bounded output.
	var streamed []string
	sres, serr := rt.StreamExec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "printf 'line-one\\nline-two\\n'; printf 'err-one\\n' >&2; exit 5"},
		Timeout: 20 * time.Second,
	}, ExecStreamHandlers{
		OnStdoutLine: func(line []byte) error {
			streamed = append(streamed, string(line))
			return nil
		},
	})
	if serr != nil {
		t.Fatalf("StreamExec: %v", serr)
	}
	if sres.ExitCode != 5 || len(streamed) != 2 || streamed[0] != "line-one" || streamed[1] != "line-two" {
		t.Fatalf("unexpected StreamExec result: res=%+v lines=%v", sres, streamed)
	}
	if !strings.Contains(sres.Stderr, "err-one") {
		t.Fatalf("StreamExec stderr not captured: %+v", sres)
	}
	// ExecTmpfs must allow executing files copied into /tmp (DSH native loader).
	if _, err := rt.Exec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "cp /bin/true /tmp/exec-check && /tmp/exec-check"},
		Timeout: 20 * time.Second,
	}); err != nil {
		t.Fatalf("ExecTmpfs check: %v", err)
	}
	if err != nil || strings.TrimSpace(string(raw)) != "from-container" {
		t.Fatalf("workspace bind mount not visible: %q err=%v", string(raw), err)
	}

	// Timeout must kill the container and return ErrTimeout promptly.
	start := time.Now()
	res, err = rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "sleep 5"}, Timeout: 350 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout err = %v (res=%+v)", err, res)
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(start))
	}
	if err := rt.Release(context.Background(), lease); err != nil {
		t.Fatalf("release: %v", err)
	}
	released = true
	if _, err := os.Stat(lease.Workspace); !os.IsNotExist(err) {
		t.Fatalf("workspace should be removed after release: %v", err)
	}
}
