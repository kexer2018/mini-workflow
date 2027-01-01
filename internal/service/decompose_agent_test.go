package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mini-workflow/internal/model"
)

func makeTestRepo(t *testing.T) (string, []model.Repository, map[string]string) {
	t.Helper()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "repo-api", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "repo-api", "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repos := []model.Repository{{ID: "gitea-1", Name: "repo-api", FullName: "org/repo-api", DefaultBranch: "main"}}
	dirs := map[string]string{"gitea-1": "repo-api"}
	return ws, repos, dirs
}

func TestParseDSHDecomposeResultBuildsContract(t *testing.T) {
	ws, repos, dirs := makeTestRepo(t)
	text := `{"feasibility":"ready","summary":"接口可变更","tasks":[{
		"title":"新增订单查询接口",
		"goal":"提供按订单号查询接口并在无权限时返回 403",
		"repo_id":"repo-api",
		"estimated_files":2,
		"estimated_lines":90,
		"scope_in":["GET /orders/:id","权限校验"],
		"scope_out":["订单创建"],
		"evidence":["src/main.go:12"],
		"acceptance_criteria":[
			{"id":"AC1","text":"合法请求返回 200 与订单 JSON","verify":"go test ./..."},
			"无权限返回 403"
		],
		"verification":["go test ./..."],
		"depends_on":["订单模型迁移"],
		"risk":"现有鉴权中间件行为需确认"
	}]}`
	outcome, err := parseDSHDecomposeResult(text, repos, ws, dirs)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if outcome.Feasibility != "ready" || outcome.Summary != "接口可变更" {
		t.Fatalf("unexpected outcome metadata: %+v", outcome)
	}
	drafts := outcome.Drafts
	if len(drafts) != 1 {
		t.Fatalf("want 1 draft, got %d", len(drafts))
	}
	d := drafts[0]
	if d.RepoID != "gitea-1" {
		t.Fatalf("repo alias not resolved: %q", d.RepoID)
	}
	if len(d.Evidence) != 1 || d.Evidence[0] != "src/main.go" {
		t.Fatalf("evidence not normalized: %#v", d.Evidence)
	}
	if len(d.AcceptanceCriteria) != 2 || d.AcceptanceCriteria[1].Verify != "人工验证" {
		t.Fatalf("acceptance criteria not normalized: %#v", d.AcceptanceCriteria)
	}
	if d.EstimatedFiles != 2 || d.EstimatedLines != 90 {
		t.Fatalf("size estimate lost: %+v", d)
	}
	for _, want := range []string{"## 目标", "## 规模估算", "## 范围", "## 证据", "## 验收标准", "AC1", "src/main.go", "订单模型迁移", "现有鉴权中间件行为需确认"} {
		if !strings.Contains(d.BodyMD, want) {
			t.Fatalf("body_md missing %q:\n%s", want, d.BodyMD)
		}
	}
	if d.Summary == "" || d.Reason == "" || d.Score <= 0 {
		t.Fatalf("missing draft fields: %+v", d)
	}
}

func TestParseDSHDecomposeResultRejectsInvalidContracts(t *testing.T) {
	ws, repos, dirs := makeTestRepo(t)
	many := make([]string, 0, dshMaxTasks+1)
	for range dshMaxTasks + 1 {
		many = append(many, `{"title":"t","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":10,"evidence":["src/main.go"],"acceptance_criteria":["ok"]}`)
	}
	cases := []struct {
		name string
		text string
		want string
	}{
		{"empty", `{"tasks":[]}`, "没有返回"},
		{"bad repo", `{"tasks":[{"title":"t","goal":"g","repo_id":"nope","evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, "不存在的仓库"},
		{"missing evidence", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","acceptance_criteria":["ok"]}]}`, "缺少 evidence"},
		{"fake evidence", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","evidence":["src/nope.go"],"acceptance_criteria":["ok"]}]}`, "不存在"},
		{"traversal evidence", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","evidence":["../secret"],"acceptance_criteria":["ok"]}]}`, "非法"},
		{"missing ac", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","evidence":["src/main.go"]}]}`, "至少需要 1 条"},
		{"too many", `{"tasks":[` + strings.Join(many, ",") + `]}`, "超过上限"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseDSHDecomposeResult(tc.text, repos, ws, dirs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseDSHDecomposeResultFeasibilityAndGranularity(t *testing.T) {
	ws, repos, dirs := makeTestRepo(t)
	out, err := parseDSHDecomposeResult(`{"feasibility":"needs_clarification","summary":"需要确认权限模型","questions":["是否允许修改表结构？"]}`, repos, ws, dirs)
	if err != nil {
		t.Fatalf("needs_clarification should parse: %v", err)
	}
	if out.Feasibility != "needs_clarification" || len(out.Questions) != 1 || len(out.Drafts) != 0 {
		t.Fatalf("unexpected clarification outcome: %+v", out)
	}
	out, err = parseDSHDecomposeResult(`{"feasibility":"infeasible","summary":"与现有单租户约束冲突"}`, repos, ws, dirs)
	if err != nil || out.Feasibility != "infeasible" || len(out.Drafts) != 0 {
		t.Fatalf("infeasible should parse without tasks: %+v err=%v", out, err)
	}
	validTask := `"title":"t","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"evidence":["src/main.go"],"acceptance_criteria":["ok"]`
	multi := `{"tasks":[{` + validTask + `,"split_reason":"独立接口"},{` + validTask + `,"split_reason":"独立接口"}]}`
	cases := []struct {
		name string
		text string
		want string
	}{
		{"invalid feasibility", `{"feasibility":"maybe","tasks":[]}`, "feasibility 非法"},
		{"clarify without questions", `{"feasibility":"needs_clarification","questions":[]}`, "至少需要 1 个 questions"},
		{"clarify with tasks", `{"feasibility":"needs_clarification","questions":["q"],"tasks":[{` + validTask + `}]}`, "不应返回 tasks"},
		{"missing size estimate", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, "规模估算"},
		{"too large", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","estimated_files":6,"estimated_lines":50,"evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, "预计改动过大"},
		{"multi without split reason", `{"tasks":[{` + validTask + `},{` + validTask + `}]}`, "缺少 split_reason"},
		{"overlapping evidence", multi, "evidence 高度重叠"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseDSHDecomposeResult(tc.text, repos, ws, dirs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func extractTestTar(t *testing.T, data []byte, dest string, max int64) error {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "archive.tar.gz")
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return extractTarFile(context.Background(), archive, dest, max)
}

func TestExtractTarGzFlattensArchiveRootAndStaysInside(t *testing.T) {
	dest := t.TempDir()
	data := makeTarGz(t, map[string]string{
		"repo-main/README.md":   "hello",
		"repo-main/src/main.go": "package main",
	})
	if err := extractTestTar(t, data, dest, 1<<20); err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "README.md")); err != nil || string(b) != "hello" {
		t.Fatalf("README not extracted at root: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(dest, "src", "main.go")); err != nil {
		t.Fatalf("nested file missing: %v", err)
	}

	outside := t.TempDir()
	dest2 := filepath.Join(outside, "dest")
	if err := os.MkdirAll(dest2, 0o755); err != nil {
		t.Fatal(err)
	}
	evil := makeTarGz(t, map[string]string{"../../evil.txt": "x"})
	if err := extractTestTar(t, evil, dest2, 1<<20); err != nil {
		t.Fatalf("sanitized extraction failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("archive escaped destination: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest2, "evil.txt")); err != nil {
		t.Fatalf("expected sanitized file inside dest: %v", err)
	}
}

func TestBuildDSHPatchUsesReadOnlyNativeTools(t *testing.T) {
	patch := buildDSHPatch("openai", "https://gateway.example/v1", "deepseek-chat", "base prompt\nline2")
	for _, want := range []string{
		"name: '@deepseek-ai/dsh-llm-pi-ai/provider'",
		"apiKeyEnv: WB_DSH_PROVIDER_KEY",
		"api: openai-completions",
		`baseURL: "https://gateway.example/v1"`,
		`- id: "deepseek-chat"`,
		"- id: agent-default-model",
		"- id: permission",
		"sandbox: read-only",
		"approval: never",
		"defaultPreset: wb-readonly",
		"- id: tool-registry-native\n  disabled: false",
		"- id: tool-registry-ptc\n  disabled: true",
		"- id: tool-bash\n  disabled: true",
		"- id: tool-web\n  disabled: true",
		"personaPrefix: \"base prompt\\nline2\"",
	} {
		if !strings.Contains(patch, want) {
			t.Fatalf("patch missing %q:\n%s", want, patch)
		}
	}
	if strings.Contains(patch, "test-secret-key") {
		t.Fatal("API key must not be written into the patch")
	}
	if !strings.Contains(buildDSHPatch("anthropic", "https://x", "claude", "p"), "api: anthropic-messages") {
		t.Fatal("anthropic provider should use anthropic-messages")
	}
}
