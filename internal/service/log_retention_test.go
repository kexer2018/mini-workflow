package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"mini-workflow/internal/model"
)

func insertLogTestRun(t *testing.T, svc *Service, id, status, createdAt, endedAt, requirementID string) {
	t.Helper()
	_, err := svc.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,requirement_id,created_at,ended_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, model.RunKindImplement, model.RunModeNormal, "dev", "kexer", status, "execute", requirementID, createdAt, endedAt)
	if err != nil {
		t.Fatalf("insert run %s: %v", id, err)
	}
}

func countRunSteps(t *testing.T, svc *Service, runID string) int {
	t.Helper()
	var n int
	if err := svc.DB.QueryRow(`SELECT count(*) FROM run_steps WHERE run_id=?`, runID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunLogRetentionTTLAndActiveProtection(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.RunLogRetentionDays = 30
	svc.Config.RunLogFailedRetentionDays = 90
	svc.Config.RunLogGlobalMaxMB = 100
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40).Format(time.RFC3339)
	veryOld := now.AddDate(0, 0, -100).Format(time.RFC3339)
	recent := now.AddDate(0, 0, -1).Format(time.RFC3339)

	insertLogTestRun(t, svc, "run-old-ok", model.RunSucceeded, old, old, "")
	insertLogTestRun(t, svc, "run-old-fail-kept", model.RunFailed, old, old, "")
	insertLogTestRun(t, svc, "run-old-fail-expired", model.RunFailed, veryOld, veryOld, "")
	insertLogTestRun(t, svc, "run-recent-ok", model.RunSucceeded, recent, recent, "")
	_, err := svc.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,created_at,ended_at)
		VALUES('run-active','implement','normal','dev','kexer','running','execute',?,'')`, veryOld)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-old-ok", "run-old-fail-kept", "run-old-fail-expired", "run-recent-ok", "run-active"} {
		svc.saveRunStep(id, 1, "step", "测试步骤", "done", "detail", 0)
	}

	stats, err := svc.gcRunLogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.ExpiredRuns != 2 {
		t.Fatalf("expired runs=%d, want 2", stats.ExpiredRuns)
	}
	assertLogs := func(id string, wantSteps int, wantExpired bool) {
		t.Helper()
		if got := countRunSteps(t, svc, id); got != wantSteps {
			t.Fatalf("%s steps=%d, want %d", id, got, wantSteps)
		}
		var expired int
		if err := svc.DB.QueryRow(`SELECT logs_expired FROM agent_runs WHERE id=?`, id).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		if (expired == 1) != wantExpired {
			t.Fatalf("%s logs_expired=%d, want %v", id, expired, wantExpired)
		}
	}
	assertLogs("run-old-ok", 0, true)
	assertLogs("run-old-fail-kept", 1, false)
	assertLogs("run-old-fail-expired", 0, true)
	assertLogs("run-recent-ok", 1, false)
	assertLogs("run-active", 1, false)
}

func TestRunLogGlobalBudgetEvictsSucceededFirst(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.RunLogRetentionDays = 3650
	svc.Config.RunLogFailedRetentionDays = 3650
	svc.Config.RunLogGlobalMaxMB = 1
	svc.Config.RunLogMaxPerRunKB = 4096
	now := time.Now().UTC()
	failedAt := now.AddDate(0, 0, -10).Format(time.RFC3339)
	succeededAt := now.AddDate(0, 0, -1).Format(time.RFC3339)
	insertLogTestRun(t, svc, "run-failed-old", model.RunFailed, failedAt, failedAt, "")
	insertLogTestRun(t, svc, "run-succeeded-new", model.RunSucceeded, succeededAt, succeededAt, "")
	svc.saveRunStep("run-failed-old", 1, "step", "失败步骤", "failed", strings.Repeat("f", 600<<10), 0)
	svc.saveRunStep("run-succeeded-new", 1, "step", "成功步骤", "done", strings.Repeat("s", 500<<10), 0)

	stats, err := svc.gcRunLogs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.GlobalEvictedRuns != 1 {
		t.Fatalf("global evicted=%d, want 1", stats.GlobalEvictedRuns)
	}
	if countRunSteps(t, svc, "run-failed-old") != 1 {
		t.Fatal("failed run logs should be retained ahead of succeeded logs")
	}
	if countRunSteps(t, svc, "run-succeeded-new") != 0 {
		t.Fatal("newer succeeded run should be evicted before older failed run under global cap")
	}
	var expired int
	if err := svc.DB.QueryRow(`SELECT logs_expired FROM agent_runs WHERE id='run-succeeded-new'`).Scan(&expired); err != nil || expired != 1 {
		t.Fatalf("succeeded run should be marked expired: expired=%d err=%v", expired, err)
	}
}

func TestRunLogPerRunBudgetTrimsOldSuccessfulTools(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.RunLogMaxPerRunKB = 2
	svc.Config.RunLogRetentionDays = 3650
	now := time.Now().UTC().Format(time.RFC3339)
	insertLogTestRun(t, svc, "run-trim", model.RunRunning, now, "", "")
	svc.saveRunStep("run-trim", 1, "step", "准备", "done", "phase detail", 0)
	for i := range 5 {
		svc.saveRunStep("run-trim", 100+i, "tool", "DSH 工具: read", "done", fmt.Sprintf("tool-%d %s", i, strings.Repeat("a", 400)), 0)
	}
	svc.saveRunStep("run-trim", 105, "tool", "DSH 工具: bash", "failed", "failed "+strings.Repeat("b", 400), 0)

	omitted, err := svc.trimRunLogBudget("run-trim")
	if err != nil {
		t.Fatal(err)
	}
	if omitted == 0 {
		t.Fatal("expected tool steps to be omitted")
	}
	var truncated, totalOmitted int
	if err := svc.DB.QueryRow(`SELECT logs_truncated, logs_omitted FROM agent_runs WHERE id='run-trim'`).Scan(&truncated, &totalOmitted); err != nil {
		t.Fatal(err)
	}
	if truncated != 1 || totalOmitted != omitted {
		t.Fatalf("flags truncated=%d omitted=%d, want 1/%d", truncated, totalOmitted, omitted)
	}
	if n := countRunSteps(t, svc, "run-trim"); n >= 7 {
		t.Fatalf("expected some tool rows removed, have %d rows", n)
	}
	var failedTools, notices int
	_ = svc.DB.QueryRow(`SELECT count(*) FROM run_steps WHERE run_id='run-trim' AND step_type='tool' AND state='failed'`).Scan(&failedTools)
	_ = svc.DB.QueryRow(`SELECT count(*) FROM run_steps WHERE run_id='run-trim' AND step_type='notice'`).Scan(&notices)
	if failedTools != 1 {
		t.Fatalf("failed tool step should be preserved, got %d", failedTools)
	}
	if notices != 1 {
		t.Fatalf("truncation notice step missing, got %d", notices)
	}
	bytes, err := svc.runLogBytesForRun("run-trim")
	if err != nil {
		t.Fatal(err)
	}
	if bytes > svc.runLogMaxPerRunBytes() {
		t.Fatalf("run log bytes=%d exceeds budget %d", bytes, svc.runLogMaxPerRunBytes())
	}
	detail, err := svc.RunDetail("run-trim")
	if err != nil {
		t.Fatal(err)
	}
	if !detail.LogsTruncated || detail.LogsOmitted != omitted {
		t.Fatalf("RunDetail flags truncated=%v omitted=%d", detail.LogsTruncated, detail.LogsOmitted)
	}
	if len(detail.Steps) == 0 || detail.Steps[len(detail.Steps)-1].Type != "notice" {
		t.Fatalf("notice step not returned: %+v", detail.Steps)
	}
}

func TestRunDetailMarksOldLogsExpiredWithoutSyntheticSteps(t *testing.T) {
	svc, _ := newHardeningService(t)
	svc.Config.RunLogRetentionDays = 30
	old := time.Now().UTC().AddDate(0, 0, -40).Format(time.RFC3339)
	insertLogTestRun(t, svc, "run-legacy-old", model.RunSucceeded, old, old, "")
	run, err := svc.RunDetail("run-legacy-old")
	if err != nil {
		t.Fatal(err)
	}
	if !run.LogsExpired {
		t.Fatal("old run should be marked logs_expired on read")
	}
	if len(run.Steps) != 0 {
		t.Fatalf("expired run should not synthesize milestone steps: %+v", run.Steps)
	}
}

func TestDeleteRequirementCascadesRunSteps(t *testing.T) {
	svc, _ := newHardeningService(t)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := svc.DB.Exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at)
		VALUES('req-log','R','','u','k','open',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	insertLogTestRun(t, svc, "run-req-log", model.RunSucceeded, now, now, "req-log")
	svc.saveRunStep("run-req-log", 1, "step", "步骤", "done", "detail", 0)
	reqSvc := svc.ForRequest(model.User{Username: "kexer", DisplayName: "kexer", Role: model.RoleAdmin}, "csrf")
	if err := reqSvc.DeleteRequirement("req-log"); err != nil {
		t.Fatal(err)
	}
	if n := countRunSteps(t, svc, "run-req-log"); n != 0 {
		t.Fatalf("run_steps remained after requirement delete: %d", n)
	}
}
