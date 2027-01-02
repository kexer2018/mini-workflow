import { useEffect, useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { api, errorText } from './api';
import type { Run, RunStep } from './types';
import {
  Badge,
  Empty,
  Icon,
  RUN_KIND_LABEL,
  RUN_PHASE_LABEL,
  fmtDateTime,
  fmtDuration,
  fmtTimeoutSec,
  fmtTime,
  timeoutSourceLabel,
  toast,
} from './ui';

export function RunStatusBadge({ status }: { status: string }) {
  if (status === 'succeeded') return <Badge color="green">成功</Badge>;
  if (status === 'failed') return <Badge color="red">失败</Badge>;
  if (status === 'cancelled') return <Badge color="slate">已取消</Badge>;
  if (status === 'running') return <Badge color="blue">运行中</Badge>;
  return <Badge color="amber">排队中</Badge>;
}

const STATE_META: Record<string, { label: string; tone: string; glyph: string }> = {
  done: { label: '完成', tone: 'ok', glyph: '✓' },
  completed: { label: '完成', tone: 'ok', glyph: '✓' },
  succeeded: { label: '完成', tone: 'ok', glyph: '✓' },
  active: { label: '进行中', tone: 'active', glyph: '▸' },
  failed: { label: '失败', tone: 'fail', glyph: '!' },
  error: { label: '失败', tone: 'fail', glyph: '!' },
  pending: { label: '等待', tone: 'pending', glyph: '·' },
};

function prettyJSONLine(line: string): string {
  const trimmed = line.trim();
  if (!trimmed || (trimmed[0] !== '{' && trimmed[0] !== '[')) return line;
  try {
    return JSON.stringify(JSON.parse(trimmed), null, 2);
  } catch {
    return line;
  }
}

export function formatLogDetail(detail: string): string {
  if (!detail) return '';
  const lines = detail.split('\n');
  const first = prettyJSONLine(lines[0]);
  if (first !== lines[0]) return [first, ...lines.slice(1)].join('\n');
  return detail;
}

function toolName(step: RunStep): string {
  const m = /DSH 工具[:：]\s*(.+)$/.exec(step.label);
  if (m && m[1].trim()) return m[1].trim();
  if (step.label.startsWith('DSH 工具')) return 'tool';
  return step.label;
}

function toolPreview(step: RunStep): string {
  const detail = (step.detail || '').trim();
  if (!detail) return '无输出详情';
  const first = detail.split('\n')[0].replace(/\s+/g, ' ').trim();
  return first.length > 140 ? `${first.slice(0, 140)}…` : first;
}




export function RunFailureAlert({ run }: { run: Run }) {
  if (!run.error) return null;
  return (
    <div className="run-failure-alert" role="alert">
      <div className="run-failure-icon" aria-hidden="true">!</div>
      <div className="run-failure-copy">
        <div className="run-failure-title">
          运行失败
          {run.failed_phase ? <span className="run-failure-phase">失败阶段 · {run.failed_phase}</span> : null}
          {run.retryable ? <span className="run-failure-retry">可重试</span> : null}
        </div>
        <pre className="run-failure-error">{run.error}</pre>
      </div>
      <button
        type="button"
        className="btn small ghost"
        onClick={() => {
          if (!navigator.clipboard) {
            toast.error('当前浏览器不支持剪贴板复制');
            return;
          }
          void navigator.clipboard.writeText(run.error || '')
            .then(() => toast.success('已复制错误信息'))
            .catch(() => toast.error('复制失败，请手动选择错误信息'));
        }}
        title="复制错误信息"
      >
        复制错误
      </button>
    </div>
  );
}

function PhaseStepRow({ step, isLast }: { step: RunStep; isLast: boolean }) {
  const meta = STATE_META[step.state] || { label: step.state || '未知', tone: 'pending', glyph: '·' };
  const detail = formatLogDetail(step.detail || '');
  return (
    <div className={`run-log-row state-${step.state}`}>
      <div className="run-log-gutter">
        <span className="run-log-dot" aria-hidden="true">{meta.glyph}</span>
        {!isLast ? <span className="run-log-line" aria-hidden="true" /> : null}
      </div>
      <div className="run-log-main">
        <div className="run-log-row-head">
          <span className="run-log-index">#{String(step.seq).padStart(2, '0')}</span>
          <span className="run-log-label">{step.label}</span>
          {step.type === 'test' ? <span className="run-log-kind">TEST</span> : null}
          <span className="run-log-spacer" />
          {step.duration_ms ? <span className="run-log-duration mono">{fmtDuration(step.duration_ms)}</span> : null}
          <span className={`run-log-state tone-${meta.tone}`}>{meta.label}</span>
        </div>
        {detail ? (
          <div className="run-log-detail-wrap">
            <div className="run-log-detail-head">
              <span>步骤日志</span>
              <span className="mono">{detail.split('\n').length} 行</span>
            </div>
            <pre className="run-log-detail">{detail}</pre>
          </div>
        ) : (
          <div className="run-log-no-detail">{step.state === 'active' ? '正在执行…' : '无额外输出'}</div>
        )}
      </div>
    </div>
  );
}

function ToolStepRow({
  step,
  open,
  onToggle,
}: {
  step: RunStep;
  open: boolean;
  onToggle: () => void;
}) {
  const meta = STATE_META[step.state] || { label: step.state || '未知', tone: 'pending', glyph: '·' };
  const detail = formatLogDetail(step.detail || '');
  const name = toolName(step);
  return (
    <div className={`run-tool-item state-${step.state} ${open ? 'is-open' : ''}`}>
      <button type="button" className="run-tool-head" onClick={onToggle} aria-expanded={open}>
        <span className={`run-tool-status tone-${meta.tone}`} aria-hidden="true">{meta.glyph}</span>
        <span className="run-tool-name mono">{name}</span>
        <span className="run-tool-preview">{toolPreview(step)}</span>
        <span className={`run-log-state tone-${meta.tone}`}>{meta.label}</span>
        <span className={`run-tool-chevron ${open ? 'open' : ''}`} aria-hidden="true">›</span>
      </button>
      {open ? (
        <div className="run-tool-body">
          <div className="run-log-detail-head">
            <span>调用输入与结果</span>
            <span className="mono">#{step.seq} · {detail.split('\n').length} 行</span>
          </div>
          <pre className="run-log-detail">{detail || '无工具输出'}</pre>
        </div>
      ) : null}
    </div>
  );
}

type LogFilter = 'all' | 'phase' | 'tool' | 'failed';

export function RunLogPanel({ run }: { run: Run }) {
  const [filter, setFilter] = useState<LogFilter>('all');
  const [openTools, setOpenTools] = useState<Record<number, boolean>>({});
  const [expandAllTools, setExpandAllTools] = useState(false);
  const allSteps = run.steps || [];
  const noticeSteps = useMemo(() => allSteps.filter((s) => s.type === 'notice'), [allSteps]);
  const phaseSteps = useMemo(() => allSteps.filter((s) => s.type !== 'tool' && s.type !== 'notice' && s.seq < 100), [allSteps]);
  const toolSteps = useMemo(() => allSteps.filter((s) => s.type === 'tool' || (s.type !== 'notice' && s.seq >= 100)), [allSteps]);
  const failedCount = useMemo(() => allSteps.filter((s) => s.state === 'failed').length, [allSteps]);
  const showPhase = filter === 'all' || filter === 'phase' || filter === 'failed';
  const showTools = filter === 'all' || filter === 'tool' || filter === 'failed';
  const toggleTool = (seq: number, defaultOpen: boolean) => {
    setOpenTools((prev) => ({ ...prev, [seq]: !(prev[seq] ?? (expandAllTools || defaultOpen)) }));
  };

  const tabs: { key: LogFilter; label: string; count: number }[] = [
    { key: 'all', label: '全部', count: allSteps.length },
    { key: 'phase', label: '阶段', count: phaseSteps.length },
    { key: 'tool', label: '工具调用', count: toolSteps.length },
    { key: 'failed', label: '失败', count: failedCount },
  ];

  if (run.logs_expired && allSteps.length === 0) {
    return (
      <div className="run-log-panel">
        <div className="run-log-expired-card">
          <div className="run-log-expired-icon" aria-hidden="true">⌛</div>
          <div>
            <div className="run-log-expired-title">详细日志已过期</div>
            <p>该运行的日志已按保留策略清理（成功 run 保留 30 天，失败/取消 run 保留 90 天）。运行状态、耗时与失败原因仍可在上方查看。</p>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="run-log-panel">
      <div className="run-log-toolbar">
        <div className="run-log-tabs" role="tablist" aria-label="日志筛选">
          {tabs.map((t) => (
            <button
              key={t.key}
              type="button"
              role="tab"
              aria-selected={filter === t.key}
              className={`run-log-tab ${filter === t.key ? 'active' : ''}`}
              onClick={() => setFilter(t.key)}
            >
              {t.label}
              <span className="run-log-tab-count">{t.count}</span>
            </button>
          ))}
        </div>
        {toolSteps.length > 0 ? (
          <button
            type="button"
            className="btn small ghost"
            onClick={() => {
              setOpenTools({});
              setExpandAllTools((v) => !v);
            }}
          >
            {expandAllTools ? '收起工具详情' : '展开工具详情'}
          </button>
        ) : null}
      </div>

      <div className="run-log-body">
        {noticeSteps.map((s) => (
          <div className="run-log-notice" key={s.seq} role="status">
            <span className="run-log-notice-icon" aria-hidden="true">!</span>
            <div>
              <b>{s.label}</b>
              <span>{s.detail}</span>
            </div>
          </div>
        ))}
        {run.logs_truncated && noticeSteps.length === 0 ? (
          <div className="run-log-notice" role="status">
            <span className="run-log-notice-icon" aria-hidden="true">!</span>
            <div>
              <b>日志已截断</b>
              <span>为控制存储大小，部分较早的工具调用记录已省略；阶段步骤与失败步骤仍保留。</span>
            </div>
          </div>
        ) : null}
        {showPhase && phaseSteps.length > 0 ? (
          <section className="run-log-section">
            <div className="run-log-section-title"><span>执行阶段</span><span className="mono">{phaseSteps.length} steps</span></div>
            <div className="run-log-timeline">
              {phaseSteps.map((s, i) => (
                <PhaseStepRow key={s.seq} step={s} isLast={i === phaseSteps.length - 1 && (!showTools || toolSteps.length === 0)} />
              ))}
            </div>
          </section>
        ) : null}

        {showTools && toolSteps.length > 0 ? (
          <section className="run-log-section">
            <div className="run-log-section-title">
              <span>Agent 工具轨迹</span>
              <span className="mono">{toolSteps.length} calls</span>
            </div>
            <div className="run-tool-list">
              {toolSteps.map((s) => {
                const failed = s.state === 'failed' || s.state === 'error';
                const open = openTools[s.seq] ?? (expandAllTools || failed);
                return <ToolStepRow key={s.seq} step={s} open={open} onToggle={() => toggleTool(s.seq, failed)} />;
              })}
            </div>
          </section>
        ) : null}

        {(!showPhase || phaseSteps.length === 0) && (!showTools || toolSteps.length === 0) && noticeSteps.length === 0 ? (
          <Empty small>
            {filter === 'failed' ? '本次运行没有失败步骤。' : '暂无执行日志。'}
          </Empty>
        ) : null}
      </div>
    </div>
  );
}

function RunQuickMeta({ run }: { run: Run }) {
  return (
    <div className="run-quick-meta">
      <span><span className="k">阶段</span><b>{RUN_PHASE_LABEL[run.phase] || run.phase}</b></span>
      <span><span className="k">进度</span><b className="mono">{run.step_index}/{run.step_total}</b></span>
      <span><span className="k">耗时</span><b className="mono">{run.duration_ms != null ? fmtDuration(run.duration_ms) : '-'}</b></span>
      {run.test_timeout_sec ? (
        <span><span className="k">测试超时</span><b>{fmtTimeoutSec(run.test_timeout_sec)}</b>{run.test_timeout_source ? <em className="run-timeout-source">{timeoutSourceLabel(run.test_timeout_source)}</em> : null}</span>
      ) : null}
      {run.worker_id ? <span><span className="k">Worker</span><code className="mono">{run.worker_id}</code></span> : null}
      {run.repository_name ? <span><span className="k">仓库</span><code className="mono">{run.repository_name}</code></span> : null}
      {run.pull_request_id ? <span><Link className="run-inline-link" to={`/pulls/${run.pull_request_id}`}>关联 PR →</Link></span> : null}
    </div>
  );
}

export function RunLogDrawer({ runId, onClose }: { runId: string | null; onClose: () => void }) {
  const { data: run, isLoading, error } = useQuery({
    queryKey: ['run', runId],
    queryFn: () => api<Run>(`/api/runs/${runId}`),
    enabled: !!runId,
  });

  useEffect(() => {
    if (!runId) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    const html = document.documentElement;
    const prevHtmlOverflow = html.style.overflow;
    const prevHtmlOverscroll = html.style.overscrollBehavior;
    // Lock the root scroller only. Locking body as well turns body into a
    // scroll container and breaks the sticky sidebar, pulling its footer up.
    html.style.overflow = 'hidden';
    html.style.overscrollBehavior = 'none';
    return () => {
      window.removeEventListener('keydown', onKey);
      html.style.overflow = prevHtmlOverflow;
      html.style.overscrollBehavior = prevHtmlOverscroll;
    };
  }, [runId, onClose]);

  if (!runId) return null;

  return createPortal(
    <div className="run-drawer-overlay" onClick={onClose}>
      <aside
        className="run-drawer"
        role="dialog"
        aria-modal="true"
        aria-label={`Run ${runId} 运行日志`}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="run-drawer-head">
          <div className="run-drawer-title">
            <div className="run-drawer-kicker"><Icon name="runs" /> RUN LOG</div>
            <h2 className="mono">{runId}</h2>
            {run ? <div className="run-drawer-sub">{run.assistant.name} · {RUN_KIND_LABEL[run.kind] || run.kind} · {run.requester}</div> : null}
          </div>
          <div className="run-drawer-actions">
            {run ? <RunStatusBadge status={run.status} /> : null}
            <Link className="btn small" to={`/runs/${runId}`}>打开完整页面</Link>
            <button type="button" className="btn small ghost run-drawer-close" onClick={onClose} aria-label="关闭运行日志">✕</button>
          </div>
        </div>
        <div className="run-drawer-body">
          {isLoading ? <Empty small>加载运行日志中…</Empty> : null}
          {error ? <div className="banner amber">加载失败：{errorText(error)}</div> : null}
          {run ? (
            <>
              {run.subject?.title ? (
                <div className="run-drawer-subject">
                  {run.subject.href ? <Link className="run-link" to={run.subject.href}>{run.subject.title}</Link> : run.subject.title}
                  {run.repository_name ? <span className="repo mono">{run.repository_name}</span> : null}
                </div>
              ) : null}
              <RunQuickMeta run={run} />
              <RunFailureAlert run={run} />
              <div className="run-log-card run-log-card-drawer">
                <RunLogPanel key={runId} run={run} />
              </div>
              <div className="run-drawer-foot">
                <span>创建 {fmtDateTime(run.created_at)}</span>
                {run.started_at ? <span>开始 {fmtTime(run.started_at)}</span> : null}
                {run.ended_at ? <span>结束 {fmtTime(run.ended_at)}</span> : null}
              </div>
            </>
          ) : null}
        </div>
      </aside>
    </div>,
    document.body,
  );
}
