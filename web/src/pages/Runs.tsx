import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api, errorText, uidempotencyKey } from '../api';
import type { HostStatus, Run, RunBoard } from '../types';
import { RunFailureAlert, RunLogDrawer, RunLogPanel, RunStatusBadge } from '../RunLog';
import {
  Badge,
  Empty,
  Icon,
  LIST_PAGE_SIZE,
  Pager,
  RUN_KIND_LABEL,
  RUN_PHASE_LABEL,
  WAIT_REASON_LABEL,
  fmtDateTime,
  fmtDuration,
  fmtTimeoutSec,
  fmtTime,
  timeoutSourceLabel,
  toast,
} from '../ui';

const RUNNING_PAGE_SIZE = 5;
const QUEUED_PAGE_SIZE = LIST_PAGE_SIZE;
const TERMINAL_PAGE_SIZE = LIST_PAGE_SIZE;

// Local structural fallback so the page also type-checks against older
// generated/cached API types that predate the board stats field.
type RunStatsShape = {
  completed_24h?: number;
  failed_24h?: number;
  avg_queue_wait_seconds?: number;
  hourly_completed?: number[];
  hourly_labels?: string[];
};

const RUN_PHASES: { key: string; label: string }[] = [
  { key: 'prepare', label: '准备' },
  { key: 'execute', label: '执行' },
  { key: 'publish', label: '发布' },
  { key: 'finalize', label: '收尾' },
];


function niceHourCeiling(max: number): number {
  if (max <= 6) return 6;
  const target = max * 1.15;
  const magnitude = 10 ** Math.floor(Math.log10(target));
  const steps = [1, 1.2, 1.25, 1.5, 2, 2.5, 3, 4, 5, 6, 7, 8, 10];
  for (const step of steps) {
    const candidate = Math.ceil(step * magnitude);
    if (candidate >= target) return candidate;
  }
  return Math.ceil(10 * magnitude);
}

function durationBetween(start?: string, end?: string, nowMs?: number): string {
  if (!start) return '-';
  const s = new Date(start).getTime();
  if (Number.isNaN(s)) return '-';
  const e = end ? new Date(end).getTime() : nowMs ?? Date.now();
  return fmtDuration(Math.max(0, e - s));
}

function RunSubjectLink({ run }: { run: Run }) {
  if (run.subject?.href) return <Link className="run-link" to={run.subject.href}>{run.subject.title}</Link>;
  return <span className="muted small">{run.subject?.title || '-'}</span>;
}

function useServerNow(serverTime?: string, active?: boolean) {
  const skew = useMemo(() => (serverTime ? new Date(serverTime).getTime() - Date.now() : 0), [serverTime]);
  const [now, setNow] = useState(() => Date.now() + skew);
  useEffect(() => {
    setNow(Date.now() + skew);
    if (!active) return;
    const timer = window.setInterval(() => setNow(Date.now() + skew), 1000);
    return () => window.clearInterval(timer);
  }, [skew, active]);
  return now;
}

function CapRow({ label, value, ratio, tone = '' }: { label: string; value: string; ratio: number; tone?: string }) {
  const clamped = Math.max(0, Math.min(1, ratio));
  return (
    <div className="cap-row">
      <div className="cap-head"><span>{label}</span><b>{value}</b></div>
      <div className="cap-track"><i className={tone} style={{ transform: `scaleX(${clamped.toFixed(3)})` }} /></div>
    </div>
  );
}

export function RunsPage() {
  const qc = useQueryClient();
  const [busyRun, setBusyRun] = useState<string | null>(null);
  const [logRunId, setLogRunId] = useState<string | null>(null);
  const [runningPage, setRunningPage] = useState(1);
  const [queuedPage, setQueuedPage] = useState(1);
  const [terminalPage, setTerminalPage] = useState(1);
  const { data: board, isLoading, refetch: refetchBoard, isFetching: fetchingBoard } = useQuery({
    queryKey: ['runs', runningPage, queuedPage, terminalPage],
    queryFn: () => api<RunBoard>(`/api/runs?view=board&running_page=${runningPage}&running_page_size=${RUNNING_PAGE_SIZE}&queued_page=${queuedPage}&queued_page_size=${QUEUED_PAGE_SIZE}&terminal_page=${terminalPage}&terminal_page_size=${TERMINAL_PAGE_SIZE}`),
  });
  const { data: host, refetch: refetchHost } = useQuery({
    queryKey: ['host'],
    queryFn: () => api<HostStatus>('/api/host/status'),
  });
  const queued = board?.queued || [];
  const running = board?.running || [];
  const terminal = board?.terminal || [];
  const queuedPageMeta = board?.queued_page;
  const runningPageMeta = board?.running_page;
  const terminalPageMeta = board?.terminal_page;
  const queuedTotal = queuedPageMeta?.total ?? queued.length;
  const runningTotal = runningPageMeta?.total ?? running.length;
  const terminalTotal = terminalPageMeta?.total ?? terminal.length;
  useEffect(() => {
    if (runningPageMeta?.page && runningPageMeta.page !== runningPage) setRunningPage(runningPageMeta.page);
  }, [runningPageMeta?.page, runningPage]);
  useEffect(() => {
    if (queuedPageMeta?.page && queuedPageMeta.page !== queuedPage) setQueuedPage(queuedPageMeta.page);
  }, [queuedPageMeta?.page, queuedPage]);
  useEffect(() => {
    if (terminalPageMeta?.page && terminalPageMeta.page !== terminalPage) setTerminalPage(terminalPageMeta.page);
  }, [terminalPageMeta?.page, terminalPage]);
  const rawStats = (board as (RunBoard & { stats?: RunStatsShape }) | undefined)?.stats;
  const stats: Required<RunStatsShape> = {
    completed_24h: rawStats?.completed_24h ?? 0,
    failed_24h: rawStats?.failed_24h ?? 0,
    avg_queue_wait_seconds: rawStats?.avg_queue_wait_seconds ?? 0,
    hourly_completed: rawStats?.hourly_completed?.length ? rawStats.hourly_completed : [0, 0, 0, 0, 0, 0, 0],
    hourly_labels: rawStats?.hourly_labels?.length ? rawStats.hourly_labels : ['', '', '', '', '', '', ''],
  };
  const hasActive = queuedTotal + runningTotal > 0;
  const now = useServerNow(board?.server_time || host?.server_time, hasActive);

  const cancel = async (id: string) => {
    setBusyRun(id);
    try {
      await api(`/api/runs/${id}/cancel`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.info('已取消排队 run');
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['runs'] }),
        qc.invalidateQueries({ queryKey: ['host'] }),
        qc.invalidateQueries({ queryKey: ['comments'] }),
        qc.invalidateQueries({ queryKey: ['requirement'] }),
        qc.invalidateQueries({ queryKey: ['summary'] }),
      ]);
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setBusyRun(null);
    }
  };

  const cap = host?.capacity;
  const usage = host?.usage;
  const slotsUsed = usage?.slots_used ?? 0;
  const capMax = cap?.max_concurrent ?? 1;
  const cpuUsed = slotsUsed * (cap?.cpu_quota ?? 1);
  const cpuMax = Math.max(1, capMax * (cap?.cpu_quota ?? 1));
  const memUsed = slotsUsed * (cap?.mem_per_sandbox_gb ?? 2);
  const memMax = Math.max(1, capMax * (cap?.mem_per_sandbox_gb ?? 2));
  const providerUsed = usage?.provider_inflight ?? 0;
  const providerMax = cap?.provider_max_concurrency ?? 8;
  const worker = host?.workers?.[0];
  const slotPct = Math.min(100, Math.round((slotsUsed / Math.max(1, capMax)) * 100));

  const hourly = stats?.hourly_completed?.length ? stats.hourly_completed : [0, 0, 0, 0, 0, 0, 0];
  const hourlyLabels = stats?.hourly_labels?.length ? stats.hourly_labels : ['', '', '', '', '', '', ''];
  const maxHour = Math.max(0, ...hourly);
  const chartMax = niceHourCeiling(maxHour);
  const chartTicks = [chartMax, chartMax / 2, 0];
  const completed24h = stats?.completed_24h ?? 0;
  const failed24h = stats?.failed_24h ?? 0;
  const avgWait = stats?.avg_queue_wait_seconds ?? 0;
  const providerInflightTotal = (host?.providers || []).reduce((n, p) => n + p.inflight, 0);
  const providerMaxTotal = (host?.providers || []).reduce((n, p) => n + p.max_concurrency, 0);
  const slotCells = Math.min(capMax, 20);

  return (
    <div className="view-runs">
      <div className="page-head">
        <div>
          <div className="eyebrow"><Icon name="runs" /> 运行中心 / 调度监控</div>
          <h1>运行队列</h1>
          <p>资源感知调度 · 单宿主沙箱池 · Provider permit · 实时 SSE 推送</p>
        </div>
        <div className="head-actions">
          {hasActive ? <span className="badge green"><span className="live-dot" /> SSE 实时</span> : <span className="badge slate">当前空闲</span>}
          <button
            type="button"
            className="btn"
            onClick={() => { void refetchBoard(); void refetchHost(); }}
            disabled={fetchingBoard}
          >
            <Icon name="refresh" />刷新
          </button>
        </div>
      </div>

      <div className="ops-hero">
        <div className="ops-card ops-overview">
          <div className="ops-title"><span>调度概览</span><span className="live"><span className="live-dot" />LIVE</span></div>
          <div className="ops-metrics">
            <div className="ops-metric"><b className="up">{running.length}</b><span>运行中</span></div>
            <div className="ops-metric"><b className={queued.length ? 'wait' : ''}>{queued.length}</b><span>排队中</span></div>
            <div className="ops-metric"><b>{avgWait ? `${avgWait.toFixed(1)}s` : '0.0s'}</b><span>平均等待</span></div>
            <div className="ops-metric"><b>{completed24h}</b><span>24h 完成</span></div>
          </div>
          <div className="ops-foot">
            <span>策略 <code>FIFO + requester 轮转公平</code></span>
            <span className="mono">per-user {cap?.per_user_limit ?? 3} · 超时 30m</span>
          </div>
        </div>

        <div className="ops-card">
          <div className="ops-title"><span>沙箱槽位占用</span><span className="mono">{host?.host_id || 'default'}</span></div>
          <div className="ops-center">
            <div className="ops-ring" style={{ background: `conic-gradient(var(--primary) ${slotPct}%, var(--panel-3) 0)` }}>
              <div className="ops-ring-val">{slotsUsed}/{capMax}<small>SLOTS</small></div>
            </div>
            <div className="ring-legend">
              <div><span className="ring-dot" />已占用 <b>{slotsUsed}</b></div>
              <div><span className="ring-dot idle" />空闲 <b>{Math.max(0, capMax - slotsUsed)}</b></div>
              <div>物理槽 {cap?.physical_slots ?? 1} × overcommit {cap?.overcommit ?? 2}</div>
            </div>
          </div>
        </div>

        <div className="ops-card">
          <div className="ops-title"><span>运行趋势 · 近 7 小时</span><span className="mono">runs / h · 单位:次</span></div>
          <div className="spark-plot">
            <div className="spark-axis" aria-hidden="true">
              {chartTicks.map((tick) => <span key={tick}>{Number.isInteger(tick) ? tick : tick.toFixed(1)}</span>)}
            </div>
            <div className="spark-main">
              <div className="spark-guides" aria-hidden="true"><span /><span /><span /></div>
              <div
                className="spark-bars"
                role="img"
                aria-label={`近 7 小时完成次数(刻度 0-${chartMax}):${hourly.map((v, i) => `${hourlyLabels[i] || i} 时 ${v} 次`).join('，')}`}
              >
                {hourly.map((v, i) => {
                  const barHeight = v > 0 ? Math.max(4, Math.round((v / chartMax) * 64)) : 3;
                  const cls = v === 0 ? 'dim' : v === maxHour ? 'hot' : '';
                  return (
                    <span className="spark-col" key={i} title={`${hourlyLabels[i] || ''} · ${v} 次`}>
                      <em className={v === 0 ? 'dim' : ''}>{v}</em>
                      <span className={`spark-bar ${cls}`} style={{ height: `${barHeight}px` }} />
                    </span>
                  );
                })}
              </div>
              <div className="spark-labels">
                {hourlyLabels.map((l, i) => <span key={i}>{l}</span>)}
              </div>
            </div>
          </div>
        </div>
      </div>

      <div className="runs-layout">
        <div className="runs-main">
          <section className="panel runs-panel">
            <div className="panel-head">
              <div>
                <h2>运行中 <span className="badge blue" style={{ marginLeft: 4 }}>{runningTotal}</span></h2>
                <p>真实阶段与沙箱步骤实时更新，点击 Run 查看完整 run_step 与输出</p>
              </div>
              <span className="badge slate">自动刷新 · SSE</span>
            </div>
            {isLoading ? (
              <Empty small>加载中...</Empty>
            ) : running.length === 0 ? (
              <Empty small>当前没有运行中的 run。</Empty>
            ) : (
              running.map((r) => {
                const phaseIndex = Math.max(0, RUN_PHASES.findIndex((p) => p.key === r.phase));
                const overall = Math.max(8, Math.min(100, Math.round((r.step_index / Math.max(1, r.step_total)) * 100)));
                return (
                  <div className="run-card" key={r.id}>
                    <div className="run-top">
                      <span className="run-led pulse" />
                      <Link className="run-id" to={`/runs/${r.id}`}>{r.id}</Link>
                      <span className="run-kind">{RUN_KIND_LABEL[r.kind] || r.kind}</span>
                      <span className="run-assistant">{r.assistant.name}</span>
                      <div className="run-top-right">
                        <span className="mono">{durationBetween(r.started_at || r.created_at, undefined, now)}</span>
                        <Link className="btn small ghost" to={`/runs/${r.id}`}>查看</Link>
                        {r.can_cancel ? (
                          <button type="button" className="btn small ghost" onClick={() => cancel(r.id)} disabled={busyRun === r.id}>
                            {busyRun === r.id ? '取消中...' : '取消'}
                          </button>
                        ) : null}
                      </div>
                    </div>
                    <div className="run-target">
                      <RunSubjectLink run={r} />
                      {r.repository_name ? <span className="repo mono">{r.repository_name}</span> : null}
                    </div>
                    <div className="run-phases">
                      {RUN_PHASES.map((p, i) => {
                        const cls = i < phaseIndex ? 'done' : i === phaseIndex ? 'current' : '';
                        return (
                          <div className={`run-phase ${cls}`} key={p.key}>
                            <div className="run-phase-bar">
                              {i === phaseIndex ? <i style={{ width: `${overall}%` }} /> : <i />}
                            </div>
                            <span>{p.label}</span>
                          </div>
                        );
                      })}
                    </div>
                    <div className="run-step-line">
                      <span>步 <b>{r.step_index} / {r.step_total}</b> · <b>{r.latest_step || RUN_PHASE_LABEL[r.phase] || r.phase}</b></span>
                      <span className="mono">{r.mode === 'fix_findings' ? 'fix_findings · ' : ''}{RUN_KIND_LABEL[r.kind] || r.kind}</span>
                    </div>
                    <div className="run-meta-row">
                      {r.needs_sandbox ? (
                        <span className={`run-chip ${host?.sandbox.mode === 'docker' ? 'ok' : 'warn'}`}>
                          <Icon name="check" /> sandbox · {host?.sandbox.mode || 'docker'}
                        </span>
                      ) : (
                        <span className="run-chip">无沙箱 · provider permit</span>
                      )}
                      {r.worker_id ? <span className="run-chip">{r.worker_id}</span> : null}
                      <span className="run-chip">step {r.step_index}/{r.step_total}</span>
                      <span className="run-chip">requester {r.requester}</span>
                    </div>
                  </div>
                );
              })
            )}
            <Pager compact page={runningPageMeta?.page ?? runningPage} totalPages={runningPageMeta?.total_pages ?? 1} total={runningTotal} pageSize={runningPageMeta?.page_size ?? RUNNING_PAGE_SIZE} unit="条运行" onChange={setRunningPage} />
          </section>

          <section className="panel runs-panel">
            <div className="panel-head">
              <div>
                <h2>排队中 <span className="badge amber" style={{ marginLeft: 4 }}>{queuedTotal}</span></h2>
                <p>位次由调度查询实时计算，不写入数据库；按 requester 轮转避免单一用户饿死其他人</p>
              </div>
              <span className="badge slate">等待原因由服务端返回</span>
            </div>
            {queued.length === 0 ? (
              <Empty small>当前没有排队中的 run。</Empty>
            ) : (
              queued.map((r, idx) => (
                <div className="queue-item" key={r.id}>
                  <div className="queue-pos">#{r.queue_position || idx + 1}</div>
                  <div className="queue-main">
                    <div className="queue-title">
                      <Link className="run-link" to={`/runs/${r.id}`}>{r.subject?.title || r.id}</Link>
                      {r.repository_name ? <span className="repo mono">{r.repository_name}</span> : null}
                    </div>
                    <div className="queue-meta">
                      <span>{r.assistant.name} · {RUN_KIND_LABEL[r.kind] || r.kind}</span>
                      <span>请求人 <b style={{ color: 'var(--text-2)', fontWeight: 600 }}>{r.requester}</b></span>
                      <span className="mono">入队 {fmtTime(r.queued_at || r.created_at)}</span>
                      <span className="mono">已等待 {durationBetween(r.queued_at || r.created_at, undefined, now)}</span>
                    </div>
                  </div>
                  <div className="queue-side">
                    <span className="badge amber">{WAIT_REASON_LABEL[r.wait_reason || ''] || '等待资源'}</span>
                    {r.can_cancel ? (
                      <button type="button" className="btn small ghost" onClick={() => cancel(r.id)} disabled={busyRun === r.id}>
                        {busyRun === r.id ? '取消中...' : '取消排队'}
                      </button>
                    ) : null}
                    <Link className="btn small ghost" to={`/runs/${r.id}`}>查看</Link>
                  </div>
                </div>
              ))
            )}
            <div className="queue-note">
              <span>四类等待原因：<code>user_quota</code> · <code>sandbox_slot</code> · <code>provider_semaphore</code> · <code>worker_busy</code></span>
              <span className="mono">当前阻塞：{queued[0]?.wait_reason || '-'}</span>
            </div>
            <Pager compact page={queuedPageMeta?.page ?? queuedPage} totalPages={queuedPageMeta?.total_pages ?? 1} total={queuedTotal} pageSize={queuedPageMeta?.page_size ?? QUEUED_PAGE_SIZE} unit="条排队" onChange={setQueuedPage} />
          </section>

          <section className="panel runs-panel">
            <div className="panel-head">
              <div>
                <h2>最近结束</h2>
                <p>点击「查看日志」直接打开执行轨迹、步骤输出与失败原因</p>
              </div>
              <span className="badge slate">共 {terminalTotal} 条 · 24h 完成 {completed24h} · 失败 {failed24h}</span>
            </div>
            {terminal.length === 0 ? (
              <Empty small>暂无已结束的 run。</Empty>
            ) : (
              <div className="run-terminal-wrap">
                <table className="run-table run-terminal-table">
                  <thead>
                    <tr><th>RUN</th><th>助手 / 类型</th><th>目标</th><th>结果与诊断</th><th>耗时</th><th>结束</th><th className="align-right">操作</th></tr>
                  </thead>
                  <tbody>
                    {terminal.map((r) => {
                      const statusCls = r.status === 'succeeded' ? 'ok' : r.status === 'failed' ? 'fail' : 'cancel';
                      const statusText = r.status === 'succeeded' ? '成功' : r.status === 'failed' ? '失败' : '已取消';
                      return (
                        <tr key={r.id} className={r.status === 'failed' ? 'is-failed' : ''}>
                          <td className="mono"><Link className="run-id-link" to={`/runs/${r.id}`}>{r.id}</Link></td>
                          <td>
                            <div className="run-terminal-assistant">
                              <span>{r.assistant.name}</span>
                              <span className="muted">{RUN_KIND_LABEL[r.kind] || r.kind}{r.mode && r.mode !== 'normal' ? ` · ${r.mode}` : ''}</span>
                            </div>
                          </td>
                          <td><RunSubjectLink run={r} /></td>
                          <td>
                            <div className="run-terminal-result">
                              <div className="run-terminal-status-line">
                                <span className={`status-pill ${statusCls}`}>{r.status === 'succeeded' ? '✓' : r.status === 'failed' ? '✗' : '—'} {statusText}</span>
                                {r.failed_phase ? <span className="run-phase-tag">{r.failed_phase}</span> : null}
                              </div>
                              {r.status === 'failed' && r.error ? (
                                <span className="run-terminal-error" title={r.error}>{r.error}</span>
                              ) : (
                                <span className="run-terminal-latest">{r.latest_step || (r.status === 'succeeded' ? '执行完成' : '-')}</span>
                              )}
                            </div>
                          </td>
                          <td className="mono">{r.duration_ms != null ? fmtDuration(r.duration_ms) : '-'}</td>
                          <td className="mono">{fmtTime(r.ended_at)}</td>
                          <td>
                            <div className="run-terminal-actions">
                              <button type="button" className="btn small" onClick={() => setLogRunId(r.id)}>查看日志</button>
                              <Link className="btn small ghost" to={`/runs/${r.id}`}>详情</Link>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
            <Pager compact page={terminalPageMeta?.page ?? terminalPage} totalPages={terminalPageMeta?.total_pages ?? 1} total={terminalTotal} pageSize={terminalPageMeta?.page_size ?? TERMINAL_PAGE_SIZE} unit="条运行" onChange={setTerminalPage} />
          </section>
        </div>

        <aside className="rail">
          {host ? (
            <div className="panel rail-card">
              <div className="server-head">
                <Icon name="runs" />
                <span className="server-name">目标服务器</span>
                <span className="online-pill"><i />{host.online ? '在线' : '失联'}</span>
              </div>
              <div className="server-sub mono">
                {host.name} · {worker?.id || 'worker'} · {cap?.cpu_cores ?? 0}C / {cap?.mem_gb ?? 0}GB
              </div>
              <CapRow label="CPU（含超卖）" value={`${cpuUsed.toFixed(1)} / ${cpuMax} cores`} ratio={cpuUsed / cpuMax} />
              <CapRow label="内存（含超卖）" value={`${memUsed.toFixed(1)} / ${memMax} GiB`} ratio={memUsed / memMax} tone="cyan" />
              <CapRow label="工作区卷" value={`${usage?.workspace_disk_used_gb?.toFixed(1) ?? '0'} / ${usage?.workspace_disk_total_gb ?? 0} GiB`} ratio={(usage?.workspace_disk_used_gb ?? 0) / Math.max(1, usage?.workspace_disk_total_gb ?? 1)} tone="green" />
              <CapRow label="沙箱槽位" value={`${slotsUsed} / ${capMax}`} ratio={slotsUsed / Math.max(1, capMax)} />
              <div className="cap-row" style={{ marginTop: 12, paddingTop: 10, borderTop: '1px dashed var(--border)' }}>
                <span style={{ color: 'var(--muted)', fontSize: 10.5 }}>
                  容量公式 <span className="mono">floor(min((CPU-{cap?.cpu_reserve ?? 2}), (Mem-{cap?.mem_reserve_gb ?? 6})/{cap?.mem_per_sandbox_gb ?? 2})) × {cap?.overcommit ?? 2}</span>
                </span>
              </div>
              {host.sandbox.fallback_reason ? (
                <div className="call-foot"><span style={{ color: 'var(--amber)' }}>沙箱未使用 Docker：{host.sandbox.fallback_reason}</span></div>
              ) : null}
            </div>
          ) : (
            <div className="panel rail-card"><Empty small>加载宿主状态中...</Empty></div>
          )}

          <div className="panel rail-card">
            <h3><Icon name="spark" />Provider 并发</h3>
            {host?.providers?.length ? host.providers.map((p) => (
              <CapRow
                key={p.id}
                label={p.name}
                value={`${p.inflight} / ${p.max_concurrency}`}
                ratio={p.inflight / Math.max(1, p.max_concurrency)}
                tone={p.id === 'deepseek' ? '' : p.id === 'openai' ? 'green' : 'amber'}
              />
            )) : (
              <CapRow label="Provider" value={`${providerUsed} / ${providerMax}`} ratio={providerUsed / Math.max(1, providerMax)} />
            )}
            <div className="call-foot"><span>permit 在 claim 前获取，run 终态释放</span><span className="mono">{providerInflightTotal} / {providerMaxTotal || providerMax}</span></div>
          </div>

          {host ? (
            <div className="panel rail-card">
              <h3><Icon name="repo" />沙箱池</h3>
              <div className="slot-grid" aria-label={`${capMax} 个槽位，${slotsUsed} 个占用`}>
                {Array.from({ length: slotCells }, (_, i) => (
                  <span className={`slot-cell ${i < slotsUsed ? 'on' : ''}`} key={i}>{i + 1}</span>
                ))}
              </div>
              <div className="kv">
                <div className="kv-row"><span>运行时</span><span className={`badge ${host.sandbox.mode === 'docker' ? 'green' : 'amber'}`}>{host.sandbox.mode === 'docker' ? 'Docker 容器' : 'Process 兜底'}</span></div>
                <div className="kv-row"><span>镜像</span><span className="mono" style={{ fontSize: 10.5 }}>{host.sandbox.image}</span></div>
                <div className="kv-row"><span>运行时版本</span><span className="mono" style={{ fontSize: 10.5 }}>{host.sandbox.runtime_version || host.sandbox.mode || '-'}</span></div>
                <div className="kv-row"><span>租约 TTL</span><span className="mono">2m · 30s 续租</span></div>
                <div className="kv-row"><span>孤儿清理</span><span className="badge slate">启动对账 + janitor</span></div>
              </div>
            </div>
          ) : null}
        </aside>
      </div>
      <RunLogDrawer runId={logRunId} onClose={() => setLogRunId(null)} />
    </div>
  );
}

export function RunDetailPage() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const { data: run, isLoading, error } = useQuery({
    queryKey: ['run', id],
    queryFn: () => api<Run>(`/api/runs/${id}`),
    enabled: !!id,
  });
  const cancel = async () => {
    try {
      await api(`/api/runs/${id}/cancel`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.info('已发送取消请求');
      await qc.invalidateQueries({ queryKey: ['run', id] });
      await qc.invalidateQueries({ queryKey: ['runs'] });
    } catch (err) {
      toast.error(errorText(err));
    }
  };
  if (isLoading) return <div className="run-detail-page"><div className="card empty">加载 run 详情中...</div></div>;
  if (error || !run) {
    return (
      <div className="run-detail-page">
        <div className="card empty">
          未找到 run。<Link to="/runs">返回运行队列</Link>
        </div>
      </div>
    );
  }
  return (
    <div className="run-detail-page">
      <div className="back-row"><Link className="back-link" to="/runs">&lt;- 运行队列</Link></div>

      <section className="panel run-detail-hero">
        <div className="run-detail-title-row">
          <div className="run-detail-mark" aria-hidden="true"><Icon name="runs" /></div>
          <div className="run-detail-heading">
            <div className="run-detail-kicker">RUN EXECUTION · <span className="mono">{run.id}</span></div>
            <h1>{run.subject?.title || `Run ${run.id}`}</h1>
            <div className="run-detail-byline">
              <span>{run.assistant.name}</span>
              <span className="dot" />
              <span>{RUN_KIND_LABEL[run.kind] || run.kind}</span>
              {run.mode && run.mode !== 'normal' ? <><span className="dot" /><span className="mono">{run.mode}</span></> : null}
              <span className="dot" />
              <span>由 <b>{run.requester}</b> 发起</span>
            </div>
          </div>
          <div className="run-detail-actions">
            <RunStatusBadge status={run.status} />
            {run.can_cancel ? <button type="button" className="btn small danger-ghost" onClick={cancel}>取消 run</button> : null}
          </div>
        </div>

        <div className="run-detail-facts">
          <div className="run-fact">
            <span className="run-fact-label">目标</span>
            <div className="run-fact-value"><RunSubjectLink run={run} />{run.repository_name ? <span className="repo mono">{run.repository_name}</span> : null}</div>
          </div>
          <div className="run-fact">
            <span className="run-fact-label">阶段 / 进度</span>
            <div className="run-fact-value"><b>{RUN_PHASE_LABEL[run.phase] || run.phase}</b><span className="mono run-fact-mono">{run.step_index}/{run.step_total}</span></div>
          </div>
          <div className="run-fact">
            <span className="run-fact-label">耗时</span>
            <div className="run-fact-value mono">{run.duration_ms != null ? fmtDuration(run.duration_ms) : run.started_at ? '运行中…' : '-'}</div>
          </div>
          {run.test_timeout_sec ? (
            <div className="run-fact">
              <span className="run-fact-label">测试超时</span>
              <div className="run-fact-value">
                <b>{fmtTimeoutSec(run.test_timeout_sec)}</b>
                {run.test_timeout_source ? <span className="run-fact-mono">{timeoutSourceLabel(run.test_timeout_source)}</span> : null}
                {run.test_command ? <code className="run-test-command" title={run.test_command}>{run.test_command}</code> : null}
              </div>
            </div>
          ) : null}
          <div className="run-fact">
            <span className="run-fact-label">Worker</span>
            <div className="run-fact-value mono">{run.worker_id || '-'}</div>
          </div>
          <div className="run-fact">
            <span className="run-fact-label">时间线</span>
            <div className="run-fact-value run-fact-time">
              <span>创建 <b>{fmtDateTime(run.created_at)}</b></span>
              {run.started_at ? <span>开始 <b>{fmtDateTime(run.started_at)}</b></span> : null}
              {run.ended_at ? <span>结束 <b>{fmtDateTime(run.ended_at)}</b></span> : null}
            </div>
          </div>
          {run.pull_request_id ? (
            <div className="run-fact">
              <span className="run-fact-label">关联 PR</span>
              <div className="run-fact-value"><Link className="run-link" to={`/pulls/${run.pull_request_id}`}>查看关联 PR →</Link></div>
            </div>
          ) : null}
        </div>
      </section>

      <RunFailureAlert run={run} />

      <section className="panel run-log-card">
        <div className="run-log-card-head">
          <div>
            <h2><Icon name="runs" />执行日志</h2>
            <p>阶段步骤、测试输出与 Agent 工具调用轨迹</p>
          </div>
          <span className="badge slate mono">{run.steps?.length || 0} 条记录</span>
        </div>
        <RunLogPanel key={run.id} run={run} />
      </section>

      {run.finding_ids && run.finding_ids.length > 0 ? (
        <div className="hint-banner">本次 run 关联 findings：{run.finding_ids.join(', ')}</div>
      ) : null}
    </div>
  );
}
