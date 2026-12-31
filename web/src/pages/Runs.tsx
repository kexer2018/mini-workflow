import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api, errorText, uidempotencyKey } from '../api';
import type { HostStatus, Run, RunBoard } from '../types';
import {
  Badge,
  Empty,
  PageHead,
  RUN_KIND_LABEL,
  RUN_PHASE_LABEL,
  WAIT_REASON_LABEL,
  fmtDateTime,
  fmtDuration,
  fmtTime,
  toast,
} from '../ui';

function runStatusBadge(status: string) {
  if (status === 'succeeded') return <Badge color="green">成功</Badge>;
  if (status === 'failed') return <Badge color="red">失败</Badge>;
  if (status === 'cancelled') return <Badge color="slate">已取消</Badge>;
  if (status === 'running') return <Badge color="blue">运行中</Badge>;
  return <Badge color="amber">排队中</Badge>;
}

function durationBetween(start?: string, end?: string, nowMs?: number): string {
  if (!start) return '-';
  const s = new Date(start).getTime();
  if (Number.isNaN(s)) return '-';
  const e = end ? new Date(end).getTime() : nowMs ?? Date.now();
  return fmtDuration(Math.max(0, e - s));
}

function RunId({ run }: { run: Run }) {
  return (
    <>
      <Link className="run-link mono" to={`/runs/${run.id}`}>{run.id}</Link>
      {run.mode === 'fix_findings' ? <> <Badge color="amber">fix</Badge></> : null}
    </>
  );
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

function Metric({
  label,
  value,
  sub,
  ratio,
  tone,
}: {
  label: string;
  value: string;
  sub?: string;
  ratio: number;
  tone?: 'red' | 'green' | '';
}) {
  const clamped = Math.max(0, Math.min(1, ratio));
  return (
    <div className="metric">
      <div className="metric-top">
        <span className="metric-label">{label}</span>
        <span className={`metric-val ${tone || ''}`}>{value}</span>
      </div>
      <div className="metric-bar">
        <span className={tone || ''} style={{ transform: `scaleX(${clamped.toFixed(3)})` }} />
      </div>
      {sub ? <div className="metric-sub">{sub}</div> : null}
    </div>
  );
}

export function RunsPage() {
  const qc = useQueryClient();
  const [busyRun, setBusyRun] = useState<string | null>(null);
  const { data: board, isLoading } = useQuery({
    queryKey: ['runs'],
    queryFn: () => api<RunBoard>('/api/runs?view=board&terminal_limit=8'),
  });
  const { data: host } = useQuery({
    queryKey: ['host'],
    queryFn: () => api<HostStatus>('/api/host/status'),
  });
  const queued = board?.queued || [];
  const running = board?.running || [];
  const terminal = board?.terminal || [];
  const hasActive = queued.length + running.length > 0;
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
  const cpuMax = capMax * (cap?.cpu_quota ?? 1);
  const memUsed = slotsUsed * (cap?.mem_per_sandbox_gb ?? 2);
  const memMax = capMax * (cap?.mem_per_sandbox_gb ?? 2);
  const providerUsed = usage?.provider_inflight ?? 0;
  const providerMax = cap?.provider_max_concurrency ?? 8;
  const worker = host?.workers?.[0];

  return (
    <>
      <PageHead
        title="运行队列"
        actions={
          <>
            <Badge color={queued.length ? 'amber' : 'slate'}>排队中 {queued.length}</Badge>
            <Badge color={running.length ? 'blue' : 'slate'}>运行中 {running.length}</Badge>
          </>
        }
      />

      {host ? (
        <div className="card host-card">
          <div className="card-head">
            <div>
              <h2>目标服务器 · {host.name}</h2>
            </div>
            <div className="head-actions">
              <Badge color="slate">单机部署</Badge>
              <Badge color={host.online ? 'green' : 'red'}>
                {worker?.id || 'worker'} {host.online ? '在线' : '失联'} · 心跳 {host.heartbeat_age_seconds}s 前
              </Badge>
            </div>
          </div>
          <div className="host-grid">
            <Metric
              label="沙箱槽位"
              value={`${slotsUsed} / ${capMax}`}
              ratio={slotsUsed / Math.max(1, capMax)}
              tone={slotsUsed >= capMax ? 'red' : 'green'}
            />
            <Metric
              label="CPU"
              value={`${cpuUsed.toFixed(1)} / ${cpuMax} 核`}
              ratio={cpuUsed / Math.max(1, cpuMax)}
            />
            <Metric
              label="内存"
              value={`${memUsed.toFixed(1)} / ${memMax} GiB`}
              ratio={memUsed / Math.max(1, memMax)}
            />
            <Metric
              label="模型并发"
              value={`${providerUsed} / ${providerMax}`}
              ratio={providerUsed / Math.max(1, providerMax)}
            />
          </div>
          <div className="host-facts">
            <span>并发上限 <b>{capMax}</b></span>
            <span>每用户并发上限 {cap?.per_user_limit ?? 3}</span>
            <span>工作区卷 {usage?.workspace_disk_used_gb?.toFixed(1) ?? '0'} / {usage?.workspace_disk_total_gb ?? 100} GiB</span>
            <span>镜像 <code className="mono">{host.sandbox.image}</code></span>
            {host.providers?.map((p) => (
              <span key={p.id}>provider {p.name}: {p.inflight}/{p.max_concurrency}</span>
            ))}
          </div>
        </div>
      ) : (
        <div className="card task-section"><Empty small>加载宿主状态中...</Empty></div>
      )}

      <div className="card section">
        <div className="card-head">
          <div>
            <h2>排队中</h2>
          </div>
          <Badge color={queued.length ? 'amber' : 'slate'}>排队中 {queued.length}</Badge>
        </div>
        {isLoading ? (
          <Empty small>加载中...</Empty>
        ) : queued.length === 0 ? (
          <Empty small>当前没有排队中的 run。</Empty>
        ) : (
          <div className="table-wrap">
            <table className="run-table">
              <thead>
                <tr>
                  <th>位次</th>
                  <th>Run</th>
                  <th>助手 / 类型</th>
                  <th>目标</th>
                  <th>请求人</th>
                  <th>等待原因</th>
                  <th>入队</th>
                  <th>已等待</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {queued.map((r, idx) => (
                  <tr key={r.id}>
                    <td className="mono">#{r.queue_position || idx + 1}</td>
                    <td><RunId run={r} /></td>
                    <td>
                      {r.assistant.name}
                      <div className="muted small">{RUN_KIND_LABEL[r.kind] || r.kind}</div>
                    </td>
                    <td><RunSubjectLink run={r} /></td>
                    <td>{r.requester}</td>
                    <td><Badge color="amber">{WAIT_REASON_LABEL[r.wait_reason || ''] || '等待资源'}</Badge></td>
                    <td className="mono small">{fmtTime(r.queued_at || r.created_at)}</td>
                    <td className="mono">{durationBetween(r.queued_at || r.created_at, undefined, now)}</td>
                    <td>
                      {r.can_cancel ? (
                        <button type="button" className="btn small danger-ghost" onClick={() => cancel(r.id)} disabled={busyRun === r.id}>
                          {busyRun === r.id ? '取消中...' : '取消排队'}
                        </button>
                      ) : (
                        '-'
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card section">
        <div className="card-head">
          <div>
            <h2>运行中</h2>
          </div>
          <Badge color={running.length ? 'blue' : 'slate'}>运行中 {running.length}</Badge>
        </div>
        {running.length === 0 ? (
          <Empty small>当前没有运行中的 run。</Empty>
        ) : (
          <div className="table-wrap">
            <table className="run-table">
              <thead>
                <tr>
                  <th>Run</th>
                  <th>助手 / 类型</th>
                  <th>目标</th>
                  <th>阶段 / 进度</th>
                  <th>沙箱槽位</th>
                  <th>Worker</th>
                  <th>已运行</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {running.map((r) => (
                  <tr key={r.id}>
                    <td><RunId run={r} /></td>
                    <td>
                      {r.assistant.name}
                      <div className="muted small">{RUN_KIND_LABEL[r.kind] || r.kind}</div>
                    </td>
                    <td><RunSubjectLink run={r} /></td>
                    <td>
                      <div className="run-progress">
                        <Badge color={r.phase === 'publish' ? 'amber' : 'blue'}>{RUN_PHASE_LABEL[r.phase] || r.phase}</Badge>
                        <span className="mono">步 {r.step_index}/{r.step_total}</span>
                      </div>
                      {r.latest_step ? <div className="muted small run-latest-step">{r.latest_step}</div> : null}
                    </td>
                    <td>{r.needs_sandbox ? <Badge color="amber">占用槽位</Badge> : <Badge color="slate">不占槽位</Badge>}</td>
                    <td className="mono">{r.worker_id || '-'}</td>
                    <td className="mono">{durationBetween(r.started_at, undefined, now)}</td>
                    <td><Link className="btn small" to={`/runs/${r.id}`}>查看</Link></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card section">
        <div className="card-head">
          <div>
            <h2>最近结束</h2>
          </div>
          <Badge color="slate">最近结束 {terminal.length}</Badge>
        </div>
        {terminal.length === 0 ? (
          <Empty small>暂无已结束的 run。</Empty>
        ) : (
          <div className="table-wrap">
            <table className="run-table">
              <thead>
                <tr>
                  <th>Run</th>
                  <th>助手 / 类型</th>
                  <th>目标</th>
                  <th>状态</th>
                  <th>耗时</th>
                  <th>结束</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {terminal.map((r) => (
                  <tr key={r.id}>
                    <td><RunId run={r} /></td>
                    <td>
                      {r.assistant.name}
                      <div className="muted small">{RUN_KIND_LABEL[r.kind] || r.kind}</div>
                    </td>
                    <td><RunSubjectLink run={r} /></td>
                    <td>{runStatusBadge(r.status)}</td>
                    <td className="mono">{r.duration_ms != null ? fmtDuration(r.duration_ms) : '-'}</td>
                    <td className="mono small">{fmtDateTime(r.ended_at)}</td>
                    <td><Link className="btn small ghost" to={`/runs/${r.id}`}>查看</Link></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </>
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
  if (isLoading) return <div className="card empty">加载 run 详情中...</div>;
  if (error || !run) {
    return (
      <div className="card empty">
        未找到 run。<Link to="/runs">返回运行队列</Link>
      </div>
    );
  }
  return (
    <>
      <div className="back-row"><Link className="back-link" to="/runs">&lt;- 运行队列</Link></div>
      <div className="card">
        <div className="card-head">
          <div>
            <h2>Run {run.id}</h2>
            <p className="sub">{run.assistant.name} · {RUN_KIND_LABEL[run.kind] || run.kind} · {run.requester}</p>
          </div>
          <div className="head-actions">
            {runStatusBadge(run.status)}
            {run.can_cancel ? <button type="button" className="btn small danger-ghost" onClick={cancel}>取消 run</button> : null}
          </div>
        </div>
        {run.error ? <div className="banner amber">{run.error}</div> : null}
        <div className="host-facts">
          <span>目标 <RunSubjectLink run={run} /></span>
          <span>阶段 <b>{RUN_PHASE_LABEL[run.phase] || run.phase}</b></span>
          <span>进度 <b className="mono">{run.step_index}/{run.step_total}</b></span>
          <span>Worker <code className="mono">{run.worker_id || '-'}</code></span>
          <span>创建 {fmtDateTime(run.created_at)}</span>
          {run.started_at ? <span>开始 {fmtDateTime(run.started_at)}</span> : null}
          {run.ended_at ? <span>结束 {fmtDateTime(run.ended_at)}</span> : null}
          {run.duration_ms != null ? <span>耗时 {fmtDuration(run.duration_ms)}</span> : null}
          {run.pull_request_id ? <Link className="run-link" to={`/pulls/${run.pull_request_id}`}>查看关联 PR</Link> : null}
        </div>
        <div className="run-steps run-steps-detail" style={{ marginTop: 16 }}>
          {(run.steps || []).map((s) => (
            <div className={`run-step ${s.state}`} key={s.seq} style={{ padding: '7px 0' }}>
              <span className="step-bullet">{s.state === 'done' ? '✓' : s.state === 'active' ? '▸' : '·'}</span>
              <span className="mono muted">#{s.seq}</span>
              <span>{s.label}</span>
              {s.state === 'active' ? <span className="spinner small" style={{ marginLeft: 6 }} /> : null}
            </div>
          ))}
        </div>
        {run.finding_ids && run.finding_ids.length > 0 ? (
          <div className="hint-banner">本次 run 关联 findings:{run.finding_ids.join(', ')}</div>
        ) : null}
      </div>
    </>
  );
}
