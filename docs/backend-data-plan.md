# 原型后端数据评审与实现方案（v1.0）

评审对象：`prototype/`（`app.js` / `data.js` 中所有页面与交互）。
对照文档：`docs/design.md`、`docs/tech-implementation.md`（v1.4，已并入本文定稿决策）、`docs/frontend-implementation.md`（前端实现方案 v1.0）。
结论：**原型页面所需数据全部可以在现有架构内获取**，不存在必须引入新技术栈才能拿到的数据；但有 **21 项 schema / API / 语义缺口/差异**（§3 G1–G21）需要在下文定稿并补迁移与接口，其中 4 处会改变原型呈现（Issue 异步创建、任务完成定义、评审建议修复后的 old review 语义、门禁/受保护路径由服务端计算）；G21 为后续补充的**拆解任务人工编辑/新增/删除**（已同步原型与 v1.4 文档）。

---

## 0. 结论速览

| 页面 | 数据可得性 | 主要数据来源 | 需补充（见 §3） |
|---|---|---|---|
| 全局壳层（侧栏徽标、当前用户） | 可得 | 本地库聚合 + session + SSE | `GET /api/summary` |
| 需求列表 / 需求详情 | 可得 | `requirement/attachment/task/task_repo_binding/comment/agent_run/pull_request` | 建议字段持久化、附件解析状态、issue 状态、回复关系、任务时间线聚合 |
| 任务绑定 / 派发 / 接受修复 | 可得（部分新功能） | 本地库 + outbox + Gitea Issue API + worker | 批量确认绑定（异步建 Issue）、派发端点、**accept-fix run 流程** |
| 任务人工编辑 / 新增 / 删除 | 可得（G21 人工定稿入口） | `task` + outbox + audit + SCM Issue API | `POST /api/requirements/{id}/tasks`、`PATCH/DELETE /api/tasks/{id}`、`summary/source/edited_by/edited_at`、`issue.update_requested` |
| 评论区（运行中/排队/回复/结构化卡片） | 可得 | `comment` + `agent_run` + `run_step` + SSE | 占位评论进度契约、`reply_to_id`、队列位置/等待原因 |
| PR 列表 / PR 详情 | 可得 | 本地投影表 + Gitea diff API + 服务端门禁计算 | PR 展示字段（title/ref/author/merged info/source）、`protected_hits`、结构化 diff 缓存 |
| PR 评审 / findings | 可得 | `review_result/finding` + Gitea review | `fixing/accepted` 状态与修复字段、`resolved_by`、reopen 端点、`summary_md` |
| CI 检查 / 重跑 | 可得 | `check_run` 投影 + Gitea Actions API | 批量重跑端点、`external_id/url` 回传 |
| 运行队列 / 宿主占用 | 可得 | DB 聚合 + worker 上报快照 | `worker_node`/host 快照表、provider 并发上报、队列排序与 `wait_reason` 统一算法 |
| 仓库页 / 从分支创建 PR | 可得 | `repository` 同步 + Gitea ListBranches + PR 投影 | repo 聚合响应（分支缓存）、repo 维度建 PR、任务下拉 |
| 助手与 Skill | 可得 | `assistant/skill/skill_version` + 配置 | provider 元数据端点、版本并发保护 |
| 通知 | 可得 | `notification` + SSE | `payload{text,route}` 契约、分页索引 |
| SSH Key | 可得 | `user_ssh_key` + Gitea Admin API | `title` 列、admin token 说明 |
| 新建需求 / 上传附件 | 可得 | `requirement/attachment` + LocalFS + parser worker | 解析状态列 + 解析任务触发事件 |

---

## 1. 数据来源分层（先定边界）

| 层 | 内容 | 取数方式 | 说明 |
|---|---|---|---|
| A. 本地业务库（真源） | requirement / attachment / task / binding / comment / finding / agent_run / run_step / run_artifact / assistant / skill / notification / user_ssh_key / audit_log | HTTP handler 直接 SQL（pgx/sqlc） | 事务内写，配合 outbox；HTTP 请求不直接调 LLM/Docker |
| B. 本地投影表（SCM 投影） | repository / repo_member / pull_request / review_result / check_run | webhook + outbox apply + 60s 轮询 + 手动 refresh | 页面/列表/门禁/派生只读投影；实时 merge 校验例外 |
| C. Gitea API（按需读 + 写） | PR diff、分支列表、CreateIssue、CreatePR、GetPull、MergePR、CreateReview、Actions rerun、SSH key admin API | 服务端 SCM adapter（内网 + bot/admin token） | 读取结果可短缓存；diff/branches 不落业务表（diff 可缓存解析结果） |
| D. Worker / Docker Host 运行时 | 槽位租约、sandbox 容器、workspace 磁盘、provider 信号量、worker 心跳 | worker 每 15s 心跳 + janitor 快照写 DB；HTTP 只读快照 | **HTTP 请求内绝不调 Docker API** |
| E. 派生计算（纯函数/查询） | 任务状态、需求进度、评阅 stale、合并门禁、排队位次、等待原因、protected_hits、耗时/已等待 | `internal/domain` 纯函数 + 读时计算 | 不入库（除任务状态按事件 CAS 持久化） |
| F. 浏览器本地态 | draft 输入、bindDraft、折叠文件、选中 findings、主题、1s 计时器 | 前端 state / localStorage | 不需要后端；草稿绑定在确认前是客户端态 |

---

## 2. 页面级数据映射

### 2.1 全局壳层

| 原型字段 | 来源 | 方式 |
|---|---|---|
| 登录页 `Gitea 网址 + 用户名 + 密码` | 会话 + Gitea `/api/v1/user` | `/login` 表单 -> `POST /api/auth/login`；服务端校验/建 session；返回 `me/gitea_url/demo_fallback/csrf_token`；不保存密码 |
| 用户胶囊(名称 / role · auth_method) | session | `GET /api/summary` 的 `me`（`auth_method=gitea\|dev`，含 `gitea_url`），不返回 token |
| 通知铃铛未读数 | `notification` | `GET /api/summary` 或 `/api/notifications?unread=1`；SSE `notification.created` / `notification.updated` |
| 侧栏 Pull Requests 徽标（open 数） | `pull_request` | `GET /api/summary`（`state='open'` 计数）；SSE `pull.updated` |
| 侧栏运行队列徽标（queued+running） | `agent_run` | `GET /api/summary`；SSE `run.updated` |
| 顶部 `原型模式 · MockProvider` | 部署配置 | 真实环境替换为 `provider_mode`（`mock|live`，来自 `/api/summary`），或直接去掉 |
| 面包屑标题 | 当前路由实体 | 页面详情响应中带 title；列表页固定文案 |
| 主题切换 | — | 纯前端 localStorage |

> 新增 `GET /api/summary`：一次返回 `{me, open_pr_count, active_run_count, queued_run_count, unread_notifications, server_time, provider_mode}`，避免首屏 3 个计数请求。

### 2.2 需求列表 `/requirements`

| 展示 | 数据源 | 获取方式 |
|---|---|---|
| 状态（待拆解/进行中/已完成） | 派生 | `domain.DeriveRequirementStatus`（无任务→待拆解；全部任务 done→已完成；否则进行中）；服务端返回 `status` + `progress` 计数 |
| 标题/摘要 | `requirement.title/body_md` | 列表查询；摘录截断在前端或 SQL `left(body_md, 160)` |
| 任务数 / PR 数 / 评论数 | `task`、`pull_request`、`comment` | 列表 SQL 聚合（相关子查询/LATERAL），避免 N+1；评论数含需求 scope 与所属任务 scope，**排除 `author_type=system` 的自动活动记录**（系统活动在时间线单独计数展示，不计入评论数，见 §6.3） |
| 作者/创建时间 | `requirement.author_id -> user` | JOIN；返回 ISO8601，前端本地化 |

接口：`GET /api/requirements?cursor=&limit=&q=`；分页 cursor 用 `(created_at, id)`。

### 2.3 需求详情 `/requirements/:id`

**头部**：`requirement` + author；附件：`attachment`（kind/filename/size/parse_status/parse_error）；解析状态与图片提示前端由 `kind` + 助手 `supports_vision` 推导。

**需求进度**：由 tasks + bindings + PR + 活跃 run 计算，服务端返回 `progress:{total, submitted_pr, done, counts}`。**注意**：原型把"已提交 PR"显示为任务「已完成」，而 `design.md` 中 task.status 还有 `in_review`、`done` 要等 issue 关闭（合并后）。后端采用 canonical 状态，并额外返回任务 `requirement_stage: draft|dev|pr_submitted|merged` 供需求页展示，避免把"提交 PR"与"合并完成"混为一谈（详见 §10 差异表）。

**任务卡片 / 绑定**：

| 字段 | 来源 |
|---|---|
| title / summary | `task.title/summary`（summary 为持久化短说明；`body_md` 为完整任务描述，按需展示/编辑） |
| status / 来源标记 | `task.status`（事件派生 + CAS 写入，SSE `task.updated`）；`task.source[ai|manual]`、`task.edited_by/edited_at`（派生 `human_edited` 显示「人工已修改/人工新增」，见 G21） |
| AI 建议仓库/score/reason | `task.suggested_repo_id/score/reason`（新增列，见 §3/G2）；人工任务为 null，UI 显示无 AI 建议占位 |
| 绑定草稿（bindDraft） | 前端本地态（来自拆解 payload 的 suggested_repo）；确认前不落库 |
| 已绑定列表 | `task_repo_binding` JOIN `repository`；`issue_state/issue_number`（新增列 G3） |
| 开发中 | 活跃 implement run：`agent_run WHERE task_id=? AND repository_id=? AND kind='implement' AND status IN ('queued','running')` |
| 查看 PR / 已有 PR | `pull_request WHERE task_id=? AND repository_id=? AND state='open'`（或最新 PR） |
| 采纳全部 AI 建议 | 纯前端把 `suggested_repo_id` 加入 bindDraft；确认绑定时如包含建议仓库，写 `audit_log` 作为采纳记录 |
| 确认绑定并创建 Issue | `POST /api/requirements/{id}/bindings`（批量、幂等）；Issue 创建走 outbox **异步**（见 §7.2 与 §10 差异） |
| 人工编辑任务（标题/说明） | `PATCH /api/tasks/{id}`（需求作者/admin；保留原始 `suggested_*`；`done/closed` 409 `TASK_LOCKED`）；写系统评论 + `audit_log(task.update)` + SSE `task.updated`；存在 `issue_state=open` binding 时同事务 outbox `issue.update_requested` 同步 Gitea Issue 标题/正文（见 §7.2.1） |
| 人工新增任务 | `POST /api/requirements/{id}/tasks`（`source=manual,status=draft`，无 AI 建议）；写系统评论 + audit + SSE；随后在任务卡片选仓库并确认绑定 |
| 删除草稿任务 | `DELETE /api/tasks/{id}`（仅 `status=draft` 且无 binding/run/PR；否则 409 `TASK_NOT_DELETABLE`）；二次确认弹窗；系统评论 + audit + SSE `task.updated(removed)` |

**评论区时间线**：
- 需求页时间线 = 需求 scope 评论 + 该需求下所有 task scope 评论，按 `created_at,id` 排序。新增 `GET /api/comments?requirement_id={id}&cursor=&limit=`（聚合查询，见 §6.3）。
- 字段：`comment` + `user`（human/bot 名称、`@bot-xxx`）+ `reply_to_id`（回复引用）+ `run` 摘要（state/phase/step/queue_position/wait_reason，仅占位评论） + `payload`（结构化渲染）。
- 运行中/排队中：不是前端本地状态，而是占位评论 + `agent_run` 真实状态；SSE `comment.created/updated` + `run.updated` 驱动刷新。步骤清单在真实实现中改为「phase 步骤 + 第 N/M 步 + 最新 tool 名」（详见 §3/G4、§10）。
- 快捷指令 / @ 助手列表：`GET /api/assistants`（写权限信息 `/api/me`）按 scope 过滤可用助手。
- 发送评论：`POST /api/comments`（现有）→ 事务内插评论 + 解析指令 + 建 run/占位评论 + outbox + SSE。

### 2.4 PR 列表 `/pulls`

| 字段 | 来源 |
|---|---|
| 标题/编号/仓库 | `pull_request.title/external_number` + `repository.name`（新增 title 等列 G1） |
| headBranch → baseBranch | `pull_request.head_ref/base_ref`（新增列 G1；webhook/轮询刷新） |
| 作者 | `pull_request.author_name` + `author_is_bot` → 展示 bot 标识（如 `bot-dev`），另可带 requester（G1、G38） |
| 最新评审 `approved/changes_requested` 或「未评审」 | `review_result` 最新一条（`DISTINCT ON (pr_id) ORDER BY created_at DESC`）；stale 由 `review.head_sha != pr.head_sha` 计算 |
| 检查徽标（lint 通过 / unit-test 运行中 / 无检查） | `check_run`（当前 `head_sha`）按 status/conclusion 映射；`required_checks` 来自 `repository` 区分「未配置」与「尚无运行」 |
| 状态 open/merged/closed | `pull_request.state` |
| 列表 | `GET /api/pulls?state=&repo_id=&task_id=&cursor=&limit=`；SSE `pull.updated` 触发 invalidate |

### 2.5 PR 详情 `/pulls/:id`

**头部**：`pull_request` 投影（title、external_number、state、head_ref/base_ref、head_sha、author、merge_commit_sha、merged_by/merged_at、source=agent|manual、protected_hits）+ `repository.full_name` + 关联 `task/requirement` + `task_repo_binding.issue_state`（合并后是否 close issue）。`merged_by` 需记录（合并请求者，或 SCM PR merged_by 字段）；`source` 由创建路径写入。

**Diff**：
- 数据源：`GET /api/pulls/{id}/diff` 服务端调 Gitea `GET /repos/{o}/{r}/pulls/{n}.diff`，解析为结构化文件/行，缓存 key `(pr_id, head_sha)` TTL 60s（LRU 内存，最大 2MB/单 PR）。
- 返回统一行 `{t:'ctx|add|del', o, n, x}` + `{path, old_path, status, binary, additions, deletions}`；双栏配对在前端 `buildSideBySideRows`（现有逻辑可复用）。超大 diff 截断并返回 `truncated:true`、文件清单，不返回全部行。
- 受保护路径：服务端用 `repository.protected_paths` 匹配 diff 路径，写入/缓存 `pull_request.protected_hits`；手动 PR 同样计算（不依赖 run artifact）。
- 行内 findings：`GET /api/pulls/{id}` 返回 reviews + findings（或随 diff 返回按文件索引）；orphan findings（不在当前 diff 文件集）按原型同样单列。

**Review / Finding**：
- `reviews[]`：`review_result`（`id, verdict, head_sha, chunked, skipped_files, summary_md, created_at`）+ `findings[]`；最新在前，历史折叠。原型只渲染当前 review；后端提供历史，UI 可折叠。
- finding 字段：severity、file_path、line_start/line_end、body_md、suggestion、status（open/fixing/accepted/resolved/dismissed）、resolved_by/resolved_at、fixed_commit_sha、fix_run_id、review_result_id。
- 评论里 review payload 的 counts/verdict/summary 以 `review_result + findings` 实时聚合为准，不信任 payload 冗余值（payload 仅渲染）。
- 操作：`resolve`、`dismiss`（文档已有，原型未画按钮）、`reopen`（原型有，API 缺，需新增）、**接受建议修复**（原型有，需要全新后端流程，见 §3/G5 与 §7.4）。

**合并门禁卡**：**服务端计算**。`GET /api/pulls/{id}` 返回 `gate:{allowed, reasons[], rows:[{key,state,label,detail,finding_id?}], needs_ack, evaluated_at, source:'projection'}`（只读预览，用投影 + 已缓存 diff/protected_hits）；`POST /api/pulls/{id}/merge` 必须重新计算：实调 `GetPull` 校验 head_sha/mergeable + 重新读 review/blockers/checks + 重新计算 protected_hits + 校验 `protected_ack`/`actor` 权限/`allow_partial_review`，与 `tech §4.8` 一致。前端 disabled/tooltip 只是体验，不可信。
- 门禁行数据来源：actor（session user + role + repo_member）、PR state/mergeable（投影）、review fresh（review_result.head_sha == pr.head_sha）、open blocker count（findings）、required checks（repository.required_checks + check_run 当前 head）、protected_hits + ack、chunked/allow_partial、override（默认关闭）。
- PR 页面初次加载可选调 `POST /api/pulls/{id}/refresh` 或由 60s 轮询兜底；合并时强制 live 校验。

**CI 检查卡**：
- `checks[]` 来自 `check_run`（current head_sha），字段 `{id, name, status, conclusion, run_version, external_id?, url?, updated_at}`；按 `repository.required_checks` 判断未配置/缺失。
- 重跑：人类 + 仓库 write + PR open + 审计；原型一次重跑全部失败项 → 新增 `POST /api/pulls/{id}/checks/rerun`（服务端选当前 head 失败 checks 逐一调 Gitea rerun，返回逐项结果；或前端循环现有单 check 端点，不推荐，部分失败难处理）。`in_progress` 时禁用并服务端 409。
- SSE `check.updated` + 60s 轮询（PR open 期间）刷新。

### 2.6 运行队列 `/runs`

**宿主占用卡**：
- 容量配置：服务端 env（`WB_SANDBOX_CPU_QUOTA`、`WB_SANDBOX_MEM_GB`、`WB_HOST_CPU_RESERVE`、`WB_HOST_MEM_RESERVE_GB`、`WB_SANDBOX_OVERCOMMIT`、`WB_PER_USER_LIMIT`、provider `max_concurrency`）+ worker 探测的宿主 CPU/内存（cgroup-aware），推导 `physical_slots` / `max_concurrent`（现有公式）。
- 动态占用：`slots_used` = `sandbox_slot`（`host_id='default'` 且租约未过期）计数；`sandbox_running` = `agent_run` running 且 needsSandbox；`provider_running` = worker 心跳上报的各 provider inflight（见 §3/G8）；`queued` / `oldest_queue_wait_s` = `agent_run` 聚合；`workspace_disk_used_gb/total_gb` = janitor `statfs` 快照；`workers[]` = `worker_node`（`last_heartbeat_at` 最大者决定在线，>90s 视为失联）；`sandbox_image` = 配置当前默认 tag/digest。
- 接口 `GET /api/host/status`，读 DB 快照 + 聚合，缓存 ≤5s，不调 Docker API。多 worker 时返回列表，在线心跳取最大；provider 列表按 provider 分开（原型单一 provider 显示 0/8 即其中之一）。

**排队表**：
- 数据：`agent_run WHERE status='queued'` + `assistant` + `requester` + subject（requirement/task/PR join）+ `created_at`。
- `queue_position`：服务端用与调度器**同一个**公平排序函数计算（见 §6.1），不落库；SSE `run.updated` 时页面重拉（队列变化会改位次）。
- `wait_reason`：读时推导（见 §6.2）：`user_quota | sandbox_slot | provider_semaphore | worker_busy`（最后一项为补充，见 §3/G18 决议）。
- 取消排队：`POST /api/runs/{id}/cancel`，仅 requester 或 admin；queued 直接 CAS→cancelled + 更新占位评论 + 通知/SSE；若已被 claim 返回 409 并提示改为取消运行中 run（协作式取消）。
- 等待时长前端用 `server_time - queued_at` 1s 计时（不轮询）。

**运行中表**：
- `agent_run WHERE status='running'`：id、assistant/user、kind、subject、phase、`step_count/max_steps_snapshot`（新增列 G4，替代原型 mock 的 7 步清单）、`needs_sandbox`（kind 派生）、worker_id、started_at、heartbeat_at。
- 操作：查看 → subject 链接（需求/PR）与 `/runs/:id` RunDetail；取消运行中 run 走同一 cancel 端点（协作式，publish 后不撤销）。
- 占槽位标记：`kind in ('implement')`（含 fix_findings）占用；decompose/review/diagnose 不占槽位、只占 provider 并发。

**最近结束表**：
- `agent_run WHERE status IN ('succeeded','failed','cancelled') ORDER BY ended_at DESC LIMIT 8`（可传 limit/分页）；展示 status、duration=`ended_at-started_at`、ended_at、subject 链接；SSE `run.updated`。

> 推荐把三张表一次取回：`GET /api/runs?view=board&terminal_limit=8` 返回 `{server_time, queued[], running[], terminal[]}`（一致性快照 + 位次一致）；同时保留 `GET /api/runs?status=&scope=&limit=` 供其他页面/轮询使用。`GET /api/runs/{id}` 为 RunDetail（steps/artifacts/token/error/retry 信息）。

### 2.7 仓库页 `/repos`

| 字段 | 来源 |
|---|---|
| name/fullName/desc/language | `repository`（周期 5min + 手动 sync 自 Gitea） |
| clone URL | 由 `scm_instance.ssh_base` + `full_name` 拼接（服务端返回 `clone_url`；不存库） |
| defaultBranch / requiredChecks / protectedPaths | `repository` 配置（admin 可改，Gitea 分支保护同步校验） |
| branches | Gitea `ListBranches`（服务端 adapter，按 repo 缓存 30–60s；repo 页需要全部 repo 分支时服务端并发拉取并缓存，避免 N+1 浏览器请求） |
| Pull Requests | `pull_request WHERE repository_id=?`（投影），按状态/创建倒序 |
| 从分支创建 PR 弹窗 | `branches`（排除 default）+ 任务下拉（新增 `GET /api/tasks?compact=1`）+ `POST /api/repos/{id}/pull-requests`（task_id 可选；同步调 CreatePR，补偿幂等 `FindPullByBranch`；写投影 + audit + SSE `pull.updated`） |
| 复制 clone 命令 | 前端 clipboard；URL 来自 API |

> 建议 repo 列表聚合：`GET /api/repos?include=branches,prs` 返回带 60s 缓存的分支和每个 repo 最近 PR（小列表）；仍保留 `GET /api/repos/{id}/branches`、`GET /api/repos/{id}/pulls` 单资源端点。

### 2.8 助手与 Skill `/assistants`

- 卡片：`assistant`（name、`gitea_username`、provider_ref、model、supports_vision、allowed_tools、system_prompt、max_steps）+ `assistant_skill` → `skill` + 当前 `skill_version`。`GET /api/assistants` 一次返回，含 `can_edit:boolean`（来自 `/api/me` role）。
- 编辑配置：`PATCH /api/assistants/{id}`（admin）；只允许 provider/model/system_prompt/supports_vision/enabled/max_steps 等白名单字段；`allowed_tools` 服务端固定（原型展示只读）；校验 provider 存在、model 属于该 provider 配置列表；返回 409 处理并发覆盖（加 `updated_at` 条件或 version）。
- Provider 下拉：新增 `GET /api/providers`（或包含在 assistants 响应 `providers_meta`）：`{id, name, models[], max_concurrency, configured}`，绝不返回 API key。
- Skill：列表/新建/编辑 → `POST /api/skills`、`POST /api/skills/{id}/versions`（admin）；请求体 JSON `{name, applies_to, content_md}`（MD 文件由前端读取文本，也可 multipart 上传，服务端统一校验 UTF-8、仅 `.md`、≤32KB）；写新 `skill_version` 并更新 `assistant_skill` 绑定；run 固定在创建时引用的版本。事务 + 审计，`SELECT ... FOR UPDATE` 或版本号防并发写。

### 2.9 通知 `/notifications`

- `GET /api/notifications?cursor=&limit=&unread_only=` 返回 `{items:[{id, kind, title/text, route, read_at, created_at, payload}], unread_count, next_cursor}`。
- `notification.payload` 存 `{text, route, level?, meta?}`（`route` 只允许站内相对路径，如 `/pulls/pr-24`、`/requirements/req-1`；服务端生成、前端不拼 URL）。kind 统一枚举：`run_finished|review_blocker|ci_result|pr_merged|protected_hits|publish_retryable|system`；原型 `run/ci/review/merge/system` 由 kind 映射标签。
- `POST /api/notifications/{id}/read`、`POST /api/notifications/read-all`（幂等）；点击项：先 read 再按 `payload.route` 路由。
- SSE `notification.created` 推送给目标 user；侧栏未读数更新。列表索引 `(user_id, created_at DESC)`，保留 30 天。

### 2.10 SSH Key `/ssh-keys`

- `GET /api/me/ssh-keys`：`user_ssh_key`（id、title、public_key、fingerprint、gitea_key_id、created_at）；仅当前用户。
- `POST /api/me/ssh-keys`：`{title, public_key}`；服务端 `ssh.ParseAuthorizedKey` 校验 OpenSSH 公钥、fingerprint 去重、长度/标题校验；调 Gitea Admin API `POST /api/v1/admin/users/{username}/keys`（服务端 admin token）→ 成功写本地行（`gitea_key_id`）；若本地写失败尝试补偿删除远端 key；写审计。最小化错误：非法格式 400、重复 409、Gitea 5xx 502 并提示重试（不落本地半成品）。
- `DELETE /api/me/ssh-keys/{id}`：调 Gitea `DELETE .../keys/{gitea_key_id}`（404 视为成功）→ 删本地 → 审计。
- 示例 clone 地址：响应带 `clone_example`（`ssh_base` + 该用户可见的第一个仓库）或由 `/api/repos` 前端取第一个；Gitea key 编号展示 `Gitea key #{gitea_key_id}`。

### 2.11 弹窗 / 表单动作 → 接口

| 原型动作 | 接口 |
|---|---|
| 新建需求（含附件） | `POST /api/requirements`（multipart：title、body_md、files[]）或 JSON+`POST /api/requirements/{id}/attachments` |
| 仓库选择器（搜索） | `GET /api/repos?query=&limit=20`（服务端过滤 name/full_name/description/language） |
| 确认绑定并创建 Issue | `POST /api/requirements/{id}/bindings`（批量、幂等、异步 Issue） |
| 人工新增任务 / 编辑任务 / 删除草稿 | `POST /api/requirements/{id}/tasks` / `PATCH /api/tasks/{id}` / `DELETE /api/tasks/{id}`（见 §5.3、§7.2.1） |
| 派发开发助手 | `POST /api/tasks/{id}/runs`（body `{repository_id, comment?}`；或 task scope 评论+解析器，二选一，建议端点封装） |
| @评审 / @运维快捷按钮 | `POST /api/comments`（pull_request scope，body 文本触发解析） |
| 接受审查建议修复（accept） | `POST /api/pulls/{id}/fix-findings`（新，见 §7.4） |
| 标记已解决 / 重新打开 / 忽略 | `POST /api/findings/{id}/resolve` / `reopen`（新）/ `dismiss` |
| 合并 PR | `POST /api/pulls/{id}/merge`（body `{protected_ack, override_review?, override_reason?}`） |
| 重跑失败检查 | `POST /api/pulls/{id}/checks/rerun`（新批量端点） |
| 从分支创建 PR | `POST /api/repos/{id}/pull-requests`（`{head_branch, task_id?}`） |
| 助手配置 / Skill 保存 | `PATCH /api/assistants/{id}` / `POST /api/skills/{id}/versions` |
| SSH 关联/移除 | `POST/DELETE /api/me/ssh-keys` |
| 通知已读/全部已读/打开 | `POST /api/notifications/{id}/read`、`read-all` |
| 取消排队 | `POST /api/runs/{id}/cancel` |

---

## 3. 缺口清单与定稿决策（关键）

| # | 缺口/冲突 | 现状 | 定稿决策 |
|---|---|---|---|
| G1 | `pull_request` 投影缺展示字段 | schema 只有 number/head/base sha/state/mergeable/merge_commit_sha 等；原型要 title、head/base ref、author、merged_by、source、protected hits | 增列（§4）：`title, body_md?, head_ref, base_ref, author_name, author_is_bot, merged_by, merged_at, source[agent|manual], created_at, protected_hits jsonb`；webhook/轮询/CreatePR 回填；diff stats 实时算不存 |
| G2 | 草稿任务的 AI 建议未落库 | 建议只在拆解评论 payload；页面刷新后任务卡片需要 suggestion | `task` 增 `suggested_repo_id, suggested_score, suggested_reason, suggestion_meta jsonb, source_run_id, source_seq`（`task_source_seq_uniq` 防拆解 publish 重放重复建任务）；拆解 publish 创建草稿任务时写入；建议采纳在确认绑定时记 audit |
| G3 | `task_repo_binding` 无 issue 状态 | `issue_state` 只存在于原型；任务派生/合并关闭 issue 都需要 | 增 `issue_state[creating|open|closed|failed]`, `issue_created_at`, `issue_sync_error`；Issue 创建走 outbox 异步，SSE `task.updated`/`binding.updated`；UI 增加"创建中"态（原型差异，见 §10） |
| G4 | `agent_run` 缺 `created_at`、PR 关联、步骤进度 | 排队排序/耗时需 created_at；review/diagnose/fix 需本地 PR 关联；原型步骤数是 mock | 增 `created_at timestamptz not null default now()`（排队/等待时间基准）、`pull_request_id uuid`（FK，review/diagnose/fix）、`step_count int default 0`、`max_steps_snapshot int`、`mode[normal|continue_pr|fix_findings]`；进度展示 `step_count/max_steps_snapshot` + 最新 `run_step` tool 名；`run_step` 保留完整轨迹供 RunDetail |
| G5 | 接受审查建议修复（accept-fix）无后端流程 | 原型有"选中 finding 建议→开发助手在当前 PR 分支追加提交→findings accepted/fixing"；现文档只有人类 resolve/dismiss | 新增 `POST /api/pulls/{id}/fix-findings`：校验人类+write、PR open、review fresh、findings open 且有 suggestion；事务建 trigger 评论 + `agent_run(kind=implement, mode=fix_findings, pull_request_id, fix_finding_ids)` + 占位评论 + findings→fixing；worker 以 PR head 为 base、push 同分支 fast-forward（不建新 PR、不改 base）、回填 `fixed_commit_sha`、findings→accepted、更新投影 head_sha → 旧 review 自动 stale（**不会自动复审**）；失败/取消 findings 回 open；唯一约束防同 PR 多 fix run（见 §4 索引） |
| G6 | `finding` 缺审计/修复字段与状态 | schema status 只有 open/resolved/dismissed；无 resolved_by/fix 字段 | 增 `resolved_by, resolved_at, resolution_note, accepted_by, accepted_at, fix_run_id, fixed_commit_sha`；status 扩展 `fixing|accepted`；新增 `reopen` 端点；resolve/reopen 仅 fresh review 且人类 write；`comment_id` 允许为空（行内 finding 不强制影子评论），SCM 行内评论 ID 可放 `external_comment_id` |
| G7 | `attachment` 无解析状态 | 原型显示「已抽取文本/vision 输入」；API 需要解析进度 | 增 `parse_status[pending|parsing|ready|failed|skipped], parse_error, parsed_at, mime_type, sha256`；上传后 outbox `attachment.parse_requested` → worker 解析容器；SSE `attachment.updated`；图片 `parse_status=skipped`，前端按需求助手 `supports_vision` 展示「vision 输入/不支持图片」 |
| G8 | worker/host 运行时数据无存储 | `/api/host/status` 需要心跳、provider 并发、磁盘；worker 内存/进程态不在 DB | 新增 `worker_node`（id、host_id、version、started_at、last_heartbeat_at、local_running、provider_inflight jsonb）与 `host_status_snapshot`（host_id PK、capacity JSON 或列、workspace_disk_used_gb/total_gb、sandbox_image、updated_at）；worker 15s 心跳 upsert，janitor 30s 写磁盘快照；HTTP 读 DB；`provider_running` 按在线 worker 的 `provider_inflight` 聚合 |
| G9 | 评论缺回复引用/外部来源 | 原型有 replyTo 引用条与「已由 X 回复」；webhook 外部评论需去重字段 | `comment` 增 `reply_to_id uuid`（同 scope 约束，服务端校验）、`source[workbench|gitea]`, `external_comment_id`（唯一部分索引）；AI 回复的 reply_to 在创建占位评论时写入；system 评论 author_id 可空 |
| G10 | 需求页时间线跨 scope | 原型把开发 run 评论挂在 requirement scope；设计模型派发用 task scope | 派发评论落 `task` scope（符合 design），需求页用聚合查询合并 requirement + 子 task 评论；评论 POST 返回所属 `requirement_id`，SSE 事件携带以便该页刷新 |
| G11 | 任务/需求"完成"语义不一致 | 原型要求页一张 PR 即显示任务已完成；design task 为 in_review，合并后才 done | 后端返回 canonical `task.status` + `requirement_stage`；需求页进度到「提交 PR」显示阶段完成，任务卡片/PR 页展示评审/合并状态；不在 DB 里混合两套状态 |
| G12 | 门禁与 protected_hits 来源 | 原型前端 computeGate；design 服务端门禁但 protected_hits 仅提"实时计算" | `GET /api/pulls/{id}` 返回服务端 gate 预览（投影 + 缓存的 diff protected_hits）；`POST merge` 必须 live 重算；`pull_request.protected_hits` 随 head/refresh 更新；手动 PR 同样计算 |
| G13 | 检查卡误判"未配置" | 原型按 `checks.length===0` 判断；实际应由 `repository.required_checks` 决定 | API 返回 `repository.required_checks` 与当前 head checks；`未配置`（required_checks 空）≠`等待运行`（有配置但 check_run 未到）；重跑改为批量端点 `POST /api/pulls/{id}/checks/rerun` |
| G14 | 侧栏计数/首屏多次请求 | 无 summary API | 新增 `GET /api/summary`（me + 计数 + server_time + provider_mode）；所有页面共享 session/me Query |
| G15 | provider 列表与助手保存并发 | 编辑弹窗 provider 列表硬编码；无并发保护 | 新增 `GET /api/providers`；assistant/skill 写加版本/updated_at 条件防覆盖；`allowed_tools` 不允许前端修改；审计 |
| G16 | repo 分支 N+1 / 建 PR 入口 | 原型 repo 卡片直接列 branches；设计只有 task 维度 create PR | `GET /api/repos?include=branches,prs`（服务端 30–60s 缓存合并，分支拉 Gitea `ListBranches`）；`POST /api/repos/{id}/pull-requests`（task_id 可选）；`GET /api/tasks?compact=1` 供任务下拉；CreatePR 同步 + `FindPullByBranch` 补偿幂等 |
| G17 | `review_result` 缺摘要字段、finding 适配 | 原型评审摘要来自 payload；列表/详情需稳定展示 | `review_result` 增 `summary_md text`；finding 按 `review_result_id` 分组；老 review 保留为历史（折叠）；`counts` 由 findings 聚合查询得到 |
| G18 | 调度/等待原因契约冲突 | §4.7 伪代码先要求 `slotAvailable(host)` 才 claim，会饿死不占沙箱的 review/decompose；per-user 限制 3 vs 槽位 5 冲突；wait_reason 缺 worker 本地容量 | 定稿：**资源感知调度**——每轮按公平顺序扫描 queued，选首个满足 `per_user_running < limit`、needsSandbox 时 `slot<max`、provider permit 可用、`localRunning<worker_max_local` 的 run；provider permit 在 claim 前 TryAcquire（释放于 run 结束）；`wait_reason` 四值含 `worker_busy`；per-user 统一为"同时 running 上限"（默认 3，可配），排队允许但等待；全局 queued 上限 200 创建时拒绝；详见 §6.1/6.2 |
| G19 | 通知/SSH/评论缺少量字段与端点 | notification 无 text/route 列；SSH 无 title；缺 comment 聚合、requirements 批量绑定、findings reopen、fix-findings、providers、summary 等 | 见 §4 DDL 与 §5 API；通知文本/路由放 `payload`（服务端生成，白名单相对路径）；SSH 增 title；补齐端点 |
| G20 | 原型 mock 组件与真实差异 | `模拟排队负载`、MockProvider、步骤动画、同步 issue number | 演示开关仅原型；真实由 worker/provider 驱动；前端需按 §10 差异表调整文案与状态展示 |
| G21 | 拆解任务只能确认、不能人工修改（后续补充需求） | 原型任务卡片原仅支持采纳建议与选择仓库；`task` 表无 `summary/source/edited_*` | 人类（需求作者/admin）可编辑标题/说明（`PATCH /api/tasks/{id}`）、手动新增（`POST /api/requirements/{id}/tasks`，`source=manual,status=draft`）、删除无绑定草稿（`DELETE /api/tasks/{id}`，否则 409 `TASK_NOT_DELETABLE`）；`done/closed` 编辑 409 `TASK_LOCKED`；保留原始 `suggested_*`；已绑定 open Issue 编辑投递 outbox `issue.update_requested` 同步 Gitea Issue 标题/正文；系统评论 + `audit_log(task.create/update/delete、issue.update)` + SSE `task.updated`；拆解评论草稿区按 live 任务字段渲染并显示「人工已修改/人工新增」、过滤已删除草稿；详见 §2.3、§5.3、§7.2.1、§9 |

---

## 4. 数据库增补（PostgreSQL）

> 以下为对 `design.md §3` 的增量；已有字段不重复。类型/枚举风格与现文档保持一致（text + CHECK）。

```sql
-- G1 投影补全展示字段
ALTER TABLE pull_request
  ADD COLUMN title text NOT NULL DEFAULT '',
  ADD COLUMN body_md text,
  ADD COLUMN head_ref text NOT NULL DEFAULT '',
  ADD COLUMN base_ref text NOT NULL DEFAULT '',
  ADD COLUMN author_name text NOT NULL DEFAULT '',
  ADD COLUMN author_is_bot bool NOT NULL DEFAULT false,
  ADD COLUMN merged_by text,
  ADD COLUMN merged_at timestamptz,
  ADD COLUMN source text NOT NULL DEFAULT 'agent' CHECK (source IN ('agent','manual')),
  ADD COLUMN created_at timestamptz NOT NULL DEFAULT now(),
  ADD COLUMN protected_hits jsonb NOT NULL DEFAULT '[]'::jsonb;

-- G2 拆解建议持久化
ALTER TABLE task
 ADD COLUMN summary text,
 ADD COLUMN source text NOT NULL DEFAULT 'ai' CHECK (source IN ('ai','manual')),
 ADD COLUMN edited_by uuid REFERENCES "user"(id),
 ADD COLUMN edited_at timestamptz,
 ADD COLUMN suggested_repo_id uuid REFERENCES repository(id),
 ADD COLUMN suggested_score numeric(4,3),
 ADD COLUMN suggested_reason text,
 ADD COLUMN suggestion_meta jsonb,
 ADD COLUMN source_run_id uuid REFERENCES agent_run(id),
 ADD COLUMN source_seq int;
-- G2 拆解 publish 幂等：同 run 重放不重复创建草稿任务
CREATE UNIQUE INDEX task_source_seq_uniq ON task (source_run_id, source_seq)
  WHERE source_run_id IS NOT NULL;

-- G3 Issue 创建/关闭状态
ALTER TABLE task_repo_binding
  ADD COLUMN issue_state text NOT NULL DEFAULT 'creating'
    CHECK (issue_state IN ('creating','open','closed','failed')),
  ADD COLUMN issue_created_at timestamptz,
  ADD COLUMN issue_sync_error text,
  ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

-- G7 附件解析状态
ALTER TABLE attachment
  ADD COLUMN parse_status text NOT NULL DEFAULT 'pending'
    CHECK (parse_status IN ('pending','parsing','ready','failed','skipped')),
  ADD COLUMN parse_error text,
  ADD COLUMN parsed_at timestamptz,
  ADD COLUMN mime_type text,
  ADD COLUMN sha256 text;

-- G4 agent_run 扩展
ALTER TABLE agent_run
  ADD COLUMN created_at timestamptz NOT NULL DEFAULT now(),
  ADD COLUMN pull_request_id uuid REFERENCES pull_request(id),
  ADD COLUMN parent_run_id uuid REFERENCES agent_run(id),
  ADD COLUMN step_count int NOT NULL DEFAULT 0,
  ADD COLUMN max_steps_snapshot int,
  ADD COLUMN mode text NOT NULL DEFAULT 'normal'
    CHECK (mode IN ('normal','continue_pr','fix_findings'));

CREATE INDEX agent_run_host_status_idx ON agent_run (status, kind, ended_at DESC);
CREATE INDEX agent_run_subject_idx ON agent_run (requirement_id, task_id, pull_request_id);
-- 同 PR 同时仅一个活跃 implement run（覆盖 manual PR / fix_findings）
CREATE UNIQUE INDEX agent_run_active_pr_impl_uniq ON agent_run (pull_request_id)
  WHERE kind = 'implement' AND pull_request_id IS NOT NULL
    AND status IN ('queued','running');

-- G5/G6 finding 修复/解决审计字段
ALTER TABLE finding
  ADD COLUMN fix_run_id uuid REFERENCES agent_run(id),
  ADD COLUMN fixed_commit_sha text,
  ADD COLUMN accepted_by uuid REFERENCES "user"(id),
  ADD COLUMN accepted_at timestamptz,
  ADD COLUMN resolved_by uuid REFERENCES "user"(id),
  ADD COLUMN resolved_at timestamptz,
  ADD COLUMN resolution_note text,
  ADD COLUMN external_comment_id text;
-- status 取值扩展为 open|fixing|accepted|resolved|dismissed（应用层 CHECK 或迁移重建约束）
-- comment_id 允许 NULL（行内 finding 非必须影子评论）

-- G17 review 摘要
ALTER TABLE review_result ADD COLUMN summary_md text;

-- G9 评论回复/外部来源
ALTER TABLE comment
  ADD COLUMN reply_to_id uuid REFERENCES comment(id),
  ADD COLUMN source text NOT NULL DEFAULT 'workbench' CHECK (source IN ('workbench','gitea')),
  ADD COLUMN external_comment_id text;
CREATE INDEX comment_reply_idx ON comment (reply_to_id) WHERE reply_to_id IS NOT NULL;
CREATE UNIQUE INDEX comment_external_uniq ON comment (source, external_comment_id)
  WHERE external_comment_id IS NOT NULL;
CREATE INDEX comment_requirement_timeline_idx ON comment (scope_type, scope_id, created_at, id);

-- G19 通知/SSH
CREATE INDEX notification_user_created_idx ON notification (user_id, created_at DESC);
ALTER TABLE user_ssh_key ADD COLUMN title text NOT NULL DEFAULT '';

-- G8 worker 心跳与宿主快照
CREATE TABLE worker_node (
  id text PRIMARY KEY,                     -- worker_id
  host_id text NOT NULL DEFAULT 'default',
  version text,
  started_at timestamptz NOT NULL DEFAULT now(),
  last_heartbeat_at timestamptz NOT NULL,
  local_running int NOT NULL DEFAULT 0,
  provider_inflight jsonb NOT NULL DEFAULT '{}'::jsonb  -- {"deepseek": 3, "anthropic": 1}
);

CREATE TABLE host_status_snapshot (
  host_id text PRIMARY KEY,
  cpu_cores int NOT NULL,
  mem_gb int NOT NULL,
  cpu_reserve int NOT NULL,
  mem_reserve_gb int NOT NULL,
  cpu_quota numeric(4,2) NOT NULL,
  mem_per_sandbox_gb int NOT NULL,
  overcommit int NOT NULL,
  per_user_limit int NOT NULL,
  workspace_disk_used_gb numeric(10,2),
  workspace_disk_total_gb numeric(10,2),
  sandbox_image text,
  sandbox_image_digest text,
  updated_at timestamptz NOT NULL DEFAULT now()
);
```

说明：
- `worker_node` 用 upsert 心跳（15s）；worker 失联不删除，查询按 `last_heartbeat_at > now()-90s` 过滤。
- `host_status_snapshot` 由 worker 启动写入容量配置，janitor 每 30s 刷新磁盘与镜像 digest；`slots_used`、`queued` 等每次查询从 `sandbox_slot` / `agent_run` 聚合（保证新鲜）。
- `comment.reply_to_id` 服务端校验同 `scope_type/scope_id`；历史数据为空兼容。

---

## 5. API 契约（按页面）

通用约定：
- 认证：`/api/auth/*` 之外接口需 `wb_session` HttpOnly 会话 Cookie（登录页 `POST /api/auth/login` 以 Gitea 网址+用户名+密码经 `/api/v1/user` Basic Auth 验证后创建）；非 GET 需 `X-CSRF-Token`（登录响应与 `GET /api/summary` 下发）；角色/仓库权限在服务端校验。
- 响应：时间 `RFC3339`（UTC）；错误 `{code, message, details}`；列表 `cursor` 分页；关键 POST 支持 `Idempotency-Key`。
- 所有页面响应可选带 `server_time`（或 `/api/summary` 返回），前端 1s 计时锚定服务端时间。
- SSE 事件信封 `{id, type, ts, data}`；断线重连后前端按当前路由 invalidate 全量 Query。

### 5.1 壳层 / 登录

```
POST /api/auth/login {gitea_url, username, password}
-> 200 {me, gitea_url, demo_fallback, csrf_token, expires_at}
   + Set-Cookie: wb_session=<随机 token>; HttpOnly; SameSite=Lax; Path=/(HTTPS 时 Secure)
-- 本地账号(password_hash 非空)校验 PBKDF2 哈希 -> auth_method=local; 否则 Gitea Basic Auth /api/v1/user
-- Gitea 不可达且 WB_ALLOW_DEV_FALLBACK!=0 时 demo_fallback=true; Gitea 401/403 -> 401 GITEA_AUTH_FAILED; 不可达且禁用兜底 -> 502 GITEA_UNREACHABLE
POST /api/auth/register {gitea_url, username, email, display_name?, password}
-> 201 {me, gitea_url, gitea_linked, local_only, demo_fallback, csrf_token, expires_at}
   + Set-Cookie: wb_session=<随机 token>; HttpOnly; SameSite=Lax; Path=/(HTTPS 时 Secure)
-- 创建本地 users 行(PBKDF2-SHA256 哈希,不保存明文);若配置 WB_GITEA_ADMIN_TOKEN 则 POST {gitea_url}/api/v1/admin/users 同步创建 Gitea 用户:
-- 2xx -> gitea_linked=true; 401/403 -> 502 GITEA_ADMIN_TOKEN_INVALID; 409/422 -> 409 GITEA_USER_EXISTS; 400 -> 400 GITEA_USER_CREATE_FAILED
-- 未配置 Token -> local_only=true; Gitea 不可达且兜底开启 -> local_only=true,demo_fallback=true; 用户名重复 -> 409 USERNAME_TAKEN
POST /api/auth/logout -> 204 (删除会话 + 清 Cookie)
GET /api/auth/login -> 302 /login(兼容旧链接)
GET /api/me -> {id, username, display_name, role, type, auth_method, gitea_url?, avatar_color?}
GET /api/summary -> {
  me: {...},
  open_pr_count, active_run_count, queued_run_count, unread_notifications,
  provider_mode: "mock"|"live",
  server_time: "2026-12-30T...",
  csrf_token: "..."               // 与当前 session 绑定;SPA 非 GET 请求带 X-CSRF-Token
}
```

### 5.2 需求与附件

```
GET /api/requirements?cursor=&limit=&q=
  -> {items:[{id,title,excerpt,status,author:{id,name},created_at,
              counts:{tasks,prs,comments}}], next_cursor}

GET /api/requirements/{id}
  -> {
    requirement:{id,title,body_md,status,author:{id,name},created_at},
    attachments:[{id,kind,filename,size_bytes,parse_status,parse_error,mime_type}],
    progress:{total,submitted_pr,done,counts:{draft,open,in_progress,in_review,done,closed}},
    tasks:[{
      id,title,summary,body_md,status,requirement_stage,
      source:"ai"|"manual", edited_by:{id,name}|null, edited_at,
      suggestion:{repo_id,score,reason}|null,
      bindings:[{id,repository:{id,name,full_name,language},issue_state,issue_number,
                 active_run:{id,status}|null, open_pr:{id,number}|null}]
    }]
  }

POST /api/requirements   (multipart: title, body_md, files[])
  或 JSON {title, body_md} + POST /api/requirements/{id}/attachments (multipart file)
  -> 201 {requirement, attachments}   -- 附件 parse_status=pending，SSE attachment.updated 更新

GET /api/attachments/{id}   -- 鉴权后返回原始文件（LocalFS 流）；图片可内联预览
```

### 5.3 任务、绑定、派发、评论、finding

```
POST /api/requirements/{id}/tasks        -- 人工新增任务（source=manual,status=draft）
  body: {title, summary?, body_md?}
  -> 201 {task:{id,title,summary,source:"manual",status:"draft",suggested_repo:null,...}}
  -- 人类(需求作者/admin);写系统评论 + audit(task.create) + SSE task.updated

PATCH /api/tasks/{id}                    -- 人类编辑任务标题/说明
  body: {title?, summary?, body_md?}     -- title 非空≤120, summary≤500, body_md≤20000 字符
  -> 200 {task, comment, sync:{issue_update_queued:boolean, binding_ids:[]}}
  -- 保留 AI 原始 suggested_repo_id/score/reason/suggestion_meta;置 edited_by/edited_at/human_edited;
     写系统评论 + audit(task.update) + SSE task.updated;
     若存在 issue_state=open 的 binding -> 同事务写 outbox(issue.update_requested) 同步 Gitea Issue 标题/正文
  -- 409 TASK_LOCKED(task.status in done|closed)

DELETE /api/tasks/{id}                   -- 删除草稿任务(幂等/严格)
  -> 204 / 409 TASK_NOT_DELETABLE
  -- 仅 status=draft 且无 binding / 无 run(含历史 meta.task_id) / 无 PR;系统评论 + audit(task.delete) + SSE task.updated(removed)

POST /api/requirements/{id}/bindings     -- 批量确认绑定（幂等）
  body: {items:[{task_id, repository_ids:[...]}]}
  -> 202 {created:[{id,task_id,repository_id,issue_state:"creating"}]}
  -- 每个新 binding 插 outbox(issue.create)；worker/dispatcher 调 Gitea CreateIssue 后更新
     issue_state=open, issue_number, issue_external_id，SSE binding.updated/task.updated
  -- 已存在的 (task_id, repo_id) 幂等返回原 binding；单事务写本地 + outbox + 系统评论

POST /api/tasks/{id}/runs                -- 派发开发（封装评论+解析+run，幂等）
  body: {repository_id, comment?:string, idempotency_key?}
  -> 202 {run:{id,status:"queued|running"}, comment:{...占位}, trigger_comment:{...}}
  409: {code:"ACTIVE_RUN_EXISTS"|"OPEN_PR_EXISTS"|"ISSUE_CLOSED", details:{...}}
  -- 规则：binding issue_state='open'；无活跃 implement run；若已有 open PR 返回 409
     （需走 PR 页 accept-fix 或显式 continue_pr 的评论路径）
  -- trigger 评论写入 task scope；SSE 评论聚合事件带 requirement_id

POST /api/comments
  body: {scope_type:"requirement|task|pull_request", scope_id, body_md, reply_to_id?}
  -> 201 {comment, run?:{id,status}, requirement_id?}
  -- 解析 @ 指令：触发 run 时返回占位评论；重复指令命中唯一索引返回已有 run（200）
  -- 评审/运维快捷按钮 = pull_request scope 评论文本

GET /api/comments?requirement_id={id}&before={oldest_comment_id}&limit=200 -> {items, next_cursor, has_more, total, activity_count}
GET /api/comments?requirement_id={id}&after={newest_comment_id}&limit=500 -> {items, newer_cursor, has_more_newer, total, activity_count}
GET /api/comments?scope_type=&scope_id=&before=&after=&limit=
  -> {items:[Comment], next_cursor, has_more, newer_cursor, has_more_newer, total, activity_count}
  Comment: {
    id, scope_type, scope_id, reply_to_id,
    author:{id?,name,type:"human|bot|system",bot_username?,assistant_kind?},
    body_md, payload, created_at, updated_at,
    run?:{id,kind,status,phase,step_index,step_total,queue_position?,wait_reason?,error?}
  }

POST /api/findings/{id}/resolve    {reason?} -> 200 {finding, comment}   -- 人类 write；fresh review；审计
POST /api/findings/{id}/dismiss    {reason?} -> 200 {finding, comment}
POST /api/findings/{id}/reopen     {reason?} -> 200 {finding, comment}   -- 新；resolved/dismissed -> open
  -- fixing/accepted 状态 409；stale review 的 finding 409/fresh 检查
```

### 5.4 PR

```
GET /api/pulls?state=&repo_id=&task_id=&cursor=&limit=
  -> {items:[{
    id,number,title,repository:{id,name,full_name},task_id,
    head_ref,base_ref,head_sha,author:{name,is_bot},state,source,
    review:{verdict,head_sha,stale}|null,
    checks:[{id,name,status,conclusion,run_version}],
    created_at
  }], next_cursor}

GET /api/pulls/{id}
  -> {
    pull:{
      id,number,title,body_md,state,source,mergeable,base_stale,
      repository:{id,name,full_name,language},
      task:{id,title,requirement_id,requirement_title}|null,
      head_ref,base_ref,head_sha,base_sha,
      author:{name,is_bot},merged_by,merged_at,merge_commit_sha,
      created_at, protected_hits:[...], protected_ack_required:bool,
      diff_stats:{additions,deletions,files}
    },
    reviews:[{
      id,verdict,head_sha,chunked,skipped_files,summary_md,created_at,
      counts:{blocker,major,minor,nit},
      findings:[{id,severity,file_path,line_start,line_end,body_md,suggestion,
                 status,resolved_by,resolved_at,fix_run_id,fixed_commit_sha}]
    }],
    latest_review_id,
    gate:{allowed,reasons:[...],needs_ack,rows:[{key,state,label,detail,finding_id?}],
          evaluated_at, source:"projection"},
    checks:[{id,name,status,conclusion,run_version,external_id,url,updated_at}],
    required_checks:[...],
    comment_count
  }

GET /api/pulls/{id}/diff
  -> {head_sha,truncated:bool,files:[{
        path,old_path,status:"added|modified|deleted|renamed",binary,
        additions,deletions,
        lines:[{t:"ctx|add|del", o:int|null, n:int|null, x:string}]
      }]}
  -- 缓存 (pr_id, head_sha) 60s；超限截断并返回文件清单

POST /api/pulls/{id}/refresh       -- 立即 GetPull + Checks 刷新投影（手动刷新）
POST /api/pulls/{id}/merge
  body: {protected_ack?:bool, override_review?:bool, override_reason?:string, idempotency_key?}
  -> 200 {pull:{...}, gate:{...}, task_updates:[...]}
  409 {code:"GATE_REJECTED", details:{reasons:[...]}} / 403 / 400
  -- 服务端 live 重算（SCM head/mergeable + 投影 + diff protected_hits + checks+ack+权限）；
     成功后 CloseIssue、task 派生、通知、audit、SSE

POST /api/pulls/{id}/fix-findings          -- 接受审查建议修复（新增）
  body: {finding_ids:[...], idempotency_key?}
  -> 202 {run:{id,status}, trigger_comment, findings:[{id,status:"fixing"}]}
  409 ACTIVE_RUN_EXISTS / REVIEW_STALE / PR_NOT_OPEN；403（非人类/无 write）

POST /api/pulls/{id}/checks/rerun          -- 重跑当前 head 失败检查（新增批量）
  -> 202 {checks:[{id,name,run_version,status:"queued"}]}
  409 CHECK_RUNNING / PR_NOT_OPEN；403；audit

POST /api/repos/{id}/pull-requests          -- 人类从分支创建 PR（新 repo 维度入口）
  body: {head_branch, task_id?:string}
  -> 201 {pull:{...}}   -- 同步 CreatePR；失败补偿 FindPullByBranch 幂等
```

### 5.5 运行队列 / 宿主

```
GET /api/runs?view=board&terminal_limit=8&scope=all|mine
  -> {
    server_time,
    queued:[{
      id, assistant:{key,name}, kind, mode,
      subject:{type:"requirement|task|pull_request", id, label, href},
      requester:{id,name}, wait_reason:"user_quota|sandbox_slot|provider_semaphore|worker_busy",
      queue_position, queued_at, waited_seconds
    }],
    running:[{
      id, assistant, kind, mode, subject, requester,
      phase:"prepare|execute|publish|finalize",
      step_index, step_total, latest_step,          -- step_index=step_count
      needs_sandbox:bool, worker_id, started_at, elapsed_seconds, heartbeat_at
    }],
    terminal:[{
      id, assistant, kind, subject, requester,
      status:"succeeded|failed|cancelled", started_at, ended_at, duration_seconds,
      failed_phase?, retryable?
    }]
  }

GET /api/runs/{id} -> run detail（steps[]、artifacts、tokens、error、retryable、failed_phase、关联评论/PR）
POST /api/runs/{id}/cancel   -> 202 {run}  -- queued 直接取消；running 协作取消；requester 或 admin
POST /api/runs/{id}/retry / retry-publish

GET /api/host/status
  -> {
    host_id:"default", name:"sandbox-host-01",
    online:bool, heartbeat_at, workers:[{id,version,last_heartbeat_at,online}],
    capacity:{
      cpu_cores,mem_gb,cpu_reserve,mem_reserve_gb,cpu_quota,mem_per_sandbox_gb,
      overcommit,physical_slots,max_concurrent,per_user_limit,
      workspace_disk_total_gb,sandbox_image,sandbox_image_digest
    },
    usage:{
      slots_used,sandbox_running,provider_running,queued,oldest_queue_wait_s,
      workspace_disk_used_gb
    },
    providers:[{name,inflight,max_concurrency}],
    server_time
  }
```

### 5.6 仓库、助手、Skill、通知、SSH

```
GET /api/repos?include=branches,prs&query=&cursor=&limit=
  -> {items:[{
    id,name,full_name,description,language,clone_url,default_branch,
    required_checks,protected_paths,branches?:[{name,is_default,protected}],
    prs?:[{id,number,title,state}]
  }]}

GET /api/repos/{id}/branches   -- Gitea ListBranches，缓存 30-60s
GET /api/repos/{id}/clone-url  -- {clone_url, ssh_base}
GET /api/tasks?compact=1&repo_id=  -> {items:[{id,title,requirement_id,requirement_title}]}

GET /api/assistants
  -> {items:[{id,key,name,bot_username,provider_ref,model,supports_vision,
              system_prompt,allowed_tools,max_steps,enabled,can_edit,
              skills:[{id,name,applies_to,version,content_md?}]}],
      providers:[{id,name,models,max_concurrency,configured}]}
PATCH /api/assistants/{id}     -- admin；If-Match/version 可选
GET /api/providers            -- 或并入 /api/assistants
GET/POST /api/skills
POST /api/skills/{id}/versions  {content_md}  -- admin；生成新版本并更新绑定

GET /api/notifications?cursor=&limit=&unread_only=
  -> {items:[{id,kind,text,route,read_at,created_at,payload}], unread_count, next_cursor}
POST /api/notifications/{id}/read
POST /api/notifications/read-all

GET /api/me/ssh-keys
  -> {items:[{id,title,fingerprint,public_key,gitea_key_id,created_at}], clone_example}
POST /api/me/ssh-keys {title, public_key}
DELETE /api/me/ssh-keys/{id}
```

### 5.7 SSE `/api/events`

| 事件 | 订阅者 | data 要点 |
|---|---|---|
| `comment.created` / `comment.updated` | 当前需求/PR 页 + 评论计数 | `{comment_id, scope_type, scope_id, requirement_id?, run_id?, state?, payload?}`；客户端按 id upsert 或局部重拉 |
| `run.updated` | 运行队列、需求/PR 页占位评论、侧栏计数 | `{run_id, kind, status, phase, step_index, step_total, queue_position?, wait_reason?, subject, error?}` |
| `binding.updated` / `task.updated` | 需求详情/列表 | `{task_id, requirement_id, binding?, status?, requirement_stage?}` |
| `pull.updated` | PR 列表/详情/仓库页 | `{pull_id, state, head_sha, repo_id}` |
| `finding.updated` | PR 详情 | `{finding_id, pull_id, status, fixed_commit_sha?}` |
| `check.updated` | PR 详情/列表 | `{pr_id, head_sha, check:{...}}` |
| `attachment.updated` | 需求详情/新建需求 | `{attachment_id, requirement_id, parse_status, parse_error?}` |
| `notification.created` / `notification.updated` | 目标 user 的壳层 | `{notification}`（仅推给 `user_id`） |
| `host.updated`（可选） | 运行队列页 | `{host_id, heartbeat_at}`；或客户端在 `run.updated` 时重拉 `/api/host/status`（每 5s 节流） |

- 服务端不推 Docker 实时指标；`host.updated` 由 worker 心跳/槽位变更事件触发，节流（≤2s 合并）。
- 事件按 tenant 广播；`notification.*` 按 user 过滤；评论/PR 是否按 repo 权限过滤取决于最终可见性模型（v1 单租户内共享，按 repo_member 控制写操作；若要求读隔离，需在推送上按 membership 过滤）。
- 断线重连：客户端无需 `Last-Event-ID` 回放，重新拉取当前页 Query 即可；服务端每 15s 发 `: ping` 保活；Nginx `proxy_buffering off`。

---

## 6. 核心读取查询与算法

### 6.1 队列公平排序（调度器与 API 共用）

排序规则：按 requester 轮转公平（同用户内按入队时间），requester 之间按其最早入队时间排序。

```sql
WITH ranked AS (
  SELECT r.id,
         r.requester_id,
         r.created_at,
         row_number() OVER (PARTITION BY r.requester_id ORDER BY r.created_at, r.id) AS per_user_seq,
         min(r.created_at) OVER (PARTITION BY r.requester_id) AS requester_first_at
  FROM agent_run r
  WHERE r.status = 'queued'
)
SELECT id,
       row_number() OVER (
         ORDER BY per_user_seq, requester_first_at, requester_id, created_at, id
       ) AS queue_position
FROM ranked
ORDER BY queue_position;
```

实现要求：
- 这个排序封装为单一 SQL/Go 函数（`workflow.QueueOrder`），调度器 claim 与 `GET /api/runs` 位次必须共用，避免展示与调度不一致。
- 队列上限 200，可整表取候选在 Go 内做资源感知筛选；claim 时 `FOR UPDATE SKIP LOCKED` 与 CAS 结合。
- **资源感知调度（修订 §4.7）**：每轮按上述公平顺序遍历 queued，选中第一个同时满足以下条件的 run：
  1. `requester_running < per_user_limit`（默认 3；同时 running 上限；queued 不受此限制）；
  2. `needsSandbox(kind)` 时 `host slots_used < max_concurrent`，并在同一事务内 `sandbox_slot` 插入租约；
  3. 该 assistant 对应 provider 的 permit 可获取（worker 内信号量 `TryAcquire`；v1 单 worker 进程使其等价全局；多 worker 需改 DB/分布式 permit，见 §10 风险）；
  4. `localRunning < worker_max_local`。
  任一不满足则跳过该 run（不阻塞其它资源类的 run，避免沙箱满时饿死拆解/评审/诊断）。
- claim 成功后：`CAS queued→running`、设 `worker_id/started_at/phase=prepare/max_steps_snapshot`、创建占位评论或更新已有占位、发 `run.updated`。

### 6.2 `wait_reason` 推导

对每个 queued run 读取轻量快照（每请求一次）：

```text
if requester_running[requester] >= per_user_limit:      user_quota
else if needsSandbox(kind) && slots_used >= max_concurrent: sandbox_slot
else if provider_inflight[provider] >= provider.max_concurrency: provider_semaphore
else if workers_local_running >= worker_capacity:        worker_busy
else:                                                    scheduler（瞬态，下一轮即 claim）
```

- `needsSandbox(kind)`: `kind == 'implement'`（含 `mode=fix_findings`）；decompose/review/diagnose 为 false。
- `provider_inflight` 取在线 worker（`last_heartbeat_at > now()-30s`）上报值之和；单 worker 时即进程内信号量占用。
- 原型只展示 `等待沙箱槽位`；真实 UI 按四值映射文案：`等待用户并发配额` / `等待沙箱槽位` / `等待模型并发` / `Worker 执行容量已满`。
- 页面展示的 `waited_seconds` 由客户端用 `server_time - queued_at` 1s 计算，避免频繁服务端计算。

### 6.3 需求详情聚合

```sql
-- 需求详情：需求 + 任务 + 绑定 + 活跃 run/open PR（可拆 2 条查询）
SELECT t.*, r.name AS suggested_repo_name
FROM task t
LEFT JOIN repository r ON r.id = t.suggested_repo_id
WHERE t.requirement_id = $1
ORDER BY t.created_at, t.id;

SELECT b.*, repo.name, repo.full_name, repo.language
FROM task_repo_binding b
JOIN repository repo ON repo.id = b.repository_id
WHERE b.task_id = ANY($task_ids);

-- 需求页统一时间线（requirement + 子 task scope）
SELECT c.*, t.requirement_id
FROM comment c
LEFT JOIN task t ON c.scope_type = 'task' AND t.id = c.scope_id
WHERE (c.scope_type = 'requirement' AND c.scope_id = $1)
   OR (c.scope_type = 'task' AND t.requirement_id = $1)
ORDER BY c.created_at, c.id
LIMIT $limit OFFSET/CURSOR...;

-- 需求列表计数用 LATERAL/相关子查询，避免 N+1
```

- 评论分页与首屏：进入需求页先取最近 50 条（时间正序展示），向上滚动加载更早（cursor `(created_at,id)`）；SSE 新评论增量插入。
- 结构化 payload 的**实时字段**（review 的 stale/open blockers、pr 状态）由服务端在返回评论时按 `review_result_id`/pr 关联补全，不依赖旧 payload 快照。
- **decomposition payload 草稿任务**：`payload.tasks[].task_id` 对应 `task` 表实时行；API 返回时用 live `title/summary/source/edited_by/edited_at` 回填（派生 `human_edited`）并过滤已删除草稿，不修改 AI 原始 run_artifact；前端在草稿区显示「人工已修改/人工新增」标记，全部删除时显示空态并引导手动新增。

### 6.4 PR 详情与门禁

- 主查询：`pull_request` + `repository` + `task/requirement` + 最新 review（`DISTINCT ON`）+ reviews + findings + current-head checks + `repository.required_checks`。
- `protected_hits`：读 `pull_request.protected_hits`（刷新/请求时若缓存缺失且 head 未变则按 diff 计算写入）；`merge` 时强制重算。
- `gate` 预览调用 `domain.CheckMergeGate`，输入取投影 + 服务端计算结果；`merge` 端点额外注入实时 `SCMHeadSHA/SCMMergeable` 并重算，不一致/不满足返回 409 `GATE_REJECTED` + reasons。
- `diff`：按 `(pr_id, head_sha)` 缓存解析结果（进程内 LRU 或 `diff_cache` 表均可，v1 进程内缓存 + 请求合并 singleflight 足够）；解析 unified patch 时保留 old/new 行号；二进制/重命名按 Gitea 头信息标注；限制单 PR 总量（如 2MB / 5000 行）防拖垮浏览器。
- 评审 findings 行号校验在 review publish 时完成（既有设计）；读取时按 `review_result_id` 分组，若 finding 文件不在当前 diff 集合则归入 orphan 列表。

### 6.5 宿主状态

```text
GET /api/host/status:
  snapshot = host_status_snapshot['default']   (容量/磁盘/镜像)
  workers  = worker_node WHERE host_id='default'
  onlineWorkers = workers.last_heartbeat_at > now()-30s
  slotsUsed = COUNT(sandbox_slot WHERE host_id='default' AND lease_expires_at > now())
  sandboxRunning = COUNT(agent_run WHERE status='running' AND kind IN ('implement'))
  queued/oldest  = SELECT count(*), min(created_at) FROM agent_run WHERE status='queued'
  providers      = SUM(onlineWorkers.provider_inflight) vs config max_concurrency
  host.online    = onlineWorkers 非空；heartbeat_at = max(last_heartbeat_at)
```

- 容量计算在 worker 启动时完成并写入 snapshot；`GET` 只做聚合（5s 缓存或直接查询，均无外部调用）。
- 多 worker 同 host：`worker-1 在线`文案改为 `N 个 worker 在线` 或取列表；槽位/容量仍按 host 共享。

### 6.6 通知

- 创建通知时把展示文案/路由写入 `payload`：`{text:"已合并 PR #24:shop-api → main", route:"/pulls/pr-24"}`；API 直接返回。
- 未读数查询 `COUNT(*) WHERE user_id=$1 AND read_at IS NULL`；marked read 幂等更新 `read_at=coalesce(read_at,now())`。
- 点击项先 mark read；`route` 服务端生成的站内路径，客户端不拼接外部地址。

---

## 7. 写入流程与事务（新增/修改部分）

### 7.1 新建需求 + 附件

- `POST /api/requirements`（multipart）：单事务写 `requirement` + `attachment`（storage 写入失败则整体失败；先落盘再入库或两阶段补偿），为每个附件写 outbox `attachment.parse_requested`（图片直接 `parse_status=skipped`）；返回 201 + 附件 `parse_status=pending`；SSE `attachment.updated` 推送解析结果。
- 文件校验：扩展名 + magic bytes（png/jpg/webp、pdf、docx、md/txt）、大小（图片 10MB / 文档 20MB）、文件名清洗；解析容器按 §4.4 已有安全限制。解析失败 `parse_status=failed` + `parse_error`，不阻塞需求创建。

### 7.2 确认绑定并创建 Issue（修正原型同步假设）

- 请求：`POST /api/requirements/{id}/bindings`，按 `(task_id, repository_id)` 幂等插入 `task_repo_binding(issue_state='creating')`；同事务写 outbox `issue.create_requested` 与系统评论（"已确认绑定，Issue 创建中…"）；返回 202。
- outbox dispatcher 调 Gitea `CreateIssue`（幂等：重试前按 task+binding 查已有 issue? 或依赖评论 marker/标题去重；使用 outbox 行唯一键 + 最多一次成功落库；若远端已建但本地写失败，重试前通过 `ListIssues`/搜索 marker 找回，避免重复 Issue）→ 更新 `issue_state='open', issue_number, issue_external_id` → 写 `audit_log` → SSE `binding.updated`/`task.updated` + 通知（可选）。
- 失败：`issue_state='failed'` + `issue_sync_error`，页面提供"重试同步"（`POST /api/tasks/{id}/sync-issues` 已有端点）。
- **与原型差异**：Issue 编号不再随确认请求同步返回；UI 显示"创建中…"，SSE 到达后展示 `repo#number`。若演示必须即时编号，可仅对单条绑定的确认为同步例外，但不作为默认方案（批量下单条外部调用会拉长事务/部分失败）。

### 7.2.1 任务人工编辑 / 新增 / 删除（人类定稿入口）

- `POST /api/requirements/{id}/tasks`：权限需求作者或 admin；`title` 必填≤120、`summary`≤500；创建 `task(source='manual', status='draft', suggested_*=null, source_run_id=null, source_seq=null)`，写系统评论「kexer 手动新增任务…」、`audit_log(task.create)`、SSE `task.updated`（requirement_id）；不自动建 binding/issue；随后可在任务卡片选择仓库并走批量绑定。
- `PATCH /api/tasks/{id}`：权限同上；禁止编辑 `done|closed`（409 `TASK_LOCKED`）；校验长度；保留 `suggested_repo_id/score/reason/suggestion_meta` 不被覆盖，置 `edited_by/edited_at`（前端派生 human_edited）；同一事务写系统评论、`audit_log(task.update)`、若存在 `issue_state='open'` 的 binding 写 outbox `issue.update_requested`（dispatcher 调用 SCM `UpdateIssue` 更新标题/正文，幂等重试；`creating/failed` 绑定在 CreateIssue/重试同步时读取最新 task 字段）；SSE `task.updated`。不改变 task.status 派生状态。
- `DELETE /api/tasks/{id}`：仅 `status='draft'` 且无 binding、无 run（检查 agent_run.task_id）、无 PR 时执行硬/软删除（写系统评论 + `audit_log(task.delete)`，SSE `task.updated` 带 removed 标记）；已有任意 binding/PR/run 返回 409 `TASK_NOT_DELETABLE`（已绑定任务用 `POST /api/tasks/{id}/close` 关闭）。
- 拆解评论渲染：`decomposition` payload 以 `task_id` 关联 live task；API 返回评论时 enrich `title/summary/source/edited_by/edited_at` 并过滤已删除任务，前端在任务草稿项显示「人工新增 / 人工已修改」；AI 原始建议仍保留在 payload/run_artifact 供评测与审计。
- 审计动作：`task.create`、`task.update`、`task.delete`、`issue.update`（outbox dispatcher 记录）。

### 7.3 派发开发 / 评论触发

- `POST /api/tasks/{id}/runs`：校验权限（repo write 或需求作者）、binding 存在且 open、无活跃 implement run、无 open PR（与原型的保护一致；有 open PR 返回 409 引导 PR 页）、per-user 上限/全局队列上限 → 单事务：插入 task-scope 人类评论 → `agent_run(status=queued, kind=implement, mode=normal, task_id, repository_id, requirement_id, requester_id, trigger_comment_id, created_at)` → 占位评论（`payload.type='stream', state='queued'`，`reply_to_id=trigger comment`，`comment_run_id=run.id`）→ outbox 镜像评论到 Gitea → SSE。返回 202。
- 解析器路径（用户在评论区 @开发助手）：task/PR scope 由 parser 创建同样结构；requirement scope 的 `@开发助手` 返回系统回复提示先选任务（原型 picker 行为）。
- 占位评论进度更新契约（worker → DB + SSE，阶段变化与每一步完成时更新，不需要每 token 写）：
```json
{
  "version": 1,
  "type": "stream",
  "state": "queued|running|succeeded|failed|cancelled",
  "run_kind": "implement",
  "phase": "execute",
  "step_index": 2,
  "step_total": 8,
  "latest_step": "apply_patch",
  "queue": {"position": 1, "wait_reason": "sandbox_slot"},
  "error": null
}
```
- 前端渲染：排队中卡片读 `run.status=queued` + queue；运行中显示 phase 步骤条 + `step_index/step_total` + `latest_step`（详细步骤进入 `/runs/:id` 查看 `run_step` 列表）。

### 7.4 接受审查建议修复（accept-fix，新流程）

1. `POST /api/pulls/{id}/fix-findings`：
   - 校验：actor 人类 + 仓库 write；PR open；最新 review head == 当前 head；选中 finding 属于该 review_result、status='open'、有 suggestion；无活跃 implement run（`agent_run_active_pr_impl_uniq` 或 task+repo 约束）。
   - 单事务：插入人类 trigger 评论（列出所选 finding 位置/摘要）→ 插入 `agent_run(kind=implement, mode=fix_findings, pull_request_id, task_id=pr.task_id, repository_id, requester_id, trigger_comment_id, created_at)` → 占位评论（reply_to trigger）→ 批量 `UPDATE finding SET status='fixing', fix_run_id=$run WHERE id=ANY($ids) AND status='open'`（返回行数校验）→ outbox 镜像 → SSE `finding.updated`/`comment.created`/`run.updated`。
2. Worker 执行：
   - prepare：宿主 clone PR head 分支到 PR head_sha（不是 base），注入选中 findings（文件/行号/建议）到 prompt；固定 assistant/skill 版本；沙箱内修补、测试。
   - publish：CollectPatch → 宿主在同一分支 fast-forward push（不建新 PR、不改 base；若远端 head 已变化 → 幂等/冲突失败，保留 patch，可重试/人工处理）；更新 `pull_request.head_sha/head_ref/protected_hits` 投影（或由 webhook synchronize 回写）→ findings `status='accepted', accepted_by=requester, accepted_at=now(), fixed_commit_sha=new_head`（事务）→ 占位评论 `dev_result{isFix:true, prNumber, branch, filesCount, tests, protectedHits}` → 通知 → SSE；旧 review 因 head 变化自动 stale，门禁关闭；**不自动触发评审**。
   - 失败/取消：findings `fixing→open`（清 `fix_run_id`）+ 系统评论说明原因；占位评论终态；SSE。
3. 冲突/边界：并发改动 PR head（另一个 push）→ push 拒绝/分支非 fast-forward → 失败且可重试；受保护路径写入仍走工具层拦截 + diff 扫描；`fix_run_id` 保留最近一次成功记录；resolve/dismiss 对 fixing/accepted 返回 409（原型同规则）。

### 7.5 解决/重新打开 finding

- resolve/dismiss/reopen：仅人类 + 仓库 write（或 per 设计 finding 权限）+ PR open + finding 对应 review fresh（stale 时 409 提示重新评审）；`UPDATE finding SET status=..., resolved_by, resolved_at, resolution_note WHERE id=$1 AND status=$expected` 幂等/CAS；写系统评论 + audit + SSE `finding.updated` + `pull.updated`（门禁变化时前端重拉 gate）。允许的状态迁移：open→resolved/dismissed；resolved/dismissed→open（reopen）；fixing/accepted 不允许人工 resolve（需等 run 终态/重新评审）。

### 7.6 合并

- `POST /api/pulls/{id}/merge`：session 人类 + repo write；`domain.CheckMergeGate` 输入包含 live SCM head/mergeable（`GetPull`）；`protected_hits` 按当前 diff 重算；`protected_ack` 必须是本次请求显式 true 且 actor 满足 `protected_ack_min_role`；通过后调 `MergePR`（支持 expected head 则带 head_sha）；成功：投影 `state=merged, merge_commit_sha, merged_by, merged_at, merged_at`；对每个 binding 调 `UpdateIssueState(closed)` → 更新 `task_repo_binding.issue_state='closed'`（或 outbox 异步，注意与 task 派生顺序：先标记合并，再 outbox CloseIssue，再事件派生，最终一致）；写审计 + 系统评论 + 通知 + SSE `pull.updated/task.updated`；失败返回 409 reasons 或 502/409 SCM 冲突（不改本地状态）。
- 竞态：合并后 webhook 校验 parent head；merge 请求重放幂等（PR 已 merged 返回 200 当前状态，不重复调用）。

### 7.7 重跑检查、创建 PR、SSH、助手/Skill

- 重跑：`POST /api/pulls/{id}/checks/rerun`：人类 write + PR open + 无 in_progress；选当前 head 失败 checks（或 body 指定 ids），逐个调 SCM `RerunCheck`；成功更新 `check_run.status='queued', conclusion='', run_version+1`（唯一键冲突/变化用 CAS）；写 audit + 系统评论 + SSE。部分失败返回 `207` 风格结果列表（或 502 + details 已完成项），不整批回滚。
- 从分支创建 PR：校验 branch 属于 repo、非默认/base、repo write；调 `CreatePR`（补偿 `FindPullByBranch`）；插入投影（`source='manual'`、`task_id` 可空、author 为当前用户）；若关联 binding 存在可写 `Closes #`；audit + SSE；后续 webhook 同步。同步请求失败不留本地投影。
- SSH：见 §2.10；Gitea 失败不落本地行；删除 404 幂等。
- 助手/Skill：见 §2.8；写库 + 版本记录 + 审计；不影响已启动 run（读取快照在 run 创建时固定）。

---

## 8. 缓存、实时与前端取数策略

| 数据 | 策略 |
|---|---|
| session/me/summary | 首屏 `GET /api/summary`；SSE 事件驱动计数变更或 30s 兜底重拉 |
| 需求列表/详情 | TanStack Query 缓存；`comment.*/task.updated/binding.updated/attachment.updated` 触发对应 key invalidate 或局部合并 |
| 评论时间线 | 首屏分页 50 条；SSE `comment.created` 增量插入（按 id 去重）；`comment.updated` 局部替换占位内容；运行中进度更新合并节流（每 300ms 内合并渲染，保留 1s 计时） |
| PR 列表/详情 | `pull.updated/finding.updated/check.updated` invalidate；diff 独立 Request key `['pr',id,'diff',head_sha]`，切 head 自动重取；轮询 60s 仅 PR open 且 SSE 断开时启用 |
| gate | 随 PR 详情响应；finding/check/pull 事件后重拉 gate（或 `GET /api/pulls/{id}` 局部）；合并按钮本地 disabled 仅是 UX，服务端总是重算 |
| runs board | `run.updated` invalidate；队列位次在队列成员变化时重拉；`host.updated` 或 run 事件后节流 2s 重拉 host；页面可见时 1s 本地计时，避免轮询 |
| host status | 服务端 5s 缓存；客户端按事件+至少 10s 兜底刷新 |
| repos | `repository` 5min 周期同步；branches 30–60s 缓存；`pull.updated` 刷新 repo 卡片 PR 列表 |
| branches | Gitea ListBranches 服务端缓存（TTL 60s，按 repo），创建 PR 前强制/短 TTL 校验分支存在 |
| diff | 服务端缓存 `(pr_id, head_sha)` 60s + 请求合并；`pull.updated`（head 变化）自然 miss；保护上限 |
| assistants/providers | 变更后本地缓存更新/重拉；页面重载重新取 |
| notifications | 首屏 + SSE `notification.created`；mark read 乐观更新 + 失败回滚 |
| SSE 断线 | 重连成功后全量 invalidate 当前路由相关 Query；SSE 断开时对 runs/PR 使用低频轮询兜底（如 10s/60s） |

---

## 9. 权限、安全与审计

| 动作 | 权限要求 | 审计 |
|---|---|---|
| 读需求/评论/PR/运行队列/宿主聚合 | 登录成员（v1 单租户共享；repo_member 决定写与操作） | 否 |
| 新建需求/评论/附件上传 | 登录成员 | 可选 |
| 新建/绑定仓库、建 Issue | 需求作者或 admin；绑定目标 repo 可见 | 是 |
| 任务人工新增/编辑/删除 | 需求作者或 admin，人类 session；编辑 `done|closed` 拒绝；删除仅无 binding/run/PR 的 `draft` | 是（`task.create/update/delete`；同步 Issue 记 `issue.update`） |
| 派发开发 / 接受修复 / 取消 run | requester 本人（取消）或 admin；派发需 repo write 或需求作者 | 是（接受修复/取消） |
| resolve/dismiss/reopen finding | 人类 + repo write；非 bot | 是 |
| 合并 PR | 人类 + repo write；门禁通过；`protected_ack` 需满足 `protected_ack_min_role` | 是 |
| 重跑 CI | 人类 + repo write | 是 |
| 从分支创建 PR | 人类 + repo write | 是 |
| 改助手/Skill/仓库设置/同步仓库/GC | admin | 是 |
| SSH key 增删 | 本人；Gitea admin token 仅服务端持有 | 是 |
| 通知读取/已读 | 仅本人 | 否 |
| 附件下载 | 登录成员（或按需求可见性） | 可选 |

- 所有写接口维护 CSRF；bot 是 Gitea 业务账号，工作台 session 中间件只允许 human 登录（bot 无 session），天然满足"AI 不能 merge/resolve/rerun"。
- 返回体永不含：bot token、OAuth client secret、provider API key、Docker socket 信息、其他用户 prompt/patch（运行队列只给聚合与 subject 摘要）。
- diff/附件/代码渲染全部按不可信内容处理（前端 sanitize；下载用 `Content-Disposition` / 正确 `Content-Type`；图片内联限制）。
- 外部写操作（Issue/PR/Review/merge/rerun/SSH）统一经 SCM adapter，错误映射为 4xx/502，不把 Gitea 原始 token 或内部 URL 暴露到响应。
- 关键命令支持 `Idempotency-Key`（或客户端生成幂等键）：新建需求、评论/派发、绑定确认、任务新增/编辑/删除、accept-fix、merge、rerun、创建 PR、SSH 新增。
- 审计动作覆盖：`task.create`、`task.update`（记录前后标题/说明摘要）、`task.delete`、`issue.update`（outbox dispatcher 调用 SCM `UpdateIssue` 时）、以及系统评论中保留前后值便于追溯。

---

## 10. 原型与真实后端的呈现差异（前端需同步调整）

| # | 原型（Mock） | 真实后端 | 前端调整 |
|---|---|---|---|
| 1 | 确认绑定后立即返回 Issue 编号 | outbox 异步创建 Issue | binding 显示 `issue_state=creating` 状态；SSE 到达后显示 `repo#number`；失败可重试 |
| 2 | 需求页任务"提交 PR"即 badge 已完成 | canonical `task.status=in_review`，合并后 done | 需求页用 `requirement_stage` 展示阶段；任务徽标区分 待评审/待合并/已完成 |
| 3 | 运行中展示固定 7 步中文清单 | `phase` + `step_index/max_steps` + `latest_step`；详细 `run_step` 在 RunDetail | 占位评论改 phase 步骤条 + 进度 + 最新 tool；RunDetail 展示完整步骤/输入输出/token |
| 4 | 等待原因只有"等待沙箱槽位" | `user_quota/sandbox_slot/provider_semaphore/worker_busy` | 文案映射四类 |
| 5 | 门禁与 protected hits 前端算 | 服务端计算；合并时 live 重算 | 直接渲染服务端 `gate.rows/reasons/needs_ack`；disabled 仅体验 |
| 6 | 接受修复后脚本内部重算 review | 旧 review 永久 stale；新 review 需手动唤起 | 修复后展示 old review 过期 + accepted findings；不显示伪造的新 verdict |
| 7 | 检查卡按 checks 空判"未配置" | 以 `required_checks` 判断 | 区分"未配置 required checks / 等待运行 / 运行中 / 失败" |
| 8 | 模拟排队负载 / MockProvider / 步骤动画 | 真实 worker/provider | 移除演示按钮；MockProvider 仅作为开发模式开关展示 |
| 9 | 评论/派发都在 requirement scope | 派发落 task scope，需求页聚合 | 通过聚合 API 保持单时间线体验 |
| 10 | 分支列表直接来自内存 | Gitea ListBranches + 缓存 | loading/错误态；创建 PR 失败提示 |
| 11 | finding 无 dismiss 按钮，有 reopen | 三个端点都提供 | 可补 dismiss 入口；reopen 已可用 |
| 12 | 附件上传即时「已抽取文本」 | 解析异步 pending→ready/failed | 状态 chip + 失败提示（不阻塞需求创建） |

---

## 11. 实施顺序与验收

建议在既有垂直切片（`tech §9`）中按下面顺序补：

1. **S1 骨架前**：跑 §4 迁移（G1–G4、G7、G9、G19 最小列）+ `worker_node/host_status_snapshot` 建表；实现 `GET /api/summary`、`GET /api/me`、SSE 基础信封。
2. **需求与评论链路**：requirements list/detail + 附件上传/解析状态 + 评论聚合/发送 + 解析器触发 run + 占位评论进度契约；拆解草稿任务落库（`summary/source=ai/suggested_*`）+ **任务人工新增/编辑/删除**（含系统评论、审计、已绑定 Issue 的 `issue.update_requested` outbox）。
3. **绑定/派发**：批量绑定 + outbox 建 Issue（creating→open）+ 任务派生 + `POST /api/tasks/{id}/runs`（派发要求 `issue_state=open`）。
4. **PR 链路**：pull_request 投影字段扩展 + diff API/解析缓存 + 评审/检查投影读取 + 服务端 gate 预览/merge live 重算 + findings resolve/reopen。
5. **运行队列/宿主**：资源感知调度 + 队列位次/`wait_reason` 统一函数 + `/api/runs?view=board` + `/api/host/status` + worker 心跳/provider/磁盘快照。
6. **补齐功能**：accept-fix run（worker 同分支 publish + finding 状态机）、批量 rerun、repo 分支缓存与 repo 维度建 PR、provider 端点、assistant/skill 并发写保护、附件解析 outbox、通知 payload/分页。
7. **验收**：
   - 页面字段覆盖校验：逐页对照 §2，所有字段均有 API 来源（无前端 mock 依赖）。
   - 黄金路径 e2e（真 Gitea + 真沙箱 + MockProvider）：建需求含附件 → 拆解 → **人工编辑/新增/删除草稿任务（校验拆解草稿区同步、人工标记、删除限制与审计；绑定后编辑触发 `issue.update_requested` 并核对 Gitea Issue 标题/正文更新）** → 批量绑定（观察 creating→open）→ 派发（资源感知排队/槽位满排队）→ 占位评论进度 → PR 创建/投影 → @评审 → findings → resolve / accept-fix → stale → 手动复审 → CI 失败 → @运维 → rerun → merge → CloseIssue → task done / requirement 完成 → runs 终态/通知。
   - 异常路径：Gitea 不可用（建 Issue 重试、建 PR 报错不落库）、worker 崩溃（心跳丢失/requeue/槽位回收）、SSE 断线重连、并发合并/head 变化、重复点击幂等。
   - 权限测试：bot 不能 merge/resolve/rerun 或新增/编辑/删除任务；非需求作者/非 admin 改任务 403；`done/closed` 任务编辑 409 `TASK_LOCKED`；已绑定任务删除 409 `TASK_NOT_DELETABLE`；非 admin 改配置 403；非本人取消 403；`protected_ack` 非授权角色 403。

---

## 12. 待 S0/S5 实测确认

1. Gitea PR webhook / `GetPull` 返回的 title、head/base ref、author、merged_by、mergeable 字段完整性；`synchronize` 后 head_sha 刷新时序。
2. `GET .../pulls/{n}.diff` 在删除/重命名/二进制/大文件场景的格式与大小；是否需要在服务端用 git diff 兜底。
3. Actions API：`check_run`/`status` 事件到 `check_run` 投影的映射、rerun 接口行为与 run_version；日志 zip 限制。
4. Issue 创建幂等/去重方案（marker 或按 task+binding 查询）在目标 Gitea 版本可用性。
5. 宿主 CPU/内存/cgroup 探测与 `statfs` 在 compose 容器内数值是否代表单机真实容量；workspace 独立卷挂载点选择。
6. 多 worker 下 provider 信号量为进程内限制，是否需要在 S5 换成 DB/分布式 permit；v1 单 worker 可接受并写入部署约束。
7. 大 diff 截断阈值与评审分块阈值的一致性；finding 行号校验在 stale/rebase 场景的行为。
8. SSE 经 Nginx 的长连接稳定性与事件丢失后的全量兜底路径压测。

---

## 13. 对既有文档的修订（已合并至 v1.4 / 原型已对齐）

以下修订已落地，本文件保留为页面取数细节与 API 示例的补充参考：

- `design.md §3` / `tech-implementation.md §3.2/§3.3`：已并入 §4 的列与表（`pull_request` 展示字段与 `protected_hits`、`task` 建议/幂等来源字段、`task_repo_binding.issue_state`、`attachment.parse_status`、`agent_run` 扩展、`finding` 状态/修复/解决字段、`comment.reply_to_id/source`、`worker_node/host_status_snapshot` 及新增索引）。
- `tech-implementation.md §4.2–§4.6`：SSH `title`/校验/幂等/审计与 admin token；PR 投影字段/绑定异步 Issue/protected_hits 缓存/仓库分支缓存/repo 维度建 PR；评论 `reply_to` 与跨 scope 时间线、stream 占位进度契约；附件解析状态机与 outbox；provider 并发单 worker 前提、per-user 同时 running 上限统一、fix_findings 执行/publish 失败恢复。
- `tech-implementation.md §4.7`：已改为**资源感知 claim**（跳过被阻塞候选、不阻塞其他资源类），统一 `per_user_limit=3`（可配置、queued 不计、全局队列 200）与 `wait_reason` 四值；队列排序 CTE 由调度器与 API 共用；Task 派生按 `issue_state` 更新并新增 `requirement_stage` 派生；宿主可观测改为 `worker_node/host_status_snapshot` + 聚合读取；新增**任务人工编辑/新增/删除**（权限、`PATCH/DELETE /api/tasks/{id}`、`POST /api/requirements/{id}/tasks`、系统评论/审计/`issue.update_requested` outbox、SSE `task.updated`）。
- `tech-implementation.md §4.8/§4.9/§4.10/§4.11`：服务端 gate 预览与 merge live 重算、protected_hits fail-closed；required_checks 语义与批量 rerun；API 清单补齐 accept-fix、finding reopen、批量绑定、任务派发、providers/summary、repo 维度建 PR、runs board、diff；通知 payload/kind/索引。
- `tech-implementation.md §5/§6/§7/§8/§9/§10`：前端取数/交互差异同步；安全/审计/测试/部署/里程碑/spike 清单同步。
- `prototype/`：已按 §10 调整——任务 canonical 状态与需求「已提交 PR」阶段、Issue 异步 `creating→open`、四类等待原因文案、phase 步骤条+进度+最新步骤、服务端 gate 语义行（含评审覆盖范围/角色确认）、accepted 后旧 review 保持 stale、required checks 与等待运行区分、finding dismiss/reopen 与 stale 禁用、附件异步解析状态、移除演示负载/MockProvider 改为开发模式标识、创建 PR 分支加载态；并新增**任务人工编辑/新增/删除**：任务卡片「编辑/删除」与「+ 新增任务」(source=manual)、「人工已修改/人工新增」标记、拆解评论快照同步、系统评论/审计/outbox `issue.update_requested` 模拟、已完成/已关闭不可编辑、已绑定/已产生 run 不可删、无任务时提示中也可手动新增。
