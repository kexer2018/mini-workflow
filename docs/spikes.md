# DSH 开发助手沙箱化可行性验证

日期：2027-01-01  
验证环境：macOS / OrbStack Docker（Linux 容器 `linux/arm64`，内核 `7.3.7-orbstack`）、Mini Workflow 当前代码。

## 结论

**可行，可以继续推进 DSH 作为开发助手运行时，但不能直接复用现有 `wb-sandbox:v1.4.2` 镜像和当前 `Service` 里的宿主 `runDSH` 执行方式。**

必须在容器内运行 DSH，并补齐以下基础设施：

1. 沙箱镜像升级到 Node 24 + glibc 基础镜像，并安装 `@deepseek-ai/dsh@>=0.4.0-rc.2`；
2. 容器 `Exec` 支持流式读取 NDJSON，而不是当前 `Sandbox.Exec` 的一次性 64KB 截断输出；
3. DSH patch 增加可写开发 preset（`workspace-write` + `approval: never`），启用 `tool-bash`；
4. 为 DSH run 单独配置网络/代理策略，不能全局把普通沙箱打开到 `bridge`；
5. 把 `.git` 元数据移出可写 Agent 工作区，或增加额外保护，防止 DSH bash 修改 `.git`。

## 已验证结果

### 1. DSH 版本与协议

| 项目 | 结果 |
|---|---|
| 宿主当前 `dsh` | `0.1.0-rc.6`，**不支持** `--json` / `--permission-mode` / `--approval-policy` / `--session-id` |
| npm 当前版本 | `@deepseek-ai/dsh@0.4.0-rc.2` |
| `0.4.0-rc.2 --profile headless --help` | 支持 `--json`、`--permission-mode`、`--approval-policy`、`--session-id`、`--add-dir` |
| Node 要求 | `^24.22.3 \|\| >=26.13.1` |
| 现有沙箱 Node | `v22.22.2`，不满足要求 |

`0.4.0-rc.2` 的 `--json` 实测事件流包含：

- `session`
- `status`（`turn_start` / `step_start` / `step_end`，其中 `step_end` 带 `usage` token 统计）
- `text`
- `tool_call`（`callId`、`tool`、`input`）
- `tool_result`（`callId`、`status`、`result`、`error`）
- `final`（`sessionId`、`reason`、`text`）

DSH 自身对普通事件有 32KB 行上限、8KB 字符串上限；`final` 事件豁免限长。当前 `internal/service/dsh_runner.go` 的 `dshStreamEvent` 只解析了部分字段，开发场景需要扩展解析 `status/tool_call input/tool_result/error/usage`。

### 2. 镜像与依赖

现有 `wb-sandbox:v1.4.2`：

- Alpine / musl；
- Node `v22.22.2`，Go `1.24.13`；
- 没有 DSH，没有 git，没有 bash（Alpine 只有基础 shell）。

实测在 Node 24 Alpine 中安装 DSH `0.4.0-rc.2` 失败：

```text
koffi prebuilt unavailable; rebuilding from source
CMake does not seem to be available
```

在 `node:24-bookworm-slim`（glibc + Node 24.24.0）中安装成功，`node_modules` 约 **834MB**，并包含 Linux arm64 原生 binding：

- `node-addon-require-builtin-linux-arm64-gnu`
- `@deepseek-ai/node-addon-system-linux-arm64`
- `@koromix/koffi-linux-arm64`
- `@vscode/ripgrep-linux-arm64`
- 其它可选依赖（如 sharp/libreoffice/sherpa-onnx）。

建议使用 Debian/glibc 作为统一基础镜像，并在构建阶段为目标架构安装 DSH；不要将宿主 macOS 的 `node_modules` 挂载进容器（宿主安装只有 darwin binding）。后续需要评估裁剪 DSH 可选依赖，控制镜像体积。

### 3. 容器内运行 DSH

在 `node:24-bookworm-slim` 容器中以如下约束运行：

- `--read-only` rootfs
- `--cap-drop ALL`
- `--security-opt no-new-privileges`
- 非 root UID（宿主 UID）
- `--network bridge`
- workspace bind mount 到 `/workspace`
- `/tmp` tmpfs

结果：

- `dsh --version` 输出 `0.4.0-rc.2`
- `dsh --profile headless --help`、`--dump-config` 正常
- DSH patch 使用 `@deepseek-ai/dsh-llm-pi-ai/provider` 接入 mock OpenAI-compatible 服务成功
- 普通 prompt 输出完整 NDJSON 事件流，`usage` 正确出现
- `workspace-write` 模式下：
  - `write` 工具可写 `/workspace/probe.txt`
  - `bash` 工具可在 `/workspace` 执行命令并创建文件
- `read-only` 模式下：
  - `write` 返回 `FS_SANDBOX_DENIED`
  - 工作区文件未创建
- DSH 事件与工具结果通过 stdout NDJSON 正常输出，stderr 为空。

#### 临时目录 noexec 关键问题

DSH 的 native binding loader 会把 `.node` 复制到 `os.tmpdir()` 再 `dlopen`。当前沙箱容器的 `/tmp` 是 `noexec`，会报：

```text
failed to map segment from shared object
```

验证通过的方案：

- tmpfs 改为允许执行：`--tmpfs /tmp:rw,nosuid,exec,...`
- 或设置 `TMPDIR` 到可执行的工作区子目录（如 `/workspace/.tmp`，需清理且防止进入 diff）。

当前 `internal/sandbox/docker.go` 的 `Tmpfs` 配置是 `rw,noexec,nosuid,size=256m`，需要为 DSH 调整或提供专用可执行临时目录。

### 4. DSH 内部沙箱

容器内无法使用 `unshare -Ur`（`Operation not permitted`），也没有 bwrap；但 DSH 的 Linux sandbox 链首选 bwrap，其次 Landlock。

实测 `@deepseek-ai/node-addon-system-linux-arm64/bin/landlock-run --probe`：

```text
landlock: fully enforced
```

因此在当前 Docker 约束（`CapDrop ALL`、`no-new-privileges`、默认 seccomp）下，DSH 可以使用 Landlock runner 完成 `workspace-write` 约束。需要注意：

- 依赖目标 Linux 内核支持 Landlock，且容器 seccomp 允许 Landlock syscall；
- 如果运行环境不满足，DSH 会 fail closed（`SANDBOX_UNAVAILABLE`），不能静默降级为无限制执行；
- 外层 Docker 沙箱仍然是最终安全边界，DSH 内部沙箱是额外一层文件写边界。

### 5. 网络与凭据

- 容器 `network=none`：`fetch api.deepseek.com` 失败；
- 容器 `network=bridge`：
  - `api.deepseek.com` 可达（无认证返回 401，说明网络路由可达）
  - `host.docker.internal:8080` 可达（200）
  - mock LLM 服务通过 `host.docker.internal:19090` 可访问
- 当前 `DockerRuntime` 默认 `NetworkMode=none`；开发助手不能沿用全局 `WB_SANDBOX_NETWORK=bridge` 直接放开所有沙箱，应为 DSH 单独配置网络或代理/egress allowlist。
- provider key 通过 `Exec` 的进程环境传入即可，不应写入镜像或 workspace；实测 `WB_DSH_PROVIDER_KEY` 注入后 DSH 可访问 mock provider。

## 需要改造的接口

### 1. Sandbox 流式执行

当前 `Sandbox.Exec`：

- Docker 实现 `io.ReadAll(LimitReader(resp.Body, 4MB))`；
- 返回前做 64KB 截断；
- 不支持长时间运行中逐行消费 stdout。

DSH 开发 run 是长时进程且需要逐事件推进 `run_steps`，因此需要新增类似：

```go
StreamExec(ctx context.Context, lease *Lease, req ExecRequest, onLine func([]byte) error) (ExecResult, error)
```

要求：

- Docker `exec` attach 流式读取；
- stdout/stderr 分流；
- 单行上限（与 DSH 事件上限配合）；
- ctx 取消/超时触发 `Abort`；
- 输出总量上限，不把完整日志留在 Go 堆；
- 与现有 `runDSH` 的事件解析复用。

### 2. DSH patch 开发 preset

当前 `buildDSHPatch` 只定义：

```yaml
wb-readonly:
  sandbox: read-only
  approval: never
```

并且禁用 `tool-bash`、`tool-web`、`tool-jobs`、subagent 等。

开发模式需要单独生成：

```yaml
wb-dev:
  sandbox: workspace-write
  approval: never
```

并启用 `tool-bash`（保留 `tool-web`/subagent 禁用或按策略放开）。DSH 0.4 的默认工具已包含 `read` / `write` / `edit` / `apply_patch` / `grep` / `glob` / `bash`，与现有设计中的工具契约基本对应。

### 3. 工作区与 Git 边界

DSH 在 `workspace-write` 模式下对整个 `/workspace` 可写。若 workspace 中包含 `.git`，`bash` 可能修改 `.git` 配置、hooks、refs；即使宿主最后扫描 diff，也不能完全信任被 Agent 改过的 Git 元数据。

建议开发 run：

- 宿主从仓库快照准备**不含 `.git`** 的源码工作区给 DSH；
- 宿主另持有只读/受控的 Git mirror，负责计算 diff、受保护路径校验、commit、push、PR；
- 或使用 DSH 的 `--add-dir` 明确授权独立 Git 目录，但需要相关安全审查；默认不把 `.git` 放进 Agent 可写根目录。

### 4. 镜像与启动参数

建议新增一个开发助手镜像或升级通用镜像：

- 基础：Debian/glibc + Node `>=24.22.3`
- 安装：DSH `0.4.0-rc.2`、bash、git、Go/Node/Python 等仓库所需工具
- 运行：
  - rootfs read-only
  - workspace writable
  - `/tmp` 可执行 tmpfs，或 `TMPDIR` 指向受管目录
  - `DSH_HOME` 指向每次 run 的隔离可写目录（tmpfs/workspace 子目录，结束时清理）
  - `DSH_TELEMETRY_DISABLED=1` / 对应遥测禁用配置
  - provider key 仅通过 Exec env 注入
  - DSH 进程使用 `--profile headless --json --permission-mode wb-dev --approval-policy never -`
- 需要在 `DockerRuntime` 增加/确认 per-run 网络模式、临时目录、额外初始化和流式 exec 能力。

## 建议下一步

1. 升级/新增开发沙箱镜像（Debian glibc + Node 24 + DSH 0.4 + bash/git），验证 `dsh --version` 和 `landlock-run --probe`；
2. 在 `internal/sandbox` 增加流式 `Exec` 接口，并实现 Docker attach 流式读取；
3. 把 `runDSH` 抽象为 host/sandbox transport，解析 `status/tool_call/tool_result/usage/final` 事件；
4. 为开发助手生成 `wb-dev` patch，接入 `workspace-write` + `tool-bash`；
5. 用 mock provider 跑通“读文件 -> 修改 -> 运行测试 -> 输出结果”完整闭环；
6. 再接 Gitea 仓库 clone、diff 校验、commit/push/PR，并补充取消、超时、内存上限和镜像体积优化。

## 后续实现状态（v1.9）

上述方案已落地：

- 新增 `wb-sandbox:v1.5.0` 镜像：Debian bookworm + Node 24.24 + Go 1.24 + bash + git + `@deepseek-ai/dsh@0.4.0-rc.2`；容器内 `dsh --version` 为 `0.4.0-rc.2`，`landlock-run --probe` 返回 `fully enforced`。
- `internal/sandbox` 新增 `StreamExec`（Docker 流式 demux attach / Process 行缓冲回调）和 `AcquireRequest.ExecTmpfs`；DSH 开发容器使用 512MB 可执行 `/tmp` tmpfs，普通沙箱仍默认 `noexec`。
- `internal/service/dsh_runner.go` 扩展 NDJSON 解析（`status/usage`、`tool_call input`、`tool_result`、`error`、`final`），新增 `internal/service/dsh_sandbox.go` 容器执行 transport；`buildDSHDevPatch` 生成 `wb-dev`（`workspace-write` + `approval: never` + 启用 `tool-bash`）。
- `internal/service/dsh_dev.go` 接入开发助手 implement / fix_findings：clone 后把 `.git` 移出 Agent 工作区，DSH 在容器内读写/跑测试，宿主用独立 `GIT_DIR` 校验受保护路径、回收 patch、单 commit + git push 创建/更新 PR；旧结构化 JSON 路径通过 `WB_DEV_AGENT=llm` 保留。
- `WB_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerRuntimeIntegration` 与 `WB_TEST_DSH_DEV=1 go test ./internal/service -run TestDSHSandboxRunWithMockProviderIntegration` 已通过；后者验证了容器内 DSH `write` 工具、workspace-write、token/工具事件解析，以及外部 Git 目录上的 validate/test/collect 步骤。

## 后续实现状态（v1.10）

可行性验证后的三项改进已落地：

1. **Egress allowlist**：`internal/sandbox/docker.go` 增加内部网络 + 每 run egress 代理 sidecar（`deploy/sandbox/egress-proxy.mjs`）；`WB_DSH_EGRESS_MODE=proxy` 为默认，拒绝 IP 直连、私有地址（除显式 `WB_DSH_EGRESS_ALLOW_PRIVATE=1`）与元数据地址；
2. **需求拆解只读容器**：`dshDecompose` 改为通过 `runDSHInSandbox` 在只读 sandbox 内执行，workspace 与 `/config` 均只读 bind；`WB_DSH_DECOMPOSE=dsh` 为默认，失败回退 LLM；
3. **continue_pr**：新增 PR 继续修改模式、API 与评论入口；固定校验 PR head SHA、非 force fast-forward、单 commit、不改 PR body、不触碰 findings；与 fix_findings 共享每 PR 活跃 run 锁。

验证：`TestDSHDecomposeInReadOnlySandboxIntegration`、`TestDockerRuntimeReadOnlyAndEgressProxyIntegration`、`TestDSHSandboxRunWithMockProviderIntegration` 均通过。
