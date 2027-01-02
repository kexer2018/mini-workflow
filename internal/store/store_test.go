package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestOpenMigratesBranchKeyedRepoSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE repo_snapshots(
		repo_id TEXT PRIMARY KEY, status TEXT NOT NULL DEFAULT 'missing', branch TEXT NOT NULL DEFAULT '',
		commit_sha TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]',
		error TEXT NOT NULL DEFAULT '', indexed_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO repo_snapshots(repo_id,status,branch,commit_sha,files_json,indexed_at,updated_at) VALUES('repo-1','ready','main','abc','[{"path":"README.md"}]','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer st.Close()
	if _, err := st.DB.Exec(`INSERT INTO repo_snapshots(repo_id,branch,status,updated_at) VALUES('repo-1','release','ready','2026-01-01T00:00:01Z')`); err != nil {
		t.Fatalf("branch keyed insert failed: %v", err)
	}
	var n int
	if err := st.DB.QueryRow(`SELECT count(*) FROM repo_snapshots WHERE repo_id='repo-1'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected 2 branches after migration, n=%d err=%v", n, err)
	}
	// The old branch row must be preserved.
	var status string
	if err := st.DB.QueryRow(`SELECT status FROM repo_snapshots WHERE repo_id='repo-1' AND branch='main'`).Scan(&status); err != nil || status != "ready" {
		t.Fatalf("legacy row lost: status=%q err=%v", status, err)
	}
}

func TestOpenCreatesActiveRunAndSourceSeqIndexes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := "2026-01-01T00:00:00Z"
	_, err = st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,requirement_id) VALUES('r1','decompose','normal','req','u','queued',?,?,'req-1')`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,requirement_id) VALUES('r2','decompose','normal','req','u','queued',?,?,'req-1')`, now, now); err == nil {
		t.Fatal("expected active decompose unique index to reject duplicate")
	}
	if _, err := st.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,created_at,updated_at,source_run_id,source_seq) VALUES('t1','req-1','a',?,?,'run-x',0)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,created_at,updated_at,source_run_id,source_seq) VALUES('t2','req-1','b',?,?,'run-x',0)`, now, now); err == nil {
		t.Fatal("expected source_run_id/source_seq unique index to reject duplicate")
	}
	// review and diagnose are independent kinds and may coexist on one PR.
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('r3','review','normal','review','u','queued',?,?,'pr-1')`, now, now); err != nil {
		t.Fatalf("insert review: %v", err)
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('r4','diagnose','normal','ops','u','queued',?,?,'pr-1')`, now, now); err != nil {
		t.Fatalf("diagnose should coexist with review: %v", err)
	}
	// fix_findings is active-run unique per PR.
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('f1','implement','fix_findings','dev','u','queued',?,?,'pr-1')`, now, now); err != nil {
		t.Fatalf("insert fix_findings: %v", err)
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('f2','implement','fix_findings','dev','u','queued',?,?,'pr-1')`, now, now); err == nil {
		t.Fatal("expected active fix_findings unique index to reject duplicate")
	}
	// continue_pr and fix_findings share one active-run lock per PR.
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('c1','implement','continue_pr','dev','u','queued',?,?,'pr-2')`, now, now); err != nil {
		t.Fatalf("insert continue_pr: %v", err)
	}
	if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,created_at,queued_at,pull_request_id) VALUES('f3','implement','fix_findings','dev','u','queued',?,?,'pr-2')`, now, now); err == nil {
		t.Fatal("fix_findings must not coexist with active continue_pr on same PR")
	}
	var versions int
	if err := st.DB.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&versions); err != nil || versions != currentSchemaVersion {
		t.Fatalf("schema migrations recorded=%d err=%v, want %d", versions, err, currentSchemaVersion)
	}
}
