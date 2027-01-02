package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

func TestParseLLMDecomposeResultUsesSharedContract(t *testing.T) {
	repos := []model.Repository{{ID: "gitea-1", Name: "repo-api", FullName: "org/repo-api", DefaultBranch: "main"}}
	files := map[string][]RepoSnapshotFile{
		"gitea-1": {{Path: "src/main.go", Kind: "source", Summary: "main entry"}},
	}
	valid := `{"feasibility":"ready","summary":"可拆","tasks":[{"title":"接口","goal":"提供接口","summary":"接口摘要","repo_id":"repo-api","estimated_files":2,"estimated_lines":80,"evidence":["src/main.go"],"acceptance_criteria":[{"id":"AC1","text":"返回 200","verify":"go test ./..."}]}]}`
	out, err := parseLLMDecomposeResult(valid, repos, files)
	if err != nil {
		t.Fatalf("valid llm result rejected: %v", err)
	}
	if len(out.Drafts) != 1 || out.Drafts[0].RepoID != "gitea-1" || out.Drafts[0].Evidence[0] != "src/main.go" {
		t.Fatalf("unexpected draft: %+v", out.Drafts)
	}
	cases := []struct {
		name  string
		text  string
		files map[string][]RepoSnapshotFile
		want  string
	}{
		{"missing evidence", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"acceptance_criteria":["ok"]}]}`, files, "缺少 evidence"},
		{"fake evidence", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"evidence":["src/nope.go"],"acceptance_criteria":["ok"]}]}`, files, "不在已索引快照"},
		{"evidence without snapshot", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, map[string][]RepoSnapshotFile{}, "没有索引快照"},
		{"missing estimates", `{"tasks":[{"title":"t","goal":"g","repo_id":"repo-api","evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, files, "规模估算"},
		{"multi without split reason", `{"tasks":[{"title":"a","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"evidence":["src/main.go"],"acceptance_criteria":["ok"]},{"title":"b","goal":"g","repo_id":"repo-api","estimated_files":1,"estimated_lines":20,"evidence":["src/main.go"],"acceptance_criteria":["ok"]}]}`, files, "缺少 split_reason"},
		{"clarify", `{"feasibility":"needs_clarification","summary":"需要确认","questions":["是否改表？"]}`, files, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := parseLLMDecomposeResult(tc.text, repos, tc.files)
			if tc.want == "" {
				if err != nil || out.Feasibility != "needs_clarification" || len(out.Drafts) != 0 {
					t.Fatalf("unexpected clarify result: %+v err=%v", out, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestEnsureRepoTreeStreamsAndReusesCache(t *testing.T) {
	archive := makeTarGz(t, map[string]string{
		"repo-main/README.md":   "# Repo",
		"repo-main/src/main.go": "package main\nfunc main() {}\n",
	})
	var archiveHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/org/repo/branches/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"main","commit":{"id":"abc123"}}`))
	})
	mux.HandleFunc("/api/v1/repos/org/repo/archive/main.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		archiveHits.Add(1)
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(archive)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)
	c := newGiteaClient(srv.URL, "token")
	repo := model.Repository{ID: "gitea-1", Name: "repo", FullName: "org/repo", DefaultBranch: "main"}
	commit, tree, release, err := svc.acquireRepoTree(context.Background(), c, repo, "main")
	if err != nil {
		t.Fatalf("acquireRepoTree: %v", err)
	}
	if commit != "abc123" || !repoCacheTreeReady(tree) {
		t.Fatalf("unexpected tree: commit=%q tree=%q", commit, tree)
	}
	_, tree2, release2, err := svc.acquireRepoTree(context.Background(), c, repo, "main")
	if err != nil || tree2 != tree {
		t.Fatalf("cache miss on second call: tree=%q tree2=%q err=%v", tree, tree2, err)
	}
	release2()
	release()
	if archiveHits.Load() != 1 {
		t.Fatalf("archive downloaded %d times, want 1", archiveHits.Load())
	}
	ws := t.TempDir()
	if err := svc.materializeRepoTree(tree, ws); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(ws, "README.md")); err != nil || !strings.Contains(string(raw), "Repo") {
		t.Fatalf("materialized README: %q err=%v", raw, err)
	}
	if st, err := os.Lstat(filepath.Join(ws, "README.md")); err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("workspace must contain regular files: %v %v", st, err)
	}
	if meta, ok := readRepoCacheMeta(tree); !ok || meta.SizeBytes <= 0 || meta.CommitSHA != "abc123" {
		t.Fatalf("cache metadata missing/invalid: %+v ok=%v", meta, ok)
	}
}

func TestSelectIndexCandidatesTopK(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# Root"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 90 {
		p := filepath.Join(root, "src", "dir", fmt.Sprintf("f%03d.go", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package main\nfunc F() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := selectIndexCandidates(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != indexMaxFiles {
		t.Fatalf("want %d candidates, got %d", indexMaxFiles, len(out))
	}
	if out[0].path != "README.md" {
		t.Fatalf("readme should sort first, got %q", out[0].path)
	}
}

func TestScopedRequestIdentityDoesNotLeakAcrossRequests(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	root := New(st, cfg)
	var wg sync.WaitGroup
	users := []string{"alice", "bob", "carol", "dave"}
	for i := 0; i < 20; i++ {
		u := users[i%len(users)]
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			scoped := root.ForRequest(model.User{ID: "u-" + name, Username: name, DisplayName: name}, "csrf")
			scoped.audit("test.concurrent", "requirement", "req-1", map[string]any{"user": name})
		}(u)
	}
	wg.Wait()
	rows, err := st.DB.Query(`SELECT actor FROM audit_log WHERE action='test.concurrent'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			t.Fatal(err)
		}
		if actor == "" || actor == "kexer" {
			t.Fatalf("request identity leaked to background default: actor=%q", actor)
		}
		n++
	}
	if n != 20 {
		t.Fatalf("want 20 audit rows, got %d", n)
	}
}

func TestCompleteDecomposePublishesHeuristicTasksAtomically(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)
	for _, k := range []string{"WB_LLM_API_KEY", "WB_DEEPSEEK_API_KEY", "WB_OPENAI_API_KEY", "WB_ANTHROPIC_API_KEY"} {
		t.Setenv(k, "")
	}
	now := nowRFC()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.DB.Exec(q, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	exec(`INSERT INTO repositories(id,name,full_name,default_branch,created_at) VALUES(?,?,?,?,?)`, "gitea-1", "repo-api", "org/repo-api", "main", now)
	exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`, "req-1", "新增订单查询", "希望支持按订单号查询订单详情", "u-1", "kexer", "open", now, now)
	exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES(?,?,?,?)`, "req-1", "gitea-1", `["main"]`, now)
	files, _ := json.Marshal([]RepoSnapshotFile{{Path: "src/order.go", Kind: "source", Summary: "订单查询处理", Symbols: []string{"GetOrder"}}})
	exec(`INSERT INTO repo_snapshots(repo_id,branch,status,commit_sha,files_json,indexed_at,updated_at) VALUES(?,?,?,?,?,?,?)`, "gitea-1", "main", "ready", "abc", string(files), now, now)
	exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,requirement_id,step_count,max_steps_snapshot,created_at,queued_at,started_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"run-decompose-test", model.RunKindDecompose, model.RunModeNormal, "req", "kexer", model.RunRunning, "execute", "req-1", 1, 4, now, now, now)
	run := model.Run{ID: "run-decompose-test", RequirementID: "req-1", Requester: "kexer", Kind: model.RunKindDecompose, Mode: model.RunModeNormal, StartedAt: now}
	if err := svc.completeDecompose(run); err != nil {
		t.Fatalf("completeDecompose: %v", err)
	}
	if m := svc.Metrics(); m.Decompose.HeuristicRuns == 0 || m.Decompose.Runs == 0 {
		t.Fatalf("decompose metrics not recorded: %+v", m.Decompose)
	}
	var count int
	if err := svc.DB.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id='req-1' AND source_run_id='run-decompose-test'`).Scan(&count); err != nil || count == 0 {
		t.Fatalf("expected published tasks, count=%d err=%v", count, err)
	}
	var seq int
	if err := svc.DB.QueryRow(`SELECT source_seq FROM tasks WHERE requirement_id='req-1' ORDER BY sort_order LIMIT 1`).Scan(&seq); err != nil || seq != 0 {
		t.Fatalf("source_seq not persisted: %d %v", seq, err)
	}
	// Calling again with the same run must be idempotent and not duplicate tasks.
	if err := svc.completeDecompose(run); err != nil {
		t.Fatalf("second completeDecompose: %v", err)
	}
	var count2 int
	_ = svc.DB.QueryRow(`SELECT count(*) FROM tasks WHERE requirement_id='req-1'`).Scan(&count2)
	if count2 != count {
		t.Fatalf("duplicate tasks published: before=%d after=%d", count, count2)
	}
}

func TestLoadDecomposeAttachmentsIncludesParsedText(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)
	now := nowRFC()
	if _, err := svc.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-att','R','', 'u-1','kexer','open',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO attachments(id,requirement_id,kind,filename,size_bytes,mime_type,parse_status,created_at,content) VALUES('att-1','req-att','md','spec.md',3,'text/markdown','ready',?,?)`, now, []byte("附件需求")); err != nil {
		t.Fatal(err)
	}
	ctx := svc.loadDecomposeAttachments("req-att", false)
	if ctx.Count != 1 || ctx.TextCount != 1 || !strings.Contains(ctx.Text, "附件需求") {
		t.Fatalf("attachment text not loaded: %+v", ctx)
	}
}

func TestDSHModeSkipsRepoIndexWait(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	now := nowRFC()
	_, _ = st.DB.Exec(`INSERT INTO repositories(id,name,full_name,default_branch,created_at) VALUES('gitea-1','repo-api','org/repo-api','main',?)`, now)
	_, _ = st.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-1','R','', 'u-1','kexer','open',?,?)`, now, now)
	_, _ = st.DB.Exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES('req-1','gitea-1','["main"]',?)`, now)
	svc := New(st, cfg)
	svc.Config.DSHDecomposeMode = "dsh"
	if svc.decomposeWaitingForIndex("req-1") {
		t.Fatal("DSH mode must not wait for repo_index")
	}
	svc.Config.DSHDecomposeMode = "llm"
	if !svc.decomposeWaitingForIndex("req-1") {
		t.Fatal("LLM mode should wait for missing repo snapshot")
	}
}

func TestWithEnvWhitelistDropsSecretsAndKeepsOverrides(t *testing.T) {
	t.Setenv("WB_GITEA_ADMIN_TOKEN", "admin-secret")
	t.Setenv("CUSTOM_SECRET", "do-not-leak")
	t.Setenv("PATH", "/usr/bin:/bin")
	env := withEnv(map[string]string{"WB_DSH_PROVIDER_KEY": "provider-key"})
	joined := strings.Join(env, "\n")
	for _, bad := range []string{"admin-secret", "do-not-leak"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("secret %q leaked into dsh env: %v", bad, env)
		}
	}
	if !strings.Contains(joined, "WB_DSH_PROVIDER_KEY=provider-key") || !strings.Contains(joined, "PATH=/usr/bin:/bin") {
		t.Fatalf("safe env missing: %v", env)
	}
}
