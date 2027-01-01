package store

import (
	"database/sql"
	"fmt"
	"time"
)

const currentSchemaVersion = 2

func (s *Store) runMigrations() error {
	if err := s.applyMigration(1, migrateRepoSnapshotsKeyTx); err != nil {
		return err
	}
	if err := s.applyMigration(2, migrateActiveRunIndexesTx); err != nil {
		return err
	}
	return nil
}

func (s *Store) applyMigration(version int, fn func(*sql.Tx) error) error {
	var applied int
	if err := s.DB.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=?`, version).Scan(&applied); err != nil {
		return fmt.Errorf("schema migration check %d: %w", version, err)
	}
	if applied > 0 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return fmt.Errorf("schema migration %d begin: %w", version, err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return fmt.Errorf("schema migration %d: %w", version, err)
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version,applied_at) VALUES(?,?)`, version, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("schema migration %d record: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("schema migration %d commit: %w", version, err)
	}
	return nil
}

// migrateRepoSnapshotsKey upgrades the legacy repo_id-only snapshot table to
// (repo_id, branch) so requirements bound to different branches never
// overwrite each other's index.
func migrateRepoSnapshotsKeyTx(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA table_info(repo_snapshots)`)
	if err != nil {
		return err
	}
	pkCols := map[string]int{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && pk > 0 {
			pkCols[name] = pk
		}
	}
	rows.Close()
	if _, hasRepo := pkCols["repo_id"]; hasRepo {
		if _, hasBranch := pkCols["branch"]; hasBranch && len(pkCols) == 2 {
			return nil
		}
	}
	if _, err := tx.Exec(`ALTER TABLE repo_snapshots RENAME TO repo_snapshots_legacy`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE repo_snapshots(
		repo_id TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'missing',
		commit_sha TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]',
		error TEXT NOT NULL DEFAULT '', indexed_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(repo_id, branch))`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO repo_snapshots(repo_id,branch,status,commit_sha,files_json,error,indexed_at,updated_at)
		SELECT repo_id, CASE WHEN branch<>'' THEN branch ELSE '' END, status, commit_sha, files_json, error, indexed_at, updated_at FROM repo_snapshots_legacy`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE repo_snapshots_legacy`); err != nil {
		return err
	}
	return nil
}

// migrateActiveRunIndexesTx runs once, aligns active-run uniqueness with the
// service predicates, deduplicates legacy data and backfills source_seq.
func migrateActiveRunIndexesTx(tx *sql.Tx) error {
	cleanup := []string{
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active decompose run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='decompose' AND requirement_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='decompose' GROUP BY requirement_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active repo_index run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='repo_index' AND repository_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='repo_index' GROUP BY repository_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active implement run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('normal','continue_pr') AND task_id<>'' AND repository_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('normal','continue_pr') GROUP BY task_id, repository_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active fix_findings run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='implement' AND mode='fix_findings' AND pull_request_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode='fix_findings' GROUP BY pull_request_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active review run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='review' AND pull_request_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='review' GROUP BY pull_request_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active diagnose run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='diagnose' AND pull_request_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='diagnose' GROUP BY pull_request_id)`,
	}
	for _, q := range cleanup {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	rows, err := tx.Query(`SELECT id, source_run_id FROM tasks WHERE source_run_id<>'' ORDER BY rowid`)
	if err != nil {
		return err
	}
	type taskSeq struct{ id, runID string }
	var pending []taskSeq
	for rows.Next() {
		var x taskSeq
		if rows.Scan(&x.id, &x.runID) == nil {
			pending = append(pending, x)
		}
	}
	rows.Close()
	next := map[string]int{}
	for _, x := range pending {
		seq := next[x.runID]
		next[x.runID] = seq + 1
		if _, err := tx.Exec(`UPDATE tasks SET source_seq=? WHERE id=?`, seq, x.id); err != nil {
			return err
		}
	}
	drops := []string{
		`DROP INDEX IF EXISTS idx_runs_active_implement`,
		`DROP INDEX IF EXISTS idx_runs_active_pr`,
	}
	for _, q := range drops {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	indexes := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_decompose ON agent_runs(requirement_id) WHERE kind='decompose' AND status IN ('queued','running') AND requirement_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_repo_index ON agent_runs(repository_id) WHERE kind='repo_index' AND status IN ('queued','running') AND repository_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_impl_task ON agent_runs(task_id, repository_id) WHERE kind='implement' AND mode IN ('normal','continue_pr') AND status IN ('queued','running') AND task_id<>'' AND repository_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_fix_findings ON agent_runs(pull_request_id) WHERE kind='implement' AND mode='fix_findings' AND status IN ('queued','running') AND pull_request_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_review ON agent_runs(pull_request_id) WHERE kind='review' AND status IN ('queued','running') AND pull_request_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_diagnose ON agent_runs(pull_request_id) WHERE kind='diagnose' AND status IN ('queued','running') AND pull_request_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_source_run_seq ON tasks(source_run_id, source_seq) WHERE source_run_id<>''`,
	}
	for _, q := range indexes {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}
