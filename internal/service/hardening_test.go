package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

func newHardeningService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	cfg.RunStaleAfter = time.Second
	return New(st, cfg), st
}

func TestReapStaleRunRecoversPlaceholderSlotAndUnblocksTarget(t *testing.T) {
	svc, st := newHardeningService(t)
	now := "2020-01-01T00:00:00Z"
	if _, err := st.DB.Exec(`INSERT INTO comments(id,scope_type,scope_id,author_type,state,run_id,payload,created_at,updated_at)
		VALUES('c-1','requirement','req-1','assistant','running','run-1','{"type":"stream","state":"running"}',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,worker_id,placeholder_comment_id,requirement_id,created_at,queued_at,started_at,heartbeat_at,max_steps_snapshot)
		VALUES('run-1','decompose','normal','req','kexer','running','execute','worker-1','c-1','req-1',?,?,?,?,4)`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO sandbox_slot(id,host_id,run_id,lease_expires_at,created_at) VALUES('slot-run-1','default','run-1',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if n := svc.reapStaleRuns(); n != 1 {
		t.Fatalf("reaped=%d want 1", n)
	}
	var status, commentState string
	_ = st.DB.QueryRow(`SELECT status FROM agent_runs WHERE id='run-1'`).Scan(&status)
	_ = st.DB.QueryRow(`SELECT state FROM comments WHERE id='c-1'`).Scan(&commentState)
	if status != model.RunFailed || commentState != "done" {
		t.Fatalf("reap state status=%q comment=%q", status, commentState)
	}
	var slots int
	_ = st.DB.QueryRow(`SELECT count(*) FROM sandbox_slot WHERE run_id='run-1'`).Scan(&slots)
	if slots != 0 {
		t.Fatalf("slot not released: %d", slots)
	}
	if svc.markRunSucceeded("run-1") {
		t.Fatal("late completion must not overwrite reaped run")
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,requirement_id)
		VALUES('run-2','decompose','normal','req','kexer','queued',?,?,'req-1')`, nowRFC(), nowRFC()); err != nil {
		t.Fatalf("reaped run should not block new run: %v", err)
	}
}

func TestEnqueueRunIsTransactionalAndRequiresRequester(t *testing.T) {
	svc, st := newHardeningService(t)
	root := svc
	if root.Me().Username != "" {
		t.Fatalf("root service must not expose implicit admin, got %q", root.Me().Username)
	}
	if _, _, err := root.enqueueRun(enqueueOpts{Kind: model.RunKindDecompose, RequirementID: "req-1"}); err == nil || !strings.Contains(err.Error(), "REQUESTER_REQUIRED") {
		t.Fatalf("root enqueueRun without requester: %v", err)
	}
	scoped := root.ForRequest(model.User{ID: "u-1", Username: "alice", DisplayName: "Alice"}, "csrf")
	if _, err := st.DB.Exec(`CREATE TRIGGER fail_comment_insert BEFORE INSERT ON comments BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	_, _, err := scoped.enqueueRun(enqueueOpts{
		Kind: model.RunKindDecompose, RequirementID: "req-1", ScopeType: "requirement", ScopeID: "req-1", Summary: "拆解",
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected comment failure, got %v", err)
	}
	var runs, comments int
	_ = st.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE requirement_id='req-1'`).Scan(&runs)
	_ = st.DB.QueryRow(`SELECT count(*) FROM comments WHERE scope_id='req-1'`).Scan(&comments)
	if runs != 0 || comments != 0 {
		t.Fatalf("transaction leaked rows: runs=%d comments=%d", runs, comments)
	}
	if _, err := st.DB.Exec(`DROP TRIGGER fail_comment_insert`); err != nil {
		t.Fatal(err)
	}
	run, c, err := scoped.enqueueRun(enqueueOpts{
		Kind: model.RunKindDecompose, RequirementID: "req-1", ScopeType: "requirement", ScopeID: "req-1", Summary: "拆解",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c == nil || c.RunID != run.ID || run.PlaceholderCommentID != c.ID {
		t.Fatalf("run/placeholder mismatch: run=%+v comment=%+v", run, c)
	}
	// fix_findings has its own active-run uniqueness.
	fix := enqueueOpts{Kind: model.RunKindImplement, Mode: model.RunModeFixFinding, PullRequestID: "pr-1", ScopeType: "pull_request", ScopeID: "pr-1", Summary: "fix"}
	if _, _, err := scoped.enqueueRun(fix); err != nil {
		t.Fatalf("first fix_findings enqueue: %v", err)
	}
	if _, _, err := scoped.enqueueRun(fix); err == nil || !strings.Contains(err.Error(), "FIX_FINDINGS_ACTIVE") {
		t.Fatalf("second fix_findings should conflict, got %v", err)
	}
}

func TestRepoCachePinBlocksDeletionAndMetricsIgnoreTemp(t *testing.T) {
	archive := makeTarGz(t, map[string]string{"repo-main/README.md": "# Repo"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/branches/main"):
			_, _ = w.Write([]byte(`{"name":"main","commit":{"id":"abc123"}}`))
		case strings.Contains(r.URL.Path, "/archive/"):
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc, _ := newHardeningService(t)
	svc.Config.RepoFetchConcurrency = 1
	c := newGiteaClient(srv.URL, "token")
	repo := model.Repository{ID: "gitea-1", Name: "repo", FullName: "org/repo", DefaultBranch: "main"}
	_, tree, release, err := svc.acquireRepoTree(context.Background(), c, repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	// A fake temp extraction directory must not count as a cache entry.
	_ = os.MkdirAll(filepath.Join(filepath.Dir(tree), ".extract-fake"), 0o755)
	if m := svc.Metrics(); m.CacheEntries != 1 || m.CacheBytes <= 0 {
		t.Fatalf("cache metrics wrong: entries=%d bytes=%d", m.CacheEntries, m.CacheBytes)
	}
	if svc.removeRepoCacheEntry(tree) {
		t.Fatal("pinned cache entry must not be deletable")
	}
	if !repoCacheTreeReady(tree) {
		t.Fatal("pinned tree removed")
	}
	release()
	if !svc.removeRepoCacheEntry(tree) {
		t.Fatal("unpinned cache entry should be deletable")
	}
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree still exists after deletion: %v", err)
	}
}

func TestRepoCacheBudgetRejectsArchiveDownload(t *testing.T) {
	var archiveHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/branches/main") {
			_, _ = w.Write([]byte(`{"name":"main","commit":{"id":"abc123"}}`))
			return
		}
		archiveHits++
		http.NotFound(w, r)
	}))
	defer srv.Close()
	svc, _ := newHardeningService(t)
	svc.Config.RepoCacheMaxBytes = 1
	c := newGiteaClient(srv.URL, "token")
	repo := model.Repository{ID: "gitea-1", Name: "repo", FullName: "org/repo", DefaultBranch: "main"}
	_, _, _, err := svc.acquireRepoTree(context.Background(), c, repo, "main")
	if err == nil || !strings.Contains(err.Error(), "预算不足") {
		t.Fatalf("expected budget error, got %v", err)
	}
	if archiveHits != 0 {
		t.Fatalf("archive should not be downloaded when budget is exhausted, hits=%d", archiveHits)
	}
}

func TestValidateRepoBindingsAllowsSingleBranchOnly(t *testing.T) {
	svc, st := newHardeningService(t)
	if _, err := st.DB.Exec(`INSERT INTO repositories(id,name,full_name,default_branch,branches,created_at) VALUES('repo-1','repo','org/repo','main','["main","dev"]',?)`, nowRFC()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.validateRepoBindings([]RepoBindingInput{{RepoID: "repo-1", Branches: []string{"main"}}}); err != nil {
		t.Fatalf("single branch rejected: %v", err)
	}
	if _, err := svc.validateRepoBindings([]RepoBindingInput{{RepoID: "repo-1", Branches: []string{"main", "dev"}}}); err == nil || !strings.Contains(err.Error(), "MULTIPLE_BRANCHES_UNSUPPORTED") {
		t.Fatalf("multi-branch binding should be rejected, got %v", err)
	}
	warnings := multiBranchWarnings([]model.Repository{{ID: "repo-1", Name: "repo", BoundBranches: []string{"main", "dev"}}})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "仅使用第一个分支") {
		t.Fatalf("legacy multi-branch warning missing: %v", warnings)
	}
}

func TestCommentPaginationBeforeAfterAndCounts(t *testing.T) {
	svc, st := newHardeningService(t)
	if _, err := st.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-1','R','','u','kexer','open',?,?)`, nowRFC(), nowRFC()); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		author := "human"
		if i == 2 {
			author = "system"
		}
		if _, err := st.DB.Exec(`INSERT INTO comments(id,scope_type,scope_id,author_type,author_name,payload,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			"c-"+string(rune('0'+i)), "requirement", "req-1", author, "u", `{"type":"text","body":"x"}`, nowRFC(), nowRFC()); err != nil {
			t.Fatal(err)
		}
	}
	page, err := svc.ListCommentsPage(CommentQuery{RequirementID: "req-1", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != "c-4" || page.Items[1].ID != "c-5" || !page.HasMore || page.Total != 5 || page.ActivityCount != 1 {
		t.Fatalf("unexpected latest page: %+v", page)
	}
	older, err := svc.ListCommentsPage(CommentQuery{RequirementID: "req-1", Limit: 2, BeforeID: page.NextCursor})
	if err != nil || len(older.Items) != 2 || older.Items[0].ID != "c-2" || older.Items[1].ID != "c-3" || !older.HasMore {
		t.Fatalf("unexpected older page: %+v err=%v", older, err)
	}
	newer, err := svc.ListCommentsPage(CommentQuery{RequirementID: "req-1", Limit: 10, AfterID: "c-3"})
	if err != nil || len(newer.Items) != 2 || newer.Items[0].ID != "c-4" || newer.Items[1].ID != "c-5" || newer.HasMoreNewer {
		t.Fatalf("unexpected after page: %+v err=%v", newer, err)
	}
	if _, err := svc.ListCommentsPage(CommentQuery{RequirementID: "req-1", BeforeID: "c-3", AfterID: "c-2"}); err == nil {
		t.Fatal("expected both-cursor request to fail")
	}
}

func TestLoadDecomposeAttachmentsCapsVisionBytes(t *testing.T) {
	svc, st := newHardeningService(t)
	if _, err := st.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-1','R','','u','kexer','open',?,?)`, nowRFC(), nowRFC()); err != nil {
		t.Fatal(err)
	}
	blob := make([]byte, 1500<<10)
	for i := 1; i <= 3; i++ {
		if _, err := st.DB.Exec(`INSERT INTO attachments(id,requirement_id,kind,filename,size_bytes,mime_type,parse_status,created_at,content) VALUES(?,?,?,?,?,?,?,?,?)`,
			"att-"+string(rune('0'+i)), "req-1", "png", "x.png", len(blob), "image/png", "skipped", nowRFC(), blob); err != nil {
			t.Fatal(err)
		}
	}
	ac := svc.loadDecomposeAttachments("req-1", true)
	if ac.VisionCount != 2 || ac.ImageBytes > decomposeMaxVisionBytes {
		t.Fatalf("vision cap not enforced: count=%d bytes=%d max=%d", ac.VisionCount, ac.ImageBytes, decomposeMaxVisionBytes)
	}
}
