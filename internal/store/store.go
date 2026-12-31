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
	if err := st.backfillSeedData(); err != nil {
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
			sort_order INTEGER NOT NULL DEFAULT 0, source_run_id TEXT NOT NULL DEFAULT '',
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
			tags TEXT NOT NULL DEFAULT '[]', readme_summary TEXT NOT NULL DEFAULT '', top_files TEXT NOT NULL DEFAULT '[]')`,
		`CREATE TABLE IF NOT EXISTS requirement_repos(
			requirement_id TEXT NOT NULL, repository_id TEXT NOT NULL, branches TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL, PRIMARY KEY(requirement_id, repository_id))`,
		`CREATE TABLE IF NOT EXISTS repo_snapshots(
			repo_id TEXT PRIMARY KEY, status TEXT NOT NULL DEFAULT 'missing', branch TEXT NOT NULL DEFAULT '',
			commit_sha TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]',
			error TEXT NOT NULL DEFAULT '', indexed_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '')`,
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
			max_steps INTEGER NOT NULL DEFAULT 8, version INTEGER NOT NULL DEFAULT 1, updated_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS skills(
			id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			applies_to TEXT NOT NULL, content_md TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '')`,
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

type repoSeed struct {
	id, name, full, lang, desc, branch string
	checks, protected, branches        []string
	tags                               []string
	readme                             string
	topFiles                           []string
}

// seedRepos 同时提供演示种子与旧库的仓库上下文回填数据。
var seedRepos = []repoSeed{
	{
		"repo-api", "shop-api", "acme/shop-api", "Go", "Go 后端:订单、库存、退款 API", "main",
		[]string{"lint", "unit-test"}, []string{".gitea/workflows/**", "go.mod", "Makefile"}, []string{"main"},
		[]string{"go", "后端", "api", "订单", "库存", "退款", "支付", "并发"},
		"Go HTTP 服务,提供订单、库存、退款与支付相关 API;金额以分(int64)存储,数据库事务与行锁保证并发一致性。internal/service 按领域拆分 order/refund/inventory,入口 cmd/server,接口文档 docs/api.md。",
		[]string{"cmd/server/main.go", "internal/service/order.go", "internal/service/refund.go", "internal/service/inventory.go", "internal/store/store.go", "docs/api.md", "Makefile", "go.mod"},
	},
	{
		"repo-web", "shop-web", "acme/shop-web", "TypeScript", "React 前端商城与用户中心", "main",
		[]string{"typecheck"}, []string{".gitea/workflows/**", "package.json", "package-lock.json"}, []string{"main", "fix/refund-ui-typo"},
		[]string{"typescript", "react", "前端", "ui", "商城", "用户中心", "退款", "页面"},
		"React + TypeScript 商城前端与用户中心,包含订单列表、退款申请页、支付页与通用表单组件;Vite 构建,请求封装在 src/api.ts,页面在 src/pages。",
		[]string{"src/main.tsx", "src/api.ts", "src/pages/Orders.tsx", "src/pages/Refund.tsx", "src/pages/UserCenter.tsx", "src/components/RefundForm.tsx", "package.json", "vite.config.ts"},
	},
	{
		"repo-infra", "shop-infra", "acme/shop-infra", "YAML", "部署、CI workflow 与基础设施配置", "main",
		[]string{}, []string{".gitea/workflows/**"}, []string{"main"},
		[]string{"yaml", "infra", "ci", "部署", "流水线", "docker", "测试", "workflow"},
		"部署与 CI 基础设施:Gitea Actions workflow、Docker Compose 与测试流水线,负责 lint、unit-test、typecheck 与发布流程。",
		[]string{".gitea/workflows/ci.yml", ".gitea/workflows/release.yml", "docker-compose.yml", "deploy/", "Makefile"},
	},
}

// backfillSeedData 让已初始化的旧开发库也具备仓库上下文与需求绑定演示数据。
func (s *Store) backfillSeedData() error {
	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range seedRepos {
		if _, err := s.DB.Exec(`UPDATE repositories SET tags=?, readme_summary=?, top_files=? WHERE id=? AND readme_summary=''`,
			jsonStr(r.tags), r.readme, jsonStr(r.topFiles), r.id); err != nil {
			return err
		}
	}
	if _, err := s.DB.Exec(`INSERT OR IGNORE INTO requirement_repos(requirement_id,repository_id,branches,created_at)
		SELECT 'req-1', id, '["main"]', ? FROM repositories
		WHERE id IN ('repo-api','repo-web') AND EXISTS(SELECT 1 FROM requirements WHERE id='req-1')`, now); err != nil {
		return err
	}
	_, err := s.DB.Exec(`UPDATE requirement_repos SET branches='["' || COALESCE((SELECT default_branch FROM repositories WHERE repositories.id=requirement_repos.repository_id),'main') || '"]'
		WHERE branches='[]' OR branches=''`)
	return err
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
		"seq": "0", "next_req_number": "2", "next_issue_number": "13", "next_pr_number": "24",
		"next_review_number": "1", "next_notification_number": "2", "next_ssh_number": "2",
	}
	for k, v := range metas {
		if err := exec(`INSERT INTO meta(key,value) VALUES(?,?)`, k, v); err != nil {
			return err
		}
	}
	// seeded requirement
	if err := exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"req-1", "订单退款流程支持部分退款",
		"目前退款仅支持整单退款,用户无法对已支付订单发起部分金额退款。\n\n期望能力:\n1. 用户可对已支付订单发起部分金额退款,并支持多次部分退款,累计不超过实付金额;\n2. 退款申请页展示退款明细与状态;\n3. 后端接口保证并发场景下不会超退。",
		"u-1", "kexer", "open", t(-2*time.Hour), t(-2*time.Hour)); err != nil {
		return err
	}
	atts := []struct {
		id, kind, name, mime, status, parsed string
		size                                 int64
	}{
		{"att-1", "docx", "退款需求说明.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "ready", t(-2 * time.Hour), 131072},
		{"att-2", "png", "退款流程图.png", "image/png", "skipped", "", 245760},
	}
	for _, a := range atts {
		if err := exec(`INSERT INTO attachments(id,requirement_id,kind,filename,size_bytes,mime_type,parse_status,parsed_at,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			a.id, "req-1", a.kind, a.name, a.size, a.mime, a.status, a.parsed, t(-2*time.Hour)); err != nil {
			return err
		}
	}
	// repos
	for _, r := range seedRepos {
		if err := exec(`INSERT INTO repositories(id,name,full_name,lang,description,default_branch,required_checks,protected_paths,allow_partial_review,protected_ack_min_role,branches,ssh_url,created_at,tags,readme_summary,top_files) VALUES(?,?,?,?,?,?,?,?,0,'admin',?,?,?,?,?,?)`,
			r.id, r.name, r.full, r.lang, r.desc, r.branch, jsonStr(r.checks), jsonStr(r.protected), jsonStr(r.branches),
			"ssh://git@git.internal:2222/"+r.full+".git", t(-10*24*time.Hour), jsonStr(r.tags), r.readme, jsonStr(r.topFiles)); err != nil {
			return err
		}
	}
	if err := exec(`INSERT INTO requirement_repos(requirement_id,repository_id,branches,created_at) VALUES('req-1','repo-api','["main"]',?),('req-1','repo-web','["main"]',?)`,
		t(-2*time.Hour), t(-2*time.Hour)); err != nil {
		return err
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
	skills := []struct{ id, asst, name, desc, applies, content string }{
		{"sk-1", "asst-req", "退款领域术语", "退款/金额/并发约束", "decompose", "# 退款领域术语\n\n- 金额以分(int64)存储与计算,避免浮点误差\n- 支持多次部分退款,累计不超过实付金额\n- 并发退款必须事务 + 行锁防超退"},
		{"sk-2", "asst-dev", "Go 实现规范", "错误处理、事务、测试", "implement", "# Go 实现规范\n\n- 对外返回 error,禁止 panic\n- 涉及金额与余额变更必须在同一事务内加行锁\n- 每个行为补充单元测试"},
		{"sk-3", "asst-review", "审查清单", "金额/并发/安全", "review", "# 审查清单\n\n- 金额精度与校验\n- 并发事务与幂等\n- 受保护路径与 secrets 暴露"},
		{"sk-4", "asst-ops", "CI 排障", "缓存代理与依赖问题", "diagnose", "# CI 排障\n\n- 先看失败 job 日志尾部错误\n- 区分代码失败与基础设施失败\n- 重跑必须由人类触发"},
	}
	for _, sk := range skills {
		if err := exec(`INSERT INTO skills(id,assistant_id,name,description,applies_to,content_md,version,created_at,updated_at) VALUES(?,?,?,?,?,?,1,?,?)`,
			sk.id, sk.asst, sk.name, sk.desc, sk.applies, sk.content, t(-10*24*time.Hour), t(-10*24*time.Hour)); err != nil {
			return err
		}
	}
	// ssh key
	if err := exec(`INSERT INTO ssh_keys(id,title,public_key,fingerprint,gitea_key_id,created_at) VALUES(?,?,?,?,?,?)`,
		"key-1", "kexer@macbook", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx9eQ2vR7mT1sLp4nYb3c0dR5tU kexer@macbook",
		"SHA256:7f3aQ9m2x4Lp8sV1n6Yb3c0dR5tU", 12, t(-24*time.Hour)); err != nil {
		return err
	}
	// welcome notification
	if err := exec(`INSERT INTO notifications(id,kind,text,route,read,created_at) VALUES(?,?,?,?,0,?)`,
		"n-1", "system", "演示环境已就绪:在需求评论区 @需求助手 拆解需求,或手动新增任务", "/requirements/req-1", t(-10*time.Minute)); err != nil {
		return err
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
