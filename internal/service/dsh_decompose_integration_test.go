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
	"testing"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

func TestDSHDecomposeInReadOnlySandboxIntegration(t *testing.T) {
	if os.Getenv("WB_TEST_DSH_DEV") != "1" {
		t.Skip("set WB_TEST_DSH_DEV=1 with Docker and wb-sandbox:v1.5.0")
	}
	archive := makeTarGz(t, map[string]string{
		"repo-main/README.md":   "# repo-api\n",
		"repo-main/src/main.go": "package main\n",
	})
	giteaMux := http.NewServeMux()
	giteaMux.HandleFunc("/api/v1/repos/org/repo-api/branches/main", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"id": "commit-main-1"}})
	})
	giteaMux.HandleFunc("/api/v1/repos/org/repo-api/archive/main.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(archive)
	})
	gitea := httptest.NewServer(giteaMux)
	defer gitea.Close()

	contract, _ := json.Marshal(map[string]any{
		"feasibility": "ready", "summary": "可在 repo-api 中完成订单查询",
		"tasks": []map[string]any{{
			"title": "新增订单查询接口", "goal": "提供按订单号查询订单详情接口",
			"summary": "新增订单查询接口", "repo_id": "repo-api",
			"estimated_files": 1, "estimated_lines": 40,
			"scope_in": []string{"GET /orders/:id"}, "scope_out": []string{"订单创建"},
			"evidence":            []string{"README.md"},
			"acceptance_criteria": []map[string]any{{"id": "AC1", "text": "合法请求返回订单详情", "verify": "go test ./..."}},
			"verification":        []string{"go test ./..."}, "risk": "无", "reason": "单一接口变更",
		}},
	})
	llmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if strings.Contains(string(body), "Create a concise title") {
			dshMockSSE(w,
				`{"id":"t","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":"Decompose Mock"},"finish_reason":null}]}`,
				`{"id":"t","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
			return
		}
		content, _ := json.Marshal(string(contract))
		dshMockSSE(w,
			fmt.Sprintf(`{"id":"m","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","content":%s},"finish_reason":null}]}`, content),
			`{"id":"m","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}}`)
	})
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	llm := httptest.NewUnstartedServer(llmHandler)
	llm.Listener = ln
	llm.Start()
	defer llm.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := "2026-01-02T00:00:00Z"
	if _, err := st.DB.Exec(`INSERT INTO users(id,username,email,display_name,role,auth_source,password_hash,gitea_url,gitea_linked,gitea_token,created_at)
		VALUES('u-1','kexer','k@example.com','kexer','admin','local','',?,'1','test-token',?)`, gitea.URL, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO repositories(id,name,full_name,default_branch,created_at) VALUES('gitea-1','repo-api','org/repo-api','main',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-1','订单查询','按订单号查询','u-1','kexer','open',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES('req-1','gitea-1','["main"]',?)`, now); err != nil {
		t.Fatal(err)
	}
	llmBaseURL := "http://127.0.0.1:" + portOf(t, ln.Addr().String()) + "/v1"
	if _, err := st.DB.Exec(`INSERT INTO assistant_profiles(username,assistant_id,provider,model,base_url,api_key,supports_vision,prompt,version,updated_at)
		VALUES('kexer','asst-req','custom','mock-model',?,'test-key',0,'',1,?)`, llmBaseURL, now); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.SandboxMode = "docker"
	cfg.SandboxImage = os.Getenv("WB_SANDBOX_IMAGE")
	if cfg.SandboxImage == "" {
		cfg.SandboxImage = "wb-sandbox:v1.5.0"
	}
	cfg.SandboxWorkspaceRoot = t.TempDir()
	cfg.DSHDecomposeMode = "dsh"
	cfg.DSHEgressMode = "proxy"
	cfg.DSHEgressNetwork = "wb-dsh-egress-decompose-test"
	cfg.DSHEgressAllowPrivate = true
	svc := New(st, cfg)
	if svc.Sandbox.Mode() != "docker" {
		t.Skipf("docker sandbox unavailable: %+v", svc.Sandbox.Info(context.Background()))
	}
	asst, err := svc.getAssistantForUser("req", "kexer")
	if err != nil {
		t.Fatal(err)
	}
	repos, err := svc.requirementRepos("req-1")
	if err != nil || len(repos) != 1 {
		t.Fatalf("repos=%v err=%v", repos, err)
	}
	outcome, meta, err := svc.dshDecompose(model.Run{ID: "run-decompile-it", RequirementID: "req-1", Requester: "kexer"}, asst, "订单查询", "按订单号查询详情", repos, decomposeAttachmentContext{})
	if err != nil {
		t.Fatalf("dshDecompose: %v", err)
	}
	if outcome.Feasibility != "ready" || len(outcome.Drafts) != 1 || outcome.Drafts[0].RepoID != "gitea-1" {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if len(outcome.Drafts[0].Evidence) == 0 || outcome.Drafts[0].Evidence[0] != "README.md" {
		t.Fatalf("unexpected evidence: %+v", outcome.Drafts[0].Evidence)
	}
	if meta["engine"] != "dsh" || meta["sandbox_mode"] != "docker" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}
