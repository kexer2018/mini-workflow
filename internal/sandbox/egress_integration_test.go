package sandbox

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDockerRuntimeReadOnlyAndEgressProxyIntegration exercises the per-run
// internal network + egress proxy sidecar and read-only workspace/config bind.
// Run with: WB_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerRuntimeReadOnlyAndEgressProxyIntegration -v
func TestDockerRuntimeReadOnlyAndEgressProxyIntegration(t *testing.T) {
	if os.Getenv("WB_TEST_DOCKER") != "1" {
		t.Skip("set WB_TEST_DOCKER=1 with a running Docker daemon and wb-sandbox image")
	}
	image := os.Getenv("WB_SANDBOX_IMAGE")
	if image == "" {
		image = "wb-sandbox:v1.5.0"
	}
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("allowed-ok"))
	}))
	mock.Listener = ln
	mock.Start()
	defer mock.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	rt := NewRuntime(Options{
		Mode: "docker", WorkspaceRoot: t.TempDir(), Image: image, NetworkMode: "none",
		UID: os.Getuid(), GID: os.Getgid(), CPUQuota: 1, MemoryMB: 1024, ExecTimeout: 20 * time.Second,
	})
	if rt.Mode() != "docker" {
		t.Fatalf("runtime mode = %q, want docker; info=%+v", rt.Mode(), rt.Info(context.Background()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "marker.txt"), []byte("config-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	absConfig, _ := filepath.Abs(configDir)
	allow := "host.docker.internal:" + port
	lease, err := rt.Acquire(ctx, AcquireRequest{
		RunID: "run-docker-readonly-egress", Image: image, CPUCores: 1, MemoryMB: 1024,
		ExecTmpfs: true, TmpfsMB: 128, ReadOnlyWorkspace: true,
		ExtraBinds:  []string{absConfig + ":/config:ro"},
		EgressAllow: []string{allow}, EgressAllowPrivate: true, EgressNetwork: "wb-dsh-egress-sandbox-test",
		Labels: map[string]string{"wb.managed": "true", "wb.run_id": "run-docker-readonly-egress"},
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
	if lease.EgressProxyContainerID == "" || lease.EgressProxyContainerName == "" {
		t.Fatalf("egress proxy not created: %+v", lease)
	}
	res, err := rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "echo nope > /workspace/readonly.txt"}, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("workspace must be read-only: res=%+v err=%v", res, err)
	}
	res, err = rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "cat /config/marker.txt"}, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "config-ok" {
		t.Fatalf("config bind should be readable: res=%+v err=%v", res, err)
	}
	res, err = rt.Exec(ctx, lease, ExecRequest{Command: []string{"sh", "-c", "echo nope > /config/readonly.txt"}, Timeout: 10 * time.Second})
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("config bind must be read-only: res=%+v err=%v", res, err)
	}
	allowedCmd := fmt.Sprintf(`fetch("http://host.docker.internal:%s/").then(r=>r.text()).then(t=>console.log(t)).catch(e=>{console.error(e);process.exit(1)})`, port)
	res, err = rt.Exec(ctx, lease, ExecRequest{Command: []string{"/usr/local/bin/node", "-e", allowedCmd}, Timeout: 20 * time.Second})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "allowed-ok" {
		t.Fatalf("allowlisted egress failed: res=%+v err=%v", res, err)
	}
	deniedCmd := `fetch("http://example.com/").then(r=>{console.log("status",r.status);process.exit(r.status===403?0:2)}).catch(e=>{console.error(String(e));console.error(String(e.cause||""));console.error(String(e.cause&&e.cause.cause&&e.cause.cause.message||""));process.exit(1)})`
	res, err = rt.Exec(ctx, lease, ExecRequest{Command: []string{"/usr/local/bin/node", "-e", deniedCmd}, Timeout: 20 * time.Second})
	deniedOutput := res.Stdout + res.Stderr
	if err != nil || res.ExitCode == 0 || !strings.Contains(deniedOutput, "403") {
		t.Fatalf("non-allowlisted egress should be denied by proxy: res=%+v err=%v", res, err)
	}
	if err := rt.Release(context.Background(), lease); err != nil {
		t.Fatalf("release: %v", err)
	}
	released = true
}
