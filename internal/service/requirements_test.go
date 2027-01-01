package service

import (
	"path/filepath"
	"testing"

	"mini-workflow/internal/store"
)

func TestRequirementCountsExcludesSystemActivity(t *testing.T) {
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
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.DB.Exec(q, args...); err != nil {
			t.Fatalf("exec failed: %v", err)
		}
	}
	exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"req-count", "R", "", "u-1", "kexer", "open", now, now)
	exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		"t-count", "req-count", "T", "S", "", "draft", "ai", now, now)
	insertComment := func(id, scopeType, scopeID, authorType, name string) {
		exec(`INSERT INTO comments(id,scope_type,scope_id,author_type,author_key,author_name,payload,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, scopeType, scopeID, authorType, "", name, `{"body":"x"}`, now)
	}
	insertComment("c-human", "requirement", "req-count", "human", "kexer")
	insertComment("c-ai", "requirement", "req-count", "assistant", "需求助手")
	insertComment("c-task", "task", "t-count", "human", "kexer")
	insertComment("c-sys-1", "requirement", "req-count", "system", "系统")
	insertComment("c-sys-2", "requirement", "req-count", "system", "系统")

	counts := svc.requirementCounts("req-count", nil)
	if counts.Comments != 3 {
		t.Fatalf("comments count = %d, want 3 (system activity excluded)", counts.Comments)
	}
}
