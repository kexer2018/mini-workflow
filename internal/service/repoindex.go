package service

import (
	"encoding/json"
	"time"

	"mini-workflow/internal/model"
)

// repoSnapshotTTL bounds how long an indexed repo snapshot is reused before a
// background refresh is scheduled.
const repoSnapshotTTL = 10 * time.Minute

// RepoSnapshotFile is one indexed chunk of a repository snapshot. A real
// implementation fills it from a shallow clone/Gitea tree; this demo uses
// seeded source descriptors so retrieval/queue behaviour can be exercised
// without network access.
type RepoSnapshotFile struct {
	Path    string   `json:"path"`
	Kind    string   `json:"kind"` // readme | doc | manifest | source | test | ci
	Summary string   `json:"summary"`
	Symbols []string `json:"symbols,omitempty"`
}

func buildRepoSnapshotFiles(repo model.Repository) []RepoSnapshotFile {
	files := []RepoSnapshotFile{}
	if repo.ReadmeSummary != "" {
		files = append(files, RepoSnapshotFile{Path: "README.md", Kind: "readme", Summary: repo.ReadmeSummary})
	}
	files = append(files, mockRepoSourceFiles(repo)...)
	if len(files) == 1 {
		for _, p := range repo.TopFiles {
			files = append(files, RepoSnapshotFile{Path: p, Kind: "source", Summary: repo.Description + " / " + p})
		}
	}
	return files
}

func mockRepoSourceFiles(repo model.Repository) []RepoSnapshotFile {
	switch repo.ID {
	case "repo-api":
		return []RepoSnapshotFile{
			{Path: "go.mod", Kind: "manifest", Summary: "Go 1.25 模块,依赖 net/http 与 SQLite;无 ORM。"},
			{Path: "cmd/server/main.go", Kind: "source", Summary: "HTTP 服务入口:加载配置、注册路由、启动调度器。", Symbols: []string{"main"}},
			{Path: "internal/order/service.go", Kind: "source", Summary: "订单领域服务:创建/查询订单,金额字段 PaidCents/RefundedCents 以分存储,仓储方法 FindOrder/SaveOrder。", Symbols: []string{"Order", "OrderService", "FindOrder", "SaveOrder"}},
			{Path: "internal/refund/service.go", Kind: "source", Summary: "退款领域服务:整单退款与部分退款,金额校验、事务与行锁防超退;包含 PartialRefund 入口。", Symbols: []string{"PartialRefund", "ErrInvalidRefundAmount", "RefundService"}},
			{Path: "internal/refund/service_test.go", Kind: "test", Summary: "退款服务单测:覆盖整单退款、部分退款与并发超退场景。", Symbols: []string{"TestPartialRefund1"}},
			{Path: "internal/inventory/service.go", Kind: "source", Summary: "库存领域服务:库存扣减、盘点与库存记录查询,事务内更新。", Symbols: []string{"InventoryService", "Deduct", "ListStock"}},
			{Path: "internal/store/store.go", Kind: "source", Summary: "SQLite 存储层:仓储接口实现、事务辅助与订单/退款持久化。"},
			{Path: "docs/api.md", Kind: "doc", Summary: "接口文档:订单、库存、退款 REST 端点与错误码约定。"},
		}
	case "repo-web":
		return []RepoSnapshotFile{
			{Path: "package.json", Kind: "manifest", Summary: "React 19 + TypeScript + Vite 6,react-query 管理数据请求,无 UI 组件库。"},
			{Path: "src/main.tsx", Kind: "source", Summary: "前端入口:挂载 React、路由与 QueryClient。", Symbols: []string{"main"}},
			{Path: "src/api/client.ts", Kind: "source", Summary: "统一 fetch 封装 request,携带 CSRF 与错误解析。", Symbols: []string{"request"}},
			{Path: "src/pages/Orders.tsx", Kind: "source", Summary: "订单列表与详情页,展示可退款余额与退款入口。", Symbols: []string{"OrdersPage"}},
			{Path: "src/pages/RefundPage.tsx", Kind: "source", Summary: "退款申请页:输入退款金额、提交部分退款、展示退款明细与状态。", Symbols: []string{"RefundPage"}},
			{Path: "src/pages/FeaturePage.tsx", Kind: "source", Summary: "通用功能页模板:表单状态、提交与 toast 反馈。", Symbols: []string{"FeaturePage"}},
			{Path: "src/api/refund.ts", Kind: "source", Summary: "退款 API 封装:partialRefund(orderId, amount) 调用 POST /api/refunds/partial。", Symbols: []string{"partialRefund", "partialRefundApi"}},
			{Path: "src/api/feature.ts", Kind: "source", Summary: "功能 API 封装模板:applyFeature 等请求方法。", Symbols: []string{"applyFeature"}},
		}
	case "repo-infra":
		return []RepoSnapshotFile{
			{Path: ".gitea/workflows/ci.yml", Kind: "ci", Summary: "CI 流水线:lint、unit-test job;当前缺少 race 与 refund 专用 job。"},
			{Path: ".gitea/workflows/release.yml", Kind: "ci", Summary: "发布流水线:构建镜像并推送,需人工审批。"},
			{Path: "docker-compose.yml", Kind: "manifest", Summary: "本地/测试编排:web、api、gitea 与缓存代理。"},
			{Path: "Makefile", Kind: "manifest", Summary: "常用命令:test、lint、build。"},
		}
	}
	out := make([]RepoSnapshotFile, 0, len(repo.TopFiles))
	for _, p := range repo.TopFiles {
		out = append(out, RepoSnapshotFile{Path: p, Kind: "source", Summary: repo.Description + " / " + p})
	}
	return out
}

func (s *Service) snapshotStatus(repoID string) (status, indexedAt string) {
	_ = s.DB.QueryRow(`SELECT status, indexed_at FROM repo_snapshots WHERE repo_id=?`, repoID).Scan(&status, &indexedAt)
	return
}

func (s *Service) setRepoSnapshotStatus(repoID, status, errMsg string) {
	now := nowRFC()
	_, _ = s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,status,error,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(repo_id) DO UPDATE SET status=excluded.status, error=excluded.error, updated_at=excluded.updated_at`,
		repoID, status, errMsg, now)
}

func (s *Service) markRepoIndexFailed(run model.Run, msg string) {
	if run.Kind == model.RunKindRepoIndex && run.RepositoryID != "" {
		s.setRepoSnapshotStatus(run.RepositoryID, "failed", msg)
	}
}

// ensureRepoIndex schedules a repo_index run when the snapshot is missing,
// stale, or previously failed. Ready+fresh snapshots are reused across runs.
func (s *Service) ensureRepoIndex(repoID string) {
	if repoID == "" {
		return
	}
	if s.activeRunExists(model.RunKindRepoIndex, "", "", "", repoID, "") {
		return
	}
	status, indexedAt := s.snapshotStatus(repoID)
	if status == "ready" {
		if t, err := time.Parse(time.RFC3339, indexedAt); err == nil && time.Since(t) < repoSnapshotTTL {
			return
		}
	}
	repo, err := s.getRepo(repoID)
	if err != nil {
		return
	}
	s.setRepoSnapshotStatus(repoID, "queued", "")
	_, _, _ = s.enqueueRun(enqueueOpts{
		Kind: model.RunKindRepoIndex, RepositoryID: repoID, Summary: "仓库索引: " + repo.Name,
	})
}

func (s *Service) ensureRequirementRepoIndex(reqID string) {
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		s.ensureRepoIndex(r.ID)
	}
}

// decomposeWaitingForIndex reports whether any bound repo still lacks a usable
// snapshot (missing/queued/indexing). Failed repos do not block: decompose
// proceeds with metadata-only matching and records the fallback.
func (s *Service) decomposeWaitingForIndex(reqID string) bool {
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		status, _ := s.snapshotStatus(r.ID)
		if status != "ready" && status != "failed" {
			return true
		}
	}
	return false
}

func (s *Service) repoSnapshotFiles(repoID string) ([]RepoSnapshotFile, bool) {
	var status, filesJSON string
	if err := s.DB.QueryRow(`SELECT status, files_json FROM repo_snapshots WHERE repo_id=?`, repoID).Scan(&status, &filesJSON); err != nil {
		return nil, false
	}
	if status != "ready" {
		return nil, false
	}
	var files []RepoSnapshotFile
	if err := json.Unmarshal([]byte(filesJSON), &files); err != nil || len(files) == 0 {
		return nil, false
	}
	return files, true
}

func (s *Service) completeRepoIndex(run model.Run) error {
	repo, err := s.getRepo(run.RepositoryID)
	if err != nil {
		return err
	}
	files := buildRepoSnapshotFiles(repo)
	raw, err := json.Marshal(files)
	if err != nil {
		return err
	}
	now := nowRFC()
	if _, err := s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,status,branch,commit_sha,files_json,error,indexed_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(repo_id) DO UPDATE SET status='ready', branch=excluded.branch, commit_sha=excluded.commit_sha,
			files_json=excluded.files_json, error='', indexed_at=excluded.indexed_at, updated_at=excluded.updated_at`,
		repo.ID, "ready", repo.DefaultBranch, randHex(12), string(raw), "", now, now); err != nil {
		return err
	}
	s.audit("repo.index", "repository", repo.ID, map[string]any{"files": len(files)})
	s.runEmitSucceeded(run, map[string]any{"repository_id": repo.ID})
	return nil
}
