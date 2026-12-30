// ============================================================
// Mini Workflow 交互原型 - 交互逻辑与视图渲染
// 说明:Vanilla JS + 内存状态;所有 AI / CI 行为均为 Mock 模拟。
// ============================================================

const WB = window.WBUI;
const state = makeInitialState();
let lastRouteKey = null;
let lastModalKey = '';

// ---------------- 基础工具(委托 WBUI 组件) ----------------
function esc(s) {
  return WB.esc(s);
}

function fmt(s) {
  let t = esc(s);
  t = t.replace(/`([^`\n]+)`/g, '<code>$1</code>');
  t = t.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
  t = t.replace(/\n/g, '<br>');
  return t;
}

function nowTime() {
  const d = new Date();
  return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
}

function randHex(n) {
  let out = '';
  const chars = '0123456789abcdef';
  for (let i = 0; i < n; i++) out += chars[Math.floor(Math.random() * chars.length)];
  return out;
}

function uid(prefix) {
  return `${prefix}-${++state.seq}`;
}

function badge(text, color) {
  return WB.badge(text, color);
}

// ---------------- 运行队列 / 宿主占用 ----------------
const RUN_KIND_LABEL = { decompose: '需求拆解', implement: '代码实现', review: '代码评审', diagnose: 'CI 诊断' };
const RUN_PHASE_LABEL = { prepare: 'prepare 准备', execute: 'execute 执行', publish: 'publish 发布', finalize: 'finalize 完成' };
const PHASE_ORDER = ['prepare', 'execute', 'publish', 'finalize'];
const PHASE_STEP_LABEL = { prepare: '准备', execute: '执行', publish: '发布', finalize: '完成' };
const SANDBOX_KINDS = { implement: true };
const WAIT_REASON_LABEL = {
  user_quota: '等待用户并发配额',
  sandbox_slot: '等待沙箱槽位',
  provider_semaphore: '等待模型并发',
  worker_busy: 'Worker 执行容量已满',
};

function hostPhysicalSlots() {
  const h = state.host;
  const byCpu = (h.cpuCores - h.cpuReserve) / h.cpuQuota;
  const byMem = (h.memGb - h.memReserveGb) / h.memPerSandboxGb;
  return Math.max(1, Math.floor(Math.min(byCpu, byMem)));
}

function maxConcurrentSandbox() {
  return hostPhysicalSlots() * state.host.overcommit;
}

function sandboxRunList() {
  return state.runs.filter((r) => r.status === 'running' && r.needsSandbox);
}

function activeRuns() {
  return state.runs.filter((r) => r.status === 'running');
}

// 与后端 workflow.QueueOrder 一致的 requester 轮转公平排序(同 requester 内按入队时间)
function queuedRuns() {
  const q = state.runs.filter((r) => r.status === 'queued');
  if (!q.length) return [];
  const groups = new Map();
  q.forEach((r) => {
    if (!groups.has(r.requester)) groups.set(r.requester, []);
    groups.get(r.requester).push(r);
  });
  groups.forEach((list) => list.sort((a, b) => a.queuedAtMs - b.queuedAtMs || a.id.localeCompare(b.id)));
  const orderedGroups = Array.from(groups.entries()).sort(
    (a, b) => a[1][0].queuedAtMs - b[1][0].queuedAtMs || a[0].localeCompare(b[0])
  );
  const out = [];
  for (let round = 0; ; round++) {
    let added = false;
    orderedGroups.forEach(([, list]) => {
      if (list[round]) {
        out.push(list[round]);
        added = true;
      }
    });
    if (!added) break;
  }
  return out;
}

function requesterRunningCount(requester) {
  return activeRuns().filter((r) => r.requester === requester).length;
}

function providerRunningCount() {
  return activeRuns().length;
}

function queueWaitReason(run) {
  if (!run) return 'sandbox_slot';
  if (requesterRunningCount(run.requester) >= state.host.perUserLimit) return 'user_quota';
  if (run.needsSandbox && sandboxRunList().length >= maxConcurrentSandbox()) return 'sandbox_slot';
  if (providerRunningCount() >= state.host.providerMaxConcurrency) return 'provider_semaphore';
  return 'worker_busy';
}

function terminalRuns() {
  return state.runs
    .filter((r) => r.status !== 'queued' && r.status !== 'running')
    .sort((a, b) => (b.endedAtMs || 0) - (a.endedAtMs || 0));
}

function runById(id) {
  return state.runs.find((r) => r.id === id) || null;
}

function runByComment(comment) {
  return comment && comment.runId ? runById(comment.runId) : null;
}

function queuePosition(run) {
  return queuedRuns().findIndex((r) => r.id === run.id) + 1;
}

function fmtDuration(ms) {
  const s = Math.max(0, Math.floor((ms || 0) / 1000));
  if (s < 60) return `${s}s`;
  return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s`;
}

function clockOf(ms) {
  if (!ms) return '—';
  const d = new Date(ms);
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function runSubject(run) {
  if (run.meta && run.meta.prId && state.prs[run.meta.prId]) {
    const pr = state.prs[run.meta.prId];
    return { label: `PR #${pr.number} · ${pr.title}`, href: `#/pulls/${pr.id}` };
  }
  if (run.meta && run.meta.taskId && state.tasks[run.meta.taskId]) {
    const task = state.tasks[run.meta.taskId];
    const req = state.requirements[task.reqId];
    return { label: `任务:${task.title}${req ? ` · ${req.title}` : ''}`, href: `#/requirements/${task.reqId}` };
  }
  if (run.scope && run.scope.startsWith('requirement:')) {
    const rid = run.scope.split(':')[1];
    const req = state.requirements[rid];
    return { label: req ? `需求:${req.title}` : rid, href: `#/requirements/${rid}` };
  }
  if (run.scope && run.scope.startsWith('pull:')) {
    const pid = run.scope.split(':')[1];
    const pr = state.prs[pid];
    return { label: pr ? `PR #${pr.number} · ${pr.title}` : pid, href: `#/pulls/${pid}` };
  }
  return { label: RUN_KIND_LABEL[run.kind] || run.kind, href: null };
}

function parseRoute() {
  const raw = (location.hash || '').replace(/^#\/?/, '');
  const parts = raw.split('/').filter(Boolean);
  if (!parts.length) return { section: 'requirements', id: 'req-1' };
  return { section: parts[0], id: parts[1] || null };
}

function navigate(hash) {
  if (location.hash === hash) {
    state.route = parseRoute();
    render();
  } else {
    location.hash = hash;
  }
}

// ---------------- 主题(亮色 / 暗色) ----------------
function currentTheme() {
  return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
}

function applyTheme(theme) {
  const next = theme === 'dark' ? 'dark' : 'light';
  document.documentElement.setAttribute('data-theme', next);
  try {
    localStorage.setItem('wb-theme', next);
  } catch (e) {
    /* ignore */
  }
}

function toggleTheme() {
  applyTheme(currentTheme() === 'dark' ? 'light' : 'dark');
  render();
}

// ---------------- 领域查询 ----------------
function repoById(id) {
  return state.repos.find((r) => r.id === id) || null;
}

function assistantOf(key) {
  return state.assistants[key];
}

function reqScope(reqId) {
  return `requirement:${reqId}`;
}

function prScope(pr) {
  return `pr:${pr.id}`;
}

function tasksOfReq(reqId) {
  return Object.values(state.tasks).filter((t) => t.reqId === reqId);
}

function prsOfReq(reqId) {
  const ids = new Set(tasksOfReq(reqId).map((t) => t.id));
  return state.prOrder.map((id) => state.prs[id]).filter((p) => p && p.taskId && ids.has(p.taskId));
}

function commentsFor(scope) {
  return state.comments.filter((c) => c.scope === scope);
}

function unreadCount() {
  return state.notifications.filter((n) => !n.read).length;
}

function isRunning(scope, runKind) {
  return state.comments.some(
    (c) => c.scope === scope && (c.state === 'running' || c.state === 'queued') && c.runKind === runKind
  );
}

function isDevRunning(taskId, repoId) {
  return state.comments.some(
    (c) =>
      (c.state === 'running' || c.state === 'queued') &&
      c.runKind === 'implement' &&
      c.meta &&
      c.meta.taskId === taskId &&
      c.meta.repoId === repoId
  );
}

const TASK_STATUS_META = {
  draft: ['草稿', 'slate'],
  open: ['待开发', 'blue'],
  in_progress: ['开发中', 'amber'],
  in_review: ['待评审', 'violet'],
  done: ['已完成', 'green'],
  closed: ['已关闭', 'slate'],
};

function hasOpenBlockerFinding(pr) {
  return !!(
    pr &&
    pr.review &&
    pr.review.headSha === pr.headSha &&
    pr.findings.some((f) => f.reviewId === pr.review.id && f.severity === 'blocker' && f.status === 'open')
  );
}

function isReviewPassed(pr) {
  if (!pr || !pr.review || pr.review.headSha !== pr.headSha) return false;
  if (pr.review.verdict === 'approved') return true;
  return !hasOpenBlockerFinding(pr);
}

function taskHasAnyPr(task, repoId) {
  return Object.values(state.prs).some((p) => p.taskId === task.id && (!repoId || p.repoId === repoId));
}

function allBindingsSubmitted(task) {
  return (
    task.bindings.length > 0 &&
    task.bindings.every((b) => b.issueState === 'closed' || taskHasAnyPr(task, b.repoId))
  );
}

function allBindingsClosed(task) {
  return task.bindings.length > 0 && task.bindings.every((b) => b.issueState === 'closed');
}

// canonical 任务状态:done 只有全部 binding issue closed 才成立
function deriveTaskStatus(task) {
  if (task.status === 'closed') return 'closed';
  if (!task.bindings.length) return 'draft';
  if (task.bindings.some((b) => isDevRunning(task.id, b.repoId))) return 'in_progress';
  if (allBindingsClosed(task)) return 'done';
  if (!task.bindings.some((b) => b.issueState === 'open' || b.issueState === 'closed')) return 'draft';
  if (Object.values(state.prs).some((p) => p.taskId === task.id && p.state === 'open')) return 'in_review';
  return 'open';
}

// 需求页阶段(读时派生,不混入 task.status):draft|dev|pr_submitted|merged
function taskRequirementStage(task) {
  if (!task.bindings.length) return 'draft';
  if (!task.bindings.some((b) => b.issueState === 'open' || b.issueState === 'closed')) return 'draft';
  if (allBindingsClosed(task)) return 'merged';
  if (task.bindings.some((b) => isDevRunning(task.id, b.repoId))) return 'dev';
  if (allBindingsSubmitted(task)) return 'pr_submitted';
  return 'dev';
}

function taskProgressSteps(task) {
  const prs = Object.values(state.prs).filter((p) => p.taskId === task.id);
  const running = task.bindings.some((b) => isDevRunning(task.id, b.repoId));
  const allClosed = task.bindings.length > 0 && task.bindings.every((b) => b.issueState === 'closed');
  const anyPr = prs.length > 0;
  // 需求页进度条只表示到「提交 PR」;评审/合并状态由任务徽标体现,不进入进度条
  return [
    { label: '开发', state: allClosed || anyPr ? 'done' : running ? 'current' : 'pending' },
    { label: '提交 PR', state: anyPr ? 'done' : 'pending' },
  ];
}

function renderTaskProgress(task) {
  const steps = taskProgressSteps(task);
  return `<div class="task-progress">${steps
    .map((s, i) => {
      const mark = s.state === 'done' ? '✓' : s.state === 'warn' ? '!' : '';
      return `${i ? '<span class="task-progress-arrow">›</span>' : ''}<span class="task-step ${s.state}"><span class="task-step-dot">${mark}</span>${esc(s.label)}</span>`;
    })
    .join('')}</div>`;
}

function deriveReqStatus(reqId) {
  const tasks = tasksOfReq(reqId);
  if (!tasks.length) return { label: '待拆解', color: 'slate' };
  if (tasks.every((t) => ['done', 'closed'].includes(deriveTaskStatus(t)))) return { label: '已完成', color: 'green' };
  return { label: '进行中', color: 'blue' };
}

function findPrByReviewId(reviewId) {
  return Object.values(state.prs).find((p) => p.review && p.review.id === reviewId) || null;
}

function findPrByFinding(findingId) {
  return Object.values(state.prs).find((p) => p.findings.some((f) => f.id === findingId)) || null;
}

// ---------------- 通知 / Toast ----------------
function addNotification(kind, text, route) {
  state.notifications.unshift({ id: uid('n'), kind, text, route: route || null, time: nowTime(), read: false });
}

function toast(text, type) {
  return WB.Toast.show(text, { type });
}

// ---------------- 评论 / Run 模拟 ----------------
function addComment({ scope, authorType, authorName, payload }) {
  const c = {
    id: uid('c'),
    scope,
    authorType: authorType || 'human',
    authorName: authorName || 'kexer',
    time: nowTime(),
    payload: payload || { type: 'text', body: '' },
  };
  state.comments.push(c);
  return c;
}

function addSystemComment(scope, body) {
  state.comments.push({
    id: uid('c'),
    scope,
    authorType: 'system',
    time: nowTime(),
    payload: { type: 'text', body },
  });
}

function addAssistantDoneText(scope, assistantKey, body, replyToId) {
  const asst = assistantOf(assistantKey);
  state.comments.push({
    id: uid('c'),
    scope,
    authorType: 'assistant',
    assistantKey,
    authorName: asst.name,
    authorBot: asst.bot,
    state: 'done',
    replyTo: replyToId || null,
    time: nowTime(),
    payload: { type: 'text', body },
  });
}

function addRunningComment({ scope, assistantKey, runKind, meta, steps, replyTo }) {
  const asst = assistantOf(assistantKey);
  const c = {
    id: uid('c'),
    scope,
    authorType: 'assistant',
    assistantKey,
    authorName: asst.name,
    authorBot: asst.bot,
    state: 'running',
    runKind,
    meta: meta || {},
    steps: steps || [],
    stepsDone: 0,
    replyTo: replyTo || null,
    time: nowTime(),
    payload: null,
  };
  const now = Date.now();
  const run = {
    id: uid('run'),
    kind: runKind,
    assistantKey,
    requester: 'kexer',
    status: 'queued',
    needsSandbox: !!SANDBOX_KINDS[runKind],
    phase: 'prepare',
    commentId: c.id,
    scope,
    meta: meta || {},
    steps: steps || [],
    stepIndex: 0,
    stepTotal: (steps || []).length,
    workerId: null,
    createdAtMs: now,
    queuedAtMs: now,
    startedAtMs: null,
    endedAtMs: null,
    waitReason: null,
  };
  c.runId = run.id;
  state.runs.push(run);
  state.comments.push(c);
  return c;
}

function animateRun(comment, done, stepMs) {
  stepMs = stepMs || 300;
  const run = runByComment(comment);
  const blocked =
    run &&
    ((run.needsSandbox && sandboxRunList().length >= maxConcurrentSandbox()) ||
      requesterRunningCount(run.requester) >= state.host.perUserLimit ||
      providerRunningCount() >= state.host.providerMaxConcurrency);
  if (blocked) {
    run.status = 'queued';
    run.phase = 'prepare';
    run.workerId = null;
    run.queuedAtMs = Date.now();
    comment.state = 'queued';
    comment._pendingDone = done;
    comment._pendingStepMs = stepMs;
    run.waitReason = queueWaitReason(run);
    render();
    return;
  }
  if (run) startRun(run, comment, done, stepMs);
  else beginRunAnimation(comment, done, stepMs);
}

function startRun(run, comment, done, stepMs) {
  run.status = 'running';
  run.phase = 'prepare';
  run.workerId = state.host.workerId;
  run.waitReason = null;
  run.queuedAtMs = null;
  run.startedAtMs = Date.now();
  if (comment) comment.state = 'running';
  beginRunAnimation(comment, done, stepMs);
}

function beginRunAnimation(comment, done, stepMs) {
  stepMs = stepMs || 300;
  comment.stepsDone = 0;
  render();
  let i = 0;
  const total = comment.steps.length;
  const timer = setInterval(() => {
    i++;
    const run = runByComment(comment);
    if (i >= total) {
      clearInterval(timer);
      comment.stepsDone = total;
      if (run) {
        run.status = 'succeeded';
        run.phase = 'finalize';
        run.stepIndex = total;
        run.endedAtMs = Date.now();
      }
      done();
      promoteQueuedRuns();
    } else {
      comment.stepsDone = i;
      if (run) {
        run.stepIndex = i;
        run.phase = i >= total - 1 ? 'publish' : 'execute';
      }
      render();
    }
  }, stepMs);
}

function promoteQueuedRuns() {
  const cap = maxConcurrentSandbox();
  let started = 0;
  for (;;) {
    // 资源感知调度:按公平顺序选首个满足 per-user / 沙箱 / provider 门控的 run,跳过被阻塞项
    const next = queuedRuns().find((r) => {
      const comment = state.comments.find((c) => c.id === r.commentId);
      if (!comment || !comment._pendingDone) return false;
      if (requesterRunningCount(r.requester) >= state.host.perUserLimit) return false;
      if (r.needsSandbox && sandboxRunList().length >= cap) return false;
      if (providerRunningCount() >= state.host.providerMaxConcurrency) return false;
      return true;
    });
    if (!next) break;
    const comment = state.comments.find((c) => c.id === next.commentId);
    const done = comment._pendingDone;
    const stepMs = comment._pendingStepMs || 300;
    delete comment._pendingDone;
    delete comment._pendingStepMs;
    startRun(next, comment, done, stepMs);
    started++;
  }
  if (started) render();
}

function cancelQueuedRun(runId) {
  const run = runById(runId);
  if (!run || run.status !== 'queued') return;
  run.status = 'cancelled';
  run.phase = 'finalize';
  run.endedAtMs = Date.now();
  const comment = state.comments.find((c) => c.id === run.commentId);
  if (comment) {
    comment.state = 'done';
    comment.payload = { type: 'text', body: '已取消排队(未开始执行,不消耗模型调用)。' };
    delete comment._pendingDone;
    delete comment._pendingStepMs;
  }
  // 对齐后端:fix_findings 取消/失败时 findings 从 fixing 回 open,清 fix_run_id
  if (run.meta && run.meta.fix && run.meta.prId) {
    const pr = state.prs[run.meta.prId];
    const ids = run.meta.findingIds || [];
    if (pr) {
      let reset = 0;
      pr.findings.forEach((f) => {
        if (ids.includes(f.id) && f.status === 'fixing') {
          f.status = 'open';
          f.resolvedBy = null;
          reset++;
        }
      });
      if (reset) {
        addSystemComment(prScope(pr), `修复 run 已取消(排队中):findings fixing → open(${reset} 项,清 fix_run_id)。`);
      }
    }
  }
  toast('已取消排队 run');
  render();
}

// ---------------- 拆解需求 ----------------
function triggerDecompose(reqId, userText) {
  const req = state.requirements[reqId];
  if (!req) return;
  const scope = reqScope(reqId);
  const existing = tasksOfReq(reqId);
  if (existing.length) {
    let replyToId = null;
    if (userText && userText.trim()) {
      const hc = addComment({ scope, authorType: 'human', authorName: 'kexer', payload: { type: 'text', body: userText.trim() } });
      replyToId = hc.id;
    }
    addAssistantDoneText(
      scope,
      'req',
      '该需求已有任务,本轮不重复创建。请在下方任务卡片中编辑 / 删除草稿任务、手动新增任务,或调整仓库绑定。',
      replyToId
    );
    render();
    return;
  }
  if (isRunning(scope, 'decompose')) {
    toast('需求助手正在拆解中(同一需求同时只允许一个拆解 run)');
    return;
  }
  const hc = addComment({
    scope,
    authorType: 'human',
    authorName: 'kexer',
    payload: { type: 'text', body: (userText && userText.trim()) || '@需求助手 拆解需求' },
  });
  const c = addRunningComment({
    scope,
    assistantKey: 'req',
    runKind: 'decompose',
    replyTo: hc.id,
    steps: [
      '读取需求正文与附件(2 个)',
      '检索仓库元数据:shop-api / shop-web / shop-infra',
      '调用 propose_tasks 生成草稿任务',
      '校验任务结构与建议仓库置信度',
    ],
  });
  animateRun(c, () => {
    const descriptors = decomposeScript(req);
    const created = [];
    descriptors.forEach((d) => {
      const id = d.id || uid('t');
      const task = {
        id,
        reqId,
        title: d.title,
        summary: d.summary,
        source: 'ai',
        humanEdited: false,
        suggestedRepoId: d.suggestedRepoId,
        score: d.score,
        reason: d.reason,
        bindings: [],
      };
      state.tasks[id] = task;
      state.bindDraft[id] = [d.suggestedRepoId];
      created.push(task);
    });
    c.state = 'done';
    c.payload = {
      type: 'decomposition',
      summary: `识别到 ${created.length} 个候选任务,已按仓库维度给出建议(草稿,尚未创建 Issue)。`,
      tasks: created.map((t) => ({
        id: t.id,
        title: t.title,
        summary: t.summary,
        suggestedRepoId: t.suggestedRepoId,
        score: t.score,
        reason: t.reason,
      })),
    };
    addNotification('run', `需求助手已完成拆解:${req.title}(${created.length} 个草稿任务)`, `#/requirements/${reqId}`);
    render();
    setTimeout(() => {
      const el = document.getElementById('tasks-section');
      if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }, 80);
  });
}

// ---------------- 任务 × 仓库绑定 ----------------
function pendingBindingsCount(reqId) {
  let n = 0;
  tasksOfReq(reqId).forEach((t) => {
    (state.bindDraft[t.id] || []).forEach((repoId) => {
      if (!t.bindings.some((b) => b.repoId === repoId)) n++;
    });
  });
  return n;
}

function adoptSuggestions(reqId) {
  let adopted = 0;
  tasksOfReq(reqId).forEach((t) => {
    if (!t.suggestedRepoId) return;
    const cur = state.bindDraft[t.id] || [];
    if (!cur.includes(t.suggestedRepoId)) {
      cur.push(t.suggestedRepoId);
      adopted++;
    }
    state.bindDraft[t.id] = cur;
  });
  toast(adopted ? `已采纳 ${adopted} 条 AI 建议(可继续手动调整)` : '没有新的 AI 建议可采纳');
}

function confirmBindings(reqId) {
  const tasks = tasksOfReq(reqId);
  const pending = [];
  tasks.forEach((t) => {
    (state.bindDraft[t.id] || []).forEach((repoId) => {
      if (!t.bindings.some((b) => b.repoId === repoId)) pending.push({ task: t, repoId });
    });
  });
  if (!pending.length) {
    toast('没有新的绑定需要创建');
    return;
  }
  const createdBindings = [];
  pending.forEach(({ task, repoId }) => {
    // 对齐后端:POST /api/requirements/{id}/bindings 先落 binding(issue_state=creating) + outbox
    const b = {
      repoId,
      issueNumber: null,
      issueState: 'creating',
      issueSyncError: null,
      createdAt: nowTime(),
    };
    task.bindings.push(b);
    createdBindings.push({ task, binding: b, repoId });
  });
  addSystemComment(
    reqScope(reqId),
    `已确认 ${createdBindings.length} 条任务×仓库绑定:Issue 创建中(issue_state=creating,outbox 异步调 Gitea CreateIssue)…`
  );
  toast(`已提交 ${createdBindings.length} 条绑定,正在创建 Issue…`);
  render();
  // 模拟 outbox dispatcher:成功回填 issue_number / issue_state=open 并推送 binding.updated
  setTimeout(() => {
    const created = [];
    createdBindings.forEach(({ task, binding, repoId }) => {
      if (!state.tasks[task.id] || !task.bindings.includes(binding)) return;
      binding.issueNumber = state.nextIssueNumber++;
      binding.issueState = 'open';
      binding.issueSyncError = null;
      created.push(`${repoById(repoId).name}#${binding.issueNumber}`);
    });
    if (!created.length) return;
    addSystemComment(
      reqScope(reqId),
      `Outbox 已创建 Issue:${created.join('、')}(Gitea CreateIssue 完成,binding issue_state=open)。`
    );
    addNotification('run', `已创建 ${created.length} 个 Issue:${created.join('、')}`, `#/requirements/${reqId}`);
    toast(`已创建 ${created.length} 个 Issue`);
    render();
  }, 900);
}

function syncIssues(taskId) {
  const task = state.tasks[taskId];
  if (!task) return;
  const failed = task.bindings.filter((b) => b.issueState === 'failed');
  if (!failed.length) return;
  failed.forEach((b) => {
    b.issueState = 'creating';
    b.issueSyncError = null;
  });
  addSystemComment(reqScope(task.reqId), `重试同步 Issue(issue_state=failed → creating,重发 outbox issue.create_requested)…`);
  toast('已重试同步 Issue');
  render();
  setTimeout(() => {
    const created = [];
    failed.forEach((b) => {
      if (b.issueState !== 'creating') return;
      b.issueNumber = state.nextIssueNumber++;
      b.issueState = 'open';
      created.push(`${repoById(b.repoId).name}#${b.issueNumber}`);
    });
    if (!created.length) return;
    addSystemComment(reqScope(task.reqId), `Issue 同步重试成功:${created.join('、')}(issue_state=open)。`);
    toast(`已创建 ${created.length} 个 Issue`);
    render();
  }, 700);
}

// ---------------- 任务人工编辑 / 新增 / 删除 ----------------
function taskEditable(task) {
  const st = deriveTaskStatus(task);
  return st !== 'done' && st !== 'closed';
}

function taskDeletable(task) {
  return (
    task.bindings.length === 0 &&
    !Object.values(state.prs).some((p) => p.taskId === task.id) &&
    !state.runs.some((r) => r.meta && r.meta.taskId === task.id)
  );
}

function syncDecompositionPayload(reqId) {
  const scope = reqScope(reqId);
  const liveAiTasks = tasksOfReq(reqId).filter((t) => t.source !== 'manual');
  const byId = new Map(liveAiTasks.map((t) => [t.id, t]));
  state.comments.forEach((c) => {
    if (c.scope !== scope || !c.payload || c.payload.type !== 'decomposition') return;
    c.payload.tasks = (c.payload.tasks || [])
      .filter((x) => byId.has(x.id))
      .map((x) => {
        const t = byId.get(x.id);
        return Object.assign({}, x, {
          title: t.title,
          summary: t.summary,
          humanEdited: !!t.humanEdited,
        });
      });
  });
}

function openTaskCreateModal(reqId) {
  if (!state.requirements[reqId]) return;
  state.modal = { type: 'task-create', reqId };
  state.modalDraft = { title: '', summary: '' };
  state.modalError = '';
  render();
}

function openTaskEditModal(taskId) {
  const task = state.tasks[taskId];
  if (!task) return;
  if (!taskEditable(task)) {
    toast('已完成 / 已关闭的任务不可编辑');
    return;
  }
  state.modal = { type: 'task-edit', taskId };
  state.modalDraft = { title: task.title || '', summary: task.summary || '' };
  state.modalError = '';
  render();
}

function openTaskDeleteModal(taskId) {
  const task = state.tasks[taskId];
  if (!task) return;
  if (!taskDeletable(task)) {
    toast('已绑定 Issue / 已产生 run 的任务不可删除(可关闭任务)');
    return;
  }
  state.modal = { type: 'task-delete', taskId };
  state.modalDraft = {};
  state.modalError = '';
  render();
}

function submitTaskCreate() {
  const m = state.modal;
  if (!m || !m.reqId || !state.requirements[m.reqId]) return;
  const d = state.modalDraft || {};
  const title = String(d.title || '').trim();
  const summary = String(d.summary || '').trim();
  if (!title) {
    state.modalError = '请填写任务标题';
    render();
    return;
  }
  if (title.length > 120) {
    state.modalError = '任务标题不超过 120 字';
    render();
    return;
  }
  if (summary.length > 500) {
    state.modalError = '任务说明不超过 500 字';
    render();
    return;
  }
  const id = uid('t');
  state.tasks[id] = {
    id,
    reqId: m.reqId,
    title,
    summary,
    source: 'manual',
    humanEdited: false,
    suggestedRepoId: null,
    score: null,
    reason: null,
    bindings: [],
  };
  state.bindDraft[id] = [];
  addSystemComment(reqScope(m.reqId), `kexer 手动新增任务「${title}」(source=manual,status=draft,尚未绑定仓库)。`);
  state.modal = null;
  state.modalDraft = {};
  state.modalError = '';
  toast('已新增草稿任务');
  render();
}

function submitTaskEdit() {
  const m = state.modal;
  const task = m && state.tasks[m.taskId];
  if (!task) return;
  if (!taskEditable(task)) {
    toast('已完成 / 已关闭的任务不可编辑');
    closeModal();
    return;
  }
  const d = state.modalDraft || {};
  const title = String(d.title || '').trim();
  const summary = String(d.summary || '').trim();
  if (!title) {
    state.modalError = '请填写任务标题';
    render();
    return;
  }
  if (title.length > 120) {
    state.modalError = '任务标题不超过 120 字';
    render();
    return;
  }
  if (summary.length > 500) {
    state.modalError = '任务说明不超过 500 字';
    render();
    return;
  }
  const beforeTitle = task.title;
  if (task.title === title && (task.summary || '') === summary) {
    state.modal = null;
    state.modalDraft = {};
    state.modalError = '';
    toast('任务未修改');
    render();
    return;
  }
  task.title = title;
  task.summary = summary;
  task.humanEdited = true;
  task.editedBy = 'kexer';
  task.editedAt = nowTime();
  syncDecompositionPayload(task.reqId);
  const hasBindings = task.bindings.length > 0;
  addSystemComment(
    reqScope(task.reqId),
    `kexer 编辑任务${beforeTitle !== title ? `「${beforeTitle}」→「${title}」` : `「${title}」`}:标题/说明已更新${
      hasBindings ? ';已投递 outbox issue.update_requested 同步关联 Gitea Issue(模拟)' : ''
    }。`
  );
  state.modal = null;
  state.modalDraft = {};
  state.modalError = '';
  toast(hasBindings ? '任务已更新,关联 Issue 将同步最新标题/描述(模拟)' : '任务已更新');
  render();
}

function submitTaskDelete() {
  const m = state.modal;
  const task = m && state.tasks[m.taskId];
  if (task) {
    if (!taskDeletable(task)) {
      toast('该任务当前不可删除');
    } else {
      delete state.tasks[task.id];
      delete state.bindDraft[task.id];
      syncDecompositionPayload(task.reqId);
      addSystemComment(reqScope(task.reqId), `kexer 删除草稿任务「${task.title}」(未绑定仓库;audit task.delete)。`);
      toast('已删除草稿任务');
    }
  }
  state.modal = null;
  state.modalDraft = {};
  state.modalError = '';
  render();
}

// ---------------- 派发开发助手 ----------------
function openDispatchPicker(reqId, text) {
  const options = [];
  tasksOfReq(reqId).forEach((t) => {
    t.bindings.forEach((b) => {
      const hasOpenPr = Object.values(state.prs).some(
        (p) => p.taskId === t.id && p.repoId === b.repoId && p.state === 'open'
      );
      if (b.issueState === 'open' && !isDevRunning(t.id, b.repoId) && !hasOpenPr) {
        options.push({ task: t, binding: b });
      }
    });
  });
  if (!options.length) {
    const binds = [];
    tasksOfReq(reqId).forEach((t) => t.bindings.forEach((b) => binds.push({ t, b })));
    if (!binds.length) toast('请先在任务卡片确认绑定并创建 Issue');
    else if (binds.some((x) => x.b.issueState === 'creating')) toast('Issue 正在创建中(issue_state=creating),请稍候再派发');
    else if (binds.some((x) => x.b.issueState === 'failed')) toast('存在创建失败的 Issue,请先在任务卡片重试同步');
    else toast('所有绑定的开发 run 都在进行中、已有 PR 或 Issue 已关闭');
    return;
  }
  state.modal = { type: 'dispatch-pick', reqId, options, text: text || '' };
  state.modalDraft = { bind: `${options[0].task.id}|${options[0].binding.repoId}` };
  render();
}

function triggerDev(taskId, repoId, userText) {
  const task = state.tasks[taskId];
  if (!task) return;
  const binding = task.bindings.find((b) => b.repoId === repoId);
  if (!binding) {
    toast('该任务尚未绑定该仓库');
    return;
  }
  if (binding.issueState === 'creating') {
    toast('Issue 正在创建中(issue_state=creating),请稍候再派发');
    return;
  }
  if (binding.issueState === 'failed') {
    toast('Issue 创建失败(issue_state=failed),请先在任务卡片重试同步');
    return;
  }
  if (binding.issueState !== 'open') {
    toast('关联 Issue 已关闭,不能继续派发');
    return;
  }
  const openPr = Object.values(state.prs).find(
    (p) => p.taskId === taskId && p.repoId === repoId && p.state === 'open'
  );
  if (openPr) {
    toast(`该任务已有进行中的 PR #${openPr.number},请在 PR 页继续修改/接受建议与评审`);
    return;
  }
  if (isDevRunning(taskId, repoId)) {
    toast('同一 task+binding 仅允许一个活跃 implement run,请等待当前 run 完成');
    return;
  }
  const repo = repoById(repoId);
  const scope = reqScope(task.reqId);
  const commentBody = userText && userText.trim() ? userText.trim() : `@开发助手 实现「${task.title}」→ ${repo.name}`;
  const hc = addComment({ scope, authorType: 'human', authorName: 'kexer', payload: { type: 'text', body: commentBody } });
  const c = addRunningComment({
    scope,
    assistantKey: 'dev',
    runKind: 'implement',
    meta: { taskId, repoId },
    replyTo: hc.id,
    steps: [
      '获取沙箱槽位(lease 2m,host_id=default)',
      '宿主 clone 并注入 base_sha 仓库快照',
      '检索代码并组装上下文(Skill 固定版本)',
      'apply_patch / write_file(受保护路径工具层校验)',
      'sandbox_exec 运行测试(egress 仅缓存代理)',
      'CollectPatch → 宿主 push 分支',
      'CreatePR 并写入 pull_request 投影',
    ],
  });
  animateRun(c, () => {
    const art = buildArtifact(task, repo);
    const number = state.nextPrNumber++;
    const prId = 'pr-' + number;
    const headBranch = `req-${task.reqId.replace('req-', '')}/task-${taskId}-r${randHex(8)}`;
    const protectedHits = art.files.map((f) => f.path).filter((p) => matchProtected(repo, p));
    const pr = {
      id: prId,
      number,
      repoId,
      taskId,
      title: `feat: ${task.title}`,
      body: `Closes #${binding.issueNumber}\n\n` + art.prBodySummary,
      headBranch,
      baseBranch: repo.defaultBranch,
      headSha: randHex(7),
      baseSha: randHex(7),
      state: 'open',
      mergeable: true,
      author: 'kexer',
      authorName: 'kexer',
      authorBot: 'bot-dev',
      manual: false,
      createdAt: nowTime(),
      files: art.files,
      script: art,
      protectedHits,
      protectedAck: false,
      checks: repo.requiredChecks.map((name) => ({ name, status: 'in_progress', conclusion: null, runVersion: 1 })),
      review: null,
      findings: [],
      ciEpoch: 0,
    };
    state.prs[prId] = pr;
    state.prOrder.unshift(prId);
    if (!repo.branches.includes(headBranch)) repo.branches.push(headBranch);

    c.state = 'done';
    c.payload = {
      type: 'dev_result',
      summary: art.summary,
      prId,
      prNumber: number,
      branch: headBranch,
      filesCount: art.files.length,
      tests: art.tests,
      protectedHits,
      issueNumber: binding.issueNumber,
      repoName: repo.name,
    };
    addSystemComment(prScope(pr), `PR #${number} 已创建:${headBranch} → ${repo.defaultBranch} · 关联 ${repo.name}#${binding.issueNumber}`);
    addNotification('run', `开发助手已提交 PR #${number}:${repo.name} · ${task.title}`, `#/pulls/${prId}`);
    startCI(prId);
    render();
  });
}

// ---------------- 手动从分支创建 PR ----------------
function createManualPr(repoId, branch, taskId) {
  const repo = repoById(repoId);
  if (!repo) return;
  if (!branch) {
    toast('请选择分支');
    return;
  }
  const task = taskId ? state.tasks[taskId] : null;
  const taskLike = task || { id: 'manual', title: '手动分支变更', bindings: [] };
  const art = buildArtifact(taskLike, repo);
  art.ciWillFail = false;
  const binding = task ? task.bindings.find((b) => b.repoId === repoId) : null;
  const number = state.nextPrNumber++;
  const prId = 'pr-' + number;
  const protectedHits = art.files.map((f) => f.path).filter((p) => matchProtected(repo, p));
  const pr = {
    id: prId,
    number,
    repoId,
    taskId: task ? task.id : null,
    title: task ? `feat: ${task.title}(从分支创建)` : `chore: 合并分支 ${branch}`,
    body: (binding ? `Closes #${binding.issueNumber}\n\n` : '') + art.prBodySummary,
    headBranch: branch,
    baseBranch: repo.defaultBranch,
    headSha: randHex(7),
    baseSha: randHex(7),
    state: 'open',
    mergeable: true,
    author: 'kexer',
    authorName: 'kexer',
    authorBot: null,
    manual: true,
    createdAt: nowTime(),
    files: art.files,
    script: art,
    protectedHits,
    protectedAck: false,
    checks: repo.requiredChecks.map((name) => ({ name, status: 'in_progress', conclusion: null, runVersion: 1 })),
    review: null,
    findings: [],
    ciEpoch: 0,
  };
  state.prs[prId] = pr;
  state.prOrder.unshift(prId);
  if (!repo.branches.includes(branch)) repo.branches.push(branch);
  addSystemComment(prScope(pr), `PR #${number} 从分支 ${branch} 创建 → ${repo.defaultBranch}(人类通过工作台创建,不经过 agent run)`);
  startCI(prId);
  state.modal = null;
  state.modalDraft = {};
  toast(`已创建 PR #${number}`);
  navigate(`#/pulls/${prId}`);
  render();
}

// ---------------- CI 模拟 ----------------
function startCI(prId) {
  const pr = state.prs[prId];
  if (!pr) return;
  const repo = repoById(pr.repoId);
  if (!pr.checks.length) {
    addSystemComment(prScope(pr), 'CI:该仓库未配置 required checks,跳过门禁检查。');
    render();
    return;
  }
  const epoch = ++pr.ciEpoch;
  pr.checks.forEach((c) => {
    c.status = 'in_progress';
    c.conclusion = null;
  });
  render();

  setTimeout(() => {
    if (pr.ciEpoch !== epoch || pr.state !== 'open') return;
    const failName = pr.script.ciWillFail ? 'unit-test' : null;
    pr.checks.forEach((c) => {
      if (c.name !== failName) {
        c.status = 'completed';
        c.conclusion = 'success';
      }
    });
    render();
  }, 900);

  setTimeout(() => {
    if (pr.ciEpoch !== epoch || pr.state !== 'open') return;
    const failName = pr.script.ciWillFail ? 'unit-test' : null;
    pr.checks.forEach((c) => {
      c.status = 'completed';
      c.conclusion = c.name === failName ? 'failure' : 'success';
    });
    const failed = pr.checks.filter((c) => c.conclusion === 'failure').map((c) => c.name);
    const parts = pr.checks.map((c) => `${c.name} ${c.conclusion === 'success' ? '成功' : '失败'}`).join(' / ');
    addSystemComment(
      prScope(pr),
      failed.length
        ? `CI 运行完成:${parts}(run #${100 + pr.number})`
        : `CI 运行完成:全部检查通过 ${parts}(run #${100 + pr.number})`
    );
    if (failed.length) {
      addNotification('ci', `CI 失败:${repo.name} #${pr.number} · ${failed.join(', ')} 未通过`, `#/pulls/${pr.id}`);
    }
    render();
  }, 2300);
}

function rerunChecks(prId) {
  const pr = state.prs[prId];
  if (!pr || pr.state !== 'open') {
    toast('PR 不是 open 状态,无法重跑');
    return;
  }
  const failed = pr.checks.filter((c) => c.conclusion === 'failure');
  if (!failed.length) {
    toast('没有失败的 CI 检查可重跑');
    return;
  }
  if (pr.checks.some((c) => c.status === 'in_progress')) {
    toast('CI 正在运行中,请稍候');
    return;
  }
  const epoch = ++pr.ciEpoch;
  failed.forEach((c) => {
    c.status = 'in_progress';
    c.conclusion = null;
    c.runVersion = (c.runVersion || 1) + 1;
  });
  const maxVer = Math.max(...failed.map((c) => c.runVersion));
  addSystemComment(
    prScope(pr),
    `kexer 人工重跑了 ${failed.length} 项失败检查(${failed.map((c) => c.name).join(', ')})· run_version ${maxVer} · 已写审计`
  );
  render();
  setTimeout(() => {
    if (pr.ciEpoch !== epoch || pr.state !== 'open') return;
    failed.forEach((c) => {
      c.status = 'completed';
      c.conclusion = 'success';
    });
    addSystemComment(prScope(pr), `CI 重跑完成:${failed.map((c) => c.name).join(' / ')} 通过`);
    addNotification('ci', `CI 重跑通过:${repoById(pr.repoId).name} #${pr.number}`, `#/pulls/${pr.id}`);
    render();
  }, 1800);
}

// ---------------- 评审助手 ----------------
function triggerReview(prId, userText) {
  const pr = state.prs[prId];
  if (!pr) return;
  if (pr.state !== 'open') {
    toast('PR 已合并/关闭,无需再评审');
    return;
  }
  const scope = prScope(pr);
  if (isRunning(scope, 'review')) {
    toast('评审助手正在评审中');
    return;
  }
  const hc = addComment({
    scope,
    authorType: 'human',
    authorName: 'kexer',
    payload: { type: 'text', body: (userText && userText.trim()) || `@评审助手 评审 PR #${pr.number}` },
  });
  const c = addRunningComment({
    scope,
    assistantKey: 'review',
    runKind: 'review',
    replyTo: hc.id,
    steps: [
      '读取 PR diff(文件清单 + 行号映射)',
      '按 token 预算裁剪上下文(未触发分块)',
      '调用 write_findings 输出结构化审查意见',
      '对照 diff 校验 file / line 并写入 review_result',
    ],
  });
  animateRun(c, () => {
    const script = pr.script.review;
    const reviewId = uid('rr');
    const review = {
      id: reviewId,
      runId: uid('run'),
      headSha: pr.headSha,
      verdict: script.verdict,
      counts: Object.assign({}, script.counts),
      chunked: false,
      skippedFiles: [],
      createdAt: nowTime(),
    };
    if (state.selectedFindings) pr.findings.forEach((f) => delete state.selectedFindings[f.id]);
    const findings = script.findings.map((f, idx) => ({
      id: uid('f'),
      reviewId,
      srcIndex: idx,
      file: f.file,
      lineStart: f.lineStart,
      lineEnd: f.lineEnd,
      severity: f.severity,
      body: f.body,
      suggestion: f.suggestion || '',
      status: 'open',
      resolvedBy: null,
    }));
    pr.review = review;
    pr.findings = findings;
    c.state = 'done';
    c.payload = {
      type: 'review',
      reviewId,
      verdict: review.verdict,
      counts: review.counts,
      summary: script.summary,
      headSha: pr.headSha,
      filesCount: pr.files.length,
      chunked: false,
      skippedFiles: [],
      reviewRun: review.runId,
    };
    addNotification(
      'review',
      review.counts.blocker > 0
        ? `评审完成:${repoById(pr.repoId).name} #${pr.number} 有 ${review.counts.blocker} 个 blocker`
        : `评审完成:${repoById(pr.repoId).name} #${pr.number} 评审通过`,
      `#/pulls/${pr.id}`
    );
    render();
  });
}

function setFindingStatus(findingId, status) {
  const pr = findPrByFinding(findingId);
  if (!pr) return;
  const f = pr.findings.find((x) => x.id === findingId);
  if (!f) return;
  if (!isReviewFresh(pr) || f.reviewId !== pr.review.id) {
    toast('评审已过期(stale),请重新评审后再处理 finding');
    return;
  }
  if (f.status === 'accepted' || f.status === 'fixing') {
    toast('该意见正在/已被开发助手修复,不能人工 resolve/dismiss/reopen');
    return;
  }
  if (status === 'open') {
    if (!['resolved', 'dismissed'].includes(f.status)) {
      toast('该意见当前不可重新打开');
      return;
    }
  } else if (!['resolved', 'dismissed'].includes(status)) {
    return;
  } else if (f.status !== 'open') {
    toast('该意见当前状态不可标记');
    return;
  }
  if (state.selectedFindings) delete state.selectedFindings[findingId];
  f.status = status;
  f.resolvedBy = status === 'open' ? null : 'kexer';
  const label = `${f.severity} · ${f.file}:${f.lineStart}`;
  const text =
    status === 'resolved'
      ? `kexer 标记审查意见已解决(${label})`
      : status === 'dismissed'
        ? `kexer 忽略审查意见(${label})`
        : `kexer 重新打开审查意见(${label})`;
  addSystemComment(prScope(pr), text);
  toast(status === 'dismissed' ? '已忽略该审查意见' : status === 'open' ? '已重新打开审查意见' : '已标记为已解决');
  render();
}

// ---------------- 接受审查建议 → 开发助手 continue_pr 追加提交 ----------------
function isReviewFresh(pr) {
  return !!(pr && pr.review && pr.review.headSha === pr.headSha);
}

function findingFixLabel(f) {
  const range = f.lineEnd && f.lineEnd !== f.lineStart ? `-${f.lineEnd}` : '';
  return `${f.severity.charAt(0).toUpperCase() + f.severity.slice(1)} ${f.file}:${f.lineStart}${range}`;
}

function buildFixedRefundFiles(flags) {
  const svcPath = 'internal/refund/service.go';
  const testPath = 'internal/refund/service_test.go';
  const useInt = !!flags.int;
  const tx = !!flags.tx;
  const tail = tx ? '(事务 + 行锁' + (useInt ? ' · 金额以分计' : '') + ')' : useInt ? '(金额以分计)' : '';
  const svcLines = [
    L('ctx', 28, 28, 'package refund'),
    L('ctx', 29, 29, ''),
    L('ctx', 30, 30, 'type Service struct {'),
    L('ctx', 31, 31, '\trepo Repository'),
    L('ctx', 32, 32, '}'),
    L('ctx', 33, 33, ''),
    L('del', 34, null, '// Refund 对订单发起整单退款。'),
    L('add', null, 34, `// PartialRefund 对订单发起部分金额退款${tail}。`),
    L('add', null, 35, 'func (s *Service) PartialRefund(ctx context.Context, orderID string, amountCents int64) error {'),
  ];
  const condInt = '\t\tif amountCents <= 0 || order.PaidCents-order.RefundedCents < amountCents {';
  const condFloat = '\t\tif amountCents <= 0 || order.PaidCents-float64(order.RefundedCents) < float64(amountCents) {';
  if (tx) {
    svcLines.push(
      L('add', null, 36, '\treturn s.repo.WithTx(ctx, func(tx Repository) error {'),
      L('add', null, 37, '\t\torder, err := tx.FindOrderForUpdate(ctx, orderID)'),
      L('add', null, 38, '\t\tif err != nil {'),
      L('add', null, 39, '\t\t\treturn err'),
      L('add', null, 40, '\t\t}'),
      L('add', null, 41, useInt ? condInt : condFloat),
      L('add', null, 42, '\t\t\treturn ErrInvalidRefundAmount'),
      L('add', null, 43, '\t\t}'),
      L('add', null, 44, '\t\torder.RefundedCents += amountCents'),
      L('add', null, 45, '\t\treturn tx.SaveOrder(ctx, order)'),
      L('add', null, 46, '\t})'),
      L('add', null, 47, '}')
    );
  } else {
    const cond1 = useInt
      ? '\tif amountCents <= 0 || order.PaidCents-order.RefundedCents < amountCents {'
      : '\tif amountCents <= 0 || order.PaidCents-float64(order.RefundedCents) < float64(amountCents) {';
    svcLines.push(
      L('add', null, 36, '\torder, err := s.repo.FindOrder(ctx, orderID)'),
      L('add', null, 37, '\tif err != nil {'),
      L('add', null, 38, '\t\treturn err'),
      L('add', null, 39, '\t}'),
      L('add', null, 40, cond1),
      L('add', null, 41, '\t\treturn ErrInvalidRefundAmount'),
      L('add', null, 42, '\t}'),
      L('add', null, 43, '\torder.RefundedCents += amountCents'),
      L('add', null, 44, '\treturn s.repo.SaveOrder(ctx, order)'),
      L('add', null, 45, '}')
    );
  }
  const fnName = flags.rename ? 'TestPartialRefund_RejectsOverRefund' : 'TestPartialRefund1';
  const testLines = [
    L('ctx', 10, 10, 'package refund'),
    L('ctx', 11, 11, ''),
    L('ctx', 12, 12, `func ${fnName}(t *testing.T) {`),
    L('add', null, 13, '\tsvc := newTestService(t)'),
    L('add', null, 14, '\tif err := svc.PartialRefund(ctx, "o-1", 500); err != nil {'),
    L('add', null, 15, '\t\tt.Fatalf("unexpected err: %v", err)'),
    L('add', null, 16, '\t}'),
    L('ctx', 13, 17, '}'),
  ];
  return [diffFile(svcPath, svcLines), diffFile(testPath, testLines)];
}

function buildAcceptFixFiles(pr, flags) {
  if (pr.files.some((f) => f.path === 'internal/refund/service.go')) return buildFixedRefundFiles(flags);
  if (pr.files.some((f) => f.path === '.gitea/workflows/ci.yml')) {
    return pr.files.map((f) => {
      if (f.path !== '.gitea/workflows/ci.yml') return f;
      return diffFile(
        f.path,
        f.lines.map((l) =>
          l.x && l.x.includes('actions/checkout@v4')
            ? Object.assign({}, l, { x: '      - uses: actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683 # v4.2.2' })
            : l
        )
      );
    });
  }
  return pr.files;
}

function acceptFindings(prId, findingIds) {
  const pr = state.prs[prId];
  if (!pr) return;
  if (pr.state !== 'open') {
    toast('PR 不是 open 状态,无法接受修改');
    return;
  }
  if (!isReviewFresh(pr)) {
    toast('当前评审已过期,请先手动重新评审');
    return;
  }
  const ids = Array.from(new Set(findingIds || []));
  const selected = pr.findings.filter(
    (f) => ids.includes(f.id) && f.status === 'open' && f.suggestion && f.reviewId === pr.review.id
  );
  if (!selected.length) {
    toast('没有可接受修改的审查意见');
    return;
  }
  const scope = prScope(pr);
  if (isRunning(scope, 'implement')) {
    toast('开发助手正在执行中,请稍候');
    return;
  }
  if (pr.taskId) {
    const task = state.tasks[pr.taskId];
    if (task && isDevRunning(task.id, pr.repoId)) {
      toast('该任务/仓库已有进行中的开发 run,请稍候');
      return;
    }
  }
  const repo = repoById(pr.repoId);
  if (state.selectedFindings) selected.forEach((f) => delete state.selectedFindings[f.id]);
  const labels = selected.map(findingFixLabel);
  const hc = addComment({
    scope,
    authorType: 'human',
    authorName: 'kexer',
    payload: {
      type: 'text',
      body: `接受修改建议(${selected.length} 项):${labels.join('、')} → 交给开发助手在当前 PR 分支追加提交`,
    },
  });
  selected.forEach((f) => {
    f.status = 'fixing';
  });
  const c = addRunningComment({
    scope,
    assistantKey: 'dev',
    runKind: 'implement',
    replyTo: hc.id,
    meta: {
      taskId: pr.taskId || null,
      repoId: pr.repoId,
      prId: pr.id,
      fix: true,
      findingIds: selected.map((f) => f.id),
    },
    steps: [
      `读取已接受的 ${selected.length} 项审查建议与当前 PR head`,
      '沙箱内应用修改(受保护路径工具层校验)',
      'sandbox_exec 运行相关测试(egress 仅缓存代理)',
      'CollectPatch → 宿主追加提交到当前 PR 分支(不新建 PR)',
      '更新 PR head_sha 并触发 CI;旧评审标记 stale',
    ],
  });
  animateRun(c, () => {
    const fixFlags = Object.assign({ tx: false, int: false, rename: false }, pr.fixFlags || {});
    selected.forEach((f) => {
      if (f.file === 'internal/refund/service.go') {
        if (f.severity === 'blocker') fixFlags.tx = true;
        if (f.severity === 'major') fixFlags.int = true;
      }
      if (f.file === 'internal/refund/service_test.go' && f.severity === 'nit') fixFlags.rename = true;
    });
    pr.fixFlags = fixFlags;
    const selectedSrc = new Set(selected.map((f) => f.srcIndex));
    const oldSha = pr.headSha;
    const newSha = randHex(7);
    pr.files = buildAcceptFixFiles(pr, fixFlags);
    pr.protectedHits = pr.files.map((f) => f.path).filter((p) => matchProtected(repo, p));
    pr.protectedAck = false;
    pr.headSha = newSha;
    pr.script.ciWillFail = false;
    selected.forEach((f) => {
      f.status = 'accepted';
      f.resolvedBy = 'kexer';
      f.fixedByCommit = newSha;
    });
    const remaining = pr.script.review.findings
      .filter((_, idx) => !selectedSrc.has(idx))
      .map((f) => {
        const copy = Object.assign({}, f);
        if (f.file === 'internal/refund/service.go' && f.severity === 'major') {
          if (fixFlags.tx) {
            copy.lineStart = 41;
            copy.lineEnd = 41;
          } else if (fixFlags.int) {
            copy.lineStart = 40;
            copy.lineEnd = 40;
          }
        }
        return copy;
      });
    const counts = { blocker: 0, major: 0, minor: 0, nit: 0 };
    remaining.forEach((f) => {
      counts[f.severity] = (counts[f.severity] || 0) + 1;
    });
    const verdict = counts.blocker > 0 ? 'changes_requested' : 'approved';
    const summary =
      verdict === 'approved'
        ? remaining.length
          ? `已按接受建议修复;未发现 blocker,仍有 ${remaining.length} 条非阻断建议。`
          : '已按接受建议修复全部问题;未发现剩余问题。'
        : `已按接受建议修复部分问题;仍有 ${counts.blocker} 个未解决 blocker。`;
    pr.script.review = { verdict, counts, summary, findings: remaining };
    c.state = 'done';
    c.payload = {
      type: 'dev_result',
      isFix: true,
      summary: `已按 ${selected.length} 项审查建议应用修改,并在当前 PR 分支追加提交 ${newSha}(未新建 PR)。`,
      prId: pr.id,
      prNumber: pr.number,
      branch: pr.headBranch,
      filesCount: pr.files.length,
      tests: 'go test ./... 通过(沙箱内)',
      protectedHits: pr.protectedHits,
      issueNumber: null,
      repoName: repo.name,
    };
    addSystemComment(
      prScope(pr),
      `开发助手已按审查建议推送修复提交 fix commit ${newSha}(基于 ${oldSha},追加到当前 PR 分支,未新建 PR);旧评审已过期,请手动唤起评审助手重新评审`
    );
    addNotification('run', `修复提交已推送:${repo.name} #${pr.number} · 请手动重新评审`, `#/pulls/${pr.id}`);
    startCI(pr.id);
    render();
  });
}

// ---------------- 运维助手 ----------------
function triggerOps(prId, userText) {
  const pr = state.prs[prId];
  if (!pr) return;
  const scope = prScope(pr);
  if (isRunning(scope, 'diagnose')) {
    toast('运维助手正在诊断中');
    return;
  }
  const hc = addComment({
    scope,
    authorType: 'human',
    authorName: 'kexer',
    payload: { type: 'text', body: (userText && userText.trim()) || '@运维助手 诊断 CI 失败' },
  });
  const c = addRunningComment({
    scope,
    assistantKey: 'ops',
    runKind: 'diagnose',
    replyTo: hc.id,
    steps: ['读取 CI run 与失败 job 日志(zip 归档解析)', '对照 PR diff 判断失败原因', '生成诊断结论与建议(无 rerun 工具)'],
  });
  animateRun(c, () => {
    const failed = pr.checks.filter((x) => x.conclusion === 'failure');
    c.state = 'done';
    if (!failed.length) {
      c.payload = { type: 'text', body: '当前 PR 没有失败的 CI 检查,暂不需要诊断。如果 CI 仍在运行,请等待完成后刷新查看。' };
      render();
      return;
    }
    const checkNames = failed.map((x) => x.name).join(', ');
    c.payload = {
      type: 'diagnose',
      check: checkNames,
      runId: `run #${100 + pr.number}`,
      summary: '失败与代码逻辑无关:测试依赖下载阶段被缓存代理重置连接。',
      rootCause:
        '`go test` 在拉取依赖时连接缓存代理被重置(dial tcp 10.0.8.21:8081: connection reset by peer),测试进程以退出码 1 中断。',
      evidence: [
        'GOPROXY=http://proxy.wb:8081(容器 egress 唯一出口)',
        '12:04:17 dial tcp 10.0.8.21:8081: connection reset by peer',
        'go test ./internal/refund: exit status 1',
      ],
      suggestions: [
        '由人类点击"人工重跑"重跑失败检查(该失败与代码无关,重跑预期通过)',
        '若连续失败:检查 runner 到缓存代理的连通性与代理并发容量',
        '运维助手没有 rerun 工具,重跑必须由人类触发并写审计',
      ],
    };
    addNotification('run', `运维助手完成 CI 诊断:${repoById(pr.repoId).name} #${pr.number}`, `#/pulls/${pr.id}`);
    render();
  });
}

// ---------------- 合并门禁 ----------------
function computeGate(pr) {
  const repo = repoById(pr.repoId);
  const reasons = [];
  const rows = [];

  rows.push({ state: 'ok', label: '操作者:人类', detail: 'kexer · admin / repo write(非 bot)' });

  if (pr.state === 'open' && pr.mergeable) {
    rows.push({ state: 'ok', label: 'PR 可合并', detail: `open · ${pr.headBranch} → ${pr.baseBranch}` });
  } else {
    const isOpen = pr.state === 'open';
    rows.push({
      state: isOpen ? 'bad' : 'pending',
      label: 'PR 可合并',
      detail: isOpen ? '存在合并冲突' : `PR 已${pr.state === 'merged' ? '合并' : '关闭'}`,
    });
    if (isOpen) reasons.push('PR 存在合并冲突');
  }

  let openBlockers = 0;
  let firstOpenBlockerId = null;
  let reviewFresh = false;

  if (!pr.review) {
    rows.push({ state: 'pending', label: '最新评审覆盖当前 head_sha', detail: '尚无评审结果,请 @评审助手 评审 PR' });
    reasons.push('尚无评审结果(@评审助手 评审 PR)');
  } else if (pr.review.headSha !== pr.headSha) {
    rows.push({
      state: 'bad',
      label: '最新评审覆盖当前 head_sha',
      detail: `评审 ${pr.review.headSha} ≠ 当前 ${pr.headSha},已过期`,
    });
    reasons.push('评审结果已过期(head_sha 变化),需重新评审');
  } else {
    reviewFresh = true;
    rows.push({
      state: 'ok',
      label: '最新评审覆盖当前 head_sha',
      detail: `${pr.review.verdict} · head ${pr.headSha}`,
    });
  }

  if (!pr.review || !reviewFresh) {
    rows.push({ state: 'pending', label: '无未解决的 blocker', detail: '等待有效评审结果' });
  } else if (pr.review.verdict === 'invalid') {
    rows.push({ state: 'bad', label: '无未解决的 blocker', detail: '评审结果无效' });
    reasons.push('评审结果无效');
  } else {
    const open = pr.findings.filter((f) => f.reviewId === pr.review.id && f.severity === 'blocker' && f.status === 'open');
    openBlockers = open.length;
    firstOpenBlockerId = open[0] ? open[0].id : null;
    if (openBlockers > 0) {
      rows.push({
        state: 'bad',
        label: '无未解决的 blocker',
        detail: `还有 ${openBlockers} 个未解决`,
        findingId: firstOpenBlockerId,
      });
      reasons.push(`存在 ${openBlockers} 个未解决的 blocker(仅人类可标记解决)`);
    } else {
      rows.push({
        state: 'ok',
        label: '无未解决的 blocker',
        detail: pr.review.counts.blocker > 0 ? '已由人类标记解决或忽略(无 open blocker)' : '无 blocker',
      });
    }
  }

  const reviewChunked = !!(pr.review && pr.review.chunked);
  const allowPartial = !!repo.allowPartialReview;
  if (!pr.review || !reviewFresh) {
    rows.push({ state: 'pending', label: '评审覆盖范围', detail: '等待有效评审结果' });
  } else if (reviewChunked && !allowPartial) {
    rows.push({
      state: 'bad',
      label: '评审覆盖范围',
      detail: `分块评审未覆盖全量(skipped ${(pr.review.skippedFiles || []).length} 个文件),仓库 allow_partial_review=false`,
    });
    reasons.push('分块评审未覆盖全量,需全量评审或仓库允许 allow_partial_review');
  } else {
    rows.push({
      state: 'ok',
      label: '评审覆盖范围',
      detail: reviewChunked ? '分块评审(仓库允许部分评审)' : '全量评审(未分块)',
    });
  }

  const inProgress = pr.checks.filter((c) => c.status !== 'completed');
  const failed = pr.checks.filter((c) => c.status === 'completed' && c.conclusion !== 'success');
  const missing = repo.requiredChecks.filter((n) => !pr.checks.some((c) => c.name === n));
  if (!repo.requiredChecks.length) {
    rows.push({ state: 'ok', label: 'CI 必过检查', detail: '该仓库未配置 required checks' });
  } else if (inProgress.length) {
    rows.push({ state: 'pending', label: 'CI 必过检查', detail: `进行中 / 等待运行:${inProgress.map((c) => c.name).join(' / ')}` });
    reasons.push(`CI 检查进行中:${inProgress.map((c) => c.name).join(' / ')}`);
  } else if (failed.length) {
    rows.push({ state: 'bad', label: 'CI 必过检查', detail: `未通过:${failed.map((c) => c.name).join(' / ')}` });
    reasons.push(`CI 检查未通过:${failed.map((c) => c.name).join(' / ')}`);
  } else if (missing.length) {
    rows.push({ state: 'bad', label: 'CI 必过检查', detail: `缺少 / 等待触发:${missing.join(' / ')}` });
    reasons.push(`缺少必过检查:${missing.join(' / ')}`);
  } else {
    rows.push({ state: 'ok', label: 'CI 必过检查', detail: `全部通过:${repo.requiredChecks.join(' / ')}` });
  }

  if (pr.protectedHits.length) {
    if (pr.protectedAck) {
      rows.push({ state: 'ok', label: '受保护路径确认', detail: `已由人类确认:${pr.protectedHits.join(', ')}` });
    } else {
      rows.push({
        state: 'bad',
        label: '受保护路径确认',
        detail: `命中:${pr.protectedHits.join(', ')},需 ${repo.protectedAckMinRole || 'admin'} 角色人类勾选确认`,
      });
      reasons.push(`变更命中受保护路径:${pr.protectedHits.join(', ')}`);
    }
  } else {
    rows.push({ state: 'ok', label: '受保护路径确认', detail: '未命中受保护路径(服务端按当前 diff 计算)' });
  }

  const allowed = pr.state === 'open' && pr.mergeable && reasons.length === 0;
  return {
    allowed,
    rows,
    reasons,
    openBlockers,
    needsAck: pr.protectedHits.length > 0 && !pr.protectedAck,
    ackAuthorized: true,
    source: 'projection-preview',
  };
}

function doMerge(prId) {
  const pr = state.prs[prId];
  if (!pr) return;
  const gate = computeGate(pr);
  if (!gate.allowed) {
    state.modal = null;
    toast('门禁未通过,无法合并');
    render();
    return;
  }
  const repo = repoById(pr.repoId);
  pr.state = 'merged';
  pr.mergedBy = 'kexer';
  pr.mergedAt = nowTime();
  pr.mergeCommit = randHex(7);
  pr.ciEpoch++;
  const task = pr.taskId ? state.tasks[pr.taskId] : null;
  let issueNumber = null;
  if (task) {
    const b = task.bindings.find((x) => x.repoId === pr.repoId);
    if (b) {
      b.issueState = 'closed';
      issueNumber = b.issueNumber;
    }
  }
  addSystemComment(
    prScope(pr),
    `已由 kexer 合并到 ${pr.baseBranch}(merge commit ${pr.mergeCommit})。${task && issueNumber ? `关联 Issue #${issueNumber} 已显式关闭(CloseIssue)。` : ''}`
  );
  if (task) {
    const st = deriveTaskStatus(task);
    const label = (TASK_STATUS_META[st] || [st])[0];
    addSystemComment(
      reqScope(task.reqId),
      `任务「${task.title}」状态:${label}${st === 'done' ? '(全部绑定仓库的 Issue 已关闭)' : ''}`
    );
  }
  addNotification('merge', `已合并 PR #${pr.number}:${repo.name} → ${pr.baseBranch}`, `#/pulls/${pr.id}`);
  state.modal = null;
  state.modalDraft = {};
  toast(`PR #${pr.number} 已合并`);
  render();
}

// ---------------- 输入处理 ----------------
function handleComposerSend(scope) {
  const text = (state.drafts[scope] || '').trim();
  if (!text) {
    toast('请输入评论内容');
    return;
  }
  state.drafts[scope] = '';
  state.mentionOpen = null;
  const isReq = scope.startsWith('requirement:');
  const id = scope.split(':')[1];
  const has = (kw) => text.includes(kw);

  const replyNotApplicable = (assistantKey, message) => {
    const hc = addComment({ scope, authorType: 'human', authorName: 'kexer', payload: { type: 'text', body: text } });
    addAssistantDoneText(scope, assistantKey, message, hc.id);
    render();
  };

  if (has('需求助手') || has('bot-requirement') || /\/decompose/i.test(text)) {
    if (isReq) triggerDecompose(id, text);
    else replyNotApplicable('req', '需求拆解请在具体需求页面的评论区进行。');
    return;
  }
  if (has('开发助手') || has('bot-dev')) {
    if (isReq) openDispatchPicker(id, text);
    else replyNotApplicable('dev', 'PR 上的修改请使用「接受审查建议修复」或在任务页显式 continue_pr;这里可 @评审助手 评审 PR,或 @运维助手 诊断 CI。');
    return;
  }
  if (has('评审助手') || has('bot-review')) {
    if (!isReq) triggerReview(id, text);
    else replyNotApplicable('review', '请在具体 PR 页面 @评审助手 发起评审(review_result 需绑定 PR 与 head_sha)。');
    return;
  }
  if (has('运维助手') || has('bot-ops')) {
    if (!isReq) triggerOps(id, text);
    else replyNotApplicable('ops', '请在 PR 页面 @运维助手 诊断 CI 失败。');
    return;
  }
  addComment({ scope, authorType: 'human', authorName: 'kexer', payload: { type: 'text', body: text } });
  render();
}

function focusComposer(scope) {
  const el = document.querySelector(`[data-draft-scope="${scope}"]`);
  if (el) {
    el.focus();
    try {
      const len = el.value.length;
      el.setSelectionRange(len, len);
    } catch (e) {
      /* ignore */
    }
  }
}

function openNewRequirementModal() {
  state.modal = { type: 'new-requirement' };
  state.modalDraft = { title: '', body: '', attachments: [] };
  state.modalError = '';
  render();
}

function submitNewRequirement() {
  const d = state.modalDraft || {};
  const title = (d.title || '').trim();
  if (!title) {
    state.modalError = '请填写需求标题';
    render();
    return;
  }
  const id = 'req-' + state.nextReqNumber++;
  const req = {
    id,
    title,
    status: 'open',
    author: 'kexer',
    createdAt: nowTime(),
    body: (d.body || '').trim() || '(未填写正文)',
    attachments: (d.attachments || []).map((a) => ({
      kind: a.kind,
      name: a.name,
      size: a.size,
      // 对齐后端:图片 parse_status=skipped;文档 pending → 由解析队列异步回填 ready/failed
      parseStatus: a.kind === 'png' ? 'skipped' : 'pending',
      parseError: null,
    })),
  };
  state.requirements[id] = req;
  state.requirementOrder.unshift(id);
  state.modal = null;
  state.modalDraft = {};
  state.modalError = '';
  toast('需求已创建');
  navigate(`#/requirements/${id}`);
  const pendingDocs = req.attachments.filter((a) => a.parseStatus === 'pending');
  if (pendingDocs.length) {
    setTimeout(() => {
      pendingDocs.forEach((a) => {
        if (a.parseStatus === 'pending') a.parseStatus = 'parsing';
      });
      render();
    }, 450);
    setTimeout(() => {
      let changed = false;
      pendingDocs.forEach((a) => {
        if (a.parseStatus === 'parsing') {
          a.parseStatus = 'ready';
          changed = true;
        }
      });
      if (changed) {
        toast('附件解析完成(模拟 SSE attachment.updated)');
        render();
      }
    }, 1500);
  }
}

function submitDispatchPick() {
  const m = state.modal;
  if (!m) return;
  const sel = document.querySelector('[data-modal-field="bind"]');
  const val = sel ? sel.value : state.modalDraft.bind || '';
  const [taskId, repoId] = String(val).split('|');
  if (!taskId || !repoId) {
    toast('请选择任务与仓库');
    return;
  }
  const text = m.text || '';
  state.modal = null;
  state.modalDraft = {};
  triggerDev(taskId, repoId, text);
}

function openAssistantModal(key) {
  const a = assistantOf(key);
  state.modal = { type: 'assistant-config', assistantKey: key };
  state.modalDraft = {
    provider: a.provider,
    model: a.model,
    vision: !!a.vision,
    prompt: a.prompt,
  };
  state.modalError = '';
  render();
}

function saveAssistantConfig() {
  const m = state.modal;
  if (!m) return;
  const a = assistantOf(m.assistantKey);
  const d = state.modalDraft || {};
  if (!a) {
    state.modal = null;
    render();
    return;
  }
  a.provider = d.provider || a.provider;
  a.model = (d.model || '').trim() || a.model;
  a.vision = !!d.vision;
  a.prompt = (d.prompt || '').trim() || a.prompt;
  state.modal = null;
  state.modalDraft = {};
  toast('助手配置已保存(仅 admin · 新 run 生效)');
  render();
}

function openSkillModal(assistantKey, skillId) {
  const a = assistantOf(assistantKey);
  const s = skillId ? a.skills.find((x) => x.id === skillId) : null;
  state.modal = { type: 'skill', assistantKey, skillId: skillId || null };
  state.modalDraft = {
    name: s ? s.name : '',
    appliesTo: s ? s.appliesTo : 'decompose',
    content: s ? s.content : '# 新 Skill\n\n- 说明\n',
  };
  state.modalError = '';
  render();
}

function saveSkill() {
  const m = state.modal;
  if (!m) return;
  const d = state.modalDraft || {};
  const name = (d.name || '').trim();
  if (!name) {
    state.modalError = '请填写 Skill 名称';
    render();
    return;
  }
  const a = assistantOf(m.assistantKey);
  if (m.skillId) {
    const s = a.skills.find((x) => x.id === m.skillId);
    if (s) {
      s.name = name;
      s.appliesTo = d.appliesTo || s.appliesTo;
      s.content = d.content || '';
      s.version = (s.version || 1) + 1;
      toast(`已保存 Skill「${s.name}」· version ${s.version}`);
    }
  } else {
    a.skills.push({
      id: uid('sk'),
      name,
      appliesTo: d.appliesTo || 'decompose',
      content: d.content || '',
      version: 1,
    });
    toast(`已创建 Skill「${name}」· version 1`);
  }
  state.modal = null;
  state.modalDraft = {};
  render();
}

function submitSshKey() {
  const f = state.sshForm || {};
  const key = (f.publicKey || '').trim();
  const title = (f.title || '').trim() || 'my-key';
  if (!/^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521))\s+[A-Za-z0-9+/=]+/.test(key)) {
    state.sshForm.error = '请输入合法的 OpenSSH 公钥(ssh-ed25519 / ssh-rsa / ecdsa-sha2-nistp256…),只接受公钥文本';
    render();
    return;
  }
  let h = 5381;
  for (let i = 0; i < key.length; i++) h = ((h * 33) ^ key.charCodeAt(i)) >>> 0;
  const fp = 'SHA256:' + h.toString(36) + 'x' + randHex(6);
  const keyId = ++state.nextGiteaKeyId;
  state.sshKeys.push({
    id: uid('key'),
    title,
    publicKey: key,
    fingerprint: fp,
    giteaKeyId: keyId,
    createdAt: '2026-12-29',
  });
  state.sshForm = { title: '', publicKey: '', error: '' };
  toast('公钥已通过 Gitea Admin API 绑定到账号');
  render();
}

// ---------------- 视图:壳层 ----------------
function sectionTitle(route) {
  switch (route.section) {
    case 'requirements': {
      if (route.id && state.requirements[route.id]) return state.requirements[route.id].title;
      return '需求';
    }
    case 'pulls': {
      if (route.id && state.prs[route.id]) return `PR #${state.prs[route.id].number}`;
      return 'Pull Requests';
    }
    case 'runs':
      return '运行队列';
    case 'repos':
      return '代码仓库';
    case 'assistants':
      return '助手与 Skill';
    case 'notifications':
      return '通知';
    case 'ssh-keys':
      return 'SSH Key';
    default:
      return '工作台';
  }
}

function renderSidebar() {
  const route = state.route;
  const openPrCount = state.prOrder.map((id) => state.prs[id]).filter((p) => p && p.state === 'open').length;
  const unread = unreadCount();
  const runCount = queuedRuns().length + activeRuns().length;
  const items = [
    { section: 'requirements', label: '需求', href: '#/requirements', icon: 'req' },
    { section: 'runs', label: '运行队列', href: '#/runs', icon: 'runs', badge: runCount || null },
    { section: 'pulls', label: 'Pull Requests', href: '#/pulls', icon: 'pr', badge: openPrCount || null },
    { section: 'repos', label: '代码仓库', href: '#/repos', icon: 'repo' },
    { section: 'assistants', label: '助手与 Skill', href: '#/assistants', icon: 'bot' },
    { section: 'notifications', label: '通知', href: '#/notifications', icon: 'bell', badge: unread || null },
    { section: 'ssh-keys', label: 'SSH Key', href: '#/ssh-keys', icon: 'key' },
  ];
  const nav = items
    .map((it) => {
      const active = route.section === it.section;
      return `<a class="nav-item ${active ? 'active' : ''}" href="${it.href}">
        <span class="nav-ico">${WB.icon(it.icon)}</span>
        <span class="nav-label-text">${esc(it.label)}</span>
        ${it.badge ? `<span class="nav-badge">${it.badge}</span>` : ''}
      </a>`;
    })
    .join('');
  return `<aside class="sidebar">
    <a class="brand" href="#/requirements/req-1">
      <div class="brand-mark">W</div>
      <div><div class="brand-name">Mini Workflow</div><div class="brand-sub">AI 研发工作台 · 原型</div></div>
    </a>
    <nav class="nav">
      <div class="nav-label">工作台</div>
      ${nav}
    </nav>
    <div class="sidebar-foot">
      <div class="demo-note"><b>演示路径</b><br>拆解需求 → 确认绑定(异步建 Issue) → 派发开发 → PR 评审 / 合并。<br><b>运行队列</b>看槽位占用与真实排队。</div>
      <div class="foot-note">Mock 数据 · 无后端 · 刷新重置</div>
      ${WB.button({ label: '重置演示数据', size: 'small', action: 'reset-demo' })}
    </div>
  </aside>`;
}

function renderTopbar() {
  const title = sectionTitle(state.route);
  const unread = unreadCount();
  return `<header class="topbar">
    <div class="topbar-left">
      <span class="crumb">${state.route.section === 'requirements' && state.route.id ? '需求 / ' : ''}${esc(title)}</span>
    </div>
    <div class="topbar-right">
      <button type="button" class="btn small theme-btn" data-action="toggle-theme" title="切换亮色 / 暗色模式" aria-label="切换亮色或暗色模式">${WB.icon(currentTheme() === 'dark' ? 'sun' : 'moon')}<span>${currentTheme() === 'dark' ? '亮色' : '暗色'}</span></button>
      <span class="mock-pill" title="provider_mode=mock 时显示;真实部署替换为 live 或隐藏">开发模式 · MockProvider</span>
      <a class="icon-btn" href="#/notifications" title="通知">
        ${WB.icon('bell')}${unread ? `<span class="icon-badge">${unread}</span>` : ''}
      </a>
      <div class="user-chip">
        <span class="avatar av-human">K</span>
        <div><div class="user-name">kexer</div><div class="user-sub">admin · Gitea OAuth</div></div>
      </div>
    </div>
  </header>`;
}

function renderShell(pageEnter) {
  return `<div class="app">${renderSidebar()}<div class="main">${renderTopbar()}<main class="content${pageEnter ? ' page-enter' : ''}">${renderContent()}</main></div></div>`;
}

function renderContent() {
  const r = state.route;
  switch (r.section) {
    case 'requirements':
      return r.id ? renderRequirementDetail(r.id) : renderRequirementsPage();
    case 'runs':
      return renderRunsPage();
    case 'pulls':
      return r.id ? renderPullDetail(r.id) : renderPullsPage();
    case 'repos':
      return renderReposPage();
    case 'assistants':
      return renderAssistantsPage();
    case 'notifications':
      return renderNotificationsPage();
    case 'ssh-keys':
      return renderSshPage();
    default:
      return `<div class="card empty">页面不存在。<a href="#/requirements">返回需求列表</a></div>`;
  }
}

// ---------------- 视图:需求 ----------------
function renderRequirementsPage() {
  const reqs = state.requirementOrder.map((id) => state.requirements[id]).filter(Boolean);
  const cards = reqs
    .map((req) => {
      const tasks = tasksOfReq(req.id);
      const prs = prsOfReq(req.id);
      const st = deriveReqStatus(req.id);
      const excerpt = String(req.body || '').replace(/\n+/g, ' ');
      return `<a class="card req-card" href="#/requirements/${req.id}">
        <div class="req-card-top">${badge(st.label, st.color)}<span class="mono muted">${esc(req.id)}</span></div>
        <h3>${esc(req.title)}</h3>
        <p class="req-excerpt">${esc(excerpt.slice(0, 92))}${excerpt.length > 92 ? '…' : ''}</p>
        <div class="req-card-meta">
          <span>${tasks.length} 个任务</span><span>${prs.length} 个 PR</span>
          <span>${commentsFor(reqScope(req.id)).length} 条评论</span>
          <span class="muted">${esc(req.author)} · ${esc(req.createdAt)}</span>
        </div>
      </a>`;
    })
    .join('');
  return `${WB.pageHead({
    title: '需求',
    sub: '提需求 → @AI 拆解 → 绑定仓库并创建 Issue → 派发开发并提交 PR(评审助手在 PR 页手动唤起)',
    actions: WB.button({ label: '+ 新建需求', variant: 'primary', action: 'open-new-requirement' }),
  })}
    <div class="req-grid">${cards}</div>`;
}

function attachmentStatusBadge(a) {
  if (a.kind === 'png') {
    const reqAsst = assistantOf('req');
    return reqAsst && reqAsst.vision ? badge('vision 输入', 'blue') : badge('助手不支持 vision', 'slate');
  }
  switch (a.parseStatus) {
    case 'ready':
      return badge('已抽取文本', 'green');
    case 'pending':
      return badge('排队解析…', 'slate');
    case 'parsing':
      return badge('解析中…', 'amber');
    case 'failed':
      return badge(`解析失败${a.parseError ? ': ' + a.parseError : ''}`, 'red');
    case 'skipped':
      return badge('不解析', 'slate');
    default:
      return badge(a.note || '待解析', 'slate');
  }
}

function renderRequirementDetail(reqId) {
  const req = state.requirements[reqId];
  if (!req) return `<div class="card empty">未找到需求。<a href="#/requirements">返回需求列表</a></div>`;
  const tasks = tasksOfReq(reqId);
  const st = deriveReqStatus(reqId);
  const progress = renderReqProgress(req);
  const att = (req.attachments || [])
    .map(
      (a) =>
        `<span class="att-chip"><span class="att-kind ${esc(a.kind)}">${esc(String(a.kind).toUpperCase())}</span><span>${esc(a.name)}</span><span class="muted">${esc(a.size)}</span>${attachmentStatusBadge(a)}</span>`
    )
    .join('');
  const quick =
    (tasks.length
      ? ''
      : `<button type="button" class="btn ai small" data-action="quick-decompose" data-req="${esc(reqId)}">@需求助手 拆解需求</button>`) +
    `<button type="button" class="btn ai small" data-action="quick-dispatch" data-req="${esc(reqId)}">@开发助手 实现任务</button>`;
  return `<div class="back-row"><a class="back-link" href="#/requirements">← 需求列表</a></div>
    <div class="card req-head">
      <div class="req-top">${badge(st.label, st.color)}<span class="mono muted">${esc(req.id)}</span><span class="muted">创建人 ${esc(req.author)} · ${esc(req.createdAt)}</span></div>
      <h1>${esc(req.title)}</h1>
      <div class="req-body">${fmt(req.body)}</div>
      <div class="att-row">${att || '<span class="muted small">无附件</span>'}</div>
    </div>
    ${progress}
    ${
      !tasks.length
        ? `<div class="hint-banner">点击下方快捷指令「@需求助手 拆解需求」开始;AI 输出为 Mock 模拟(structured payload),不会自动创建 Issue。也可以 <button type="button" class="link-btn" data-action="open-task-create" data-req="${esc(reqId)}">手动新增任务</button> 自行拆分。</div>`
        : ''
    }
    ${tasks.length ? renderTaskMatrix(req) : ''}
    ${renderCommentsPanel(reqScope(reqId), {
      title: '评论与活动',
      sub: '人类与 AI 共用同一时间线;输入 @ 或点击快捷指令触发 agent run',
      quick,
      placeholder: '评论需求… 例如 @需求助手 拆解需求',
      hint: '指令按 (comment_id, kind) 幂等;同一 binding 同时仅 1 个活跃 implement run',
    })}`;
}

function renderReqProgress(req) {
  const tasks = tasksOfReq(req.id);
  if (!tasks.length) return '';
  const counts = { draft: 0, open: 0, in_progress: 0, in_review: 0, done: 0, closed: 0 };
  tasks.forEach((t) => {
    const st = deriveTaskStatus(t);
    counts[st] = (counts[st] || 0) + 1;
  });
  const submitted = tasks.filter((t) => ['pr_submitted', 'merged'].includes(taskRequirementStage(t))).length;
  const pct = Math.round((submitted / tasks.length) * 100);
  const chips = [];
  if (counts.draft) chips.push(badge(`草稿 ${counts.draft}`, 'slate'));
  if (counts.open) chips.push(badge(`待开发 ${counts.open}`, 'blue'));
  if (counts.in_progress) chips.push(badge(`开发中 ${counts.in_progress}`, 'amber'));
  if (counts.in_review) chips.push(badge(`待评审 ${counts.in_review}`, 'violet'));
  if (counts.done) chips.push(badge(`已完成 ${counts.done}`, 'green'));
  if (counts.closed) chips.push(badge(`已关闭 ${counts.closed}`, 'slate'));
  return `<div class="req-progress">
    <div class="req-progress-head">
      <span>任务进度 <b>${submitted}/${tasks.length}</b> 已提交 PR</span>
      <div class="chips">${chips.join('')}</div>
    </div>
    <div class="req-progress-bar"><span style="transform:scaleX(${(pct / 100).toFixed(3)})"></span></div>
    <div class="req-progress-note">需求页进度统计到「已提交 PR」;任务徽标为 canonical 状态(待评审/已完成),全部绑定 Issue 关闭(合并后)任务才「已完成」;评审、合并与 CI 在对应 PR 页面处理(评审助手需手动唤起)。</div>
  </div>`;
}

function renderTaskMatrix(req) {
  const tasks = tasksOfReq(req.id);
  const pending = pendingBindingsCount(req.id);
  const rows = tasks
    .map((t) => {
      const draft = state.bindDraft[t.id] || [];
      const draftUnbound = draft.filter((repoId) => !t.bindings.some((b) => b.repoId === repoId));
      const st = deriveTaskStatus(t);
      const statusInfo = TASK_STATUS_META[st] || [st, 'slate'];
      const editable = taskEditable(t);
      const deletable = taskDeletable(t);
      const draftChips = draftUnbound
        .map((repoId) => {
          const r = repoById(repoId);
          return `<span class="repo-pick-chip">
            <span class="mono">${esc(r.name)}</span>
            ${t.suggestedRepoId === repoId ? '<span class="suggest-mini">AI 建议</span>' : ''}
            <button type="button" class="chip-x" data-action="remove-draft-repo" data-task="${esc(t.id)}" data-repo="${esc(repoId)}" title="移除">×</button>
          </span>`;
        })
        .join('');
      const bindingsHtml = t.bindings.length
        ? t.bindings
            .map((b) => {
              const r = repoById(b.repoId);
              const running = isDevRunning(t.id, b.repoId);
              const openPr = Object.values(state.prs).find(
                (p) => p.taskId === t.id && p.repoId === b.repoId && p.state === 'open'
              );
              const issueLabel = `${r.name}#${b.issueNumber || '…'}`;
              const stBadge =
                b.issueState === 'closed'
                  ? badge('已完成', 'green')
                  : b.issueState === 'creating'
                    ? badge('创建 Issue 中…', 'amber')
                    : b.issueState === 'failed'
                      ? badge('创建失败', 'red')
                      : openPr
                        ? badge('待评审', 'violet')
                        : badge('待开发', 'blue');
              const action =
                b.issueState === 'closed'
                  ? ''
                  : b.issueState === 'creating'
                    ? '<span class="inline-loading muted small"><span class="spinner small"></span> 等待 Gitea CreateIssue…</span>'
                    : b.issueState === 'failed'
                      ? `<button type="button" class="btn small" data-action="sync-issues" data-task="${esc(t.id)}">重试同步 Issue</button>`
                      : running
                        ? '<span class="badge amber">开发中…</span>'
                        : openPr
                          ? `<a class="btn small ghost" href="#/pulls/${esc(openPr.id)}">查看 PR #${openPr.number}</a>`
                          : `<button type="button" class="btn small" data-action="dispatch-binding" data-task="${esc(t.id)}" data-repo="${esc(b.repoId)}">派发 @开发助手</button>`;
              return `<div class="bind-card ${b.issueState === 'creating' ? 'is-creating' : b.issueState === 'failed' ? 'is-failed' : ''}">
                <div class="bind-top">
                  <span class="repo-chip mono">${esc(issueLabel)}</span>
                  ${stBadge}
                </div>
                ${action ? `<div class="bind-action">${action}</div>` : ''}
              </div>`;
            })
            .join('')
        : '<div class="bind-empty muted small">尚未绑定 Issue</div>';
      const pickLabel = t.bindings.length ? '添加仓库' : draft.length ? '调整绑定' : '选择仓库';
      const taskActions =
        editable || deletable
          ? `<span class="task-row-actions">
              ${editable ? `<button type="button" class="btn small ghost task-mini-btn" data-action="open-task-edit" data-task="${esc(t.id)}" title="编辑任务标题与说明">编辑</button>` : ''}
              ${deletable ? `<button type="button" class="btn small ghost task-mini-btn" data-action="open-task-delete" data-task="${esc(t.id)}" title="删除未绑定仓库的草稿任务">删除</button>` : ''}
            </span>`
          : '';
      const suggestionLine = t.suggestedRepoId
        ? `<div class="suggest-line">AI 建议:${esc(repoById(t.suggestedRepoId)?.name || t.suggestedRepoId)} · 置信度 ${esc(t.score)} — ${esc(t.reason)}</div>`
        : `<div class="suggest-line manual">人工新增任务 · 暂无 AI 仓库建议;请点击「选择仓库」手动绑定仓库(建议仅作参考)</div>`;
      return `<div class="task-row">
        <div class="task-main">
          <div class="task-title-row">
            <span class="task-title">${esc(t.title)}</span>
            ${badge(statusInfo[0], statusInfo[1])}
            ${t.source === 'manual' ? badge('人工新增', 'blue') : ''}
            ${t.humanEdited ? badge('人工已修改', 'slate') : ''}
            ${taskActions}
          </div>
          <div class="task-sub">${esc(t.summary || '')}</div>
          ${renderTaskProgress(t)}
          <div class="task-bind-row">
            <span class="task-bind-label">绑定仓库</span>
            <div class="task-bind-chips">
              ${draftChips}
              <button type="button" class="btn small ghost" data-action="open-repo-picker" data-task="${esc(t.id)}">${pickLabel}</button>
            </div>
          </div>
          ${suggestionLine}
        </div>
        <div class="task-side">
          <div class="task-side-label">Issue / 派发</div>
          ${bindingsHtml}
        </div>
      </div>`;
    })
    .join('');
  return `<section class="card section" id="tasks-section">
    <div class="card-head">
      <div><h2>任务拆解与仓库绑定</h2>
        <p class="sub">拆解维度是能力,仓库是代码边界;一个任务可绑定多个仓库。AI 只建议,人类可编辑 / 新增 / 删除草稿任务并确认后创建 Issue;未绑定不可派发。仓库较多时通过搜索选择,不再使用宽表格。</p></div>
      <div class="head-actions">
        <button type="button" class="btn small" data-action="open-task-create" data-req="${esc(req.id)}">+ 新增任务</button>
        <button type="button" class="btn small" data-action="adopt-suggestions" data-req="${esc(req.id)}">采纳全部 AI 建议</button>
        <button type="button" class="btn primary small" data-action="confirm-bindings" data-req="${esc(req.id)}" ${pending ? '' : 'disabled'}>确认绑定并创建 Issue${pending ? ` (${pending})` : ''}</button>
      </div>
    </div>
    <div class="task-list">${rows}</div>
    <div class="matrix-foot">人工编辑/新增/删除任务会写系统评论与审计;编辑已绑定 Issue 的任务会投递 outbox <code>issue.update_requested</code> 同步 Gitea 标题/描述(已完成/已关闭不可编辑);仅未绑定仓库的草稿可删除。确认绑定后:先写 task_repo_binding(issue_state=creating) 并投递 outbox 异步调 Gitea CreateIssue,成功后回填 repo#number 并置 open(失败可重试同步);未建 Issue / failed 阻塞派发;受保护路径变更会在 PR 合并门禁中要求人类确认。</div>
  </section>`;
}

// ---------------- 视图:评论区 ----------------
function renderCommentsPanel(scope, opts) {
  opts = opts || {};
  const comments = commentsFor(scope);
  const draft = state.drafts[scope] || '';
  const quickHtml = opts.quick ? `<div class="quick-row"><span class="quick-label">快捷指令</span>${opts.quick}</div>` : '';
  const timeline = comments.length
    ? comments.map((c) => renderComment(c)).join('')
    : WB.empty('还没有评论,点击上方快捷指令试试。');
  return `<section class="card comments-card" id="comments-${esc(scope.replace(':', '-'))}">
    <div class="card-head">
      <div><h2>${esc(opts.title || '评论与活动')}</h2><p class="sub">${esc(opts.sub || '人类与 AI 共用同一时间线;输入 @ 或点击快捷指令触发 agent run')}</p></div>
      <span class="badge slate">${comments.length} 条</span>
    </div>
    ${quickHtml}
    <div class="timeline">${timeline}</div>
    <form class="composer" data-form="composer" data-scope="${esc(scope)}">
      <div class="composer-box">
        <textarea rows="3" data-draft-scope="${esc(scope)}" data-focus="composer-${esc(scope)}" placeholder="${esc(opts.placeholder || '写下评论… 输入 @ 选择助手;每条指令按 (comment_id, kind) 幂等')}">${esc(draft)}</textarea>
        ${
          state.mentionOpen === scope
            ? `<div class="mention-pop">${['需求助手', '开发助手', '评审助手', '运维助手']
                .map(
                  (n) =>
                    `<button type="button" class="mention-item" data-action="insert-mention" data-name="@${n} " data-scope="${esc(scope)}">@${n}</button>`
                )
                .join('')}</div>`
            : ''
        }
        <div class="composer-bar">
          <button type="button" class="btn small" data-action="toggle-mention" data-scope="${esc(scope)}">@ 提及助手</button>
          <span class="composer-hint">${esc(opts.hint || 'AI 输出为结构化评论,不直接改代码 / 不合并')}</span>
          <button type="submit" class="btn primary">发送</button>
        </div>
      </div>
    </form>
  </section>`;
}

function commentSnippet(c) {
  if (!c) return '';
  const raw = c.payload && typeof c.payload.body === 'string' ? c.payload.body : '';
  const clean = raw.replace(/\s+/g, ' ').trim();
  if (!clean) return '(结构化内容)';
  return clean.length > 54 ? clean.slice(0, 54) + '…' : clean;
}

function renderReplyRef(c) {
  if (!c.replyTo) return '';
  const target = state.comments.find((x) => x.id === c.replyTo);
  if (!target) return '';
  const who = target.authorType === 'assistant' ? target.authorName || 'AI 助手' : target.authorName || 'kexer';
  return `<div class="reply-ref">
    <span class="reply-icon">↳</span>
    <span>回复 <b>@${esc(who)}</b> 的评论</span>
    <button type="button" class="reply-quote" data-action="scroll-to" data-target="#comment-${esc(target.id)}" title="点击定位到原评论">${esc(commentSnippet(target))}</button>
    <span class="reply-time">${esc(target.time || '')}</span>
  </div>`;
}

function renderComment(c) {
  if (c.authorType === 'system') {
    return `<div class="sys-line" id="comment-${esc(c.id)}"><span class="sys-dot"></span><span class="sys-text">${fmt(c.payload && c.payload.body)}</span><span class="sys-time">${esc(c.time || '')}</span></div>`;
  }
  const isHuman = c.authorType === 'human';
  const avClass = isHuman ? 'av-human' : ASSISTANT_AVATAR[c.assistantKey] || 'av-req';
  const initial = (c.authorName || (isHuman ? 'U' : 'A')).slice(0, 1).toUpperCase();
  const head = `<div class="comment-head">
    <span class="avatar ${avClass}">${esc(initial)}</span>
    <div class="comment-who">
      <span class="who-name">${esc(c.authorName || 'kexer')}</span>
      ${!isHuman && c.authorBot ? `<span class="who-bot mono">@${esc(c.authorBot)}</span>` : ''}
      ${!isHuman ? badge(c.state === 'running' ? '运行中' : c.state === 'queued' ? '排队中' : 'AI 助手', c.state === 'running' ? 'amber' : c.state === 'queued' ? 'blue' : 'violet') : ''}
      ${c.state === 'running' ? '<span class="spinner"></span>' : ''}
    </div>
    <span class="comment-time">${esc(c.time || '')}</span>
  </div>`;
  const replyRef = renderReplyRef(c);
  const replies = isHuman ? state.comments.filter((x) => x.replyTo === c.id && x.authorType === 'assistant') : [];
  const repliesHtml = replies.length
    ? `<div class="reply-links"><span class="reply-icon">↳</span><span>已由 ${replies.map((r) => esc(r.authorName)).join('、')} 回复</span><button type="button" class="reply-jump" data-action="scroll-to" data-target="#comment-${esc(replies[replies.length - 1].id)}">查看回复</button></div>`
    : '';
  const body =
    c.state === 'running' ? renderRunning(c) : c.state === 'queued' ? renderQueued(c) : renderPayload(c.payload || {});
  return `<div class="comment ${isHuman ? 'human' : 'assistant'}" id="comment-${esc(c.id)}">${head}<div class="comment-body">${replyRef}${body}${repliesHtml}</div></div>`;
}

function renderQueued(c) {
  const asst = assistantOf(c.assistantKey) || {};
  const run = runByComment(c);
  const pos = run ? queuePosition(run) : 1;
  const label = RUN_KIND_LABEL[c.runKind] || c.runKind;
  const reason = run ? queueWaitReason(run) : 'sandbox_slot';
  const reasonLabel = WAIT_REASON_LABEL[reason] || '等待资源';
  let detail;
  if (reason === 'sandbox_slot') {
    detail = `当前沙箱槽位已满(${sandboxRunList().length}/${maxConcurrentSandbox()}),拿到槽位后自动开始,等待期间不消耗模型调用。`;
  } else if (reason === 'user_quota') {
    detail = `当前请求人同时 running 的 run 已达上限(${requesterRunningCount(run ? run.requester : 'kexer')}/${state.host.perUserLimit}),有 run 终态后自动开始,等待期间不消耗模型调用。`;
  } else if (reason === 'provider_semaphore') {
    detail = `模型并发 permit 已满(${providerRunningCount()}/${state.host.providerMaxConcurrency}),拿到 permit 后自动开始,等待期间不消耗模型调用。`;
  } else {
    detail = 'Worker 本地执行容量已满,有 run 结束后自动开始,等待期间不消耗模型调用。';
  }
  return `<div class="run-box queued">
    <div class="run-title"><span class="queue-dot"></span>排队中 · ${esc(reasonLabel)}(位置 #${pos})</div>
    <div class="run-queue-note">${esc(asst.name || '助手')}的${esc(label)} run 已入队:${esc(detail)}<a class="link-btn" href="#/runs">查看运行队列</a></div>
  </div>`;
}

function renderRunning(c) {
  const asst = assistantOf(c.assistantKey) || {};
  const run = runByComment(c);
  const runLabel = RUN_KIND_LABEL[c.runKind] || c.runKind;
  const phase = run ? run.phase : 'execute';
  const stepsList = c.steps || [];
  const total = stepsList.length;
  const doneCount = Math.min(c.stepsDone || 0, total);
  const latestStep = total ? stepsList[Math.min(doneCount, total - 1)] : '执行中';
  const phaseSteps = WB.phaseStepper(PHASE_ORDER, phase, PHASE_STEP_LABEL);
  const pct = total ? Math.min(100, Math.round((doneCount / total) * 100)) : 0;
  const steps = stepsList
    .map((s, idx) => {
      const done = idx < doneCount;
      const active = idx === doneCount;
      return `<li class="run-step ${done ? 'done' : active ? 'active' : ''}"><span class="step-bullet">${
        done ? '✓' : active ? '<span class="spinner small"></span>' : '○'
      }</span><span>${esc(s)}</span></li>`;
    })
    .join('');
  return `<div class="run-box">
    <div class="run-title"><span class="spinner"></span>${esc(asst.name || '助手')} 正在执行 ${esc(runLabel)}(${esc(c.runKind)})</div>
    ${phaseSteps}
    <div class="run-live-meta">
      ${badge(RUN_PHASE_LABEL[phase] || phase, phase === 'publish' ? 'amber' : 'blue')}
      <span class="mono">步 ${doneCount}/${total}</span>
      <span class="muted run-latest-step">最新步骤:${esc(latestStep || '—')}</span>
    </div>
    <div class="run-progress-bar"><span style="transform:scaleX(${(pct / 100).toFixed(3)})"></span></div>
    <ol class="run-steps run-steps-detail">${steps}</ol>
    <div class="run-foot">Host Agent Runtime 执行 · 占位评论只更新 phase/step_index/step_total/latest_step(不每 token 写);完整 run_step 轨迹在 RunDetail 回放</div>
  </div>`;
}

function renderPayload(p) {
  switch (p.type) {
    case 'decomposition': {
      const tasks = p.tasks || [];
      return `<div class="payload-card decomposition">
        <div class="payload-head"><span class="badge violet">拆解结果 · ${tasks.length} 个草稿任务</span><span class="payload-sub">AI 仅建议,人类可编辑 / 新增 / 删除草稿任务,确认绑定后才创建 Issue</span></div>
        <div class="payload-summary">${fmt(p.summary || '')}</div>
        ${
          tasks.length
            ? `<div class="draft-list">${tasks
                .map(
                  (t, i) => `<div class="draft-task">
                    <div class="draft-main"><span class="draft-index">${i + 1}</span><div><div class="draft-title">${esc(t.title)}${t.humanEdited ? ` ${badge('人工已修改', 'slate')}` : ''}</div><div class="draft-sub">${esc(t.summary || '')}</div></div></div>
                    <div class="draft-side"><span class="badge blue">${esc(repoById(t.suggestedRepoId)?.name || t.suggestedRepoId)}</span><span class="score">置信度 ${esc(t.score)}</span><div class="draft-reason">${esc(t.reason)}</div></div>
                  </div>`
                )
                .join('')}</div>`
            : '<div class="empty small">AI 草稿任务已全部被人工删除;可在任务卡片中点击「+ 新增任务」手动创建。</div>'
        }
        <div class="payload-foot"><span class="muted">任务草稿可人工编辑;确认仓库绑定后才创建 Issue。</span><button type="button" class="btn small" data-action="scroll-to" data-target="#tasks-section">去任务卡片</button></div>
      </div>`;
    }
    case 'dev_result': {
      const hits = p.protectedHits || [];
      const badgeTxt = p.isFix ? '修复提交已推送' : `PR #${p.prNumber} 已创建`;
      return `<div class="payload-card dev">
        <div class="payload-head"><span class="badge ${p.isFix ? 'blue' : 'green'}">${badgeTxt}</span><span class="payload-sub">${esc(p.repoName)} · ${esc(p.branch)}</span></div>
        <div class="payload-summary">${esc(p.summary)}</div>
        <div class="chips">${badge(`${p.filesCount} 个文件`, 'slate')}${badge(`测试 ${p.tests}`, 'green')}${p.isFix ? badge('追加到当前 PR 分支 · 未新建 PR', 'blue') : badge(`Issue #${p.issueNumber}`, 'blue')}</div>
        ${hits.length ? `<div class="warn-line">命中受保护路径:${hits.map((h) => `<code>${esc(h)}</code>`).join(' ')} → 合并前需人类确认</div>` : ''}
        <div class="payload-foot"><span class="muted">${p.isFix ? '旧评审已过期(stale),需人类手动重新评审;不会自动跑评审' : '宿主 CollectPatch 回收 patch 并 push;容器内无凭证'}</span><a class="btn primary small" href="#/pulls/${p.prId}">查看 Diff 与 PR</a></div>
      </div>`;
    }
    case 'review': {
      const livePr = findPrByReviewId(p.reviewId);
      const isCurrent = !!(livePr && livePr.review && livePr.review.id === p.reviewId);
      const stale = isCurrent && livePr.review.headSha !== livePr.headSha;
      let openBlockers = null;
      let firstOpen = null;
      if (isCurrent && !stale) {
        const open = livePr.findings.filter((f) => f.reviewId === p.reviewId && f.severity === 'blocker' && f.status === 'open');
        openBlockers = open.length;
        firstOpen = open[0] || null;
      }
      const v = p.verdict === 'approved' ? ['approved', 'green'] : p.verdict === 'changes_requested' ? ['changes_requested', 'amber'] : [p.verdict, 'slate'];
      return `<div class="payload-card review">
        <div class="payload-head"><span class="badge ${v[1]}">评审 ${esc(v[0])}</span>${stale ? badge('已过期(stale)', 'amber') : ''}<span class="payload-sub mono">head ${esc(p.headSha)} · ${esc(p.filesCount)} 个文件 · ${p.chunked ? '分块评审' : '未分块'}</span></div>
        <div class="payload-summary">${esc(p.summary)}</div>
        <div class="chips">${badge(`blocker ${p.counts.blocker}`, 'red')}${badge(`major ${p.counts.major}`, 'amber')}${badge(`minor ${p.counts.minor}`, 'blue')}${badge(`nit ${p.counts.nit}`, 'slate')}</div>
        ${stale ? `<div class="warn-line">PR head 已更新(${esc(p.headSha)} → ${esc(livePr.headSha)}),本次评审已过期;请手动唤起评审助手重新评审</div>` : ''}
        ${!stale && openBlockers === 0 && p.counts.blocker > 0 ? '<div class="ok-line">✓ 所有 blocker 已由人类标记解决(仅人类可 resolve)</div>' : ''}
        ${firstOpen ? `<div class="warn-line">还有 ${openBlockers} 个未解决 blocker · 仅人类可标记解决</div>` : ''}
        <div class="payload-foot">${
          firstOpen
            ? `<button type="button" class="btn small" data-action="scroll-to" data-target="#finding-${esc(firstOpen.id)}">定位 blocker</button>`
            : stale
              ? '<span class="muted">旧评审不再计入门禁;重新评审会覆盖当前评审结果</span>'
              : '<span class="muted">结构化意见已写入 review_result,并映射为 Diff 内行内意见</span>'
        }</div>
      </div>`;
    }
    case 'diagnose': {
      const ev = (p.evidence || []).map(esc).join('\n');
      return `<div class="payload-card diagnose">
        <div class="payload-head"><span class="badge amber">CI 失败诊断</span><span class="payload-sub mono">${esc(p.runId || '')} · ${esc(p.check || '')}</span></div>
        <div class="payload-summary">${fmt(p.summary || '')}</div>
        <div class="diag-block"><div class="diag-label">根因</div><div>${fmt(p.rootCause || '')}</div></div>
        <div class="diag-block"><div class="diag-label">证据</div><pre class="evidence">${ev}</pre></div>
        <div class="diag-block"><div class="diag-label">建议</div><ul class="diag-list">${(p.suggestions || []).map((s) => `<li>${fmt(s)}</li>`).join('')}</ul></div>
        <div class="payload-foot"><span class="badge slate">运维助手无 rerun 工具</span><button type="button" class="btn small" data-action="scroll-to" data-target="#checks-card">前往人工重跑</button></div>
      </div>`;
    }
    default:
      return `<div class="msg-text">${fmt((p && p.body) || '')}</div>`;
  }
}

// ---------------- 视图:Pull Requests ----------------
function prStateInfo(pr) {
  if (pr.state === 'merged') return ['merged', 'green'];
  if (pr.state === 'closed') return ['closed', 'slate'];
  return ['open', 'blue'];
}

function checksMini(pr) {
  const repo = repoById(pr.repoId);
  const required = (repo && repo.requiredChecks) || [];
  if (!required.length) return badge('未配置 required checks', 'slate');
  if (!pr.checks.length) return badge('等待 CI 运行', 'amber');
  const out = pr.checks.map((c) => {
    const col = c.status !== 'completed' ? 'amber' : c.conclusion === 'success' ? 'green' : 'red';
    const txt = c.status !== 'completed' ? `${c.name} 运行中` : `${c.name} ${c.conclusion === 'success' ? '通过' : '失败'}`;
    return badge(txt, col);
  });
  required
    .filter((n) => !pr.checks.some((c) => c.name === n))
    .forEach((n) => out.push(badge(`${n} 等待触发`, 'amber')));
  return out.join(' ');
}

function renderPullsPage() {
  const prs = state.prOrder.map((id) => state.prs[id]).filter(Boolean);
  const rows = prs.length
    ? prs
        .map((pr) => {
          const repo = repoById(pr.repoId);
          const si = prStateInfo(pr);
          return `<a class="pr-list-row" href="#/pulls/${pr.id}">
            <div class="pr-list-main">
              <div class="pr-list-title">${esc(pr.title)} <span class="mono muted">#${pr.number}</span></div>
              <div class="pr-list-meta"><span>${esc(repo.name)}</span> · <span class="mono">${esc(pr.headBranch)}</span> → <span class="mono">${esc(pr.baseBranch)}</span> · 作者 ${esc(pr.authorName || 'kexer')}${pr.review ? ` · 评审 ${esc(pr.review.verdict)}` : ' · 未评审'}</div>
            </div>
            <div class="pr-list-side">${checksMini(pr)} ${badge(si[0], si[1])}</div>
          </a>`;
        })
        .join('')
    : WB.empty('还没有 PR。到需求页派发 @开发助手,或在仓库页从分支创建 PR。');
  return `${WB.pageHead({ title: 'Pull Requests', sub: 'PR / review / check 来自本地投影表,合并门禁在服务端实时校验' })}
    <div class="card pr-list">${rows}</div>`;
}

function renderPullDetail(prId) {
  const pr = state.prs[prId];
  if (!pr) return `<div class="card empty">未找到 PR。<a href="#/pulls">返回 Pull Requests</a></div>`;
  const repo = repoById(pr.repoId);
  const task = pr.taskId ? state.tasks[pr.taskId] : null;
  const req = task ? state.requirements[task.reqId] : null;
  const gate = computeGate(pr);
  const si = prStateInfo(pr);
  const reviewStale = !!(pr.review && pr.review.headSha !== pr.headSha);
  const quick =
    pr.state === 'open'
      ? `<button type="button" class="btn ai small" data-action="quick-review" data-pr="${esc(pr.id)}">${
          pr.review
            ? reviewStale
              ? '手动重新评审 @评审助手 评审 PR'
              : '手动唤起 @评审助手 重新评审 PR'
            : '手动唤起 @评审助手 评审 PR'
        }</button>
         <button type="button" class="btn ai small" data-action="quick-ops" data-pr="${esc(pr.id)}">@运维助手 诊断 CI 失败</button>`
      : '';
  return `<div class="back-row"><a class="back-link" href="#/pulls">← Pull Requests</a></div>
    <div class="card pr-head">
      <div class="pr-crumbs"><a href="#/repos">${esc(repo.fullName)}</a><span>/</span><span class="mono">PR #${pr.number}</span></div>
      <h1>${esc(pr.title)}</h1>
      <div class="pr-meta-row">
        ${badge(si[0], si[1])}
        <span class="kv-inline">分支 <code class="mono">${esc(pr.headBranch)}</code> → <code class="mono">${esc(pr.baseBranch)}</code></span>
        <span class="kv-inline">head <code class="mono">${esc(pr.headSha)}</code></span>
        <span class="kv-inline">作者 ${esc(pr.authorName || 'kexer')}</span>
        ${task && req ? `<span class="kv-inline">关联任务 <a href="#/requirements/${req.id}">${esc(task.title)}</a></span>` : '<span class="kv-inline muted">未关联任务</span>'}
      </div>
      ${pr.state === 'merged' ? `<div class="banner green">已由 ${esc(pr.mergedBy || 'kexer')} 合并到 <code>${esc(pr.baseBranch)}</code> · merge commit <code>${esc(pr.mergeCommit || '—')}</code> · 关联 Issue 已关闭(CloseIssue)</div>` : ''}
      ${pr.protectedHits.length && pr.state === 'open' ? `<div class="banner amber">命中受保护路径:${pr.protectedHits.map((p) => `<code>${esc(p)}</code>`).join(' ')} · 需在合并门禁中由人类确认</div>` : ''}
      ${pr.manual ? '<div class="banner slate">本 PR 由人类从分支创建(不经过 agent run),仍走同一条评审 / 门禁 / CI 流程</div>' : ''}
    </div>
    <div class="pr-layout">
      <div class="pr-main">
        ${renderDiffCard(pr, repo)}
        ${pr.state === 'open' && reviewStale ? `<div class="banner amber">PR head 已更新(<code>${esc(pr.review.headSha)}</code> → <code>${esc(pr.headSha)}</code>):旧评审已过期,不再计入门禁;请手动唤起评审助手重新评审。</div>` : ''}
        ${pr.state === 'open' && !pr.review ? `<div class="banner slate">PR 已提交,等待人工唤起评审助手 —— 评审不会自动执行,请点击下方「手动唤起 @评审助手 评审 PR」或手动 @评审助手。</div>` : ''}
        ${renderCommentsPanel(prScope(pr), {
          title: '评审与讨论',
          sub: '结构化意见在 Diff 内行内展示;评审摘要与诊断记录在本时间线(评审助手需手动唤起)',
          quick,
          placeholder: '评论 PR… 例如手动 @评审助手 评审 PR / @运维助手 诊断 CI 失败',
          hint: '评审助手仅在手动 @ 后执行(不自动评审);评审需覆盖当前 head_sha;blocker 仅人类可标记解决;合并仅人类触发',
        })}
      </div>
      <aside class="pr-aside">
        ${renderGateCard(pr, gate)}
        ${renderChecksCard(pr)}
      </aside>
    </div>`;
}

function isFileCollapsed(prId, path) {
  return !!(state.collapsedFiles && state.collapsedFiles[`${prId}:${path}`]);
}

function buildSideBySideRows(lines) {
  const rows = [];
  let i = 0;
  while (i < lines.length) {
    const l = lines[i];
    if (l.t === 'ctx') {
      rows.push({ left: l, right: l });
      i += 1;
      continue;
    }
    if (l.t === 'del' || l.t === 'add') {
      const dels = [];
      const adds = [];
      while (i < lines.length && lines[i].t !== 'ctx') {
        if (lines[i].t === 'del') dels.push(lines[i]);
        else adds.push(lines[i]);
        i += 1;
      }
      const n = Math.max(dels.length, adds.length);
      for (let k = 0; k < n; k += 1) {
        rows.push({ left: dels[k] || null, right: adds[k] || null });
      }
      continue;
    }
    i += 1;
  }
  return rows;
}

function renderSbsCell(l) {
  if (!l) return `<div class="sbs-cell empty"><span class="sbs-no"></span><span class="sbs-sign"></span><span class="sbs-text"></span></div>`;
  const cls = l.t === 'add' ? 'add' : l.t === 'del' ? 'del' : 'ctx';
  const sign = l.t === 'add' ? '+' : l.t === 'del' ? '-' : ' ';
  return `<div class="sbs-cell ${cls}"><span class="sbs-no">${l.o == null ? '' : l.o}</span><span class="sbs-sign">${sign}</span><span class="sbs-text">${esc(l.x || ' ')}</span></div>`;
}

function renderSbsDiff(file) {
  const rows = buildSideBySideRows(file.lines);
  const empty = rows.length === 0;
  const head = `<div class="sbs-head"><div>变更前(base)</div><div class="sbs-divider"></div><div>变更后(head)</div></div>`;
  const body = empty
    ? '<div class="diff-empty">无变更行</div>'
    : rows
        .map((r) => {
          const left = r.left ? renderSbsCell(r.left) : renderSbsCell(null);
          const right = r.right ? renderSbsCell(r.right) : renderSbsCell(null);
          return `<div class="sbs-row">${left}<div class="sbs-divider"></div>${right}</div>`;
        })
        .join('');
  return `${head}<div class="sbs-body">${body}</div>`;
}

function renderDiffCard(pr, repo) {
  const add = pr.files.reduce((a, f) => a + f.lines.filter((l) => l.t === 'add').length, 0);
  const del = pr.files.reduce((a, f) => a + f.lines.filter((l) => l.t === 'del').length, 0);
  const renderedFiles = pr.files.map((f) => renderDiffFile(f, pr, repo)).join('');
  const known = new Set(pr.files.map((f) => f.path));
  const orphans = pr.findings.filter((f) => !known.has(f.file));
  const allCollapsed = pr.files.length > 0 && pr.files.every((f) => isFileCollapsed(pr.id, f.path));
  const acceptable = isReviewFresh(pr)
    ? pr.findings.filter((f) => f.reviewId === pr.review.id && f.status === 'open' && f.suggestion)
    : [];
  const selectedAcceptable = acceptable.filter((f) => state.selectedFindings && state.selectedFindings[f.id]);
  const acceptBar = acceptable.length
    ? `<div class="accept-bar">
        <div class="accept-bar-info">
          <b>审查建议可交由开发助手修复</b>
          <span>已选 ${selectedAcceptable.length}/${acceptable.length} 项 · 确认后由开发助手在当前 PR 分支追加 1 个提交(不新建 PR);未选中意见保持「待处理」,旧评审将变 stale,复审需手动唤起。</span>
        </div>
        <div class="accept-bar-actions">
          <button type="button" class="btn small ghost" data-action="select-all-acceptable" data-pr="${esc(pr.id)}">${
            selectedAcceptable.length === acceptable.length ? '取消全选' : `全选可修复建议(${acceptable.length})`
          }</button>
          <button type="button" class="btn small${selectedAcceptable.length ? ' primary' : ''}" data-action="open-accept-confirm" data-pr="${esc(pr.id)}" ${selectedAcceptable.length ? '' : 'disabled'}>应用选中修改(${selectedAcceptable.length})</button>
        </div>
      </div>`
    : '';
  return `<section class="card diff-card">
    <div class="card-head">
      <div><h2>变更文件(${pr.files.length})</h2><p class="sub">PR 投影 head <code class="mono">${esc(pr.headSha)}</code> · 双栏对比(按文件可折叠) · 行内意见锚定到 commit + 行号</p></div>
      <div class="diff-head-actions">
        <button type="button" class="btn small ghost" data-action="toggle-all-files" data-pr="${esc(pr.id)}">${allCollapsed ? '全部展开' : '全部折叠'}</button>
        <div class="diff-total"><span class="plus">+${add}</span><span class="minus">-${del}</span></div>
      </div>
    </div>
    ${acceptBar}
    ${renderedFiles}
    ${
      orphans.length
        ? `<div class="file-findings">${orphans.map((f) => renderFinding(f, pr)).join('')}</div>`
        : ''
    }
  </section>`;
}

function renderDiffFile(file, pr, repo) {
  const add = file.lines.filter((l) => l.t === 'add').length;
  const del = file.lines.filter((l) => l.t === 'del').length;
  const isProt = matchProtected(repo, file.path);
  const findings = pr.findings.filter((f) => f.file === file.path);
  const collapsed = isFileCollapsed(pr.id, file.path);
  return `<div class="diff-file ${collapsed ? 'collapsed' : ''}">
    <div class="diff-file-head" data-action="toggle-file" data-pr="${esc(pr.id)}" data-path="${esc(file.path)}" title="${collapsed ? '展开文件对比' : '折叠文件对比'}">
      <div class="diff-file-name">
        <span class="file-caret ${collapsed ? 'collapsed' : ''}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9l6 6 6-6"/></svg></span>
        <span class="file-status">M</span>
        <span class="mono">${esc(file.path)}</span>
        ${isProt ? badge('受保护路径', 'red') : ''}
        ${findings.length ? badge(`${findings.length} 条意见`, 'violet') : ''}
      </div>
      <div class="diff-stats"><span class="plus">+${add}</span><span class="minus">-${del}</span></div>
    </div>
    ${collapsed ? '' : renderSbsDiff(file)}
    ${findings.length ? `<div class="file-findings">${findings.map((f) => renderFinding(f, pr)).join('')}</div>` : ''}
  </div>`;
}

function renderFinding(f, pr) {
  const sev = { blocker: ['Blocker', 'red'], major: ['Major', 'amber'], minor: ['Minor', 'blue'], nit: ['Nit', 'slate'] }[f.severity] || [f.severity, 'slate'];
  const resolved = f.status === 'resolved';
  const dismissed = f.status === 'dismissed';
  const accepted = f.status === 'accepted';
  const fixing = f.status === 'fixing';
  const loc = `${f.file}:${f.lineStart}${f.lineEnd && f.lineEnd !== f.lineStart ? '-' + f.lineEnd : ''}`;
  const fresh = isReviewFresh(pr) && f.reviewId === pr.review.id;
  const stale = !!(pr && pr.review && pr.review.headSha !== pr.headSha);
  let statusBadge;
  if (fixing) statusBadge = badge('修复中', 'amber');
  else if (accepted) statusBadge = badge(`已接受修改${f.resolvedBy ? ' · ' + f.resolvedBy : ''}`, 'green');
  else if (resolved) statusBadge = badge(`已解决${f.resolvedBy ? ' · ' + f.resolvedBy : ''}`, 'green');
  else if (dismissed) statusBadge = badge(`已忽略${f.resolvedBy ? ' · ' + f.resolvedBy : ''}`, 'slate');
  else statusBadge = badge('待处理', 'slate');
  let actions = '';
  if (fixing) {
    actions = '<span class="spinner small"></span><span class="muted small">开发助手正在修复…</span>';
  } else if (accepted) {
    actions = '';
  } else if (!fresh) {
    actions = '<span class="muted small">旧评审已过期,请重新评审后处理</span>';
  } else if (resolved || dismissed) {
    actions = `<button type="button" class="btn small ghost" data-action="reopen-finding" data-id="${esc(f.id)}">重新打开</button>`;
  } else if (f.suggestion) {
    const picked = !!(state.selectedFindings && state.selectedFindings[f.id]);
    actions = `<button type="button" class="btn small ${picked ? 'primary' : ''}" data-action="toggle-accept-finding" data-id="${esc(f.id)}">${
      picked ? '✓ 已选中(待应用)' : '接受修改'
    }</button><button type="button" class="btn small ghost" data-action="resolve-finding" data-id="${esc(f.id)}">标记已解决(仅人类)</button><button type="button" class="btn small ghost" data-action="dismiss-finding" data-id="${esc(f.id)}">忽略</button>`;
  } else {
    actions = `<button type="button" class="btn small" data-action="resolve-finding" data-id="${esc(f.id)}">标记已解决(仅人类)</button><button type="button" class="btn small ghost" data-action="dismiss-finding" data-id="${esc(f.id)}">忽略</button>`;
  }
  const note = accepted
    ? `<div class="finding-note">已接受建议并由开发助手推送修复提交${f.fixedByCommit ? ` <code>${esc(f.fixedByCommit)}</code>` : ''};等待重新评审确认。</div>`
    : fixing
      ? '<div class="finding-note">开发助手正在当前 PR 分支应用修改,不会新建 PR。</div>'
      : dismissed
        ? '<div class="finding-note">已由人类忽略;不计入当前 open blocker(仅 fresh review 可 reopen)。</div>'
        : f.severity === 'blocker' && fresh && f.status === 'open'
          ? '<div class="finding-note">blocker 未解决前合并门禁保持关闭;AI 不能 resolve blocker</div>'
          : '';
  return `<div class="finding ${esc(f.severity)} ${resolved || accepted ? 'resolved' : ''} ${accepted ? 'accepted' : ''} ${dismissed ? 'dismissed' : ''}" id="finding-${esc(f.id)}">
    <div class="finding-head">
      ${badge(sev[0], sev[1])}
      <span class="finding-loc mono">${esc(loc)}</span>
      ${statusBadge}
      <span class="finding-actions">${actions}</span>
    </div>
    <div class="finding-body">${fmt(f.body)}</div>
    ${f.suggestion ? `<div class="suggestion"><b>建议</b> ${fmt(f.suggestion)}</div>` : ''}
    ${note}
  </div>`;
}

function renderGateCard(pr, gate) {
  const rows = gate.rows
    .map(
      (r) => `<div class="gate-row">
        <span class="gate-ico ${r.state}">${r.state === 'ok' ? '✓' : r.state === 'bad' ? '✕' : '○'}</span>
        <div class="gate-row-main">
          <div class="gate-label">${esc(r.label)}</div>
          <div class="gate-detail">${esc(r.detail)}${r.findingId ? ` <button type="button" class="link-btn" data-action="scroll-to" data-target="#finding-${esc(r.findingId)}">定位</button>` : ''}</div>
        </div>
      </div>`
    )
    .join('');
  const ack =
    pr.protectedHits.length && pr.state === 'open'
      ? `<label class="ack-row"><input type="checkbox" data-ack-pr="${esc(pr.id)}" ${pr.protectedAck ? 'checked' : ''}> 我已审阅受保护路径变更并确认(${esc(pr.protectedHits.join(', '))})</label>`
      : '';
  const action =
    pr.state === 'open'
      ? `<button type="button" class="btn primary wide" data-action="open-merge" data-pr="${esc(pr.id)}" ${gate.allowed ? '' : 'disabled'}>合并 PR(仅人类操作)</button>
         ${gate.allowed ? '' : `<ul class="gate-reasons">${gate.reasons.map((x) => `<li>${esc(x)}</li>`).join('')}</ul>`}
         <div class="gate-note">AI 永不合并:门禁在服务端校验,分支保护排除全部 bot 账号。</div>`
      : `<div class="gate-note">PR 状态:${pr.state === 'merged' ? '已合并(记录保留)' : '已关闭'}。合并动作不可撤销。</div>`;
  return `<section class="card gate-card" id="gate-card">
    <div class="card-head">
      <div><h2>合并门禁</h2><p class="sub">服务端 gate 预览(投影 + 缓存 diff);合并时以 live head 重算(原型以本地适配层模拟)</p></div>
      ${badge(pr.state === 'merged' ? '已合并' : gate.allowed ? '已满足' : '未满足', pr.state === 'merged' ? 'green' : gate.allowed ? 'green' : 'slate')}
    </div>
    <div class="gate-rows">${rows}</div>
    ${ack}
    ${action}
  </section>`;
}

function renderChecksCard(pr) {
  const repo = repoById(pr.repoId);
  const required = (repo && repo.requiredChecks) || [];
  const failed = pr.checks.filter((c) => c.status === 'completed' && c.conclusion !== 'success');
  const inProgress = pr.checks.some((c) => c.status !== 'completed');
  const missingRequired = required.filter((n) => !pr.checks.some((c) => c.name === n));
  const allOk =
    required.length > 0 &&
    required.every((n) =>
      pr.checks.some((c) => c.name === n && c.status === 'completed' && c.conclusion === 'success')
    );
  const headBadge = !required.length
    ? badge('未配置 required checks', 'slate')
    : !pr.checks.length
      ? badge('等待 CI 运行', 'amber')
      : inProgress
        ? badge('运行中', 'amber')
        : allOk
          ? badge('全部通过', 'green')
          : badge('有失败', 'red');
  let rows = pr.checks
    .map(
      (c) => `<div class="check-row">
        <div><span class="check-name">${esc(c.name)}</span><span class="check-ver muted">run_version ${c.runVersion || 1}</span></div>
        <div class="check-right">${checkChip(c)}</div>
      </div>`
    )
    .join('');
  if (missingRequired.length) {
    rows += missingRequired
      .map(
        (n) => `<div class="check-row check-row-pending">
          <div><span class="check-name">${esc(n)}</span><span class="check-ver muted">等待触发(无 check_run 行)</span></div>
          <div class="check-right">${badge('等待运行', 'amber')}</div>
        </div>`
      )
      .join('');
  }
  if (!required.length) rows = '<div class="empty small">该仓库未配置 required checks(不强制 CI)</div>';
  const rerun =
    failed.length && pr.state === 'open'
      ? `<button type="button" class="btn wide" data-action="rerun-checks" data-pr="${esc(pr.id)}" ${inProgress ? 'disabled' : ''}>人工重跑失败检查(${failed.map((c) => esc(c.name)).join(', ')})</button>
         <div class="gate-note">批量端点 POST /api/pulls/{id}/checks/rerun:逐项返回结果,部分失败不回滚已完成项;重跑仅人类可触发(写审计);运维助手没有 rerun 工具。</div>`
      : inProgress && pr.state === 'open'
      ? '<div class="gate-note">CI 运行中,完成后自动刷新 check_run 投影…(SSE check.updated + 60s 轮询兜底)</div>'
      : '';
  return `<section class="card checks-card" id="checks-card">
    <div class="card-head"><div><h2>CI 检查</h2><p class="sub">Gitea Actions → check_run 投影;required_checks 为空才是未配置</p></div>${headBadge}</div>
    <div class="checks-list">${rows}</div>
    ${rerun}
  </section>`;
}

function checkChip(c) {
  if (c.status !== 'completed') return badge('运行中', 'amber');
  if (c.conclusion === 'success') return badge('通过', 'green');
  if (c.conclusion === 'cancelled') return badge('已取消', 'slate');
  if (c.conclusion === 'skipped') return badge('跳过', 'slate');
  if (c.conclusion === 'neutral') return badge('中性', 'slate');
  return badge('失败', 'red');
}

// ---------------- 视图:运行队列 ----------------
function renderRunsPage() {
  const h = state.host;
  const cap = maxConcurrentSandbox();
  const physical = hostPhysicalSlots();
  const slotsUsed = sandboxRunList().length;
  const running = activeRuns();
  const providerUsed = running.length;
  const queued = queuedRuns();
  const terminal = terminalRuns().slice(0, 8);
  const pct = (used, max) => Math.min(100, Math.round((used / Math.max(1, max)) * 100));
  const cpuMax = cap * h.cpuQuota;
  const memMax = cap * h.memPerSandboxGb;
  const cpuUsed = slotsUsed * h.cpuQuota;
  const memUsed = slotsUsed * h.memPerSandboxGb;
  const diskUsed = 12.6 + slotsUsed * 1.8;

  const hostCard = `<div class="card host-card">
    <div class="card-head">
      <div>
        <h2>目标服务器 · ${esc(h.name)}</h2>
        <p class="sub">单机 Docker 部署(host_id=${esc(h.id)});worker 独占 docker.sock,沙箱并发由槽位上限约束</p>
      </div>
      <div class="head-actions">${badge('单机部署', 'slate')}${badge(`${h.workerId} 在线 · 心跳 4s 前`, 'green')}</div>
    </div>
    <div class="host-grid">
      ${WB.metric({ label: '沙箱槽位', value: `${slotsUsed} / ${cap}`, sub: `物理槽 ${physical} × overcommit ${h.overcommit};needsSandbox(kind) 才占槽位`, used: slotsUsed, max: cap, tone: slotsUsed >= cap ? 'red' : 'green' })}
      ${WB.metric({ label: 'CPU(含超卖)', value: `${cpuUsed.toFixed(1)} / ${cpuMax} 核`, sub: `宿主 ${h.cpuCores} 核,预留 ${h.cpuReserve} 核;每容器 cpu_quota ${h.cpuQuota}`, used: cpuUsed, max: cpuMax })}
      ${WB.metric({ label: '内存(含超卖)', value: `${memUsed.toFixed(1)} / ${memMax} GiB`, sub: `宿主 ${h.memGb} GiB,预留 ${h.memReserveGb} GiB;每容器 ${h.memPerSandboxGb} GiB`, used: memUsed, max: memMax })}
      ${WB.metric({ label: '模型并发', value: `${providerUsed} / ${h.providerMaxConcurrency}`, sub: 'provider permit 在 claim 前获取、run 终态释放;覆盖全部 run', used: providerUsed, max: h.providerMaxConcurrency })}
    </div>
    <div class="host-facts">
      <span>并发上限公式 <code class="mono">floor(min((CPU-${h.cpuReserve})/${h.cpuQuota}, (Mem-${h.memReserveGb})/${h.memPerSandboxGb})) × ${h.overcommit} = ${cap}</code></span>
      <span>每用户同时 running 上限 ${h.perUserLimit}(queued 不计入;全局队列上限 200)</span>
      <span>工作区卷 ${diskUsed.toFixed(1)} / ${h.workspaceDiskGb} GiB(每 run 软上限 4 GiB)</span>
      <span>镜像 <code class="mono">${esc(h.image)}</code></span>
    </div>
  </div>`;

  const queuedRows = queued
    .map((r, i) => {
      const subj = runSubject(r);
      const asst = assistantOf(r.assistantKey);
      const subjHtml = subj.href ? `<a class="run-link" href="${esc(subj.href)}">${esc(subj.label)}</a>` : esc(subj.label);
      const reason = queueWaitReason(r);
      return `<tr>
        <td class="mono">#${i + 1}</td>
        <td class="mono">${esc(r.id)}</td>
        <td>${esc(asst ? asst.name : r.assistantKey)}<div class="muted small">${esc(RUN_KIND_LABEL[r.kind] || r.kind)}${r.mode === 'fix_findings' ? ' · fix_findings' : ''}</div></td>
        <td>${subjHtml}</td>
        <td>${esc(r.requester || '—')}</td>
        <td>${badge(WAIT_REASON_LABEL[reason] || '等待资源', 'amber')}</td>
        <td class="mono">${clockOf(r.queuedAtMs)}</td>
        <td class="mono">${fmtDuration(Date.now() - r.queuedAtMs)}</td>
        <td><button type="button" class="btn small danger-ghost" data-action="cancel-run" data-run="${esc(r.id)}">取消排队</button></td>
      </tr>`;
    })
    .join('');

  const queueCard = `<div class="card section">
    <div class="card-head">
      <div>
        <h2>排队中 <span class="count-pill">${queued.length}</span></h2>
        <p class="sub">FIFO + requester 轮转公平;位置由调度查询实时计算、不入库;排队超时 30m 自动失败并写评论</p>
      </div>
    </div>
    ${
      queued.length
        ? `<div class="table-wrap"><table class="run-table">
      <thead><tr><th>位次</th><th>Run</th><th>助手 / 类型</th><th>目标</th><th>请求人</th><th>等待原因</th><th>入队</th><th>已等待</th><th>操作</th></tr></thead>
      <tbody>${queuedRows}</tbody>
    </table></div>`
        : '<div class="empty small">当前没有排队 run。沙箱槽位占满后再派发开发任务会出现在这里。</div>'
    }
  </div>`;

  const runningRows = running
    .map((r) => {
      const subj = runSubject(r);
      const asst = assistantOf(r.assistantKey);
      const subjHtml = subj.href ? `<a class="run-link" href="${esc(subj.href)}">${esc(subj.label)}</a>` : esc(subj.label);
      const progress = r.stepTotal ? `${r.stepIndex}/${r.stepTotal}` : '—';
      const latest =
        r.steps && r.steps.length ? r.steps[Math.min(r.stepIndex, r.steps.length - 1)] : '';
      const action = subj.href
        ? `<a class="btn small" href="${esc(subj.href)}">查看</a>`
        : '<span class="muted small">—</span>';
      return `<tr>
        <td class="mono">${esc(r.id)}</td>
        <td>${esc(asst ? asst.name : r.assistantKey)}<div class="muted small">${esc(RUN_KIND_LABEL[r.kind] || r.kind)}${r.meta && r.meta.fix ? ' · fix_findings' : ''}</div></td>
        <td>${subjHtml}</td>
        <td>${badge(RUN_PHASE_LABEL[r.phase] || r.phase, r.phase === 'publish' ? 'amber' : 'blue')}<span class="mono small run-progress">步 ${esc(progress)}</span>${latest ? `<div class="muted small run-latest-step">${esc(latest)}</div>` : ''}</td>
        <td>${r.needsSandbox ? badge('占用槽位', 'violet') : '<span class="muted small">不占槽位</span>'}</td>
        <td class="mono small">${esc(r.workerId || '—')}</td>
        <td class="mono">${fmtDuration(Date.now() - r.startedAtMs)}</td>
        <td>${action}</td>
      </tr>`;
    })
    .join('');

  const runningCard = `<div class="card section">
    <div class="card-head">
      <div>
        <h2>运行中 <span class="count-pill">${running.length}</span></h2>
        <p class="sub">worker 进程 goroutine-per-run;阶段 prepare → execute → publish → finalize,独立心跳 15s / 续租 30s</p>
      </div>
    </div>
    ${
      running.length
        ? `<div class="table-wrap"><table class="run-table">
      <thead><tr><th>Run</th><th>助手 / 类型</th><th>目标</th><th>阶段 / 进度</th><th>沙箱槽位</th><th>Worker</th><th>已运行</th><th>操作</th></tr></thead>
      <tbody>${runningRows}</tbody>
    </table></div>`
        : '<div class="empty small">当前没有运行中的 run。在需求评论区触发助手后,这里会显示实时进度与资源占用。</div>'
    }
  </div>`;

  const statusInfo = { succeeded: ['成功', 'green'], failed: ['失败', 'red'], cancelled: ['已取消', 'slate'] };
  const terminalRows = terminal
    .map((r) => {
      const subj = runSubject(r);
      const asst = assistantOf(r.assistantKey);
      const si = statusInfo[r.status] || [r.status, 'slate'];
      const subjHtml = subj.href ? `<a class="run-link" href="${esc(subj.href)}">${esc(subj.label)}</a>` : esc(subj.label);
      const dur = r.startedAtMs ? fmtDuration((r.endedAtMs || Date.now()) - r.startedAtMs) : '未开始';
      return `<tr>
        <td class="mono">${esc(r.id)}</td>
        <td>${esc(asst ? asst.name : r.assistantKey)}<div class="muted small">${esc(RUN_KIND_LABEL[r.kind] || r.kind)}</div></td>
        <td>${subjHtml}</td>
        <td>${badge(si[0], si[1])}</td>
        <td class="mono">${dur}</td>
        <td class="mono">${clockOf(r.endedAtMs)}</td>
        <td>${subj.href ? `<a class="btn small" href="${esc(subj.href)}">查看</a>` : '<span class="muted small">—</span>'}</td>
      </tr>`;
    })
    .join('');

  const terminalCard = `<div class="card section">
    <div class="card-head">
      <div>
        <h2>最近结束 <span class="count-pill">${terminalRuns().length}</span></h2>
        <p class="sub">终态后释放槽位并自动 promote 下一个排队 run;仅展示最近 8 条</p>
      </div>
    </div>
    ${
      terminal.length
        ? `<div class="table-wrap"><table class="run-table">
      <thead><tr><th>Run</th><th>助手 / 类型</th><th>目标</th><th>状态</th><th>耗时</th><th>结束</th><th>操作</th></tr></thead>
      <tbody>${terminalRows}</tbody>
    </table></div>`
        : '<div class="empty small">暂无已结束的 run。</div>'
    }
  </div>`;

  return `${WB.pageHead({
    title: '运行队列',
    sub: '单机 Docker host 的排队与占用;资源感知调度(沙箱槽位 / per-user 配额 / provider permit / worker 容量),等待期间不消耗模型调用',
    actions: `${badge(`排队中 ${queued.length}`, queued.length ? 'amber' : 'slate')}${badge(`运行中 ${running.length}`, running.length ? 'blue' : 'slate')}`,
  })}
    ${hostCard}
    ${queueCard}
    ${runningCard}
    ${terminalCard}`;
}

// ---------------- 视图:仓库 / 助手 / 通知 / SSH ----------------
function renderReposPage() {
  const cards = state.repos
    .map((r) => {
      const prs = Object.values(state.prs).filter((p) => p.repoId === r.id);
      const branches = r.branches
        .map((b) => `<span class="chip mono">${esc(b)}</span>`)
        .join('');
      const prLinks = prs.length
        ? prs.map((p) => `<a class="repo-pr-link" href="#/pulls/${p.id}"><span class="mono">#${p.number}</span> ${esc(p.title)} ${badge(prStateInfo(p)[0], prStateInfo(p)[1])}</a>`).join('')
        : '<span class="muted small">暂无 PR</span>';
      return `<div class="card repo-card">
        <div class="repo-head"><div><h3>${esc(r.name)}</h3><div class="muted mono small">${esc(r.fullName)}</div></div>${badge(r.lang, 'blue')}</div>
        <p class="repo-desc">${esc(r.desc)}</p>
        <div class="clone-row"><code class="mono clone-url">${esc(cloneUrlOf(r))}</code><button type="button" class="btn small" data-action="open-clone" data-repo="${esc(r.id)}">复制 / 查看</button></div>
        <div class="repo-kv"><span class="lbl">默认分支</span><span class="mono">${esc(r.defaultBranch)}</span><span class="lbl">必过检查</span>${r.requiredChecks.length ? r.requiredChecks.map((c) => `<span class="chip mono">${esc(c)}</span>`).join('') : '<span class="muted small">未配置 required checks</span>'}</div>
        <div class="repo-kv"><span class="lbl">分支</span><div class="chips">${branches}</div></div>
        <div class="repo-kv"><span class="lbl">受保护路径</span><div class="chips">${r.protectedPaths.map((p) => `<span class="chip mono">${esc(p)}</span>`).join('')}</div></div>
        <div class="repo-kv"><span class="lbl">Pull Requests</span><div class="repo-prs">${prLinks}</div></div>
        <div class="repo-foot"><span class="muted small">Gitea Web UI 不对外暴露;git 协议经 SSH 2222</span><button type="button" class="btn small" data-action="open-create-pr" data-repo="${esc(r.id)}">从分支创建 PR</button></div>
      </div>`;
    })
    .join('');
  return `${WB.pageHead({ title: '代码仓库', sub: 'Gitea 仓库与分支镜像视图;本地 IDE 通过 SSH Key 直接 clone / push' })}
    <div class="repo-grid">${cards}</div>`;
}

function renderAssistantsPage() {
  const cards = ASSISTANT_ORDER.map((key) => {
    const a = assistantOf(key);
    const skills = a.skills
      .map(
        (s) => `<div class="skill-row">
          <div><div class="skill-name">${esc(s.name)}</div><div class="muted small mono">${esc(s.appliesTo)} · v${s.version}</div></div>
          <button type="button" class="btn small" data-action="open-skill" data-assistant="${esc(key)}" data-skill="${esc(s.id)}">编辑</button>
        </div>`
      )
      .join('');
    return `<div class="card asst-card">
      <div class="asst-head">
        <span class="avatar lg ${ASSISTANT_AVATAR[key]}">${esc(a.name.slice(0, 1))}</span>
        <div><h3>${esc(a.name)}</h3><div class="muted mono small">@${esc(a.bot)}</div></div>
        ${badge('内置业务账号', 'slate')}
      </div>
      <div class="asst-field"><span class="lbl">Provider / Model</span><span class="mono">${esc(a.provider)} · ${esc(a.model)}</span>${a.vision ? badge('vision', 'blue') : ''}</div>
      <div class="asst-field"><span class="lbl">工具白名单(服务端强制)</span><div class="chips">${a.tools.map((t) => `<span class="chip mono">${esc(t)}</span>`).join('')}</div></div>
      <div class="asst-field"><span class="lbl">Skills(${a.skills.length})</span><div class="skill-list">${skills}</div></div>
      <div class="asst-foot">
        <button type="button" class="btn small" data-action="open-assistant" data-assistant="${esc(key)}">编辑配置</button>
        <button type="button" class="btn small ghost" data-action="open-new-skill" data-assistant="${esc(key)}">+ 新建 Skill</button>
      </div>
    </div>`;
  }).join('');
  return `${WB.pageHead({ title: '助手与 Skill', sub: '4 个内置业务账号各对应一个 bot;配置 / Skill 修改仅 admin,版本化保存,run 固定引用版本' })}
    <div class="asst-grid">${cards}</div>`;
}

function renderNotificationsPage() {
  const list = state.notifications;
  const unread = list.filter((n) => !n.read).length;
  const rows = list.length
    ? list
        .map((n) => {
          const kindLabel = { run: 'Agent Run', ci: 'CI', review: '评审', merge: '合并', system: '系统' }[n.kind] || '通知';
          return `<button type="button" class="notif-item ${n.read ? '' : 'unread'}" data-action="open-notification" data-id="${esc(n.id)}">
            <span class="notif-dot"></span>
            <div class="notif-main"><div class="notif-text">${esc(n.text)}</div><div class="notif-meta">${esc(kindLabel)} · ${esc(n.time)}</div></div>
            ${n.read ? '' : badge('未读', 'blue')}
          </button>`;
        })
        .join('')
    : WB.empty('暂无通知。完成拆解、创建 PR、评审、CI 失败或合并时会出现在这里。');
  return `${WB.pageHead({
    title: '通知',
    sub: '离线的 run 失败 / 评审 blocker / CI 结果通过通知呈现;SSE 负责在线实时更新',
    actions: WB.button({
      label: unread ? `全部已读 (${unread})` : '全部已读',
      size: 'small',
      action: 'mark-all-read',
      disabled: unread === 0,
    }),
  })}
    <div class="card notif-list">${rows}</div>`;
}

function renderSshPage() {
  const keys = state.sshKeys
    .map(
      (k) => `<div class="ssh-row">
        <div class="ssh-main">
          <div class="ssh-title">${esc(k.title)} ${badge(`Gitea key #${k.giteaKeyId}`, 'green')}</div>
          <div class="mono small muted">${esc(k.fingerprint)}</div>
          <div class="mono small ssh-pub">${esc(k.publicKey)}</div>
        </div>
        <div class="ssh-side"><span class="muted small">${esc(k.createdAt)}</span><button type="button" class="btn small danger-ghost" data-action="delete-ssh-key" data-id="${esc(k.id)}">移除</button></div>
      </div>`
    )
    .join('');
  const f = state.sshForm || {};
  return `${WB.pageHead({ title: 'SSH Key', sub: '本地 IDE 通过 SSH 协议 clone / push;公钥经 Gitea Admin API 绑定到你的 Gitea 账号' })}
    <div class="card">
      <div class="card-head"><div><h2>已绑定的公钥</h2><p class="sub">用户不能在 Gitea 原生页面操作;这里即唯一管理入口</p></div><span class="badge slate">${state.sshKeys.length} 个</span></div>
      <div class="ssh-list">${keys || WB.empty('还没有绑定 SSH 公钥', true)}</div>
    </div>
    <div class="card section">
      <div class="card-head"><div><h2>添加 SSH 公钥</h2><p class="sub">只接受 OpenSSH 公钥;工作台校验后调用 <code>POST /api/v1/admin/users/{username}/keys</code></p></div></div>
      <form class="ssh-form" data-form="ssh-key">
        <div class="field"><label>标题</label><input data-ssh-field="title" data-focus="ssh-title" value="${esc(f.title || '')}" placeholder="例如:kexer@macbook"></div>
        <div class="field"><label>公钥(OpenSSH 格式)</label><textarea rows="4" data-ssh-field="publicKey" data-focus="ssh-publicKey" placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5... kexer@macbook">${esc(f.publicKey || '')}</textarea></div>
        ${f.error ? `<div class="error-text">${esc(f.error)}</div>` : ''}
        <div class="ssh-form-foot"><span class="hint">示例 clone 地址:<code class="mono">ssh://git@git.internal:2222/acme/shop-api.git</code></span><button type="submit" class="btn primary">绑定到 Gitea 账号</button></div>
      </form>
    </div>`;
}

// ---------------- 视图:模态框 ----------------
function repoPickerListHtml(taskId, queryRaw) {
  const task = state.tasks[taskId];
  if (!task) return '';
  const query = String(queryRaw || '').trim().toLowerCase();
  const repos = state.repos.filter((r) => {
    if (!query) return true;
    return `${r.name} ${r.fullName} ${r.desc} ${r.lang}`.toLowerCase().includes(query);
  });
  if (!repos.length) return WB.empty('没有匹配的仓库,试试其他关键词');
  const draft = state.bindDraft[task.id] || [];
  return repos
    .map((r) => {
      const bound = task.bindings.some((b) => b.repoId === r.id);
      const picked = draft.includes(r.id) || bound;
      return `<label class="repo-pick-row ${bound ? 'bound' : ''}">
        <input type="checkbox" data-pick-task="${esc(task.id)}" data-pick-repo="${esc(r.id)}" ${picked ? 'checked' : ''} ${bound ? 'disabled' : ''}>
        <div class="repo-pick-main">
          <div class="repo-pick-name">
            <span class="mono">${esc(r.name)}</span>
            <span class="repo-pick-lang">${esc(r.lang)}</span>
            ${r.id === task.suggestedRepoId ? badge(`AI 建议 ${task.score}`, 'violet') : ''}
            ${bound ? badge('已绑定 Issue', 'green') : ''}
          </div>
          <div class="muted small">${esc(r.fullName)} · ${esc(r.desc)}</div>
        </div>
      </label>`;
    })
    .join('');
}

function renderModal(opening) {
  const m = state.modal;
  if (!m) return '';
  let content = '';
  if (m.type === 'task-create' || m.type === 'task-edit') {
    const isEdit = m.type === 'task-edit';
    const task = isEdit ? state.tasks[m.taskId] : null;
    const req = isEdit && task ? state.requirements[task.reqId] : state.requirements[m.reqId];
    const d = state.modalDraft || {};
    const bound = !!(isEdit && task && task.bindings.length > 0);
    content = `<form data-form="${isEdit ? 'task-edit' : 'task-create'}">
      ${WB.modalHead(isEdit ? '编辑任务' : '新增任务(人工)')}
      <div class="modal-body">
        ${req ? `<div class="hint">需求:${esc(req.title)}${isEdit && task ? ` · 当前状态 ${esc((TASK_STATUS_META[deriveTaskStatus(task)] || [deriveTaskStatus(task)])[0])}` : ' · 将创建草稿任务(source=manual)'}</div>` : ''}
        <div class="field"><label>任务标题</label><input data-modal-field="title" data-focus="modal-task-title" value="${esc(d.title || '')}" placeholder="例如:退款接口支持部分金额与多次退款"></div>
        <div class="field"><label>任务说明</label><textarea rows="4" data-modal-field="summary" data-focus="modal-task-summary" placeholder="一句话说明范围 / 验收要点;仓库建议可在创建或编辑后调整">${esc(d.summary || '')}</textarea></div>
        ${
          isEdit
            ? `<ul class="accept-effects">
                <li>仅人类可编辑(需求作者 / admin);已完成 / 已关闭的任务不可编辑</li>
                <li>编辑写系统评论与审计;${bound ? '已绑定 Issue:投递 outbox <code>issue.update_requested</code> 同步 Gitea 标题/描述' : '尚未绑定 Issue:仅更新本地草稿,确认绑定时使用最新标题/描述'}</li>
                <li>AI 原始建议记录保留;仓库绑定在任务卡片中单独调整</li>
              </ul>`
            : '<div class="hint">人工任务默认 <code>source=manual,status=draft</code>,没有 AI 建议;创建后在任务卡片中手动选择仓库并确认绑定(创建 Issue)。</div>'
        }
        ${state.modalError ? `<div class="error-text">${esc(state.modalError)}</div>` : ''}
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">${isEdit ? '保存修改' : '新增任务'}</button></div>
    </form>`;
  } else if (m.type === 'task-delete') {
    const task = state.tasks[m.taskId];
    content = `<form data-form="task-delete">
      ${WB.modalHead('删除草稿任务')}
      <div class="modal-body">
        <p>确认删除任务 <b>「${esc(task ? task.title : '')}」</b>?</p>
        <div class="warn-line">仅未绑定仓库 / 未产生 run 或 PR 的草稿任务可删除;删除会写系统评论与审计(<code>task.delete</code>),并从拆解评论的草稿快照中移除。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn danger-ghost">确认删除</button></div>
    </form>`;
  } else if (m.type === 'new-requirement') {
    const d = state.modalDraft || {};
    const atts = (d.attachments || [])
      .map(
        (a, i) =>
          `<span class="att-chip"><span class="att-kind ${esc(a.kind)}">${esc(String(a.kind).toUpperCase())}</span>${esc(a.name)} <span class="muted">${esc(a.size)}</span><button type="button" class="x-btn" data-action="remove-attachment" data-idx="${i}">✕</button></span>`
      )
      .join('');
    content = `<form data-form="new-requirement">
      ${WB.modalHead('新建需求')}
      <div class="modal-body">
        <div class="field"><label>标题</label><input data-modal-field="title" data-focus="modal-title" value="${esc(d.title || '')}" placeholder="例如:订单退款流程支持部分退款"></div>
        <div class="field"><label>需求描述</label><textarea rows="5" data-modal-field="body" data-focus="modal-body" placeholder="支持文本 / Markdown;可上传文档或添加图片">${esc(d.body || '')}</textarea></div>
        <div class="field">
          <label>附件与图片</label>
          <div class="att-inputs">
            <label class="btn small file-btn">上传文档 / 图片<input type="file" multiple data-modal-file="attachments" hidden></label>
            <button type="button" class="btn small" data-action="add-mock-image">添加图片(模拟粘贴)</button>
          </div>
          <div class="att-list">${atts || '<span class="muted small">支持 .md / .pdf / .docx / png / jpg(≤20MB)</span>'}</div>
          <div class="hint">文档由解析容器(<code>--network none</code>)异步抽取文本(parse_status: pending → parsing → ready/failed),不阻塞需求创建;图片 parse_status=skipped,在需求助手支持 vision 时作为多模态输入。</div>
        </div>
        ${state.modalError ? `<div class="error-text">${esc(state.modalError)}</div>` : ''}
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">创建需求</button></div>
    </form>`;
  } else if (m.type === 'dispatch-pick') {
    const opts = m.options
      .map((o) => {
        const val = `${o.task.id}|${o.binding.repoId}`;
        return `<option value="${esc(val)}" ${state.modalDraft.bind === val ? 'selected' : ''}>${esc(repoById(o.binding.repoId).name)} · ${esc(o.task.title)}(Issue #${o.binding.issueNumber})</option>`;
      })
      .join('');
    content = `<form data-form="dispatch-pick">
      ${WB.modalHead('派发 @开发助手')}
      <div class="modal-body">
        <div class="field"><label>选择任务 + 绑定仓库(单个 binding 对应一次 implement run)</label>
          <select data-modal-field="bind" data-focus="modal-bind">${opts}</select>
        </div>
        ${m.text ? `<div class="field"><label>将发送的人类评论</label><div class="preview-box">${esc(m.text)}</div></div>` : '<div class="hint">未输入评论时,将自动生成「@开发助手 实现「任务名」→ 仓库」。</div>'}
        <div class="hint">同一 task+binding 同时只允许 1 个活跃 implement run;Agent 在无凭证沙箱中执行,patch 由宿主回收后 push 开 PR。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">确认派发</button></div>
    </form>`;
  } else if (m.type === 'merge-confirm') {
    const pr = state.prs[m.prId];
    const gate = pr ? computeGate(pr) : { allowed: false, rows: [] };
    content = `<form data-form="merge-confirm">
      ${WB.modalHead(`确认合并 PR #${pr ? pr.number : ''}`)}
      <div class="modal-body">
        <p>确认将 <b>${esc(pr ? pr.title : '')}</b> 合并到 <code>${esc(pr ? pr.baseBranch : '')}</code> 吗?</p>
        <div class="confirm-box">
          <div class="confirm-title">门禁已在服务端复核(全部满足):</div>
          <ul>${(gate.rows || [])
            .filter((r) => r.state === 'ok')
            .map((r) => `<li>${esc(r.label)} — ${esc(r.detail)}</li>`)
            .join('')}</ul>
          ${pr && pr.protectedHits.length ? `<div class="warn-line">受保护路径变更已由人类确认:${pr.protectedHits.map((h) => `<code>${esc(h)}</code>`).join(' ')}</div>` : ''}
        </div>
        <div class="hint">合并后将:显式关闭关联 Issue、更新任务状态、写审计日志与通知。此操作仅人类可触发,AI 永远不会调用 MergePR。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">确认合并</button></div>
    </form>`;
  } else if (m.type === 'repo-picker') {
    const task = state.tasks[m.taskId];
    if (!task) return '';
    const draft = state.bindDraft[task.id] || [];
    const query = (state.modalDraft && state.modalDraft.repoQuery) || '';
    const total = task.bindings.length + draft.filter((id) => !task.bindings.some((b) => b.repoId === id)).length;
    const list = repoPickerListHtml(task.id, query);
    content = `<form data-form="repo-picker">
      ${WB.modalHead(`选择绑定仓库 · ${esc(task.title)}`)}
      <div class="modal-body">
        <div class="field"><label>搜索仓库(名称 / 描述 / 语言)</label><input data-modal-field="repoQuery" data-repo-search data-focus="modal-repo-query" value="${esc((state.modalDraft && state.modalDraft.repoQuery) || '')}" placeholder="例如 shop-api / Go / 订单"></div>
        <div class="repo-pick-list">${list}</div>
        <div class="hint">可复选多个仓库;每个 (task, repository) 生成一条 Issue 与一个 PR。仓库可搜索,demo 中展示 3 个;真实环境支持十几个到上百个仓库。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">完成(${total} 个仓库)</button></div>
    </form>`;
  } else if (m.type === 'accept-confirm') {
    const pr = state.prs[m.prId];
    const repo = pr ? repoById(pr.repoId) : null;
    const ids = m.findingIds || [];
    const selected = pr ? pr.findings.filter((f) => ids.includes(f.id)) : [];
    const sevMap = { blocker: ['Blocker', 'red'], major: ['Major', 'amber'], minor: ['Minor', 'blue'], nit: ['Nit', 'slate'] };
    const prot = repo && selected.some((f) => matchProtected(repo, f.file));
    content = `<form data-form="accept-fix-confirm">
      ${WB.modalHead(`确认应用审查建议(${selected.length} 项)`)}
      <div class="modal-body">
        <p>将由 <b>开发助手</b> 在沙箱内应用以下选中修改,并向 <b>当前 PR 分支</b>追加 1 个提交(<b>不新建 PR</b>)。</p>
        <div class="confirm-box">
          <div class="confirm-title">将接受的审查意见:</div>
          <ul class="accept-list">
            ${selected
              .map((f) => {
                const sev = sevMap[f.severity] || [f.severity, 'slate'];
                return `<li>${badge(sev[0], sev[1])} <code>${esc(f.file)}:${f.lineStart}${f.lineEnd !== f.lineStart ? '-' + f.lineEnd : ''}</code> — ${esc(f.suggestion)}</li>`;
              })
              .join('')}
          </ul>
        </div>
        <ul class="accept-effects">
          <li>未选中的意见保持「待处理」,<b>不会</b>被标记为已解决</li>
          <li>PR head_sha 更新 → 旧评审自动过期(stale),合并门禁保持关闭</li>
          <li>修复提交后不会自动评审;需人类手动唤起评审助手,复审通过且 CI 绿后由人类合并本 PR</li>
        </ul>
        ${prot ? '<div class="warn-line">所选建议涉及受保护路径,合并门禁仍需人类确认</div>' : ''}
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">确认应用(${selected.length})</button></div>
    </form>`;
  } else if (m.type === 'clone-url') {
    const repo = repoById(m.repoId);
    const url = repo ? cloneUrlOf(repo) : '';
    content = `${WB.modalHead(`SSH Clone 地址 · ${esc(repo ? repo.name : '')}`)}
      <div class="modal-body">
        <div class="field"><label>本地 IDE clone 命令</label><input id="clone-url-input" readonly value="git clone ${esc(url)}" class="mono"></div>
        <div class="hint">公钥需先在 SSH Key 页绑定到你的 Gitea 账号;Gitea Web UI 不对外暴露,git 协议直连 SSH 端口 2222。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">关闭</button><button type="button" class="btn primary" data-action="copy-clone" data-repo="${esc(m.repoId)}">复制 clone 命令</button></div>`;
  } else if (m.type === 'assistant-config') {
    const a = assistantOf(m.assistantKey);
    const d = state.modalDraft || {};
    const providers = ['DeepSeek', 'OpenAI', 'Anthropic', 'MockProvider'];
    const cur = d.provider || a.provider;
    content = `<form data-form="assistant-config">
      ${WB.modalHead(`编辑配置 · ${esc(a.name)}`)}
      <div class="modal-body">
        <div class="asst-mini"><span class="avatar ${ASSISTANT_AVATAR[m.assistantKey]}">${esc(a.name.slice(0, 1))}</span><div><b>${esc(a.name)}</b><div class="muted mono small">@${esc(a.bot)}</div></div>${badge('内置业务账号', 'slate')}</div>
        <div class="form-row">
          <div class="field"><label>Provider</label><select data-modal-field="provider" data-focus="modal-provider">${providers.map((p) => `<option value="${esc(p)}" ${cur === p ? 'selected' : ''}>${esc(p)}</option>`).join('')}</select></div>
          <div class="field"><label>Model</label><input data-modal-field="model" data-focus="modal-model" value="${esc(d.model != null ? d.model : a.model)}"></div>
        </div>
        <label class="check-line"><input type="checkbox" data-modal-field="vision" ${(d.vision != null ? d.vision : a.vision) ? 'checked' : ''}> 支持 vision 图片输入(supports_vision)</label>
        <div class="field"><label>System Prompt</label><textarea rows="4" data-modal-field="prompt" data-focus="modal-prompt">${esc(d.prompt != null ? d.prompt : a.prompt)}</textarea></div>
        <div class="field"><label>工具白名单(服务端强制,不在本弹窗放宽)</label><div class="chips">${a.tools.map((t) => `<span class="chip mono">${esc(t)}</span>`).join('')}</div></div>
        <div class="hint">仅 admin 可修改;provider 列表来自 <code>GET /api/providers</code>(不返回 API key);保存带版本/updated_at 条件(冲突 409 需刷新)。保存后新 run 生效;同一助手对应一个 Gitea bot 账号,审计可追溯到具体助手。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">保存配置</button></div>
    </form>`;
  } else if (m.type === 'skill') {
    const a = assistantOf(m.assistantKey);
    const s = m.skillId ? a.skills.find((x) => x.id === m.skillId) : null;
    const d = state.modalDraft || {};
    const applies = ['decompose', 'implement', 'review', 'diagnose'];
    const curApply = d.appliesTo || (s ? s.appliesTo : 'decompose');
    const nextVer = s ? (s.version || 1) + 1 : 1;
    content = `<form data-form="skill-edit">
      ${WB.modalHead(`${s ? '编辑 Skill' : '新建 Skill'} · ${esc(a.name)}`)}
      <div class="modal-body">
        <div class="form-row">
          <div class="field"><label>名称</label><input data-modal-field="name" data-focus="modal-skill-name" value="${esc(d.name != null ? d.name : '')}" placeholder="例如:需求拆解规范"></div>
          <div class="field"><label>applies_to</label><select data-modal-field="appliesTo" data-focus="modal-skill-apply">${applies.map((x) => `<option value="${esc(x)}" ${curApply === x ? 'selected' : ''}>${esc(x)}</option>`).join('')}</select></div>
        </div>
        <div class="field">
          <label>Skill 内容(Markdown,≤32KB)</label>
          <textarea rows="10" data-modal-field="content" data-focus="modal-skill-content" class="mono">${esc(d.content != null ? d.content : '')}</textarea>
          <div class="att-inputs"><label class="btn small file-btn">上传 .md 文件<input type="file" accept=".md,.txt,.markdown" data-modal-file="skill-file" hidden></label>${d.fileName ? `<span class="muted small">已载入:${esc(d.fileName)}</span>` : ''}</div>
        </div>
        ${state.modalError ? `<div class="error-text">${esc(state.modalError)}</div>` : ''}
        <div class="hint">${s ? `保存后生成 <b>v${nextVer}</b>(当前 v${s.version},带版本条件防并发覆盖);run 记录引用版本,可回放。` : `保存后生成 <b>v1</b>;`}仅 .md 文本(≤32KB,服务端校验 UTF-8)注入 prompt,不执行任何脚本;仅 admin 可编辑。</div>
      </div>
      <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary">保存 Skill(v${nextVer})</button></div>
    </form>`;
  } else if (m.type === 'create-pr') {
    const repo = repoById(m.repoId);
    const d = state.modalDraft || {};
    if (d.loading) {
      content = `${WB.modalHead(`从分支创建 PR · ${esc(repo.name)}`)}
        <div class="modal-body">
          <div class="empty small inline-loading"><span class="spinner small"></span> 从 Gitea ListBranches 拉取分支(服务端缓存 30–60s)…</div>
        </div>
        <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="button" class="btn primary" disabled>创建 PR</button></div>`;
    } else {
      const branches = (repo.branches || []).filter((b) => b !== repo.defaultBranch);
      const allTasks = Object.values(state.tasks);
      const curBranch = d.branch || branches[0] || '';
      const branchOpts = branches.length
        ? branches.map((b) => `<option value="${esc(b)}" ${curBranch === b ? 'selected' : ''}>${esc(b)}</option>`).join('')
        : '<option value="">没有可用的非默认分支</option>';
      const taskOpts =
        `<option value="">不关联任务(手动 PR)</option>` +
        allTasks
          .map((t) => {
            const r = state.requirements[t.reqId];
            return `<option value="${esc(t.id)}" ${d.task === t.id ? 'selected' : ''}>${esc(r ? r.title : '')} / ${esc(t.title)}</option>`;
          })
          .join('');
      content = `<form data-form="create-pr">
        ${WB.modalHead(`从分支创建 PR · ${esc(repo.name)}`)}
        <div class="modal-body">
          <div class="field"><label>源分支</label><select data-modal-field="branch" data-focus="modal-pr-branch">${branchOpts}</select></div>
          <div class="field"><label>Base 分支</label><input value="${esc(repo.defaultBranch)}" disabled></div>
          <div class="field"><label>关联任务(可选)</label><select data-modal-field="task" data-focus="modal-pr-task">${taskOpts}</select></div>
          ${!branches.length ? '<div class="warn-line">该仓库没有可用的非默认分支;请先本地 push 分支后重试。</div>' : ''}
          <div class="hint">分支来自 Gitea ListBranches(服务端缓存 30–60s);人类本地 IDE push 分支后,因 Gitea Web UI 不对外暴露,需在工作台用此入口创建 PR(POST /api/repos/{id}/pull-requests,task 可选);创建失败/分支冲突会返回后端错误。不产生 agent run,但会进入同一评审 / 门禁 / CI 流程。</div>
        </div>
        <div class="modal-foot"><button type="button" class="btn" data-action="close-modal">取消</button><button type="submit" class="btn primary" ${branches.length ? '' : 'disabled'}>创建 PR</button></div>
      </form>`;
    }
  }
  return `<div class="overlay${opening ? ' overlay-enter' : ''}" data-action="overlay-close"><div class="modal${opening ? ' modal-enter' : ''}" role="dialog" aria-modal="true">${content}</div></div>`;
}

function modalKeyOf(m) {
  if (!m) return '';
  return [m.type, m.taskId || m.repoId || m.prId || m.assistantKey || '', m.skillId || ''].join(':');
}

// ---------------- 主渲染 ----------------
function render() {
  const active = document.activeElement;
  let fk = null;
  let ss = null;
  let se = null;
  if (active && active.dataset && active.dataset.focus) {
    fk = active.dataset.focus;
    try {
      ss = active.selectionStart;
      se = active.selectionEnd;
    } catch (e) {
      /* ignore */
    }
  }
  const routeKey = `${state.route.section}:${state.route.id || ''}`;
  const pageEnter = routeKey !== lastRouteKey;
  lastRouteKey = routeKey;
  const modalKey = modalKeyOf(state.modal);
  const modalOpening = !!modalKey && modalKey !== lastModalKey;
  lastModalKey = modalKey;
  const root = document.getElementById('app');
  root.innerHTML = renderShell(pageEnter) + renderModal(modalOpening);
  if (fk) {
    const el = document.querySelector(`[data-focus="${fk}"]`);
    if (el) {
      el.focus();
      if (ss != null && el.setSelectionRange) {
        try {
          el.setSelectionRange(ss, se);
        } catch (e) {
          /* ignore */
        }
      }
    }
  }
}

// ---------------- 事件绑定 ----------------
document.addEventListener('click', (e) => {
  const t = e.target.closest('[data-action]');
  if (!t) return;
  const act = t.dataset.action;

  if (act === 'overlay-close') {
    if (e.target === t) {
      state.modal = null;
      state.modalDraft = {};
      state.modalError = '';
      render();
    }
    return;
  }
  const handler = actionHandlers[act];
  if (handler) {
    // 防止按钮在表单内误触发 submit(模板里非提交按钮均带 type="button",双保险)
    handler(t, e);
  }
});

document.addEventListener('input', (e) => {
  const t = e.target;
  if (t.matches('textarea[data-draft-scope], input[data-draft-scope]')) {
    state.drafts[t.dataset.draftScope] = t.value;
    return;
  }
  if (t.matches('[data-repo-search]')) {
    state.modalDraft.repoQuery = t.value;
    const list = document.querySelector('.repo-pick-list');
    if (list && state.modal && state.modal.type === 'repo-picker') {
      list.innerHTML = repoPickerListHtml(state.modal.taskId, t.value);
    }
    return;
  }
  if (t.matches('[data-modal-field]')) {
    if (t.type === 'checkbox') state.modalDraft[t.dataset.modalField] = t.checked;
    else state.modalDraft[t.dataset.modalField] = t.value;
    return;
  }
  if (t.matches('[data-ssh-field]')) {
    state.sshForm[t.dataset.sshField] = t.value;
  }
});

document.addEventListener('change', (e) => {
  const t = e.target;
  if (t.matches('[data-modal-field]')) {
    if (t.type === 'checkbox') state.modalDraft[t.dataset.modalField] = t.checked;
    else state.modalDraft[t.dataset.modalField] = t.value;
    return;
  }
  if (t.matches('[data-pick-task]')) {
    const taskId = t.dataset.pickTask;
    const repoId = t.dataset.pickRepo;
    const task = state.tasks[taskId];
    if (!task || task.bindings.some((b) => b.repoId === repoId)) return;
    const arr = state.bindDraft[taskId] ? state.bindDraft[taskId].slice() : [];
    if (t.checked) {
      if (!arr.includes(repoId)) arr.push(repoId);
    } else {
      state.bindDraft[taskId] = arr.filter((x) => x !== repoId);
      render();
      return;
    }
    state.bindDraft[taskId] = arr;
    render();
    return;
  }
  if (t.matches('[data-ack-pr]')) {
    const pr = state.prs[t.dataset.ackPr];
    if (pr) {
      pr.protectedAck = t.checked;
      render();
    }
    return;
  }
  if (t.matches('[data-modal-file="attachments"]')) {
    const files = Array.from(t.files || []);
    if (!files.length) return;
    if (!state.modalDraft.attachments) state.modalDraft.attachments = [];
    files.forEach((f) => {
      const kind = fileKindOf(f.name);
      state.modalDraft.attachments.push({
        kind,
        name: f.name,
        size: Math.max(1, Math.round(f.size / 1024)) + ' KB',
      });
    });
    render();
    return;
  }
  if (t.matches('[data-modal-file="skill-file"]')) {
    const file = (t.files || [])[0];
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      state.modalDraft.content = String(reader.result || '');
      state.modalDraft.fileName = file.name;
      render();
    };
    reader.readAsText(file);
  }
});

document.addEventListener('submit', (e) => {
  const form = e.target.closest('form[data-form]');
  if (!form) return;
  e.preventDefault();
  const name = form.dataset.form;
  if (name === 'composer') handleComposerSend(form.dataset.scope);
  else if (name === 'new-requirement') submitNewRequirement();
  else if (name === 'task-create') submitTaskCreate();
  else if (name === 'task-edit') submitTaskEdit();
  else if (name === 'task-delete') submitTaskDelete();
  else if (name === 'dispatch-pick') submitDispatchPick();
  else if (name === 'repo-picker') closeModal();
  else if (name === 'accept-fix-confirm') {
    if (state.modal && state.modal.prId) {
      const prId = state.modal.prId;
      const ids = state.modal.findingIds || [];
      state.modal = null;
      state.modalDraft = {};
      state.modalError = '';
      acceptFindings(prId, ids);
    }
  } else if (name === 'merge-confirm') {
    if (state.modal && state.modal.prId) doMerge(state.modal.prId);
  } else if (name === 'create-pr') {
    if (state.modal && state.modal.repoId) {
      const selB = document.querySelector('[data-modal-field="branch"]');
      const branch = selB ? selB.value : state.modalDraft.branch || '';
      createManualPr(state.modal.repoId, branch, state.modalDraft.task || '');
    }
  } else if (name === 'assistant-config') saveAssistantConfig();
  else if (name === 'skill-edit') saveSkill();
  else if (name === 'ssh-key') submitSshKey();
});

document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') {
    if (state.modal) {
      state.modal = null;
      state.modalDraft = {};
      state.modalError = '';
      render();
    } else if (state.mentionOpen) {
      state.mentionOpen = null;
      render();
    }
    return;
  }
  if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
    const ta = e.target.closest ? e.target.closest('textarea[data-draft-scope]') : null;
    if (ta) {
      e.preventDefault();
      const form = ta.closest('form');
      if (form) {
        if (form.requestSubmit) form.requestSubmit();
        else form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
      }
    }
  }
});

// ---------------- 动作处理 ----------------
function closeModal() {
  state.modal = null;
  state.modalDraft = {};
  state.modalError = '';
  render();
}

const actionHandlers = {
  'close-modal': () => closeModal(),
  'toggle-theme': () => toggleTheme(),
  'reset-demo': () => {
    location.hash = '#/requirements/req-1';
    location.reload();
  },
  'open-new-requirement': () => openNewRequirementModal(),
  'open-task-create': (t) => openTaskCreateModal(t.dataset.req),
  'open-task-edit': (t) => openTaskEditModal(t.dataset.task),
  'open-task-delete': (t) => openTaskDeleteModal(t.dataset.task),
  'add-mock-image': () => {
    if (!state.modalDraft.attachments) state.modalDraft.attachments = [];
    const n = state.modalDraft.attachments.length + 1;
    state.modalDraft.attachments.push({ kind: 'png', name: `截图-${n}.png`, size: '186 KB' });
    render();
  },
  'remove-attachment': (t) => {
    const idx = Number(t.dataset.idx);
    if (Number.isInteger(idx) && state.modalDraft.attachments) {
      state.modalDraft.attachments.splice(idx, 1);
      render();
    }
  },
  'scroll-to': (t) => {
    const sel = t.dataset.target;
    const el = sel ? document.querySelector(sel) : null;
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'center' });
      el.classList.add('flash');
      setTimeout(() => el.classList.remove('flash'), 1300);
    }
  },
  'toggle-mention': (t) => {
    const scope = t.dataset.scope;
    state.mentionOpen = state.mentionOpen === scope ? null : scope;
    render();
    focusComposer(scope);
  },
  'insert-mention': (t) => {
    const scope = t.dataset.scope;
    let cur = state.drafts[scope] || '';
    if (cur && !/\s$/.test(cur)) cur += ' ';
    state.drafts[scope] = cur + t.dataset.name;
    state.mentionOpen = null;
    render();
    focusComposer(scope);
  },
  'quick-decompose': (t) => triggerDecompose(t.dataset.req, '@需求助手 拆解需求'),
  'quick-dispatch': (t) => openDispatchPicker(t.dataset.req, ''),
  'submit-dispatch': () => submitDispatchPick(),
  'adopt-suggestions': (t) => adoptSuggestions(t.dataset.req),
  'confirm-bindings': (t) => confirmBindings(t.dataset.req),
  'sync-issues': (t) => syncIssues(t.dataset.task),
  'open-repo-picker': (t) => {
    const taskId = t.dataset.task;
    if (!state.tasks[taskId]) return;
    state.modal = { type: 'repo-picker', taskId };
    state.modalDraft = { repoQuery: '' };
    render();
  },
  'remove-draft-repo': (t) => {
    const taskId = t.dataset.task;
    const repoId = t.dataset.repo;
    const arr = state.bindDraft[taskId] || [];
    state.bindDraft[taskId] = arr.filter((x) => x !== repoId);
    render();
  },
  'dispatch-binding': (t) => triggerDev(t.dataset.task, t.dataset.repo, ''),
  'quick-review': (t) => triggerReview(t.dataset.pr, ''),
  'quick-ops': (t) => triggerOps(t.dataset.pr, ''),
  'toggle-file': (t) => {
    const key = `${t.dataset.pr}:${t.dataset.path}`;
    if (!state.collapsedFiles) state.collapsedFiles = {};
    state.collapsedFiles[key] = !state.collapsedFiles[key];
    render();
  },
  'toggle-all-files': (t) => {
    const pr = state.prs[t.dataset.pr];
    if (!pr) return;
    if (!state.collapsedFiles) state.collapsedFiles = {};
    const anyExpanded = pr.files.some((f) => !state.collapsedFiles[`${pr.id}:${f.path}`]);
    pr.files.forEach((f) => {
      state.collapsedFiles[`${pr.id}:${f.path}`] = anyExpanded;
    });
    render();
  },
  'resolve-finding': (t) => setFindingStatus(t.dataset.id, 'resolved'),
  'dismiss-finding': (t) => setFindingStatus(t.dataset.id, 'dismissed'),
  'reopen-finding': (t) => setFindingStatus(t.dataset.id, 'open'),
  'toggle-accept-finding': (t) => {
    const id = t.dataset.id;
    if (!id) return;
    if (!state.selectedFindings) state.selectedFindings = {};
    if (state.selectedFindings[id]) delete state.selectedFindings[id];
    else state.selectedFindings[id] = true;
    render();
  },
  'select-all-acceptable': (t) => {
    const pr = state.prs[t.dataset.pr];
    if (!pr || !isReviewFresh(pr)) return;
    const acceptable = pr.findings.filter(
      (f) => f.reviewId === pr.review.id && f.status === 'open' && f.suggestion
    );
    if (!acceptable.length) return;
    if (!state.selectedFindings) state.selectedFindings = {};
    const allSelected = acceptable.every((f) => state.selectedFindings[f.id]);
    acceptable.forEach((f) => {
      if (allSelected) delete state.selectedFindings[f.id];
      else state.selectedFindings[f.id] = true;
    });
    render();
  },
  'open-accept-confirm': (t) => {
    const pr = state.prs[t.dataset.pr];
    if (!pr || !isReviewFresh(pr)) return;
    const ids = pr.findings
      .filter((f) => state.selectedFindings && state.selectedFindings[f.id] && f.status === 'open' && f.suggestion)
      .map((f) => f.id);
    if (!ids.length) {
      toast('请先选择要接受的建议');
      return;
    }
    state.modal = { type: 'accept-confirm', prId: pr.id, findingIds: ids };
    state.modalDraft = {};
    render();
  },
  'open-merge': (t) => {
    const pr = state.prs[t.dataset.pr];
    if (!pr) return;
    const gate = computeGate(pr);
    if (!gate.allowed) {
      toast('门禁未满足,无法打开合并确认');
      return;
    }
    state.modal = { type: 'merge-confirm', prId: pr.id };
    state.modalDraft = {};
    render();
  },
  'confirm-merge': () => {
    if (state.modal && state.modal.prId) doMerge(state.modal.prId);
  },
  'rerun-checks': (t) => rerunChecks(t.dataset.pr),
  'cancel-run': (t) => cancelQueuedRun(t.dataset.run),
  'open-clone': (t) => {
    state.modal = { type: 'clone-url', repoId: t.dataset.repo };
    state.modalDraft = {};
    render();
  },
  'copy-clone': (t) => {
    const repo = repoById(t.dataset.repo);
    const url = repo ? cloneUrlOf(repo) : '';
    const input = document.getElementById('clone-url-input');
    if (input) {
      input.focus();
      input.select();
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard
        .writeText('git clone ' + url)
        .then(() => {
          toast('已复制 clone 命令', 'success');
          const btn = t;
          if (btn) {
            const old = btn.textContent;
            btn.disabled = true;
            btn.textContent = '已复制 ✓';
            btn.classList.add('is-copied');
            setTimeout(() => {
              if (btn.isConnected) {
                btn.disabled = false;
                btn.textContent = old;
                btn.classList.remove('is-copied');
              }
            }, 1500);
          }
        })
        .catch(() => toast('已选中命令,请使用 Ctrl/Cmd+C 复制', 'warning'));
    } else {
      toast('已选中命令,请使用 Ctrl/Cmd+C 复制', 'warning');
    }
  },
  'open-create-pr': (t) => {
    const repo = repoById(t.dataset.repo);
    if (!repo) return;
    const branches = (repo.branches || []).filter((b) => b !== repo.defaultBranch);
    state.modal = { type: 'create-pr', repoId: repo.id };
    state.modalDraft = { loading: true, branch: branches[0] || '', task: '' };
    render();
    // 模拟 GET /api/repos/{id}/branches 的加载态(服务端 Gitea ListBranches + 缓存)
    setTimeout(() => {
      if (!state.modal || state.modal.type !== 'create-pr' || state.modal.repoId !== repo.id) return;
      state.modalDraft = { loading: false, branch: branches[0] || '', task: '' };
      render();
    }, 280);
  },
  'open-assistant': (t) => openAssistantModal(t.dataset.assistant),
  'open-skill': (t) => openSkillModal(t.dataset.assistant, t.dataset.skill),
  'open-new-skill': (t) => openSkillModal(t.dataset.assistant, null),
  'delete-ssh-key': (t) => {
    state.sshKeys = state.sshKeys.filter((k) => k.id !== t.dataset.id);
    toast('已从 Gitea 账号移除公钥');
    render();
  },
  'mark-all-read': () => {
    const unread = state.notifications.filter((n) => !n.read).length;
    if (!unread) return;
    state.notifications.forEach((n) => (n.read = true));
    toast(`已将 ${unread} 条通知标记为已读`, 'success');
    render();
  },
  'open-notification': (t) => {
    const n = state.notifications.find((x) => x.id === t.dataset.id);
    if (!n) return;
    n.read = true;
    if (n.route) navigate(n.route);
    else render();
  },
};

// ---------------- 启动 ----------------
window.addEventListener('hashchange', () => {
  state.route = parseRoute();
  state.mentionOpen = null;
  window.scrollTo(0, 0);
  render();
});

(function ensureTheme() {
  try {
    if (!document.documentElement.getAttribute('data-theme')) {
      const saved = localStorage.getItem('wb-theme');
      const prefersDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
      document.documentElement.setAttribute('data-theme', saved || (prefersDark ? 'dark' : 'light'));
    }
  } catch (e) {
    document.documentElement.setAttribute('data-theme', 'light');
  }
})();

setInterval(() => {
  if (state.route.section === 'runs' && (activeRuns().length || queuedRuns().length)) render();
}, 1000);

state.route = parseRoute();
render();
