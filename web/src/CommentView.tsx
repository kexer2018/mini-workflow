import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import type { Comment, CommentPayload, PullRequest } from './types';
import {
  Badge,
  Markdown,
  RUN_KIND_LABEL,
  RUN_PHASE_LABEL,
  SEVERITY_META,
  VERDICT_LABEL,
  WAIT_REASON_LABEL,
  fmtDateTime,
  fmtTime,
} from './ui';

const ASSISTANT_AVATAR: Record<string, string> = {
  req: 'av-req',
  dev: 'av-dev',
  review: 'av-review',
  ops: 'av-ops',
};

const PHASE_ORDER = ['prepare', 'execute', 'publish', 'finalize'];
const PHASE_STEP_LABEL: Record<string, string> = { prepare: '准备', execute: '执行', publish: '发布', finalize: '完成' };

function jumpToComment(id: string) {
  const el = document.getElementById(`comment-${id}`);
  if (!el) return;
  el.scrollIntoView({ behavior: 'smooth', block: 'center' });
  el.classList.add('flash');
  window.setTimeout(() => el.classList.remove('flash'), 1300);
}

function excerpt(payload: CommentPayload | undefined): string {
  if (!payload) return '';
  if (typeof payload.body === 'string' && payload.body.trim()) {
    const clean = payload.body.replace(/\s+/g, ' ').trim();
    return clean.length > 54 ? clean.slice(0, 54) + '...' : clean;
  }
  return payload.type ? '(结构化内容)' : '';
}

function QueuedBox({ c }: { c: Comment }) {
  const p = c.payload || {};
  const rs = c.run_summary;
  const reason = rs?.wait_reason || 'sandbox_slot';
  const reasonLabel = WAIT_REASON_LABEL[reason] || '等待资源';
  const pos = rs?.queue_position ? `(位置 #${rs.queue_position})` : '';
  return (
    <div className="run-box queued">
      <div className="run-title">
        <span className="queue-dot" />
        排队中 · {reasonLabel}
        {pos}
      </div>
      <div className="run-queue-note">
        {RUN_KIND_LABEL[p.run_kind || c.run_summary?.kind || ''] || '助手'} run 已入队，等待调度执行。
        <Link className="link-btn" to={c.run_id ? `/runs/${c.run_id}` : '/runs'} style={{ marginLeft: 8 }}>查看运行详情 →</Link>
      </div>
    </div>
  );
}

function RunningBox({ c }: { c: Comment }) {
  const p = c.payload || {};
  const run = c.run_summary;
  const kind = p.run_kind || run?.kind || '';
  const runLabel = RUN_KIND_LABEL[kind] || kind;
  const phase = p.phase || run?.phase || 'execute';
  const total = p.step_total ?? run?.step_total ?? 0;
  const doneCount = Math.min(p.step_index ?? run?.step_index ?? 0, total);
  const latest = p.latest_step || run?.latest_step || '';
  const curIdx = Math.max(0, PHASE_ORDER.indexOf(phase));
  const pct = total > 0 ? Math.min(1, doneCount / total) : 0;
  const steps = p.steps || [];
  return (
    <div className="run-box">
      <div className="run-title">
        <span className="spinner" />
        {c.author.name} 正在执行 {runLabel}({kind})
      </div>
      <div className="phase-steps">
        {PHASE_ORDER.map((ph, idx) => {
          const st = idx < curIdx ? 'done' : idx === curIdx ? 'current' : '';
          return (
            <span key={ph} className="phase-step-wrap" style={{ display: 'inline-flex', alignItems: 'center', gap: 5 }}>
              <span className={`phase-step ${st}`}>
                <span className="phase-dot">{idx < curIdx ? 'v' : idx + 1}</span>
                {PHASE_STEP_LABEL[ph]}
              </span>
              {idx < PHASE_ORDER.length - 1 ? <span className="phase-arrow">&gt;</span> : null}
            </span>
          );
        })}
      </div>
      <div className="run-live-meta">
        <Badge color={phase === 'publish' ? 'amber' : 'blue'}>{RUN_PHASE_LABEL[phase] || phase}</Badge>
        <span className="mono">步 {doneCount}/{total}</span>
        <span className="muted run-latest-step">最新步骤:{latest || '-'}</span>
      </div>
      <div className="run-progress-bar">
        <span style={{ transform: `scaleX(${pct.toFixed(3)})` }} />
      </div>
      {steps.length > 0 ? (
        <ol className="run-steps run-steps-detail">
          {steps.map((s, i) => {
            const st = s.state || (i < doneCount ? 'done' : i === doneCount ? 'active' : 'pending');
            return (
              <li key={`${s.key || i}`} className={`run-step ${st}`}>
                <span className="step-bullet">{st === 'done' ? '✓' : st === 'active' ? '▸' : '·'}</span>
                <span>{s.label}</span>
              </li>
            );
          })}
        </ol>
      ) : null}
      <div className="run-foot">
        <span>Host Agent Runtime 执行 · 占位评论仅更新阶段与最新步骤</span>
        <Link className="link-btn" to={c.run_id ? `/runs/${c.run_id}` : '/runs'}>查看运行详情与日志 →</Link>
      </div>
    </div>
  );
}

function RunFailureNotice({ p, runId, cancelled }: { p: CommentPayload; runId: string; cancelled?: boolean }) {
  const raw = typeof p.error === 'string' && p.error.trim()
    ? p.error.trim()
    : String(p.body || (cancelled ? '运行已取消。' : '运行失败。')).replace(/^运行失败[:：]\s*/, '').trim();
  const failedPhase = typeof p.failed_phase === 'string' ? p.failed_phase : '';
  return (
    <div className={`comment-run-failure ${cancelled ? 'is-cancelled' : ''}`} role="alert">
      <div className="comment-run-failure-head">
        <span className="comment-run-failure-icon" aria-hidden="true">{cancelled ? '—' : '!'}</span>
        <div>
          <div className="comment-run-failure-title">{cancelled ? '运行已取消' : '运行失败'}</div>
          <div className="comment-run-failure-sub">
            {failedPhase ? <>失败阶段 <code>{failedPhase}</code> · </> : null}
            {runId ? <>run <code>{runId}</code></> : '未返回运行详情'}
          </div>
        </div>
      </div>
      {!cancelled && raw ? <pre className="comment-run-failure-msg">{raw}</pre> : null}
      {runId ? (
        <div className="comment-run-failure-actions">
          <Link className="btn small primary run-log-link" to={`/runs/${runId}`}>查看运行日志 →</Link>
          <Link className="btn small ghost" to={`/runs/${runId}`}>打开执行详情</Link>
        </div>
      ) : null}
    </div>
  );
}

function DecompositionPayload({ p }: { p: CommentPayload }) {
  const tasks = (p.tasks || []) as Record<string, unknown>[];
  const suggestedName = (t: Record<string, unknown>) => String(t.suggested_repo_name || t.suggested_repo_id || '-');
  const engine = typeof p.engine === 'string' ? p.engine : '';
  const agent = p.agent && typeof p.agent === 'object' ? (p.agent as Record<string, unknown>) : null;
  const feasibility = typeof p.feasibility === 'string' ? p.feasibility : 'ready';
  const feasibilityLabel = feasibility === 'needs_clarification' ? '待澄清' : feasibility === 'infeasible' ? '暂不可行' : '';
  const analysis = typeof p.analysis === 'string' ? p.analysis : '';
  const questions = Array.isArray(p.questions) ? p.questions.map(String) : [];
  const warnings = Array.isArray(p.warnings) ? p.warnings.map(String) : [];
  const degraded = p.degraded === true;
  return (
    <div className="payload-card decomposition">
      <div className="payload-head">
        <Badge color={feasibility === 'needs_clarification' ? 'amber' : feasibility === 'infeasible' ? 'red' : 'violet'}>
          {engine === 'dsh' ? '只读 Agent 拆解' : '拆解结果'}
          {feasibilityLabel ? ` · ${feasibilityLabel}` : ''} · {tasks.length} 个草稿任务
        </Badge>
        {engine === 'dsh' && agent?.session_id ? (
          <span className="payload-sub mono">session {String(agent.session_id).slice(0, 18)}</span>
        ) : null}
      </div>
      <div className="payload-summary">{p.summary || '已完成需求拆解。'}</div>
      {analysis && analysis !== p.summary ? <div className="payload-summary">{analysis}</div> : null}
      {questions.length > 0 ? (
        <div className="warn-line">
          <b>需要澄清：</b>
          <ul className="decomp-ac">
            {questions.map((q, i) => <li key={i}>{q}</li>)}
          </ul>
        </div>
      ) : null}
      {degraded ? <div className="warn-line">本次拆解为降级模式，未完成只读 Agent 源码验证。</div> : null}
      {typeof p.fallback_reason === 'string' && p.fallback_reason ? (
        <div className="warn-line">Agent 拆解失败，已降级：{p.fallback_reason}</div>
      ) : null}
      {warnings.map((w, i) => <div className="warn-line" key={`warn-${i}`}>{w}</div>)}
      {tasks.length > 0 ? (
        <div className="draft-list">
          {tasks.map((t, idx) => {
            const acs = Array.isArray(t.acceptance_criteria)
              ? (t.acceptance_criteria as Record<string, unknown>[])
              : [];
            const evidence = Array.isArray(t.evidence) ? (t.evidence as unknown[]).map(String) : [];
            return (
              <div className="draft-task" key={String(t.task_id || idx)}>
                <div className="draft-main">
                  <span className="draft-index">{idx + 1}</span>
                  <div>
                    <div className="draft-title">
                      {String(t.title || '')}
                      {t.human_edited ? <> <Badge color="slate">人工已修改</Badge></> : null}
                    </div>
                    <div className="draft-sub">{String(t.summary || '')}</div>
                    {Number(t.estimated_files) > 0 || Number(t.estimated_lines) > 0 ? (
                      <div className="draft-evidence">
                        <span className="muted">规模估算：~{String(t.estimated_files ?? '?')} 个核心文件 / ~{String(t.estimated_lines ?? '?')} 行</span>
                      </div>
                    ) : null}
                    {acs.length > 0 ? (
                      <ul className="decomp-ac">
                        {acs.map((ac, i) => (
                          <li key={`${String(ac.id || i)}`}>
                            <b>{String(ac.id || `AC${i + 1}`)}</b> {String(ac.text || '')}
                            {ac.verify ? <span className="muted"> · {String(ac.verify)}</span> : null}
                          </li>
                        ))}
                      </ul>
                    ) : null}
                    {evidence.length > 0 ? (
                      <div className="draft-evidence">
                        {evidence.map((e, i) => <code key={i}>{e}</code>)}
                      </div>
                    ) : null}
                  </div>
                </div>
                <div className="draft-side">
                  <Badge color="blue">{suggestedName(t)}</Badge>
                  <span className="score">置信度 {String(t.score ?? '-')}</span>
                  <div className="draft-reason">{String(t.reason || '')}</div>
                  {t.split_reason ? <div className="draft-reason">拆分理由：{String(t.split_reason)}</div> : null}
                </div>
              </div>
            );
          })}
        </div>
      ) : (
        <div className="empty small">
          {feasibility === 'needs_clarification'
            ? '请先澄清上述问题，再重新拆解。'
            : feasibility === 'infeasible'
              ? '当前需求暂不可行，未生成草稿任务。'
              : '暂无草稿任务。'}
        </div>
      )}
      {tasks.length > 0 ? (
        <div className="payload-foot">
          <button
            type="button"
            className="btn small"
            onClick={() => document.getElementById('tasks-section')?.scrollIntoView({ behavior: 'smooth', block: 'start' })}
          >
            去任务卡片
          </button>
        </div>
      ) : null}
    </div>
  );
}

function DevResultPayload({ p }: { p: CommentPayload }) {
  const prId = typeof p.pr_id === 'string' ? p.pr_id : '';
  const continued = p.mode === 'continue_pr' || p.continued_pr === true;
  return (
    <div className="payload-card dev">
      <div className="payload-head">
        <Badge color={p.is_fix ? 'amber' : continued ? 'blue' : 'green'}>
          {p.is_fix ? '开发助手已修复' : continued ? '开发助手继续修改 PR' : '开发助手已完成'}
        </Badge>
        {p.pr_number ? <span className="payload-sub">PR #{p.pr_number} · {p.repo_name}</span> : null}
      </div>
      <div className="payload-summary">{p.summary || ''}</div>
      <div className="payload-kv">
        {p.branch ? <div><span className="lbl">分支</span><code className="mono">{p.branch}</code></div> : null}
        {p.commit_sha ? <div><span className="lbl">提交</span><code className="mono">{String(p.commit_sha).slice(0, 12)}</code></div> : null}
        {p.files_count != null ? <div><span className="lbl">变更文件</span><span>{p.files_count} 个</span></div> : null}
        {p.sandbox_mode ? (
          <div>
            <span className="lbl">沙箱</span>
            <span>
              <code>{p.sandbox_mode}</code>
              {p.sandbox_image ? ` · ${p.sandbox_image}` : ''}
            </span>
          </div>
        ) : null}
        {p.tests ? <div><span className="lbl">测试</span><span>{p.tests}</span></div> : null}
        {p.issue_number ? <div><span className="lbl">关联 Issue</span><span>#{p.issue_number}</span></div> : null}
        {Array.isArray(p.protected_hits) && p.protected_hits.length > 0 ? (
          <div><span className="lbl">受保护路径</span><span>{p.protected_hits.join(', ')}</span></div>
        ) : null}
      </div>
      {prId ? (
        <div className="payload-foot">
          <Link className="btn small primary" to={`/pulls/${prId}`}>查看 PR</Link>
        </div>
      ) : null}
    </div>
  );
}

function ReviewPayload({ p, pr }: { p: CommentPayload; pr?: PullRequest }) {
  const live = pr?.latest_review && p.review_id === pr.latest_review.id ? pr.latest_review : null;
  const verdict = live?.verdict || p.verdict || 'approved';
  const counts = live?.counts || p.counts || {};
  const summary = live?.summary_md || p.summary || '';
  const stale = live ? live.stale : Boolean(pr && p.head_sha && p.head_sha !== pr.head_sha);
  const [vlabel, vcolor] = VERDICT_LABEL[verdict] || [verdict, 'slate'];
  return (
    <div className="payload-card review">
      <div className="payload-head">
        <Badge color={vcolor}>评审 {vlabel}</Badge>
        {stale ? <Badge color="amber">已过期</Badge> : null}
        <span className="payload-sub mono">
          head {String(p.head_sha || '').slice(0, 7)} · {p.files_count ?? 0} 个文件 · {p.chunked ? '分块评审' : '未分块'}
        </span>
      </div>
      <div className="payload-summary">{summary}</div>
      <div className="review-counts">
        {(['blocker', 'major', 'minor', 'nit'] as const).map((sev) => {
          const [label, color] = SEVERITY_META[sev];
          return <Badge key={sev} color={color}>{label} {Number(counts[sev] || 0)}</Badge>;
        })}
      </div>
      {stale ? <div className="warn-line">审查结果已过期:当前 head 已变化,需重新评审后才能合并。</div> : null}
    </div>
  );
}

function DiagnosePayload({ p }: { p: CommentPayload }) {
  return (
    <div className="payload-card diagnose">
      <div className="payload-head">
        <Badge color="violet">诊断 · {p.check || '-'}</Badge>
        <span className="payload-sub mono">{p.run_number || p.run_id || ''}</span>
      </div>
      <div className="payload-summary">{p.summary || ''}</div>
      {p.root_cause ? <div className="diag-block"><div className="diag-label">Root cause</div>{p.root_cause}</div> : null}
      {Array.isArray(p.evidence) && p.evidence.length > 0 ? (
        <div className="diag-block">
          <div className="diag-label">Evidence</div>
          <ul className="diag-list">{p.evidence.map((e, i) => <li key={i}><code>{e}</code></li>)}</ul>
        </div>
      ) : null}
      {Array.isArray(p.suggestions) && p.suggestions.length > 0 ? (
        <div className="diag-block">
          <div className="diag-label">下一步建议</div>
          <ul className="diag-list">{p.suggestions.map((s, i) => <li key={i}>{s}</li>)}</ul>
        </div>
      ) : null}
    </div>
  );
}

export function CommentItem({ c, pr }: { c: Comment; pr?: PullRequest }) {
  if (c.author.type === 'system') {
    return (
      <div className="sys-line" id={`comment-${c.id}`}>
        <span className="sys-dot" />
        <span className="sys-text"><Markdown text={c.payload?.body || ''} /></span>
        <span className="sys-time">{fmtTime(c.created_at)}</span>
      </div>
    );
  }
  const isHuman = c.author.type === 'human';
  const avClass = isHuman ? 'av-human' : ASSISTANT_AVATAR[c.author.key || ''] || 'av-req';
  const initial = (c.author.name || (isHuman ? 'U' : 'A')).slice(0, 1).toUpperCase();
  const p = c.payload || {};
  const isStream = p.type === 'stream';
  const state = c.state || p.state || '';
  const runId = c.run_id || (typeof p.run_id === 'string' ? p.run_id : '');
  const bodyText = typeof p.body === 'string' ? p.body.trim() : '';
  const runFailed = !isStream && (p.run_status === 'failed' || bodyText.startsWith('运行失败'));
  const runCancelled = !isStream && p.run_status === 'cancelled';
  const runStatus = c.run_summary?.status || '';
  const runTerminal = runStatus === 'succeeded' || runStatus === 'failed' || runStatus === 'cancelled';
  let body: ReactNode;
  if (isStream) {
    if (runTerminal && (state === 'queued' || state === 'running')) {
      const label = runStatus === 'succeeded' ? '已完成' : runStatus === 'failed' ? '失败' : '已取消';
      body = (
        <div className="run-box queued" style={{ borderColor: 'var(--border)' }}>
          <div className="run-title">运行{label} · 正在同步最终结果…</div>
          <div className="run-queue-note">
            助手任务已结束,占位评论正在刷新最终结果;可前往{' '}
            <Link className="link-btn" to={`/runs/${c.run_id || ''}`}>运行详情</Link> 查看轨迹。
          </div>
        </div>
      );
    } else if (state === 'queued') body = <QueuedBox c={c} />;
    else if (state === 'running') body = <RunningBox c={c} />;
    else body = <div className="run-queue-note">{p.body || '运行已结束,结果同步中…'}</div>;
  } else if (p.type === 'decomposition') body = <DecompositionPayload p={p} />;
  else if (p.type === 'dev_result') body = <DevResultPayload p={p} />;
  else if (p.type === 'review') body = <ReviewPayload p={p} pr={pr} />;
  else if (p.type === 'diagnose') body = <DiagnosePayload p={p} />;
  else if (runFailed || runCancelled) body = <RunFailureNotice p={p} runId={runId} cancelled={runCancelled} />;
  else if (state === 'done' && (p.body || p.summary)) body = <div className="msg-text"><Markdown text={p.body || p.summary || ''} /></div>;
  else body = <div className="msg-text"><Markdown text={p.body || p.summary || ''} /></div>;

  return (
    <div className={`comment ${isHuman ? 'human' : 'assistant'}`} id={`comment-${c.id}`}>
      <div className="comment-head">
        <span className={`avatar ${avClass}`}>{initial}</span>
        <div className="comment-who">
          <span className="who-name">{c.author.name}</span>
          {!isHuman ? <Badge color="blue">AI 助手</Badge> : null}
          {!isHuman && c.author.bot ? <span className="who-bot">@{c.author.bot}</span> : null}
          {isHuman && c.author.username ? <span className="who-bot">@{c.author.username}</span> : null}
        </div>
        <span className="comment-time">{fmtDateTime(c.created_at)}</span>
      </div>
      <div className="comment-body">
        {c.reply_to ? (
          <div className="reply-ref">
            <span className="reply-icon">↳</span>
            <span>回复 <b>@{c.reply_to.author_name}</b> 的评论</span>
            <button
              type="button"
              className="reply-quote"
              title="点击定位到原评论"
              onClick={() => jumpToComment(c.reply_to!.id)}
            >
              {c.reply_to.excerpt || '引用评论'}
            </button>
            <span className="reply-time">{fmtTime(c.reply_to.created_at)}</span>
          </div>
        ) : null}
        {body}
        {!isHuman && runId && !isStream && !runFailed && !runCancelled ? (
          <div className="comment-run-link-row">
            <span>运行记录 <code className="mono">{runId}</code></span>
            <Link className="link-btn" to={`/runs/${runId}`}>查看运行日志 →</Link>
          </div>
        ) : null}
        {isHuman && c.replies && c.replies.some((r) => r.author_type === 'assistant') ? (
          <div className="reply-links">
            <span className="reply-icon">↳</span>
            <span>已由 {c.replies.filter((r) => r.author_type === 'assistant').map((r) => r.author_name).join('、')} 回复</span>
            <button
              type="button"
              className="reply-jump"
              onClick={() => {
                const assistantReplies = c.replies!.filter((r) => r.author_type === 'assistant');
                jumpToComment(assistantReplies[assistantReplies.length - 1].id);
              }}
            >
              查看回复
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}

export { excerpt as commentExcerpt };
