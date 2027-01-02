package service

import (
	"strings"
	"testing"

	"mini-workflow/internal/model"
)

func seedOpenPR(t *testing.T, svc *Service) {
	t.Helper()
	now := "2026-01-02T00:00:00Z"
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO repositories(id,name,full_name,default_branch,created_at) VALUES('repo-1','repo','org/repo','main',?)`, []any{now}},
		{`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES('req-1','R','', 'u-1','kexer','open',?,?)`, []any{now, now}},
		{`INSERT INTO tasks(id,requirement_id,title,created_at,updated_at) VALUES('task-1','req-1','T',?,?)`, []any{now, now}},
		{`INSERT INTO task_bindings(id,task_id,repository_id,issue_number,issue_state,created_at) VALUES('bind-1','task-1','repo-1',1,'open',?)`, []any{now}},
		{`INSERT INTO pull_requests(id,number,repository_id,task_id,title,body_md,head_ref,base_ref,head_sha,base_sha,state,created_at,updated_at) VALUES('pr-1',1,'repo-1','task-1','PR title','PR body','feature/one','main','abc123','base123','open',?,?)`, []any{now, now}},
	}
	for _, s := range stmts {
		if _, err := svc.DB.Exec(s.q, s.args...); err != nil {
			t.Fatalf("seed %s: %v", s.q, err)
		}
	}
}

func TestContinuePRCreatesPinnedModeRunAndSharesPRLock(t *testing.T) {
	svc, _ := newHardeningService(t)
	seedOpenPR(t, svc)
	scoped := svc.ForRequest(model.User{Username: "kexer", DisplayName: "kexer", Role: model.RoleAdmin}, "csrf")

	res, err := scoped.ContinuePR("pr-1", "补充边界测试并保持接口兼容")
	if err != nil {
		t.Fatalf("ContinuePR: %v", err)
	}
	if res.Run == nil || res.Run.Mode != model.RunModeContinuePR || res.Run.PullRequestID != "pr-1" || res.Run.TaskID != "task-1" {
		t.Fatalf("unexpected run: %+v", res.Run)
	}
	if res.Run.Meta["instruction"] != "补充边界测试并保持接口兼容" {
		t.Fatalf("instruction meta missing: %+v", res.Run.Meta)
	}
	if _, err := scoped.ContinuePR("pr-1", "再来一次"); err == nil {
		t.Fatal("second continue_pr must be rejected while active")
	} else if ae, ok := err.(*APIError); !ok || ae.Code != "CONTINUE_PR_ACTIVE" {
		t.Fatalf("want CONTINUE_PR_ACTIVE, got %v", err)
	}
	// fix_findings shares the per-PR active lock with continue_pr.
	now := "2026-01-02T00:00:00Z"
	if _, err := svc.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id)
		VALUES('fix-1','implement','fix_findings','dev','kexer','queued',?,?,'pr-1')`, now, now); err == nil {
		t.Fatal("fix_findings must not coexist with active continue_pr on same PR")
	}
}

func TestContinuePRRejectsClosedPRAndMissingInstruction(t *testing.T) {
	svc, _ := newHardeningService(t)
	seedOpenPR(t, svc)
	scoped := svc.ForRequest(model.User{Username: "kexer", DisplayName: "kexer", Role: model.RoleAdmin}, "csrf")
	if _, err := scoped.ContinuePR("pr-1", "  "); err == nil || !strings.Contains(err.Error(), "INSTRUCTION_REQUIRED") {
		t.Fatalf("want INSTRUCTION_REQUIRED, got %v", err)
	}
	if _, err := svc.DB.Exec(`UPDATE pull_requests SET state='closed' WHERE id='pr-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := scoped.ContinuePR("pr-1", "改一下"); err == nil {
		t.Fatal("closed PR must be rejected")
	}
}

func TestContinuePRTaskAndPRCommentTriggers(t *testing.T) {
	svc, _ := newHardeningService(t)
	seedOpenPR(t, svc)
	scoped := svc.ForRequest(model.User{Username: "kexer", DisplayName: "kexer", Role: model.RoleAdmin}, "csrf")
	res, err := scoped.CreateComment("task", "task-1", "@开发助手 continue_pr 补充说明文档", "")
	if err != nil {
		t.Fatalf("task comment: %v", err)
	}
	if res.Run == nil || res.Run.Mode != model.RunModeContinuePR || res.Run.PullRequestID != "pr-1" {
		t.Fatalf("task trigger did not create continue_pr: %+v", res.Run)
	}
	// Cancel queued run so a PR-scope trigger can be tested on the same PR.
	if _, err := svc.DB.Exec(`UPDATE agent_runs SET status='cancelled' WHERE id=?`, res.Run.ID); err != nil {
		t.Fatal(err)
	}
	res2, err := scoped.CreateComment("pull_request", "pr-1", "@开发助手 continue_pr 再补充一条", "")
	if err != nil {
		t.Fatalf("pr comment: %v", err)
	}
	if res2.Run == nil || res2.Run.Mode != model.RunModeContinuePR {
		t.Fatalf("PR comment trigger did not create continue_pr: %+v", res2.Run)
	}
}

func TestContinuePRLegacyFallbackIsExplicitUnsupported(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.DevAgentMode = "llm"
	err := svc.completeImplementSandboxed(model.Run{ID: "run-x", Kind: model.RunKindImplement, Mode: model.RunModeContinuePR})
	if err == nil {
		t.Fatal("legacy continue_pr must fail explicitly")
	}
	if ae, ok := err.(*APIError); !ok || ae.Code != "CONTINUE_PR_UNSUPPORTED" {
		t.Fatalf("want CONTINUE_PR_UNSUPPORTED, got %v", err)
	}
}
