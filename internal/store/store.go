// Package store provides the SQLite dev storage (schema + seed).
// The service layer owns SQL queries; this package is deliberately thin so the
// storage can later be swapped for PostgreSQL without touching HTTP handlers.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	DB *sql.DB
}

func Open(path string) (*Store, error) {
	if path == "" {
		path = "data/mini-workflow.db"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Multiple readers are safe with WAL; SQLite serializes writers via busy_timeout.
	db.SetMaxOpenConns(8)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	st := &Store{DB: db}
	if err := st.ensureSchema(); err != nil {
		db.Close()
		return nil, err
	}
	if err := st.seed(); err != nil {
		db.Close()
		return nil, err
	}
	if err := st.cleanupLegacyDemoData(); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error { return s.DB.Close() }

func (s *Store) ensureSchema() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS requirements(
			id TEXT PRIMARY KEY, title TEXT NOT NULL, body_md TEXT NOT NULL DEFAULT '',
			author_id TEXT NOT NULL DEFAULT '', author_name TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'open', created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS attachments(
			id TEXT PRIMARY KEY, requirement_id TEXT NOT NULL, kind TEXT NOT NULL,
			filename TEXT NOT NULL, size_bytes INTEGER NOT NULL DEFAULT 0, mime_type TEXT NOT NULL DEFAULT '',
			parse_status TEXT NOT NULL DEFAULT 'pending', parse_error TEXT NOT NULL DEFAULT '',
			parsed_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, content BLOB)`,
		`CREATE TABLE IF NOT EXISTS tasks(
			id TEXT PRIMARY KEY, requirement_id TEXT NOT NULL, title TEXT NOT NULL,
			summary TEXT NOT NULL DEFAULT '', body_md TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'draft', source TEXT NOT NULL DEFAULT 'ai',
			human_edited INTEGER NOT NULL DEFAULT 0, edited_by TEXT NOT NULL DEFAULT '', edited_at TEXT NOT NULL DEFAULT '',
			suggested_repo_id TEXT NOT NULL DEFAULT '', suggested_score REAL NOT NULL DEFAULT 0, suggested_reason TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0, source_run_id TEXT NOT NULL DEFAULT '', source_seq INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS task_bindings(
			id TEXT PRIMARY KEY, task_id TEXT NOT NULL, repository_id TEXT NOT NULL,
			issue_number INTEGER NOT NULL DEFAULT 0, issue_external_id TEXT NOT NULL DEFAULT '',
			issue_state TEXT NOT NULL DEFAULT 'creating', issue_created_at TEXT NOT NULL DEFAULT '',
			issue_sync_error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS comments(
			id TEXT PRIMARY KEY, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL,
			author_type TEXT NOT NULL, author_key TEXT NOT NULL DEFAULT '', author_name TEXT NOT NULL DEFAULT '',
			author_bot TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL DEFAULT '', reply_to_id TEXT NOT NULL DEFAULT '',
			payload TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS agent_runs(
			id TEXT PRIMARY KEY, kind TEXT NOT NULL, mode TEXT NOT NULL DEFAULT 'normal',
			assistant_key TEXT NOT NULL, requester TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'queued', phase TEXT NOT NULL DEFAULT 'prepare',
			needs_sandbox INTEGER NOT NULL DEFAULT 0, worker_id TEXT NOT NULL DEFAULT '',
			trigger_comment_id TEXT NOT NULL DEFAULT '', placeholder_comment_id TEXT NOT NULL DEFAULT '',
			requirement_id TEXT NOT NULL DEFAULT '', task_id TEXT NOT NULL DEFAULT '',
			repository_id TEXT NOT NULL DEFAULT '', pull_request_id TEXT NOT NULL DEFAULT '',
			step_count INTEGER NOT NULL DEFAULT 0, max_steps_snapshot INTEGER NOT NULL DEFAULT 0,
			latest_step TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, queued_at TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '', ended_at TEXT NOT NULL DEFAULT '',
			heartbeat_at TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
			retryable INTEGER NOT NULL DEFAULT 0, failed_phase TEXT NOT NULL DEFAULT '',
			cancel_requested INTEGER NOT NULL DEFAULT 0, meta TEXT NOT NULL DEFAULT '{}')`,
		`CREATE TABLE IF NOT EXISTS repositories(
			id TEXT PRIMARY KEY, name TEXT NOT NULL, full_name TEXT NOT NULL, lang TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '', default_branch TEXT NOT NULL DEFAULT 'main',
			required_checks TEXT NOT NULL DEFAULT '[]', protected_paths TEXT NOT NULL DEFAULT '[]',
			allow_partial_review INTEGER NOT NULL DEFAULT 0, protected_ack_min_role TEXT NOT NULL DEFAULT 'admin',
			branches TEXT NOT NULL DEFAULT '[]', ssh_url TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '[]', readme_summary TEXT NOT NULL DEFAULT '', top_files TEXT NOT NULL DEFAULT '[]',
			issue_count INTEGER NOT NULL DEFAULT 0, pr_count INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS requirement_repos(
			requirement_id TEXT NOT NULL, repository_id TEXT NOT NULL, branches TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL, PRIMARY KEY(requirement_id, repository_id))`,
		`CREATE TABLE IF NOT EXISTS repo_snapshots(
			repo_id TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'missing',
			commit_sha TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]',
			error TEXT NOT NULL DEFAULT '', indexed_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY(repo_id, branch))`,
		`CREATE TABLE IF NOT EXISTS pull_requests(
			id TEXT PRIMARY KEY, number INTEGER NOT NULL, repository_id TEXT NOT NULL,
			task_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, body_md TEXT NOT NULL DEFAULT '',
			head_ref TEXT NOT NULL, base_ref TEXT NOT NULL, head_sha TEXT NOT NULL, base_sha TEXT NOT NULL,
			state TEXT NOT NULL DEFAULT 'open', mergeable INTEGER NOT NULL DEFAULT 1,
			merge_commit_sha TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT 'agent',
			author_name TEXT NOT NULL DEFAULT '', author_is_bot INTEGER NOT NULL DEFAULT 0,
			protected_hits TEXT NOT NULL DEFAULT '[]', merged_by TEXT NOT NULL DEFAULT '', merged_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '',
			files TEXT NOT NULL DEFAULT '[]', script TEXT NOT NULL DEFAULT '{}')`,
		`CREATE TABLE IF NOT EXISTS review_results(
			id TEXT PRIMARY KEY, pr_id TEXT NOT NULL, run_id TEXT NOT NULL, head_sha TEXT NOT NULL,
			verdict TEXT NOT NULL, chunked INTEGER NOT NULL DEFAULT 0, skipped_files TEXT NOT NULL DEFAULT '[]',
			summary_md TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS findings(
			id TEXT PRIMARY KEY, pr_id TEXT NOT NULL, review_result_id TEXT NOT NULL,
			severity TEXT NOT NULL, file_path TEXT NOT NULL, line_start INTEGER NOT NULL DEFAULT 0,
			line_end INTEGER NOT NULL DEFAULT 0, body_md TEXT NOT NULL DEFAULT '', suggestion TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'open', resolved_by TEXT NOT NULL DEFAULT '', resolved_at TEXT NOT NULL DEFAULT '',
			resolution_note TEXT NOT NULL DEFAULT '', fix_run_id TEXT NOT NULL DEFAULT '',
			fixed_commit_sha TEXT NOT NULL DEFAULT '', accepted_by TEXT NOT NULL DEFAULT '', accepted_at TEXT NOT NULL DEFAULT '',
			src_index INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS check_runs(
			id TEXT PRIMARY KEY, pr_id TEXT NOT NULL, name TEXT NOT NULL, head_sha TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'queued', conclusion TEXT NOT NULL DEFAULT '',
			external_id TEXT NOT NULL DEFAULT '', run_version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS notifications(
			id TEXT PRIMARY KEY, kind TEXT NOT NULL, text TEXT NOT NULL, route TEXT NOT NULL DEFAULT '',
			read INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS assistants(
			id TEXT PRIMARY KEY, key TEXT NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL, bot TEXT NOT NULL,
			provider TEXT NOT NULL, model TEXT NOT NULL, supports_vision INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1, prompt TEXT NOT NULL DEFAULT '', tools TEXT NOT NULL DEFAULT '[]',
			max_steps INTEGER NOT NULL DEFAULT 8, version INTEGER NOT NULL DEFAULT 1, updated_at TEXT NOT NULL,
			base_url TEXT NOT NULL DEFAULT '', api_key TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS skills(
			id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL, owner TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			applies_to TEXT NOT NULL, content_md TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS assistant_profiles(
			username TEXT NOT NULL, assistant_id TEXT NOT NULL, provider TEXT NOT NULL, model TEXT NOT NULL,
			base_url TEXT NOT NULL DEFAULT '', api_key TEXT NOT NULL DEFAULT '',
			supports_vision INTEGER NOT NULL DEFAULT 0, prompt TEXT NOT NULL DEFAULT '',
			version INTEGER NOT NULL DEFAULT 1, updated_at TEXT NOT NULL,
			PRIMARY KEY(username, assistant_id))`,
		`CREATE TABLE IF NOT EXISTS ssh_keys(
			id TEXT PRIMARY KEY, title TEXT NOT NULL, public_key TEXT NOT NULL, fingerprint TEXT NOT NULL,
			gitea_key_id INTEGER NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS audit_log(
			id TEXT PRIMARY KEY, actor TEXT NOT NULL, action TEXT NOT NULL, target_type TEXT NOT NULL DEFAULT '',
			target_id TEXT NOT NULL DEFAULT '', meta TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS sessions(
			token TEXT PRIMARY KEY, user_id TEXT NOT NULL, username TEXT NOT NULL, display_name TEXT NOT NULL,
			role TEXT NOT NULL, auth_method TEXT NOT NULL, gitea_url TEXT NOT NULL DEFAULT '',
			csrf_token TEXT NOT NULL, expires_at TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS users(
			id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, email TEXT NOT NULL DEFAULT '',
			display_name TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT 'member',
			auth_source TEXT NOT NULL DEFAULT 'local', password_hash TEXT NOT NULL DEFAULT '',
			gitea_url TEXT NOT NULL DEFAULT '', gitea_linked INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_comments_scope ON comments(scope_type, scope_id, created_at)`,
		// reply_to_id 是评论树的父指针（空串表示顶层评论），索引用于按父评论聚合回复线程
		`CREATE INDEX IF NOT EXISTS idx_comments_reply_to ON comments(reply_to_id)`,
		`CREATE TABLE IF NOT EXISTS sandbox_slot(
			id TEXT PRIMARY KEY, host_id TEXT NOT NULL, worker_id TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL, lease_expires_at TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_sandbox_slot_run ON sandbox_slot(run_id)`,
		`CREATE TABLE IF NOT EXISTS run_steps(
			id TEXT PRIMARY KEY, run_id TEXT NOT NULL, seq INTEGER NOT NULL,
			step_type TEXT NOT NULL DEFAULT 'step', label TEXT NOT NULL,
			state TEXT NOT NULL DEFAULT 'done', detail TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_run_steps_run ON run_steps(run_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_status ON agent_runs(status, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_req ON tasks(requirement_id, sort_order)`,
		`CREATE INDEX IF NOT EXISTS idx_pr_repo ON pull_requests(repository_id, number)`,
		`CREATE INDEX IF NOT EXISTS idx_findings_pr ON findings(pr_id, review_result_id)`,
	}
	for _, q := range stmts {
		if _, err := s.DB.Exec(q); err != nil {
			return fmt.Errorf("schema: %w", err)
		}
	}
	// 旧库补列：content 保存上传/粘贴附件的原始字节，供预览接口读取
	if err := s.ensureColumn("attachments", "content", "content BLOB"); err != nil {
		return err
	}
	// 旧库补列：仓库上下文快照（tags / readme 摘要 / 关键文件），供拆解专家检索
	if err := s.ensureColumn("repositories", "tags", "tags TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "readme_summary", "readme_summary TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "top_files", "top_files TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn("requirement_repos", "branches", "branches TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// 真实 Gitea 集成：仓库标识/克隆地址与用户访问令牌
	if err := s.ensureColumn("repositories", "clone_url", "clone_url TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "gitea_url", "gitea_url TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "updated_at", "updated_at TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("users", "gitea_token", "gitea_token TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("assistants", "base_url", "base_url TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("assistants", "api_key", "api_key TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("skills", "owner", "owner TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "issue_count", "issue_count INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("repositories", "pr_count", "pr_count INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("tasks", "source_seq", "source_seq INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	for _, c := range []struct{ col, ddl string }{
		{"branch", "branch TEXT NOT NULL DEFAULT ''"},
		{"commit_sha", "commit_sha TEXT NOT NULL DEFAULT ''"},
		{"files_json", "files_json TEXT NOT NULL DEFAULT '[]'"},
		{"error", "error TEXT NOT NULL DEFAULT ''"},
		{"indexed_at", "indexed_at TEXT NOT NULL DEFAULT ''"},
		{"updated_at", "updated_at TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumn("repo_snapshots", c.col, c.ddl); err != nil {
			return err
		}
	}
	if err := s.migrateRepoSnapshotsKey(); err != nil {
		return err
	}
	if err := s.migrateActiveRunIndexes(); err != nil {
		return err
	}
	return nil
}

// migrateRepoSnapshotsKey upgrades the legacy repo_id-only snapshot table to
// (repo_id, branch) so requirements bound to different branches never
// overwrite each other's index.
func (s *Store) migrateRepoSnapshotsKey() error {
	rows, err := s.DB.Query(`PRAGMA table_info(repo_snapshots)`)
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	type col struct {
		name string
		pk   int
	}
	var cols []col
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil {
			cols = append(cols, col{name: name, pk: pk})
		}
	}
	rows.Close()
	if len(cols) == 0 {
		return nil
	}
	pkCols := map[string]int{}
	for _, c := range cols {
		if c.pk > 0 {
			pkCols[c.name] = c.pk
		}
	}
	if len(pkCols) == 2 {
		if _, ok := pkCols["repo_id"]; ok {
			if _, ok := pkCols["branch"]; ok {
				return nil
			}
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE repo_snapshots RENAME TO repo_snapshots_legacy`); err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	if _, err := tx.Exec(`CREATE TABLE repo_snapshots(
		repo_id TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'missing',
		commit_sha TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]',
		error TEXT NOT NULL DEFAULT '', indexed_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(repo_id, branch))`); err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO repo_snapshots(repo_id,branch,status,commit_sha,files_json,error,indexed_at,updated_at)
		SELECT repo_id, CASE WHEN branch<>'' THEN branch ELSE '' END, status, commit_sha, files_json, error, indexed_at, updated_at FROM repo_snapshots_legacy`); err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE repo_snapshots_legacy`); err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("schema migrate repo_snapshots: %w", err)
	}
	return nil
}

// migrateActiveRunIndexes makes the active-run uniqueness constraints real DB
// guarantees. Legacy dev databases may contain duplicate active rows; only the
// oldest active row per key is kept and later duplicates are marked failed so
// index creation never bricks startup.
func (s *Store) migrateActiveRunIndexes() error {
	cleanup := []string{
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active decompose run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='decompose' AND requirement_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='decompose' GROUP BY requirement_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active repo_index run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='repo_index' AND repository_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='repo_index' GROUP BY repository_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active implement run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind='implement' AND mode='normal' AND task_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind='implement' AND mode='normal' GROUP BY task_id, repository_id)`,
		`UPDATE agent_runs SET status='failed', error='legacy duplicate active pr run', ended_at=created_at
		 WHERE status IN ('queued','running') AND kind IN ('review','diagnose') AND pull_request_id<>''
		 AND rowid NOT IN (SELECT MIN(rowid) FROM agent_runs WHERE status IN ('queued','running') AND kind IN ('review','diagnose') GROUP BY pull_request_id)`,
	}
	for _, q := range cleanup {
		if _, err := s.DB.Exec(q); err != nil {
			return fmt.Errorf("schema cleanup active runs: %w", err)
		}
	}
	// Backfill source_seq for legacy tasks created by one decompose run so the
	// (source_run_id, source_seq) unique invariant holds before index creation.
	rows, err := s.DB.Query(`SELECT id, source_run_id FROM tasks WHERE source_run_id<>'' ORDER BY rowid`)
	if err != nil {
		return fmt.Errorf("schema backfill source_seq: %w", err)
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
		if _, err := s.DB.Exec(`UPDATE tasks SET source_seq=? WHERE id=?`, seq, x.id); err != nil {
			return fmt.Errorf("schema backfill source_seq: %w", err)
		}
	}
	indexes := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_decompose ON agent_runs(requirement_id) WHERE kind='decompose' AND status IN ('queued','running')`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_repo_index ON agent_runs(repository_id) WHERE kind='repo_index' AND status IN ('queued','running') AND repository_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_implement ON agent_runs(task_id, repository_id) WHERE kind='implement' AND mode='normal' AND status IN ('queued','running') AND task_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_active_pr ON agent_runs(pull_request_id) WHERE kind IN ('review','diagnose') AND status IN ('queued','running') AND pull_request_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_source_run_seq ON tasks(source_run_id, source_seq) WHERE source_run_id<>''`,
	}
	for _, q := range indexes {
		if _, err := s.DB.Exec(q); err != nil {
			return fmt.Errorf("schema active indexes: %w", err)
		}
	}
	return nil
}

func (s *Store) ensureColumn(table, column, ddl string) error {
	rows, err := s.DB.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && name == column {
			found = true
		}
	}
	rows.Close()
	if found {
		return nil
	}
	if _, err := s.DB.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + ddl); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	return nil
}

// cleanupLegacyDemoData 移除旧版本写入的演示种子（仅精确匹配演示记录，不触碰真实数据）。
func (s *Store) cleanupLegacyDemoData() error {
	stmts := []string{
		`DELETE FROM requirement_repos WHERE requirement_id='req-1' AND EXISTS(SELECT 1 FROM requirements WHERE id='req-1' AND title='订单退款流程支持部分退款')`,
		`DELETE FROM attachments WHERE requirement_id='req-1' AND EXISTS(SELECT 1 FROM requirements WHERE id='req-1' AND title='订单退款流程支持部分退款')`,
		`DELETE FROM comments WHERE scope_type='requirement' AND scope_id='req-1' AND EXISTS(SELECT 1 FROM requirements WHERE id='req-1' AND title='订单退款流程支持部分退款')`,
		`DELETE FROM requirements WHERE id='req-1' AND title='订单退款流程支持部分退款'`,
		`DELETE FROM requirement_repos WHERE repository_id IN ('repo-api','repo-web','repo-infra')`,
		`DELETE FROM repositories WHERE id IN ('repo-api','repo-web','repo-infra') AND full_name LIKE 'acme/%'`,
		`DELETE FROM ssh_keys WHERE id='key-1' AND fingerprint='SHA256:7f3aQ9m2x4Lp8sV1n6Yb3c0dR5tU'`,
		`DELETE FROM notifications WHERE id='n-1' AND text LIKE '演示环境已就绪%'`,
		`DELETE FROM skills WHERE id IN ('sk-1','sk-2','sk-3','sk-4') AND name IN ('退款领域术语','Go 实现规范','审查清单','CI 排障')`,
		// 清理指向已删除实体的孤儿投影（旧开发库残留）
		`DELETE FROM requirement_repos WHERE requirement_id NOT IN (SELECT id FROM requirements) OR repository_id NOT IN (SELECT id FROM repositories)`,
		`DELETE FROM task_bindings WHERE task_id NOT IN (SELECT id FROM tasks) OR repository_id NOT IN (SELECT id FROM repositories)`,
		`DELETE FROM agent_runs WHERE requirement_id<>'' AND requirement_id NOT IN (SELECT id FROM requirements)`,
		`DELETE FROM agent_runs WHERE task_id<>'' AND task_id NOT IN (SELECT id FROM tasks)`,
		`DELETE FROM comments WHERE scope_type='requirement' AND scope_id NOT IN (SELECT id FROM requirements)`,
		`DELETE FROM comments WHERE scope_type='task' AND scope_id NOT IN (SELECT id FROM tasks)`,
		`DELETE FROM tasks WHERE requirement_id NOT IN (SELECT id FROM requirements)`,
		`DELETE FROM pull_requests WHERE repository_id NOT IN (SELECT id FROM repositories)`,
		`DELETE FROM review_results WHERE pr_id NOT IN (SELECT id FROM pull_requests)`,
		`DELETE FROM findings WHERE pr_id NOT IN (SELECT id FROM pull_requests)`,
		`DELETE FROM check_runs WHERE pr_id NOT IN (SELECT id FROM pull_requests)`,
		`DELETE FROM comments WHERE scope_type='pull_request' AND scope_id NOT IN (SELECT id FROM pull_requests)`,
		`DELETE FROM notifications WHERE route LIKE '/requirements/%' AND substr(route, 15) NOT IN (SELECT id FROM requirements)`,
	}
	for _, q := range stmts {
		if _, err := s.DB.Exec(q); err != nil {
			return fmt.Errorf("cleanup legacy demo data: %w", err)
		}
	}
	return nil
}

func jsonStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *Store) seed() error {
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	now := time.Now().UTC()
	t := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) error {
		_, err := tx.Exec(q, args...)
		return err
	}
	metas := map[string]string{
		"seq": "0", "next_req_number": "1", "next_issue_number": "1", "next_pr_number": "1",
		"next_review_number": "1", "next_notification_number": "1", "next_ssh_number": "1",
	}
	for k, v := range metas {
		if err := exec(`INSERT INTO meta(key,value) VALUES(?,?)`, k, v); err != nil {
			return err
		}
	}
	// assistants
	type asstSeed struct {
		id, key, kind, name, bot, provider, model, prompt string
		vision                                            bool
		tools                                             []string
		maxSteps                                          int
	}
	assts := []asstSeed{
		{"asst-req", "req", "requirement", "需求助手", "bot-requirement", "DeepSeek", "deepseek-chat", "你是需求分析助手:阅读需求、附件与仓库元数据,输出结构化草稿任务与仓库建议,不直接创建 Issue。", true, []string{"list_repos", "get_repo_meta", "propose_tasks"}, 8},
		{"asst-dev", "dev", "dev", "开发助手", "bot-dev", "DeepSeek", "deepseek-chat", "你是开发助手:在无凭证沙箱中修改代码、运行测试并提交变更;受保护路径必须人类确认;禁止合并 PR。", false, []string{"sandbox_exec", "read_file", "write_file", "apply_patch", "search_code", "submit_changes"}, 30},
		{"asst-review", "review", "review", "评审助手", "bot-review", "DeepSeek", "deepseek-reasoner", "你是代码评审助手:仅基于 diff 输出结构化 findings(blocker/major/minor/nit),不能 merge、不能 resolve。", false, []string{"get_pull", "get_diff", "read_file", "write_findings"}, 10},
		{"asst-ops", "ops", "ops", "运维助手", "bot-ops", "DeepSeek", "deepseek-chat", "你是 CI 运维助手:读取失败检查与日志、定位根因并给出建议;你没有 rerun 工具,重跑必须由人类触发。", false, []string{"get_ci_run", "get_ci_logs", "get_diff", "write_diagnose"}, 6},
	}
	for _, a := range assts {
		if err := exec(`INSERT INTO assistants(id,key,kind,name,bot,provider,model,supports_vision,enabled,prompt,tools,max_steps,version,updated_at) VALUES(?,?,?,?,?,?,?,?,1,?,?,?,1,?)`,
			a.id, a.key, a.kind, a.name, a.bot, a.provider, a.model, boolInt(a.vision), a.prompt, jsonStr(a.tools), a.maxSteps, t(-10*24*time.Hour)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

var ErrNotFound = errors.New("not found")
