package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mini-workflow/internal/model"
)

func insertTimeoutRepo(t *testing.T, svc *Service, id string) {
	t.Helper()
	now := nowRFC()
	if _, err := svc.DB.Exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES(?,?,?,?)`,
		id, id, "org/"+id, now); err != nil {
		t.Fatal(err)
	}
}

func insertTimeoutRequirement(t *testing.T, svc *Service, id string) {
	t.Helper()
	now := nowRFC()
	if _, err := svc.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "测试需求", "测试正文", "u1", "tester", "open", now, now); err != nil {
		t.Fatal(err)
	}
}

func TestTestTimeoutResolutionAndSnapshot(t *testing.T) {
	svc, _ := newHardeningService(t)
	insertTimeoutRequirement(t, svc, "req-tt")
	insertTimeoutRepo(t, svc, "repo-tt")
	now := nowRFC()
	if _, err := svc.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,created_at,updated_at,test_timeout_sec) VALUES('task-tt','req-tt','超时任务',?,?,600)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,created_at,updated_at) VALUES('task-inherit','req-tt','继承任务',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}

	plan, err := svc.resolveTestTimeoutForEnqueue(enqueueOpts{Kind: model.RunKindImplement, TaskID: "task-tt", RepositoryID: "repo-tt"})
	if err != nil || plan.Seconds != 600 || plan.Source != testTimeoutSourceTask {
		t.Fatalf("task timeout plan=%+v err=%v", plan, err)
	}
	plan, err = svc.resolveTestTimeoutForEnqueue(enqueueOpts{Kind: model.RunKindImplement, TaskID: "task-tt", RepositoryID: "repo-tt", TestTimeoutSec: 900})
	if err != nil || plan.Seconds != 900 || plan.Source != testTimeoutSourceRunOverride {
		t.Fatalf("override timeout plan=%+v err=%v", plan, err)
	}
	if _, err := svc.resolveTestTimeoutForEnqueue(enqueueOpts{Kind: model.RunKindImplement, TaskID: "task-tt", RepositoryID: "repo-tt", TestTimeoutSec: 5}); err == nil {
		t.Fatal("expected invalid override error")
	}
	plan, err = svc.resolveTestTimeoutForEnqueue(enqueueOpts{Kind: model.RunKindImplement, TaskID: "task-inherit", RepositoryID: "repo-tt"})
	if err != nil || plan.Seconds != 300 || plan.Source != testTimeoutSourceGlobal {
		t.Fatalf("fallback timeout plan=%+v err=%v", plan, err)
	}
	plan, err = svc.resolveTestTimeoutForEnqueue(enqueueOpts{Kind: model.RunKindImplement, RepositoryID: "repo-none"})
	if err != nil || plan.Seconds != 300 || plan.Source != testTimeoutSourceGlobal {
		t.Fatalf("global timeout plan=%+v err=%v", plan, err)
	}

	run, _, err := svc.enqueueRun(enqueueOpts{
		Kind: model.RunKindImplement, Mode: model.RunModeNormal,
		RequirementID: "req-tt", TaskID: "task-inherit", RepositoryID: "repo-tt",
		Requester: "tester", TestTimeoutSec: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.TestTimeoutSec != 900 || run.TestTimeoutSource != testTimeoutSourceRunOverride {
		t.Fatalf("run snapshot timeout=%d source=%q", run.TestTimeoutSec, run.TestTimeoutSource)
	}
}

func TestSuggestTestTimeoutUsesHistoryAndBounds(t *testing.T) {
	svc, _ := newHardeningService(t)
	insertTimeoutRepo(t, svc, "repo-hist")
	now := nowRFC()
	for i, ms := range []int64{10000, 20000, 30000, 40000} {
		runID := "run-hist-" + string(rune('a'+i))
		if _, err := svc.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,repository_id,created_at,ended_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			runID, model.RunKindImplement, model.RunModeNormal, "dev", "tester", model.RunSucceeded, "finalize", "repo-hist", now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`INSERT INTO run_steps(id,run_id,seq,step_type,label,state,detail,duration_ms,created_at) VALUES(?,?,5,'step','运行测试','done','',?,?)`,
			"step-"+runID+"-5", runID, ms, now); err != nil {
			t.Fatal(err)
		}
	}
	sec, source, reason := svc.suggestTestTimeout(model.Repository{ID: "repo-hist"}, 0, "")
	if sec != 300 || source != testTimeoutSourceSuggested || !strings.Contains(reason, "p90") {
		t.Fatalf("history suggestion sec=%d source=%q reason=%q", sec, source, reason)
	}
	sec, source, reason = svc.suggestTestTimeout(model.Repository{ID: "repo-hist"}, 600, "任务较大")
	if sec != 600 || source != testTimeoutSourceAI || reason != "任务较大" {
		t.Fatalf("ai suggestion sec=%d source=%q reason=%q", sec, source, reason)
	}
	sec, _, _ = svc.suggestTestTimeout(model.Repository{ID: "repo-hist"}, 5000, "")
	if sec != 1800 {
		t.Fatalf("ai upper clamp sec=%d, want 1800", sec)
	}
	sec, _, _ = svc.suggestTestTimeout(model.Repository{ID: "repo-hist"}, 5, "")
	if sec != 60 {
		t.Fatalf("ai lower clamp sec=%d, want 60", sec)
	}
}

func TestTaskAndRepoTimeoutSettings(t *testing.T) {
	svc, _ := newHardeningService(t)
	insertTimeoutRequirement(t, svc, "req-settings")
	insertTimeoutRepo(t, svc, "repo-settings")

	res, err := svc.CreateTask("req-settings", TaskCreateInput{Title: "超时任务", Summary: "s", TestTimeoutSec: 600})
	if err != nil {
		t.Fatal(err)
	}
	if res.Task.TestTimeoutSec != 600 || res.Task.TestTimeoutSource != testTimeoutSourceManual {
		t.Fatalf("created task timeout=%d source=%q", res.Task.TestTimeoutSec, res.Task.TestTimeoutSource)
	}
	if _, err := svc.CreateTask("req-settings", TaskCreateInput{Title: "非法超时", TestTimeoutSec: 5}); err == nil {
		t.Fatal("expected invalid create timeout error")
	}
	v := 900
	res, err = svc.UpdateTask(res.Task.ID, TaskPatch{TestTimeoutSec: &v})
	if err != nil {
		t.Fatal(err)
	}
	if res.Task.TestTimeoutSec != 900 || res.Task.TestTimeoutSource != testTimeoutSourceManual {
		t.Fatalf("updated task timeout=%d source=%q", res.Task.TestTimeoutSec, res.Task.TestTimeoutSource)
	}
	zero := 0
	res, err = svc.UpdateTask(res.Task.ID, TaskPatch{TestTimeoutSec: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if res.Task.TestTimeoutSec != 0 || res.Task.TestTimeoutSource != "" {
		t.Fatalf("cleared task timeout=%d source=%q", res.Task.TestTimeoutSec, res.Task.TestTimeoutSource)
	}
	bad := 10
	var ae *APIError
	if _, err := svc.UpdateTask(res.Task.ID, TaskPatch{TestTimeoutSec: &bad}); !errors.As(err, &ae) || ae.Code != "TEST_TIMEOUT_INVALID" {
		t.Fatalf("want TEST_TIMEOUT_INVALID, got %v", err)
	}

}

func TestRunWorkspaceTestsTimeoutReturnsStructuredError(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.SandboxTestCmd = "printf before-timeout; sleep 2"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lease, err := svc.acquireSandboxLease(ctx, model.Run{ID: "run-timeout-test", Requester: "tester"}, model.Repository{ID: "repo-timeout"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.releaseSandboxLease(model.Run{ID: "run-timeout-test"}, lease)
	start := time.Now()
	cmd, skipped, res, err := svc.runWorkspaceTests(ctx, lease, testTimeoutPlan{Seconds: 1, Source: testTimeoutSourceRunOverride})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if skipped != "" || cmd == "" || !strings.Contains(cmd, "before-timeout") {
		t.Fatalf("unexpected command/skipped cmd=%q skipped=%q", cmd, skipped)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "SANDBOX_TEST_TIMEOUT" {
		t.Fatalf("want SANDBOX_TEST_TIMEOUT, got %v", err)
	}
	if !strings.Contains(err.Error(), "timeout=1s") || !strings.Contains(err.Error(), "before-timeout") {
		t.Fatalf("timeout message missing details: %s", err.Error())
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(start))
	}
	if !strings.Contains(res.Stdout, "before-timeout") {
		t.Fatalf("partial output missing: %+v", res)
	}
}
