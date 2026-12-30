import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api, errorText, uidempotencyKey } from '../api';
import type { Check, Comment, DiffFile, DiffLine, Finding, Gate, PullRequest } from '../types';
import { CommentItem } from '../CommentView';
import {
  Badge,
  Empty,
  Markdown,
  Modal,
  PageHead,
  SEVERITY_META,
  VERDICT_LABEL,
  fmtDateTime,
  shortSha,
  toast,
} from '../ui';

type PullsResponse = { items: PullRequest[] };
type CommentsResponse = { items: Comment[] };

function pullStateInfo(state: string): [string, string] {
  if (state === 'merged') return ['已合并', 'green'];
  if (state === 'closed') return ['已关闭', 'slate'];
  return ['open', 'blue'];
}

function checkChip(c: Check) {
  if (c.status !== 'completed') return <Badge color="amber">运行中</Badge>;
  if (c.conclusion === 'success') return <Badge color="green">通过</Badge>;
  if (c.conclusion === 'cancelled') return <Badge color="slate">已取消</Badge>;
  if (c.conclusion === 'skipped') return <Badge color="slate">跳过</Badge>;
  if (c.conclusion === 'neutral') return <Badge color="slate">中性</Badge>;
  return <Badge color="red">失败</Badge>;
}

function checksMini(pr: PullRequest) {
  const checks = pr.checks || [];
  if (!checks.length) return <Badge color="slate">未配置 required checks</Badge>;
  return (
    <span style={{ display: 'inline-flex', gap: 4, flexWrap: 'wrap' }}>
      {checks.map((c) => {
        const color = c.status !== 'completed' ? 'amber' : c.conclusion === 'success' ? 'green' : 'red';
        const text = c.status !== 'completed' ? `${c.name} 运行中` : `${c.name} ${c.conclusion === 'success' ? '通过' : '失败'}`;
        return <Badge key={c.id} color={color}>{text}</Badge>;
      })}
    </span>
  );
}

// ---------------- list ----------------
export function PullsPage() {
  const { data, isLoading } = useQuery({
    queryKey: ['pulls'],
    queryFn: () => api<PullsResponse>('/api/pulls'),
  });
  const items = data?.items || [];
  return (
    <>
      <PageHead title="Pull Requests" sub="PR / review / check 来自本地投影表,合并门禁在服务端实时校验" />
      {isLoading ? (
        <div className="card empty">加载 Pull Requests 中...</div>
      ) : items.length === 0 ? (
        <div className="card"><Empty>还没有 PR。到需求页派发 @开发助手,或在仓库页从分支创建 PR。</Empty></div>
      ) : (
        <div className="card pr-list">
          {items.map((pr) => {
            const [sl, sc] = pullStateInfo(pr.state);
            return (
              <Link key={pr.id} className="pr-list-row" to={`/pulls/${pr.id}`}>
                <div className="pr-list-main">
                  <div className="pr-list-title">{pr.title} <span className="mono muted">#{pr.number}</span></div>
                  <div className="pr-list-meta">
                    <span>{pr.repository.name}</span> · <span className="mono">{pr.head_ref}</span> -&gt; <span className="mono">{pr.base_ref}</span> · 作者 {pr.author.name}{pr.author.is_bot ? ' (bot)' : ''} · {fmtDateTime(pr.created_at)}
                  </div>
                </div>
                <div className="pr-list-side">
                  <Badge color={sc}>{sl}</Badge>
                  {pr.review ? (
                    <>
                      <Badge color={VERDICT_LABEL[pr.review.verdict]?.[1] || 'slate'}>评审 {VERDICT_LABEL[pr.review.verdict]?.[0] || pr.review.verdict}</Badge>
                      {pr.review.stale ? <Badge color="amber">stale</Badge> : null}
                    </>
                  ) : (
                    <Badge color="slate">未评审</Badge>
                  )}
                  {checksMini(pr)}
                </div>
              </Link>
            );
          })}
        </div>
      )}
    </>
  );
}

// ---------------- detail ----------------
export function PullDetailPage() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [collapsedFiles, setCollapsedFiles] = useState<Set<string>>(new Set());
  const [modal, setModal] = useState<'accept' | 'merge' | null>(null);
  const [protectedAck, setProtectedAck] = useState(false);
  const [modalError, setModalError] = useState('');
  const [busy, setBusy] = useState<string | null>(null);
  const [draft, setDraft] = useState('');
  const [mentionOpen, setMentionOpen] = useState(false);

  const { data: pr, isLoading, error } = useQuery({
    queryKey: ['pull', id],
    queryFn: () => api<PullRequest>(`/api/pulls/${id}`),
    enabled: !!id,
  });
  const { data: commentsData } = useQuery({
    queryKey: ['comments', 'pull', id],
    queryFn: () => api<CommentsResponse>(`/api/comments?scope_type=pull_request&scope_id=${encodeURIComponent(id)}`),
    enabled: !!id,
  });
  // Safety net for dropped SSE events while a review/diagnose/fix placeholder is active.
  const hasActiveStream = (commentsData?.items || []).some((c) => {
    const p = c.payload || {};
    const st = c.state || p.state || '';
    return p.type === 'stream' && (st === 'queued' || st === 'running');
  });
  useEffect(() => {
    if (!hasActiveStream) return;
    const timer = window.setInterval(() => {
      qc.invalidateQueries({ queryKey: ['comments'] });
      qc.invalidateQueries({ queryKey: ['pull', id] });
      qc.invalidateQueries({ queryKey: ['pulls'] });
      qc.invalidateQueries({ queryKey: ['requirement'] });
      qc.invalidateQueries({ queryKey: ['requirements'] });
      qc.invalidateQueries({ queryKey: ['runs'] });
      qc.invalidateQueries({ queryKey: ['summary'] });
    }, 2500);
    return () => window.clearInterval(timer);
  }, [hasActiveStream, qc, id]);

  const refresh = () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: ['pull', id] }),
      qc.invalidateQueries({ queryKey: ['pulls'] }),
      qc.invalidateQueries({ queryKey: ['comments', 'pull', id] }),
      qc.invalidateQueries({ queryKey: ['requirements'] }),
      qc.invalidateQueries({ queryKey: ['requirement'] }),
      qc.invalidateQueries({ queryKey: ['summary'] }),
      qc.invalidateQueries({ queryKey: ['runs'] }),
    ]);

  const action = async (key: string, fn: () => Promise<void>) => {
    setBusy(key);
    try {
      await fn();
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setBusy(null);
    }
  };

  const findings = pr?.findings || [];
  const latest = pr?.latest_review || null;
  const fresh = !!latest && !latest.stale;
  const selectable = useMemo(
    () => (fresh ? findings.filter((f) => f.status === 'open' && !!f.suggestion && f.review_result_id === latest?.id) : []),
    [findings, fresh, latest],
  );
  const validSelected = useMemo(() => new Set(Array.from(selected).filter((fid) => selectable.some((f) => f.id === fid))), [selected, selectable]);

  const toggleFile = (path: string) => {
    setCollapsedFiles((prev) => {
      const next = new Set(prev);
      if (next.has(path)) next.delete(path);
      else next.add(path);
      return next;
    });
  };
  const toggleAllFiles = () => {
    const files = pr?.diff?.files || [];
    const anyExpanded = files.some((f) => !collapsedFiles.has(f.path));
    setCollapsedFiles(anyExpanded ? new Set(files.map((f) => f.path)) : new Set());
  };
  const setFindingStatus = (fid: string, path: string) =>
    action(`finding-${fid}`, async () => {
      await api(`/api/findings/${fid}/${path}`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast[path === 'dismiss' ? 'success' : path === 'resolve' ? 'success' : 'info'](
        path === 'dismiss' ? '已忽略该审查意见' : path === 'resolve' ? '已标记为已解决' : '已重新打开审查意见',
      );
      await refresh();
    });
  const toggleSelect = (fid: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(fid)) next.delete(fid);
      else next.add(fid);
      return next;
    });
  const selectAll = () => setSelected(new Set(selectable.map((f) => f.id)));

  const quickComment = (body: string) =>
    action('quick-comment', async () => {
      await api('/api/comments', {
        method: 'POST',
        body: { scope_type: 'pull_request', scope_id: id, body_md: body },
        idempotencyKey: uidempotencyKey(),
      });
      await refresh();
    });

  const submitComment = async () => {
    const text = draft.trim();
    if (!text) {
      toast.warning('请输入评论内容');
      return;
    }
    setDraft('');
    setMentionOpen(false);
    try {
      await api('/api/comments', {
        method: 'POST',
        body: { scope_type: 'pull_request', scope_id: id, body_md: text },
        idempotencyKey: uidempotencyKey(),
      });
      await refresh();
    } catch (err) {
      setDraft(text);
      toast.error(errorText(err));
    }
  };

  const submitAccept = async () => {
    const ids = Array.from(validSelected);
    if (!ids.length) {
      setModalError('请至少选择 1 条带 suggestion 的 open finding');
      return;
    }
    setBusy('accept');
    setModalError('');
    try {
      await api(`/api/pulls/${id}/fix-findings`, { method: 'POST', body: { finding_ids: ids }, idempotencyKey: uidempotencyKey() });
      toast.info(`已交给开发助手修复 ${ids.length} 项建议(当前 PR 分支追加提交)`);
      setSelected(new Set());
      setModal(null);
      await refresh();
    } catch (err) {
      setModalError(errorText(err));
    } finally {
      setBusy(null);
    }
  };

  const submitMerge = async () => {
    setBusy('merge');
    setModalError('');
    try {
      await api(`/api/pulls/${id}/merge`, { method: 'POST', body: { protected_ack: protectedAck }, idempotencyKey: uidempotencyKey() });
      toast.success(`PR #${pr?.number} 已合并`);
      setModal(null);
      await refresh();
    } catch (err) {
      setModalError(errorText(err));
      await refresh();
    } finally {
      setBusy(null);
    }
  };

  const rerunChecks = () =>
    action('rerun', async () => {
      const res = await api<{ results: { ok: boolean; name: string }[] }>(`/api/pulls/${id}/checks/rerun`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      const ok = res.results.filter((r) => r.ok).length;
      toast.success(`已重跑 ${ok} 项失败检查`);
      await refresh();
    });

  const refreshPull = () =>
    action('refresh', async () => {
      await api(`/api/pulls/${id}/refresh`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.info('已刷新 PR 投影');
      await refresh();
    });

  if (isLoading) return <div className="card empty">加载 PR 详情中...</div>;
  if (error || !pr) {
    return (
      <div className="card empty">
        未找到 PR。<Link to="/pulls">返回 Pull Requests</Link>
      </div>
    );
  }
  const comments = commentsData?.items || [];
  const [stateLabel, stateColor] = pullStateInfo(pr.state);
  const gate: Gate | undefined = pr.gate;
  const files = pr.diff?.files || [];
  const diffPaths = new Set(files.map((f) => f.path));
  const orphanFindings = findings.filter((f) => !diffPaths.has(f.file));
  const checks = pr.checks || [];
  const required = pr.checks_block?.required || [];
  const inProgress = checks.some((c) => c.status !== 'completed');
  const failed = checks.filter((c) => c.status === 'completed' && c.conclusion !== 'success');
  const missingRequired = required.filter((name) => !checks.some((c) => c.name === name));
  const allRequiredOk = required.length > 0 && required.every((name) => checks.some((c) => c.name === name && c.status === 'completed' && c.conclusion === 'success'));
  const checksBadge =
    required.length === 0 ? (
      <Badge color="slate">未配置 required checks</Badge>
    ) : checks.length === 0 ? (
      <Badge color="amber">等待 CI 运行</Badge>
    ) : inProgress ? (
      <Badge color="amber">运行中</Badge>
    ) : allRequiredOk && failed.length === 0 ? (
      <Badge color="green">全部通过</Badge>
    ) : (
      <Badge color="red">有失败</Badge>
    );
  const blockingExceptAck = gate ? gate.rows.filter((r) => r.key !== 'protected_paths' && r.state !== 'ok') : [];
  const canOpenMerge = pr.state === 'open' && !!gate && blockingExceptAck.length === 0;
  const live = pr.latest_review;
  const reviewFresh = !!live && !live.stale;

  return (
    <>
      <div className="back-row"><Link className="back-link" to="/pulls">&lt;- Pull Requests</Link></div>
      <div className="card pr-head">
        <div className="pr-crumbs">
          <span>{pr.repository.full_name}</span><span>/</span><span className="mono">PR #{pr.number}</span>
          <Badge color={stateColor}>{stateLabel}</Badge>
          {pr.source === 'manual' ? <Badge color="slate">manual</Badge> : <Badge color="violet">agent</Badge>}
        </div>
        <h1>{pr.title}</h1>
        <div className="pr-meta-row">
          <span className="mono">{pr.head_ref}</span> -&gt; <span className="mono">{pr.base_ref}</span>
          <span className="kv-inline">head <code className="mono">{shortSha(pr.head_sha)}</code></span>
          <span>作者 {pr.author.name}{pr.author.is_bot ? ' (bot)' : ''}</span>
          {pr.task ? (
            <span>关联任务 <Link to={`/requirements/${pr.task.requirement_id}`}>{pr.task.title}</Link></span>
          ) : null}
          <span className="muted">创建于 {fmtDateTime(pr.created_at)}</span>
        </div>
        {pr.state === 'merged' ? (
          <div className="banner green">
            已由 {pr.merged_by || 'kexer'} 合并到 <code>{pr.base_ref}</code> · merge commit <code className="mono">{shortSha(pr.merge_commit_sha)}</code> · 关联 Issue 已显式关闭(CloseIssue)
          </div>
        ) : null}
        {pr.state === 'closed' ? <div className="banner slate">PR 已关闭(未合并)。</div> : null}
        {pr.state === 'open' && pr.protected_hits?.length ? (
          <div className="banner amber">命中受保护路径:{pr.protected_hits.join(', ')};合并前必须由 admin 角色人类在合并确认中勾选确认(写审计)。</div>
        ) : null}
        {pr.source === 'manual' ? (
          <div className="banner slate">人类本地 IDE push 分支后从工作台创建 PR(manual),不产生 agent run,但进入同一评审 / 门禁 / CI 流程。</div>
        ) : null}
        {pr.state === 'open' ? (
          <div className="pr-actions" style={{ display: 'flex', gap: 8, marginTop: 12, flexWrap: 'wrap' }}>
            <button type="button" className="btn small ai" onClick={() => quickComment(`@评审助手 评审 PR #${pr.number}`)} disabled={busy === 'quick-comment'}>@评审助手 评审 PR</button>
            <button type="button" className="btn small ai" onClick={() => quickComment('@运维助手 诊断 CI 失败')} disabled={busy === 'quick-comment'}>@运维助手 诊断 CI 失败</button>
            <button type="button" className="btn small" onClick={refreshPull} disabled={busy === 'refresh'}>刷新投影</button>
          </div>
        ) : null}
      </div>

      <div className="pr-layout">
        <div className="pr-main">
          <section className="card section" id="diff-card">
            <div className="card-head">
              <div>
                <h2>变更文件({files.length})</h2>
                <p className="sub">PR 投影 head <code className="mono">{shortSha(pr.head_sha)}</code> · 双栏对比(按文件可折叠) · 行内意见锚定到 review 的 head + 行号</p>
              </div>
              <div className="diff-head-actions">
                <button type="button" className="btn small" onClick={toggleAllFiles}>{files.every((f) => collapsedFiles.has(f.path)) ? '全部展开' : '全部折叠'}</button>
              </div>
            </div>
            {files.length === 0 ? <Empty>暂无 diff。</Empty> : null}
            {files.map((file) => (
              <DiffFileCard
                key={file.path}
                file={file}
                pr={pr}
                findings={findings.filter((f) => f.file === file.path)}
                fresh={reviewFresh}
                collapsed={collapsedFiles.has(file.path)}
                onToggle={() => toggleFile(file.path)}
                selected={validSelected}
                onToggleSelect={toggleSelect}
                onFindingAction={setFindingStatus}
                busy={busy}
              />
            ))}
            {orphanFindings.length > 0 ? (
              <div className="card section" style={{ boxShadow: 'none' }}>
                <div className="card-head"><div><h2>孤儿审查意见(文件不在当前 diff 中)</h2><p className="sub">评审基于旧 commit,当前文件清单已变化</p></div></div>
                {orphanFindings.map((f) => (
                  <FindingCard key={f.id} f={f} pr={pr} fresh={reviewFresh} selected={validSelected} onToggleSelect={toggleSelect} onAction={setFindingStatus} busy={busy} />
                ))}
              </div>
            ) : null}
            {reviewFresh && selectable.length > 0 ? (
              <div className="accept-bar" style={{ marginTop: 12 }}>
                <div className="accept-bar-info">
                  <b>应用审查建议修复</b>
                  <span>已选 {validSelected.size} 项;开发助手将在当前 PR 分支追加提交(不新建 PR),旧评审永久 stale,不会自动复审。</span>
                </div>
                <div className="accept-bar-actions">
                  <button type="button" className="btn small" onClick={selectAll}>全选可修复建议({selectable.length})</button>
                  <button type="button" className="btn small" onClick={() => setSelected(new Set())} disabled={validSelected.size === 0}>清空</button>
                  <button
                    type="button"
                    className="btn small primary"
                    disabled={validSelected.size === 0}
                    onClick={() => {
                      setModalError('');
                      setModal('accept');
                    }}
                  >
                    接受所选建议修复({validSelected.size})
                  </button>
                </div>
              </div>
            ) : null}
            {reviewFresh && selectable.length === 0 && findings.length > 0 ? (
              <div className="hint-banner" style={{ marginTop: 12 }}>当前评审没有可修复的 open + suggestion 意见;可 {findings.some((f) => f.status === 'open' && f.severity === 'blocker') ? '人工 resolve/dismiss blocker 后合并' : '直接合并'}。</div>
            ) : null}
          </section>

          <section className="card comments-card" id="comments-pull">
            <div className="card-head">
              <div><h2>评审与讨论</h2><p className="sub">人类与 AI 共用 PR 时间线;review / diagnose 结果以结构化卡片呈现;旧评审会因 head 变化自动 stale</p></div>
              <Badge color="slate">{comments.length} 条</Badge>
            </div>
            <div className="quick-row">
              <span className="quick-label">快捷指令</span>
              <button type="button" className="btn ai small" onClick={() => quickComment(`@评审助手 评审 PR #${pr.number}`)} disabled={busy === 'quick-comment'}>@评审助手 评审 PR</button>
              <button type="button" className="btn ai small" onClick={() => quickComment('@运维助手 诊断 CI 失败')} disabled={busy === 'quick-comment'}>@运维助手 诊断 CI 失败</button>
            </div>
            <div className="timeline">
              {comments.length === 0 ? <Empty>还没有评论或评审结果。</Empty> : comments.map((c) => <CommentItem key={c.id} c={c} pr={pr} />)}
            </div>
            <form className="composer" onSubmit={(e) => { e.preventDefault(); submitComment(); }}>
              <div className="composer-box">
                <textarea
                  rows={3}
                  value={draft}
                  onChange={(e) => setDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                      e.preventDefault();
                      submitComment();
                    }
                  }}
                  placeholder="写下评论... 输入 @ 选择助手;评审/运维指令会触发对应 run"
                />
                {mentionOpen ? (
                  <div className="mention-pop">
                    {['评审助手', '运维助手', '开发助手', '需求助手'].map((n) => (
                      <button
                        key={n}
                        type="button"
                        className="mention-item"
                        onClick={() => {
                          setDraft((cur) => (cur && !/\s$/.test(cur) ? cur + ' ' : cur) + `@${n} `);
                          setMentionOpen(false);
                        }}
                      >
                        @{n}
                      </button>
                    ))}
                  </div>
                ) : null}
                <div className="composer-bar">
                  <button type="button" className="btn small" onClick={() => setMentionOpen((v) => !v)}>@ 提及助手</button>
                  <span className="composer-hint">AI 输出为结构化评论,不直接改代码 / 不合并</span>
                  <button type="submit" className="btn primary">发送</button>
                </div>
              </div>
            </form>
          </section>
        </div>

        <aside className="pr-aside">
          <section className="card gate-card" id="gate-card">
            <div className="card-head">
              <div><h2>合并门禁</h2><p className="sub">服务端 gate 预览(投影 + 缓存的 diff protected_hits);合并时以 live head 重算</p></div>
            </div>
            {gate ? (
              <>
                <div className="gate-rows">
                  {gate.rows.map((r) => (
                    <div className="gate-row" key={r.key}>
                      <span className={`gate-ico ${r.state === 'ok' ? 'ok' : r.state === 'bad' ? 'bad' : 'pending'}`}>{r.state === 'ok' ? '✓' : r.state === 'bad' ? '✕' : '…'}</span>
                      <div>
                        <div className="gate-label">{r.label}</div>
                        <div className="gate-detail">
                          {r.detail}
                          {r.finding_id ? (
                            <button type="button" className="link-btn" onClick={() => document.getElementById(`finding-${r.finding_id}`)?.scrollIntoView({ behavior: 'smooth', block: 'center' })}> 定位</button>
                          ) : null}
                        </div>
                      </div>
                    </div>
                  ))}
                </div>
                {!gate.allowed && gate.reasons.length > 0 ? (
                  <div className="gate-reasons">
                    {gate.reasons.map((r, i) => <div key={i}>· {r}</div>)}
                  </div>
                ) : null}
                {gate.needs_ack && pr.state === 'open' ? (
                  <div className="gate-note">受保护路径变更需在合并确认弹窗中勾选确认(当前角色可确认:admin)。</div>
                ) : null}
                <div style={{ marginTop: 12 }}>
                  <button
                    type="button"
                    className="btn primary"
                    style={{ width: '100%' }}
                    disabled={!canOpenMerge || busy === 'merge'}
                    onClick={() => {
                      setProtectedAck(false);
                      setModalError('');
                      setModal('merge');
                    }}
                  >
                    {pr.state !== 'open' ? `PR 已${stateLabel}` : canOpenMerge ? (gate.needs_ack ? '确认受保护路径并合并' : '合并 PR') : '合并 PR(门禁未通过)'}
                  </button>
                  {pr.state === 'open' && !canOpenMerge ? <div className="gate-note">解决上述阻断项后按钮可用;门禁最终结果由服务端合并接口重新计算。</div> : null}
                </div>
              </>
            ) : (
              <div className="empty small">门禁加载中...</div>
            )}
          </section>

          <section className="card checks-card" id="checks-card">
            <div className="card-head">
              <div><h2>CI 检查</h2><p className="sub">Gitea Actions -&gt; check_run 投影;required_checks 为空才是未配置</p></div>
              {checksBadge}
            </div>
            <div className="checks-list">
              {checks.length === 0 && required.length === 0 ? <div className="empty small">该仓库未配置 required checks</div> : null}
              {checks.map((c) => (
                <div className="check-row" key={c.id}>
                  <div>
                    <span className="check-name">{c.name}</span>
                    <span className="check-ver muted">run_version {c.run_version}</span>
                  </div>
                  <div>{checkChip(c)}</div>
                </div>
              ))}
              {missingRequired.map((name) => (
                <div className="check-row check-row-pending" key={`missing-${name}`}>
                  <div>
                    <span className="check-name">{name}</span>
                    <span className="check-ver muted">等待触发</span>
                  </div>
                  <div><Badge color="amber">等待运行</Badge></div>
                </div>
              ))}
            </div>
            {failed.length > 0 && !inProgress && pr.capabilities?.rerun !== false && pr.state === 'open' ? (
              <div style={{ marginTop: 10 }}>
                <button type="button" className="btn small" style={{ width: '100%' }} onClick={rerunChecks} disabled={busy === 'rerun'}>
                  {busy === 'rerun' ? '重跑中...' : `人工重跑失败检查(${failed.map((c) => c.name).join(', ')})`}
                </button>
                <div className="gate-note">重跑仅人类可触发(写审计);运维助手没有 rerun 工具。</div>
              </div>
            ) : null}
            {inProgress && pr.state === 'open' ? <div className="gate-note">CI 运行中,完成后自动刷新 check_run 投影(SSE check.updated + 轮询兜底)。</div> : null}
          </section>
        </aside>
      </div>

      {modal === 'accept' ? (
        <Modal
          title={`确认应用审查建议(${validSelected.size} 项)`}
          onClose={() => setModal(null)}
          onSubmit={submitAccept}
          error={modalError}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setModal(null)}>取消</button>
              <button type="submit" className="btn primary" disabled={busy === 'accept'}>{busy === 'accept' ? '提交中...' : `确认应用(${validSelected.size})`}</button>
            </>
          }
        >
          <p>将由 <b>开发助手</b> 在沙箱内应用以下选中修改,并向 <b>当前 PR 分支</b>追加 1 个提交(不新建 PR)。</p>
          <div className="diag-block">
            <div className="diag-label">将接受的审查意见</div>
            <ul className="accept-list">
              {findings.filter((f) => validSelected.has(f.id)).map((f) => (
                <li key={f.id}><b>{f.severity.toUpperCase()} {f.file}:{f.line_start}</b> — {f.suggestion}</li>
              ))}
            </ul>
          </div>
          <div className="warn-line">未选中的意见保持「待处理」,不会被标记为已解决。PR head_sha 将变化,因此旧评审永久过期(stale),需手动重新唤起评审助手;不会伪造新 verdict。</div>
          <div className="hint">若修复 run 失败或被取消,findings 自动从 fixing 回到 open,并写系统评论。</div>
        </Modal>
      ) : null}

      {modal === 'merge' ? (
        <Modal
          title={`确认合并 PR #${pr.number}`}
          onClose={() => setModal(null)}
          onSubmit={submitMerge}
          error={modalError}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setModal(null)}>取消</button>
              <button type="submit" className="btn primary" disabled={(gate?.needs_ack && !protectedAck) || busy === 'merge'}>
                {busy === 'merge' ? '合并中...' : '确认合并'}
              </button>
            </>
          }
        >
          <p>确认将 <b>{pr.title}</b> 合并到 <code>{pr.base_ref}</code> 吗?门禁已由服务端复核(合并时会再次以 live head 重算):</p>
          <div className="gate-rows">
            {(gate?.rows || []).map((r) => (
              <div className="gate-row" key={r.key}>
                <span className={`gate-ico ${r.state === 'ok' ? 'ok' : r.state === 'bad' ? 'bad' : 'pending'}`}>{r.state === 'ok' ? '✓' : r.state === 'bad' ? '✕' : '…'}</span>
                <div>
                  <div className="gate-label">{r.label}</div>
                  <div className="gate-detail">{r.detail}</div>
                </div>
              </div>
            ))}
          </div>
          {gate?.needs_ack ? (
            <label className="ack-row" style={{ display: 'flex', gap: 8, alignItems: 'flex-start', marginTop: 12 }}>
              <input type="checkbox" checked={protectedAck} onChange={(e) => setProtectedAck(e.target.checked)} />
              <span>我已审阅受保护路径变更({pr.protected_hits.join(', ')}),确认合并(仅 admin 可确认,写审计)。</span>
            </label>
          ) : null}
          <div className="hint">合并仅人类可触发(服务端校验 session + repo write/admin + 门禁);合并后工作台显式 CloseIssue,全部 binding Issue 关闭后任务变「已完成」。</div>
        </Modal>
      ) : null}
    </>
  );
}

function buildPairs(lines: DiffLine[]): { left?: DiffLine; right?: DiffLine }[] {
  const pairs: { left?: DiffLine; right?: DiffLine }[] = [];
  let i = 0;
  while (i < lines.length) {
    const cur = lines[i];
    if (cur.t === 'ctx') {
      pairs.push({ left: cur, right: cur });
      i++;
      continue;
    }
    if (cur.t === 'del') {
      const dels: DiffLine[] = [];
      const adds: DiffLine[] = [];
      while (i < lines.length && lines[i].t === 'del') {
        dels.push(lines[i]);
        i++;
      }
      while (i < lines.length && lines[i].t === 'add') {
        adds.push(lines[i]);
        i++;
      }
      const n = Math.max(dels.length, adds.length);
      for (let k = 0; k < n; k++) pairs.push({ left: dels[k], right: adds[k] });
      continue;
    }
    if (cur.t === 'add') {
      pairs.push({ right: cur });
      i++;
      continue;
    }
    pairs.push({ left: cur, right: cur });
    i++;
  }
  return pairs;
}

function SbsCell({ l, kind }: { l?: DiffLine; kind: 'old' | 'new' }) {
  if (!l) return <div className="sbs-cell empty" />;
  const cls = l.t === 'add' ? 'add' : l.t === 'del' ? 'del' : 'ctx';
  return (
    <div className={`sbs-cell ${cls}`}>
      <span className="sbs-no">{kind === 'old' ? l.o ?? '' : l.n ?? ''}</span>
      <span className="sbs-sign">{l.t === 'add' ? '+' : l.t === 'del' ? '-' : ' '}</span>
      <span className="sbs-text">{l.x || ' '}</span>
    </div>
  );
}

function DiffFileCard({
  file,
  pr,
  findings,
  fresh,
  collapsed,
  onToggle,
  selected,
  onToggleSelect,
  onFindingAction,
  busy,
}: {
  file: DiffFile;
  pr: PullRequest;
  findings: Finding[];
  fresh: boolean;
  collapsed: boolean;
  onToggle: () => void;
  selected: Set<string>;
  onToggleSelect: (id: string) => void;
  onFindingAction: (id: string, path: string) => void;
  busy: string | null;
}) {
  const isProt = pr.protected_hits?.includes(file.path);
  const pairs = useMemo(() => buildPairs(file.lines || []), [file.lines]);
  return (
    <div className={`diff-file ${collapsed ? 'collapsed' : ''}`}>
      <div className="diff-file-head" onClick={onToggle} title={collapsed ? '展开文件对比' : '折叠文件对比'}>
        <div className="diff-file-name">
          <span className={`file-caret ${collapsed ? 'collapsed' : ''}`}>
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round"><path d="M6 9l6 6 6-6" /></svg>
          </span>
          <span className="file-status">{file.status === 'added' ? 'A' : file.status === 'deleted' ? 'D' : 'M'}</span>
          <span className="mono">{file.path}</span>
          {isProt ? <Badge color="red">受保护路径</Badge> : null}
          {findings.length ? <Badge color="violet">{findings.length} 条意见</Badge> : null}
        </div>
        <div className="diff-stats"><span className="plus">+{file.additions}</span><span className="minus">-{file.deletions}</span></div>
      </div>
      {!collapsed ? (
        <>
          <div className="sbs">
            <div className="sbs-head">
              <div>变更前(base)</div>
              <div className="sbs-divider" />
              <div>变更后(head)</div>
            </div>
            <div className="sbs-body">
              {pairs.map((p, idx) => (
                <div className="sbs-row" key={idx}>
                  <SbsCell l={p.left} kind="old" />
                  <div className="sbs-divider" />
                  <SbsCell l={p.right} kind="new" />
                </div>
              ))}
            </div>
          </div>
          {findings.length > 0 ? (
            <div className="file-findings">
              {findings.map((f) => (
                <FindingCard key={f.id} f={f} pr={pr} fresh={fresh} selected={selected} onToggleSelect={onToggleSelect} onAction={onFindingAction} busy={busy} />
              ))}
            </div>
          ) : null}
        </>
      ) : null}
    </div>
  );
}

function FindingCard({
  f,
  pr,
  fresh,
  selected,
  onToggleSelect,
  onAction,
  busy,
}: {
  f: Finding;
  pr: PullRequest;
  fresh: boolean;
  selected: Set<string>;
  onToggleSelect: (id: string) => void;
  onAction: (id: string, path: string) => void;
  busy: string | null;
}) {
  const [sevLabel, sevColor] = SEVERITY_META[f.severity] || [f.severity, 'slate'];
  const resolved = f.status === 'resolved';
  const dismissed = f.status === 'dismissed';
  const accepted = f.status === 'accepted';
  const fixing = f.status === 'fixing';
  const range = f.line_end && f.line_end !== f.line_start ? `-${f.line_end}` : '';
  const loc = `${f.file}:${f.line_start}${range}`;
  const freshForFinding = fresh && f.review_result_id === pr.latest_review?.id;
  let statusBadge: ReactNode;
  if (fixing) statusBadge = <Badge color="amber">修复中</Badge>;
  else if (accepted) statusBadge = <Badge color="green">已接受修改{chosenBy(f)}</Badge>;
  else if (resolved) statusBadge = <Badge color="green">已解决{chosenBy(f)}</Badge>;
  else if (dismissed) statusBadge = <Badge color="slate">已忽略{chosenBy(f)}</Badge>;
  else statusBadge = <Badge color="slate">待处理</Badge>;

  let actions: ReactNode = null;
  const working = busy === `finding-${f.id}`;
  if (fixing) {
    actions = <span className="muted small inline-loading"><span className="spinner small" /> 开发助手正在修复...</span>;
  } else if (accepted) {
    actions = null;
  } else if (!freshForFinding) {
    actions = <span className="muted small">旧评审已过期,请重新评审后处理</span>;
  } else if (resolved || dismissed) {
    actions = <button type="button" className="btn small" disabled={working} onClick={() => onAction(f.id, 'reopen')}>重新打开</button>;
  } else {
    const isSelected = selected.has(f.id);
    actions = (
      <>
        {f.suggestion ? (
          <button type="button" className={`btn small ${isSelected ? 'primary' : 'ai'}`} onClick={() => onToggleSelect(f.id)}>
            {isSelected ? '已选中接受修复' : '接受建议修复'}
          </button>
        ) : null}
        <button type="button" className="btn small" disabled={working} onClick={() => onAction(f.id, 'resolve')}>标记已解决</button>
        <button type="button" className="btn small ghost" disabled={working} onClick={() => onAction(f.id, 'dismiss')}>忽略</button>
      </>
    );
  }
  return (
    <div className={`finding ${f.severity} ${resolved || accepted ? 'resolved' : ''} ${accepted ? 'accepted' : ''} ${dismissed ? 'dismissed' : ''}`} id={`finding-${f.id}`}>
      <div className="finding-head">
        <Badge color={sevColor}>{sevLabel}</Badge>
        <span className="finding-loc mono">{loc}</span>
        <span style={{ marginLeft: 'auto' }}>{statusBadge}</span>
      </div>
      <div className="finding-body"><Markdown text={f.body_md} /></div>
      {f.suggestion ? <div className="suggestion"><b>建议</b> <Markdown text={f.suggestion} /></div> : null}
      {accepted && f.fixed_commit_sha ? <div className="finding-note">已按接受建议修复并追加提交 <code>{shortSha(f.fixed_commit_sha)}</code>;旧评审已过期,请手动重新评审。</div> : null}
      {fixing ? <div className="finding-note">开发助手正在当前 PR 分支应用修改,不会新建 PR。</div> : null}
      {dismissed ? <div className="finding-note">已由人类忽略;不计入当前 open blocker(仅 fresh review 可 reopen)。</div> : null}
      {f.severity === 'blocker' && freshForFinding && f.status === 'open' ? <div className="finding-note">blocker 未解决前合并门禁保持关闭;AI 不能 resolve blocker。</div> : null}
      <div className="finding-actions">{actions}</div>
    </div>
  );
}

function chosenBy(f: Finding): string {
  const who = f.accepted_by || f.resolved_by;
  return who ? ` · ${who}` : '';
}
