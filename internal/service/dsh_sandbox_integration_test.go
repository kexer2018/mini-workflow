package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

func dshMockSSE(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range chunks {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func TestDSHSandboxRunWithMockProviderIntegration(t *testing.T) {
	if os.Getenv("WB_TEST_DSH_DEV") != "1" {
		t.Skip("set WB_TEST_DSH_DEV=1 with Docker and wb-sandbox:v1.5.0")
	}
	var mainCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if strings.Contains(string(body), "Create a concise title") {
			dshMockSSE(w,
				`{"id":"t","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"Integration Test"},"finish_reason":null}]}`,
				`{"id":"t","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			)
			return
		}
		n := mainCalls.Add(1)
		if n == 1 {
			toolArgs, _ := json.Marshal(map[string]any{"file_path": "dsh_probe.txt", "content": "hello from dsh\n"})
			call := map[string]any{
				"id": "mock", "object": "chat.completion.chunk", "model": "mock-model",
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"index": 0, "id": "call_probe", "type": "function",
							"function": map[string]any{"name": "write", "arguments": string(toolArgs)},
						}},
					},
					"finish_reason": nil,
				}},
			}
			raw, _ := json.Marshal(call)
			dshMockSSE(w,
				string(raw),
				`{"id":"mock","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			)
			return
		}
		dshMockSSE(w,
			`{"id":"m","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"DSH_DONE"},"finish_reason":null}]}`,
			`{"id":"m","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`,
		)
	})
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewUnstartedServer(handler)
	mock.Listener = ln
	mock.Start()
	defer mock.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "docker"
	cfg.SandboxImage = os.Getenv("WB_SANDBOX_IMAGE")
	if cfg.SandboxImage == "" {
		cfg.SandboxImage = "wb-sandbox:v1.5.0"
	}
	cfg.SandboxWorkspaceRoot = t.TempDir()
	cfg.DSHEgressMode = "proxy"
	cfg.DSHEgressNetwork = "wb-dsh-egress-test"
	cfg.DSHEgressAllowPrivate = true
	cfg.DSHDevTmpfsMB = 512
	svc := New(st, cfg)
	if svc.Sandbox.Mode() != "docker" {
		t.Skipf("docker sandbox unavailable: %+v", svc.Sandbox.Info(context.Background()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	baseURL := svc.dshContainerBaseURL("http://127.0.0.1:" + portOf(t, ln.Addr().String()) + "/v1")
	run := model.Run{ID: "run-dsh-it", Requester: "kexer"}
	lease, err := svc.acquireDevSandboxLease(ctx, run, model.Repository{ID: "repo-it"}, baseURL)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer svc.Sandbox.Release(context.Background(), lease)

	patch := buildDSHDevPatch("openai", baseURL, "mock-model", "你是测试助手")
	if err := writeDSHDevConfig(lease.Workspace, patch); err != nil {
		t.Fatal(err)
	}
	res, err := svc.runDSHInSandbox(ctx, lease, dshRunRequest{
		Bin:            svc.Config.DSHDevBin,
		PatchPath:      dshSandboxConfigDir + "/dsh-patch.yml",
		DSHHome:        dshSandboxHome,
		Prompt:         "Create dsh_probe.txt with hello from dsh, then finish.",
		PermissionMode: "wb-dev",
		APIKeyEnv:      dshProviderKeyEnv,
		APIKey:         "test-key",
		Timeout:        2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("runDSHInSandbox: %v", err)
	}
	if res.FinalText != "DSH_DONE" || res.ToolCallCount == 0 || len(res.ToolEvents) == 0 {
		t.Fatalf("unexpected DSH result: %+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(lease.Workspace, "dsh_probe.txt"))
	if err != nil || strings.TrimSpace(string(raw)) != "hello from dsh" {
		t.Fatalf("DSH write tool result not visible: %q err=%v", string(raw), err)
	}

	// Execute the full steps 2-6 helper against a local git worktree with
	// .git moved outside the agent workspace.
	mainCalls.Store(0)
	lease2, err := svc.acquireDevSandboxLease(ctx, model.Run{ID: "run-dsh-exec-it", Requester: "kexer"}, model.Repository{ID: "repo-it"}, baseURL)
	if err != nil {
		t.Fatalf("acquire second lease: %v", err)
	}
	defer svc.Sandbox.Release(context.Background(), lease2)
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := runHostGit(ctx, lease2.Workspace, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(lease2.Workspace, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, lease2.Workspace, nil, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, lease2.Workspace, nil, "commit", "-m", "base"); err != nil {
		t.Fatal(err)
	}
	gitDir2 := filepath.Join(filepath.Dir(lease2.Workspace), "."+filepath.Base(lease2.Workspace)+".git")
	defer os.RemoveAll(gitDir2)
	if err := os.Rename(filepath.Join(lease2.Workspace, ".git"), gitDir2); err != nil {
		t.Fatal(err)
	}
	baseSHA2, err := runWorkspaceGit(ctx, lease2.Workspace, gitDir2, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	run2 := model.Run{ID: "run-dsh-exec-it", Kind: model.RunKindImplement, Mode: model.RunModeNormal, Requester: "kexer"}
	ms := milestones(run2.Kind, run2.Mode)
	out, err := svc.executeDSHDev(ctx, run2, model.Repository{ID: "repo-it", FullName: "org/repo-it", ProtectedPaths: []string{"protected/**"}}, lease2, gitDir2, baseSHA2, ms, patch, "Create dsh_probe.txt with hello from dsh, then finish.", "test-key", testTimeoutPlan{Seconds: 60, Source: testTimeoutSourceRunOverride})
	if err != nil {
		t.Fatalf("executeDSHDev: %v", err)
	}
	if out.Summary != "DSH_DONE" || len(out.Files) == 0 || !strings.Contains(strings.Join(out.Files, ","), "dsh_probe.txt") || !strings.Contains(out.Patch, "hello from dsh") {
		t.Fatalf("unexpected executeDSHDev outcome: %+v", out)
	}
}

func portOf(t *testing.T, addr string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		t.Fatalf("split %q: %v", addr, err)
	}
	return port
}
