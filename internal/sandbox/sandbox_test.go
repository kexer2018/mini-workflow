package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testProcessRuntime(t *testing.T) *ProcessRuntime {
	t.Helper()
	root := t.TempDir()
	return newProcessRuntime(Options{WorkspaceRoot: root, ExecTimeout: 5 * time.Second}, "")
}

func TestProcessRuntimeExecAndRelease(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-101"})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := os.Stat(lease.Workspace); err != nil {
		t.Fatalf("workspace missing: %v", err)
	}
	res, err := rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "echo hello > out.txt; echo bad >&2; cat out.txt; exit 3"}})
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", res.ExitCode)
	}
	if res.Stdout != "hello\n" || res.Stderr != "bad\n" {
		t.Fatalf("stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(lease.Workspace, "out.txt")); err != nil {
		t.Fatalf("command output file missing: %v", err)
	}
	if err := rt.Release(ctx, lease); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := os.Stat(lease.Workspace); !os.IsNotExist(err) {
		t.Fatalf("workspace should be removed, stat err=%v", err)
	}
}

func TestProcessRuntimeTimeout(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-timeout"})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Release(ctx, lease)
	res, err := rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "sleep 5"}, Timeout: 150 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("result = %+v, want timed out with exit -1", res)
	}
}

func TestProcessRuntimeAbort(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-abort"})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Release(ctx, lease)
	done := make(chan error, 1)
	go func() {
		_, err := rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "sleep 5"}, Timeout: 10 * time.Second})
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	if err := rt.Abort(ctx, lease); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("err = %v, want ErrAborted", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("exec did not abort in time")
	}
}

func TestProcessRuntimeReconcile(t *testing.T) {
	rt := testProcessRuntime(t)
	stale := filepath.Join(rt.opts.WorkspaceRoot, "run-stale")
	active := filepath.Join(rt.opts.WorkspaceRoot, "run-live")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(active, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reconcile(context.Background(), map[string]bool{"run-live": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale workspace not removed: %v", err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("active workspace removed: %v", err)
	}
}

func TestNewRuntimeAutoFallsBackToProcess(t *testing.T) {
	root := t.TempDir()
	rt := NewRuntime(Options{Mode: "auto", WorkspaceRoot: root, Image: "missing:test", SocketPath: filepath.Join(root, "no-docker.sock")})
	if rt.Mode() != "process" {
		t.Fatalf("mode = %q, want process", rt.Mode())
	}
	info := rt.Info(context.Background())
	if info.FallbackReason == "" {
		t.Fatalf("expected fallback reason, got %+v", info)
	}
}

func TestProbeHost(t *testing.T) {
	root := t.TempDir()
	st, err := ProbeHost(root)
	if err != nil {
		t.Fatal(err)
	}
	if st.CPUCores <= 0 || st.MemGB <= 0 || st.DiskTotalGB <= 0 {
		t.Fatalf("unexpected host stats: %+v", st)
	}
}
