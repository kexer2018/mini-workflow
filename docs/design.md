# 工作台设计文档（v1.4）

基于 `docs/rdp.md` 讨论定稿，并与 `docs/tech-implementation.md`（v1.4）、`docs/frontend-implementation.md`（前端实现方案 v1.0）保持一致；v1.4 已并入 `docs/backend-data-plan.md`（页面取数/增补方案 v1.0）的定稿决策：异步创建 Issue、canonical 任务状态与需求阶段、accept-fix 评审建议修复、finding 完整状态/审计、资源感知调度与四类等待原因、worker/宿主可观测快照、PR 投影展示字段与 protected_hits 缓存。范围：单租户、单 SCM 实例（Gitea）、单 Docker 宿主沙箱、四个内置 AI 助手、几十并发。

## 1. 定位与边界

核心价值：**AI 参与研发流程的受控状态机**。

- 工作台是唯一入口；Gitea 仅 docker 内网可达，用户网络只暴露工作台（Nginx 放行 OAuth 登录窄路径）与 SSH git（2222）；webhook 走内网。
- 本地库为真源（需求/任务/评论/run/助手配置/PR 投影）；Gitea 侧为投影（issue/PR/检查状态），webhook 过滤自触发后回写有限字段。
- 事实与渲染分离：PR 状态、评审结论、CI 状态是**投影表中的结构化事实**（`pull_request`/`review_result`/`check_run`），评论 `payload jsonb` 只负责渲染。
- AI 永不合并：Gitea 分支保护排除全部 bot 账号 + 工作台服务端门禁，双保险。
- 受保护路径（CI workflow、依赖清单、构建脚本）AI 不得静默修改：工具层拒写 + 产物扫描 + 合并门禁由授权人类确认并审计。
- 评审建议修复（accept-fix）：人类选中当前有效评审中带 suggestion 的 open finding 后，由开发助手在**当前 PR 分支** fast-forward 追加提交（不新建 PR）；旧评审因 head 变化自然 stale，需人工重新评审，不伪造新 verdict；失败/取消时 findings 回到 open。
- 可观测与资源感知调度：运行队列区分四类等待原因（`user_quota`/`sandbox_slot`/`provider_semaphore`/`worker_busy`），按 requester 轮转公平且不因沙箱满饿死评审/拆解/诊断；宿主占用由 worker 心跳与磁盘快照上报 DB，`/runs` 只读聚合，HTTP 请求内不调用 Docker API。
- 工作流优先保证可恢复与不浪费执行：崩溃 requeue；publish 失败可单独重试（不重跑 LLM）；同 task+仓库同时只允许一个活跃开发 run。
- 第一版不做多租户，但所有表带 `tenant_id`、SCM 实例独立表，服务层注入，禁止全局单例。
- v1 部署形态：**单 Docker host**（`sandbox_slot.host_id` 已预留）；worker 持有 docker socket 属已知残余风险（见 §14）。

## 2. 分层架构

```
web (React + Vite)
  ├─ 领域服务：Requirement / Task / Comment / Run / Assistant
  ├─ SCM Adapter        Gitea | GitHub | GitLab（可替换，Capabilities 能力降级）
  ├─ Projection         Webhook/Outbox -> pull_request / review_result / check_run / notification
  ├─ Agent Runtime      provider + skill + tool loop + 工具契约（宿主执行）
  ├─ Sandbox Pool       Docker（单宿主，可替换 gVisor/K8s）
  ├─ Workflow           DB 状态机 + outbox + worker（goroutine-per-run）+ 重试分层
  └─ CI Adapter         Gitea Actions（统一 CheckRun 抽象）
```

硬边界：
- LLM 调用、tool loop、git push 都在宿主；容器内只执行命令/改文件。
- 容器内无 LLM key、无 Gitea 凭证；egress 默认拒绝，仅放行宿主缓存代理。
- 模块依赖方向：`domain`(纯函数) ← 用例层 ← adapters，由 `test/arch` 强制；外部写操作只发生在 worker publish / outbox（交互式建 PR 用补偿幂等例外）。

## 3. 领域模型（表）

```
tenant(id, name, created_at)

user(id, tenant_id, gitea_user_id, username, display_name, type[human|bot],
     status, role[member|admin], created_at)
user_ssh_key(id, user_id, title, public_key, fingerprint, gitea_key_id, created_at)

scm_instance(id, tenant_id, provider, base_url, ssh_base, credentials_ref, webhook_secret)
repository(id, tenant_id, scm_instance_id, external_id, full_name, default_branch,
           sandbox_image, required_checks jsonb, protected_paths jsonb,
           allow_partial_review bool, protected_ack_min_role,
           description, tags jsonb, language, readme_summary, meta_synced_at,
           created_at)
repo_member(repository_id, user_id, permission[read|write|admin])

assistant(id, tenant_id, name, kind[requirement|dev|review|ops],
          gitea_username, provider_ref, model, system_prompt,
          allowed_tools jsonb, max_steps, supports_vision, enabled)
skill(id, tenant_id, name, description, applies_to jsonb)
skill_version(id, skill_id, version, content_md, content_hash, created_at)
assistant_skill(assistant_id, skill_id, skill_version_id)

requirement(id, tenant_id, title, body_md, author_id, status[draft|open|closed], created_at, updated_at)
attachment(id, requirement_id, kind[file|image], filename, storage_key, size,
           extracted_text_key, parse_status[pending|parsing|ready|failed|skipped],
           parse_error, parsed_at, mime_type, sha256)

task(id, requirement_id, title, summary, body_md, status[draft|open|in_progress|in_review|done|closed],
     source[ai|manual], edited_by nullable, edited_at nullable,
     suggested_repo_id, suggested_score, suggested_reason, suggestion_meta jsonb,
     source_run_id, source_seq, created_at)
task_repo_binding(id, task_id, repository_id, issue_external_id, issue_number,
                  issue_state[creating|open|closed|failed], issue_created_at, issue_sync_error,
                  suggestion_score, suggestion_reason, created_at)

comment(id, tenant_id, scope_type[requirement|task|pull_request], scope_id,
        author_id nullable, kind[human|ai|system], body_md, payload jsonb,
        reply_to_id nullable, source[workbench|gitea], external_comment_id,
        run_id, created_at, updated_at)
comment_anchor(id, comment_id, commit_sha, file_path, line_start, line_end, side)
finding(id, comment_id nullable, review_result_id, severity[blocker|major|minor|nit],
        file_path, line_start, line_end, body_md, suggestion jsonb,
        status[open|fixing|accepted|resolved|dismissed],
        fix_run_id, fixed_commit_sha, accepted_by, accepted_at,
        resolved_by, resolved_at, resolution_note, external_comment_id)

-- SCM 投影（事实来源：门禁/列表/task 派生只读这些表）
pull_request(id, tenant_id, repository_id, task_id nullable,
             external_number, external_id, title, body_md, head_ref, base_ref,
             head_sha, base_sha, author_name, author_is_bot bool,
             state[open|closed|merged], mergeable bool, merge_commit_sha,
             merged_by, merged_at, source[agent|manual], protected_hits jsonb,
             base_stale bool, created_at, updated_at)
review_result(id, tenant_id, run_id, pr_id, head_sha,
              verdict[approved|changes_requested|partial|invalid],
              chunked bool, skipped_files jsonb, summary_md text, created_at)
check_run(id, tenant_id, pr_id, head_sha, name, status, conclusion,
          external_id, run_version int, updated_at)

-- 执行与一致
agent_run(id, tenant_id, requirement_id, task_id, repository_id, pull_request_id nullable,
          assistant_id, requester_id, kind[decompose|implement|review|diagnose],
          mode[normal|continue_pr|fix_findings], trigger_comment_id, parent_run_id nullable,
          status[queued|running|succeeded|failed|cancelled],
          phase[prepare|execute|publish|finalize], attempt, retryable bool, failed_phase,
          worker_id, heartbeat_at, step_count int, max_steps_snapshot int,
          base_sha, head_sha, branch, pr_external_id,
          prompt_tokens, completion_tokens, error, created_at, started_at, ended_at)
run_step(id, run_id, seq, type[llm|tool], input jsonb, output jsonb, created_at)
run_artifact(id, run_id, kind[patch|log|test_report|finding_summary], storage_key, meta jsonb)
outbox(id, aggregate_type, aggregate_id, event_type, payload, payload_hash,
       processed_at, created_at)
sandbox_slot(id, host_id, worker_id, run_id, lease_expires_at, created_at)
worker_node(id text PK, host_id text, version, started_at, last_heartbeat_at,
            local_running int, provider_inflight jsonb)
host_status_snapshot(host_id text PK, cpu_cores, mem_gb, cpu_reserve, mem_reserve_gb,
                     cpu_quota, mem_per_sandbox_gb, overcommit, per_user_limit,
                     workspace_disk_used_gb, workspace_disk_total_gb,
                     sandbox_image, sandbox_image_digest, updated_at)
notification(id, tenant_id, user_id, kind, ref_type, ref_id, payload jsonb,
             read_at, created_at)

-- 辅助表
bot_credential(user_id, kind[bot_token], token_ciphertext, scopes jsonb, rotated_at)
webhook_delivery(delivery_id, received_at)
audit_log(id, actor_id, action, target_type, target_id, meta jsonb, created_at)
```

关键约束（详见 `tech-implementation.md` §3）：
- `agent_run_trigger_uniq (trigger_comment_id, kind)`：指令幂等；
- `agent_run_active_impl_uniq (task_id, repository_id) WHERE kind='implement' AND status IN ('queued','running')`：同 task+仓库仅一个活跃开发 run；
- `agent_run_active_pr_impl_uniq (pull_request_id) WHERE kind='implement' AND pull_request_id IS NOT NULL AND status IN ('queued','running')`：同 PR 仅一个活跃开发/修复 run（覆盖手动 PR 与 `fix_findings`，review/diagnose 不受限）；
- `task_source_seq_uniq (source_run_id, source_seq) WHERE source_run_id IS NOT NULL`：拆解 publish 幂等创建草稿任务；
- `comment_reply_idx`、`comment_external_uniq (source, external_comment_id)`、`comment_requirement_timeline_idx`；`notification_user_created_idx`；`attachment_parse_queue_idx`；
- `pull_request_repo_number_uniq`、`review_result_run_uniq`、`check_run_pr_head_name_uniq (pr_id, head_sha, name)`、`comment_run_uniq`、`outbox_dedupe_uniq`。
- 需求页 `requirement_stage`（`draft|dev|pr_submitted|merged`）与 requirement 展示状态由领域函数派生，不入库；`task.status` 保持 canonical（`done` 仅在全部 binding issue_state=closed 后）。`binding.issue_state=creating/failed` 视为任务未 claim/未完成 issue，任务派生按 `draft`/`open` 规则处理（详见 tech §4.7）。

## 4. 核心接口

```go
type SCM interface {
    // 用户与密钥（Gitea: admin API 代用户操作）
    CreateBotUser(ctx, username, email, displayName) (UserRef, error)
    AddSSHKey(ctx, username, pubKey) (KeyRef, error)
    DeleteSSHKey(ctx, username, keyID) error

    // 工单
    CreateIssue(ctx, repo, IssueDraft) (IssueRef, error)
    GetIssue(ctx, repo, number) (Issue, error)
    UpdateIssueState(ctx, ref, state) error
    CreateComment(ctx, ref, bodyMD) (CommentRef, error)

    // 同步（仓库/成员）
    ListRepos(ctx, scope) ([]RepoRef, error)
    ListCollaborators(ctx, repo) ([]Member, error)

    // 代码与 PR
    CreatePR(ctx, repo, PRDraft) (PRRef, error)
    GetPull(ctx, repo, number) (PR, error)
    FindPullByBranch(ctx, repo, head, state) (*PRRef, error)
    ListBranches(ctx, repo) ([]Branch, error)
    ClosePR(ctx, ref) error
    Diff(ctx, ref) ([]FileDiff, error)
    CreateReview(ctx, ref, Review) error // 行内 review comment
    MergePR(ctx, ref, MergeOpts) error   // MergeOpts 可带 expected head_sha

    // CI
    Checks(ctx, ref) ([]CheckRun, error)
    RerunCheck(ctx, ref) error
    Logs(ctx, runRef) (io.ReadCloser, error) // Gitea 返回 zip 归档，适配器解包

    WebhookVerify(headers, body) (Event, error)
    Capabilities() SCMCapabilities // Checks/Rerun/Logs/ReviewInline/ExpectedHeadOnMerge
}

type SandboxPool interface {
    Acquire(ctx context.Context, spec SandboxSpec) (Sandbox, error) // 槽位/公平/租约
    Stats(ctx context.Context) PoolStats
}

type Sandbox interface {
    Exec(ctx context.Context, cmd []string, opts ExecOpts) (ExecResult, error)
    WriteFile(ctx context.Context, path string, content []byte) error
    ReadFile(ctx context.Context, path string) ([]byte, error)
    CollectPatch(ctx context.Context, baseSHA string) (patch []byte, headSHA string, err error)
    Release(ctx context.Context) error
}

type SandboxSpec struct {
    RunID       string
    Image       string        // 默认通用镜像，可被 repository.sandbox_image 覆盖
    MemoryBytes int64         // 默认 2GiB
    CPUQuota    float64       // 默认 1.0
    Timeout     time.Duration // 默认 30m
}

type Provider interface {
    Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) // 支持 tool_use
}

type AgentRuntime interface {
    Run(ctx context.Context, run RunContext) (RunResult, error)
}
```

接口文档化时每个方法附 Gitea 具体端点；`tools` 契约表与投影写入规则见 `tech-implementation.md` §4.3/§4.5。

## 5. 关键流程

### 5.1 需求 → 拆解 → 绑定 → issue
1. 创建需求（标题、正文、图片/文档附件；图片直接 `parse_status=skipped`，文档入 outbox `attachment.parse_requested` 由隔离解析容器异步解析 `pending→parsing→ready/failed`，不阻塞需求创建；解析结果经 SSE `attachment.updated` 回显）。
2. 评论区 @需求助手 或 `/decompose`：解析器生成 `run(kind=decompose)` 插入占位评论（同事务）；占位评论 `payload={version,type:"stream",state,phase,step_index,step_total,latest_step,queue}`，阶段/步骤边界更新，最终替换为结构化 payload。
3. 需求助手通过 BM25 检索候选仓库（top-K，元数据快照）+ 附需求与附件文本/图片，输出结构化草稿任务 + `suggested_repo + score + reason`；默认 `WB_DSH_DECOMPOSE=dsh` 时改在只读沙箱容器内运行 DSH Agent 读取关联仓库完整源码（workspace/config 均只读挂载），必须遵守内置只读 Skill《需求拆解与粒度控制》（先可行性后拆解；一个任务 = 一次可独立评审合并的 PR；默认 1-4 个任务，多任务需 `split_reason`；禁止按技术层拆；evidence/验收标准/规模估算/风险），并输出 `feasibility=ready|needs_clarification|infeasible` 与 `questions[]`。
4. 拆解结果写为结构化评论 `payload={type:"decomposition", tasks:[{task_id,...}]}` **同事务创建草稿任务**（`status=draft, source=ai`，持久化 `summary` 与 `suggested_repo_id/score/reason`，`source_run_id + source_seq` 唯一防重放重复建任务），渲染为可编辑任务卡片 + 仓库建议下拉；采纳/拒绝反馈用于离线评测。**人类可人工编辑任务标题/说明、手动新增任务（`source=manual`）、删除未绑定仓库的草稿任务**（`DELETE /api/tasks/{id}`）；已完成/已关闭任务不可编辑；编辑已绑定 open Issue 的任务投递 outbox `issue.update_requested` 同步 Gitea Issue 标题/描述；新增/编辑/删除写系统评论与审计，`task.updated` SSE 驱动刷新；拆解评论渲染以 task 表 live 字段为准并显示「人工已修改」标记；AI 原始建议字段保留不被人工编辑覆盖。
5. 人确认/修改绑定（单任务可绑多个仓库 → 多条 `task_repo_binding`），走批量确认接口 `POST /api/requirements/{id}/bindings`（按 task+repo 幂等），本地事务写 `task_repo_binding(issue_state=creating)` + outbox `issue.create_requested` + 系统评论，异步由 outbox dispatcher 调 `CreateIssue`（带 marker，重试前按 marker 找回防重复），成功后回填 `issue_state=open, issue_number, issue_external_id`，失败 `issue_state=failed + issue_sync_error` 可 `POST /api/tasks/{id}/sync-issues` 重试；SSE `binding.updated/task.updated` 驱动界面从"创建中"变为 `repo#number`。
6. 未绑定任务阻塞派发但不阻塞拆解；派发要求目标 binding `issue_state=open`；存在 open PR 时普通派发返回 409，引导到 PR 页接受建议修复或显式 `continue_pr`。

> 拆解质量补充（v1.6）：`ready` 时为每个任务校验 `estimated_files/estimated_lines`（预估超过 5 个核心文件或 400 行拒绝并要求拆分）、多任务 `split_reason`、同仓库任务 evidence 重叠度（Jaccard ≥ 0.6 要求合并）、evidence 真实路径与至少 1 条验收标准，校验失败自动修复重试 1 次；`needs_clarification` 只输出 1-3 个关键问题且不创建任务，`infeasible` 说明冲突与替代方案且不创建任务；评论 payload 保存 `feasibility/analysis/questions` 并渲染「待澄清/暂不可行」。未配置 DSH 的 `llmDecompose` 仅基于索引摘要，不读源码正文、不伪造 evidence；降级时记录 `fallback_reason`。

> **工程边界补充（v1.7）**：`repo_snapshots` 以 `(repo_id, branch)` 为键，repo_index 与 DSH 拆解共享按提交缓存的源码树（下载/解压流式落盘，工作区硬链接物化，TTL/容量清理）；DSH 跳过了无意义的 repo_index 等待；拆解任务与评论在单事务发布并通过 `(source_run_id, source_seq)` 幂等，活跃 run 由数据库部分唯一索引保护；DSH/LLM/heuristic 共用可行性、evidence、规模与粒度校验；请求身份使用 per-request `Service` 视图，后台 run 仅使用 `run.Requester`；附件解析文本/图片进入需求助手上下文（按 token 与图片数量限制）；需求列表与评论时间线批量回填数据，评论支持 `before` 游标分页；运行 `GET /api/metrics` 可观测引擎、索引、缓存与队列指标。

> **生产化加固补充（v1.8）**：run 增加心跳与启动/周期 reaper，回收 stale running 时释放槽位、结束占位评论并回滚 find_findings；终态写入使用 CAS；enqueue 的 run+占位评论单事务创建；迁移通过 schema_migrations 版本化；共享仓库缓存使用 pin/refcount 禁止活跃读取期间 GC，默认 copy 物化；需求每仓库仅允许绑定一个分支，历史多分支拆解输出 warning；DSH 降级标记 degraded；评论支持 before/after 双向分页，需求页和 PR 页统一按 id 合并；`GET /api/metrics` 仅 admin 可访问并缓存；root Service 不再回退隐式 admin。

> **开发助手 DSH 沙箱化（v1.9）**：开发助手默认在 `wb-sandbox:v1.5.0`（Debian/glibc + Node 24 + DSH 0.4 + bash/git）容器内通过 `wb-dev`（`workspace-write` + `approval: never` + `tool-bash`）多轮执行；宿主把 `.git` 移出 Agent 可见工作区，用独立 `GIT_DIR` 校验受保护路径、运行测试、单 commit push 新分支或 fast-forward PR 分支；工具事件与 token usage 落 `run_steps/meta`；`WB_DEV_AGENT=llm` 保留旧 JSON 路径，DSH 模式要求 Docker。DSH 容器需访问模型 provider，采用内部 Docker 网络 + 每 run egress 代理白名单（普通沙箱仍 `none`）；需求拆解也已改为只读容器化 DSH。

> **生产化补充（v1.10）**：DSH 开发与需求拆解容器统一接入内部 Docker 网络 + 每 run egress 代理 sidecar，默认拒绝 IP 直连/私有地址/元数据地址，仅放行 provider 与显式 `WB_DSH_EGRESS_ALLOW` 的 host:port；需求拆解改为只读容器（workspace/config 均只读 bind、无根文件系统写权限、`wb-readonly` preset）；`continue_pr` 作为独立模式：仅允许 open PR、固定校验 head SHA、fast-forward 追加单 commit、不新建 PR、不改 PR title/body、不触碰 findings，并与 `fix_findings` 共享每 PR 活跃 run 锁。

> **运行日志保留(v1.11)**：`run_steps` 按终态 TTL 清理（成功 30 天、失败/取消 90 天，active/queued 永不清理）；单 run 超过 1MB 时优先删除最旧成功工具步骤并写 `notice` 截断提示；全局超过 2GB 时先淘汰最旧成功 run，再失败/取消 run；删除需求级联清理 `run_steps`；过期/截断通过 `agent_runs.logs_expired/logs_truncated/logs_omitted` 暴露给前端；原始完整日志归档默认不落盘。

> **测试超时配置(v1.13)**：测试超时按任务独立设置，优先级为本次派发覆盖 > 任务设置 > 全局兜底，不设仓库统一超时；默认全局 300s、范围 30-1800s。需求拆解 AI 可给出可选 `suggested_test_timeout_sec + timeout_reason`，后端结合全局兜底与历史成功测试 p90 校准后预填任务，人类可编辑/清空继承；派发弹窗可临时覆盖本次 run。Docker 测试命令使用容器内 `timeout --kill-after=5s` 仅终止测试进程，不 abort 开发容器，超时错误携带命令、超时值、耗时与部分输出；`continue_pr` 移除固定 5 分钟总超时，测试阶段独立按任务超时执行。

### 5.2 issue → 开发 → PR
1. 任务评论 `@开发助手` 实现 `[repo=id] [continue_pr]`（或快捷派发端点 `POST /api/tasks/{id}/runs`）→ `run(kind=implement, mode[normal|continue_pr], repository_id, task_id, requirement_id)`，触发评论落 task scope，占位评论 `reply_to_id=触发评论`；同 task+仓库或同 PR 已有活跃 implement run 时拒绝新建并回复系统评论；多 binding 任务必须指定仓库（单 binding 默认）；需求页时间线聚合 requirement + 子 task 评论。
2. AgentRuntime 由宿主注入 `base_sha` 仓库快照到沙箱；默认新分支 `req-{rid}/task-{tid}-r{run8}`；`continue_pr` 模式在 open PR 分支 head 上追加 commit（fast-forward）。
3. tool loop：读/改/测试；每步写 `run_step`；受保护路径写入在工具层被拒，exec 绕过则产物扫描记为 `protected_hits` + 系统 finding。
4. 收 patch → 宿主用 bot token push 分支 → `FindPullByBranch` 复用或 `CreatePR`（关联 issue、带 marker）→ upsert `pull_request` 投影 → 更新占位评论（diff/PR 链接）。若 base 分支前进，PR 仍创建但标 `base_stale`；冲突由 `mergeable` 兜底。
5. publish 遇到瞬时错误先重试 3 次；仍失败则 `status=failed, retryable=true, failed_phase=publish`，保留 patch artifact；人类点击 `POST /api/runs/{id}/retry-publish` 只重做发布，**不重跑 LLM**。
6. 人可在工作台任务页看 diff / run 轨迹，或再 @开发助手追加修改（新 run；默认新分支新 PR，或显式 `continue_pr`）。
7. 多 binding 任务：每个 binding 独立派发 run，各自出 PR；task 状态由 bindings/PR 投影事件派生（`draft`：无 binding 或 issue 尚未 open；`open`：至少一条 binding `issue_state=open`；`in_progress`：存在 queued/running implement run；`in_review`：存在 open PR；`done`：全部 binding `issue_state=closed`；`closed`：人工关闭）。需求页进度另用派生 `requirement_stage[draft|dev|pr_submitted|merged]` 展示到「提交 PR」的阶段，不混入 `task.status`。
8. 人类 IDE 路径：本地 push 分支后，在任务页或仓库页"从分支创建 PR"（`ListBranches` → `CreatePR`，补偿幂等；`POST /api/repos/{id}/pull-requests`，`task_id` 可选），不产生 run，直接进入 §5.3 评审/门禁/CI；分支列表由服务端缓存 30–60s。

### 5.3 PR → 评审 → 合并门禁
1. PR 评论 @评审助手 → `run(kind=review, repository_id, pr_ref)`；大 diff 分块评审（≤4 块，共享前缀），只读 diff + 头部上下文。
2. 输出 summary comment + N 条 finding（含行号/建议替换，服务端与 diff 交叉校验），写入 `review_result`（`run_id` 唯一，含 `head_sha/verdict/chunked/skipped_files`）+ findings（挂 `review_result_id`）+ Gitea review 投影。
3. head_sha 变化（webhook `synchronize` 更新投影）→ 旧 `review_result` 因 head 不匹配自然 stale，需重审；PR 进入终态后停止轮询/刷新。
4. **接受评审建议修复（accept-fix，v1.4）**：人类在 PR 页勾选当前 fresh review 下 `status=open` 且有 `suggestion` 的 finding → `POST /api/pulls/{id}/fix-findings`：校验人类+repo write、PR open、review 未 stale、无活跃 implement run（`agent_run_active_pr_impl_uniq`）；同一事务创建人类 trigger 评论 + `agent_run(kind=implement, mode=fix_findings, pull_request_id, task_id 可空, repository_id, requester_id)` + 占位评论 + findings `open→fixing`（记录 `fix_run_id`）+ outbox/SSE。Worker 以 **PR 当前 head** 为 base（不是默认分支），注入选中 findings 上下文；publish 在同一分支 fast-forward push（不建新 PR、不改 base；远端 head 已变化则失败保留 patch 可重试）；成功后更新 `pull_request.head_sha/head_ref/protected_hits`（或由 webhook synchronize 回写）、findings `fixing→accepted`（`accepted_by/accepted_at/fixed_commit_sha`）、系统评论 + 通知；旧 review 因 head 变化自动 stale，门禁保持关闭，**不自动触发复审**，由人类手动再次 @评审助手。失败/取消：findings `fixing→open`（清 `fix_run_id`）+ 系统评论说明原因。`fixing/accepted` 状态下不允许人工 resolve/dismiss/reopen。
5. 合并门禁（**服务端计算**，不信任前端；`GET /api/pulls/{id}` 返回基于投影 + 缓存 diff 的门禁预览，合并端点必须 live 重算并校验 head/mergeable）：操作人必须是人类且有仓库 write 权限；PR open 且无冲突；最新 review 必须针对当前 `head_sha` 且 `approved` 或 open blocker = 0（blocker 仅人类可 resolve；`invalid` 拒绝）；分块评审未覆盖全量（`chunked` 且仓库未允许部分评审）拒绝；`required_checks` 全绿（`required_checks` 为空表示不强制；有配置但 check_run 缺失/未完成均拒绝）；受保护路径由服务端按 diff 计算并缓存 `pull_request.protected_hits`（手动 PR 同样计算），命中时需授权人类（`admin` 或 `protected_ack_min_role`）勾选确认并写审计；diff 拉取/解析失败时 fail-closed 拒绝合并；无 review 不可合并（admin override 默认关闭，开启则必填原因+审计）。`MergePR` 尽量携带 expected `head_sha`，不支持时合并后校验合并提交 parent。
6. 合并成功 → 投影 `state=merged, merged_by/merged_at/merge_commit_sha` → **显式 `CloseIssue`** 各 binding issue（outbox）→ `task_repo_binding.issue_state=closed` → task 派生（全部 closed → done）→ 通知 + SSE；重复合并请求幂等返回当前状态。

### 5.4 CI 失败 → 运维诊断 → 人重跑
1. CI 事件经 outbox 写 `check_run` 投影（`(pr_id, head_sha, name)` 唯一，rerun 递增 `run_version`）；失败时 PR 页显示；`required_checks` 为空（未配置）与"已配置但尚无 check_run（等待运行）"在 UI 上区分，不能按 check 列表为空判断未配置。
2. @运维助手 → `run(kind=diagnose)`：只读 run 摘要 + 日志（zip 解包、头尾截断）+ diff，输出诊断评论（原因 + 建议）。
3. 重跑按钮只对人开放，工作台调批量端点 `POST /api/pulls/{id}/checks/rerun`（服务端选当前 head 的失败 check 或指定 ids，逐项调 `RerunCheck`，返回逐项结果，部分失败不回滚已完成项并写审计；或兼容单 check 端点 `POST /api/checks/{id}/rerun`）；运维助手无 rerun 工具；存在运行中 check 时服务端 409。

## 6. 指令解析与幂等

- 统一解析 `@assistant` 提及 + 快捷命令（`/decompose` 等）+ 参数（`repo=`、`continue_pr`）→ 映射为 `Run`；快捷派发由 `POST /api/tasks/{id}/runs` 封装同一条 use-case（写 task-scope 人类触发评论 + run + 占位评论，避免 UI 拼指令）；需求 scope 的 `@开发助手` 不直接建 run，返回引导（先选任务/仓库）的系统回复。
- 幂等键 `(trigger_comment_id, kind)` 唯一索引；重复 webhook/重试不重复起 run；`fix-findings` 由 `agent_run_active_pr_impl_uniq` + findings 状态 CAS 防重复。
- 活跃约束：同 `(task_id, repository_id)` 与同 `pull_request_id` 各只允许一个 `queued/running` 的 implement run（`fix_findings` 归入后者）。
- 助手输出：先插占位评论（`payload.type=stream, state=queued|running`，`reply_to_id=触发评论`）再在 phase/step 边界更新；失败/取消写明原因，不吞；评论回复引用统一存 `reply_to_id`，外部 Gitea 评论按 `source=gitea + external_comment_id` 去重，system 评论 `author_id` 可空。
- 回写 Gitea 的评论/issue/PR 带隐藏 marker（`<!-- wb:c=<id> wb:src=workbench -->`）；webhook 收到带 marker 或 bot 作者的事件直接忽略，防自触发回环。
- 崩溃恢复：`running` 且心跳超时 90s 的 run requeue（attempt ≤ 2，回 `phase=prepare` 重跑，旧 run_step 保留并标 attempt）；`fix_findings` 崩溃恢复仍以 PR 当前 head 为 base，头部变化导致非 fast-forward 时转 `failed(retryable)` 并回滚 `fixing→open`；publish 幂等（覆盖自己分支 / FindPullByBranch 复用 PR / 同分支 fast-forward + commit marker `wb:run=<id>` / `review_result(run_id)` 跳过 / `comment_run_uniq` upsert / 拆解任务 `(source_run_id, source_seq)` 唯一）；worker 每 15s 心跳写 `worker_node`，失联 worker 的 running run 由 sweeper requeue 并释放其沙箱槽/卷。
- 投影 apply 幂等：outbox 事件经 `webhook_delivery`/`processed_at` 去重，单事件单事务；状态迁移全部 CAS。

## 7. 评论与结构化输出统一

- 单一 `comment` 表 + `scope_type/scope_id`（`requirement | task | pull_request`，本地 id），需求区时间线、任务区、PR 区按文件分组共用渲染组件；需求页通过聚合查询把 requirement scope 与该需求下所有 task scope 评论合成一条时间线（`GET /api/comments?requirement_id=`），SSE 事件携带 `requirement_id` 供该页增量刷新。
- 结构化内容放 `payload jsonb`（仅渲染，`version` 演进）：`stream`、`decomposition`、`review`、`diagnose`、`ci_failure`；行内定位放 `comment_anchor`/`finding`。门禁/列表/派生使用投影表字段，不解析 payload；评论里 review/dev_result 的实时字段（stale、open blockers、PR 状态等）在 API 返回时按 `review_result_id`/投影表补全。
- 工作台为准；Gitea 侧同步写一份作审计投影；外部无 marker 评论存为 `source=gitea` 并允许指令解析（按 `(source, external_comment_id)` 去重）。
- 通知：`notification` 表 + SSE；`payload` 由服务端写入 `{text, route, level?, meta?}`（`route` 只允许站内相对路径），`kind` 枚举 `run_finished|review_blocker|ci_result|pr_merged|protected_hits|publish_retryable|system`；触发 run 终态、评审 blocker、PR merge/close、protected_hits、publish 可重试失败、binding issue 创建等；`read_at=coalesce(read_at, now())` 幂等。

## 8. 助手与权限

每助手 = 1 个 Gitea bot 账号 + 独立 provider/model/skill 集 + 服务端强制工具白名单（含输入 schema/限额/错误语义，见 tech §4.5）+ `max_steps`。

| 助手 | 权限 | 工具 | 禁止 |
|---|---|---|---|
| 需求助手 `bot-requirement` | 读需求与仓库元数据 | `list_repos`/`get_repo_meta`/`propose_tasks` | 读写代码、push、起 run |
| 开发助手 `bot-dev` | 目标仓库读写 | `sandbox_exec`/`read_file`/`write_file`/`apply_patch`/`search_code`/`submit_changes` | 合并、跨仓库、受保护路径写入 |
| 评审助手 `bot-review` | 目标 PR 只读 | `get_pr_diff`/`get_file_context`/`write_summary`/`write_findings` | push、改文件、合并 |
| 运维助手 `bot-ops` | CI 只读 | `get_ci_run`/`get_ci_logs`/`write_diagnose` | rerun（人点）、改 workflow、合并 |

权限：`user.role=admin` 才能修改助手配置/skill/仓库设置（sandbox_image、required_checks、protected_paths、allow_partial_review）、同步仓库、override review、触发 GC；工具白名单、受保护路径守卫、门禁均在服务端强制执行；所有管理类/门禁类动作写 `audit_log`。

Skill：`.md` 文件 + frontmatter（name/description/applies_to），版本化；仅 admin 可上传/编辑；仅接受 `.md`、不执行；注入时按 token 预算截断，多 skill 合成稳定前缀（利于 prompt cache）。保存 assistant/skill 时校验版本/`updated_at` 防并发覆盖（冲突 409）；`allowed_tools` 由服务端按助手类型固定，不接受前端修改；provider 下拉来自 `GET /api/providers`（不返回 API key）。需求助手包含代码内置只读 Skill《需求拆解与粒度控制》（所有用户可见、不可编辑，403 `SKILL_BUILTIN_READONLY`；拆解 meta 记录注入版本）。

## 9. SSH 与登录

- 登录（当前 v1 主方案）：`/login` 登录页填写 **Gitea 网址 + 用户名 + 密码**；`POST /api/auth/login` 由服务端用 Basic Auth 调用 `{gitea_url}/api/v1/user` 验证身份并创建本地 session（HttpOnly Cookie + CSRF token），**不保存密码**；Gitea 明确 401/403 返回凭据错误；本地开发在 Gitea 不可达且 `WB_ALLOW_DEV_FALLBACK` 开启时进入演示登录兜底（`demo_fallback` 标识）；会话过期后 API 返回 401，前端跳回 `/login?next=...`。
- 注册(当前 v1):`/register` 填写 Gitea 网址、用户名、邮箱、显示名称(可选)、密码(≥8 位,确认密码);`POST /api/auth/register` 创建本地账号(只保存 PBKDF2-SHA256 哈希,不保存明文)并自动登录;若配置 `WB_GITEA_ADMIN_TOKEN`,服务端调用 Gitea `POST /api/v1/admin/users` 同步创建同名用户,失败(Gitea 401/403/409/422)不落本地半成品;未配置 Token 时创建 `local_only` 本地账号;Gitea 不可达且开发兜底开启时创建本地演示账号。登录时若命中本地账号则校验密码哈希(`auth_method=local`),否则按 Gitea Basic Auth 校验。
- 可选生产方案：需要 2FA/外部 IdP 时可切换 Gitea OAuth2 Authorization Code（Nginx allowlist 仅放行 Gitea 登录/OAuth 窄路径）；当前实现不依赖 OAuth，浏览器不需要直接访问 Gitea Web 路由。同域 cookie 说明与可选加固见 tech §4.1。
- bot 凭证：4 个 bot 的 Gitea token 加密存 `bot_credential`；admin 角色由引导配置/首个用户指定。
- SSH key：工作台为真源，保存 `title + public_key + fingerprint + gitea_key_id`；`POST /api/v1/admin/users/{username}/keys` 写入，删除走 `DELETE .../keys/{id}`（404 视为成功）；仅存公钥，不存私钥；非法格式 400、重复 fingerprint 409、Gitea 5xx 502 且不落本地半成品；Gitea Admin Token 仅服务端环境变量持有；增删留审计；列表响应附带 `clone_example`（`ssh_base` + 可见仓库）。
- 克隆地址：`{scm_instance.ssh_base}/{org}/{repo}.git`，仓库页展示 copy 按钮；Gitea SSH 端口（如 2222）对用户网络可达。
- v1 仅 SSH，不做 HTTP clone（避免用户 token 代管/轮换问题）。

## 10. 沙箱池

- **镜像**：注册表 `deploy/sandbox/images.yaml` 管理 tag/预拉；默认通用多语言镜像（git + Go/Node/Python + 常用工具），仓库可覆盖 `sandbox_image`；run 记录镜像 digest；不构建用户 Dockerfile。
- **容器**：按需创建（热池留作压测后优化）；非 root、只读 rootfs、无特权、workspace 为每 run 独立**磁盘卷**（软上限 4GiB，非 tmpfs）、`/tmp` tmpfs 256m、标签 `wb_run_id`、日志上限。
- **槽位与租约**：`max_concurrent = floor(min((CPU-2)/cpu_quota, (MemGB-6)/mem_gb)) × overcommit`（16C/32G、1C/2GiB、overcommit=2 → 13×2 = 26）；DB 表 `sandbox_slot` 跨 worker 协调（带 `host_id`，v1 固定 `default`）；**资源感知调度**（v1.4）：每轮按公平队列顺序（requester 轮转）扫描 queued，选首个满足 `requester_running < per_user_limit`（默认 3、可配，queued 不计；全局 queued 上限 200 创建时拒绝）、`needsSandbox(kind) ⇒ host 槽位未满`、provider permit 可 TryAcquire、`localRunning < worker_max_local` 的 run，跳过被阻塞项而不阻塞其他资源类（沙箱满不饿死评审/拆解/诊断）；沙箱槽位租约与 claim 在同一事务或固定顺序失败回滚；lease 2m、独立心跳协程 30s 续租、过期宽限 60s；janitor 交叉校验 run 终态后才销毁容器/卷；排队超时 30m 失败并写评论。
- **单宿主边界**：v1 所有 worker 进程共享同一个 Docker daemon（单 Docker host）；多机扩容路径为调度器按 host 分派 + 槽位按 `host_id` 计数（表结构已留字段）；worker 持有 docker socket 属已知风险。
- **缓存与出网**：宿主缓存代理（GOPROXY/npm/pip）是容器唯一 egress；依赖安装经代理（可审计，仓库可设 offline）；容器间不共享可写卷；重依赖仓库二期可预构建镜像。
- **附件解析**：不在 server/worker 主进程解析，由 worker 启动 `wb-parser` 临时容器（`--network none`、只读、256MiB、30s、非 root）执行，防解析器漏洞触达宿主。
- **自愈**：取消即 destroy；TTL janitor 清孤儿；worker 启动 reconcile `docker ps` 与活跃 run；镜像/卷 GC；数据保留策略（tech §3.5）由 retention 任务执行。
- **网络**：egress 仅宿主代理；无 LLM/Gitea 凭证。
- **度量**：queue_wait、acquire_latency、run_duration、active_containers、oom_kills、leak_count、token/run。
- **队列与宿主占用可观测**：`/runs` 页面展示单机 host 的槽位/CPU/内存/模型并发占用与排队（位次、等待原因、入队时间、已等待、取消排队）、运行中（phase + `step_count/max_steps_snapshot` + 最新 tool、worker、是否占槽位）、最近终态；等待原因四值 `user_quota`/`sandbox_slot`/`provider_semaphore`/`worker_busy`，由服务端按与调度器一致的门控快照读时推导；排队位次与调度器共用同一 requester 轮转排序函数、读时计算不入库；数据来自 `GET /api/runs?view=board&terminal_limit=8` + `GET /api/host/status` 只读聚合（worker 15s 心跳写 `worker_node`、janitor 30s 写 `host_status_snapshot` 磁盘/镜像，provider inflight 由在线 worker 上报聚合；HTTP 不调 Docker API），SSE `run.updated`/`host.updated` 驱动，客户端 1s 计时锚定 `server_time`；取消仅 requester 本人或 admin（queued 直接取消，running 协作取消）。宿主占用对所有成员可见（不含 prompt/patch 等敏感内容）。

## 11. 工作流引擎

- **DB 状态机**：`agent_run.status[queued|running|succeeded|failed|cancelled]` + `mode[normal|continue_pr|fix_findings]` + `phase[prepare|execute|publish|finalize]` + `attempt/retryable/failed_phase/requester_id/worker_id/heartbeat_at` + `step_count/max_steps_snapshot` + `run_step` + `outbox`。
- **并发模型**：worker 进程内 goroutine-per-run（本地并发上限），调度循环按资源感知公平顺序 claim/派生；DB 槽位与 per-user running 上限是全局约束；v1 单 worker 进程/宿主使 provider 信号量等价全局（多 worker 需改为 DB permit）；可多进程（同一 Docker host）；心跳写 `worker_node`，宿主快照写 `host_status_snapshot`。
- **失败与重试分层**：publish 内瞬时错误退避重试 3 次 → 仍失败 `failed + retryable + failed_phase=publish`，保留 patch，`retry-publish` 只重发布（不调 Provider）→ 崩溃心跳超时 requeue（attempt ≤ 2）→ 用户重新触发（受唯一索引/活跃约束保护）。
- **幂等**：publish 幂等（覆盖自己分支 / FindPullByBranch 复用 PR / `review_result(run_id)` / `comment_run_uniq` upsert / 拆解任务 `(source_run_id, source_seq)` 唯一 / fix_findings 同分支 fast-forward + findings CAS）；投影 upsert 幂等；迁移 CAS。
- **事件驱动 task 状态**：`draft`（无 binding 或 issue 尚未 open；creating/failed 视为 draft）→ `open`（至少一条 binding issue_state=open）→ `in_progress`（活跃 implement run）→ `in_review`（存在 open PR）→ `done`（全部 binding issue_state=closed，merge 后显式 CloseIssue）或人工 `closed`；需求页展示用派生 `requirement_stage[draft|dev|pr_submitted|merged]`（不落库、不混入 task.status）。
- **取消**：协作式，worker 检查 status 并销毁沙箱；已完成 publish 不撤销；`fix_findings` 取消/失败时 findings 从 fixing 回到 open 并清 `fix_run_id`，保留系统评论。
- **接受审查建议修复（accept-fix）**：人类选中 fresh review 的 open findings → run `mode=fix_findings` → 同 PR 分支 fast-forward 追加提交 → `pull_request.head_sha` 更新、findings `accepted + fixed_commit_sha`；旧 review 永久 stale，不自动复审；唯一索引 `agent_run_active_pr_impl_uniq` 防同 PR 并发修复。
- **审批/写权限**：resolve/dismiss/reopen 仅人类 + repo write + fresh review；merge 需 repo write + 门禁；AI 无这些工具（bot 无 session）。
- **Token 控制**：`max_steps`、无进展/连续错误停止、tool 结果头尾截断、消息配对裁剪、仓库 BM25 召回、评审分块 + prompt cache、助手可配模型路由。

## 12. 仓库绑定交互

- 拆解结果 = 未绑定草稿任务 + 持久化的 AI 建议仓库（`suggested_repo_id/score/reason/suggestion_meta`）；服务端校验建议仓库必须在候选集内；任务以 `source_run_id + source_seq` 幂等写入。
- UI：需求详情页"任务 × 仓库"绑定列表/选择器（搜索式，不做宽矩阵）；AI 建议高亮可一键采纳/拒绝（确认绑定时匹配建议仓库写审计，反馈留痕）；单任务确认前可勾选多个仓库，**确认后该任务仓库绑定锁定，不可追加/更换**（后端 `ConfirmBindings` 返回 409 `TASK_BINDING_LOCKED`，需其他仓库请新建任务）。
- 未绑定或 Issue 未创建（`issue_state=creating/failed`）阻塞派发，不阻塞拆解；需求级可设默认仓库集。
- 多 binding：派发时必须选仓库（或 `repo=` 参数），每 binding 独立 run/PR；task 状态聚合派生；需求页进度另用 `requirement_stage` 展示「提交 PR」阶段。

## 13. 实施顺序（垂直切片，详见 tech §9）

1. **S0 集成 spike**：真 Gitea 验证 OAuth 窄路径、SSH key、PR/merge 语义、PR diff/分支/GetPull 字段、Issue 创建幂等（marker 查询）、分支保护、Actions logs(zip)/rerun；结果写 `docs/spikes.md`。
2. **S1 垂直骨架**：真 Gitea + 真沙箱 + MockProvider 全链路——需求→拆解（草稿任务+建议落库）→批量绑定（异步 outbox 建 Issue，creating→open）→开发→PR→评审→门禁→合并→CloseIssue→task done；含 v1.4 迁移、投影表、资源感知调度/租约、恢复/幂等、架构依赖测试。
3. **S2 需求助手**：真 Provider、仓库检索、assistant/skill admin、附件隔离解析、通知、映射矩阵 UX。
4. **S3 开发助手**：工具契约完整实现、受保护路径防线、活跃 run 约束、发布失败重试（不重跑 AI）、run 轨迹。
5. **S4 评审 + 门禁闭环**：分块评审、review_result/findings、stale、人类 resolve/dismiss/reopen、accept-fix（fix_findings run + 同分支追加提交 + findings accepted/stale）、服务端 gate 预览与 merge live 重算、protected_hits 缓存、门禁表驱动测试与竞态校验。
6. **S5 CI/运维**：CheckRun 投影、Actions 日志、运维诊断（只建议）、人工批量 rerun（失败项逐项结果 + 审计）、Capabilities 降级、真 Gitea e2e 进 CI；`/runs` 宿主占用 + worker 心跳/磁盘快照验收。
7. **S6 硬化**：压测 N=10/30/50 + 故障场景、golden eval 20 条、注入回归、GC/retention、指标、演示种子与录屏。

原横向 Phase 0–5 已被上述垂直切片取代（先跑通集成最高风险的闭环，再铺深度）。

## 14. 风险与待验证

- 待验证清单见 `tech-implementation.md` §10（S0/S5 实测并写 `docs/spikes.md`）：OAuth 窄路径/路径逃逸、SSH key admin API、Actions logs(zip)/rerun、MergePR expected head_sha、分支保护自动化、沙箱 egress 隔离、单宿主机并发实测、镜像体积/启动、附件解析容器、prompt injection 回归。
- 残余风险（已接受并声明）：**单 Docker host**（无 HA；DB/worker 单机故障后恢复靠 requeue）；**worker 持有 docker.sock** 等价宿主 root（缓解：与 server 分离、最小镜像、无公网端口；生产建议独立节点/rootless Docker）；Gitea scoped token 粒度有限（靠服务端作用域校验 + 分支保护 + 受保护路径守卫）；**v1 单 worker 进程/宿主**（provider 信号量为进程内并发上限，多 worker 需改 DB/分布式 permit；多 worker 同 host 时 /runs 按 worker 列表+provider 聚合展示）；Gitea diff/issue marker/check rerun 等 API 细节待在 S0 实测确认。
- Prompt injection 防线：工具白名单/受保护路径拒写/无凭证容器/无网络外发/人类合并门禁；S4/S6 跑注入回归。
- Gitea 分支保护 + bot 账号隔离需 compose e2e 联调验证（S1/S4 必跑）。

## 15. UI 稳定性与交互约束（v1.4 增补）
目标：导航切换、异步刷新、弹层开关时，只允许发生预期的内容变化，**禁止整页横向/纵向抖动**（含原型已出现的“点击顶部铃铛跳到短页面导致滚动条消失、主体右移约 10px”问题）。
- **滚动条占位恒稳**：根元素全局预留滚动条槽（`scrollbar-gutter: stable` + `overflow-y: scroll`）；任意页面（空态、加载态、通知等短页面、弹层）高度变化都不得改变主内容区/顶栏/侧栏几何位置。
- **容器几何恒定**：侧栏宽度、顶栏高度与 padding、内容区最大宽与 padding 固定；路由切换只替换内容区；加载/空/错误态使用与终态同宽的占位容器，禁止短→长跳变引起整体重排。
- **数字/徽标防抖**：计数、步进、耗时、行号、指标值使用等宽数字（`font-variant-numeric: tabular-nums`）；徽标/按钮/标签固定高度，避免 `9→10`、`99→100` 等宽度变化推动相邻元素。
- **局部更新优先**：run 进度、评论流、check 状态等经 SSE/Query 按 id 局部更新或合并，不得因单个字段整页重绘；必须重绘时保留输入焦点、滚动位置、展开/折叠状态与未提交草稿。
- **滚动行为**：仅路由切换到新页面时回到顶部；同页异步刷新保持当前 `scrollY`；锚点跳转预留 sticky topbar 偏移（`scroll-margin-top`）。
- **弹层不推布局**：模态/浮层使用 fixed/portal，不改变根文档流；若锁定 body 滚动必须补偿滚动条宽度（或依赖全局 gutter）；toast 悬浮不占位。
- **反馈不堆积**：同一时刻最多显示 1 条主 Toast，新反馈替换旧反馈、相同文案展示中合并重启计时；可重复触发的动作（全部已读、复制、提交等）在无操作空间/忙碌态时禁用或置忙，避免一次交互弹出多条 Toast。
- **动效克制**：仅对 `opacity`/`transform` 做短过渡并支持 `prefers-reduced-motion`；禁止对 `width/height/top/left` 做布局动画；不做自动循环布局动效。
- **验收**：长→短→长页面互切、通知已读徽标变化、run 步进刷新、弹窗开关后，主内容宽度、顶栏右侧元素位置、侧栏位置像素级不变；Lighthouse CLS < 0.1（目标 0），DevTools Performance 无布局抖动尖峰。
