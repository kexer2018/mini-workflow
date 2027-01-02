package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mini-workflow/internal/model"
)

func TestDSHStreamStateParsesUsageToolsAndErrors(t *testing.T) {
	st := newDSHStreamState()
	lines := []string{
		`{"type":"session","sessionId":"session-x","cwd":"/workspace"}`,
		`{"type":"status","phase":"step_start","turn":1,"step":1}`,
		`{"type":"tool_call","callId":"call_1","tool":"bash","input":{"command":"pwd; id"}}`,
		`{"type":"tool_result","callId":"call_1","status":"completed","result":"/workspace\nuid=501"}`,
		`{"type":"status","phase":"step_end","turn":1,"step":1,"usage":{"inputTokens":50,"outputTokens":10,"totalTokens":60}}`,
		`{"type":"tool_call","callId":"call_2","tool":"write","input":{"file_path":"/etc/passwd"}}`,
		`{"type":"tool_result","callId":"call_2","status":"error","result":"denied","error":{"name":"FsError","code":"FS_SANDBOX_DENIED"}}`,
		`{"type":"status","phase":"step_end","turn":1,"step":2,"usage":{"inputTokens":20,"outputTokens":4,"totalTokens":24}}`,
		`{"type":"final","sessionId":"session-x","reason":{"kind":"completed"},"text":"done"}`,
	}
	for _, line := range lines {
		if err := st.consumeLine([]byte(line)); err != nil {
			t.Fatalf("consumeLine(%s): %v", line, err)
		}
	}
	if err := st.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	res := st.res
	if res.SessionID != "session-x" || res.FinalText != "done" || res.FinalReason != "completed" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.ToolCallCount != 2 || len(res.ToolEvents) != 2 {
		t.Fatalf("tool count/events: %+v", res)
	}
	if !strings.Contains(res.ToolEvents[0].Input, "pwd; id") || res.ToolEvents[0].Status != "completed" || !strings.Contains(res.ToolEvents[0].Result, "uid=501") {
		t.Fatalf("first tool event: %+v", res.ToolEvents[0])
	}
	if res.ToolEvents[1].Status != "error" || !strings.Contains(res.ToolEvents[1].Error, "FS_SANDBOX_DENIED") {
		t.Fatalf("second tool event: %+v", res.ToolEvents[1])
	}
	if res.Usage.InputTokens != 70 || res.Usage.OutputTokens != 14 || res.Usage.TotalTokens != 84 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestBuildDSHDevPatchEnablesWritablePresetAndBash(t *testing.T) {
	dev := buildDSHDevPatch("openai", "http://gateway/v1", "mock-model", "system")
	for _, want := range []string{"wb-dev:", "sandbox: workspace-write", "approval: never", "defaultPreset: wb-dev", "personaPrefix: \"system\""} {
		if !strings.Contains(dev, want) {
			t.Fatalf("dev patch missing %q:\n%s", want, dev)
		}
	}
	if strings.Contains(dev, "- id: tool-bash\n  disabled: true") {
		t.Fatalf("dev patch must keep tool-bash enabled:\n%s", dev)
	}
	if !strings.Contains(dev, "- id: tool-web\n  disabled: true") {
		t.Fatalf("dev patch should keep web disabled:\n%s", dev)
	}
	readonly := buildDSHPatch("openai", "http://gateway/v1", "mock-model", "system")
	if !strings.Contains(readonly, "defaultPreset: wb-readonly") || !strings.Contains(readonly, "- id: tool-bash\n  disabled: true") {
		t.Fatalf("readonly patch regressed:\n%s", readonly)
	}
}

func TestWorkspaceGitDetailsStayOutsideAgentWorkspace(t *testing.T) {
	ctx := context.Background()
	bare := filepath.Join(t.TempDir(), "repo.git")
	seed := t.TempDir()
	if _, err := runHostGit(ctx, seed, nil, "init", "--bare", bare); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, seed, nil, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	_, _ = runHostGit(ctx, seed, nil, "config", "user.name", "Test")
	_, _ = runHostGit(ctx, seed, nil, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, seed, nil, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, seed, nil, "commit", "-m", "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := runHostGit(ctx, seed, nil, "push", bare, "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}

	ws := t.TempDir()
	if _, err := runHostGit(ctx, ws, nil, "clone", "--depth", "1", "--branch", "main", bare, "."); err != nil {
		t.Fatal(err)
	}
	gitDir := ws + ".git"
	if err := os.Rename(filepath.Join(ws, ".git"), gitDir); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(gitDir)
	baseSHA, err := runWorkspaceGit(ctx, ws, gitDir, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := model.Repository{ID: "repo-1", ProtectedPaths: []string{"protected/**"}}
	files, err := validateWorkspaceChanges(ctx, ws, gitDir, baseSHA, repo)
	if err != nil {
		t.Fatalf("validateWorkspaceChanges: %v", err)
	}
	if strings.Join(files, ",") != "a.txt,b.txt" {
		t.Fatalf("files = %v", files)
	}
	patch, files2, err := (&Service{}).collectWorkspacePatchWithGit(ctx, ws, gitDir, baseSHA, repo)
	if err != nil {
		t.Fatalf("collectWorkspacePatchWithGit: %v", err)
	}
	if !strings.Contains(patch, "two") || len(files2) != 2 {
		t.Fatalf("unexpected patch/files: files=%v patch=%q", files2, patch)
	}
	if _, err := runWorkspaceGit(ctx, ws, gitDir, nil, "commit", "-m", "test change"); err != nil {
		t.Fatal(err)
	}
	if _, err := runWorkspaceGit(ctx, ws, gitDir, nil, "push", bare, "HEAD:refs/heads/agent-work"); err != nil {
		t.Fatal(err)
	}
	got, err := runHostGit(ctx, bare, nil, "rev-parse", "refs/heads/agent-work")
	if err != nil || len(got) < 7 {
		t.Fatalf("pushed branch missing: %q err=%v", got, err)
	}
}

func TestValidateWorkspaceChangesBlocksProtectedPath(t *testing.T) {
	ctx := context.Background()
	bare := filepath.Join(t.TempDir(), "repo.git")
	seed := t.TempDir()
	_, _ = runHostGit(ctx, seed, nil, "init", "--bare", bare)
	_, _ = runHostGit(ctx, seed, nil, "init", "-b", "main")
	_, _ = runHostGit(ctx, seed, nil, "config", "user.name", "Test")
	_, _ = runHostGit(ctx, seed, nil, "config", "user.email", "test@example.com")
	_ = os.MkdirAll(filepath.Join(seed, "protected"), 0o755)
	_ = os.WriteFile(filepath.Join(seed, "protected", "secret.txt"), []byte("old\n"), 0o644)
	_, _ = runHostGit(ctx, seed, nil, "add", "-A")
	_, _ = runHostGit(ctx, seed, nil, "commit", "-m", "seed")
	_, _ = runHostGit(ctx, seed, nil, "push", bare, "HEAD:refs/heads/main")
	ws := t.TempDir()
	_, _ = runHostGit(ctx, ws, nil, "clone", "--depth", "1", "--branch", "main", bare, ".")
	gitDir := ws + ".git"
	if err := os.Rename(filepath.Join(ws, ".git"), gitDir); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(gitDir)
	baseSHA, _ := runWorkspaceGit(ctx, ws, gitDir, nil, "rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(ws, "protected", "secret.txt"), []byte("new\n"), 0o644)
	repo := model.Repository{ProtectedPaths: []string{"protected/**"}}
	_, err := validateWorkspaceChanges(ctx, ws, gitDir, baseSHA, repo)
	if err == nil || !strings.Contains(err.Error(), "PROTECTED_PATH_BLOCKED") {
		t.Fatalf("want protected path error, got %v", err)
	}
}
