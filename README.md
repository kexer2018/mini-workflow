# Mini Workflow — AI 研发工作台

Mini Workflow 是一个以 Gitea 为起点的 **AI 原生研发工作台**：把「需求 → 拆解 → 任务 → 绑定仓库/Issue → AI 开发 → PR → Review → 修复 → CI → 人工合并」串成一条可审计、可恢复、可观测的研发流水线。它不是让 AI 直接改完代码就结束，而是把人、AI 助手、仓库、Issue、PR 和资源队列纳入同一套受控状态机。

当前仓库是一个**可直接本地运行的全栈实现**（Go 后端 + React 前端 + SQLite 持久化 + 真实 Gitea / LLM 集成 + Docker 沙箱 / Process 开发兜底），完整实现了设计文档中的核心黄金路径，同时保留向 PostgreSQL、独立 worker 与 Nginx 部署演进的结构边界。

## 解决什么问题

- **需求到代码之间断层**：需求文档往往靠人工拆解成任务、找对应仓库、建 Issue、跟进开发和评审，信息分散在聊天、文档和代码平台。
- **AI 研发缺少流程约束**：直接让大模型改代码难以控制权限、评审、CI、合并和审计；本工作台让 AI 只在你允许的环节工作，关键动作仍由人类完成。
- **多仓库任务与并发执行难管理**：一个任务可能对应多个仓库；多个 AI 开发任务同时执行会争抢沙箱槽位、模型并发与用户配额，需要排队与可观测。
- **评审意见处理闭环缺失**：评审发现的问题需要可追踪的 finding 状态（open/fixing/accepted/resolved/dismissed），并与人审、修复提交、旧评审过期、重新评审与合并门禁联动。

## 设计原则

- **工作台是唯一入口**：业务真源在工作台本地库；Gitea 侧是 Issue/PR/CI 的投影；AI 不直接合并，合并必须由人类通过服务端门禁。
- **AI 受控参与**：四个内置助手各司其职；工具白名单、沙箱执行、无凭证容器、受保护路径检查、人工确认与审计共同约束。
- **人类在环（Human-in-the-loop）**：拆解结果只是草稿任务，人类可编辑/新增/删除；评审 finding 可由人类忽略、解决、重新打开或交给开发助手修复；PR 合并由人类确认。
- **事实与渲染分离**：PR 状态、评审结果、CI Check 是结构化事实，评论 payload 仅负责展示；任务状态由事件派生，避免“提交 PR 等于完成”的混淆。
- **可观测与资源感知**：单机 Docker 宿主暴露沙箱槽位、CPU/内存、模型并发、工作区磁盘和排队原因；调度器不会因沙箱槽位满而阻塞评审、拆解或诊断。
- **扩展性**：SCM Adapter 可替换（Gitea/GitHub/GitLab，能力按 `Capabilities` 降级）；所有表预留多租户与 `host_id`；存储/Provider/Sandbox 均通过接口边界隔离。
- **可恢复与不浪费**：Issue 异步创建（`creating → open`）、review 基于 head_sha 判断 stale、修复在当前 PR 分支追加提交且不伪造新结论、SSE + 轮询兜底保证前端状态不卡死。

## 核心特性

| 模块 | 已实现能力 |
|---|---|
| 登录与账号 | `/login` 先选代码托管平台（GitHub / Gitea）再填凭据；本地账号 PBKDF2 校验，GitHub 调 `/user` 校验 PAT，Gitea 调自建实例 `/api/v1/user` 校验账号密码；`/register` 创建本地账号并可选同步 Gitea Admin API；HttpOnly session Cookie + CSRF；退出登录 |
| 需求与附件 | 需求列表/详情、Markdown 正文、创建需求时通过「添加关联项」弹窗关联一个或多个代码仓库及其具体分支（必须选择分支；AI 拆解仅在这些仓库内匹配）、附件上传、异步解析状态（`pending → parsing → ready/failed`，图片 `skipped`）、vision 能力提示 |
| AI 拆解与人工定稿 | 拆解前由后台 `repo_index` 作业为绑定仓库构建并缓存代码快照索引（目录树 / README / 关键文件与符号；快照 10 分钟内复用，过期自动刷新），索引未就绪时拆解 run 保持排队并显示「等待仓库索引」，失败则回退元数据匹配；默认 `WB_DSH_DECOMPOSE=dsh` 时 `@需求助手 拆解需求` 在只读沙箱容器内运行 DSH Agent 读取关联仓库完整源码；设置为 `llm` 或容器不可用时基于索引摘要生成结构化草稿任务与仓库建议，按内置 Skill《需求拆解与粒度控制》输出可行性（ready/needs_clarification/infeasible）、真实 evidence、验收标准、规模估算与拆分理由；人类可编辑标题/说明、新增人工任务、删除未绑定草稿；编辑已绑定 Issue 的任务会模拟投递 Issue 同步 |
| 仓库绑定与异步 Issue | 任务×仓库多选绑定（确认前可调整；确认后仓库绑定锁定不可追加/更换，需其他仓库请新建任务）；确认后异步创建 Issue（`creating → open` 回填 `repo#number`），失败可重试同步；未建 Issue 不能派发 |
| AI 助手与 Skill | 需求/开发/评审/运维四个业务账号；Provider/Model/System Prompt/vision 配置；Skill 版本化（自定义可编辑，内置只读 Skill《需求拆解与粒度控制》注入需求助手）；工具白名单服务端固定 |
| 资源感知运行队列 | 沙箱槽位（2）、per-user running 上限（3）、provider 并发、worker 容量；公平轮转排队；四类等待原因（槽位/配额/模型并发/worker）；排队位次实时计算；取消排队/运行 |
| 运行可观测 | `/runs` 运行队列页：宿主槽位/CPU/内存/模型并发/工作区磁盘指标、排队中任务、运行中进度（phase/步进/最新步骤）、最近终态（含失败诊断摘要）；运行中/排队中/最近结束均支持分页（运行中 5 条/页，排队中与最近结束 10 条/页）；最近终态可一键打开日志抽屉；Run 详情页按阶段时间线与 Agent 工具轨迹展示完整日志；失败评论直接提供「查看运行日志」链接 |
| 开发助手 | 默认在沙箱容器内通过 DSH 多轮工具循环读写代码、运行测试并提交变更；默认单次 git commit + push 创建/更新 PR（旧结构化 JSON 路径可通过 `WB_DEV_AGENT=llm` 回退）；双栏 Diff、CI Check 投影（`lint`/`unit-test`/`typecheck`） |
| 评审与修复 | `@评审助手` 生成结构化 findings（blocker/major/minor/nit + suggestion）；支持忽略/解决/重新打开/选择建议交给开发助手修复；修复追加到当前 PR 分支、旧评审自动 stale、不自动复审 |
| 运维助手与 CI | `@运维助手` 诊断 CI 失败；人工重跑失败检查（`run_version` 递增）；能力缺失时按钮降级 |
| 合并门禁 | 服务端逐行输出门禁结果：人类操作者、PR open、评审覆盖当前 head、无 open blocker、评审覆盖范围、CI 必过检查、受保护路径确认；合并时复核并关闭关联 Issue，任务变 `done` |
| 通知 / SSH / 仓库 | 通知未读与全部已读、SSH 公钥增删与 clone 示例、仓库列表/分支/手动从分支创建 PR（不产生 agent run）;通知、SSH Key、仓库、代码评审列表与需求列表统一分页(10 条/页) |
| 实时与稳定性 | SSE `/api/events` 推送 run/comment/task/binding/pull/finding/check/attachment/notification 事件；单页 Query 失效；重连 resync + 活跃占位评论轮询兜底；单槽位 Toast |

## 四个内置 AI 助手

| 助手 | Gitea bot 账号 | 触发方式 | 输出 |
|---|---|---|---|
| 需求助手 | `@bot-requirement` | 需求评论区 `@需求助手` / 快捷按钮 | 草稿任务（summary、建议仓库、置信度、理由）+ 拆解评论 |
| 开发助手 | `@bot-dev` | 任务卡片「派发 @开发助手」/ 明确指令 | PR + Diff + CI 检查；支持修复审查建议（`fix_findings`）与现有 PR 追加修改（`continue_pr`） |
| 评审助手 | `@bot-review` | PR 评论区「@评审助手 评审 PR」 | `review_result` + 结构化 findings（含建议修改） |
| 运维助手 | `@bot-ops` | PR 评论区「@运维助手 诊断 CI 失败」 | CI 诊断评论与建议（无 rerun 工具，重跑只能人类触发） |

## 业务流程（黄金路径）

```text
需求（正文 + 附件）
   │
   ▼
@需求助手 拆解 ──► 草稿任务 + AI 建议仓库
   │  人类可编辑 / 新增 / 删除草稿
   ▼
任务 × 仓库绑定 ──► outbox 异步创建 Issue（creating -> open，回填 repo#number）
   │
   ▼
派发 @开发助手 ──► 资源感知调度（槽位/配额/模型并发）──► 沙箱执行（Docker 容器 / Process 兜底）
   │                  克隆仓库 -> 受保护路径校验 -> 应用变更 -> 沙箱测试 -> 失败自动修复 -> 回收 patch -> 推送分支
   │
   ▼
创建 PR + Diff + CI Check ──► @评审助手 评审 ──► findings
   │                                              │
   │                       人类 resolve / dismiss / reopen
   │                       或 accept-fix（当前 PR 分支追加提交，旧评审 stale，不自动复审）
   ▼
@运维助手 诊断 CI ──► 人类重跑失败检查 → CI 全绿
   │
   ▼
重新评审（可选）──► 服务端合并门禁逐条校验 ──► 人类确认合并
   │
   ▼
CloseIssue ──► 全部绑定 Issue 关闭 ──► 任务 done ──► 需求进度更新
```

## 整体架构与技术栈

```text
React 19 SPA（Vite + TypeScript + TanStack Query + React Router）
  │  REST /api/*                 SSE /api/events
  ▼
Go HTTP Server（net/http 路由 + 鉴权/CSRF 中间件 + 静态 SPA 托管）
  ├─ 用例层：需求/任务/绑定/评论、PR/评审/findings/门禁/CI、运行队列/调度、助手/Skill、通知/SSH
  ├─ 沙箱运行时：internal/sandbox（Docker Engine API 容器隔离；无 Docker 时自动降级 Process 工作区，开发兜底）
  ├─ Gitea API 适配：仓库/分支/Issue/PR/Diff/Merge/Commit Status/SSH Key
  ├─ LLM Provider：OpenAI-compatible / Anthropic Messages；需求拆解支持只读容器内 DSH Agent
  ├─ SSE Hub（进程内发布订阅）
  └─ SQLite（modernc.org/sqlite，本地开发存储）
```

| 层 | 当前实现 | 生产目标（文档） |
|---|---|---|
| 前端 | React 19 + TypeScript + Vite + TanStack Query + React Router | 同左；Diff 库、组件化方案见 `docs/frontend-implementation.md` |
| 后端 | Go 1.25、标准库 `net/http`、模块化 service | 同左 + `cmd/worker`、`test/arch` 依赖约束 |
| 存储 | SQLite 文件（`data/mini-workflow.db`） | PostgreSQL 16 + outbox + 槽位租约 |
| AI | OpenAI-compatible / Anthropic Messages Provider（`WB_LLM_API_KEY` 等环境变量），未配置时运行失败并提示；需求拆解未配置模型时使用关键词匹配兜底 | OpenAI-compatible / 可扩展 Provider + 工具 loop + Docker 沙箱 |
| 沙箱 | 开发助手在独立容器执行：Docker Runtime（Engine API，只读 rootfs、非 root、资源限制、普通沙箱 `network=none`；DSH 开发/拆解容器使用内部网络 + 每 run egress 代理白名单访问模型 provider，无仓库凭据）；Docker 不可用时自动降级 Process Runtime（仅工作区隔离，界面显式标注兜底） | 同左 + 预构建依赖缓存、多 worker 调度 |
| SCM | Gitea REST API：仓库/分支同步、仓库文件索引、Issue 创建/更新、分支提交与 PR 创建/评审 diff/合并、commit status 检查、SSH key | Gitea Adapter（后续 GitHub/GitLab） |
| 实时 | SSE + 轮询兜底 | Nginx SSE 调优 + 多 worker 扩展 |
| 登录 | GitHub 访问令牌 / 自建 Gitea 实例地址 + 用户名密码（各调自身 User API 校验或本地 PBKDF2 账号） | 多 SCM 平台（GitLab/Gitee/自建 GitLab）、可选 OAuth2 Authorization Code + 会话安全加固 |

> **当前实现与生产文档的差异**：当前仓库使用 **SQLite 文件存储 + 进程内 SSE broker + 真实 Gitea Adapter + 真实 LLM Provider 调用**，不再内置演示仓库/需求/Issue/PR 种子数据。代码变更由 LLM 通过 Gitea Contents API 直接提交到真实分支；未配置 LLM 凭据时 implement/review/fix/diagnose 运行会失败并提示缺失配置。后续可按 `docs/tech-implementation.md` 替换为 PostgreSQL 与 Docker 沙箱。目标架构详见文档。

## 界面截图

以下截图来自早期版本的本地运行构建（`http://localhost:8080`，Go + SQLite）；部分界面文案可能已随真实 Gitea 对接调整。

### 登录页（选择 GitHub / Gitea，再填用户名与密码或访问令牌，支持注册）

![登录页](docs/screenshots/login.png)

### 需求详情：AI 拆解草稿任务、人工编辑、绑定仓库与异步创建 Issue

![需求详情](docs/screenshots/requirement-detail.png)

### 运行队列与单机宿主占用：2 个运行中 + 1 个等待沙箱槽位

![运行队列](docs/screenshots/runs-queue.png)

### PR 详情：双栏 Diff、审查 findings、服务端合并门禁与 CI 检查

![PR 评审与门禁](docs/screenshots/pr-review.png)

### 代码仓库：从分支创建 PR（加载分支列表 + 关联任务）

![从分支创建 PR](docs/screenshots/create-pr.png)

## 真实沙盒执行

开发助手（`implement` / `fix_findings` / `continue_pr`）默认在沙箱容器内运行 DSH 多轮工具循环，再由宿主统一校验和发布：

1. **准备沙箱与隔离 Git**：按 run 创建独立容器（`wb-sandbox:v1.5.0`，Node 24 + DSH 0.4 + bash/git）与工作区；宿主 clone 目标分支后把 `.git` 移出容器可见工作区，Agent 只能看到源码文件；
2. **生成 DSH 配置**：按助手 Prompt/Skill 生成 `wb-dev` patch（`workspace-write` + `approval: never`，启用 `tool-bash`，禁用 web/subagent），provider key 只通过 Exec 环境变量注入；
3. **多轮工具执行**：DSH 在容器内使用 read/grep/glob/apply_patch/edit/bash 自行读代码、修改、跑测试；NDJSON 事件实时解析为 run_steps（工具调用、结果、token usage）；宿主通过 `StreamExec` 流式消费事件，单行/输出有上限，取消或超时会 kill 容器；容器默认只接内部 Docker 网络，模型流量必须经过每 run 的 egress 代理白名单（支持 HTTP/CONNECT，默认拒绝未列出的 host:port、IP 直连、私有/元数据地址）；
4. **宿主校验与验证**：DSH 结束后删除临时配置目录，宿主用外部 `GIT_DIR` 校验受保护路径与变更文件，再在沙箱内执行自动探测的测试命令（失败可让 DSH 在同一 session 继续修复，最多 `WB_SANDBOX_MAX_REPAIR` 次）；
5. **回收 patch 与单 commit 发布**：宿主在隔离 Git 目录提交一次 commit，通过带一次性 `http.extraHeader` 的 `git push` 推送新分支，或在 `continue_pr`/`fix_findings` 下 fast-forward 当前 PR 分支；`continue_pr` 固定校验 PR 当前 head、不改 PR title/body、不自动 rebase；失败返回 `PR_HEAD_CHANGED`/`GIT_PUSH_FAILED`，不再逐文件调用 Gitea Contents API；
6. **旧路径回退**：`WB_DEV_AGENT=llm` 时仍使用原结构化 JSON 变更 + 沙箱测试/修复闭环（`continue_pr` 明确返回 `CONTINUE_PR_UNSUPPORTED`，不静默新建 PR）；DSH 模式只允许 Docker 沙箱，Process 兜底会明确返回 `DSH_SANDBOX_REQUIRED`。

### 运行时选择

`WB_SANDBOX_MODE`：

| 值 | 行为 |
|---|---|
| `auto`（默认） | 启动时探测 Docker daemon + 沙箱镜像；可用则用 Docker 容器；不可用则降级 Process，并在 `/runs` 宿主卡片显式显示「Process 兜底」及原因 |
| `docker` | 强制 Docker；daemon/镜像不可用时 run 失败，不降级 |
| `process` | 强制 Process Runtime（仅工作区目录隔离，非安全边界，开发机调试用） |

### Docker 沙箱镜像

```bash
docker build -t wb-sandbox:v1.5.0 -f deploy/sandbox/Dockerfile deploy/sandbox
```

容器约束（`internal/sandbox/docker.go`）：
- 每个 run 独立容器 + 独立 host bind-mount 工作区；
- 只读 rootfs、`/tmp` tmpfs（默认 `noexec,nosuid`；开发助手 DSH 容器需要 native binding 可执行，使用 `exec,nosuid` 的 512MB tmpfs）、`CapDrop: ALL`、`no-new-privileges`、`PidsLimit`、内存与 CPU 限制；
- 非 root 运行（默认使用宿主 UID/GID，可用 `WB_SANDBOX_UID/GID` 指定）；
- 默认 `NetworkMode=none`（完全断网）；依赖需要联网下载时显式设置 `WB_SANDBOX_NETWORK=bridge`（或先在镜像中预热依赖缓存）；
- 容器带 `wb.managed=true / wb.run_id` 标签；启动时按活跃 run 对账清理孤儿容器与工作区，run 结束/失败/取消时强制删除容器与工作区；
- 取消运行会通过 context 终止沙箱内进程（Docker 模式 kill 容器，Process 模式 kill 进程组），并释放槽位与 findings 回滚。
- Docker socket 自动探测:显式 `WB_SANDBOX_SOCKET` > `DOCKER_HOST=unix://...` > `/var/run/docker.sock` > `~/.orbstack/run/docker.sock` > `~/.docker/run/docker.sock` > Colima;因此 OrbStack 无需手写 `/var/run/docker.sock`。
- 容器容量按 Docker daemon 的 `/info`(NCPU / MemTotal)计算,而不是宿主 OS;OrbStack 常见 8C/8GB 对应 `physical_slots=1 × overcommit 2 = 2` 并发槽位。

### 沙盒相关环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `WB_SANDBOX_MODE` | `auto` | `auto` / `docker` / `process` |
| `WB_SANDBOX_IMAGE` | `wb-sandbox:v1.5.0` | Docker 沙箱镜像（需提前 build/pull；含 Go 1.24、Node 24、DSH 0.4.0-rc.2、bash、git） |
| `WB_SANDBOX_NETWORK` | `none` | 普通沙箱容器网络模式；默认完全断网 |
| `WB_DSH_DECOMPOSE` | `dsh` | 需求拆解模式：`dsh`（只读沙箱容器内 DSH）或 `llm`（索引摘要 LLM 路径） |
| `WB_DEV_AGENT` | `dsh` | 开发助手模式：`dsh`（沙箱内多轮工具循环）或 `llm`（旧结构化 JSON 全文件重写路径） |
| `WB_DSH_DEV_BIN` | `/usr/local/bin/dsh` | DSH 沙箱镜像内 dsh 路径（开发与需求拆解共用） |
| `WB_DSH_EGRESS_MODE` | `proxy` | DSH 网络策略：`proxy`（内部网络 + 每 run egress 代理白名单）、`bridge`（兼容直连）、`none` |
| `WB_DSH_EGRESS_NETWORK` | `wb-dsh-egress` | egress 代理使用的 Docker 内部网络名 |
| `WB_DSH_EGRESS_ALLOW` | 空 | 额外允许的 `host:port`（逗号分隔）；当前助手 provider URL 自动加入 |
| `WB_DSH_EGRESS_ALLOW_PRIVATE` | `0` | 是否允许白名单中的私有地址（本地 mock provider 才需要设为 `1`；元数据地址始终拒绝） |
| `WB_DSH_NETWORK` | `bridge` | 仅 `WB_DSH_EGRESS_MODE=bridge` 兼容模式使用 |
| `WB_DSH_HOST_GATEWAY` | `host.docker.internal` | 将指向 host loopback 的模型地址重写到容器可达网关；外部 provider 地址不改写 |
| `WB_DSH_DEV_TMPFS_MB` | `512` | DSH 容器 `/tmp` 可执行 tmpfs 大小（native binding loader 需要 exec） |
| `WB_SANDBOX_SOCKET` | 自动探测 | 显式指定 Docker unix socket；否则按 `DOCKER_HOST=unix://...` -> `/var/run/docker.sock` -> `~/.orbstack/run/docker.sock` -> `~/.docker/run/docker.sock` -> Colima socket 顺序探测 |
| `WB_SANDBOX_WORKSPACE_ROOT` | `data/workspaces` | 每 run 工作区根目录 |
| `WB_SANDBOX_TEST_CMD` | 自动探测 | 覆盖测试命令（经 `sh -c` 在沙箱内执行） |
| `WB_SANDBOX_EXEC_TIMEOUT_SEC` | `180` | 通用单次沙箱命令超时（不含测试预算，测试使用下列配置） |
| `WB_SANDBOX_TEST_TIMEOUT_SEC` | `300` | 测试超时全局兜底（优先级：本次派发覆盖 > 任务设置 > 全局兜底） |
| `WB_SANDBOX_TEST_TIMEOUT_MIN_SEC` | `30` | 可配置测试超时的最小值（秒） |
| `WB_SANDBOX_TEST_TIMEOUT_MAX_SEC` | `1800` | 可配置测试超时的最大值（秒） |
| `WB_SANDBOX_MAX_REPAIR` | `2` | 测试失败后回传模型修复的最大次数；设为 `0` 关闭自动修复 |
| `WB_SANDBOX_UID` / `WB_SANDBOX_GID` | 宿主当前用户 | Docker 容器内运行 UID/GID |
| `WB_SANDBOX_GIT_INSECURE_TLS` | `0` | `1` 时宿主 git clone 跳过 TLS 校验（自签证书内网 Gitea 用） |
| `WB_WORKER_ID` | `worker-1` | 单实例 worker 标识；多实例部署必须唯一，启动时只回收本 worker 的残留 running |
| `WB_RUN_HEARTBEAT_SEC` | `15` | 运行中 run 心跳刷新间隔 |
| `WB_RUN_STALE_SEC` | `120` | run 心跳超时回收阈值 |
| `WB_REPO_CACHE_TTL_SEC` | `86400` | 共享仓库缓存 TTL |
| `WB_REPO_CACHE_MAX_MB` | `2048` | 共享仓库缓存容量预算 |
| `WB_REPO_CACHE_MATERIALIZE` | `copy` | 工作区物化方式：`copy`（安全默认）/ `hardlink`（仅容器只读挂载建议） |
| `WB_REPO_FETCH_CONCURRENCY` | `2` | 归档下载/解压并发信号量 |
| `WB_RUN_LOG_RETENTION_DAYS` | `30` | 成功 run 的 `run_steps` 日志保留天数 |
| `WB_RUN_LOG_FAILED_RETENTION_DAYS` | `90` | 失败/取消 run 的 `run_steps` 日志保留天数 |
| `WB_RUN_LOG_MAX_PER_RUN_KB` | `1024` | 单 run 日志预算；超限先删除较早的成功工具调用并写截断提示 |
| `WB_RUN_LOG_GLOBAL_MAX_MB` | `2048` | 全部 run_steps 的全局预算；超限优先淘汰最旧成功 run，再淘汰失败/取消 run |
| `WB_RUN_LOG_GC_INTERVAL_HOURS` | `6` | 启动时执行一次并周期清理的间隔（小时） |

### 当前限制

- Docker Runtime 通过 Docker Engine API（unix socket）实现；本地开发机无 Docker daemon 时会显示降级提示，而不是假装容器运行；
- Process 兜底仅隔离工作目录，不隔离文件系统/网络/进程权限，**不能作为生产隔离**；
- 开发助手默认使用沙箱内 DSH 多轮工具循环；`WB_DEV_AGENT=llm` 仍保留旧的结构化 JSON 变更路径。DSH 容器只接内部 Docker 网络，模型 provider 流量经每 run egress 代理按 `host:port` 白名单放行；默认拒绝 IP 直连、私有地址（除非显式 `WB_DSH_EGRESS_ALLOW_PRIVATE=1`）和元数据地址；bash 直连外网在内部网络上不可用；
- 需求拆解默认也在只读沙箱容器内运行 DSH（`WB_DSH_DECOMPOSE=dsh`）：仓库工作区与 `/config` 均以只读 bind 挂载，DSH 使用 `wb-readonly` preset，容器无根文件系统写权限，只可通过 egress 代理访问模型 provider；`WB_DSH_DECOMPOSE=llm` 或容器不可用时回退索引摘要 LLM 路径，并在评论 payload 显示 `fallback_reason`/`degraded`；
- 同一需求内每个仓库只允许绑定一个分支（API 校验 `MULTIPLE_BRANCHES_UNSUPPORTED`）；历史多分支需求暂按第一个分支拆解并显示警告；
- 未启用 DSH 需求拆解（`WB_DSH_DECOMPOSE=llm`）时只使用仓库索引摘要（路径/类型/摘要/符号 + README 摘要），不读取源码正文，也不会伪造 evidence；LLM 降级路径与 DSH 共用同一可行性/粒度/验收契约；
- Gitea commit status 仅投影读取，rerun/日志仍需在 Gitea 侧操作。

## 需求拆解：源码上下文、可行性与粒度控制

- **源码上下文**：需求拆解默认走容器化只读 DSH Agent（`WB_DSH_DECOMPOSE=dsh`），把需求关联仓库绑定分支的完整快照解压到宿主缓存后，以只读 bind mount 给沙箱容器；DSH 只能读/搜索源码，`evidence` 必须是工作区真实路径。设置 `WB_DSH_DECOMPOSE=llm` 或 Docker/DSH 不可用时，走 `llmDecompose` 只读取仓库快照索引摘要（不读源码正文），不伪造 evidence。
- **内置只读 Skill**：需求助手内置《需求拆解与粒度控制》（代码内置，不写入数据库种子，所有用户可见但不可编辑），定义：先判断可行性再拆解；一个任务 = 一次可独立评审合并的 PR；默认 1-4 个任务，多任务必须填写 `split_reason`；禁止按技术层拆分；明确合并优先与拆分条件；任务必须带 evidence、验收标准、规模估算和风险。
- **可行性出口**：只读 Agent 输出 `feasibility=ready|needs_clarification|infeasible`。需要澄清时只给 1-3 个关键问题且不生成任务；不可行时说明与现状冲突及替代方案且不生成任务；拆解评论卡片展示「待澄清/暂不可行」与问题列表。
- **粒度硬校验**：DSH 解析器校验任务数（1..10）、规模估算（超过 5 个核心文件或 400 行拒绝并要求拆分）、多任务 `split_reason`、同仓库任务 evidence Jaccard ≥ 0.6 判为高度重叠并要求合并、evidence 路径真实存在且不越界、每任务至少 1 条验收标准；校验失败先自动做 1 次修复重试。
- **降级规则**：DSH 失败降级到 `llmDecompose` 时评论 payload 记录 `fallback_reason`；无源码上下文的路径只产出粗粒度候选任务，不得声称已验证实现细节。

### 需求助手性能与可靠性优化（v1.7）

- **共享提交级仓库缓存**：`data/workspaces/_repo_cache/<repo>/<commit>/` 只下载/解压一次分支归档，`repo_index` 与 DSH 拆解复用同一份源码树；下载流式落盘，解压后以 copy 物化到每次 run 的工作区（可显式切换 hardlink），按 `repo_id + branch + commit_sha` 隔离，按 TTL/容量预算清理；
- **仓库索引**：改为从共享源码树本地扫描（top-K 堆选 48 个文件），不再逐文件请求 Gitea；整体 2 分钟超时 + 取消；DSH 模式跳过 `repo_index` 排队等待，不再重复下载；
- **拆解原子发布**：任务批量插入与评论完成在同一事务；`(source_run_id, source_seq)` 唯一索引防重放；active run 由数据库部分唯一索引保证同一目标只有一个拆解/索引/实现/评审 run；
- **统一拆解契约**：DSH、LLM、heuristic 三条路径都校验可行性、任务数、规模估算、拆分理由、验收标准与 evidence；LLM 证据只能引用已索引文件，无快照时禁止伪造；
- **上下文与资源边界**：System Prompt / Skill / 仓库摘要 / 附件正文按 token 预算裁剪；解析后的附件文本注入 prompt，需求助手支持 vision 时附带图片（最多 4 张、单张 ≤2MB、总计 ≤4MB）；DSH 事件行 2MB 上限、工具调用只保留计数与最近 64 个；上下文超时覆盖归档下载/解压/索引/LLM 调用，取消会传播；
- **请求隔离与读路径**：HTTP 请求使用 per-request `Service` 视图，后台 run 只使用 `run.Requester`，并发请求不再串用户或 Gitea token；需求列表任务/PR/评论批量查询，评论时间线分页（`limit`/`before` 返回 `next_cursor`/`has_more`）并批量回填任务/运行摘要；
- **可观测**：`GET /api/metrics` 返回拆解引擎分布、平均耗时/任务数、fallback、附件/vision、仓库索引耗时/文件数/树大小、缓存条目与字节数；每次 run 的 `meta` 记录精简指标；

### 生产化加固（v1.8）

- **崩溃恢复**：运行中的 run 每 15s 刷新 `heartbeat_at`；进程启动时立即回收本 worker 残留 running，运行中周期回收心跳超时 run（CAS 状态转换），同时释放沙箱槽位、结束占位评论、回滚 `fix_findings` 并推送 SSE；终态写入都带 `status='running'` CAS，避免迟到结果覆盖已回收 run；
- **事务入队**：`agent_runs` + 占位评论在同一事务创建，唯一冲突映射为具体活跃 run 错误码；
- **迁移版本化**：新增 `schema_migrations`，旧库迁移与索引对齐只执行一次；
- **缓存生命周期**：共享缓存改为带 pin/refcount 与 singleflight 的 entry 管理器，索引/物化期间禁止 GC 删除；默认使用 copy 物化（避免 hardlink 共享写风险），`hardlink` 仅在容器只读挂载场景显式开启；缓存元数据 `meta.json` 记录大小/文件数供 metrics 读取，不再每次递归扫描；归档下载/解压受并发信号量与磁盘预算约束；
- **边界语义**：需求创建/编辑限制每个仓库只能绑定一个分支，历史多分支需求拆解时仅使用第一个分支并在拆解评论中输出警告；DSH 降级到 LLM/heuristic 时评论 payload 标记 `degraded=true`，必要时触发一次仓库索引刷新；
- **评论分页**：`GET /api/comments` 支持 `before` / `after` 双向游标并返回 `total` / `activity_count`，需求页与 PR 页统一使用按 id 合并的时间线；
- **指标与身份**：`GET /api/metrics` 仅 admin 可访问并做 10s 缓存；移除 root Service 默认 `kexer/admin` 与实际未使用的 `SetRequestAuth`，后台任务必须显式携带 requester；

### 网络安全与 continue_pr（v1.10）

- **DSH egress 白名单**：DSH 容器（开发与需求拆解）默认接入内部 Docker 网络，并启动每 run 的 egress 代理 sidecar；代理仅接受 `CONNECT/HTTP` 到白名单 `host:port`，默认拒绝 IP 直连、私有地址与元数据地址，允许列表由当前 provider URL 自动推导并可由 `WB_DSH_EGRESS_ALLOW` 追加；代理容器随 run 释放/协调器回收；
- **需求拆解只读容器**：`dshDecompose` 使用 `wb-readonly` patch、只读 workspace/config bind、`ReadOnlyRootfs`、`CapDrop ALL`、`no-new-privileges`、tmpfs `/tmp` 与独立并发槽位；临时目录在 run 结束后清理；
- **continue_pr**：新增 `POST /api/pulls/{id}/continue-pr` 与评论指令 `@开发助手 continue_pr <修改指令>`；只允许 open PR，固定校验 PR head SHA，在现有 PR 分支上追加单个 fast-forward commit，不新建 PR、不改 PR title/body、不触碰 findings；旧评审自动 stale；与 `fix_findings` 共享每 PR 活跃 run 唯一索引；`WB_DEV_AGENT=llm` 明确返回 `CONTINUE_PR_UNSUPPORTED`；
- **前端**：PR 详情页增加「@开发助手 继续修改 PR」快捷动作；`dev_result` 展示继续修改徽标；


## 本地 OrbStack 一键部署（推荐）

`deploy/docker-compose.yml` 定义完整本地栈：工作台 `app` + 本地 Gitea + Gitea 初始化任务 + 沙箱镜像 `wb-sandbox:v1.5.0`。从仓库根目录执行（`${PWD}/data` 会以相同路径挂入 `app` 容器，沙箱才能直接 bind-mount 每次 run 的工作区）：

```bash
docker compose -f deploy/docker-compose.yml up -d --build
```

启动完成后：

| 项目 | 值 |
|---|---|
| 工作台 | `http://localhost:8080` |
| Gitea Web / API | `http://localhost:3000`（容器内地址 `http://gitea:3000`） |
| SSH | `ssh://git@localhost:2222` |
| 预置管理员 | `kexer` / `miniworkflow123`（`kexer@example.com`，可用 `GITEA_ADMIN_PASSWORD` 覆盖） |
| 工作台数据 | 宿主机 `./data/mini-workflow.db` 与 `./data/workspaces/` |
| Gitea 数据 | Docker 命名卷 `mini-workflow_gitea-data` / `mini-workflow_gitea-config` |
| 沙箱 | Docker 模式（`WB_SANDBOX_MODE=auto` 探测到 `wb-sandbox:v1.5.0` 后启用） |

- `gitea-init` 首次启动时自动创建管理员 `kexer` 并生成 admin token 写入 `mini-workflow_gitea-config` 卷，工作台通过 `WB_GITEA_ADMIN_TOKEN_FILE` 读取，`/register` 可直接同步创建 Gitea 用户。
- 浏览器/登录页使用 `WB_GITEA_URL=http://localhost:3000`；工作台容器通过 `WB_GITEA_INTERNAL_URL=http://gitea:3000` 访问 Gitea API，并把 Gitea 返回的 `clone_url` 重写到服务端可达地址后再执行宿主 `git clone`。
- 根目录 `.env`（可选，`.gitignore` 已忽略）通过 `env_file` 注入 `app` 容器，主要用于放置 `WB_LLM_API_KEY` / `WB_DEEPSEEK_API_KEY` 等 LLM 凭据。
- 存储使用 SQLite 即可满足本机单用户/单实例场景；Gitea 与工作台各自使用自己的 SQLite 文件，不需要额外部署 PostgreSQL。
- 常用命令：

```bash
docker compose -f deploy/docker-compose.yml ps           # 查看状态
docker compose -f deploy/docker-compose.yml logs -f app  # 查看工作台日志
docker compose -f deploy/docker-compose.yml down         # 停止（保留数据）
docker compose -f deploy/docker-compose.yml down -v      # 停止并清空 Gitea 数据卷
```

## 快速开始

### 1. 构建前端

```bash
cd web
bun install
bun run build      # 产物在 web/dist，由 Go 服务静态托管
```

### 2. 启动后端（同时托管前端）

```bash
go run ./cmd/server
# 或
go build -o bin/mini-workflow ./cmd/server && ./bin/mini-workflow
```

默认监听 `http://localhost:8080`。

可选环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `WB_ADDR` | `:8080` | HTTP 监听地址 |
| `WB_DB` | `data/mini-workflow.db` | SQLite 数据文件 |
| `WB_DIST` | `web/dist` | 前端构建产物目录 |
| `WB_GITEA_URL` | 空 | 默认代码托管平台地址（本地对接设置为 `http://localhost:3000`）；登录/注册页自动预填，留空时后端也使用该默认值 |
| `WB_GITEA_INTERNAL_URL` | 空 | 可选。服务端访问 Gitea API / git clone 时使用的地址；配置后仅把等于 `WB_GITEA_URL` 的公开地址映射到该内部地址（Compose 中为 `http://gitea:3000`） |
| `WB_GITEA_ADMIN_TOKEN` | 空 | 可选。配置后 `/api/auth/register` 会调用 Gitea Admin API `POST /api/v1/admin/users` 同步创建 Gitea 用户并生成其访问令牌；不配置则仅创建工作台本地账号（无法调用 Gitea 仓库/Issue/PR 接口） |
| `WB_GITEA_ADMIN_TOKEN_FILE` | 空 | 可选。从文件读取 admin token（优先级低于 `WB_GITEA_ADMIN_TOKEN`）；Compose 由 `gitea-init` 自动生成 |
| `WB_LLM_API_KEY` | 空 | OpenAI-compatible / Anthropic LLM 凭据（或按 Provider 设置 `WB_DEEPSEEK_API_KEY` / `WB_OPENAI_API_KEY` / `WB_ANTHROPIC_API_KEY`）。未配置时 implement / review / fix_findings / CI 诊断 run 会失败 |
| `WB_LLM_BASE_URL` | 按 Provider 默认 | 可选，覆盖 LLM API Base URL（用于私有网关 / 本地 compatible 服务） |
| `WB_DSH_TIMEOUT_SEC` | `300` | DeepSeek Harness 单次 run 超时（秒）；需求拆解和 DSH 开发助手共用上限 |
| `WB_DSH_DECOMPOSE` | `dsh` | 需求拆解模式：`dsh`（只读沙箱容器）或 `llm`（索引摘要回退） |
| `WB_DSH_DEV_BIN` | `/usr/local/bin/dsh` | DSH 沙箱镜像内 dsh 可执行文件路径 |
| `WB_DSH_EGRESS_MODE` | `proxy` | DSH 网络策略：`proxy`（默认 allowlist 代理）、`bridge`、`none` |
| `WB_DSH_EGRESS_NETWORK` | `wb-dsh-egress` | egress 内部网络名 |
| `WB_DSH_EGRESS_ALLOW` | 空 | 额外 allowlist `host:port`（逗号分隔） |
| `WB_DSH_EGRESS_ALLOW_PRIVATE` | `0` | 是否允许白名单中的私有地址（本地 mock provider） |
| `WB_DSH_NETWORK` | `bridge` | 仅 `WB_DSH_EGRESS_MODE=bridge` 兼容模式使用 |
| `WB_DSH_HOST_GATEWAY` | `host.docker.internal` | 容器内访问宿主 loopback provider 时使用的网关地址 |
| `WB_DSH_DEV_TMPFS_MB` | `512` | DSH 开发容器 `/tmp` 可执行 tmpfs 大小 |
| `WB_SANDBOX_MODE` | `auto` | 沙箱运行时：`auto` 探测 Docker，失败降级 `process`；或强制 `docker` / `process` |
| `WB_SANDBOX_IMAGE` | `wb-sandbox:v1.5.0` | Docker 沙箱镜像（`deploy/sandbox/Dockerfile`） |
| `WB_SANDBOX_NETWORK` | `none` | 普通沙箱容器网络模式 |
| `WB_SANDBOX_TEST_CMD` | 自动探测 | 覆盖沙箱内测试命令 |
| `WB_SANDBOX_MAX_REPAIR` | `2` | 测试失败自动请求模型修复的最大次数 |

### 3. 登录与注册

打开 `http://localhost:8080`，未登录会跳转 `/login`（页面提供「立即注册」入口 -> `/register`）。

**Gitea 网址说明**：登录页（选 Gitea 平台时）与注册页需要填写**服务端可访问的**自建 Gitea 地址，例如 `https://git.example.com`；本地 Docker Compose 直接使用 `http://localhost:3000`（见 `deploy/docker-compose.yml`，后端会通过 `WB_GITEA_INTERNAL_URL` 访问容器内 Gitea）。浏览器不需要直接访问该地址，因为工作台后端会调用它校验/注册、同步仓库并创建 Issue/PR。必须含 `http://` 或 `https://`，不要带 `/api` 或仓库路径。

**登录 `/login`**：

- 先选择代码托管平台：GitHub（`github.com`）或 Gitea（自建实例，需填地址）；暂不支持其他自建平台（如 GitLab）；
- GitHub：填写 GitHub 用户名 + Personal Access Token（需 `read:user` 权限，GitHub 已不支持账号密码调 API），服务端调用 `GET https://api.github.com/user` 校验；
- Gitea：填写自建 Gitea 实例地址（含 `http://` 或 `https://`）、用户名 + 密码，服务端调用 `GET {gitea_url}/api/v1/user`（HTTP Basic Auth，4s 超时）校验；
- 若用户名是已注册的本地账号：服务端校验 PBKDF2-SHA256 密码哈希，不调用托管平台，登录后 `auth_method=local`；
- 平台返回 401/403 直接提示凭据错误；平台不可达返回 `SCM_UNREACHABLE`，不再有演示登录兜底；
- Gitea 登录成功后，服务端用同一用户名/密码调用 Gitea Token API（`POST /api/v1/users/{username}/tokens`）创建（并替换旧的）`mini-workflow` 访问令牌，保存到本地 `users.gitea_token`，后续仓库同步、Issue、PR、SSH key 操作均使用该令牌；
- 成功后写入 HttpOnly `wb_session` Cookie 与 session 级 CSRF token；所有 `/api/*`（除 `/api/auth/*`）都需要会话，非 GET 需要 `X-CSRF-Token`。

**注册 `/register`**：

- 字段：Gitea 网址、用户名（3-32 位字母/数字/下划线/连字符）、邮箱、显示名称（可选）、密码（≥8 位）、确认密码；
- 后端 `POST /api/auth/register` 创建本地账号（只存密码哈希，不存明文），并自动登录；
- 若配置了 `WB_GITEA_ADMIN_TOKEN`，会额外调用 `POST {gitea_url}/api/v1/admin/users` 尝试在 Gitea 中创建同名用户（成功返回 `gitea_linked=true`；Gitea 返回 401/403/409/422 会原样报错并回滚本地创建）；
- 未配置 Admin Token 时仅创建工作台本地账号（`local_only=true`）；该账号没有 Gitea 访问令牌，仓库/Issue/PR 操作会返回 `GITEA_NOT_LINKED`，需使用 Gitea 账号登录；
- Gitea 不可达时直接返回 `GITEA_UNREACHABLE`，不再创建本地演示账号；
- 本地账号登录时，若该账号已关联 Gitea（`gitea_linked=true`）且填写的地址与关联地址一致，会用相同密码尝试换取 Gitea 访问令牌。

### 4. 前端开发模式（可选）

```bash
# 先启动 Go 服务（:8080）
cd web && bun run dev      # http://127.0.0.1:5173，自动代理 /api -> :8080
```

### 5. 数据与仓库同步

```bash
# 全新本地库（停止服务后）
rm -f data/mini-workflow.db*
```

首次启动只写入 4 个助手配置与计数器 meta，不包含任何演示需求/仓库/Issue/PR/Skill 种子；旧版演示库在启动时会自动清理精确匹配的演示记录与悬空投影。代码仓库列表在 `GET /api/repos` 时从 Gitea `/api/v1/user/repos` 实时同步（含分支与保护分支 required checks）。

## 黄金路径（演示步骤）

1. 需求页 `req-1` -> `@需求助手 拆解需求` -> 3 个草稿任务（带 AI 建议仓库，默认作为待确认绑定选中）；
2. 任务卡片可**编辑 / 删除草稿 / + 新增任务**；点击「确认绑定并创建 Issue」观察 `creating -> open` 异步回填 `repo#number`；
3. 逐任务派发 `@开发助手` -> 沙箱槽位 2/2，第 3 个排队等待沙箱槽位；运行队列页查看宿主占用、等待原因、排队位次、取消排队；
4. 开发 run 完成生成 PR 与 check_run 投影；PR 详情支持评审、运维诊断、findings 忽略/重新打开/标记解决、接受建议修复（旧评审 stale）、CI 重跑；
5. 修复后重新评审 -> 门禁全部行通过 -> 合并 PR -> 显式 CloseIssue -> 任务 `done`，需求进度更新；
6. 仓库页可从分支创建手动 PR；助手页可编辑 Provider/Model/System Prompt 与 Skill 版本；通知页全部已读；SSH Key 增删。

## 目录结构

```text
cmd/server/                 Go 入口（HTTP server + 静态 SPA 托管）
internal/model/             API/领域类型与状态枚举
internal/store/             SQLite schema 与种子数据
internal/sandbox/           沙箱运行时：Runtime 接口、Docker Runtime（Engine API）、Process 开发兜底、宿主资源探测
internal/service/           用例层：认证、需求/任务/评论、沙箱调度与执行、PR/评审/门禁/CI
deploy/Dockerfile           工作台应用镜像（前端构建 + Go 静态二进制 + git）
deploy/docker-compose.yml   本地 OrbStack 完整栈（app + Gitea + 初始化 + 沙箱镜像）
deploy/sandbox/Dockerfile   通用沙箱镜像（Go + Node.js/npm;仓库 clone 由宿主完成）
internal/httpapi/           HTTP 路由、鉴权/CSRF 中间件、SSE、静态文件
web/                        React 19 + TS + Vite 前端
  src/main.tsx              AppShell / 路由 / SSE Query 失效 / 退出登录
  src/api.ts                fetch 封装（CSRF、Idempotency-Key、401 跳转）
  src/ui.tsx                Toast 单槽位宿主、Modal、Badge、Markdown、图标等
  src/CommentView.tsx       评论时间线渲染（stream/decomposition/dev_result/review/diagnose）
  src/pages/Requirements.tsx  需求列表/详情、任务编辑绑定、评论与派发
  src/pages/Pulls.tsx       PR 列表/详情、Diff、findings、门禁、CI、accept-fix、合并
  src/pages/Runs.tsx        运行队列/宿主占用/Run 详情
  src/pages/Other.tsx       仓库、助手/Skill、通知、SSH、登录/注册页
  src/app.css               设计 Token 与组件样式（迁移自原型）
prototype/                  静态交互原型（历史视觉/交互基线）
docs/                       设计、技术、后端取数、前端实现与评审文档
  screenshots/              README 使用的实际运行截图
```

## 核心 API（摘要）

- 认证：`POST /api/auth/login`、`POST /api/auth/register`、`POST /api/auth/logout`、`GET /api/me`、`GET /api/summary`（`csrf_token`）、`GET /api/providers`
- 需求：`GET/POST /api/requirements`、`GET /api/requirements/{id}`、`POST /api/requirements/{id}/tasks`、`POST /api/requirements/{id}/bindings`
- 任务：`GET /api/tasks`、`GET/PATCH/DELETE /api/tasks/{id}`、`POST /api/tasks/{id}/runs`、`POST /api/tasks/{id}/sync-issues`
- 评论：`GET /api/comments?requirement_id=` 或 `?scope_type=&scope_id=`、`POST /api/comments`
- 指标：`GET /api/metrics`（拆解/索引/缓存/队列运行统计，仅 admin）
- PR：`GET /api/pulls`、`GET /api/pulls/{id}`、`GET /api/pulls/{id}/diff`、`POST /api/pulls/{id}/refresh|fix-findings|continue-pr|merge|checks/rerun`、`POST /api/findings/{id}/resolve|dismiss|reopen`
- 运行队列：`GET /api/runs?view=board&running_page=&running_page_size=&queued_page=&queued_page_size=&terminal_page=&terminal_page_size=`(兼容 `terminal_limit`)、`GET /api/runs/{id}`、`POST /api/runs/{id}/cancel`、`GET /api/host/status`
- 仓库：`GET /api/repos?include=branches,prs`、`GET /api/repos/{id}/branches`、`GET /api/repos/{id}/clone-url`、`POST /api/repos/{id}/pull-requests`
- 助手 / Skill：`GET/PATCH /api/assistants/{id}`、`GET/POST /api/skills`、`POST /api/skills/{id}/versions`
- 通知 / SSH：`GET /api/notifications`、`POST /api/notifications/{id}/read`、`POST /api/notifications/read-all`、`GET/POST/DELETE /api/me/ssh-keys`
- 实时：`GET /api/events`（SSE）

## 校验命令

```bash
go vet ./... && go build ./...
cd web && bun x tsc --noEmit && bun run build
```

## 文档导航

| 文档 | 内容 |
|---|---|
| [`docs/design.md`](docs/design.md) | 产品定位、领域模型、状态机、权限、沙箱与界面交互约束 |
| [`docs/tech-implementation.md`](docs/tech-implementation.md) | 总体技术方案、31 项关键决策、模块契约、表结构/API/调度/安全/测试与部署 |
| [`docs/backend-data-plan.md`](docs/backend-data-plan.md) | 原型页面取数评审、schema 增补、API 契约、事务与算法细节 |
| [`docs/frontend-implementation.md`](docs/frontend-implementation.md) | 前端架构、组件库、Query/SSE 缓存、逐页交互、表单/错误契约、A11y 与阶段计划 |
| [`prototype/`](prototype/) | 纯静态交互原型（无构建依赖，可直接打开查看交互与视觉基线） |

## 生产化后续

- 存储替换为 PostgreSQL + 迁移（当前 SQLite schema 字段与文档 §3 对齐）
- Gitea CI 深度集成：commit status rerun / Actions 日志读取 / marker 幂等补偿
- 沙箱增强：预构建多语言镜像与依赖缓存、独立 worker 进程与多宿主调度、持久化 `sandbox_slot` 租约指标
- 多分支 repo+branch 工作区模型、OAuth2 登录可选
- Nginx 部署、SSE 经 Nginx 调优、多 worker 时的 provider/槽位协调
