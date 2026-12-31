import { useEffect, useMemo, useRef, useState } from 'react';
import type { ClipboardEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, errorText, uidempotencyKey } from '../api';
import type {
  Assistant,
  Attachment,
  BindingDetail,
  Comment,
  Repository,
  RequirementDetail,
  RequirementListItem,
  Task,
} from '../types';
import { CommentItem } from '../CommentView';
import {
  Badge,
  Icon,
  Markdown,
  Modal,
  PageHead,
  REQ_STATUS_LABEL,
  TASK_STATUS_META,
  attachmentStatus,
  fmtBytes,
  fmtDateTime,
  toast,
} from '../ui';

type RequirementsResponse = { items: RequirementListItem[]; total: number; page: number; page_size: number };
const REQUIREMENTS_PAGE_SIZE = 10;
type DetailResponse = RequirementDetail;
type CommentsResponse = { items: Comment[] };
type AssistantsResponse = { items: Assistant[] };
type ReposResponse = { items: Repository[] };

// ---------------- Requirements list ----------------
export function RequirementsPage() {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [searchInput, setSearchInput] = useState('');
  const [query, setQuery] = useState('');
  const [page, setPage] = useState(1);
  useEffect(() => {
    const timer = window.setTimeout(() => {
      setQuery(searchInput.trim());
      setPage(1);
    }, 250);
    return () => window.clearTimeout(timer);
  }, [searchInput]);
  const { data, isLoading, isFetching, refetch } = useQuery({
    queryKey: ['requirements', query, page],
    queryFn: () =>
      api<RequirementsResponse>(
        `/api/requirements?q=${encodeURIComponent(query)}&page=${page}&page_size=${REQUIREMENTS_PAGE_SIZE}`,
      ),
  });
  const items = data?.items || [];
  const total = data?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / REQUIREMENTS_PAGE_SIZE));
  const resetSearch = () => {
    setSearchInput('');
    setQuery('');
    setPage(1);
  };
  return (
    <>
      <PageHead
        title="需求"
        sub="提需求 -> @AI 拆解 -> 人工编辑/绑定仓库并创建 Issue -> 派发开发并提交 PR(评审助手在 PR 页手动唤起)"
        actions={<button type="button" className="btn primary" onClick={() => setOpen(true)}>+ 新建需求</button>}
      />
      <div className="req-toolbar">
        <div className="req-search">
          <Icon name="search" />
          <input
            value={searchInput}
            onChange={(e) => setSearchInput(e.target.value)}
            placeholder="搜索需求标题 / 描述 / 编号"
            aria-label="搜索需求"
          />
          {searchInput ? (
            <button type="button" className="req-search-clear" onClick={() => setSearchInput('')} aria-label="清空搜索">✕</button>
          ) : null}
        </div>
        <button type="button" className="btn small" onClick={resetSearch} disabled={!searchInput && !query}>重置</button>
        <button type="button" className="btn small icon-btn" onClick={() => refetch()} disabled={isFetching} title="刷新" aria-label="刷新">
          <Icon name="refresh" />
        </button>
      </div>
      {isLoading ? (
        <div className="card empty">加载需求中...</div>
      ) : items.length === 0 ? (
        <div className="card empty">{query ? `没有匹配「${query}」的需求` : '暂无需求,点击右上角「+ 新建需求」开始。'}</div>
      ) : (
        <div className="req-list">
          {items.map((req) => {
            const [label, color] = REQ_STATUS_LABEL[req.display_status] || [req.display_status, 'slate'];
            return (
              <Link key={req.id} className="card req-row" to={`/requirements/${req.id}`}>
                <div className="req-row-main">
                  <div className="req-row-head">
                    <Badge color={color}>{label}</Badge>
                    <h3>{req.title}</h3>
                  </div>
                  <p className="req-row-excerpt">{req.excerpt}</p>
                  <div className="req-row-meta">
                    <span className="req-metric" title="任务数"><Icon name="task" />{req.counts.tasks}</span>
                    <span className="req-metric" title="PR 数"><Icon name="pr" />{req.counts.prs}</span>
                    <span className="req-metric" title="评论数"><Icon name="comment" />{req.counts.comments}</span>
                  </div>
                </div>
                <div className="req-row-side">
                  <span className="mono muted req-row-id">{req.id}</span>
                  <span className="req-row-time">{req.author.name} · {fmtDateTime(req.created_at)}</span>
                </div>
              </Link>
            );
          })}
        </div>
      )}
      {total > REQUIREMENTS_PAGE_SIZE || pages > 1 ? (
        <div className="req-pager">
          <span className="muted small">共 {total} 条</span>
          <button type="button" className="btn small" disabled={page <= 1} onClick={() => setPage(page - 1)}>上一页</button>
          <span className="small">第 {page} / {pages} 页</span>
          <button type="button" className="btn small" disabled={page >= pages} onClick={() => setPage(page + 1)}>下一页</button>
        </div>
      ) : null}
      {open ? (
        <NewRequirementModal
          onClose={() => setOpen(false)}
          onCreated={(detail) => {
            qc.invalidateQueries({ queryKey: ['requirements'] });
            qc.invalidateQueries({ queryKey: ['summary'] });
            setOpen(false);
            navigate(`/requirements/${detail.requirement.id}`);
          }}
        />
      ) : null}
    </>
  );
}

function NewRequirementModal({ onClose, onCreated }: { onClose: () => void; onCreated: (d: RequirementDetail) => void }) {
  const [title, setTitle] = useState('');
  const [body, setBody] = useState('');
  const [files, setFiles] = useState<File[]>([]);
  const [repoIds, setRepoIds] = useState<string[]>([]);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const { data: reposData } = useQuery({
    queryKey: ['repos', 'plain'],
    queryFn: () => api<ReposResponse>('/api/repos'),
  });
  const repoOptions = reposData?.items || [];
  const addFiles = (list: File[] | FileList | null) => {
    if (!list) return;
    const accepted: File[] = [];
    for (const f of Array.from(list)) {
      if (f.size > 20 * 1024 * 1024) {
        toast.warning(`文件 ${f.name} 超过 20MB 限制`);
        continue;
      }
      accepted.push(f);
    }
    if (accepted.length) setFiles((prev) => [...prev, ...accepted]);
  };
  const onPasteImage = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const imgs = Array.from(e.clipboardData?.files || []).filter((f) => f.type.startsWith('image/'));
    if (!imgs.length) return;
    e.preventDefault();
    let n = files.filter((f) => f.name.startsWith('截图-')).length + 1;
    const added = imgs.map((img) => {
      if (img.name && img.name !== 'image.png') return img;
      const ext = (img.type.split('/')[1] || 'png').replace('jpeg', 'jpg').replace('svg+xml', 'svg');
      return new File([img], `截图-${n++}.${ext}`, { type: img.type });
    });
    addFiles(added);
    toast.info(`已添加粘贴图片(${added.length} 张)`);
  };
  const addMockImage = () => {
    const bytes = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
    setFiles((prev) => {
      const n = prev.filter((f) => f.name.startsWith('截图-')).length + 1;
      return [...prev, new File([bytes], `截图-${n}.png`, { type: 'image/png' })];
    });
    toast.info('已添加模拟图片(粘贴)');
  };
  const submit = async () => {
    if (!title.trim()) {
      setError('请填写需求标题');
      return;
    }
    if (!repoIds.length) {
      setError('请至少绑定一个代码仓库');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const fd = new FormData();
      fd.append('title', title.trim());
      fd.append('body_md', body);
      repoIds.forEach((rid) => fd.append('repo_ids', rid));
      files.forEach((f) => fd.append('files', f, f.name));
      const detail = await api<RequirementDetail>('/api/requirements', { method: 'POST', formData: fd, idempotencyKey: uidempotencyKey() });
      toast.success('需求已创建');
      onCreated(detail);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title="新建需求"
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '创建中...' : '创建需求'}</button>
        </>
      }
    >
      <div className="field">
        <label>标题</label>
        <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="例如:订单退款流程支持部分退款" autoFocus />
      </div>
      <div className="req-repo-pick">
        <div className="field">
          <label>绑定代码仓库(可多选,AI 拆解只会在已绑定仓库中匹配)</label>
        </div>
        {repoOptions.length === 0 ? (
          <div className="hint">暂无可选仓库</div>
        ) : (
          <div className="repo-pick-list">
            {repoOptions.map((r) => (
              <label key={r.id} className="repo-pick-row">
                <input
                  type="checkbox"
                  checked={repoIds.includes(r.id)}
                  onChange={() => setRepoIds((prev) => (prev.includes(r.id) ? prev.filter((x) => x !== r.id) : [...prev, r.id]))}
                />
                <div className="repo-pick-main">
                  <div className="repo-pick-name">
                    <span className="mono">{r.name}</span>
                    <span className="repo-pick-lang">{r.lang}</span>
                    {r.tags?.length ? <span className="muted small">{r.tags.slice(0, 4).join(' / ')}</span> : null}
                  </div>
                  <div className="muted small">{r.description}</div>
                </div>
              </label>
            ))}
          </div>
        )}
      </div>
      <div className="field">
        <label>需求描述</label>
        <textarea rows={5} value={body} onChange={(e) => setBody(e.target.value)} onPaste={onPasteImage} placeholder="支持文本 / Markdown;可直接粘贴图片作为附件" />
      </div>
      <div className="field">
        <label>附件与图片</label>
        <div className="att-inputs">
          <button type="button" className="btn small" onClick={() => fileRef.current?.click()}>上传文档 / 图片</button>
          <button type="button" className="btn small" onClick={addMockImage}>添加图片(模拟粘贴)</button>
          <input
            ref={fileRef}
            type="file"
            multiple
            style={{ display: 'none' }}
            accept=".md,.txt,.pdf,.docx,.png,.jpg,.jpeg,.webp"
            onChange={(e) => {
              addFiles(e.target.files);
              e.target.value = '';
            }}
          />
          <span className="muted small">支持 .md / .pdf / .docx / png / jpg(≤20MB)</span>
        </div>
        {files.length > 0 ? (
          <div className="att-row" style={{ marginTop: 8 }}>
            {files.map((f, idx) => (
              <span className="att-chip" key={`${f.name}-${idx}`}>
                <span className="att-kind">{f.name.split('.').pop()?.toUpperCase().slice(0, 4) || 'FILE'}</span>
                {f.name} <span className="muted">{fmtBytes(f.size)}</span>
                <button type="button" className="x-btn" aria-label="移除附件" onClick={() => setFiles(files.filter((_, i) => i !== idx))}>✕</button>
              </span>
            ))}
          </div>
        ) : null}
        <div className="hint">文档由解析容器(--network none)异步抽取文本(parse_status: pending -&gt; parsing -&gt; ready/failed),不阻塞需求创建;图片 parse_status=skipped,在需求助手支持 vision 时作为多模态输入。</div>
      </div>
    </Modal>
  );
}

// ---------------- Requirement detail ----------------
type ModalState =
  | { type: 'task-edit'; task: Task }
  | { type: 'task-create' }
  | { type: 'task-delete'; task: Task }
  | { type: 'repo-picker'; taskId: string }
  | { type: 'dispatch'; preset?: string }
  | null;

export function RequirementDetailPage() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const [modal, setModal] = useState<ModalState>(null);
  const [draftPicks, setDraftPicks] = useState<Record<string, string[]>>({});
  const [draft, setDraft] = useState('');
  const [mentionOpen, setMentionOpen] = useState(false);
  const [busyAction, setBusyAction] = useState<string | null>(null);

  const { data, isLoading, error } = useQuery({
    queryKey: ['requirement', id],
    queryFn: () => api<DetailResponse>(`/api/requirements/${id}`),
    enabled: !!id,
  });
  const { data: commentsData } = useQuery({
    queryKey: ['comments', 'requirement', id],
    queryFn: () => api<CommentsResponse>(`/api/comments?requirement_id=${encodeURIComponent(id)}`),
    enabled: !!id,
  });
  // Safety net: if SSE drops the final comment.updated event, keep polling while
  // any placeholder comment is still queued/running so progress can never stick.
  const hasActiveStream = (commentsData?.items || []).some((c) => {
    const p = c.payload || {};
    const st = c.state || p.state || '';
    return p.type === 'stream' && (st === 'queued' || st === 'running');
  });
  useEffect(() => {
    if (!hasActiveStream) return;
    const timer = window.setInterval(() => {
      qc.invalidateQueries({ queryKey: ['comments'] });
      qc.invalidateQueries({ queryKey: ['requirement', id] });
      qc.invalidateQueries({ queryKey: ['requirements'] });
      qc.invalidateQueries({ queryKey: ['summary'] });
    }, 2500);
    return () => window.clearInterval(timer);
  }, [hasActiveStream, qc, id]);
  const { data: assistantsData } = useQuery({
    queryKey: ['assistants'],
    queryFn: () => api<AssistantsResponse>('/api/assistants'),
  });
  const { data: reposData } = useQuery({
    queryKey: ['repos'],
    queryFn: () => api<ReposResponse>('/api/repos?include=branches,prs'),
  });

  const reqAsst = (assistantsData?.items || []).find((a) => a.key === 'req');
  const repos = reposData?.items || [];
  const repoName = (repoId: string) => repos.find((r) => r.id === repoId)?.name || repoId;

  const refresh = async () => {
    await Promise.all([
      qc.invalidateQueries({ queryKey: ['requirement', id] }),
      qc.invalidateQueries({ queryKey: ['requirements'] }),
      qc.invalidateQueries({ queryKey: ['comments', 'requirement', id] }),
      qc.invalidateQueries({ queryKey: ['summary'] }),
    ]);
  };

  const run = async (key: string, fn: () => Promise<void>) => {
    setBusyAction(key);
    try {
      await fn();
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setBusyAction(null);
    }
  };

  if (isLoading) return <div className="card empty">加载需求详情中...</div>;
  if (error || !data) {
    return (
      <div className="card empty">
        未找到需求。<Link to="/requirements">返回需求列表</Link>
      </div>
    );
  }
  const { requirement, attachments, progress, tasks } = data;
  const requirementRepos = data.repos || [];
  // 任务绑定仓库限定为需求创建时绑定的仓库;旧需求无绑定记录时回退为全部仓库。
  const taskRepoChoices = requirementRepos.length ? requirementRepos : repos;
  const comments = commentsData?.items || [];
  const [statusLabel, statusColor] = REQ_STATUS_LABEL[requirement.display_status] || [requirement.display_status, 'slate'];
  const submitted = progress.submitted_pr;

  // AI 建议仓库默认作为待确认草稿选中;用户显式改动后以 draftPicks 为准。
  const pickedForTask = (task: Task): string[] =>
    draftPicks[task.id] !== undefined ? draftPicks[task.id] : task.suggestion ? [task.suggestion.repo_id] : [];
  const draftUnboundIds = (taskId: string, task: Task) =>
    pickedForTask(task).filter((rid) => !task.bindings.some((b) => b.repository_id === rid));
  const pendingBindings = tasks.reduce((sum, t) => sum + draftUnboundIds(t.id, t).length, 0);

  const togglePick = (taskId: string, repoId: string) => {
    const task = tasks.find((t) => t.id === taskId);
    if (!task || task.bindings.some((b) => b.repository_id === repoId)) return;
    setDraftPicks((prev) => {
      const cur = prev[taskId] !== undefined ? prev[taskId] : task.suggestion ? [task.suggestion.repo_id] : [];
      return { ...prev, [taskId]: cur.includes(repoId) ? cur.filter((x) => x !== repoId) : [...cur, repoId] };
    });
  };
  const adoptAllSuggestions = () => {
    let adopted = 0;
    const next = { ...draftPicks };
    tasks.forEach((t) => {
      if (!t.suggestion) return;
      const repoId = t.suggestion.repo_id;
      if (t.bindings.some((b) => b.repository_id === repoId)) return;
      const cur = next[t.id] || [];
      if (!cur.includes(repoId)) {
        next[t.id] = [...cur, repoId];
        adopted++;
      }
    });
    setDraftPicks(next);
    toast(adopted ? `已采纳 ${adopted} 条 AI 建议(可继续手动调整)` : '没有新的 AI 建议可采纳');
  };
  const confirmBindings = () =>
    run('bindings', async () => {
      const items = tasks
        .map((t) => ({ task_id: t.id, repository_ids: draftUnboundIds(t.id, t) }))
        .filter((it) => it.repository_ids.length > 0);
      if (!items.length) {
        toast.info('没有新的绑定需要创建');
        return;
      }
      await api(`/api/requirements/${id}/bindings`, { method: 'POST', body: { items }, idempotencyKey: uidempotencyKey() });
      setDraftPicks({});
      toast.info(`已提交 ${items.reduce((n, it) => n + it.repository_ids.length, 0)} 条绑定,正在创建 Issue...`);
      await refresh();
    });

  const quickDecompose = () =>
    run('decompose', async () => {
      await api('/api/comments', {
        method: 'POST',
        body: { scope_type: 'requirement', scope_id: id, body_md: '@需求助手 拆解需求' },
        idempotencyKey: uidempotencyKey(),
      });
      await refresh();
    });

  const sendComment = async () => {
    const text = draft.trim();
    if (!text) {
      toast.warning('请输入评论内容');
      return;
    }
    setDraft('');
    setMentionOpen(false);
    try {
      const res = await api<{ comment: Comment }>('/api/comments', {
        method: 'POST',
        body: { scope_type: 'requirement', scope_id: id, body_md: text },
        idempotencyKey: uidempotencyKey(),
      });
      void res;
      await refresh();
    } catch (err) {
      setDraft(text);
      toast.error(errorText(err));
    }
  };

  const openDispatch = () => {
    const options: { task: Task; binding: BindingDetail }[] = [];
    tasks.forEach((t) => {
      t.bindings.forEach((b) => {
        if (b.issue_state === 'open' && !b.active_run_id && !b.open_pr_id) options.push({ task: t, binding: b });
      });
    });
    if (!options.length) {
      const binds = tasks.flatMap((t) => t.bindings.map((b) => ({ t, b })));
      if (!tasks.length) toast.info('请先 @需求助手 拆解或手动新增任务,再绑定仓库派发');
      else if (!binds.length) toast.info('请先在任务卡片确认绑定并创建 Issue');
      else if (binds.some((x) => x.b.issue_state === 'creating')) toast.info('Issue 正在创建中(issue_state=creating),请稍候再派发');
      else if (binds.some((x) => x.b.issue_state === 'failed')) toast.warning('存在创建失败的 Issue,请先在任务卡片重试同步');
      else toast.info('所有绑定的开发 run 都在进行中、已有 PR 或 Issue 已关闭');
      return;
    }
    setModal({ type: 'dispatch', preset: `${options[0].task.id}|${options[0].binding.repository_id}` });
  };

  const dispatchOne = (taskId: string, repoId: string) =>
    run(`dispatch-${taskId}-${repoId}`, async () => {
      await api(`/api/tasks/${taskId}/runs`, { method: 'POST', body: { repository_id: repoId }, idempotencyKey: uidempotencyKey() });
      toast.info('已派发 @开发助手 run');
      await refresh();
    });

  const syncIssues = (taskId: string) =>
    run(`sync-${taskId}`, async () => {
      await api(`/api/tasks/${taskId}/sync-issues`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.info('已重试同步 Issue(issue_state=creating)');
      await refresh();
    });

  const submitTaskEdit = (task: Task, title: string, summary: string, setError: (s: string) => void) => {
    if (!title.trim()) {
      setError('请填写任务标题');
      return;
    }
    setBusyAction('task-edit');
    api<{ task: Task }>(`/api/tasks/${task.id}`, { method: 'PATCH', body: { title: title.trim(), summary: summary.trim() }, idempotencyKey: uidempotencyKey() })
      .then(async (res) => {
        const bound = res.task.bindings.length > 0;
        toast.success(bound ? '任务已更新,关联 Issue 将同步最新标题/描述' : '任务已更新');
        setModal(null);
        await refresh();
      })
      .catch((err) => setError(errorText(err)))
      .finally(() => setBusyAction(null));
  };

  const submitTaskCreate = (title: string, summary: string, setError: (s: string) => void) => {
    if (!title.trim()) {
      setError('请填写任务标题');
      return;
    }
    setBusyAction('task-create');
    api<{ task: Task }>(`/api/requirements/${id}/tasks`, { method: 'POST', body: { title: title.trim(), summary: summary.trim() }, idempotencyKey: uidempotencyKey() })
      .then(async () => {
        toast.success('已新增草稿任务');
        setModal(null);
        await refresh();
      })
      .catch((err) => setError(errorText(err)))
      .finally(() => setBusyAction(null));
  };

  const submitTaskDelete = (task: Task) => {
    setBusyAction('task-delete');
    api(`/api/tasks/${task.id}`, { method: 'DELETE', idempotencyKey: uidempotencyKey() })
      .then(async () => {
        toast.success('已删除草稿任务');
        setModal(null);
        setDraftPicks((prev) => {
          const next = { ...prev };
          delete next[task.id];
          return next;
        });
        await refresh();
      })
      .catch((err) => toast.error(errorText(err)))
      .finally(() => setBusyAction(null));
  };

  return (
    <>
      <div className="back-row">
        <Link className="back-link" to="/requirements">&lt;- 需求列表</Link>
      </div>
      <div className="card req-head">
        <div className="req-top">
          <Badge color={statusColor}>{statusLabel}</Badge>
          <span className="mono muted">{requirement.id}</span>
          <span className="muted">创建人 {requirement.author.name} · {fmtDateTime(requirement.created_at)}</span>
        </div>
        <h1>{requirement.title}</h1>
        <div className="req-repos">
          <span className="task-bind-label">需求仓库</span>
          {requirementRepos.length ? (
            requirementRepos.map((r) => (
              <span className="repo-chip mono" key={r.id} title={r.description}>{r.name} · {r.lang}</span>
            ))
          ) : (
            <span className="muted small">未绑定仓库(旧需求,拆解将匹配全部仓库)</span>
          )}
        </div>
        <div className="req-body"><Markdown text={requirement.body_md || requirement.excerpt} /></div>
        <AttachmentRow attachments={attachments} visionSupported={!!reqAsst?.supports_vision} />
      </div>

      <div className="req-progress">
        <div className="req-progress-head">
          <span>任务进度 <b>{submitted}/{progress.total}</b> 已提交 PR</span>
          <div className="chips">
            {(['draft', 'open', 'in_progress', 'in_review', 'done'] as const).map((st) => {
              const count = progress.counts[st] || 0;
              if (!count) return null;
              const [label, color] = TASK_STATUS_META[st];
              return <Badge key={st} color={color}>{label} {count}</Badge>;
            })}
            {progress.total === 0 ? <Badge color="slate">尚未拆解</Badge> : null}
          </div>
        </div>
        <div className="req-progress-bar">
          <span style={{ transform: `scaleX(${(progress.percent / 100 || 0).toFixed(3)})` }} />
        </div>
        <div className="req-progress-note">需求页进度统计到「已提交 PR」;任务徽标为 canonical 状态(待评审/已完成),全部绑定 Issue 关闭(合并后)任务才「已完成」;评审、合并与 CI 在对应 PR 页面处理。</div>
      </div>

      {tasks.length === 0 ? (
        <div className="hint-banner">
          点击下方快捷指令「@需求助手 拆解需求」开始;AI 输出为结构化草稿任务,不会自动创建 Issue。也可以{' '}
          <button type="button" className="link-btn" onClick={() => setModal({ type: 'task-create' })}>手动新增任务</button>{' '}
          自行拆分。
        </div>
      ) : null}

      {tasks.length > 0 ? (
        <section className="card section" id="tasks-section">
          <div className="card-head">
            <div>
              <h2>任务拆解与仓库绑定</h2>
              <p className="sub">AI 只建议,人类可编辑 / 新增 / 删除草稿任务并确认后创建 Issue;未绑定不可派发。仓库较多时通过搜索选择。</p>
            </div>
            <div className="head-actions">
              <button type="button" className="btn small" onClick={() => setModal({ type: 'task-create' })}>+ 新增任务</button>
              <button type="button" className="btn small" onClick={adoptAllSuggestions}>采纳全部 AI 建议</button>
              <button type="button" className="btn primary small" onClick={confirmBindings} disabled={pendingBindings === 0 || busyAction === 'bindings'}>
                {busyAction === 'bindings' ? '提交中...' : `确认绑定并创建 Issue${pendingBindings ? ` (${pendingBindings})` : ''}`}
              </button>
            </div>
          </div>
          <div className="task-list">
            {tasks.map((t) => {
              const [stLabel, stColor] = TASK_STATUS_META[t.status] || [t.status, 'slate'];
              const draftUnbound = draftUnboundIds(t.id, t);
              const editable = t.status !== 'done' && t.status !== 'closed';
              const deletable = t.bindings.length === 0;
              return (
                <div className="task-row" key={t.id}>
                  <div className="task-main">
                    <div className="task-title-row">
                      <span className="task-title">{t.title}</span>
                      <Badge color={stColor}>{stLabel}</Badge>
                      {t.source === 'manual' ? <Badge color="blue">人工新增</Badge> : null}
                      {t.human_edited ? <Badge color="slate">人工已修改</Badge> : null}
                      {editable || deletable ? (
                        <span className="task-row-actions">
                          {editable ? (
                            <button type="button" className="btn small ghost task-mini-btn" onClick={() => setModal({ type: 'task-edit', task: t })} title="编辑任务标题与说明">编辑</button>
                          ) : null}
                          {deletable ? (
                            <button type="button" className="btn small ghost task-mini-btn" onClick={() => setModal({ type: 'task-delete', task: t })} title="删除未绑定仓库的草稿任务">删除</button>
                          ) : null}
                        </span>
                      ) : null}
                    </div>
                    <div className="task-sub">{t.summary}</div>
                    <TaskProgressSteps task={t} />
                    <div className="task-bind-row">
                      <span className="task-bind-label">绑定仓库</span>
                      <div className="task-bind-chips">
                        {draftUnbound.map((rid) => (
                          <span className="repo-pick-chip" key={rid}>
                            <span className="mono">{repoName(rid)}</span>
                            {t.suggestion?.repo_id === rid ? <span className="suggest-mini">AI 建议</span> : null}
                            <button type="button" className="chip-x" title="移除" onClick={() => togglePick(t.id, rid)}>×</button>
                          </span>
                        ))}
                        <button type="button" className="btn small ghost" onClick={() => setModal({ type: 'repo-picker', taskId: t.id })}>
                          {t.bindings.length ? '添加仓库' : draftUnbound.length ? '调整绑定' : '选择仓库'}
                        </button>
                      </div>
                    </div>
                    {t.suggestion ? (
                      <div className="suggest-line">AI 建议:{t.suggestion.repo_name} · 置信度 {t.suggestion.score.toFixed(2)} — {t.suggestion.reason}</div>
                    ) : (
                      <div className="suggest-line manual">人工新增任务 · 暂无 AI 仓库建议;请点击「选择仓库」手动绑定仓库(建议仅作参考)</div>
                    )}
                  </div>
                  <div className="task-side">
                    <div className="task-side-label">Issue / 派发</div>
                    {t.bindings.length ? (
                      t.bindings.map((b) => {
                        const issueLabel = `${b.repository_name}#${b.issue_number || '…'}`;
                        let stBadge: [string, string];
                        if (b.issue_state === 'closed') stBadge = ['已完成', 'green'];
                        else if (b.issue_state === 'creating') stBadge = ['创建 Issue 中...', 'amber'];
                        else if (b.issue_state === 'failed') stBadge = ['创建失败', 'red'];
                        else if (b.open_pr_id) stBadge = ['待评审', 'violet'];
                        else stBadge = ['待开发', 'blue'];
                        const key = `dispatch-${t.id}-${b.repository_id}`;
                        return (
                          <div className={`bind-card ${b.issue_state === 'creating' ? 'is-creating' : b.issue_state === 'failed' ? 'is-failed' : ''}`} key={b.id}>
                            <div className="bind-top">
                              <span className="repo-chip mono">{issueLabel}</span>
                              <Badge color={stBadge[1]}>{stBadge[0]}</Badge>
                            </div>
                            {b.issue_state === 'closed' ? null : b.issue_state === 'creating' ? (
                              <div className="bind-action"><span className="inline-loading muted small"><span className="spinner small" /> 等待 Gitea CreateIssue...</span></div>
                            ) : b.issue_state === 'failed' ? (
                              <div className="bind-action"><button type="button" className="btn small" onClick={() => syncIssues(t.id)} disabled={busyAction === `sync-${t.id}`}>重试同步 Issue</button></div>
                            ) : b.active_run_id ? (
                              <div className="bind-action"><Badge color="amber">开发中...</Badge></div>
                            ) : b.open_pr_id ? (
                              <div className="bind-action"><Link className="btn small ghost" to={`/pulls/${b.open_pr_id}`}>查看 PR #{b.open_pr_number}</Link></div>
                            ) : (
                              <div className="bind-action">
                                <button type="button" className="btn small" onClick={() => dispatchOne(t.id, b.repository_id)} disabled={busyAction === key}>
                                  {busyAction === key ? '派发中...' : '派发 @开发助手'}
                                </button>
                              </div>
                            )}
                          </div>
                        );
                      })
                    ) : (
                      <div className="bind-empty muted small">尚未绑定 Issue</div>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
          <div className="matrix-foot">
            人工编辑 / 新增 / 删除任务会写系统评论与审计;编辑已绑定 Issue 的任务会投递 outbox <code>issue.update_requested</code> 同步 Issue 标题/描述(已完成/已关闭不可编辑);仅未绑定仓库的草稿可删除。确认绑定后异步创建 Issue,成功后回填 <code>repo#number</code> 并置 open。
          </div>
        </section>
      ) : null}

      <section className="card comments-card" id="comments-requirement">
        <div className="card-head">
          <div>
            <h2>评论与活动</h2>
            <p className="sub">人类与 AI 共用同一时间线;输入 @ 或点击快捷指令触发 agent run;派发评论落在 task scope,需求页聚合展示</p>
          </div>
          <Badge color="slate">{comments.length} 条</Badge>
        </div>
        <div className="quick-row">
          <span className="quick-label">快捷指令</span>
          {tasks.length === 0 ? (
            <button type="button" className="btn ai small" onClick={quickDecompose} disabled={busyAction === 'decompose'}>
              {busyAction === 'decompose' ? '入队中...' : '@需求助手 拆解需求'}
            </button>
          ) : null}
          <button type="button" className="btn ai small" onClick={openDispatch}>@开发助手 实现任务</button>
        </div>
        <div className="timeline">
          {comments.length === 0 ? <div className="empty">还没有评论,点击上方快捷指令试试。</div> : comments.map((c) => <CommentItem key={c.id} c={c} />)}
        </div>
        <form
          className="composer"
          onSubmit={(e) => {
            e.preventDefault();
            sendComment();
          }}
        >
          <div className="composer-box">
            <textarea
              rows={3}
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                  e.preventDefault();
                  sendComment();
                }
              }}
              placeholder="写下评论... 输入 @ 选择助手;每条指令按幂等约束处理"
            />
            {mentionOpen ? (
              <div className="mention-pop">
                {['需求助手', '开发助手', '评审助手', '运维助手'].map((n) => (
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

      {modal?.type === 'task-create' ? <TaskFormModal title="新增任务(人工)" mode="create" onClose={() => setModal(null)} onSubmit={submitTaskCreate} busy={busyAction === 'task-create'} /> : null}
      {modal?.type === 'task-edit' ? (
        <TaskFormModal
          title="编辑任务"
          mode="edit"
          initialTitle={modal.task.title}
          initialSummary={modal.task.summary}
          hint={`需求:${requirement.title} · 当前状态 ${(TASK_STATUS_META[modal.task.status] || [modal.task.status])[0]}${modal.task.bindings.length ? ';已绑定 Issue:投递 outbox issue.update_requested 同步 Gitea 标题/描述' : ';尚未绑定 Issue:仅更新本地草稿'}`}
          onClose={() => setModal(null)}
          onSubmit={(title, summary, setError) => submitTaskEdit(modal.task, title, summary, setError)}
          busy={busyAction === 'task-edit'}
        />
      ) : null}
      {modal?.type === 'task-delete' ? (
        <Modal
          title="删除草稿任务"
          onClose={() => setModal(null)}
          onSubmit={() => submitTaskDelete(modal.task)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setModal(null)}>取消</button>
              <button type="submit" className="btn danger-ghost" disabled={busyAction === 'task-delete'}>确认删除</button>
            </>
          }
        >
          <p>确认删除任务 <b>「{modal.task.title}」</b>?</p>
          <div className="warn-line">仅未绑定仓库 / 未产生 run 或 PR 的草稿任务可删除;删除会写系统评论与审计(<code>task.delete</code>),并从拆解评论的草稿快照中移除。</div>
        </Modal>
      ) : null}
      {modal?.type === 'repo-picker'
        ? (() => {
            const task = tasks.find((t) => t.id === modal.taskId);
            if (!task) return null;
            return (
              <RepoPickerModal
                task={task}
                repos={taskRepoChoices}
                picked={draftUnboundIds(task.id, task)}
                onToggle={(rid) => togglePick(task.id, rid)}
                onClose={() => setModal(null)}
              />
            );
          })()
        : null}
      {modal?.type === 'dispatch' ? (
        <DispatchModal
          tasks={tasks}
          preset={modal.preset}
          onClose={() => setModal(null)}
          onSubmitted={async () => {
            setModal(null);
            toast.info('已派发 @开发助手 run');
            await refresh();
          }}
        />
      ) : null}
    </>
  );
}

function AttachmentRow({ attachments, visionSupported }: { attachments: Attachment[]; visionSupported: boolean }) {
  const [preview, setPreview] = useState<Attachment | null>(null);
  if (!attachments.length) return <div className="att-row"><span className="muted small">无附件</span></div>;
  return (
    <>
      <div className="att-row">
        {attachments.map((a) => {
          const [label, color] = attachmentStatus(a, visionSupported);
          return (
            <button type="button" className="att-chip att-chip-btn" key={a.id} onClick={() => setPreview(a)} title="点击预览附件">
              <span className={`att-kind ${a.kind}`}>{a.kind.toUpperCase().slice(0, 4)}</span>
              <span>{a.filename}</span>
              <span className="muted">{fmtBytes(a.size_bytes)}</span>
              <Badge color={color}>{label}</Badge>
            </button>
          );
        })}
      </div>
      {preview ? <AttachmentPreview a={preview} visionSupported={visionSupported} onClose={() => setPreview(null)} /> : null}
    </>
  );
}

function AttachmentPreview({ a, visionSupported, onClose }: { a: Attachment; visionSupported: boolean; onClose: () => void }) {
  const isImage = a.kind === 'png' || a.kind === 'jpg' || a.kind === 'jpeg' || a.kind === 'webp' || a.mime_type.startsWith('image/');
  const isText = !isImage && (a.kind === 'md' || a.mime_type.startsWith('text/'));
  const [text, setText] = useState('');
  const [loadErr, setLoadErr] = useState('');
  const url = `/api/attachments/${a.id}/content`;
  useEffect(() => {
    if (!isText || !a.has_content) return;
    let alive = true;
    fetch(url, { credentials: 'same-origin' })
      .then((r) => (r.ok ? r.text() : Promise.reject(new Error('load failed'))))
      .then((t) => {
        if (alive) setText(t);
      })
      .catch(() => {
        if (alive) setLoadErr('文本内容加载失败');
      });
    return () => {
      alive = false;
    };
  }, [url, isText, a.has_content]);
  const [label, color] = attachmentStatus(a, visionSupported);
  const missing = <div className="empty small">该示例附件仅保存元数据,没有可预览的文件内容。</div>;
  return (
    <Modal
      title={`附件预览 · ${a.filename}`}
      onClose={onClose}
      footer={<button type="button" className="btn" onClick={onClose}>关闭</button>}
    >
      <div className="att-preview-meta">
        <span className={`att-kind ${a.kind}`}>{a.kind.toUpperCase().slice(0, 4)}</span>
        <span>{a.filename}</span>
        <span className="muted">{fmtBytes(a.size_bytes)}</span>
        <Badge color={color}>{label}</Badge>
      </div>
      {isImage ? (
        a.has_content ? <img className="att-preview-img" src={url} alt={a.filename} /> : missing
      ) : isText ? (
        !a.has_content ? missing : loadErr ? <div className="error-text">{loadErr}</div> : <pre className="att-preview-text">{text || '加载中...'}</pre>
      ) : a.has_content ? (
        <div className="att-preview-file">
          <div className="muted">该类型暂不支持内嵌预览。</div>
          <a className="btn small" href={url} target="_blank" rel="noreferrer">在新窗口打开 / 下载</a>
        </div>
      ) : (
        missing
      )}
    </Modal>
  );
}

function TaskProgressSteps({ task }: { task: Task }) {
  const step1 = task.progress.done || task.progress.pr_submitted ? 'done' : task.status === 'in_progress' ? 'current' : 'pending';
  const step2 = task.progress.done || task.progress.pr_submitted ? 'done' : 'pending';
  return (
    <div className="task-progress">
      <span className={`task-step ${step1}`}>
        <span className="task-step-dot">{step1 === 'done' ? '✓' : '1'}</span>开发
      </span>
      <span className="task-progress-arrow">-&gt;</span>
      <span className={`task-step ${step2}`}>
        <span className="task-step-dot">{step2 === 'done' ? '✓' : '2'}</span>提交 PR
      </span>
    </div>
  );
}

function TaskFormModal({
  title,
  mode,
  initialTitle = '',
  initialSummary = '',
  hint,
  onClose,
  onSubmit,
  busy,
}: {
  title: string;
  mode: 'create' | 'edit';
  initialTitle?: string;
  initialSummary?: string;
  hint?: string;
  onClose: () => void;
  onSubmit: (title: string, summary: string, setError: (s: string) => void) => void;
  busy: boolean;
}) {
  const [t, setT] = useState(initialTitle);
  const [s, setS] = useState(initialSummary);
  const [error, setError] = useState('');
  return (
    <Modal
      title={title}
      onClose={onClose}
      onSubmit={() => onSubmit(t, s, setError)}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '保存中...' : mode === 'edit' ? '保存修改' : '新增任务'}</button>
        </>
      }
    >
      {hint ? <div className="hint">{hint}</div> : null}
      <div className="field">
        <label>任务标题</label>
        <input value={t} onChange={(e) => setT(e.target.value)} placeholder="例如:退款接口支持部分金额与多次退款" autoFocus maxLength={120} />
      </div>
      <div className="field">
        <label>任务说明</label>
        <textarea rows={4} value={s} onChange={(e) => setS(e.target.value)} placeholder="一句话说明范围 / 验收要点;仓库建议可在创建或编辑后调整" maxLength={500} />
      </div>
      {mode === 'edit' ? (
        <ul className="accept-effects">
          <li>仅人类可编辑;已完成/已关闭的任务不可编辑</li>
          <li>编辑写系统评论与审计;若已绑定 open Issue,投递 outbox <code>issue.update_requested</code> 同步 Gitea 标题/描述</li>
          <li>AI 原始建议记录保留;人工修改以「人工已修改」标记;仓库绑定在任务卡片中单独调整</li>
        </ul>
      ) : (
        <div className="hint">人工任务默认 <code>source=manual,status=draft</code>,没有 AI 建议;创建后在任务卡片中手动选择仓库并确认绑定(创建 Issue)。</div>
      )}
    </Modal>
  );
}

function RepoPickerModal({
  task,
  repos,
  picked,
  onToggle,
  onClose,
}: {
  task: Task;
  repos: Repository[];
  picked: string[];
  onToggle: (repoId: string) => void;
  onClose: () => void;
}) {
  const [q, setQ] = useState('');
  const list = useMemo(() => {
    const kw = q.trim().toLowerCase();
    if (!kw) return repos;
    return repos.filter((r) => `${r.name} ${r.full_name} ${r.description} ${r.lang}`.toLowerCase().includes(kw));
  }, [q, repos]);
  return (
    <Modal
      title={`选择绑定仓库 · ${task.title}`}
      onClose={onClose}
      footer={<button type="button" className="btn primary" onClick={onClose}>完成({task.bindings.filter((b) => b.issue_state !== 'failed').length + picked.length} 个仓库)</button>}
    >
      <div className="field">
        <label>搜索仓库(名称 / 描述 / 语言)</label>
        <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="例如 shop-api / Go / 订单" autoFocus />
      </div>
      <div className="repo-pick-list">
        {list.length === 0 ? (
          <div className="empty small">没有匹配的仓库,试试其他关键词</div>
        ) : (
          list.map((r) => {
            const bound = task.bindings.some((b) => b.repository_id === r.id);
            const isPicked = picked.includes(r.id);
            return (
              <label key={r.id} className={`repo-pick-row ${bound ? 'bound' : ''}`}>
                <input type="checkbox" checked={bound || isPicked} disabled={bound} onChange={() => onToggle(r.id)} />
                <div className="repo-pick-main">
                  <div className="repo-pick-name">
                    <span className="mono">{r.name}</span>
                    <span className="repo-pick-lang">{r.lang}</span>
                    {task.suggestion?.repo_id === r.id ? <Badge color="violet">AI 建议 {task.suggestion.score.toFixed(2)}</Badge> : null}
                    {bound ? <Badge color="green">已绑定 Issue</Badge> : null}
                  </div>
                  <div className="muted small">{r.full_name} · {r.description}</div>
                </div>
              </label>
            );
          })
        )}
      </div>
      <div className="hint">可复选多个仓库;每个 (task, repository) 生成一条 Issue 与一个 PR。列表仅包含需求创建时绑定的仓库。</div>
    </Modal>
  );
}

function DispatchModal({
  tasks,
  preset,
  onClose,
  onSubmitted,
}: {
  tasks: Task[];
  preset?: string;
  onClose: () => void;
  onSubmitted: () => void | Promise<void>;
}) {
  const options = useMemo(() => {
    const out: { task: Task; binding: BindingDetail; value: string }[] = [];
    tasks.forEach((t) => {
      t.bindings.forEach((b) => {
        if (b.issue_state === 'open' && !b.active_run_id && !b.open_pr_id) {
          out.push({ task: t, binding: b, value: `${t.id}|${b.repository_id}` });
        }
      });
    });
    return out;
  }, [tasks]);
  const [value, setValue] = useState(preset || options[0]?.value || '');
  const [comment, setComment] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    if (!value) {
      setError('请选择任务与仓库');
      return;
    }
    const [taskId, repoId] = value.split('|');
    setBusy(true);
    setError('');
    try {
      await api(`/api/tasks/${taskId}/runs`, { method: 'POST', body: { repository_id: repoId, comment: comment.trim() || undefined }, idempotencyKey: uidempotencyKey() });
      await onSubmitted();
    } catch (err) {
      const msg = errorText(err);
      setError(msg);
      if (msg.includes('PR #')) toast.warning(msg);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title="派发 @开发助手"
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy || !options.length}>{busy ? '派发中...' : '确认派发'}</button>
        </>
      }
    >
      <div className="field">
        <label>选择任务 + 绑定仓库(单个 binding 对应一次 implement run)</label>
        <select value={value} onChange={(e) => setValue(e.target.value)}>
          {options.length === 0 ? <option value="">没有可派发的绑定</option> : null}
          {options.map((o) => (
            <option key={o.value} value={o.value}>
              {o.binding.repository_name} · {o.task.title}(Issue #{o.binding.issue_number})
            </option>
          ))}
        </select>
      </div>
      <div className="field">
        <label>评论(可选)</label>
        <textarea rows={3} value={comment} onChange={(e) => setComment(e.target.value)} placeholder="未输入时自动生成「@开发助手 实现任务 -> 仓库」" />
      </div>
      <div className="hint">同一 task+binding 同时只允许 1 个活跃 implement run;Agent 在无凭证沙箱中执行,patch 由宿主回收后 push 开 PR。</div>
    </Modal>
  );
}

// Task deep-link redirect
export function TaskRedirectPage() {
  const { id = '' } = useParams();
  const { data } = useQuery({
    queryKey: ['task', id],
    queryFn: () => api<Task>(`/api/tasks/${id}`),
    enabled: !!id,
  });
  if (!data) return <div className="card empty">正在跳转到任务所属需求...</div>;
  return (
    <div className="card empty">
      任务「{data.title}」属于需求 <Link to={`/requirements/${data.requirement_id}`}>{data.requirement_id}</Link>。
    </div>
  );
}
