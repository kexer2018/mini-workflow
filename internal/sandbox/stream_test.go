package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProcessRuntimeStreamExecLines(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-stream"})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Release(ctx, lease)
	var stdout, stderr []string
	res, err := rt.StreamExec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", `printf 'one\ntwo\n'; printf 'bad\n' >&2; exit 4`},
		Timeout: 5 * time.Second,
	}, ExecStreamHandlers{
		OnStdoutLine: func(line []byte) error {
			stdout = append(stdout, string(line))
			return nil
		},
		OnStderrLine: func(line []byte) error {
			stderr = append(stderr, string(line))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("StreamExec: %v", err)
	}
	if res.ExitCode != 4 {
		t.Fatalf("exit code = %d, want 4", res.ExitCode)
	}
	if strings.Join(stdout, ",") != "one,two" {
		t.Fatalf("stdout lines = %v", stdout)
	}
	if strings.Join(stderr, ",") != "bad" {
		t.Fatalf("stderr lines = %v", stderr)
	}
	if !strings.Contains(res.Stdout, "one") || !strings.Contains(res.Stderr, "bad") {
		t.Fatalf("captured result = %+v", res)
	}
}

func TestProcessRuntimeStreamExecCallbackErrorAborts(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-stream-abort"})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Release(ctx, lease)
	boom := errors.New("stop reading")
	start := time.Now()
	_, err = rt.StreamExec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "echo first; sleep 5; echo second"},
		Timeout: 10 * time.Second,
	}, ExecStreamHandlers{
		OnStdoutLine: func(line []byte) error {
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want callback error", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("callback error did not abort promptly: %s", time.Since(start))
	}
}

func TestProcessRuntimeStreamExecTimeout(t *testing.T) {
	rt := testProcessRuntime(t)
	ctx := context.Background()
	lease, err := rt.Acquire(ctx, AcquireRequest{RunID: "run-stream-timeout"})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Release(ctx, lease)
	res, err := rt.StreamExec(ctx, lease, ExecRequest{
		Command: []string{"sh", "-c", "echo started; sleep 5"},
		Timeout: 150 * time.Millisecond,
	}, ExecStreamHandlers{})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if !res.TimedOut {
		t.Fatalf("result = %+v, want TimedOut", res)
	}
}
