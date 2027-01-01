package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/sandbox"
	"mini-workflow/internal/store"
)

func initGitWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gitea", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitea", "workflows", "ci.yml"), []byte("name: ci\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "init")
	return dir
}

func TestCleanCloneURLRebasesToServerBase(t *testing.T) {
	repo := model.Repository{FullName: "kexer/demo", CloneURL: "http://localhost:3000/kexer/demo.git"}
	if got := cleanCloneURL(cloneAuth{baseURL: "http://gitea:3000"}, repo); got != "http://gitea:3000/kexer/demo.git" {
		t.Fatalf("cross-host clone url = %q", got)
	}
	if got := cleanCloneURL(cloneAuth{baseURL: "http://localhost:3000"}, repo); got != repo.CloneURL {
		t.Fatalf("same-host clone url = %q", got)
	}
	repo.CloneURL = ""
	if got := cleanCloneURL(cloneAuth{baseURL: "http://gitea:3000"}, repo); got != "http://gitea:3000/kexer/demo.git" {
		t.Fatalf("fallback clone url = %q", got)
	}
}

func TestApplyWorkspaceChangesProtectsPaths(t *testing.T) {
	ws := initGitWorkspace(t)
	repo := model.Repository{ProtectedPaths: []string{".gitea/workflows/**"}}
	_, err := applyWorkspaceChanges(ws, repo, llmCodeResult{
		Changes: []llmFileChange{{Path: ".gitea/workflows/ci.yml", Content: "name: hacked\n"}},
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "PROTECTED_PATH_BLOCKED" {
		t.Fatalf("err = %v, want PROTECTED_PATH_BLOCKED", err)
	}
	raw, _ := os.ReadFile(filepath.Join(ws, ".gitea", "workflows", "ci.yml"))
	if string(raw) != "name: ci\n" {
		t.Fatalf("protected file was modified: %q", string(raw))
	}
	for _, bad := range []string{"../escape.txt", "/etc/passwd", ".git/config"} {
		if _, err := applyWorkspaceChanges(ws, model.Repository{}, llmCodeResult{Changes: []llmFileChange{{Path: bad, Content: "x"}}}); err == nil {
			t.Fatalf("path %q should be rejected", bad)
		}
	}
	if _, err := applyWorkspaceChanges(ws, repo, llmCodeResult{Deletes: []string{".gitea/workflows/ci.yml"}}); err == nil {
		t.Fatalf("deleting protected path should be rejected")
	}
}

func TestApplyAndCollectWorkspacePatch(t *testing.T) {
	ws := initGitWorkspace(t)
	repo := model.Repository{ProtectedPaths: []string{".gitea/workflows/**"}}
	baseSHA, err := runHostGit(context.Background(), ws, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	res := llmCodeResult{
		Summary: "add feature",
		Changes: []llmFileChange{{Path: "feature.go", Content: "package main\n\nfunc feature() {}\n"}},
	}
	applied, err := applyWorkspaceChanges(ws, repo, res)
	if err != nil || applied != 1 {
		t.Fatalf("apply: applied=%d err=%v", applied, err)
	}
	patch, files, err := (&Service{}).collectWorkspacePatch(context.Background(), ws, baseSHA, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patch, "feature.go") || len(files) != 1 || files[0] != "feature.go" {
		t.Fatalf("unexpected patch/files: files=%v patch=%q", files, patch)
	}
	final, err := buildResultFromWorkspace(ws, res, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Changes) != 1 || final.Changes[0].Path != "feature.go" {
		t.Fatalf("unexpected final result: %+v", final)
	}
}

func TestApplyAndDeletePatch(t *testing.T) {
	ws := initGitWorkspace(t)
	repo := model.Repository{}
	baseSHA, _ := runHostGit(context.Background(), ws, nil, "rev-parse", "HEAD")
	if _, err := applyWorkspaceChanges(ws, repo, llmCodeResult{
		Changes: []llmFileChange{{Path: "main.go", Content: "package main\n\nfunc main() { println(1) }\n"}},
		Deletes: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	patch, files, err := (&Service{}).collectWorkspacePatch(context.Background(), ws, baseSHA, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !strings.Contains(patch, "println(1)") {
		t.Fatalf("files=%v patch=%q", files, patch)
	}
}

func TestCollectWorkspaceContext(t *testing.T) {
	ws := initGitWorkspace(t)
	if err := os.WriteFile(filepath.Join(ws, "refund.go"), []byte("package main\n\nfunc refund() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree, files, err := collectWorkspaceContext(ws, "退款 refund", 10, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tree, "main.go") || !strings.Contains(files, "refund.go") {
		t.Fatalf("tree=%q files=%q", tree, files)
	}
}

func TestDetectWorkspaceTest(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module test\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	if cmd, skipped := s.detectWorkspaceTest(ws); cmd != "go test ./..." || skipped != "" {
		t.Fatalf("go.mod detection: cmd=%q skipped=%q", cmd, skipped)
	}
	ws2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws2, "package.json"), []byte(`{"scripts":{"test":"vitest run"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmd, skipped := s.detectWorkspaceTest(ws2); cmd == "" || skipped != "" {
		t.Fatalf("package.json detection: cmd=%q skipped=%q", cmd, skipped)
	}
	if cmd, skipped := s.detectWorkspaceTest(t.TempDir()); cmd != "" || skipped == "" {
		t.Fatalf("empty workspace detection: cmd=%q skipped=%q", cmd, skipped)
	}
}

func TestSafeWorkspacePathRejectsSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "link")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	if _, err := safeWorkspacePath(ws, "link/evil.txt"); err == nil {
		t.Fatalf("symlink escape should be rejected")
	}
}

func TestSandboxGenerateApplyTestRepairsFailingTests(t *testing.T) {
	var calls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := calls.Add(1)
		content := ""
		switch n {
		case 1:
			// First change leaves the failing test untouched.
			content = `{"summary":"add docs","pr_body":"docs","tests":"","changes":[{"path":"docs.txt","content":"hello\n"}],"deletes":[]}`
		default:
			userMsg := ""
			for _, m := range req.Messages {
				if m.Role == "user" {
					userMsg = m.Content
				}
			}
			if !strings.Contains(userMsg, "测试") || !strings.Contains(userMsg, "退出码") || !strings.Contains(userMsg, "FAIL") {
				t.Errorf("repair prompt missing test failure context: %q", userMsg)
			}
			content = `{"summary":"fix add","pr_body":"fix","tests":"","changes":[{"path":"main.go","content":"package main\n\nfunc Add(a, b int) int { return a + b }\n\nfunc main() {}\n"}],"deletes":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		})
	}))
	defer mockLLM.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	cfg.SandboxMaxRepair = 1
	cfg.SandboxExecTimeout = 90 * time.Second
	svc := New(st, cfg)
	ctx := context.Background()
	lease, err := svc.Sandbox.Acquire(ctx, sandbox.AcquireRequest{RunID: "run-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Sandbox.Release(ctx, lease)
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(lease.Workspace, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/sandboxtest\n\ngo 1.22\n")
	write("main.go", "package main\n\nfunc Add(a, b int) int { return a - b }\n\nfunc main() {}\n")
	write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatalf(\"bad add\")\n\t}\n}\n")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = lease.Workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("add", "-A")
	run("commit", "-m", "init")
	baseSHA, err := runHostGit(ctx, lease.Workspace, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	llm := &llmClient{kind: "openai", baseURL: mockLLM.URL, model: "mock", hc: mockLLM.Client()}
	runRec := model.Run{ID: "run-test", Kind: model.RunKindImplement, Mode: model.RunModeNormal}
	ms := milestones(runRec.Kind, runRec.Mode)
	finalRes, patch, files, testSummary, err := svc.sandboxGenerateApplyTest(ctx, runRec, model.Repository{ID: "repo-test"}, lease, baseSHA, ms, "system", "user", llm, 3, 4, 5, 6)
	if err != nil {
		t.Fatalf("sandboxGenerateApplyTest: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("LLM calls = %d, want 2 (initial + 1 repair)", got)
	}
	if !strings.Contains(testSummary, "go test ./... (exit 0") {
		t.Fatalf("test summary = %q", testSummary)
	}
	if len(files) < 2 || !strings.Contains(patch, "main.go") || !strings.Contains(patch, "docs.txt") {
		t.Fatalf("files=%v patch=%q", files, patch)
	}
	if len(finalRes.Changes) < 2 {
		t.Fatalf("final changes = %+v", finalRes.Changes)
	}
	fixed := false
	for _, ch := range finalRes.Changes {
		if ch.Path == "main.go" && strings.Contains(ch.Content, "a + b") {
			fixed = true
		}
	}
	if !fixed {
		t.Fatalf("final workspace result did not include repaired main.go: %+v", finalRes.Changes)
	}
	rows, err := svc.DB.Query(`SELECT seq,state,detail FROM run_steps WHERE run_id=? ORDER BY seq`, runRec.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[int]string{}
	for rows.Next() {
		var seq int
		var state, detail string
		if err := rows.Scan(&seq, &state, &detail); err != nil {
			t.Fatal(err)
		}
		seen[seq] = state + ":" + detail
	}
	if !strings.HasPrefix(seen[5], "done:") || !strings.Contains(seen[5], "exit=0") {
		t.Fatalf("test step = %q", seen[5])
	}
	if !strings.HasPrefix(seen[6], "done:") || !strings.Contains(seen[6], "sha256") {
		t.Fatalf("patch step = %q", seen[6])
	}
}

func TestHostStatusUsesSandboxRuntimeAndSlots(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "host.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)
	hs := svc.HostStatus()
	if hs.Sandbox.Mode != "process" {
		t.Fatalf("sandbox mode = %q, want process", hs.Sandbox.Mode)
	}
	if hs.Capacity.CPUCores <= 0 || hs.Usage.WorkspaceDiskTotalGB <= 0 {
		t.Fatalf("host stats not populated: %+v", hs)
	}
	now := nowRFC()
	if _, err := svc.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,needs_sandbox,created_at,queued_at,started_at,max_steps_snapshot) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		"run-slot", model.RunKindImplement, model.RunModeNormal, "dev", "kexer", model.RunRunning, 1, now, now, now, 7); err != nil {
		t.Fatal(err)
	}
	svc.upsertSandboxSlot("run-slot")
	hs = svc.HostStatus()
	if hs.Usage.SlotsUsed != 1 || hs.Usage.SandboxRunning != 1 {
		t.Fatalf("slots used=%d sandbox=%d, want 1/1", hs.Usage.SlotsUsed, hs.Usage.SandboxRunning)
	}
	svc.releaseSandboxSlot("run-slot")
	hs = svc.HostStatus()
	if hs.Usage.SlotsUsed != 0 {
		t.Fatalf("slots used after release = %d, want 0", hs.Usage.SlotsUsed)
	}
}
