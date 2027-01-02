# 前端实现方案（v1.0）

配套文档：`docs/design.md`（v1.4，产品/交互/UI 稳定性约束）、`docs/tech-implementation.md`（v1.4，总体技术方案与 §5 前端摘要）、`docs/backend-data-plan.md`（v1.0，页面取数与 API 契约）、`prototype/`（交互与视觉基线）。

本文回答：**正式前端怎么搭、组件怎么拆、数据怎么取、交互与动效怎么落地、如何验收**。方向与 `tech-implementation.md §1/§5` 保持一致：**React 19 + TypeScript + Vite + TanStack Query + Tailwind + `react-markdown` + `rehype-sanitize` + `@git-diff-view/react` + 原生 SSE（`EventSource`）**。

---

## 0. 结论

- 正式前端是 **SPA 工作台**：`web/`（Vite 构建产物由 Nginx/Go 静态托管），所有业务事实以服务端 API/SSE 为准，前端不重算门禁、任务状态、队列位次、protected hits 等派生结果。
- `prototype/` 是**交互与视觉基线**，不是正式代码的直接复制：原型的 `components.js`（`WBUI`）已抽出基础组件语义与 Toast/动效规范；正式前端按 React 组件同构实现，并通过 TanStack Query + SSE 替换原型的全局 `state + render()` 重绘。
- 设计 Tokens（颜色/间距/圆角/阴影/动效/暗色）以 `prototype/styles.css` 为参考，落到 Tailwind + CSS 变量；`design.md §15` 的布局稳定性要求（无滚动条位移、tabular-nums、无布局属性动画、减少动效降级）为强制验收项。
- 核心风险集中在 **PR Diff/门禁渲染、SSE 客户端收敛、长列表分页与稳定布局**，在 §11 列出联调/S0 验证项。

---

## 1. 原型分析与正式架构

### 1.1 原型现状与可复用资产

`prototype/`：`index.html`、`data.js`（静态演示数据 + mock 脚本）、`components.js`（`WBUI`）、`app.js`（内存 state + hash 路由 + 视图渲染）、`styles.css`（设计 token + 组件样式）。

- **可复用（作为规范与参考实现）**：
  - 视觉 token 与组件样式（亮/暗主题、按钮/徽标/卡片/弹窗/评论/差异对比/门禁/指标）；
  - `components.js` 组件语义：`esc/badge/icon/button/pageHead/modalHead/empty/metric/phaseStepper/Toast`；
  - 交互与文案：需求拆解/人工任务编辑/异步绑定 Issue/资源感知排队/评审建议修复/门禁行/权限禁用态/错误提示；
  - 动效基线：仅路由变化触发 `pageIn`、弹窗首次打开触发 `overlayIn/modalIn`、Toast 堆叠、指标/进度过渡、复制成功态、`prefers-reduced-motion` 降级；
  - UI 稳定性修复：`html { overflow-y: scroll; scrollbar-gutter: stable; }`、`tabular-nums`、固定视口几何。
- **仅供原型，不进入正式代码**：
  - 全局 `state = makeInitialState()` 与全量 `innerHTML` 重绘；
  - `data.js` 里的 mock 脚本/内存定时器（`animateRun`、`decomposeScript`、`buildArtifact` 等）；
  - hash 路由（正式使用 History 路由，Nginx/Server 回退 `index.html`）；
  - `模拟排队负载`、`开发模式 · MockProvider` 之外的演示标记（`provider_mode=mock` 由服务端返回，真实环境隐藏/显示开发标识）；
  - 内存里的附件解析/Issue 创建计时器（正式由 API + SSE `attachment.updated`/`binding.updated` 驱动）。

### 1.2 技术栈与职责

| 层 | 选型 | 说明 |
|---|---|---|
| 构建 | Vite + TypeScript（strict） | 快速 dev server、按路由拆包；路径别名 `@/` → `src/` |
| 视图 | React 19 | 函数组件 + hooks；路由级 `React.lazy` 拆包 |
| 路由 | React Router（History 路由） | 登录守卫、嵌套 Layout、`useSearchParams` 维护筛选/分页 |
| 服务端状态 | TanStack Query v5 | 所有 API 读取/写入/失效；不把服务端数据复制进全局 store |
| 本地 UI 状态 | React Context + 组件 state | `Auth/Session`（来自 `/api/summary`）、`ToastProvider`、`Theme`；草稿 `bindDraft`、评论输入框等留在所属页面 |
| 样式 | Tailwind + CSS 变量（`data-theme`） | 设计 token 来自原型；亮/暗用 `[data-theme="dark"]`，首屏内联脚本设置主题避免闪烁 |
| Markdown | `react-markdown` + `rehype-sanitize` | 评论/需求正文/任务说明渲染；禁止 `dangerouslySetInnerHTML` 写入未消毒 HTML |
| Diff | `@git-diff-view/react`（按需加载） | 后端返回结构化 diff（文件/行/旧新行号），在前端适配为组件数据；超大 diff 使用后端截断标记降级为文件清单 |
| 实时 | 原生 `EventSource`（`/api/events`） | Cookie 会话；SSE 事件仅作失效/局部合并信号，断线重连后按当前路由失效重拉 |
| 表单 | 受控组件 + 轻量校验函数 | 校验规则与后端一致（长度/必填/文件类型）；服务端错误按 `{code,message,details}` 映射到字段或 Toast |
| 测试 | Vitest + React Testing Library + MSW + Playwright + axe | 组件/契约/E2E/可访问性/布局稳定性/视觉回归 |

**硬规则**：
- 服务端数据只通过 TanStack Query hooks 获取；禁止在组件内手写 `fetch` 维护副本。
- 业务事实（`task.status`、`requirement_stage`、`gate`、`queue_position`、`wait_reason`、`run` 状态、findings 状态）不在前端推导；只做展示格式化、权限可见性、纯 UI 派生（如展开/折叠、选中集合）。
- 所有日期/时间为 RFC3339 字符串，组件层统一格式化；耗时/等待时间用服务端 `server_time` 锚定的本地 1s tick 计算，不依赖浏览器时钟。
- 危险输入统一转义/消毒；`route` 跳转只接受后端返回的站内相对路径。

### 1.3 建议目录结构

```text
web/
├── index.html                  # 首屏主题脚本(避免 FOUC) + #root
├── vite.config.ts
├── tailwind.config.ts          # 颜色/圆角/阴影引用 CSS 变量
└── src/
    ├── main.tsx
    ├── app/
    │   ├── router.tsx          # 路由表 + lazy + 登录守卫
    │   ├── providers.tsx       # QueryClientProvider / Auth / Toast / Theme / SSE
    │   ├── queryClient.ts      # 默认重试/缓存策略
    │   └── AppShell.tsx        # 侧栏 + 顶栏 + 内容出口
    ├── api/
    │   ├── client.ts           # fetch 封装:credentials/CSRF/错误归一化/Idempotency-Key
    │   ├── types.ts            # 与 backend-data-plan §5 对齐的 DTO
    │   ├── endpoints.ts        # 领域端点函数(薄封装)
    │   └── sse.ts              # SSE 连接/订阅/事件分发/重连同步
    ├── components/
    │   ├── ui/                 # Badge/Button/Card/Modal/Toast/Field/EmptyState/...
    │   ├── layout/             # Sidebar/Topbar/PageHead/Notice
    │   └── markdown/           # MarkdownRenderer / SafeLink
    ├── features/
    │   ├── auth/               # LoginPage, session hooks
    │   ├── requirements/       # 列表/详情/任务矩阵/附件/人工编辑/派发
    │   ├── comments/           # Timeline/Composer/MentionPicker/RunPlaceholder/PayloadCards
    │   ├── pulls/              # 列表/详情/DiffViewer/FindingCard/GateCard/ChecksCard/AcceptFix
    │   ├── runs/               # RunBoard/HostOccupancy/RunDetail
    │   ├── repos/              # RepoPage/CloneDialog/CreatePrDialog/RepoAdmin
    │   ├── assistants/         # AssistantCards/AssistantEditor/SkillEditor
    │   ├── notifications/      # NotificationCenter
    │   └── ssh-keys/           # SshKeysPage
    ├── hooks/                  # useServerNow, useEventSource, usePermission, useIdempotencyKey...
    ├── lib/                    # format/time/errors/permissions/validators/motion
    ├── styles/                 # tokens.css, base.css, markdown.css
    └── test/                   # MSW handlers, fixtures, render helpers
```

### 1.4 路由表

| 路径 | 页面组件 | 主要 Query | 权限/说明 |
|---|---|---|---|
| `/login` | `LoginPage` | 无 | 独立登录页(Gitea 网址 + 用户名 + 密码);本地账号校验密码哈希,否则服务端校验 Gitea `/api/v1/user`;含「立即注册」入口,登录后回跳 `next` |
| `/register` | `RegisterPage` | 无 | 独立注册页(Gitea 网址 + 用户名 + 邮箱 + 显示名称可选 + 密码/确认密码);创建本地账号并可选同步 Gitea Admin API,注册后自动登录 |
| `/` | 重定向 | `summary` | 已登录 → `/requirements`；未登录 → `/login` |
| `/requirements` | `RequirementsPage` | `['requirements','list',filters]` | 登录成员 |
| `/requirements/:id` | `RequirementDetailPage` | `['requirement',id]` + `['comments',{requirementId:id}]` | 登录成员；写操作按权限/仓库权限控制 |
| `/tasks/:id` | `TaskDetailPage` | `['task',id]` | 任务详情；多 binding 派发/建 PR |
| `/pulls` | `PullsPage` | `['pulls','list',filters]` | 登录成员 |
| `/pulls/:id` | `PullDetailPage` | `['pull',id]` + `['pull-diff',id,headSha]` | 登录成员；审批/合并/重跑/修复按后端权限 |
| `/runs` | `RunsPage` | `['runs','board',scope]` + `['host','status']` | 登录成员只读聚合 |
| `/runs/:id` | `RunDetailPage` | `['run',id]` | 登录成员；取消/重试按 requester/admin |
| `/repos` | `ReposPage` | `['repos',{include,query}]` | 登录成员；写操作按 repo 权限/admin |
| `/repos/:id` | `RepoDetailPage` | `['repo',id]` + 设置/成员信息 | 读：成员；配置：admin |
| `/assistants` | `AssistantsPage` | `['assistants']` + `['providers']` | 读：成员；编辑：admin（`can_edit`） |
| `/notifications` | `NotificationsPage` | `['notifications',{cursor,unread}]` | 仅本人 |
| `/settings/ssh-keys` | `SshKeysPage` | `['ssh-keys']` | 仅本人 |
| `*` | `NotFoundPage` | - | 工作台内 404 |

- 路由守卫：`SummaryProvider`（首屏 `GET /api/summary`）处于 `loading` 时显示全页骨架；`401` 跳 `/login?next=`；已登录访问 `/login` 重定向 `next || '/requirements'`。
- 路由切换后：`window.scrollTo(0,0)` 仅发生在 `pathname` 变化（不改 query 的同页筛选不滚顶），并更新文档标题；同页 Query/SSE 刷新不滚动、不移动焦点。
- 移动端：侧栏抽屉化（小于 900px），顶栏保留当前页标题、通知与用户入口；主内容 padding 缩小。

---

## 2. 设计系统与组件库

### 2.1 样式与 Token

- **Token 来源**：`prototype/styles.css` 的 CSS 变量（`--bg/--card/--surface-2/--surface-3/--border*/--text*/--primary/--brand-grad/--green-*/--amber-*/--red-*/--violet-*/--radius/--shadow*`）。
- 正式实现：
  - `styles/tokens.css` 保留同名 CSS 变量，增加 `[data-theme="dark"]` 覆盖；`index.html` 内联脚本读取 `localStorage('wb-theme')` 或 `prefers-color-scheme` 设置根元素 `data-theme`，避免首屏闪烁；
  - `tailwind.config.ts` 的 `colors/boxShadow/borderRadius` 映射到 CSS 变量（`var(--card)` 等），`darkMode` 针对 `[data-theme="dark"]` 配置；
  - 基础样式：`html { overflow-y: scroll; scrollbar-gutter: stable; }`、`font-feature-settings`、`::selection`、`:focus-visible`、细滚动条、`[id] { scroll-margin-top: 84px }`；
  - 数字类组件（Badge/Chip/Metric/计数/耗时/步进）统一 `font-variant-numeric: tabular-nums`；
  - 视觉禁止项：不引入与原型割裂的 UI 套件；不做大面积渐变/玻璃拟态堆叠；所有 hover/focus/disabled 状态成对定义（亮/暗均校验对比度）。

### 2.2 基础 UI 组件（`components/ui`）

| 组件 | 职责 / 关键 props | 可访问性 / 注意点 | 原型对应 |
|---|---|---|---|
| `Badge` | `tone: slate\|blue\|green\|amber\|red\|violet`、`dot`、`children` | 纯展示；状态文案由调用方给 | `WBUI.badge` |
| `Button` | `variant: primary\|ghost\|danger\|ai`、`size: sm\|md`、`loading`、`disabled` | 原生 `<button>`；`loading` 禁用并保留宽度防抖动；`type` 明确 | `WBUI.button` |
| `IconButton` | `icon`、`label`（必须）/`href` | `aria-label` + tooltip (`title`) | 顶栏铃铛/关闭按钮 |
| `PageHead` | `title`、`sub`、`actions` | 唯一 `h1`；actions 容器不换行溢出（省略号/换行策略） | `WBUI.pageHead` |
| `Card` / `CardHead` | `title`、`sub`、`actions`、`section` | 语义 `section`；标题层级 `h2` | `.card` / `.card-head` |
| `Modal` | `open`、`onClose`、`title`、`size`、`footer`、`initialFocusRef` | Portal 到 `body`；焦点圈闭 + 关闭后还原触发元素；Esc 关闭；`aria-modal` + `aria-labelledby`；打开时锁定 body 滚动并补偿滚动条宽度（或依赖全局 gutter） | `WBUI.modalHead` + `.modal` |
| `ConfirmDialog` | `title`、`content`、`confirmLabel`、`danger`、`onConfirm`、`pending` | 用于合并、应用建议、删除任务、删除 SSH key 等破坏/重要操作 | 原型 confirm 弹窗 |
| `ToastProvider` / `useToast` | `toast.success/info/warning/error(text, opts)` | 挂在根 Provider 外；`aria-live`、`role=status\|alert`；**单槽位 latest-wins**、同文案展示中合并(重启计时/进度)、不堆叠；悬停暂停、可关闭、进/出动画；用 `--toast-duration` 控制进度条 | `WBUI.Toast` |
| `EmptyState` | `title/description/action/small` | 容器宽度与终态一致 | `WBUI.empty` |
| `ErrorState` | `message`、`onRetry`、`code` | 不暴露后端内部细节；429/5xx 区分文案 | 原型缺省（正式必补） |
| `Skeleton` | `variant: text\|card\|table-row\|metric` | 仅用透明度/骨架脉冲；尺寸与终态一致 | 无 |
| `Field` / `Input` / `Textarea` / `Select` / `Checkbox` | `label`、`hint`、`error`、`required` | label `htmlFor`；`aria-invalid`/`aria-describedby`；错误文本与字段关联 | `.field` |
| `Chips` | 标签/状态集合 | 可换行；`tabular-nums` | `.chips` |
| `Metric` | `label`、`value`、`sub`、`used/max`、`tone` | 进度条宽度过渡；颜色对比 | `WBUI.metric` |
| `PhaseStepper` | `phases`、`current`、`labels` | 步骤可读文本 + `aria-current="step"`；动效遵守 reduced-motion | `WBUI.phaseStepper` |
| `CopyButton` | `text`、`label`、`copiedLabel` | 成功 `navigator.clipboard.writeText`，失败降级选中文本并提示；`aria-live` 提示 | clone 复制 |
| `Markdown` | `markdown`（只读） | `react-markdown` + `rehype-sanitize`；链接 `rel="noopener noreferrer"`；禁止 raw HTML | 评论/需求正文 |
| `FileDrop/Paste` | 文件选择 + 粘贴图片 | 客户端校验类型/大小与错误提示；上传中禁用提交 | 新建需求附件 |
| `RelativeTime` / `Elapsed` | `date` 或 `since/until` | 基于 `useServerNow()` 的 1s 局部刷新；以 `tabular-nums` 展示 | 评论时间/等待/运行耗时 |

### 2.3 业务组件（按领域）

| 组件 | 关键能力 / 数据来源 |
|---|---|
| `RequirementCard` | 标题/摘要/状态/计数；列表数据来自 `GET /api/requirements` |
| `AttachmentChips` | `parse_status` 状态 chip + 文档文本/图片 vision 提示 + 失败重试/错误；SSE `attachment.updated` |
| `RequirementProgress` | 服务端 `progress.submitted_pr` 驱动「到已提交 PR」进度条；canonical 状态 chips |
| `TaskCard` / `BindingCard` | canonical `task.status`；`source/edited` 标记；编辑/删除/新增任务入口；绑定的 `issue_state=creating/failed/open/closed`、派发/查看 PR/重试同步；`bindDraft` 本地选择 |
| `TaskEditModal` / `TaskCreateModal` / `TaskDeleteDialog` | `PATCH/DELETE /api/tasks/{id}`、`POST /api/requirements/{id}/tasks`；字段限制与 409 处理 |
| `CommentTimeline` / `CommentItem` | 需求聚合时间线（requirement + task）；结构化 payload 卡片；`reply_to` 引用；系统事件 |
| `RunPlaceholder` | `stream` payload：queued/running 的 phase 步骤条、`步 X/Y`、最新步骤、等待原因、队列位置；完成由结构化评论替换 |
| `CommentComposer` | @ 提及/快捷指令/上传；`Cmd/Ctrl+Enter` 发送；客户端幂等键；支持 scope 与权限提示 |
| `ReviewSummaryCard` / `FindingCard` | verdict/stale/chunked；severity/行号/建议；`open/fixing/accepted/resolved/dismissed`；Resolve/Dismiss/Reopen/接受修复操作状态 |
| `DiffViewer` | 后端结构化 diff 适配 `@git-diff-view/react`；文件折叠；受保护路径徽标；finding 锚点（按文件/行）；截断/二进制/加载失败降级 |
| `GateCard` | 渲染服务端 `gate.rows/reasons/needs_ack/ack_authorized`；受保护路径确认复选框（`ack_authorized=false` 禁止勾选并解释）；合并按钮 disabled+tooltip；合并确认弹窗调用 merge |
| `ChecksCard` | `required_checks` 与 `checks` 区分未配置/等待/运行中/失败；逐项结果；批量重跑（部分失败逐项展示）；`Capabilities` 降级隐藏重跑 |
| `RunBoard` / `HostOccupancy` / `QueueTable` / `RunningTable` / `TerminalTable` | `/api/runs?view=board` + `/api/host/status`；排队位次/四类等待原因/取消；运行进度/latest_step；耗时用 server clock |
| `RunDetailView` | `run_step` 时间线、截断展开、token 账本、artifact；`retry`/`retry-publish`/`cancel` 权限与 `failed_phase` 展示 |
| `BranchSelect` / `CreatePrDialog` | `GET /api/repos/{id}/branches` 异步加载/错误/空态；任务下拉 `GET /api/tasks?compact=1`；`POST /api/repos/{id}/pull-requests` 错误映射 |
| `AssistantCard` / `AssistantEditor` / `SkillEditor` | `GET /api/providers`（无 key）；`allowed_tools` 只读；保存带版本/`updated_at` 条件处理 409；Skill `.md` 前端读取后提交 `content_md` |
| `NotificationItem` | 未读态/类型标签/`payload.text`/点击先 mark read 再按 `payload.route`（站内白名单）跳转 |
| `SshKeyCard` / `SshKeyForm` | title/公钥校验、fingerprint、Gitea key 编号；删除二次确认；`clone_example` 展示 |

### 2.4 组件实现约束

- **单一事实来源**：服务端数据组件不做业务重算；如 `GateCard` 只渲染 `gate`，不自行计算 blocker/checks 结果；`TaskCard` 直接使用 `task.status` 与 `requirement_stage`。
- **受控/非受控边界**：表单使用受控输入；复杂列表项用 `React.memo` + 稳定 props，避免 SSE 更新导致整页重渲染。
- **组件不直接写全局状态**：跨页状态用 TanStack Query；UI 开关（弹窗/折叠/选中）留在归属 Feature 或 Context。
- **样式**：组件目录内不写裸全局 CSS（除 `styles/` 中全局规则）；工具类通过 Tailwind + CSS 变量组合，暗色不另写一套组件样式。

---

## 3. 数据层、SSE 与缓存

### 3.1 API Client（`api/client.ts`）

- `request<T>(path, options)` 统一：
  - 同源 `credentials: 'same-origin'`（`wb_session` HttpOnly Cookie 自动携带）；
  - 非 GET 自动加 `X-CSRF-Token`（token 来自 `GET /api/summary` 响应字段 `csrf_token`，见 `backend-data-plan.md §5.1`；若采用等价双提交 Cookie 则从可读 Cookie 读取，S0 联调确认）；
  - `Content-Type: application/json`，`FormData` 时**不设置** `Content-Type`（浏览器生成 boundary）；
  - 关键写操作支持 `Idempotency-Key`（客户端 `crypto.randomUUID()`，同一次用户意图复用；重试不换 key）；
  - 统一错误类型 `ApiError { status, code, message, details, requestId? }`；解析后端 `{code, message, details}`；网络错误归一化为 `NETWORK_ERROR`；
  - 401：通知 AuthProvider 失效 `/api/summary` 并跳 `/login?next=...`；403：保持当前页，Toast + 操作禁用态解释；409：返回结构化 `code` 供调用方处理；429：展示限流重试文案；5xx/502：Toast + 可重试态。
- 超时：GET 默认 15s、写操作 30s（上传按文件大小放宽）；组件卸载通过 `AbortSignal` 取消。
- 不做全局拦截重试写操作（按幂等键重试由调用方或显式“重试”按钮触发）。

### 3.2 Query Keys 与缓存策略

```ts
const qk = {
  summary: () => ['summary'] as const,
  me: () => ['me'] as const,
  requirements: (p) => ['requirements', 'list', p] as const,
  requirement: (id) => ['requirement', id] as const,
  timeline: (requirementId) => ['comments', 'requirement', requirementId] as const,
  comments: (scopeType, scopeId) => ['comments', scopeType, scopeId] as const,
  pulls: (p) => ['pulls', 'list', p] as const,
  pull: (id) => ['pull', id] as const,
  pullDiff: (id, headSha) => ['pull-diff', id, headSha] as const,
  runsBoard: (scope = 'all') => ['runs', 'board', scope] as const,
  run: (id) => ['run', id] as const,
  hostStatus: () => ['host', 'status'] as const,
  repos: (p) => ['repos', p] as const,
  repo: (id) => ['repo', id] as const,
  branches: (repoId) => ['repo', repoId, 'branches'] as const,
  tasksCompact: () => ['tasks', 'compact'] as const,
  task: (id) => ['task', id] as const,
  assistants: () => ['assistants'] as const,
  providers: () => ['providers'] as const,
  skills: () => ['skills'] as const,
  notifications: (p) => ['notifications', p] as const,
  sshKeys: () => ['ssh-keys'] as const,
};
```

| Query | staleTime | 说明 / 刷新 |
|---|---|---|
| `summary` | 30s | 首屏一次取回 `me + 计数 + provider_mode + server_time + csrf_token`；SSE 事件失效 |
| `requirements` / `pulls` | 15s | 列表 + 游标分页；对应 SSE 失效 |
| `requirement` / `task` | 5s | 详情聚合（tasks/bindings/progress/attachments）；`task.updated`/`binding.updated`/`attachment.updated` 失效 |
| `timeline` / `comments` | 0 + SSE | 游标分页；SSE 新评论/更新按 scope 局部合并或重拉当前页 |
| `pull` | 5s | 投影 + reviews/findings + gate + checks + required_checks + protected_hits；`pull.updated/finding.updated/check.updated/comment.*` 失效 |
| `pullDiff` | 60s | key 含 `head_sha`；超大/截断缓存同样 60s；切换 head 自动重新拉取 |
| `runsBoard` / `hostStatus` | 0（实时页） | 首次并行拉取；`run.updated` 失效 board + host；`host.updated` 只失效 host（节流） |
| `repos` | 30s | `include=branches,prs` 由服务端缓存分支；`repo` 配置修改后失效 |
| `branches` | 30s | 创建 PR 对话框打开时强制 `refetchOnMount: 'always'`，展示 loading/error |
| `assistants` / `providers` | 30s | 保存配置后失效 assistant + summary |
| `notifications` | 0 + SSE | 未读列表/游标；`notification.created|updated` 失效 summary + 列表 |
| `sshKeys` | 30s | 增删后失效 |

- QueryClient 默认：`retry: (failureCount, err) => err.status >= 500 && failureCount < 2`，`refetchOnWindowFocus: false`（内部工作台由 SSE 驱动；关键页面可见 `refetchOnReconnect: true`）。
- 所有 mutation 成功后：失效对应 Query（精确 key，不 `invalidateQueries()` 全清）；SSE 同时会带来服务端广播，做本地去抖/去重避免双请求。

### 3.3 SSE 客户端（`api/sse.ts` + `useEventSource`）

- 连接：单例 `new EventSource('/api/events')`（同源自动带 session cookie）；在 `SummaryProvider` 登录成功后建立，登出/401 关闭；页面隐藏时保持连接（EventSource 自动管理），浏览器硬限制 6 连接同域，全站仅 1 条。
- 事件信封：`{ id, type, ts, data }`；解析 `event.type` 分发到本地订阅表（Map<eventType, Set<handler>>）。
- 断线重连：
  - 浏览器自动重连；`onopen` 时（含重连成功）触发 `resync()`：失效 `summary` + 当前路由相关 Query（router 注册当前页失效策略），避免事件丢失造成陈旧；
  - 不做 `Last-Event-ID` 回放依赖；若后端后续提供可回放缓冲，再按 `id` 增量；
  - `onerror` 标记 `sseStatus='offline'`，启用兜底轮询（见 §3.4），恢复后停止。
- 失效/合并策略：

| 事件 | 处理 |
|---|---|
| `comment.created` / `comment.updated` | 需求/PR 时间线：优先按 `comment_id` 局部 upsert/合并 stream 字段（减少整页请求）；无法定位（新页/乱序）则失效对应 timeline/comments；占位评论状态驱动 `RunPlaceholder` |
| `run.updated` | 失效 `runsBoard` + `hostStatus` + `summary`；对应需求/PR 页失效相关 timeline/run 片段（局部更新占位评论状态/队列位置） |
| `binding.updated` / `task.updated` | 失效 `requirement(id)`、`task(id)`、`requirements` 列表、`summary`；草稿任务变化时更新评论 payload 展示（重拉 timeline 或局部替换） |
| `pull.updated` | 失效 `pull(id)`、`pulls` 列表、`repo` PR 列表（若已加载）、`summary` |
| `finding.updated` | 失效 `pull(id)`（findings 在 pull 详情中）；同时失效 `pullDiff` 若涉及 anchor 变化用 head_sha 自动键 |
| `check.updated` | 失效 `pull(id)`（checks 区域）；若当前查看 /runs 不影响 |
| `attachment.updated` | 失效 `requirement(id)`（或局部更新 attachments） |
| `notification.created` / `notification.updated` | 失效 `summary`（未读数）+ `notifications` 当前列表；可合并 100ms 批量 |
| `host.updated` | 只失效 `hostStatus`；若 SSE 节流（服务端 ≤2s）且页面不可见不处理 |

- 合并/节流：同一事件循环/50ms 内相同 queryKey 只失效一次；timeline 增量合并按 `created_at,id` 排序去重；SSE handler 不做重业务计算。
- 断线兜底轮询（仅 SSE 离线时）：`summary` 30s、`runsBoard`/`hostStatus` 10s、`pull` 检查 60s；SSE 恢复即刻停止轮询并全量同步一次。
- **实现红线(防止占位评论卡死)**:
  - `EventSource` 生命周期只能依赖稳定的登录态布尔值(`loggedIn`)与 `QueryClient`,**禁止依赖 `summary` 对象身份**;否则 summary 任意刷新都会重建 SSE 连接,导致完成事件 `comment.updated/run.updated` 在重连窗口丢失;
  - `onopen`(含重连)必须 resync 当前挂载的 queries;`task.updated/binding.updated/requirement.updated` 不失效 `summary`(仅 run/pull/notification 改变 summary 计数),减少无意义重连压力;
  - 额外轮询兜底:只要当前时间线仍存在 `payload.type='stream' && state∈{queued,running}` 的占位评论,每 2.5s 失效 comments + 当前需求/PR + runs + summary;完成后自动停止;
  - 展示防御:若占位评论仍是 stream 但关联 `run_summary.status ∈ {succeeded,failed,cancelled}`,不得继续显示旋转的「正在执行」,改为「运行已完成/失败 · 正在同步最终结果…」并链接 RunDetail。

### 3.4 服务端时钟与本地计时

- 每次响应带 `server_time`（或由 `summary` 代表）；`ServerClock` 记录 `offset = server_time_ms - Date.now()`（取首次值，不频繁校正；网络往返误差可接受）。
- `useServerNow(enabled = true)`：仅在 `enabled` 为真（存在 queued/running 行、运行中评论、等）时启动 1s interval；返回当前服务器时间；组件卸载/无活动项即停止，避免整页每秒重渲染。
- 所有「已等待 / 已运行 / 开始/结束相对时间」以组件级计算 + `tabular-nums` 展示；不写入全局 state，避免布局抖动（时间宽度固定 min-width）。
- 展示文本：<60s 显示 `N s`；<1h 显示 `m s`/`m`；过一天按本地日期格式（`Intl.DateTimeFormat`）；时区只用客户端本地时区展示，存储/传输始终 UTC。

### 3.5 变更（Mutation）与幂等

- 统一封装：`useApiMutation({ mutationFn, invalidate, onSuccess, onError, successMessage, errorMap })`；按钮提交中禁用；失败保留用户输入。
- **不乐观更新业务事实**：任务状态、Issue 状态、门禁、队列位次、findings 状态等一律等服务器响应/SSE 后失效重拉，避免回滚闪烁；仅允许纯本地 UI 反馈（按钮 loading、复制成功态、Toast）。
- `Idempotency-Key`：新建需求、评论/派发、绑定确认、任务新增/编辑/删除、accept-fix、重跑、合并、创建 PR、SSH 新增均由前端生成稳定 key 并传入；用户重复点击命中同一 key 或 `pending` 禁用。
- 乐观/占位本地：评论发送成功返回 `comment (+ run?)` 后本地插入时间线并滚动到底部；SSE 随后去重。不要把占位评论本地模拟成 `running` 长流程（真实运行状态来自服务端）。
- 错误处理矩阵：

| HTTP/错误码 | 前端行为 |
|---|---|
| 401 | 失效会话，跳转 `/login?next=...`，不保留敏感表单在 URL |
| 403 | Toast + 局部禁用/解释；不跳转 |
| 409 `TASK_LOCKED` / `TASK_NOT_DELETABLE` | 弹窗内错误条 + 重新拉取任务/需求数据；保留输入（若可编辑） |
| 409 `GATE_REJECTED` | 合并弹窗关闭并展示服务端 `reasons` 列表（Toast + 刷新 PR gate）；保留页面 |
| 409 `ACTIVE_RUN_EXISTS` / `OPEN_PR_EXISTS` / `ISSUE_CLOSED` | Toast/行内提示并给出跳转（run 或 PR/任务）；失效相关 Query |
| 409 版本冲突（assistant/skill） | 弹窗内提示“配置已被他人更新”，提供刷新后重新编辑 |
| 409 `CHECK_RUNNING` | 禁用重跑按钮 + 提示等待 CI 完成 |
| 502 / 5xx | Toast（可重试文案）+ 保留输入；列表显示 ErrorState + 重试 |
| 429 | Toast “操作过于频繁，请稍后再试”；停止自动重试 |

### 3.6 分页与加载态

- comments：共享 `useCommentTimeline` 请求 `GET /api/comments?...&limit=200`，返回 `{items,next_cursor,has_more,newer_cursor,has_more_newer,total,activity_count}`；顶部「加载更早评论」用 `before` 前置拼接，SSE 刷新后用 `after` 补齐新评论，按 id 去重合并需求页与 PR 页时间线；避免整表卸载导致滚动跳动（使用稳定 key,保留滚动锚点）。
- 主列表统一页码分页(共享 `Pager` 组件,服务端返回 `{items,total,page,page_size,total_pages}`):requirements / pulls / repos / notifications / SSH Key 默认 **10 条/页**;运行队列 `running` **5 条/页**(卡片较高),`queued` / `terminal` **10 条/页**;`/runs` 三个区块各自独立分页,页码变化触发对应 QueryKey 重取,SSE 仍按 `['runs']` 前缀失效;server 会夹紧越界页码,避免空页。
- 每个 Query 三态：`Skeleton`（同布局尺寸）、`ErrorState`（含重试）、`EmptyState`；`isFetching` 且已有数据时不显示全屏骨架，只在局部显示细进度/按钮状态，避免 CLS。
- 依赖多个 Query 的页面（如 PullDetail：pull + diff）用分块骨架分别占位；diff 独立加载，不阻塞头部/评论渲染。

---

## 4. 页面级实现

### 4.1 登录与 AppShell

- `/login`：独立居中登录页（不渲染 AppShell），表单三个必填字段:
  - `Gitea 网址`（`gitea_url`，placeholder `https://git.example.com`，客户端校验 `^https?://`，提示填写根地址不要带 `/api`/仓库路径；成功后保存到 `localStorage.wb-gitea-url`）；
  - `用户名`、`密码`（密码支持显示/隐藏切换，`autoComplete=username/current-password`）；
  - 提交按钮 loading 态「正在验证 Gitea 连接...」；错误在表单内 `role=alert` 展示（网址/用户名/密码必填与格式校验、`GITEA_AUTH_FAILED`、`GITEA_UNREACHABLE`、网络错误）；
  - `POST /api/auth/login` 请求 `{gitea_url, username, password}`；成功后 `setCsrfToken(res.csrf_token)`、清空 Query 缓存并跳转 `next`（`next` 仅接受以单个 `/` 开头的站内路径，否则回 `/requirements`）；`demo_fallback=true` 时 Toast 提示「未连接 Gitea,已使用演示登录进入工作台」；
  - 已有有效 session 时进入 `/login` 自动 `GET /api/summary` 并跳回 `next`；
  - 页面提示：服务端调用 Gitea `/api/v1/user` 校验身份，创建 HttpOnly 会话 Cookie，不保存密码；本地开发演示兜底可通过 `WB_ALLOW_DEV_FALLBACK=0` 关闭。
- `/register`:与登录页同一布局,字段:`Gitea 网址`(复用 `localStorage.wb-gitea-url`)、`用户名`(3-32 位字母/数字/下划线/连字符)、`邮箱`、`显示名称(可选)`、`密码`(8-128 位,显示/隐藏)、`确认密码`;客户端校验格式与两次密码一致;提交 `POST /api/auth/register`,成功后 `setCsrfToken`、保存 Gitea 网址、清 Query 缓存并跳 `next`;按响应 Toast 区分 `gitea_linked=true`(已同步创建 Gitea 用户)、`demo_fallback=true`(本地演示账号)、`local_only=true`(仅本地账号,未配置 Admin Token);错误在表单内展示(`USERNAME_TAKEN`、`GITEA_USER_EXISTS`、`GITEA_USER_CREATE_FAILED`、`GITEA_ADMIN_TOKEN_INVALID` 等);已有 session 自动跳回 `next`。
- `AuthProvider`：`GET /api/summary` 成功 → 写入 `me/csrf_token/provider_mode/server_time` 并启动 SSE；失败 401（`api` client 默认重定向 `/login?next=<current path>`）→ 未登录态；提供 `useAuth()`（role/isAdmin/isHuman）。
- 退出登录：顶栏用户胶囊旁「退出」按钮调用 `POST /api/auth/logout`（`noAuthRedirect`），成功后清 CSRF 与 Query 缓存并 `location.assign('/login')`。
- `AppShell`：侧栏（需求/运行队列/Pull Requests/代码仓库/助手与 Skill/通知/SSH Key）+ 顶栏（面包屑/主题切换/MockProvider 仅 `provider_mode=mock` 显示/通知铃铛+未读徽标/用户胶囊）。侧栏徽标计数来自 `summary` + SSE 失效，不用本地推算。
- 权限 UI：admin 才显示仓库设置/GC/助手与 Skill 编辑入口；非成员仓库操作按钮禁用并 title 说明服务端会拒绝；所有 UI gating 只是体验，后端仍强制校验。

### 4.2 需求列表 / 需求详情

**需求列表**
- 查询 `GET /api/requirements?cursor=&limit=&q=`；卡片展示 canonical 展示状态、标题、摘要、任务/PR/评论计数、作者与时间；
- 底部/触底分页；SSE `task.updated`/`pull.updated`/`comment.created` 失效列表计数可 500ms 去抖；“+ 新建需求”打开弹窗。

**新建需求**
- 表单：标题（必填）、描述（Markdown）、文件选择/粘贴图片；前端校验类型/大小（图片 ≤10MB、文档 ≤20MB，总 ≤50MB），显示待上传列表与移除；
- `POST /api/requirements`（multipart：`title`、`body_md`、`files[]`，带 `Idempotency-Key`）；上传中进度/禁用提交；成功后跳详情并失效列表/summary；
- 附件解析态：`AttachmentChips` 根据 `parse_status` 展示 `pending/parsing/ready/failed/skipped`，图片显示 vision 提示（取决于需求助手 `supports_vision`）；失败不阻塞查看，提供错误信息与刷新；SSE `attachment.updated` 更新。

**需求头部与进度**
- `GET /api/requirements/{id}` 返回聚合（requirement/attachments/progress/tasks/bindings/requirement_stage）；页面仅展示，不推导业务状态；
- 进度条展示 `progress.submitted_pr`（「已提交 PR」阶段），并行展示 canonical 状态 chips；注明「合并后 Issue 关闭才 task done，需求页进度统计到提交 PR」；
- 头部显示标题/正文（`Markdown` 安全渲染）/作者/时间/附件/状态。

**任务矩阵与人工定稿（核心交互）**
- 任务卡片字段直接取 API：`title/summary/source/edited_by/edited_at`（派生 `human_edited` 显示「人工已修改/人工新增」）、`status`、`requirement_stage`、suggestion、bindings、`open_pr_id`/`active_run_id`；
- `bindDraft`（本地待绑定选择）：仅保存用户尚未确认的仓库勾选；支持搜索 `GET /api/repos?query=`（或复用已加载列表）；“采纳全部 AI 建议”只把非 null 的 `suggested_repo_id` 加入草稿；确认时提交 `POST /api/requirements/{id}/bindings`（批量、幂等），成功后失效 `requirement(id)`/`summary`；**不本地伪造 issue_number**，展示 `issue_state=creating` 的“创建 Issue 中…”状态，SSE `binding.updated/task.updated` 更新为 `repo#number`；`failed` 显示 `issue_sync_error` + “重试同步”调用 `POST /api/tasks/{id}/sync-issues`；
- 派发入口：
  - 单 binding/多 binding → `POST /api/tasks/{id}/runs`（`{repository_id, comment?}`），或用 Dispatch 选择器弹窗选择 task+binding（需求页快捷派发）；按钮在 `issue_state!=open`、活跃 implement run、open PR（409 `OPEN_PR_EXISTS` 引导到 PR 页 accept-fix）时禁用/给引导；
  - 响应 202 后插入触发评论/占位评论到时间线（或失效 timeline）并 Toast；
- 人工管理：
  - + 新增任务：按钮打开 `TaskCreateModal`，`POST /api/requirements/{id}/tasks`（`source=manual,status=draft`）；成功后失效 requirement + timeline（系统评论），新任务无 suggestion 显示占位提示，需手动选仓库绑定；
  - 编辑：仅在 `status` 非 `done|closed` 且（需求作者/admin）显示可用；弹窗改 `title/summary/body_md`（≤120/500/20000），`PATCH /api/tasks/{id}`；409 `TASK_LOCKED` 提示并失效；绑定 open Issue 时后端会 outbox `issue.update_requested`，前端 Toast 说明；成功后失效 requirement/timeline；
  - 删除：仅无 binding/run/PR 的草稿显示入口；`ConfirmDialog` → `DELETE /api/tasks/{id}`；409 `TASK_NOT_DELETABLE` 提示；已绑定任务隐藏删除并 hint 使用关闭任务；
  - 拆解评论草稿区：`decomposition` payload 由服务端按 live task 字段回填并过滤已删除草稿；前端渲染「人工修改/人工新增」标记与空态引导；同时渲染 `feasibility`（ready/needs_clarification/infeasible → 待澄清/暂不可行徽标）、`analysis`、`questions` 列表、任务 `estimated_files/estimated_lines` 规模估算与 `split_reason`；非 ready 时不显示「去任务卡片」入口；不缓存旧快照。
- 任务详情页 `/tasks/:id`：绑定卡片（状态机 + 同步重试）+ 从分支创建 PR 按钮 + 评论/派发（多 binding 需选择仓库，支持 `continue_pr` 显式选项）；复用 `TaskCard`/`BindingCard`/`CommentTimeline` 组件。
- PR 详情页提供「@开发助手 继续修改 PR」快捷动作（调用 `POST /api/pulls/{id}/continue-pr`，提示输入指令并刷新时间线）；评论框同样支持 `@开发助手 continue_pr <修改指令>`；`dev_result` 根据 `mode=continue_pr` 显示「开发助手继续修改 PR」徽标。

**评论区与指令**
- 聚合时间线 `GET /api/comments?requirement_id={id}`：requirement + 子 task scope 评论统一展示；`before`/`after` 双向游标分页（默认最近 200 条）；SSE 增量合并；评论数/活动数使用服务端统计；
- 评论项：作者/avatar/bot handle/时间（本地时区）；`reply_to` 引用条；`Markdown` 正文；结构化 payload 卡片（decomposition/dev_result/review/diagnose）由服务端按 live 事实补全；
- DSH 开发 run 的 dev_result 额外包含 `engine=dsh`、`commit_sha`、`base_sha`、`session_id`、`tool_call_count`、`tokens`、`sandbox_image`（旧 LLM 路径缺省字段不展示）；
- 占位 stream：`queued` 显示等待原因 + 队列位置（从评论 run 摘要/board 数据），`running` 显示 phase 步骤条（`PhaseStepper`）+ `步 X/Y` + 最新步骤 + 进度条；`done` 后由结构化 payload 替换；`RunDetail` 链接展示完整 `run_step`；
- Composer：自动 `rows` 高度；@ 选择器（按 scope 可用助手，键盘/鼠标可操作）、快捷指令（仅插入文本，不绕过统一提交）；`Cmd/Ctrl+Enter` 发送；发送中禁用；`POST /api/comments`（`scope_type/scope_id/body_md/reply_to_id?`，`Idempotency-Key`）；成功后清空草稿、追加/失效 timeline 并滚到底部；错误保留草稿与 Toast/字段错误；
- 权限：非适用 scope 的 @ 指令由服务端返回引导评论（无 run），前端仍按时间线展示；bot 无 session 不可登录。

### 4.3 Pull Requests 列表 / 详情

**PR 列表 `/pulls`**
- `GET /api/pulls?state=&repo_id=&task_id=&cursor=&limit=`；行展示 title/#number/repo/branch/author/state、最新 review（verdict + stale）、checks mini（required_checks 语义：未配置 vs 等待 CI vs 运行/通过/失败）、更新时间；
- 筛选与分页通过 URL search params 持久化（分享/刷新可恢复），不丢失滚动位置；
- `pull.updated`/`check.updated`/`finding.updated` 去抖失效列表。

**PR 详情 `/pulls/:id`**
1. **头部与横幅**：`GET /api/pulls/{id}` 获取 title/head/base/author/source/merged_by/merged_at/merge_commit_sha、task/requirement 关联、`protected_hits`、`capabilities`；展示 manual/agent 来源、protected 命中警告、merged/closed 状态；提供“刷新 PR 状态”按钮调用 `POST /api/pulls/{id}/refresh`（loading/错误提示）。
2. **Diff**：独立 Query `GET /api/pulls/{id}/diff`（key 含 `head_sha`），`DiffViewer` 懒加载 `@git-diff-view/react` 适配结构化行（旧/新行号、add/del/ctx、binary/rename/truncated）；加载骨架同高，错误可重试；超限截断时展示 banner + 文件清单/降级文本；受保护文件显示 Badge；文件折叠状态保存在页面本地（Map<path, boolean>）；
   - findings 按文件/行映射；孤儿 finding 单列；stale review 的 finding 标注 reviewed commit 且禁用操作。
3. **评审与 findings**：最新 review 摘要卡（verdict/chunked/skipped/summary_md/stale）；历史 review 折叠；`FindingCard` 状态机：`open → fixing/accepted/resolved/dismissed`，操作：
   - Resolve/Dismiss/Reopen：仅人类 owner 且有 repo write、fresh review 才启用；调对应 POST，pending 禁用，成功失效 `pull(id)` + `summary`，错误 409 stale Toast；
   - 接受建议修复：选中带 `suggestion` 的 fresh open findings，点击“接受修改”打开确认弹窗（列出将应用的 finding/文件数、提示不新建 PR、旧 review 将 stale、不会自动复审）；确认调用 `POST /api/pulls/{id}/fix-findings`（`Idempotency-Key`），202 后关闭弹窗并失效 `pull`/`timeline`/`runsBoard`；进展通过评论占位 + findings `fixing` 呈现；失败/取消后重新拉取回 `open`；**绝不本地伪造新 review verdict**；
4. **服务端门禁**：直接渲染 `gate.rows/reasons/needs_ack/ack_authorized`；`protected_ack` 复选框仅在 `needs_ack && ack_authorized` 时可勾选，否则禁用并说明角色要求（`protected_ack_min_role`）；合并按钮 `disabled = !gate.allowed || pending`，禁用时展示 `reasons` 列表（tooltip/行内）；点击打开 `MergeConfirmDialog`，携带 `protected_ack`（若需）与可选 `override_reason`（仅后端允许时展示）；`POST /api/pulls/{id}/merge` → 成功 Toast + 失效 pull/pulls/summary/task/requirement；409 `GATE_REJECTED` 展示服务端 reasons 并刷新 gate；
5. **CI 检查卡**：`required_checks` 与 `checks` 由 API 返回；区分未配置/等待运行/进行中/失败；逐项显示 name/conclusion/run_version；批量重跑按钮：只要存在 `in_progress` 或 `Capabilities.rerun=false` 禁用；点击 `POST /api/pulls/{id}/checks/rerun`（仅传需重跑的失败项或由服务端筛选），展示 `results[]` 逐项成功/失败；SSE `check.updated` 与离线/未连接时 60s 轮询（`pull` 详情 Query）；
6. **评论/讨论**：PR scope 评论；@评审助手/@运维助手快捷发送经统一 `POST /api/comments`；服务端按 run_id 回填结构化 review/diagnose 卡片；Markdown 消毒；运行占位展示 phase 进度。

### 4.4 运行队列与 RunDetail

**运行队列 `/runs`**
- 并行 Query：`GET /api/runs?view=board&running_page=1&running_page_size=5&queued_page=1&queued_page_size=10&terminal_page=1&terminal_page_size=10` 与 `GET /api/host/status`；首屏骨架分行占位；
- Host 卡：槽位 / CPU（含超卖）/ 内存（含超卖）/ 模型并发四指标（`Metric`），公式、每用户 running 上限、工作区卷、镜像、worker 在线/心跳（以 `server_time` 计算 age）、`providers[]` 明细；
- 排队表：公平位次、Run/助手/类型、subject 链接、requester、四类等待原因文案（`user_quota/sandbox_slot/provider_semaphore/worker_busy`）、入队时间、已等待（`useServerNow` 1s tick，仅存在 queued 行时运行）、取消排队（requester/admin；`POST /api/runs/{id}/cancel`，成功后失效 board/host/summary；409 已被 claim 时刷新并提示）；
- 运行表：phase badge、`step_index/step_total`、`latest_step`、占槽位/不占槽位、worker、已运行时间、subject 链接；`RunPlaceholder` 与列表状态一致；
- 终态表：服务端分页每页 10 条，status/duration/error 摘要/链接；链接进 `/runs/:id`；运行中卡片每页 5 条、排队中每页 10 条，三个区块各自独立 `Pager`；
- 无演示“模拟排队负载”按钮；所有数据真实接口；SSE `run.updated` 失效 board/host，`host.updated` 失效 host；SSE 离线时 10s 兜底轮询；`running_page/queued_page/terminal_page` 分别驱动三个列表分页，兼容旧 `terminal_limit`。

**RunDetail `/runs/:id`**
- 当前实现:步骤来自后端真实 `run_steps`(含 `type/state/detail/duration_ms`:命令、exit code、耗时、stdout/stderr 摘要);`RunLog` 组件统一渲染阶段时间线与 Agent 工具轨迹：阶段步骤固定序号/状态/耗时/全宽对齐日志块，工具调用按 call 折叠展示、JSON 输入格式化、失败调用默认展开，支持全部/阶段/工具/失败筛选与全部展开；`/runs` 最近结束表展示失败原因摘要并可一键打开 `RunLogDrawer`（右侧抽屉，内部复用同一日志面板），RunDetail 页展示运行元信息、复制失败信息按钮与完整日志；运行队列宿主卡片显示沙箱运行时(Docker 容器 / Process 兜底)与 fallback 提示、真实 CPU/内存/工作区磁盘与镜像信息;开发完成评论显示沙箱模式与真实测试结论；
- 失败/取消评论由后端写入 `run_status/error/failed_phase/run_id`，评论卡片使用结构化失败样式，并提供「查看运行日志 → / 打开执行详情」直达 `/runs/:id`；所有非 stream 助手回复在存在 `run_id` 时也提供运行日志入口。
- 测试超时设置:任务卡片展示「测试超时 AI 建议/手动/继承默认」并可点击「修改」或任务编辑弹窗修改;派发弹窗提供本次 run 临时覆盖;运行详情展示测试超时、来源与测试命令。
- 日志保留状态：`RunDetail` 返回 `logs_expired/logs_truncated/logs_omitted`；`RunLogPanel` 在过期时展示「详细日志已过期」说明而不是伪造里程碑，在截断时展示 `notice` 步骤和省略条数提示。
- `GET /api/runs/{id}`：phase 时间线（prepare/execute/publish/finalize）、`run_step` 列表（llm/tool 输入输出按需展开、截断提示）、token 账本、artifact 下载、失败原因 `failed_phase/retryable/error`、关联评论/PR/requirement 链接、`step_count/max_steps_snapshot`；
- 操作：` canceled` 状态不可重试；`failed` 时显示“重新执行”（`POST /retry`）与 `failed_phase=publish` 时“重试发布（不重跑 AI）”（`POST /retry-publish`）；运行中可协作取消（requester/admin）；所有操作带 pending 与 409 处理（例如已被其他 worker requeue）；
- 大数据量：`run_step` 输出按步骤折叠 + 虚拟化/分页（若后端支持 cursor）；长日志/evidence 区固定最大高度 + 展开查看。

### 4.5 仓库 / 助手与 Skill / 通知 / SSH

**代码仓库 `/repos` 与 `/repos/:id`**
- `GET /api/repos?include=branches,prs&query=`：卡片展示 name/full_name/tags/description/clone URL 复制、默认分支、required_checks、protected_paths、分支 chips、PR 摘要；
- 分支加载来自服务端缓存（30–60s）；进入页面 loading/错误/空分支态；创建 PR 弹窗用 `GET /api/repos/{id}/branches` 强制刷新并展示 loading；
- “从分支创建 PR”：`BranchSelect`（排除默认分支、空态禁用提交）+ 可选任务下拉（`GET /api/tasks?compact=1`，数据量大时使用 searchable combobox）；`POST /api/repos/{id}/pull-requests`（`{head_branch, task_id?}`），成功失效 pulls/repos/PR 列表/通知，跳转 PR 详情；409 已有 PR/分支不存在按后端 `message/code` 弹窗内提示并提供打开已有 PR；
- 仓库设置（admin）：`GET/PATCH /api/admin/repos/{id}`（sandbox_image、required_checks、protected_paths、allow_partial_review、protected_ack_min_role）；`POST /api/admin/repos/sync` 手动同步（loading + Toast）；
- clone 地址使用服务端 `ssh_base`/`clone_example`；复制成功按钮态 + Toast，剪贴板拒绝时降级选中文本提示。

**助手与 Skill `/assistants`**
- `GET /api/assistants` + `GET /api/providers`；卡片展示名称/@bot/内置业务账号、provider/model、vision、工具白名单、skills 版本；`can_edit=false`（非 admin）时隐藏/禁用编辑与新建按钮；
- `AssistantEditor`：provider 下拉来自 `/api/providers`（模型列表随 provider 变化）、`allowed_tools` 只读 chips、system_prompt 文本域；提交 `PATCH /api/assistants/{id}` 带版本/`updated_at` 条件，409 展示冲突并让用户刷新；
- `SkillEditor`：名称、applies_to、Markdown 内容；支持本地读取 `.md` 填入文本域（前端校验 ≤32KB、文本文件；**不渲染/执行 skill 内容**）；保存 `POST /api/skills` / `POST /api/skills/{id}/versions`，生成新版本并更新绑定；成功失效 assistants/skills；提示旧 run 固定旧版本。

**通知 `/notifications`**
- `GET /api/notifications?cursor=&limit=&unread_only=`；列表项展示 `payload.text`、类型标签（按 `kind` 映射 run/review/ci/merge）、本地时间、未读点；
- 点击：先幂等 mark read（`POST /api/notifications/{id}/read`）+ 更新 summary 未读数，再按 `payload.route`（仅站内相对路径）`navigate`；无效/缺失路由仅已读不跳转；
- “全部已读”：`POST /api/notifications/read-all`，幂等返回更新数，Toast 成功/无未读 info；
- SSE `notification.created/updated` 更新 summary + 列表；分页/触底加载；离线兜底 30s 刷新 summary。

**SSH Key `/settings/ssh-keys`**
- `GET /api/me/ssh-keys` 展示 title/fingerprint/公钥摘要/Gitea key 编号/创建时间 + `clone_example`；
- 新增表单：title（≤64，默认 `my-key`）、公钥（OpenSSH 公钥文本，≤8KB；前端做前缀/格式预校验并明确拒绝私钥文本）；提交 `POST /api/me/ssh-keys`；服务端 409 重复指纹/422 解析失败映射到字段错误或 Toast；Gitea 5xx 错误提示可重试不乐观插入；
- 删除：`ConfirmDialog` → `DELETE /api/me/ssh-keys/{id}`（幂等），成功后失效列表并 Toast；不显示私钥输入入口；仅本人数据；
- 无 Gitea admin token 暴露；前端只展示 `gitea_key_id` 编号。

---

## 5. 表单与错误契约

| 表单/动作 | 客户端校验/交互 | 服务端错误映射 |
|---|---|---|
| 登录 | Gitea 网址必填且 `http(s)://` 开头;用户名/密码必填;提交中 loading;错误在表单内 `role=alert`;`next` 仅站内路径 | `400 GITEA_URL_INVALID/USERNAME_REQUIRED/PASSWORD_REQUIRED`;`401 GITEA_AUTH_FAILED`/`AUTH_FAILED`;`502 GITEA_UNREACHABLE`;网络错误 |
| 注册 | Gitea 网址/邮箱格式;用户名 3-32 位正则;密码 8-128 位;确认密码一致;提交中 loading;错误在表单内 `role=alert` | `409 USERNAME_TAKEN`;`409 GITEA_USER_EXISTS`;`400 GITEA_USER_CREATE_FAILED`/`USERNAME_INVALID`/`EMAIL_INVALID`/`PASSWORD_INVALID`;`502 GITEA_ADMIN_TOKEN_INVALID`/`GITEA_UNREACHABLE` |
| 新建需求 | 标题必填≤120；描述可空；附件白名单/大小/数量；上传中禁用提交；粘贴图片同名去重 | 413/415/422：字段/文件错误条；`IDEMPOTENCY` 重放返回已有需求则跳转 |
| 新增/编辑任务 | title 必填≤120；summary≤500；body_md≤20000；编辑时加载当前值 | `TASK_LOCKED`：提示状态不允许编辑并刷新；`404`：关闭弹窗刷新需求 |
| 删除草稿任务 | 二次确认；仅草稿无绑定展示按钮 | `TASK_NOT_DELETABLE`：弹窗内说明原因并刷新 |
| 确认绑定/同步 Issue | 选择非空；提交中锁定；已创建 bindings 幂等禁用重复项；任务已绑定后仓库选择器/确认按钮隐藏，显示「已锁定」与绑定仓库/Issue 号 | 409 `TASK_BINDING_LOCKED`：绑定已锁定提示并刷新；202 后仅展示 creating/failed 状态，不本地生成 issue 号；失败显示 `issue_sync_error` + 重试 |
| 派发开发 | 选择 task+binding；issue_state=open 且无活跃 run/PR；提交中禁用 | `ACTIVE_RUN_EXISTS`/`OPEN_PR_EXISTS`/`ISSUE_CLOSED`：行内/Toast + 跳转/刷新 |
| 评论/派发指令 | 非空；@ 插入；`Cmd/Ctrl+Enter`；发送中禁用 | 422 错 scope 显示服务端引导回复；429 限流 Toast；幂等复用 key |
| 接受建议修复 | 至少选 1 个 open + 有 suggestion + fresh 的 finding；确认弹窗 | `409 ACTIVE_RUN_EXISTS`/评审已过期/PR 非 open 按 `code` 提示并刷新；成功后不伪造 review |
| 合并 PR | gate.allowed 才可点；protected_ack 必须勾选；二次确认 | `GATE_REJECTED` 展示 reasons 并刷新；`409` 竞态刷新；`403` 提示角色/权限 |
| 重跑检查 | 有失败项且无 in_progress；按钮 loading；`results[]` 逐项展示 | 部分失败展示逐项错误；全部失败 502 展示可重试；`CHECK_RUNNING` 禁用 |
| 创建 PR | 分支必选（非默认）；任务可选；分支加载/空/错误态 | 分支不存在/已有 PR/无提交等后端错误在弹窗内显示并给出已有 PR 入口 |
| 助手配置 | provider 必须存在；model 必填；prompt 长度提示 | 409 版本冲突展示刷新提示；403 仅 admin |
| Skill | name 必填；`applies_to` 枚举；内容 ≤32KB 文本；本地 .md 读取错误 | 413/422 由服务端校验重复；409 版本冲突处理 |
| SSH Key | title≤64；公钥格式预校验 + 拒绝私钥文本；提交中禁用 | 409 指纹重复 / 422 解析错误 / 502 上游失败分别映射 |
| 全部已读/已读 | 幂等点击；无未读不显示 loading 死循环 | 401/403/5xx 按统一 Toast + 刷新 |

统一原则：
- 客户端校验只做体验，**服务端校验为唯一权威**；
- 弹窗字段错误显示在字段下（`aria-describedby`），跨字段/业务错误显示在弹窗顶部错误条，不可逆失败保留用户输入；
- 成功反馈用 Toast（`success`）+ 必要失效；破坏性/不可逆操作（merge/delete SSH/delete task/accept-fix）使用确认弹窗，不与 Toast 替代。

---

## 6. 权限、安全与可访问性

### 6.1 前端安全
- 认证：不在 `localStorage` 存 token；依赖 HttpOnly `wb_session` Cookie；`GET /api/summary` 提供 `csrf_token`（或双提交 Cookie）；所有非 GET（含 DELETE/PATCH）带 `X-CSRF-Token`；
- 退出登录：`POST /api/auth/logout` 后清空 QueryClient 与本地状态并跳 `/login`；
- XSS：`react-markdown` + `rehype-sanitize`（禁止原始 HTML、事件属性、`javascript:` URL）；服务端消息/评论文本通过 React 转义；禁止 `dangerouslySetInnerHTML`；
- 外部跳转：通知 `route` 仅允许以 `/` 开头的站内路径，不拼接外部 URL；外链 `rel="noopener noreferrer"`；
- 上传：客户端校验类型/大小并展示限制；服务端 magic bytes/大小/解析容器为准；不读取本地路径展示；上传接口不发送到第三方；
- 敏感信息：Provider key、Gitea admin token、bot token、Docker 信息永不出现在前端响应/Console/URL；错误 Toast 使用后端给用户文案（不透传堆栈/内部 URL）；
- 权限 UI 矩阵：
  - 需求/任务人工编辑与删除：需求作者或 admin；`done|closed` 不显示编辑；已绑定任务不显示删除；
  - 派发/接受修复/合并/重跑：需 repo write（UI 用 `summary`/资源响应里的权限字段；服务端最终校验）；
  - 助手/Skill/仓库设置/同步/GC：admin；
  - 取消 run：requester 或 admin；SSH：仅本人；通知：仅本人。
- 前端只是体验层：任何绕过 UI 的请求由服务端 401/403/409 拒绝并在前端走统一错误处理。

### 6.2 可访问性（A11y）
- Landmarks：`header/nav/main/aside`；每页唯一 `h1`，卡片标题 `h2`；跳过导航“跳到主内容”链接；
- 键盘：Tab/Shift+Tab 顺序合理；`Modal` 焦点圈闭并还原；Esc 关闭；Composer `Cmd/Ctrl+Enter` 发送；菜单/下拉支持 Escape 与方向键；可见 `:focus-visible` 轮廓（使用 `--ring`）；
- ARIA：模态 `role=dialog aria-modal`；关闭按钮/IconButton 必须 `aria-label`；Toast 容器 `aria-live=polite`，error 使用 `role=alert`；步骤条 `aria-current=step`；表单 `label for`、`aria-invalid`、`aria-describedby`；错误/加载状态通知屏幕阅读器；
- 颜色与对比：状态不仅靠颜色（同时有文字/图标）；亮/暗主题均满足 WCAG AA（≥4.5:1 正文）；
- 动效：严格遵循 `prefers-reduced-motion: reduce`（禁用页面/弹窗过渡、Toast 进出、进度动画，仅保留静态 spinner/最终状态）；禁止闪烁超过 3 次/秒；
- 缩放：200% 缩放不出现横向滚动破坏；最小可点击目标约 32px；中文/英文混排可读（`tabular-nums` 数字）。

---

## 7. UI 稳定性、动效与反馈

### 7.1 布局稳定性（强制验收，遵循 design §15）
- `html { overflow-y: scroll; scrollbar-gutter: stable; }` 全局预留滚动条槽；任何短页面（通知/空态/加载态）不得造成内容区/顶栏横向位移；
- 数字/徽标/耗时/步进使用 `tabular-nums`；按钮 loading 保持固定宽度（图标替换文本或 aria-busy 不改变宽度）；
- 加载/空/错误态使用与终态同布局的 `Skeleton` / `EmptyState` / `ErrorState`，禁止高度突变推动滚动条；列表分页加载保持滚动锚点；
- 仅路由 pathname 变化滚顶；同页 Query/SSE 刷新不滚顶、不移动焦点、不重置展开/折叠/表单草稿；
- 模态/浮层 Portal 到 body；打开时锁 body 滚动并补偿滚动条宽度（或依赖全局 gutter）；关闭后恢复焦点与滚动位置；
- 避免整页重渲染：每个 Feature 用独立 Query hooks；run 进度/时间等只订阅对应组件的 selector/hook；SSE 失效精确到 queryKey；列表行稳定 `key`。
- 验收：Playwright 几何断言——长→短→长路由切换、已读徽标变化、run 步进、弹窗开合后 `.content` 宽度、顶栏右侧位置、侧栏宽度像素级不变；Lighthouse CLS < 0.1（目标 0）。

### 7.2 动效基线（来自原型并迁移到正式组件）
- 时长/缓动：页面进入 280ms `cubic-bezier(0.22,1,0.36,1)`；模态 overlay 180ms fade + modal 260ms translateY(10px) + scale(0.985)；Toast 进入 260ms / 离开 180ms；指标/进度条过渡 250–400ms；排队圆点 pulse 1.7s；**仅用 `opacity/transform`**，不对 `width/height/top/left` 做动画；进度条统一为固定宽度轨道 + 内部填充 `transform: scaleX(0..1)` + `transform-origin: left center`，比例变化用 `transition: transform`，避免触发布局重排；
- 路由切换：仅 pathname 变化时触发页面内容进入动效；同路由筛选/刷新/SSE 不触发；
- 弹窗：仅首次打开触发进入动效；弹窗内状态切换（如分支 loading→ready）不重播；关闭动画可在 `Modal` 内部实现后卸载；
- Toast：由 `ToastProvider` 管理，独立 DOM 层（React Portal 或独立 root）不受页面重渲染影响；**单槽位 latest-wins（同屏最多 1 条，不堆叠）**：相同类型+文案展示中再次触达时只重置计时/进度条，不新建节点；不同反馈立即替换旧反馈并清理旧定时器；悬停暂停倒计时，进度条依据 `--toast-duration`；
- 所有动效可在 `prefers-reduced-motion` 下降级，并避免因动画影响布局/可点击性。

### 7.3 Toast 契约（正式前端）
- API：`const { success, info, warning, error } = useToast()`；`toast.success(text, { duration?, action? })`；默认时长 success/info 2600ms，warning 3400ms，error 4200ms；
- 结构：图标 + 文本 + 关闭按钮 + 进度条；`role=status`（error 用 `alert`）；`aria-live` 容器挂在根节点；
- 触发规范：
  - success：保存配置/Skill、任务新增/编辑/删除成功、创建 PR、已合并、复制 clone、SSH 新增/移除、全部已读有更新；
  - info：轻量操作提示（如“正在创建 Issue…”只用行内状态，不刷 Toast 重复；“没有未读通知”时“全部已读”按钮直接禁用，不触发 Toast）；
  - warning/error：权限/门禁/过期/冲突/校验阻断、网络 5xx；
  - 表单字段错误优先在弹窗内展示；Toast 作为跨区域/轻量反馈；
- **防风暴约定**：
  - 同屏最多 1 条（单槽位 latest-wins）；新反馈替换旧反馈并清理定时器，不排队历史确认消息，不堆叠；
  - 相同 `type + text` 在展示中再次触发 -> 复用当前节点并重启计时/进度条；
  - 可重复触发的操作必须有防复点：全部已读在 `unread=0` 时禁用；复制按钮在「已复制」1.5s 内置为忙碌禁用；提交/保存类按钮在请求中禁用，表单错误只做行内提示，不刷 Toast；
  - 连续的不同动作以「最新反馈为准」覆盖旧 Toast（默认 latest-wins；不排队、不保留历史确认消息）；
  - 销毁时清理定时器；悬停暂停并保留剩余时间（实现上暂停 CSS 进度与定时器）。

---

## 8. 性能与包体

- 路由级 `React.lazy` 拆分：`PullDetailPage`（含 `@git-diff-view/react` 懒加载）、`RunDetailPage`、`AssistantsPage` 等；首屏只加载 AppShell + 列表/详情基础组件；
- 目标：首屏关键 JS（gzip，不含按需 diff 库）≤ 300KB；按需 chunk 单独预算；CI 监测（`vite build --report` / size-limit）；
- Query 缓存与精确失效：SSE 批量去抖（≤50ms/同 key 合并）；避免一个 `run.updated` 触发整棵树失效；`refetchInterval` 仅在 SSE 断开/PR 开放轮询 checks 时启用；
- 列表：需求/PR/通知 cursor 分页；“加载更多”保持滚动位置；长评论/run 轨迹按块折叠或虚拟化（若引入虚拟列表，保持 DOM 行高稳定避免 CLS）；
- 渲染：图谱/代码区用 `React.memo` + 稳定 props；避免在 `render` 内创建大对象/匿名组件；composer 草稿状态仅局部更新；
- 资源：图片/附件缩略图 `loading="lazy"`；diff 与 run 日志大文本按需展开；避免每次 keystroke 触发全局 Query 失效；
- 观测（前端）：错误边界上报 `requestId`（若有）、Web Vitals 平滑采样；内部工作台可先仅记录 Console/metrics 上报。

---

## 9. 测试与验收

### 9.1 单元/组件测试（Vitest + RTL）
- `lib/format`：时区/耗时/RFC3339、`server_time` 偏移、`tabular-nums` 数字格式化；
- `api/client`：错误归一化、401/403/409 分支、CSRF/幂等 header、FormData 不设 Content-Type；
- 基础组件：Button loading/disabled、Modal 焦点圈闭/Esc/还原/滚动补偿、Toast 堆叠/去重/自动关闭/悬停暂停、Field 错误关联、PhaseStepper、Metric、Markdown 消毒（raw HTML/`javascript:`）；
- Feature 组件：TaskCard 状态/按钮权限矩阵、BindingCard `creating/failed/open/closed`、FindingCard 状态机/409、GateCard 直接渲染服务端 rows、ChecksCard required_checks 区分、Composer @/发送幂等、Notification 路由白名单；
- `useServerNow`：仅有活动行才 tick；卸载清理；无整页重渲染。

### 9.2 契约测试（MSW）
- 用 `backend-data-plan.md §5` 的真实 JSON fixture mock 所有端点与 SSE；每个页面 Query 键/失效映射断言（触发 SSE 后只失效预期 key）；
- 覆盖错误响应 `{code,message,details}`（409 TASK_LOCKED、TASK_NOT_DELETABLE、GATE_REJECTED、ACTIVE_RUN_EXISTS、OPEN_PR_EXISTS、CHECK_RUNNING、版本冲突）、分页 cursor、文件 multipart；
- SSE 重连：`EventSource` mock 断线→重连触发 resync + 离线轮询开关。

### 9.3 E2E（Playwright + 真服务/MockProvider）
- 黄金路径：登录 → 新建需求（含附件上传/解析态）→ 拆解 → 人工编辑/新增/删除草稿任务 → 批量绑定观察 `creating→open` → 派发 → 队列/运行进度 → PR 详情（diff/评审/findings）→ resolve/dismiss → accept-fix（stale）→ 手动复审 → CI 失败/重跑 → 合并 → task/requirement 状态 → 通知/已读；
- 权限/异常：非 admin 改配置 403、非需求作者改任务 403、done 任务编辑 409、已绑定删除 409、门禁未过合并禁用、check 运行中重跑禁用、Gitea/网络 5xx 重试态、SSE 断开兜底；
- 稳定性与可访问性：路由长→短→长几何断言（contentW/rightX/sidebarW 不变）、弹窗开合无滚动条跳动、键盘走查（Tab/Esc/Cmd+Enter）、axe 扫描无 critical 违规、`prefers-reduced-motion` 下无动画依赖；
- 视觉回归：亮/暗主题关键页面截图（需求详情/PR 详情/运行队列/通知/弹窗/Toast 堆叠）。

### 9.4 验收门（按阶段）
- 每个页面：所有字段来自 API（无 mock 依赖）；加载/空/错误/权限四态完整；SSE 事件后数据正确刷新且不重播动画；
- 全局：CLS < 0.1（目标 0）、首屏无白屏/无主题闪烁、无控制台 error/warning、无危险 HTML 注入路径、键盘可达所有操作、401/403/409/5xx 均有明确用户反馈。

---

## 10. 实施阶段（对齐 tech §9 垂直切片）

| 阶段 | 范围 | 验收 |
|---|---|---|
| **F0 脚手架与设计系统** | Vite+TS+React+Router+Query+Tailwind tokens；AuthProvider/SummaryProvider；`/login`；`AppShell`；`Modal/Toast/Button/Badge/Field/EmptyState/ErrorState/Skeleton`；`api/client`（CSRF/错误归一化/幂等）；SSE 连接骨架；布局稳定性基础（gutter/tabular-nums/主题脚本） | 登录态/未登录路由守卫；亮暗主题无闪烁；组件 Story/test；Toast/Modal 键盘与 aria 测试；滚动条切换无位移 |
| **F1 只读页面** | 需求列表/详情骨架；PR 列表/详情（无写操作）；仓库列表；助手只读；通知列表；SSH 列表；`useServerNow` | 页面数据来自真实 API/MSW；骨架/空/错误态；分页/滚动保持；几何稳定性断言 |
| **F2 需求与评论主链路** | 新建需求+附件上传/解析态；任务编辑/新增/删除；拆解评论/结构化卡片；Composer/mention/快捷指令；绑定确认（creating→open）；派发；任务详情页 | 能完成 拆解→人工定稿→绑定→派发→时间线占位进度；409/权限处理；SSE 局部更新 |
| **F3 PR 评审/门禁/CI/修复** | `DiffViewer`（`@git-diff-view/react` 适配）；findings 操作/accept-fix；服务端 Gate（ack/merge）；Checks 重跑；PR 评论与结构化卡片；create PR 弹窗/分支态 | 评审→findings→accept-fix stale→复审→CI 失败/重跑→合并全链路；门禁/错误码/竞态处理；大 diff 截断降级 |
| **F4 运行队列与 RunDetail** | `/runs` board + host 卡片 + 排队/运行/终态表 + 取消 + 本地计时；`/runs/:id` 步骤/日志/retry/retry-publish | 资源感知调度数据展示正确；四类等待原因/权限取消；SSE/离线兜底；无演示按钮 |
| **F5 配置与辅助页** | 仓库管理/同步/建 PR、助手/Skill 编辑（版本冲突）、通知已读/跳转、SSH 增删、provider 列表 | admin gating；409 冲突处理；`.md` 读取/校验；通知 route 白名单；Toast 反馈完整 |
| **F6 硬化与交付** | 性能拆包与预算；可访问性修复；E2E/视觉回归/axe；错误边界；慢网/SSE 断线演练；文档与组件清单 | 9.4 验收门全绿；上线检查清单（CSP/headers/压缩/缓存/浏览器支持）通过 |

---

## 11. 原型 → 正式前端迁移清单

| 原型（`prototype/`） | 正式前端 |
|---|---|
| `index.html` hash 入口 + 内联主题脚本 | `web/index.html` 主题脚本 + Vite React 入口；BrowserRouter + Nginx SPA fallback |
| `data.js` 静态数据/mock 脚本/内存状态 | 无静态 mock 进入生产；MSW 仅测试；服务端 API/SSE 数据 |
| `components.js` WBUI 字符串组件 | `components/ui` + `features/*` 的 React 组件（同构视觉语义：Badge/Button/PageHead/ModalHead/EmptyState/Metric/PhaseStepper/Toast） |
| `app.js` `render()` 全量 `innerHTML` 重绘 | React 组件树 + TanStack Query + SSE 精确失效/局部合并；无整页重绘 |
| `toast()` 单条 state + 定时器 | `ToastProvider`/`useToast`（Portal 层、4 类型、堆叠、进度/暂停/关闭/去重、aria-live） |
| 页面/弹窗 CSS 动画（路由/弹窗变化时触发） | 等价 `pageIn`/`overlayIn`/`modalIn`，按 pathname/modal identity 守卫，重渲染不重播；reduced-motion 降级 |
| 原型 `computeGate` / mock `deriveTaskStatus` / 本地 queue 排序 | 全部改由服务端返回（gate、canonical status、requirement_stage、queue_position、wait_reason）；前端仅展示 |
| 自定义 mock diff / findings 卡片 | 后端结构化 diff → `@git-diff-view/react` 适配 + Finding 面板；真实 findings 状态机与 stale 校验 |
| 全局滚动条修复 / tabular-nums / 稳定容器 | 纳入 `styles/tokens.css` + 组件规范与 Playwright 几何回归 |
| 原型按钮/表单错误提示（局部 inline + 单 toast） | 统一 `ApiError` 映射 + 字段错误/弹窗错误条 + Toast 类型规范 |

> 原型保留为“高保真交互参考”；设计/前端实现以本文件与 `design.md`/`tech-implementation.md` 为准，避免从原型把 `render()` 全量重绘、mock 数据或演示开关带入正式代码。

---

## 12. 联调与 S0 待确认（前端相关）

1. **CSRF 下发与登录链路**：`POST /api/auth/login` 与 `GET /api/summary` 均返回与 session 绑定的 `csrf_token`，前端 client 统一注入 `X-CSRF-Token`；对应 `POST /api/auth/login` 校验、会话过期 401 跳 `/login`、CSRF 失败 403 与退出登录链路在 S0 用真 Gitea 联调验证。
2. **Gitea 凭据校验与网络边界**：服务端 `GET {gitea_url}/api/v1/user` Basic Auth 4s 超时/自签证书/重定向行为；若浏览器需直连 Gitea 登录页或启用可选 OAuth2，再验证 Nginx allowlist、`next` 回跳与 Cookie Path/Domain/SameSite。本地演示兜底只在 Gitea 不可达且 `WB_ALLOW_DEV_FALLBACK != 0` 时生效，Gitea 返回 401/403 不得兜底。
3. **SSE 经 Nginx**：`proxy_buffering off`/`X-Accel-Buffering: no`、`proxy_read_timeout` 延长、心跳（15s）、断线重连与 `onopen` resync；离线轮询切换；多标签页单连接行为。
4. **结构化 Diff 适配**：后端统一 diff 行字段（`old_line/new_line/type`）与 `@git-diff-view/react` 输入映射；重命名/二进制/截断/大文件行为；finding 行号锚点与文件折叠交互。
5. **分支与建 PR**：`GET /api/repos/{id}/branches` 的真实返回（分页/保护分支/刷新耗时）；既有 PR 分支错误码到前端文案的映射。
6. **附件上传**：multipart 字段名与大小限制（总 ≤50MB / 单文件 10/20MB）、上传进度实现（`XMLHttpRequest` 或 fetch 流）、粘贴图片文件列表与解析状态 SSE。
7. **权限字段**：PR/任务/仓库响应中返回足够的权限字段（`can_edit`/`repo_perm`/`is_human`/`ack_authorized`/`Capabilities`），避免前端猜测；`/api/summary` 的 `role/repo` 权限来源需与后端一致。
8. **Markdown/内容安全**：`rehype-sanitize` 白名单与后端接受范围对齐；评论/需求含代码块、表格、链接、图片的安全渲染；CSP 允许样式而不允许内联脚本。
9. **大列表/性能**：PR diff、run_step、comments 的最大返回规模与截断字段；长列表虚拟化阈值；首屏 JS 包体实测。
10. **浏览器矩阵**：Chromium/Safari/移动端 Safari 的 `EventSource`、`scrollbar-gutter`、`color-mix`/样式降级（Toast/图标色使用 fallback）；`prefers-reduced-motion` 行为验证。

---

## 13. 与既有文档的关系

- `docs/design.md §15`：UI 稳定性的产品/验收原则；本文件 §7 给出前端实现细节。
- `docs/tech-implementation.md §1/§5`：技术选型与页面摘要；本文件将其扩展为可直接开发的目录、组件、hooks、QueryKey、SSE/缓存/表单/测试方案。
- `docs/backend-data-plan.md §5`：页面 API 契约与 JSON 示例；本文件 §3/§4 与其字段/端点和错误码保持一致。
- 新增或修改前端相关行为时，应同步更新本文件、`tech-implementation.md §5` 与 `backend-data-plan.md` 对应页面/接口章节。
