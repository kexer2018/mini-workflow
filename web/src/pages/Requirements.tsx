import { useEffect, useMemo, useRef, useState } from 'react';
import type { ClipboardEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, errorText, uidempotencyKey } from '../api';
import { useCommentTimeline } from '../useComments';
import type {
  Assistant,
  Attachment,
  BindingDetail,
  Comment,
  Repository,
  RequirementDetail,
  RequirementListItem,
  RunBoard,
  Task,
} from '../types';
import { CommentItem } from '../CommentView';
import {
  Badge,
  HelpTip,
  Icon,
  Markdown,
	LIST_PAGE_SIZE,
	Modal,
	PageHead,
	Pager,
	REQ_STATUS_LABEL,
	TASK_STATUS_META,
	attachmentStatus,
	fmtBytes,
	fmtDateTime,
	fmtTimeoutSec,
	timeoutSourceLabel,
	toast,
} from '../ui';

type RequirementsResponse = { items: RequirementListItem[]; total: number; page: number; page_size: number };
type DetailResponse = RequirementDetail;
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
  const [editDetail, setEditDetail] = useState<RequirementDetail | null>(null);
  const [deleteReq, setDeleteReq] = useState<RequirementListItem | null>(null);
  const [reqBusy, setReqBusy] = useState(false);
  const [reqError, setReqError] = useState('');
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
        `/api/requirements?q=${encodeURIComponent(query)}&page=${page}&page_size=${LIST_PAGE_SIZE}`,
      ),
  });
  const items = data?.items || [];
  const total = data?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / LIST_PAGE_SIZE));
  const resetSearch = () => {
    setSearchInput('');
    setQuery('');
    setPage(1);
  };
  const openEditReq = async (req: RequirementListItem) => {
    try {
      const d = await api<RequirementDetail>(`/api/requirements/${req.id}`);
      setReqError('');
      setEditDetail(d);
    } catch (err) {
      toast.error(errorText(err));
    }
  };
  const confirmDeleteReq = () => {
    if (!deleteReq) return;
    setReqBusy(true);
    setReqError('');
    api(`/api/requirements/${deleteReq.id}`, { method: 'DELETE', idempotencyKey: uidempotencyKey() })
      .then(async () => {
        toast.success('需求已删除');
        qc.invalidateQueries({ queryKey: ['requirements'] });
        qc.invalidateQueries({ queryKey: ['summary'] });
        setDeleteReq(null);
      })
      .catch((err) => setReqError(errorText(err)))
      .finally(() => setReqBusy(false));
  };
  return (
    <>
      <PageHead
        title="需求"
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
              <div key={req.id} className="card req-row">
                <Link className="req-row-main" to={`/requirements/${req.id}`}>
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
                </Link>
                <div className="req-row-side">
                  <div className="req-row-side-top">
                    <span className="mono req-row-id">{req.id}</span>
                    <span className="req-row-time">{req.author.name} · {fmtDateTime(req.created_at)}</span>
                  </div>
                  {req.counts.tasks === 0 ? (
                    <div className="req-row-actions">
                      <button type="button" className="btn small ghost" onClick={() => { void openEditReq(req); }}>编辑</button>
                      <button type="button" className="btn small danger-ghost" onClick={() => { setReqError(''); setDeleteReq(req); }}>删除</button>
                    </div>
                  ) : null}
                </div>
              </div>
            );
          })}
        </div>
      )}
      <Pager standalone page={page} totalPages={pages} total={data?.total ?? 0} pageSize={data?.page_size ?? LIST_PAGE_SIZE} onChange={setPage} />
      {open ? (
        <RequirementFormModal
          mode="create"
          onClose={() => setOpen(false)}
          onSaved={(detail) => {
            qc.invalidateQueries({ queryKey: ['requirements'] });
            qc.invalidateQueries({ queryKey: ['summary'] });
            setOpen(false);
            navigate(`/requirements/${detail.requirement.id}`);
          }}
        />
      ) : null}
      {editDetail ? (
        <RequirementFormModal
          mode="edit"
          requirementId={editDetail.requirement.id}
          initialTitle={editDetail.requirement.title}
          initialBody={editDetail.requirement.body_md || ''}
          initialSelections={(editDetail.repos || []).map((r) => ({
            repo_id: r.id,
            branches: r.bound_branches?.length ? r.bound_branches : [r.default_branch],
          }))}
          initialAttachments={editDetail.attachments || []}
          onClose={() => setEditDetail(null)}
          onSaved={(detail) => {
            qc.invalidateQueries({ queryKey: ['requirements'] });
            qc.invalidateQueries({ queryKey: ['requirement', detail.requirement.id] });
            qc.invalidateQueries({ queryKey: ['summary'] });
            setEditDetail(null);
          }}
        />
      ) : null}
      {deleteReq ? (
        <Modal
          title="删除需求"
          onClose={() => setDeleteReq(null)}
          onSubmit={confirmDeleteReq}
          error={reqError}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setDeleteReq(null)}>取消</button>
              <button type="submit" className="btn danger-ghost" disabled={reqBusy}>{reqBusy ? '删除中...' : '确认删除'}</button>
            </>
          }
        >
          <p>确认删除需求 <b>「{deleteReq.title}」</b>？</p>
          <div className="warn-line">删除后附件与评论一并移除；已拆解的需求不可删除。</div>
        </Modal>
      ) : null}
    </>
  );
}

type RepoSelection = { repo_id: string; branches: string[] };

function RequirementFormModal({
  mode,
  requirementId,
  initialTitle = '',
  initialBody = '',
  initialSelections = [],
  initialAttachments = [],
  onClose,
  onSaved,
}: {
  mode: 'create' | 'edit';
  requirementId?: string;
  initialTitle?: string;
  initialBody?: string;
  initialSelections?: RepoSelection[];
  initialAttachments?: Attachment[];
  onClose: () => void;
  onSaved: (d: RequirementDetail) => void;
}) {
  const [title, setTitle] = useState(initialTitle);
  const [body, setBody] = useState(initialBody);
  const [files, setFiles] = useState<File[]>([]);
  const [selections, setSelections] = useState<RepoSelection[]>(initialSelections);
  const [existingAtts, setExistingAtts] = useState<Attachment[]>(initialAttachments);
  const [removedAttIds, setRemovedAttIds] = useState<string[]>([]);
  const [assocOpen, setAssocOpen] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const { data: reposData, refetch: refetchRepos } = useQuery({
    queryKey: ['repos'],
    queryFn: () => api<ReposResponse>('/api/repos?include=branches,prs'),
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
  const submit = async () => {
    if (!title.trim()) {
      setError('请填写需求标题');
      return;
    }
    if (!selections.length) {
      setError('请至少绑定一个代码仓库');
      return;
    }
    if (selections.some((s) => s.branches.length === 0)) {
      setError('请为每个仓库选择至少一个分支');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const fd = new FormData();
      fd.append('title', title.trim());
      fd.append('body_md', body);
      fd.append('repo_bindings', JSON.stringify(selections));
      files.forEach((f) => fd.append('files', f, f.name));
      if (mode === 'edit' && removedAttIds.length) {
        fd.append('remove_attachment_ids', JSON.stringify(removedAttIds));
      }
      const url = mode === 'create' ? '/api/requirements' : `/api/requirements/${requirementId}`;
      const detail = await api<RequirementDetail>(url, {
        method: mode === 'create' ? 'POST' : 'PATCH',
        formData: fd,
        idempotencyKey: uidempotencyKey(),
      });
      toast.success(mode === 'create' ? '需求已创建' : '需求已更新');
      onSaved(detail);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
    <Modal
      title={mode === 'create' ? '新建需求' : '编辑需求'}
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>
            {mode === 'create' ? (busy ? '创建中...' : '创建需求') : (busy ? '保存中...' : '保存修改')}
          </button>
        </>
      }
    >
      <div className="field">
        <label>标题</label>
        <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="例如:订单退款流程支持部分退款" autoFocus />
      </div>
      <div className="field">
        <label>关联代码仓库<HelpTip text="AI 拆解只会在已关联仓库内匹配" /></label>
        <div className="req-repo-assoc">
          {selections.length === 0 ? <span className="muted small">尚未添加代码仓库</span> : null}
          {selections.map((s) => {
            const repo = repoOptions.find((r) => r.id === s.repo_id);
            return (
              <span className="repo-pick-chip" key={s.repo_id}>
                <span className="mono">{repo?.name || s.repo_id} · {s.branches.join(', ')}</span>
                <button type="button" className="chip-x" title="移除" onClick={() => setSelections((prev) => prev.filter((x) => x.repo_id !== s.repo_id))}>×</button>
              </span>
            );
          })}
          <button type="button" className="btn small" onClick={() => setAssocOpen(true)}>选择仓库与分支</button>
        </div>
      </div>
      <div className="field">
        <label>需求描述<HelpTip text="支持文本 / Markdown;可直接粘贴图片作为附件" /></label>
        <textarea rows={5} value={body} onChange={(e) => setBody(e.target.value)} onPaste={onPasteImage} placeholder="请输入需求描述" />
      </div>
      <div className="field">
        <label>附件与图片<HelpTip text="支持 .md / .pdf / .docx / png / jpg,单个文件不超过 20MB" /></label>
        <div className="att-inputs">
          <button type="button" className="btn small" onClick={() => fileRef.current?.click()}>上传文档 / 图片</button>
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
        </div>
        {existingAtts.length > 0 || files.length > 0 ? (
          <div className="att-row" style={{ marginTop: 8 }}>
            {existingAtts.map((a) => (
              <span className="att-chip" key={a.id}>
                <span className={`att-kind ${a.kind}`}>{a.kind.toUpperCase().slice(0, 4)}</span>
                {a.filename} <span className="muted">{fmtBytes(a.size_bytes)}</span>
                <button
                  type="button"
                  className="x-btn"
                  aria-label="移除附件"
                  onClick={() => {
                    setExistingAtts((prev) => prev.filter((x) => x.id !== a.id));
                    setRemovedAttIds((prev) => [...prev, a.id]);
                  }}
                >✕</button>
              </span>
            ))}
            {files.map((f, idx) => (
              <span className="att-chip" key={`${f.name}-${idx}`}>
                <span className="att-kind">{f.name.split('.').pop()?.toUpperCase().slice(0, 4) || 'FILE'}</span>
                {f.name} <span className="muted">{fmtBytes(f.size)}</span>
                <button type="button" className="x-btn" aria-label="移除附件" onClick={() => setFiles(files.filter((_, i) => i !== idx))}>✕</button>
              </span>
            ))}
          </div>
        ) : null}
      </div>
    </Modal>
    {assocOpen ? (
      <RepoAssociationModal
        repos={repoOptions}
        value={selections}
        onConfirm={(next) => {
          setSelections(next);
          setAssocOpen(false);
        }}
        onClose={() => setAssocOpen(false)}
        onRefresh={() => { void refetchRepos(); }}
      />
    ) : null}
    </>
  );
}

function RepoAssociationModal({
  repos,
  value,
  onConfirm,
  onClose,
  onRefresh,
}: {
  repos: Repository[];
  value: RepoSelection[];
  onConfirm: (next: RepoSelection[]) => void;
  onClose: () => void;
  onRefresh: () => void;
}) {
  const [draft, setDraft] = useState<RepoSelection[]>(value);
  const [activeId, setActiveId] = useState(value[0]?.repo_id || repos[0]?.id || '');
  const [repoQuery, setRepoQuery] = useState('');
  const [branchQuery, setBranchQuery] = useState('');
  const repoList = useMemo(() => {
    const kw = repoQuery.trim().toLowerCase();
    if (!kw) return repos;
    return repos.filter((r) => `${r.name} ${r.full_name} ${r.description} ${r.lang}`.toLowerCase().includes(kw));
  }, [repoQuery, repos]);
  const activeRepo = repoList.find((r) => r.id === activeId) || repoList[0] || null;
  const current = activeRepo ? draft.find((s) => s.repo_id === activeRepo.id) : undefined;
  const branches = useMemo(() => {
    const list = activeRepo?.branches || [];
    const kw = branchQuery.trim().toLowerCase();
    return kw ? list.filter((b) => b.toLowerCase().includes(kw)) : list;
  }, [activeRepo, branchQuery]);
  const selectedCount = draft.reduce((n, s) => n + s.branches.length, 0);
  const selectedIn = (repoId: string) => draft.find((s) => s.repo_id === repoId)?.branches || [];
  const setRepoBranches = (repoId: string, next: string[]) => {
    setDraft((prev) => {
      if (next.length === 0) return prev.filter((s) => s.repo_id !== repoId);
      return prev.some((s) => s.repo_id === repoId)
        ? prev.map((s) => (s.repo_id === repoId ? { repo_id: repoId, branches: next } : s))
        : [...prev, { repo_id: repoId, branches: next }];
    });
  };
  const toggleBranch = (repoId: string, branch: string) => {
    const picked = selectedIn(repoId);
    setRepoBranches(repoId, picked.includes(branch) ? picked.filter((b) => b !== branch) : [...picked, branch]);
  };
  const allVisibleSelected = !!activeRepo && branches.length > 0 && branches.every((b) => selectedIn(activeRepo.id).includes(b));
  const toggleAllVisible = () => {
    if (!activeRepo) return;
    const picked = selectedIn(activeRepo.id);
    setRepoBranches(activeRepo.id, allVisibleSelected ? picked.filter((b) => !branches.includes(b)) : [...picked, ...branches.filter((b) => !picked.includes(b))]);
  };
  return (
    <Modal
      title="关联代码仓库"
      onClose={onClose}
      wide
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="button" className="btn primary" disabled={selectedCount === 0} onClick={() => onConfirm(draft)}>
            添加{selectedCount > 0 ? ` ${selectedCount} 项` : ''}
          </button>
        </>
      }
    >
      <div className="assoc-layout">
        <div className="assoc-pane assoc-repos">
          <div className="assoc-toolbar">
            <div className="assoc-search-box">
              <Icon name="search" />
              <input value={repoQuery} onChange={(e) => setRepoQuery(e.target.value)} placeholder="搜索代码仓库" aria-label="搜索代码仓库" autoFocus />
            </div>
            <button type="button" className="btn small icon-btn" onClick={onRefresh} title="刷新仓库与分支" aria-label="刷新仓库与分支">
              <Icon name="refresh" />
            </button>
          </div>
          <div className="assoc-list">
            {repoList.length === 0 ? (
              <div className="assoc-empty">
                <Icon name="repo" />
                <span>{repos.length === 0 ? '暂无可关联的代码仓库，请先在 Gitea 创建仓库后刷新' : '没有匹配的代码仓库'}</span>
              </div>
            ) : (
              repoList.map((r) => {
                const picked = selectedIn(r.id).length;
                const active = activeRepo?.id === r.id;
                return (
                  <button
                    type="button"
                    key={r.id}
                    className={`assoc-repo ${active ? 'active' : ''}`}
                    aria-pressed={active}
                    onClick={() => {
                      setActiveId(r.id);
                      setBranchQuery('');
                    }}
                  >
                    <span className="assoc-repo-icon"><Icon name="repo" /></span>
                    <span className="assoc-repo-info">
                      <span className="assoc-repo-name mono">{r.name}</span>
                      <span className="assoc-repo-desc">{r.description || r.full_name}</span>
                    </span>
                    {picked > 0 ? <span className="assoc-repo-count" title={`已选 ${picked} 个分支`}>{picked}</span> : null}
                  </button>
                );
              })
            )}
          </div>
        </div>
        <div className="assoc-pane assoc-branches">
          {!activeRepo ? (
            <div className="assoc-empty">
              <Icon name="branch" />
              <strong>先选择一个代码仓库</strong>
              <span>在左侧选择仓库后，挑选要关联的分支或标签</span>
            </div>
          ) : (
            <>
              <div className="assoc-pane-head">
                <div className="assoc-pane-title">
                  <h3 className="mono">{activeRepo.name}</h3>
                  {activeRepo.lang ? <Badge color="blue">{activeRepo.lang}</Badge> : null}
                  <span className="mono muted small">{activeRepo.full_name}</span>
                </div>
                {activeRepo.description ? <p className="assoc-pane-desc">{activeRepo.description}</p> : null}
              </div>
              <div className="assoc-branch-bar">
                <div className="assoc-search-box">
                  <Icon name="search" />
                  <input value={branchQuery} onChange={(e) => setBranchQuery(e.target.value)} placeholder="搜索分支 / 标签" aria-label="搜索分支或标签" />
                </div>
                {branches.length > 0 ? (
                  <button type="button" className="assoc-link-btn" onClick={toggleAllVisible}>
                    {allVisibleSelected ? '取消全选' : '全选'}
                  </button>
                ) : null}
              </div>
              <div className="assoc-list">
                {branches.length === 0 ? (
                  <div className="assoc-empty">
                    <Icon name="branch" />
                    <span>没有匹配的分支 / 标签</span>
                  </div>
                ) : (
                  branches.map((br) => {
                    const on = selectedIn(activeRepo.id).includes(br);
                    return (
                      <label key={br} className={`assoc-branch ${on ? 'on' : ''}`}>
                        <input type="checkbox" className="assoc-check" checked={on} onChange={() => toggleBranch(activeRepo.id, br)} />
                        <Icon name="branch" />
                        <span className="assoc-branch-name mono">{br}</span>
                        {br === activeRepo.default_branch ? <span className="assoc-default">默认</span> : null}
                      </label>
                    );
                  })
                )}
              </div>
            </>
          )}
        </div>
      </div>
      <div className="assoc-tray">
        <div className="assoc-tray-head">
          <span className="assoc-tray-title">已选 <strong>{selectedCount}</strong> 项</span>
          {selectedCount > 0 ? (
            <button type="button" className="assoc-link-btn" onClick={() => setDraft([])}>清空</button>
          ) : null}
        </div>
        {selectedCount === 0 ? (
          <span className="assoc-tray-hint">从右侧勾选要关联的分支或标签，可跨多个仓库选择</span>
        ) : (
          <div className="assoc-chips">
            {draft.flatMap((s) =>
              s.branches.map((br) => {
                const repo = repos.find((r) => r.id === s.repo_id);
                return (
                  <span className="repo-pick-chip" key={`${s.repo_id}-${br}`}>
                    <span className="mono">{repo?.name || s.repo_id} · {br}</span>
                    <button type="button" className="chip-x" title="移除" aria-label={`移除 ${repo?.name || s.repo_id} ${br}`} onClick={() => toggleBranch(s.repo_id, br)}>×</button>
                  </span>
                );
              }),
            )}
          </div>
        )}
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
  | { type: 'req-edit' }
  | { type: 'req-delete' }
  | null;

export function RequirementDetailPage() {
  const { id = '' } = useParams();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [modal, setModal] = useState<ModalState>(null);
  const [draftPicks, setDraftPicks] = useState<Record<string, string[]>>({});
  const [draft, setDraft] = useState('');
  const [mentionOpen, setMentionOpen] = useState(false);
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [reqBusy, setReqBusy] = useState(false);
	const [reqError, setReqError] = useState('');

  const { data, isLoading, error } = useQuery({
    queryKey: ['requirement', id],
    queryFn: () => api<DetailResponse>(`/api/requirements/${id}`),
    enabled: !!id,
  });
	const {
		comments,
		activityCount,
		hasMore: commentsHasMore,
		loadingOlder,
		loadOlder: loadOlderComments,
		hasActiveStream,
	} = useCommentTimeline(
		['comments', 'requirement', id],
		id ? `requirement_id=${encodeURIComponent(id)}` : '',
		id,
	);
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
  const { data: runsData } = useQuery({
    queryKey: ['runs'],
    queryFn: () => api<RunBoard>('/api/runs?view=board&running_page=1&running_page_size=100&queued_page=1&queued_page_size=100&terminal_page=1&terminal_page_size=1'),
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
	const commentCount = requirement.counts.comments;
  const activeRuns = [...(runsData?.running || []), ...(runsData?.queued || [])].filter((r) => r.requirement_id === id);
  const [statusLabel, statusColor] = REQ_STATUS_LABEL[requirement.display_status] || [requirement.display_status, 'slate'];
  const submitted = progress.submitted_pr;

  // 绑定确认后仓库即锁定;仅未绑定的草稿任务可调整待确认仓库。
  const pickedForTask = (task: Task): string[] => {
    if (task.bindings.length > 0) return [];
    return draftPicks[task.id] !== undefined ? draftPicks[task.id] : task.suggestion ? [task.suggestion.repo_id] : [];
  };
  const draftUnboundIds = (taskId: string, task: Task) =>
    pickedForTask(task).filter((rid) => !task.bindings.some((b) => b.repository_id === rid));
  const pendingBindings = tasks.reduce((sum, t) => sum + draftUnboundIds(t.id, t).length, 0);

  const togglePick = (taskId: string, repoId: string) => {
    const task = tasks.find((t) => t.id === taskId);
    if (!task || task.bindings.length > 0 || task.bindings.some((b) => b.repository_id === repoId)) return;
    setDraftPicks((prev) => {
      const cur = prev[taskId] !== undefined ? prev[taskId] : task.suggestion ? [task.suggestion.repo_id] : [];
      return { ...prev, [taskId]: cur.includes(repoId) ? cur.filter((x) => x !== repoId) : [...cur, repoId] };
    });
  };
  const adoptAllSuggestions = () => {
    let adopted = 0;
    const next = { ...draftPicks };
    tasks.forEach((t) => {
      if (!t.suggestion || t.bindings.length > 0) return;
      const repoId = t.suggestion.repo_id;
      if (t.bindings.some((b) => b.repository_id === repoId)) return;
      const cur = next[t.id] || [];
      if (!cur.includes(repoId)) {
        next[t.id] = [...cur, repoId];
        adopted++;
      }
    });
    setDraftPicks(next);
    toast(adopted ? `已采纳 ${adopted} 条 AI 建议,可继续手动调整` : '没有新的 AI 建议可采纳');
  };
  const submitBindings = (
    items: { task_id: string; repository_ids: string[] }[],
    actionKey: string,
    clearedTaskIds: string[],
  ) =>
    run(actionKey, async () => {
      if (!items.length) {
        toast.info('没有新的绑定需要创建');
        return;
      }
      await api(`/api/requirements/${id}/bindings`, { method: 'POST', body: { items }, idempotencyKey: uidempotencyKey() });
      setDraftPicks((prev) => {
        const next = { ...prev };
        for (const taskId of clearedTaskIds) delete next[taskId];
        return next;
      });
      toast.info(`已提交 ${items.reduce((n, it) => n + it.repository_ids.length, 0)} 条绑定,正在创建 Issue...`);
      await refresh();
    });
  const confirmBindings = () => {
    const items = tasks
      .map((t) => ({ task_id: t.id, repository_ids: draftUnboundIds(t.id, t) }))
      .filter((it) => it.repository_ids.length > 0);
    void submitBindings(items, 'bindings', items.map((it) => it.task_id));
  };
  const confirmTaskBinding = (task: Task) => {
    const repositoryIds = draftUnboundIds(task.id, task);
    if (!repositoryIds.length) return;
    void submitBindings([{ task_id: task.id, repository_ids: repositoryIds }], `bind-${task.id}`, [task.id]);
  };
  const bindingsBusy = busyAction === 'bindings' || (typeof busyAction === 'string' && busyAction.startsWith('bind-'));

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
      else if (binds.some((x) => x.b.issue_state === 'creating')) toast.info('Issue 正在创建中,请稍候再派发');
      else if (binds.some((x) => x.b.issue_state === 'failed')) toast.warning('存在创建失败的 Issue,请先在任务卡片重试同步');
      else toast.info('所有绑定的开发 run 都在进行中、已有 PR 或 Issue 已关闭');
      return;
    }
    setModal({ type: 'dispatch', preset: `${options[0].task.id}|${options[0].binding.repository_id}` });
  };

  const syncIssues = (taskId: string) =>
    run(`sync-${taskId}`, async () => {
      await api(`/api/tasks/${taskId}/sync-issues`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.info('已重试同步 Issue,正在创建中');
      await refresh();
    });

  const submitTaskEdit = (task: Task, title: string, summary: string, timeoutSec: number, setError: (s: string) => void) => {
    if (!title.trim()) {
      setError('请填写任务标题');
      return;
    }
    setBusyAction('task-edit');
    api<{ task: Task }>(`/api/tasks/${task.id}`, { method: 'PATCH', body: { title: title.trim(), summary: summary.trim(), test_timeout_sec: timeoutSec }, idempotencyKey: uidempotencyKey() })
      .then(async (res) => {
        const bound = res.task.bindings.length > 0;
        toast.success(bound ? '任务已更新,关联 Issue 将同步最新标题/描述' : '任务已更新');
        setModal(null);
        await refresh();
      })
      .catch((err) => setError(errorText(err)))
      .finally(() => setBusyAction(null));
  };

  const submitTaskCreate = (title: string, summary: string, timeoutSec: number, setError: (s: string) => void) => {
    if (!title.trim()) {
      setError('请填写任务标题');
      return;
    }
    setBusyAction('task-create');
    api<{ task: Task }>(`/api/requirements/${id}/tasks`, { method: 'POST', body: { title: title.trim(), summary: summary.trim(), test_timeout_sec: timeoutSec }, idempotencyKey: uidempotencyKey() })
      .then(async () => {
        toast.success('已新增草稿任务');
        setModal(null);
        await refresh();
      })
      .catch((err) => setError(errorText(err)))
      .finally(() => setBusyAction(null));
  };

  const confirmDeleteReq = () => {
    setReqBusy(true);
    setReqError('');
    api(`/api/requirements/${id}`, { method: 'DELETE', idempotencyKey: uidempotencyKey() })
      .then(async () => {
        toast.success('需求已删除');
        qc.invalidateQueries({ queryKey: ['requirements'] });
        qc.invalidateQueries({ queryKey: ['summary'] });
        navigate('/requirements');
      })
      .catch((err) => setReqError(errorText(err)))
      .finally(() => setReqBusy(false));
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
      <div className="page-head">
        <div>
          <div className="eyebrow"><Icon name="req" /> 需求 / 详情</div>
          <h1>{requirement.title}</h1>
          <p>由 {requirement.author.name} 创建 · {fmtDateTime(requirement.created_at)} · {requirementRepos.length} 个仓库 · {tasks.length} 个任务</p>
        </div>
        <div className="head-actions">
          {data.can_edit ? (
            <>
              <button type="button" className="btn small" onClick={() => setModal({ type: 'req-edit' })}>编辑</button>
              <button type="button" className="btn small danger-ghost" onClick={() => { setReqError(''); setModal({ type: 'req-delete' }); }}>删除</button>
            </>
          ) : null}
          <button type="button" className="btn primary" onClick={openDispatch}>
            <Icon name="spark" />派发开发助手
          </button>
        </div>
      </div>

      <div className="req-layout">
        <div className="req-main">
          <section className="panel req-summary">
            <div className="req-tags" style={{ marginTop: 0 }}>
              <Badge color={statusColor}>{statusLabel}</Badge>
              <span className="badge slate mono">{requirement.id}</span>
              {tasks.length === 0 ? <span className="badge violet">待拆解</span> : <span className="badge blue">任务 {tasks.length}</span>}
              {(['draft', 'open', 'in_progress', 'in_review', 'done'] as const).map((st) => {
                const count = progress.counts[st] || 0;
                if (!count) return null;
                const [label, color] = TASK_STATUS_META[st];
                return <Badge key={st} color={color}>{label} {count}</Badge>;
              })}
            </div>
            <div className="req-body"><Markdown text={requirement.body_md || requirement.excerpt} /></div>
            <AttachmentRow attachments={attachments} visionSupported={!!reqAsst?.supports_vision} />
            <div className="req-tags">
              {requirementRepos.length ? requirementRepos.map((r) => (
                <span className="badge green" key={r.id} title={r.description}>
                  <Icon name="check" /> {r.name} · {r.bound_branches?.length ? r.bound_branches.join(', ') : r.default_branch}
                </span>
              )) : <span className="muted small">未绑定仓库</span>}
            </div>
            <div className="progress-row">
              <span className="progress-label">任务进度 {submitted}/{progress.total} 已提交 PR</span>
              <div className="progress-bar"><span style={{ width: `${Math.min(100, progress.percent || 0)}%` }} /></div>
              <span className="progress-val">{progress.percent || 0}%</span>
            </div>
          </section>

      {tasks.length === 0 ? (
        <div className="hint-banner">
          暂无任务，点击下方「@需求助手 拆解需求」开始，或
          <button type="button" className="link-btn" onClick={() => setModal({ type: 'task-create' })}>手动新增任务</button>。
        </div>
      ) : null}

      {tasks.length > 0 ? (
        <section className="panel section tasks-panel" id="tasks-section">
          <div className="card-head">
            <div>
              <h2>任务拆解与仓库绑定</h2>
            </div>
            <div className="head-actions">
              <button type="button" className="btn small" onClick={() => setModal({ type: 'task-create' })}>+ 新增任务</button>
              <button type="button" className="btn small" onClick={adoptAllSuggestions}>采纳全部 AI 建议</button>
              <button type="button" className="btn primary small" onClick={confirmBindings} disabled={pendingBindings === 0 || bindingsBusy}>
                {busyAction === 'bindings' ? '提交中...' : `确认全部绑定并创建 Issue${pendingBindings ? ` (${pendingBindings})` : ''}`}
              </button>
            </div>
          </div>
          <div className="task-list">
            {tasks.map((t, idx) => {
              const [stLabel, stColor] = TASK_STATUS_META[t.status] || [t.status, 'slate'];
              const draftUnbound = draftUnboundIds(t.id, t);
              const editable = t.status !== 'done' && t.status !== 'closed';
              const deletable = t.bindings.length === 0;
              const locked = t.bindings.length > 0;
              return (
                <div className={`task-row ${locked ? 'is-bound' : 'is-unbound'}`} key={t.id}>
                  <div className="task-main">
                    <div className="task-head">
                      <div className="task-index">
                        <span className="task-index-num">T{String(idx + 1).padStart(2, '0')}</span>
                        <span className="task-index-line" />
                      </div>
                      <div className="task-head-body">
                        <div className="task-title-row">
                          <span className="task-title">{t.title}</span>
                          <Badge color={stColor}>{stLabel}</Badge>
                          {t.source === 'manual' ? <Badge color="blue">人工新增</Badge> : null}
                          {t.human_edited ? <Badge color="slate">人工已修改</Badge> : null}
                          {(() => {
                            const sec = t.test_timeout_sec || 0;
                            const src = t.test_timeout_source || '';
                            const text = sec <= 0
                              ? '测试超时 继承默认'
                              : `测试超时 ${src === 'ai' ? 'AI 建议 ' : src === 'manual' ? '手动 ' : src === 'suggested' ? '建议 ' : ''}${fmtTimeoutSec(sec)}`;
                            const cls = `task-timeout-chip ${sec <= 0 ? 'is-inherit' : `is-${src || 'default'}`}`;
                            const hint = t.test_timeout_reason || (sec <= 0 ? '未设置任务超时,将继承全局默认' : '点击修改测试超时');
                            if (!editable) return <span className={cls} title={hint}>{text}</span>;
                            return (
                              <button
                                type="button"
                                className={`${cls} task-timeout-btn`}
                                onClick={() => setModal({ type: 'task-edit', task: t })}
                                title={hint}
                              >
                                {text}
                                <span className="task-timeout-edit">修改</span>
                              </button>
                            );
                          })()}
                          {editable || deletable ? (
                            <span className="task-row-actions">
                              {editable ? (
                                <button type="button" className="btn small ghost task-mini-btn" onClick={() => setModal({ type: 'task-edit', task: t })} title="编辑任务标题、说明与测试超时">
                                  <Icon name="task" />编辑
                                </button>
                              ) : null}
                              {deletable ? (
                                <button type="button" className="btn small ghost task-mini-btn" onClick={() => setModal({ type: 'task-delete', task: t })} title="删除未绑定仓库的草稿任务">
                                  <Icon name="trash" />删除
                                </button>
                              ) : null}
                            </span>
                          ) : null}
                        </div>
                        <div className="task-sub">{t.summary}</div>
                      </div>
                    </div>
                    {t.body_md && t.body_md !== t.summary ? (
                      <details className="task-detail">
                        <summary>验收标准、范围与证据</summary>
                        <div className="task-detail-body"><Markdown text={t.body_md} /></div>
                      </details>
                    ) : null}
                    <TaskProgressSteps task={t} />
                    <div className={`task-bind-panel ${locked ? 'is-locked' : draftUnbound.length ? 'is-pending' : 'is-empty'}`}>
                      <div className="task-bind-head">
                        <span className="task-bind-label"><Icon name="repo" />仓库绑定</span>
                        <span className={`task-bind-state ${locked ? 'is-locked' : draftUnbound.length ? 'is-pending' : ''}`}>
                          {locked ? '已锁定' : draftUnbound.length ? `待确认 · ${draftUnbound.length}` : '未选择'}
                        </span>
                      </div>
                      {locked ? (
                        <div className="task-bind-locked">
                          {t.bindings.map((b) => (
                            <span className="repo-lock-chip" key={b.id}>
                              <Icon name="issue" />
                              <span className="mono">{b.repository_name}</span>
                              <span className="repo-lock-meta">#{b.issue_number || '…'}</span>
                            </span>
                          ))}
                          <span className="task-bind-hint">Issue 创建后绑定锁定，不可更换仓库</span>
                        </div>
                      ) : (
                        <>
                          <div className="task-bind-chips">
                            {draftUnbound.map((rid) => (
                              <span className="repo-pick-chip" key={rid}>
                                <span className="mono">{repoName(rid)}</span>
                                {t.suggestion?.repo_id === rid ? <span className="suggest-mini">AI 建议</span> : null}
                                <button type="button" className="chip-x" title="移除" onClick={() => togglePick(t.id, rid)}>×</button>
                              </span>
                            ))}
                            {draftUnbound.length === 0 ? <span className="task-bind-empty">还没有选择仓库</span> : null}
                            <button type="button" className="repo-add-btn" onClick={() => setModal({ type: 'repo-picker', taskId: t.id })}>
                              <Icon name="plus" />{draftUnbound.length ? '调整仓库' : '选择仓库'}
                            </button>
                          </div>
                          <div className="task-bind-actions">
                            <span className="task-bind-hint">确认后自动创建 Issue，绑定后不可更改</span>
                            {draftUnbound.length > 0 ? (
                              <button
                                type="button"
                                className="btn small primary task-bind-confirm"
                                onClick={() => confirmTaskBinding(t)}
                                disabled={bindingsBusy}
                              >
                                {busyAction === `bind-${t.id}` ? '提交中...' : `确认绑定 · 创建 Issue${draftUnbound.length > 1 ? ` (${draftUnbound.length})` : ''}`}
                              </button>
                            ) : null}
                          </div>
                        </>
                      )}
                    </div>
                    {t.suggestion ? (
                      <div className={`suggestion-card ${locked ? 'is-locked' : ''}`}>
                        <div className="suggestion-rail"><Icon name="spark" /></div>
                        <div className="suggestion-content">
                          <div className="suggestion-head">
                            <span className="suggestion-label">AI 拆解建议</span>
                            <span className="suggestion-repo mono">{t.suggestion.repo_name}</span>
                            <span className="suggestion-score">置信度 {t.suggestion.score.toFixed(2)}</span>
                          </div>
                          <div className="suggestion-reason">{t.suggestion.reason}</div>
                        </div>
                      </div>
                    ) : (
                      <div className="suggestion-card is-manual">
                        <div className="suggestion-rail"><Icon name="task" /></div>
                        <div className="suggestion-content">
                          <div className="suggestion-reason">人工新增任务 · 暂无仓库建议</div>
                        </div>
                      </div>
                    )}
                  </div>
                  <div className="task-side">
                    <div className="task-side-head">
                      <span className="task-side-label">ISSUE / 派发</span>
                      <span className={`task-side-state ${locked ? 'is-live' : ''}`}>{locked ? '已连接' : '待绑定'}</span>
                    </div>
                    {locked ? (
                      t.bindings.map((b) => {
                        const issueLabel = `${b.repository_name}#${b.issue_number || '…'}`;
                        let stBadge: [string, string];
                        if (b.issue_state === 'closed') stBadge = ['已完成', 'green'];
                        else if (b.issue_state === 'creating') stBadge = ['创建 Issue 中...', 'amber'];
                        else if (b.issue_state === 'failed') stBadge = ['创建失败', 'red'];
                        else if (b.open_pr_id) stBadge = ['待评审', 'violet'];
                        else stBadge = ['待开发', 'blue'];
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
                                <button type="button" className="btn small" onClick={() => setModal({ type: 'dispatch', preset: `${t.id}|${b.repository_id}` })}>
                                  派发 @开发助手
                                </button>
                              </div>
                            )}
                          </div>
                        );
                      })
                    ) : (
                      <div className="bind-empty-state">
                        <div className="bind-empty-orb"><Icon name="issue" /></div>
                        <div>等待仓库绑定</div>
                        <span>确认仓库后自动创建 Issue</span>
                      </div>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </section>
      ) : null}

          <section className="panel comments-panel" id="comments-requirement">
            <div className="panel-head">
              <div>
                <h2>评论与活动</h2>
                <p>人类与 AI 共用同一条时间线，输入 @ 调用助手</p>
              </div>
              <Badge color="slate">{commentCount} 条评论{activityCount > 0 ? ` · ${activityCount} 条活动` : ''}</Badge>
            </div>
            <div className="divider" />
            <div className="timeline comment-list">
              {commentsHasMore && (
                <button type="button" className="btn ghost sm" onClick={loadOlderComments} disabled={loadingOlder}>
                  {loadingOlder ? '加载中...' : '加载更早评论'}
                </button>
              )}
              {comments.length === 0 ? <div className="empty">还没有评论,点击上方快捷指令试试。</div> : comments.map((c) => <CommentItem key={c.id} c={c} />)}
            </div>
            <div className="composer-wrap">
              <form
                className="composer-v2"
                onSubmit={(e) => {
                  e.preventDefault();
                  sendComment();
                }}
              >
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
                  placeholder="写下评论… 输入 @ 选择助手，⌘ Enter 发送"
                />
                <div className="composer-toolbar">
                  <div className="composer-tools">
                    <button type="button" className="tool-btn" onClick={() => setMentionOpen((v) => !v)}>
                      <Icon name="spark" />@ 提及助手
                    </button>
                    <span className="divider-v" />
                    {tasks.length === 0 ? (
                      <button type="button" className="tool-btn" onClick={quickDecompose} disabled={busyAction === 'decompose'}>
                        {busyAction === 'decompose' ? '入队中...' : '@需求助手 拆解需求'}
                      </button>
                    ) : null}
                    <button type="button" className="tool-btn" onClick={openDispatch}>@开发助手 实现任务</button>
                    <span className="tool-hint">支持 Markdown · 需求助手 / 开发助手 / 评审助手</span>
                    {mentionOpen ? (
                      <div className="mention-pop-v2 open">
                        {['需求助手', '开发助手', '评审助手', '运维助手'].map((n) => (
                          <button
                            key={n}
                            type="button"
                            onClick={() => {
                              setDraft((cur) => (cur && !/\s$/.test(cur) ? cur + ' ' : cur) + `@${n} `);
                              setMentionOpen(false);
                            }}
                          >
                            <span className="mini-avatar">{n.slice(0, 1)}</span>@{n}
                          </button>
                        ))}
                      </div>
                    ) : null}
                  </div>
                  <div className="composer-send">
                    <span className="kbd">⌘ ↵</span>
                    <button type="submit" className="btn primary">发送</button>
                  </div>
                </div>
              </form>
            </div>
          </section>
        </div>

        <aside className="rail">
          <div className="panel rail-card">
            <h3><Icon name="repo" />关联仓库</h3>
            <div className="kv">
              {requirementRepos.length ? requirementRepos.map((r) => (
                <div className="kv-row" key={r.id}>
                  <span className="mono">{r.name}</span>
                  <span className="badge slate mono">{r.bound_branches?.length ? r.bound_branches.join(', ') : r.default_branch}</span>
                </div>
              )) : <span className="muted small">未绑定仓库</span>}
            </div>
          </div>
          <div className="panel rail-card">
            <h3><Icon name="runs" />活跃运行</h3>
            {activeRuns.length ? activeRuns.map((r) => (
              <div className="kv-row" key={r.id}>
                <Link className="run-link" to={`/runs/${r.id}`}>{r.assistant.name} · {r.id}</Link>
                <span className={`badge ${r.status === 'queued' ? 'amber' : 'blue'}`}>{r.status === 'queued' ? '排队中' : '运行中'}</span>
              </div>
            )) : <div className="muted small">当前没有活跃运行</div>}
            <div className="call-foot">
              <span>队列 / 沙箱槽位实时更新</span>
              <Link to="/runs">查看运行队列 →</Link>
            </div>
          </div>
        </aside>
      </div>

      {modal?.type === 'req-edit' ? (
        <RequirementFormModal
          mode="edit"
          requirementId={id}
          initialTitle={requirement.title}
          initialBody={requirement.body_md || ''}
          initialSelections={requirementRepos.map((r) => ({
            repo_id: r.id,
            branches: r.bound_branches?.length ? r.bound_branches : [r.default_branch],
          }))}
          initialAttachments={attachments}
          onClose={() => setModal(null)}
          onSaved={async () => {
            setModal(null);
            await refresh();
          }}
        />
      ) : null}
      {modal?.type === 'req-delete' ? (
        <Modal
          title="删除需求"
          onClose={() => setModal(null)}
          onSubmit={confirmDeleteReq}
          error={reqError}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setModal(null)}>取消</button>
              <button type="submit" className="btn danger-ghost" disabled={reqBusy}>{reqBusy ? '删除中...' : '确认删除'}</button>
            </>
          }
        >
          <p>确认删除需求 <b>「{requirement.title}」</b>？</p>
          <div className="warn-line">删除后附件与评论一并移除；已拆解的需求不可删除。</div>
        </Modal>
      ) : null}
      {modal?.type === 'task-create' ? <TaskFormModal title="手动新增任务" mode="create" onClose={() => setModal(null)} onSubmit={submitTaskCreate} busy={busyAction === 'task-create'} /> : null}
      {modal?.type === 'task-edit' ? (
        <TaskFormModal
          title="编辑任务"
          mode="edit"
          initialTitle={modal.task.title}
          initialSummary={modal.task.summary}
          initialTimeout={modal.task.test_timeout_sec || 0}
          suggestedTimeout={modal.task.suggested_test_timeout_sec || 0}
          suggestionReason={modal.task.test_timeout_reason || ''}
          onClose={() => setModal(null)}
          onSubmit={(title, summary, timeoutSec, setError) => submitTaskEdit(modal.task, title, summary, timeoutSec, setError)}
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
          <div className="warn-line">仅未绑定仓库 / 未产生 run 或 PR 的草稿任务可删除。</div>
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
  const missing = <div className="empty small">该附件没有可预览的文件内容。</div>;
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
  initialTimeout = 0,
  suggestedTimeout = 0,
  suggestionReason = '',
  onClose,
  onSubmit,
  busy,
}: {
  title: string;
  mode: 'create' | 'edit';
  initialTitle?: string;
  initialSummary?: string;
  initialTimeout?: number;
  suggestedTimeout?: number;
  suggestionReason?: string;
  onClose: () => void;
  onSubmit: (title: string, summary: string, timeoutSec: number, setError: (s: string) => void) => void;
  busy: boolean;
}) {
  const [t, setT] = useState(initialTitle);
  const [s, setS] = useState(initialSummary);
  const [timeout, setTimeoutSec] = useState(initialTimeout > 0 ? String(initialTimeout) : '');
  const [error, setError] = useState('');
  const submit = () => {
    const raw = timeout.trim();
    const sec = raw === '' ? 0 : Number(raw);
    if (!Number.isFinite(sec) || sec < 0 || !Number.isInteger(sec)) {
      setError('测试超时需填写正整数秒,留空表示继承仓库/全局默认');
      return;
    }
    onSubmit(t, s, sec, setError);
  };
  return (
    <Modal
      title={title}
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '保存中...' : mode === 'edit' ? '保存修改' : '新增任务'}</button>
        </>
      }
    >
      <div className="field">
        <label>任务标题</label>
        <input value={t} onChange={(e) => setT(e.target.value)} placeholder="例如:退款接口支持部分金额与多次退款" autoFocus maxLength={120} />
      </div>
      <div className="field">
        <label>任务说明</label>
        <textarea rows={4} value={s} onChange={(e) => setS(e.target.value)} placeholder="一句话说明范围与验收要点" maxLength={500} />
      </div>
      <div className="field">
        <label>测试超时(秒)<HelpTip text="每个任务独立设置；留空表示继承全局默认。建议 30-1800 秒，可按任务复杂度调整" /></label>
        <input
          type="number"
          min={0}
          step={30}
          value={timeout}
          onChange={(e) => setTimeoutSec(e.target.value)}
          placeholder="留空继承仓库/全局默认"
        />
        {suggestedTimeout > 0 ? (
          <div className="field-hint">
            建议 {fmtTimeoutSec(suggestedTimeout)}{suggestionReason ? ` · ${suggestionReason}` : ''}
          </div>
        ) : (
          <div className="field-hint">不同任务可设置不同测试超时；不设置则继承全局默认</div>
        )}
      </div>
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
        <label>搜索仓库<HelpTip text="可按仓库名称 / 描述 / 语言搜索" /></label>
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
  const [timeout, setTimeoutSec] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const selectedOption = options.find((o) => o.value === value);
  const submit = async () => {
    if (!value) {
      setError('请选择任务与仓库');
      return;
    }
    const [taskId, repoId] = value.split('|');
    let overrideTimeout = 0;
    if (timeout.trim() !== '') {
      overrideTimeout = Number(timeout);
      if (!Number.isFinite(overrideTimeout) || overrideTimeout <= 0 || !Number.isInteger(overrideTimeout)) {
        setError('本次测试超时需填写正整数秒，或留空使用任务默认/全局默认');
        return;
      }
    }
    setBusy(true);
    setError('');
    try {
      await api(`/api/tasks/${taskId}/runs`, {
        method: 'POST',
        body: {
          repository_id: repoId,
          comment: comment.trim() || undefined,
          test_timeout_sec: overrideTimeout > 0 ? overrideTimeout : undefined,
        },
        idempotencyKey: uidempotencyKey(),
      });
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
        <label>选择任务与仓库</label>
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
        <label>本次测试超时(秒)<HelpTip text="仅覆盖本次 run，不修改任务设置；留空使用任务设置，任务未设置时使用仓库/全局默认" /></label>
        <input
          type="number"
          min={0}
          step={30}
          value={timeout}
          onChange={(e) => setTimeoutSec(e.target.value)}
          placeholder="留空使用任务默认 / 全局默认"
        />
        <div className="field-hint">
          {selectedOption?.task.test_timeout_sec
            ? `当前任务设置：${fmtTimeoutSec(selectedOption.task.test_timeout_sec)}（${timeoutSourceLabel(selectedOption.task.test_timeout_source)}）`
            : '当前任务继承全局默认；可在此临时覆盖本次 run'}
        </div>
      </div>
      <div className="field">
        <label>评论<HelpTip text="可选,补充说明会一并交给开发助手" /></label>
        <textarea rows={3} value={comment} onChange={(e) => setComment(e.target.value)} placeholder="补充说明" />
      </div>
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
