// ============================================================
// Mini Workflow 交互原型 - 静态数据与模拟脚本
// 说明:所有数据仅保存在内存中,刷新页面即重置为初始状态。
// ============================================================

const ICONS = {
  req: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h12M8 12h12M8 18h12"/><path d="M4 6h.01M4 12h.01M4 18h.01"/></svg>',
  pr: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="6" r="2.4"/><circle cx="6" cy="18" r="2.4"/><circle cx="18" cy="18" r="2.4"/><path d="M6 8.4v7.2M18 15.6V9a3 3 0 0 0-3-3h-4"/><path d="M13 4l-2 2 2 2"/></svg>',
  repo: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"/></svg>',
  bot: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="8" width="16" height="11" rx="3"/><path d="M12 4v4M8.5 13h.01M15.5 13h.01M9 16h6"/></svg>',
  bell: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9a6 6 0 1 1 12 0c0 6 2.5 6.5 3 8H3c.5-1.5 3-2 3-8z"/><path d="M10 20a2 2 0 0 0 4 0"/></svg>',
  key: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="15" r="4"/><path d="M11 12l8-8M16 4l3 3M13 7l3 3"/></svg>',
  runs: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.01M7 17h.01M11 7h6M11 17h6"/></svg>',
  sun: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>',
  moon: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 14.5A8.5 8.5 0 1 1 9.5 3.5a7 7 0 0 0 11 11z"/></svg>',
};

const ASSISTANT_ORDER = ['req', 'dev', 'review', 'ops'];

const ASSISTANT_AVATAR = {
  req: 'av-req',
  dev: 'av-dev',
  review: 'av-review',
  ops: 'av-ops',
};

function makeHost() {
  return {
    id: 'default',
    name: 'sandbox-host-01',
    workerId: 'worker-1',
    cpuCores: 4,
    memGb: 8,
    cpuReserve: 2,
    memReserveGb: 6,
    cpuQuota: 1,
    memPerSandboxGb: 2,
    overcommit: 2,
    workspaceDiskGb: 100,
    perUserLimit: 3,
    providerMaxConcurrency: 8,
    image: 'wb-sandbox:v1.4.2',
  };
}

function makeAssistants() {
  return {
    req: {
      key: 'req',
      name: '需求助手',
      bot: 'bot-requirement',
      provider: 'DeepSeek',
      model: 'deepseek-chat',
      vision: true,
      prompt: '你是需求拆解助手。把用户需求按“能力”拆成 1-3 天可完成的草稿任务,为每个任务建议 1 个代码仓库并给出置信度与理由;不要自动创建 Issue,由人类在任务×仓库矩阵确认绑定。',
      tools: ['list_repos', 'get_repo_meta', 'propose_tasks'],
      skills: [
        {
          id: 'sk-req-1',
          name: '需求拆解规范',
          appliesTo: 'decompose',
          version: 3,
          content: '# 需求拆解规范\n\n- 按能力 / 交付物拆分任务,单个任务 1-3 天可完成\n- 每个任务给出建议仓库、置信度(0-1)与理由\n- 前后端分属不同仓库时拆成独立任务,不合并\n- 只调用 propose_tasks 输出草稿,不自动创建 Issue\n- 标注命中受保护路径的风险,交给人类确认\n',
        },
      ],
    },
    dev: {
      key: 'dev',
      name: '开发助手',
      bot: 'bot-dev',
      provider: 'Anthropic',
      model: 'claude-sonnet-4',
      vision: false,
      prompt: '你是开发助手。在无凭证 Docker 沙箱内完成实现与测试,通过 apply_patch / write_file 修改目标仓库文件;禁止修改受保护路径;完成后调用 submit_changes 把 patch 交给宿主。只能在给定 task_repo_binding 的目标仓库工作。',
      tools: ['sandbox_exec', 'read_file', 'write_file', 'apply_patch', 'search_code', 'submit_changes'],
      skills: [
        {
          id: 'sk-dev-1',
          name: '仓库开发规范',
          appliesTo: 'implement',
          version: 2,
          content: '# 开发规范\n\n- 所有命令在沙箱 /workspace 内执行,egress 仅允许宿主缓存代理\n- 优先使用仓库已有依赖,不随意新增依赖\n- 禁止修改 .gitea/workflows/**、依赖清单、Makefile(受保护路径)\n- 跑完相关测试后调用 submit_changes 提交 patch\n- 不持有 LLM key 与 Gitea 凭证,不直接 push\n',
        },
      ],
    },
    review: {
      key: 'review',
      name: '评审助手',
      bot: 'bot-review',
      provider: 'DeepSeek',
      model: 'deepseek-reasoner',
      vision: false,
      prompt: '你是评审助手。只读 PR diff 与被改文件行上下文,输出结构化 findings(severity / file / line / body / suggestion)。发现的问题必须锚定到 diff 中真实存在的文件与行号;blocker 需人类解决,你不能修改代码也不能合并。',
      tools: ['get_pr_diff', 'get_file_context', 'write_summary', 'write_findings'],
      skills: [
        {
          id: 'sk-review-1',
          name: '评审清单',
          appliesTo: 'review',
          version: 1,
          content: '# 评审清单\n\n- blocker:正确性 / 并发 / 数据一致性 / 安全 / 受保护路径风险\n- major:可维护性、错误处理、性能隐患\n- minor / nit:可读性、命名、测试补充\n- 每个 finding 必须给出 file + 行号范围,并能对应到 diff\n- 大 PR 分块评审时标注 chunked 与 skipped_files\n',
        },
      ],
    },
    ops: {
      key: 'ops',
      name: '运维助手',
      bot: 'bot-ops',
      provider: 'DeepSeek',
      model: 'deepseek-chat',
      vision: false,
      prompt: '你是运维助手。读取 CI run 与失败 job 日志,输出根因、证据与建议。你没有触发 rerun 的工具,重跑必须由人类点击按钮并写审计。',
      tools: ['get_ci_run', 'get_ci_logs', 'write_diagnose'],
      skills: [
        {
          id: 'sk-ops-1',
          name: 'CI 诊断规范',
          appliesTo: 'diagnose',
          version: 1,
          content: '# CI 诊断规范\n\n- 先区分代码失败与基础设施/环境失败\n- 证据引用日志原文(截断敏感信息)\n- 建议保持可执行,并说明哪些动作只能由人类完成\n',
        },
      ],
    },
  };
}

function makeRepos() {
  return [
    {
      id: 'repo-api',
      name: 'shop-api',
      fullName: 'acme/shop-api',
      desc: 'Go 后端:订单、库存、退款 API',
      lang: 'Go',
      defaultBranch: 'main',
      requiredChecks: ['lint', 'unit-test'],
      protectedPaths: ['.gitea/workflows/**', 'go.mod', 'Makefile'],
      allowPartialReview: false,
      protectedAckMinRole: 'admin',
      branches: ['main'],
    },
    {
      id: 'repo-web',
      name: 'shop-web',
      fullName: 'acme/shop-web',
      desc: 'React 前端商城与用户中心',
      lang: 'TypeScript',
      defaultBranch: 'main',
      requiredChecks: ['typecheck'],
      protectedPaths: ['.gitea/workflows/**', 'package.json', 'package-lock.json'],
      allowPartialReview: false,
      protectedAckMinRole: 'admin',
      branches: ['main', 'fix/refund-ui-typo'],
    },
    {
      id: 'repo-infra',
      name: 'shop-infra',
      fullName: 'acme/shop-infra',
      desc: '部署、CI workflow 与环境配置',
      lang: 'YAML',
      defaultBranch: 'main',
      requiredChecks: [],
      protectedPaths: ['.gitea/workflows/**'],
      allowPartialReview: false,
      protectedAckMinRole: 'admin',
      branches: ['main'],
    },
  ];
}

function makeInitialState() {
  return {
    seq: 100,
    nextPrNumber: 24,
    nextIssueNumber: 13,
    nextReqNumber: 2,
    nextGiteaKeyId: 12,
    assistants: makeAssistants(),
    repos: makeRepos(),
    host: makeHost(),
    runs: [],
    requirements: {
      'req-1': {
        id: 'req-1',
        title: '订单退款流程支持部分退款',
        status: 'open',
        author: 'kexer',
        createdAt: '2026-12-29 10:12',
        body: '目前退款仅支持整单退款,用户无法对已支付订单发起部分金额退款。\n\n期望能力:\n1. 用户可对已支付订单发起部分金额退款,并支持多次部分退款,累计不超过实付金额;\n2. 退款申请页展示退款明细与状态;\n3. 后端接口保证并发场景下不会超退。',
        attachments: [
          { kind: 'docx', name: '退款需求说明.docx', size: '128 KB', parseStatus: 'ready' },
          { kind: 'png', name: '退款流程图.png', size: '240 KB', parseStatus: 'skipped' },
        ],
      },
    },
    requirementOrder: ['req-1'],
    tasks: {},
    bindDraft: {},
    comments: [
      {
        id: 'c-1',
        scope: 'requirement:req-1',
        authorType: 'human',
        authorName: 'kexer',
        time: '10:18',
        payload: { type: 'text', body: '已与产品确认:退款金额以「分」为单位存储与展示;支持多次部分退款,累计不超过实付金额。' },
      },
    ],
    prs: {},
    prOrder: [],
    notifications: [],
    sshKeys: [
      {
        id: 'key-1',
        title: 'kexer@macbook',
        publicKey: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx9eQ2vR7mT1sLp4nYb3c0dR5tU kexer@macbook',
        fingerprint: 'SHA256:7f3aQ9m2x4Lp8sV1n6Yb3c0dR5tU',
        giteaKeyId: 12,
        createdAt: '2026-12-20',
      },
    ],
    drafts: {},
    collapsedFiles: {},
    selectedFindings: {},
    modal: null,
    modalDraft: {},
    modalError: '',
    mentionOpen: null,
    sshForm: { title: '', publicKey: '', error: '' },
    route: { section: 'requirements', id: 'req-1' },
  };
}

// ------------------------------------------------------------
// 拆解脚本(按需求 id 返回草稿任务)
// ------------------------------------------------------------
function decomposeScript(req) {
  if (req.id === 'req-1') {
    return [
      {
        id: 't1',
        title: '退款接口支持部分金额与多次退款',
        summary: '退款服务 API 支持部分金额、累计校验与并发防超退',
        suggestedRepoId: 'repo-api',
        score: 0.92,
        reason: '涉及订单 / 退款服务、事务与接口改动',
      },
      {
        id: 't2',
        title: '退款申请页支持输入部分金额并展示明细',
        summary: '退款表单、金额校验与退款明细 UI',
        suggestedRepoId: 'repo-web',
        score: 0.88,
        reason: '前端退款页面与明细组件',
      },
      {
        id: 't3',
        title: '为退款服务补充 CI 检查与 workflow 配置',
        summary: '在 CI 中新增退款单测 job',
        suggestedRepoId: 'repo-infra',
        score: 0.61,
        reason: '命中 .gitea/workflows 受保护路径,需人类确认',
      },
    ];
  }
  return [
    {
      title: `实现「${req.title}」后端接口与数据模型`,
      summary: '核心业务逻辑、接口与单元测试',
      suggestedRepoId: 'repo-api',
      score: 0.8,
      reason: '涉及服务端 API 与数据变更',
    },
    {
      title: `实现「${req.title}」前端页面与交互`,
      summary: '页面表单、状态展示与接口对接',
      suggestedRepoId: 'repo-web',
      score: 0.74,
      reason: '涉及前端页面与交互',
    },
  ];
}

// ------------------------------------------------------------
// 受保护路径匹配
// ------------------------------------------------------------
function matchProtected(repo, path) {
  return (repo.protectedPaths || []).some((pat) => {
    if (pat.endsWith('/**')) {
      const prefix = pat.slice(0, -2); // 保留结尾 '/'
      return path === pat.slice(0, -3) || path.startsWith(prefix);
    }
    return path === pat;
  });
}

// ------------------------------------------------------------
// Diff 行构造器
// ------------------------------------------------------------
function L(t, o, n, x) {
  return { t, o: o == null ? null : o, n: n == null ? null : n, x };
}
function diffFile(path, lines, status) {
  return { path, status: status || 'modified', lines };
}

// ------------------------------------------------------------
// 开发产物 + 评审脚本(按仓库生成,行号与 findings 对齐)
// ------------------------------------------------------------
function buildArtifact(task, repo) {
  task = task || { id: 'manual', title: '手动分支变更', bindings: [] };
  const isRefund = task.id === 't1';

  if (repo.id === 'repo-web') {
    const isR = isRefund;
    const pagePath = isR ? 'src/pages/RefundPage.tsx' : 'src/pages/FeaturePage.tsx';
    const apiPath = isR ? 'src/api/refund.ts' : 'src/api/feature.ts';
    const comp = isR ? 'RefundPage' : 'FeaturePage';
    const call = isR ? 'partialRefund' : 'applyFeature';
    const doneText = isR ? '退款申请已提交' : '变更已提交';

    const pageLines = [
      L('ctx', 18, 18, `export function ${comp}() {`),
      L('ctx', 19, 19, "  const [amount, setAmount] = useState('');"),
      L('ctx', 20, 20, '  const [submitting, setSubmitting] = useState(false);'),
      L('ctx', 21, 21, '  const order = useOrder();'),
      L('add', null, 22, ''),
      L('add', null, 23, '  const submit = async () => {'),
      L('add', null, 24, '    setSubmitting(true);'),
      L('add', null, 25, `    await ${call}Api.${call}(order.id, amount);`),
      L('add', null, 26, `    toast.success('${doneText}');`),
      L('add', null, 27, '    setSubmitting(false);'),
      L('add', null, 28, '  };'),
    ];
    const apiLines = [
      L('ctx', 5, 5, "import { request } from './client';"),
      L('add', null, 6, `export function ${call}(orderId: string, amount: string) {`),
      L('add', null, 7, `  return request.post('/api/${isR ? 'refunds/partial' : 'feature/apply'}', { orderId, amount });`),
      L('add', null, 8, '}'),
    ];
    return {
      files: [diffFile(pagePath, pageLines), diffFile(apiPath, apiLines)],
      summary: isR
        ? '实现退款申请页部分金额输入与明细展示,并补充 API 封装。'
        : `实现「${task.title}」前端页面与接口调用。`,
      prBodySummary: '- 在沙箱内完成实现并通过 typecheck\n- 变更文件:' + pagePath + '、' + apiPath,
      tests: 'typecheck 通过(沙箱内)',
      ciWillFail: false,
      review: {
        verdict: 'approved',
        counts: { blocker: 0, major: 0, minor: 1, nit: 0 },
        summary: '未发现阻断问题;有 1 条可选的交互健壮性建议。',
        findings: [
          {
            file: pagePath,
            lineStart: 23,
            lineEnd: 28,
            severity: 'minor',
            body: '`submit` 缺少 `try / finally`:接口异常时 `submitting` 会一直为 `true`;同时金额输入未在输入时做最小金额与小数位校验。建议用 `finally` 复位并在输入时即时校验。',
            suggestion: '用 try/finally 包裹请求,并基于 amount 值禁用非法提交',
          },
        ],
      },
    };
  }

  if (repo.id === 'repo-infra') {
    const path = '.gitea/workflows/ci.yml';
    const lines = [
      L('ctx', 8, 8, 'name: ci'),
      L('ctx', 9, 9, 'on: [push, pull_request]'),
      L('ctx', 10, 10, 'jobs:'),
      L('del', 11, null, '  unit-test:'),
      L('add', null, 11, '  refund-test:'),
      L('add', null, 12, '    runs-on: ubuntu-latest'),
      L('add', null, 13, '    steps:'),
      L('add', null, 14, '      - uses: actions/checkout@v4'),
      L('add', null, 15, '      - run: go test ./internal/refund -race'),
    ];
    return {
      files: [diffFile(path, lines)],
      summary: '为退款服务补充 CI 单测 job(修改 .gitea/workflows/ci.yml)。',
      prBodySummary: '- 新增 refund-test job(Go race 单测)\n- 变更受保护路径 .gitea/workflows/ci.yml,需人类确认后合并',
      tests: 'workflow 语法校验通过(沙箱内)',
      ciWillFail: false,
      review: {
        verdict: 'approved',
        counts: { blocker: 0, major: 1, minor: 0, nit: 0 },
        summary: '变更命中受保护路径(CI workflow);无 blocker,但合并前必须由人类确认。',
        findings: [
          {
            file: path,
            lineStart: 11,
            lineEnd: 15,
            severity: 'major',
            body: '修改了 CI workflow(受保护路径):新增 job 未固定 action 版本 digest,且 PR 触发的工作流可能接触仓库 secrets。合并前需人类确认受保护路径变更。',
            suggestion: '将 actions/checkout@v4 固定到具体 commit digest,并确认 secrets 不对 PR 工作流暴露',
          },
        ],
      },
    };
  }

  // repo-api (默认)
  const isR = isRefund;
  const svcPath = isR ? 'internal/refund/service.go' : 'internal/feature/service.go';
  const testPath = isR ? 'internal/refund/service_test.go' : 'internal/feature/service_test.go';
  const pkg = isR ? 'refund' : 'feature';
  const fn = isR ? 'PartialRefund' : 'ApplyFeature';
  const varName = isR ? 'order' : 'rec';
  const findCall = isR ? 'FindOrder' : 'Find';
  const saveCall = isR ? 'SaveOrder' : 'Save';
  const errName = isR ? 'ErrInvalidRefundAmount' : 'ErrInvalidAmount';
  const fields = isR ? 'orderID string, amountCents int64' : 'id string, delta int64';
  const cond = isR
    ? 'amountCents <= 0 || order.PaidCents-float64(order.RefundedCents) < amountCents'
    : 'delta <= 0 || rec.Balance-float64(rec.Used) < delta';
  const applyStmt = isR ? 'order.RefundedCents += amountCents' : 'rec.Used += delta';
  const doc = isR ? '// PartialRefund 对订单发起部分金额退款。' : '// ApplyFeature 应用业务变更(含参数校验)。';

  const svcLines = [
    L('ctx', 28, 28, `package ${pkg}`),
    L('ctx', 29, 29, ''),
    L('ctx', 30, 30, 'type Service struct {'),
    L('ctx', 31, 31, '\trepo Repository'),
    L('ctx', 32, 32, '}'),
    L('ctx', 33, 33, ''),
    L('del', 34, null, isR ? '// Refund 对订单发起整单退款。' : '// Apply 旧入口(未校验参数范围)。'),
    L('add', null, 34, doc),
    L('add', null, 35, `func (s *Service) ${fn}(ctx context.Context, ${fields}) error {`),
    L('add', null, 36, `\t${varName}, err := s.repo.${findCall}(ctx, ${isR ? 'orderID' : 'id'})`),
    L('add', null, 37, '\tif err != nil {'),
    L('add', null, 38, '\t\treturn err'),
    L('add', null, 39, '\t}'),
    L('add', null, 40, `\tif ${cond} {`),
    L('add', null, 41, `\t\treturn ${errName}`),
    L('add', null, 42, '\t}'),
    L('add', null, 43, `\t${applyStmt}`),
    L('add', null, 44, `\treturn s.repo.${saveCall}(ctx, ${varName})`),
    L('add', null, 45, '}'),
  ];
  const testLines = [
    L('ctx', 10, 10, `package ${pkg}`),
    L('ctx', 11, 11, ''),
    L('ctx', 12, 12, isR ? 'func TestPartialRefund1(t *testing.T) {' : 'func TestApplyFeature1(t *testing.T) {'),
    L('add', null, 13, '\tsvc := newTestService(t)'),
    L('add', null, 14, `\tif err := svc.${fn}(ctx, ${isR ? '"o-1", 500' : '"id-1", 500'}); err != nil {`),
    L('add', null, 15, '\t\tt.Fatalf("unexpected err: %v", err)'),
    L('add', null, 16, '\t}'),
    L('ctx', 13, 17, '}'),
  ];

  const findings = isR
    ? [
        {
          file: svcPath,
          lineStart: 43,
          lineEnd: 44,
          severity: 'blocker',
          body: '金额校验与 `SaveOrder` 不在同一事务,且未加行锁;并发退款请求可能超退。建议在同一事务内 `SELECT ... FOR UPDATE` 后再校验并写入。',
          suggestion: '将 FindOrder(ForUpdate) → 校验 → SaveOrder 包进同一事务',
        },
        {
          file: svcPath,
          lineStart: 40,
          lineEnd: 40,
          severity: 'major',
          body: '退款金额使用 `float64` 参与计算,存在精度误差;建议全链路改用分(int64)。',
          suggestion: '将金额字段与比较统一改为以「分」为单位的 int64',
        },
        {
          file: testPath,
          lineStart: 12,
          lineEnd: 12,
          severity: 'nit',
          body: '测试名 `TestPartialRefund1` 未表达行为,建议改为 `TestPartialRefund_RejectsOverRefund`。',
          suggestion: '将测试重命名为 TestPartialRefund_RejectsOverRefund',
        },
      ]
    : [
        {
          file: svcPath,
          lineStart: 43,
          lineEnd: 44,
          severity: 'blocker',
          body: '参数校验与 `Save` 不在同一事务,且未加锁;并发请求可能导致状态覆盖或超扣。建议在同一事务内以 `FOR UPDATE` 读取后再校验并写入。',
          suggestion: '将 Find(ForUpdate) → 校验 → Save 包进同一事务',
        },
        {
          file: svcPath,
          lineStart: 40,
          lineEnd: 40,
          severity: 'major',
          body: '边界判断使用了 `float64` 运算,建议统一为整数单位或严格校验参数范围,避免精度问题。',
          suggestion: '将边界判断统一改为整数单位 int64',
        },
        {
          file: testPath,
          lineStart: 12,
          lineEnd: 12,
          severity: 'nit',
          body: '测试名 `TestApplyFeature1` 未表达行为,建议改为行为描述名称。',
          suggestion: '将测试重命名为 TestApplyFeature_RejectsInvalidAmount',
        },
      ];

  return {
    files: [diffFile(svcPath, svcLines), diffFile(testPath, testLines)],
    summary: isR
      ? '实现订单部分退款接口:校验可退金额、累计多次退款并写入订单;补充单元测试。'
      : `实现「${task.title}」核心逻辑并补充单元测试。`,
    prBodySummary: isR
      ? '- 实现 PartialRefund 接口与累计退款校验\n- 新增单元测试\n- 变更文件:' + svcPath + '、' + testPath
      : `- 实现 ${fn} 核心逻辑与单元测试\n- 变更文件:` + svcPath + '、' + testPath,
    tests: 'go test ./... 通过(沙箱内)',
    ciWillFail: true,
    review: {
      verdict: 'changes_requested',
      counts: { blocker: 1, major: 1, minor: 0, nit: 1 },
      summary: isR
        ? '发现 1 个 blocker:金额校验与写入不在同一事务,并发下可能超退;需人类确认解决后才能合并。'
        : '发现 1 个 blocker:校验与写入不在同一事务,并发下可能状态覆盖;需人类确认解决后才能合并。',
      findings,
    },
  };
}

function cloneUrlOf(repo) {
  return `ssh://git@git.internal:2222/${repo.fullName}.git`;
}

function fileKindOf(name) {
  const ext = (String(name).split('.').pop() || '').toLowerCase();
  if (['png', 'jpg', 'jpeg', 'webp'].includes(ext)) return 'png';
  if (ext === 'pdf') return 'pdf';
  if (['docx', 'doc'].includes(ext)) return 'docx';
  if (['md', 'txt', 'markdown'].includes(ext)) return 'md';
  return 'file';
}
