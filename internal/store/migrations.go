package store

import (
	"database/sql"
	"fmt"
	"time"
)

const currentSchemaVersion = 6

func (s *Store) runMigrations() error {
	if err := s.applyMigration(1, migrateRepoSnapshotsKeyTx); err != nil {
		return err
	}
	if err := s.applyMigration(2, migrateActiveRunIndexesTx); err != nil {
		return err
	}
	if err := s.applyMigration(3, migrateContinuePRIndexTx); err != nil {
		return err
	}
	if err := s.applyMigration(4, migrateRunLogColumnsTx); err != nil {
		return err
	}
	if err := s.applyMigration(5, migrateTestTimeoutColumnsTx); err != nil {
		return err
	}
	if err := s.applyMigration(6, migrateTaskBindingsUniqueTx); err != nil {
		return err
	}
	return nil
}

// migrateTaskBindingsUniqueTx enforces one binding per (task, repository).
// Legacy duplicate bindings kept only the newest row (highest rowid, the one
// whose Gitea issue number is current) before adding the unique index.
func migrateTaskBindingsUniqueTx(tx *sql.Tx) error {
	if _, err := tx.Exec(`DELETE FROM task_bindings WHERE rowid NOT IN (SELECT MAX(rowid) FROM task_bindings GROUP BY task_id, repository_id)`); err != nil {
		return err
	}
	_, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_bindings_task_repo ON task_bindings(task_id, repository_id)`)
	return err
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

// migrateRunLogColumnsTx adds run log lifecycle flags to legacy databases.
func migrateRunLogColumnsTx(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA table_info(agent_runs)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil {
			existing[name] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, c := range []struct {
		name string
		ddl  string
	}{
		{"logs_expired", "logs_expired INTEGER NOT NULL DEFAULT 0"},
		{"logs_truncated", "logs_truncated INTEGER NOT NULL DEFAULT 0"},
		{"logs_omitted", "logs_omitted INTEGER NOT NULL DEFAULT 0"},
	} {
		if existing[c.name] {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE agent_runs ADD COLUMN " + c.ddl); err != nil {
			return err
		}
	}
	return nil
}

// migrateTestTimeoutColumnsTx adds per-repo/task test timeout settings.
func migrateTestTimeoutColumnsTx(tx *sql.Tx) error {
	specs := []struct {
		table  string
		column string
		ddl    string
	}{
		{"tasks", "test_timeout_sec", "test_timeout_sec INTEGER NOT NULL DEFAULT 0"},
		{"tasks", "suggested_test_timeout_sec", "suggested_test_timeout_sec INTEGER NOT NULL DEFAULT 0"},
		{"tasks", "test_timeout_source", "test_timeout_source TEXT NOT NULL DEFAULT ''"},
		{"tasks", "test_timeout_reason", "test_timeout_reason TEXT NOT NULL DEFAULT ''"},
	}
	existing := map[string]map[string]bool{}
	for _, spec := range specs {
		cols, ok := existing[spec.table]
		if !ok {
			cols = map[string]bool{}
			rows, err := tx.Query(`PRAGMA table_info(` + spec.table + `)`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var cid, notnull, pk int
				var name, ctype string
				var dflt any
				if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil {
					cols[name] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			existing[spec.table] = cols
		}
		if cols[spec.column] {
			continue
		}
		if _, err := tx.Exec("ALTER TABLE " + spec.table + " ADD COLUMN " + spec.ddl); err != nil {
			return err
		}
	}
	return nil
}

// migrateContinuePRIndexTx shares one active-run lock per PR between
// fix_findings and continue_pr.
func migrateContinuePRIndexTx(tx *sql.Tx) error {
	// fix_findings and continue_pr both append commits to an existing PR branch;
	// they must share one active-run lock per PR.
	if _, err := tx.Exec(`UPDATE agent_runs SET status='failed', error='legacy duplicate active PR implement run', ended_at=created_at
		WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('fix_findings','continue_pr') AND pull_request_id<>''
		AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode IN ('fix_findings','continue_pr') GROUP BY pull_request_id)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_runs_active_fix_findings`); err != nil {
		return err
	}
	_, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_pr_impl
		ON agent_runs(pull_request_id)
		WHERE kind='implement' AND mode IN ('fix_findings','continue_pr') AND status IN ('queued','running') AND pull_request_id<>''`)
	return err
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
