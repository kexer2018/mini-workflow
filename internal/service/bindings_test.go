package service

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"mini-workflow/internal/store"
)

func TestConfirmBindingsRejectsChangingLockedTask(t *testing.T) {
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
		"req-test", "R", "", "u-1", "kexer", "open", now, now)
	exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES(?,?,?,?)`, "repo-1", "repo-one", "org/repo-one", now)
	exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES(?,?,?,?)`, "repo-2", "repo-two", "org/repo-two", now)
	exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		"task-1", "req-test", "T", "S", "", "draft", "ai", now, now)
	exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_state,created_at) VALUES(?,?,?,?,?)`,
		"binding-1", "task-1", "repo-1", "creating", now)

	_, err = svc.ConfirmBindings("req-test", []BindingConfirmItem{{TaskID: "task-1", RepositoryIDs: []string{"repo-2"}}})
	if err == nil {
		t.Fatal("expected locked binding error")
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "TASK_BINDING_LOCKED" || ae.Status != http.StatusConflict {
		t.Fatalf("unexpected error: %v", err)
	}
	var count int
	if err := svc.DB.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id=?`, "task-1").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("locked task binding changed: count=%d", count)
	}
}
