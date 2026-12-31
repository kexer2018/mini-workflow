import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api, errorText, setCsrfToken, uidempotencyKey } from '../api';
import type { Assistant, Notification, ProviderInfo, PullRequest, Repository, Skill, SSHKey, Task } from '../types';
import { Badge, Empty, Icon, Modal, PageHead, fmtDateTime, getTheme, setTheme, toast, type Theme } from '../ui';

// ---------------- Repos ----------------
type ReposResponse = { items: Repository[] };
type BranchesResponse = { branches: string[] };
type TasksResponse = { items: (Task & { requirement_title?: string })[] };

function pullStateInfo(state: string): [string, string] {
  if (state === 'merged') return ['已合并', 'green'];
  if (state === 'closed') return ['已关闭', 'slate'];
  return ['open', 'blue'];
}

export function ReposPage() {
  const [cloneRepo, setCloneRepo] = useState<Repository | null>(null);
  const [prRepo, setPrRepo] = useState<Repository | null>(null);
  const { data, isLoading } = useQuery({
    queryKey: ['repos'],
    queryFn: () => api<ReposResponse>('/api/repos?include=branches,prs'),
  });
  const repos = data?.items || [];
  return (
    <>
      <PageHead title="代码仓库" sub="Gitea 仓库与分支镜像视图;本地 IDE 通过 SSH Key 直接 clone / push;分支列表由服务端调 Gitea ListBranches 并缓存 30-60s" />
      {isLoading ? (
        <div className="card empty">加载仓库中...</div>
      ) : (
        <div className="repo-grid">
          {repos.map((r) => (
            <div className="card repo-card" key={r.id}>
              <div className="repo-head">
                <div>
                  <h3>{r.name}</h3>
                  <div className="muted mono small">{r.full_name}</div>
                </div>
                <Badge color="blue">{r.lang}</Badge>
              </div>
              <p className="repo-desc">{r.description}</p>
              <div className="clone-row">
                <code className="mono clone-url">{r.ssh_url}</code>
                <button type="button" className="btn small" onClick={() => setCloneRepo(r)}>复制 / 查看</button>
              </div>
              <div className="repo-kv">
                <span className="lbl">默认分支</span><span className="mono">{r.default_branch}</span>
                <span className="lbl">必过检查</span>
                {r.required_checks.length ? (
                  r.required_checks.map((c) => <span className="chip mono" key={c}>{c}</span>)
                ) : (
                  <span className="muted small">未配置 required checks</span>
                )}
              </div>
              <div className="repo-kv">
                <span className="lbl">受保护路径</span>
                {r.protected_paths.map((p) => <span className="chip mono" key={p}>{p}</span>)}
              </div>
              <div className="repo-kv">
                <span className="lbl">分支</span>
                {(r.branches || []).map((b) => <span className="chip mono" key={b}>{b}</span>)}
              </div>
              <div className="repo-prs">
                <span className="lbl">PR</span>
                {r.prs && r.prs.length ? (
                  r.prs.map((p) => (
                    <Link className="repo-pr-link" to={`/pulls/${p.id}`} key={p.id}>
                      <span className="mono">#{p.number}</span> {p.title} <Badge color={pullStateInfo(p.state)[1]}>{pullStateInfo(p.state)[0]}</Badge>
                    </Link>
                  ))
                ) : (
                  <span className="muted small">暂无 PR</span>
                )}
              </div>
              <div className="repo-foot">
                <span className="muted small">分支加载 / 创建 PR 失败会展示可重试错误态</span>
                <button type="button" className="btn small primary" onClick={() => setPrRepo(r)}>从分支创建 PR</button>
              </div>
            </div>
          ))}
        </div>
      )}
      {cloneRepo ? <CloneModal repo={cloneRepo} onClose={() => setCloneRepo(null)} /> : null}
      {prRepo ? <CreatePRModal repo={prRepo} onClose={() => setPrRepo(null)} /> : null}
    </>
  );
}

function CloneModal({ repo, onClose }: { repo: Repository; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  const [busy, setBusy] = useState(false);
  const copy = async () => {
    if (busy || copied) return;
    setBusy(true);
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(repo.ssh_url);
      } else {
        throw new Error('clipboard unavailable');
      }
      toast.success('已复制 clone 命令');
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.warning('复制失败,请手动选择命令复制');
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title={`SSH Clone 地址 · ${repo.name}`}
      onClose={onClose}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>关闭</button>
          <button type="button" className={`btn primary ${copied ? 'is-copied' : ''}`} disabled={busy || copied} onClick={copy}>
            {copied ? '已复制 ✓' : '复制 clone 命令'}
          </button>
        </>
      }
    >
      <div className="field">
        <label>本地 IDE clone 命令</label>
        <div className="preview-box mono" style={{ userSelect: 'all' }}>{`git clone ${repo.ssh_url}`}</div>
      </div>
      <div className="hint">公钥需先在 SSH Key 页绑定到你的 Gitea 账号;Gitea Web UI 不对外暴露,git 协议直连 SSH 端口 2222。</div>
    </Modal>
  );
}

function CreatePRModal({ repo, onClose }: { repo: Repository; onClose: () => void }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const branchesQuery = useQuery({
    queryKey: ['branches', repo.id],
    queryFn: () => api<BranchesResponse>(`/api/repos/${repo.id}/branches`),
  });
  const tasksQuery = useQuery({
    queryKey: ['tasks-compact'],
    queryFn: () => api<TasksResponse>('/api/tasks'),
  });
  const [branch, setBranch] = useState('');
  const [taskId, setTaskId] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!branch && branchesQuery.data) {
      const first = branchesQuery.data.branches.find((b) => b !== repo.default_branch) || '';
      setBranch(first);
    }
  }, [branch, branchesQuery.data, repo.default_branch]);
  const branches = (branchesQuery.data?.branches || []).filter((b) => b !== repo.default_branch);
  const tasks = tasksQuery.data?.items || [];
  const submit = async () => {
    if (!branch) {
      setError('该仓库没有可用的非默认分支;请先本地 push 分支后重试');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const pr = await api<PullRequest>(`/api/repos/${repo.id}/pull-requests`, {
        method: 'POST',
        body: { head_branch: branch, base_branch: repo.default_branch, task_id: taskId || undefined },
        idempotencyKey: uidempotencyKey(),
      });
      toast.success(`已创建 PR #${pr.number}`);
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['repos'] }),
        qc.invalidateQueries({ queryKey: ['pulls'] }),
        qc.invalidateQueries({ queryKey: ['tasks-compact'] }),
      ]);
      onClose();
      navigate(`/pulls/${pr.id}`);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  const loadingBranches = branchesQuery.isLoading || branchesQuery.isFetching;
  return (
    <Modal
      title={`从分支创建 PR · ${repo.name}`}
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={loadingBranches || !branches.length || busy}>{busy ? '创建中...' : '创建 PR'}</button>
        </>
      }
    >
      {loadingBranches ? (
        <div className="empty small inline-loading"><span className="spinner small" /> 从 Gitea ListBranches 拉取分支(服务端缓存 30-60s)...</div>
      ) : branchesQuery.isError ? (
        <div className="warn-line">
          分支加载失败:{errorText(branchesQuery.error)}{' '}
          <button type="button" className="link-btn" onClick={() => branchesQuery.refetch()}>重试</button>
        </div>
      ) : (
        <>
          <div className="field">
            <label>源分支</label>
            {branches.length ? (
              <select value={branch} onChange={(e) => setBranch(e.target.value)}>
                {branches.map((b) => <option key={b} value={b}>{b}</option>)}
              </select>
            ) : (
              <div className="warn-line">该仓库没有可用的非默认分支;请先本地 push 分支后重试。</div>
            )}
          </div>
          <div className="field">
            <label>Base 分支</label>
            <input value={repo.default_branch} disabled />
          </div>
          <div className="field">
            <label>关联任务(可选)</label>
            <select value={taskId} onChange={(e) => setTaskId(e.target.value)}>
              <option value="">不关联任务(手动 PR)</option>
              {tasks.map((t) => (
                <option key={t.id} value={t.id}>{t.requirement_title || t.requirement_id} / {t.title}</option>
              ))}
            </select>
          </div>
          <div className="hint">分支来自 Gitea ListBranches(服务端缓存 30-60s);人类本地 IDE push 分支后创建 PR,不产生 agent run,但会进入同一评审 / 门禁 / CI 流程。</div>
        </>
      )}
    </Modal>
  );
}

// ---------------- Assistants / Skills ----------------
type AssistantsResponse = { items: Assistant[]; providers: ProviderInfo[]; can_edit: boolean };

const AVATAR_BY_KEY: Record<string, string> = { req: 'av-req', dev: 'av-dev', review: 'av-review', ops: 'av-ops' };

export function AssistantsPage() {
  const qc = useQueryClient();
  const [assistantModal, setAssistantModal] = useState<Assistant | null>(null);
  const [skillModal, setSkillModal] = useState<{ assistant: Assistant; skill: Skill | null } | null>(null);
  const { data, isLoading } = useQuery({
    queryKey: ['assistants'],
    queryFn: () => api<AssistantsResponse>('/api/assistants'),
  });
  const assistants = data?.items || [];
  const providers = data?.providers || [];
  const canEdit = data?.can_edit !== false;
  return (
    <>
      <PageHead title="助手与 Skill" sub="4 个内置业务账号各对应一个 bot;配置 / Skill 修改仅 admin,版本化保存,run 固定引用版本" />
      {isLoading ? (
        <div className="card empty">加载助手中...</div>
      ) : (
        <div className="asst-grid">
          {assistants.map((a) => (
            <div className="card asst-card" key={a.id}>
              <div className="asst-head">
                <span className={`avatar lg ${AVATAR_BY_KEY[a.key] || 'av-req'}`}>{a.name.slice(0, 1)}</span>
                <div>
                  <h3>{a.name}</h3>
                  <div className="muted mono small">@{a.bot}</div>
                </div>
                <Badge color="slate">内置业务账号</Badge>
              </div>
              <div className="asst-field">
                <span className="lbl">Provider / Model</span>
                <span className="mono">{a.provider} · {a.model}</span>
                {a.supports_vision ? <Badge color="blue">vision</Badge> : null}
              </div>
              <div className="asst-field">
                <span className="lbl">工具白名单(服务端强制)</span>
                <div className="chips">{a.tools.map((t) => <span className="chip mono" key={t}>{t}</span>)}</div>
              </div>
              <div className="asst-field">
                <span className="lbl">Skills({a.skills.length})</span>
                <div className="skill-list">
                  {a.skills.length === 0 ? (
                    <span className="muted small">暂无 Skill,可点击下方「+ 新建 Skill」</span>
                  ) : (
                    a.skills.map((s) => (
                      <div className="skill-row" key={s.id}>
                        <div>
                          <div className="skill-name">{s.name}</div>
                          <div className="muted small">{s.applies_to} · v{s.version}{s.description ? ` · ${s.description}` : ''}</div>
                        </div>
                        <button type="button" className="btn small ghost" disabled={!canEdit} onClick={() => setSkillModal({ assistant: a, skill: s })}>编辑</button>
                      </div>
                    ))
                  )}
                </div>
              </div>
              <div className="asst-foot">
                <button type="button" className="btn small" disabled={!canEdit} onClick={() => setAssistantModal(a)}>编辑配置</button>
                <button type="button" className="btn small ghost" disabled={!canEdit} onClick={() => setSkillModal({ assistant: a, skill: null })}>+ 新建 Skill</button>
              </div>
            </div>
          ))}
        </div>
      )}
      {assistantModal ? (
        <AssistantConfigModal
          assistant={assistantModal}
          providers={providers}
          onClose={() => setAssistantModal(null)}
          onSaved={async () => {
            setAssistantModal(null);
            await qc.invalidateQueries({ queryKey: ['assistants'] });
          }}
        />
      ) : null}
      {skillModal ? (
        <SkillModal
          assistant={skillModal.assistant}
          skill={skillModal.skill}
          onClose={() => setSkillModal(null)}
          onSaved={async (mode, name, version) => {
            setSkillModal(null);
            toast.success(mode === 'new' ? `已创建 Skill「${name}」· version ${version}` : `已保存 Skill「${name}」· version ${version}`);
            await qc.invalidateQueries({ queryKey: ['assistants'] });
          }}
        />
      ) : null}
    </>
  );
}

function AssistantConfigModal({
  assistant,
  providers,
  onClose,
  onSaved,
}: {
  assistant: Assistant;
  providers: ProviderInfo[];
  onClose: () => void;
  onSaved: () => void | Promise<void>;
}) {
  const initialProvider = providers.find((p) => p.name.toLowerCase() === assistant.provider.toLowerCase())?.id || providers[0]?.id || 'deepseek';
  const [providerId, setProviderId] = useState(initialProvider);
  const [model, setModel] = useState(assistant.model);
  const [vision, setVision] = useState(assistant.supports_vision);
  const [prompt, setPrompt] = useState(assistant.prompt);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const provider = providers.find((p) => p.id === providerId);
  const submit = async () => {
    if (!model.trim()) {
      setError('请填写模型名称');
      return;
    }
    setBusy(true);
    setError('');
    try {
      await api(`/api/assistants/${assistant.id}`, {
        method: 'PATCH',
        body: { provider_id: providerId, model: model.trim(), supports_vision: vision, system_prompt: prompt, version: assistant.version },
        idempotencyKey: uidempotencyKey(),
      });
      toast.success('助手配置已保存(仅 admin · 新 run 生效)');
      await onSaved();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title={`编辑配置 · ${assistant.name}`}
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '保存中...' : '保存配置'}</button>
        </>
      }
    >
      <div className="asst-head">
        <span className={`avatar lg ${AVATAR_BY_KEY[assistant.key] || 'av-req'}`}>{assistant.name.slice(0, 1)}</span>
        <div><h3>{assistant.name}</h3><div className="muted mono small">@{assistant.bot}</div></div>
        <Badge color="slate">内置业务账号</Badge>
      </div>
      <div className="field">
        <label>Provider</label>
        <select value={providerId} onChange={(e) => setProviderId(e.target.value)}>
          {providers.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      </div>
      <div className="field">
        <label>Model</label>
        <input list="wb-model-options" value={model} onChange={(e) => setModel(e.target.value)} />
        <datalist id="wb-model-options">
          {(provider?.models || []).map((m) => <option key={m} value={m} />)}
        </datalist>
      </div>
      <div className="field">
        <label style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <input type="checkbox" checked={vision} onChange={(e) => setVision(e.target.checked)} style={{ width: 'auto' }} />
          支持 vision 图片输入(supports_vision)
        </label>
      </div>
      <div className="field">
        <label>System Prompt</label>
        <textarea rows={6} value={prompt} onChange={(e) => setPrompt(e.target.value)} />
      </div>
      <div className="field">
        <label>工具白名单(服务端强制,不在本弹窗放宽)</label>
        <div className="chips">{assistant.tools.map((t) => <span className="chip mono" key={t}>{t}</span>)}</div>
      </div>
      <div className="hint">仅 admin 可修改;provider 列表来自 <code>GET /api/providers</code>(不返回 API key);保存带版本/updated_at 条件(冲突 409 需刷新)。保存后新 run 生效;同一助手对应一个 Gitea bot 账号,审计可追溯到具体助手。</div>
    </Modal>
  );
}

function SkillModal({
  assistant,
  skill,
  onClose,
  onSaved,
}: {
  assistant: Assistant;
  skill: Skill | null;
  onClose: () => void;
  onSaved: (mode: 'new' | 'edit', name: string, version: number) => void | Promise<void>;
}) {
  const [name, setName] = useState(skill?.name || '');
  const [description, setDescription] = useState(skill?.description || '');
  const [appliesTo, setAppliesTo] = useState(skill?.applies_to || 'decompose');
  const [content, setContent] = useState(skill?.content_md || '# 新 Skill\n\n- 说明\n');
  const [fileName, setFileName] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const readFile = (file: File | null) => {
    if (!file) return;
    if (!/\.(md|markdown|txt)$/i.test(file.name)) {
      setError('仅支持 .md 文本文件');
      return;
    }
    if (file.size > 32 * 1024) {
      setError('Skill 内容不能超过 32KB');
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      setContent(String(reader.result || ''));
      setFileName(file.name);
      setError('');
    };
    reader.readAsText(file);
  };
  const submit = async () => {
    if (!name.trim()) {
      setError('请填写 Skill 名称');
      return;
    }
    if (content.length > 32 * 1024) {
      setError('Skill 内容不能超过 32KB');
      return;
    }
    setBusy(true);
    setError('');
    try {
      if (skill) {
        const res = await api<{ skill: Skill }>(`/api/skills/${skill.id}/versions`, {
          method: 'POST',
          body: { name: name.trim(), description: description.trim(), applies_to: appliesTo, content_md: content, version: skill.version },
          idempotencyKey: uidempotencyKey(),
        });
        await onSaved('edit', res.skill.name, res.skill.version);
      } else {
        const res = await api<{ skill: Skill }>('/api/skills', {
          method: 'POST',
          body: { assistant_id: assistant.id, name: name.trim(), description: description.trim(), applies_to: appliesTo, content_md: content },
          idempotencyKey: uidempotencyKey(),
        });
        await onSaved('new', res.skill.name, res.skill.version);
      }
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      title={`${skill ? '编辑 Skill' : '新建 Skill'} · ${assistant.name}`}
      onClose={onClose}
      onSubmit={submit}
      error={error}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '保存中...' : `保存 Skill${skill ? `(v${skill.version + 1})` : ''}`}</button>
        </>
      }
    >
      <div className="field">
        <label>名称</label>
        <input value={name} onChange={(e) => setName(e.target.value)} placeholder="例如:退款领域术语" autoFocus maxLength={80} />
      </div>
      <div className="field">
        <label>说明(可选)</label>
        <input value={description} onChange={(e) => setDescription(e.target.value)} placeholder="一句话说明用途" />
      </div>
      <div className="field">
        <label>applies_to</label>
        <select value={appliesTo} onChange={(e) => setAppliesTo(e.target.value)}>
          {['decompose', 'implement', 'review', 'diagnose'].map((v) => <option key={v} value={v}>{v}</option>)}
        </select>
      </div>
      <div className="field">
        <label>内容(Markdown,≤32KB)</label>
        <div className="att-inputs" style={{ marginBottom: 6 }}>
          <button type="button" className="btn small" onClick={() => fileRef.current?.click()}>上传 .md 文件</button>
          {fileName ? <span className="muted small">已读取:{fileName}</span> : null}
          <input
            ref={fileRef}
            type="file"
            accept=".md,.markdown,.txt"
            style={{ display: 'none' }}
            onChange={(e) => {
              readFile(e.target.files?.[0] || null);
              e.target.value = '';
            }}
          />
        </div>
        <textarea rows={10} value={content} onChange={(e) => setContent(e.target.value)} />
        <div className="muted small">{content.length} / 32768 字符</div>
      </div>
      <div className="hint">modality / prompt 注入:Skill 版本化保存(乐观并发 version 条件防覆盖);run 记录引用版本,可回放。仅 .md 文本(≤32KB,服务端校验 UTF-8)注入 prompt,不执行任何脚本;仅 admin 可编辑。</div>
    </Modal>
  );
}

// ---------------- Notifications ----------------
type NotificationsResponse = { items: Notification[]; unread_count: number };

const NOTIF_KIND_LABEL: Record<string, string> = {
  run: 'Agent Run',
  run_finished: 'Agent Run',
  review: '评审',
  review_blocker: '评审',
  ci: 'CI',
  ci_result: 'CI',
  merge: '合并',
  pr_merged: '合并',
  system: '系统',
};

export function NotificationsPage() {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const { data, isLoading } = useQuery({
    queryKey: ['notifications'],
    queryFn: () => api<NotificationsResponse>('/api/notifications?limit=100'),
  });
  const items = data?.items || [];
  const unread = data?.unread_count ?? items.filter((n) => !n.read).length;
  const refresh = () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: ['notifications'] }),
      qc.invalidateQueries({ queryKey: ['summary'] }),
    ]);
  const markAll = async () => {
    if (unread === 0 || busy) return;
    setBusy(true);
    try {
      const res = await api<{ updated: number }>('/api/notifications/read-all', { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      toast.success(res.updated ? `已将 ${res.updated} 条通知标记为已读` : '没有未读通知');
      await refresh();
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  const open = async (n: Notification) => {
    try {
      if (!n.read) await api(`/api/notifications/${n.id}/read`, { method: 'POST', body: {}, idempotencyKey: uidempotencyKey() });
      await refresh();
      if (n.route) navigate(n.route);
    } catch (err) {
      toast.error(errorText(err));
    }
  };
  return (
    <>
      <PageHead
        title="通知"
        sub="离线的 run 失败 / 评审 blocker / CI 结果通过通知呈现;SSE 负责在线实时更新"
        actions={
          <button type="button" className="btn small" onClick={markAll} disabled={unread === 0 || busy}>
            {busy ? '处理中...' : unread ? `全部已读 (${unread})` : '全部已读'}
          </button>
        }
      />
      {isLoading ? (
        <div className="card notif-list"><Empty>加载通知中...</Empty></div>
      ) : (
        <div className="card notif-list">
          {items.length === 0 ? (
            <Empty>暂无通知。完成拆解、创建 PR、评审、CI 失败或合并时会出现在这里。</Empty>
          ) : (
            items.map((n) => (
              <button type="button" className={`notif-item ${n.read ? '' : 'unread'}`} key={n.id} onClick={() => open(n)}>
                <span className="notif-dot" />
                <div className="notif-main">
                  <div className="notif-text">{n.text}</div>
                  <div className="notif-meta">{NOTIF_KIND_LABEL[n.kind] || '通知'} · {fmtDateTime(n.created_at)}</div>
                </div>
                {n.read ? null : <Badge color="blue">未读</Badge>}
              </button>
            ))
          )}
        </div>
      )}
    </>
  );
}

// ---------------- SSH keys ----------------
type SSHKeysResponse = { items: SSHKey[]; clone_example: string };

export function SshKeysPage() {
  const qc = useQueryClient();
  const [title, setTitle] = useState('');
  const [publicKey, setPublicKey] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState<string | null>(null);
  const { data, isLoading } = useQuery({
    queryKey: ['ssh-keys'],
    queryFn: () => api<SSHKeysResponse>('/api/me/ssh-keys'),
  });
  const keys = data?.items || [];
  const refresh = () => qc.invalidateQueries({ queryKey: ['ssh-keys'] });
  const submit = async () => {
    if (!publicKey.trim()) {
      setError('请输入 OpenSSH 公钥');
      return;
    }
    if (publicKey.includes('PRIVATE KEY')) {
      setError('只接受公钥文本,请勿粘贴私钥');
      return;
    }
    if (!/^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521))\s+[A-Za-z0-9+/=]+/.test(publicKey.trim())) {
      setError('请输入合法的 OpenSSH 公钥(ssh-ed25519 / ssh-rsa / ecdsa-sha2-nistp256...),只接受公钥文本');
      return;
    }
    setBusy(true);
    setError('');
    try {
      await api('/api/me/ssh-keys', { method: 'POST', body: { title: title.trim(), public_key: publicKey.trim() }, idempotencyKey: uidempotencyKey() });
      toast.success('公钥已通过 Gitea Admin API 绑定到账号');
      setTitle('');
      setPublicKey('');
      await refresh();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  const remove = async (id: string) => {
    setDeleting(id);
    try {
      await api(`/api/me/ssh-keys/${id}`, { method: 'DELETE', idempotencyKey: uidempotencyKey() });
      toast.success('已从 Gitea 账号移除公钥');
      await refresh();
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setDeleting(null);
    }
  };
  const cloneExample = data?.clone_example || 'ssh://git@git.internal:2222/acme/shop-api.git';
  return (
    <>
      <PageHead title="SSH Key" sub="本地 IDE 通过 SSH 协议 clone / push;公钥经 Gitea Admin API 绑定到你的 Gitea 账号" />
      <div className="card">
        <div className="card-head">
          <div><h2>已绑定的公钥</h2><p className="sub">用户不能在 Gitea 原生页面操作;这里即唯一管理入口</p></div>
          <Badge color="slate">{keys.length} 个</Badge>
        </div>
        {isLoading ? (
          <Empty small>加载 SSH 公钥中...</Empty>
        ) : (
          <div className="ssh-list">
            {keys.length === 0 ? (
              <Empty small>还没有绑定 SSH 公钥</Empty>
            ) : (
              keys.map((k) => (
                <div className="ssh-row" key={k.id}>
                  <div className="ssh-main">
                    <div className="ssh-title">
                      {k.title} <Badge color="green">Gitea key #{k.gitea_key_id}</Badge>
                    </div>
                    <div className="mono small muted">{k.fingerprint}</div>
                    <div className="mono small ssh-pub">{k.public_key}</div>
                  </div>
                  <div className="ssh-side">
                    <span className="muted small">{fmtDateTime(k.created_at)}</span>
                    <button type="button" className="btn small danger-ghost" disabled={deleting === k.id} onClick={() => remove(k.id)}>
                      {deleting === k.id ? '移除中...' : '移除'}
                    </button>
                  </div>
                </div>
              ))
            )}
          </div>
        )}
      </div>
      <div className="card section">
        <div className="card-head">
          <div><h2>添加 SSH 公钥</h2><p className="sub">只接受 OpenSSH 公钥;工作台校验后调用 <code>POST /api/v1/admin/users/{'{username}'}/keys</code></p></div>
        </div>
        <form
          className="ssh-form"
          onSubmit={(e) => {
            e.preventDefault();
            submit();
          }}
        >
          <div className="field">
            <label>标题</label>
            <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="例如:kexer@macbook" maxLength={64} />
          </div>
          <div className="field">
            <label>公钥(OpenSSH 格式)</label>
            <textarea rows={4} value={publicKey} onChange={(e) => setPublicKey(e.target.value)} placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5... kexer@macbook" />
          </div>
          {error ? <div className="error-text">{error}</div> : null}
          <div className="ssh-form-foot">
            <span className="hint">示例 clone 地址:<code className="mono">{cloneExample}</code></span>
            <button type="submit" className="btn primary" disabled={busy}>{busy ? '绑定中...' : '绑定到 Gitea 账号'}</button>
          </div>
        </form>
      </div>
    </>
  );
}

// ---------------- Login ----------------
type LoginPlatformId = 'github' | 'gitea';
const LOGIN_PLATFORMS: { id: LoginPlatformId; label: string; provider: 'github' | 'gitea'; baseUrl: string; icon: string }[] = [
  { id: 'github', label: 'GitHub', provider: 'github', baseUrl: 'https://github.com', icon: 'github' },
  { id: 'gitea', label: 'Gitea', provider: 'gitea', baseUrl: '', icon: 'gitea' },
];

export function LoginPage() {
  const navigate = useNavigate();
  const location = useLocation();
  const qc = useQueryClient();
  const rawNext = new URLSearchParams(location.search).get('next') || '/requirements';
  const next = rawNext.startsWith('/') && !rawNext.startsWith('//') ? rawNext : '/requirements';
  const [platformId, setPlatformId] = useState<LoginPlatformId>(() => {
    try {
      if (localStorage.getItem('wb-login-platform') === 'github') return 'github';
    } catch {
      // ignore storage errors
    }
    return 'gitea';
  });
  const platform = LOGIN_PLATFORMS.find((p) => p.id === platformId) || LOGIN_PLATFORMS[1];
  const [giteaUrl, setGiteaUrl] = useState(() => {
    try {
      return localStorage.getItem('wb-gitea-url') || '';
    } catch {
      return '';
    }
  });
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [theme, setThemeState] = useState<Theme>(() => getTheme());

  useEffect(() => {
    let alive = true;
    api<{ csrf_token: string }>('/api/summary', { noAuthRedirect: true })
      .then((s) => {
        if (!alive) return;
        setCsrfToken(s.csrf_token);
        navigate(next, { replace: true });
      })
      .catch(() => {
        // no active session: stay on login page
      });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const toggleTheme = () => {
    const t: Theme = theme === 'dark' ? 'light' : 'dark';
    setTheme(t);
    setThemeState(t);
  };

  const selectPlatform = (id: LoginPlatformId) => {
    setPlatformId(id);
    setError('');
    try {
      localStorage.setItem('wb-login-platform', id);
    } catch {
      // ignore storage errors
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const isGithub = platform.id === 'github';
    const url = isGithub ? platform.baseUrl : giteaUrl.trim();
    const user = username.trim();
    if (!isGithub) {
      if (!url) {
        setError('请填写 Gitea 实例地址');
        return;
      }
      if (!/^https?:\/\/[^\s/]+/i.test(url)) {
        setError('Gitea 实例地址格式不正确,需要以 http:// 或 https:// 开头');
        return;
      }
    }
    if (!user) {
      setError(isGithub ? '请填写 GitHub 用户名' : '请填写用户名');
      return;
    }
    if (!password) {
      setError(isGithub ? '请填写访问令牌' : '请填写密码');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const res = await api<{
        me: { username: string; auth_method?: string };
        gitea_url: string;
        demo_fallback: boolean;
        csrf_token: string;
      }>('/api/auth/login', {
        method: 'POST',
        body: { provider: platform.provider, gitea_url: url, username: user, password },
        noAuthRedirect: true,
      });
      setCsrfToken(res.csrf_token);
      if (!isGithub) {
        try {
          localStorage.setItem('wb-gitea-url', res.gitea_url);
        } catch {
          // ignore storage errors
        }
      }
      qc.clear();
      if (res.me.auth_method === 'local') toast.success('登录成功');
      else if (res.demo_fallback) toast.info(`未连接 ${platform.label},已使用演示登录进入工作台`);
      else toast.success(`${platform.label} 连接成功`);
      navigate(next, { replace: true });
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="login-page">
      <button
        type="button"
        className="btn small theme-btn login-theme"
        onClick={toggleTheme}
        aria-label="切换亮色或暗色模式"
      >
        <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
        <span>{theme === 'dark' ? '亮色' : '暗色'}</span>
      </button>
      <div className="login-shell">
        <div className="login-brand">
          <div className="brand-mark">W</div>
          <div>
            <div className="login-brand-name">Mini Workflow</div>
            <div className="login-brand-sub">AI 研发工作台</div>
          </div>
        </div>
        <div className="card login-card">
          <div className="login-head">
            <h1>登录工作台</h1>
            <p>选择代码托管平台并填写账号凭据,验证后进入工作台。</p>
          </div>
          <form className="login-form" onSubmit={submit}>
            <div className="field">
              <label>代码托管平台</label>
              <div className="platform-grid" role="radiogroup" aria-label="代码托管平台">
                {LOGIN_PLATFORMS.map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    role="radio"
                    aria-checked={platform.id === p.id}
                    className={`platform-card${platform.id === p.id ? ' active' : ''}`}
                    onClick={() => selectPlatform(p.id)}
                    disabled={busy}
                  >
                    <span className={`platform-logo platform-logo-${p.id}`}><Icon name={p.icon} /></span>
                    <span className="platform-name">{p.label}</span>
                    <span className="platform-radio" aria-hidden="true" />
                  </button>
                ))}
              </div>
              <div className="login-field-hint">
                {platform.id === 'github' ? '通过 github.com 校验用户名与访问令牌' : '通过自建 Gitea 的 /api/v1/user 校验账号密码'}
              </div>
            </div>
            {platform.id === 'gitea' ? (
              <div className="field">
                <label htmlFor="login-gitea-url">Gitea 实例地址</label>
                <input
                  id="login-gitea-url"
                  value={giteaUrl}
                  onChange={(e) => setGiteaUrl(e.target.value)}
                  placeholder="https://git.example.com"
                  autoFocus
                  autoComplete="url"
                  disabled={busy}
                />
                <div className="login-field-hint">
                  填写服务端可访问的自建 Gitea 根地址(含 http:// 或 https://,不要带 /api 或仓库路径;Compose 内可用 http://gitea:3000);浏览器无需直接访问该地址。
                </div>
              </div>
            ) : null}
            <div className="field">
              <label htmlFor="login-username">{platform.id === 'github' ? 'GitHub 用户名' : 'Gitea 用户名'}</label>
              <input
                id="login-username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder={platform.id === 'github' ? 'octocat' : 'your-gitea-username'}
                autoFocus={platform.id === 'github'}
                autoComplete="username"
                disabled={busy}
              />
            </div>
            <div className="field">
              <label htmlFor="login-password">{platform.id === 'github' ? '访问令牌 (Personal Access Token)' : '密码'}</label>
              <div className="password-wrap">
                <input
                  id="login-password"
                  type={showPassword ? 'text' : 'password'}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder={platform.id === 'github' ? 'ghp_... 或 github_pat_...' : '请输入 Gitea 密码'}
                  autoComplete={platform.id === 'github' ? 'off' : 'current-password'}
                  disabled={busy}
                />
                <button
                  type="button"
                  className="btn small ghost pwd-toggle"
                  onClick={() => setShowPassword((v) => !v)}
                  disabled={busy}
                >
                  {showPassword ? '隐藏' : '显示'}
                </button>
              </div>
              {platform.id === 'github' ? (
                <div className="login-field-hint">
                  GitHub 已不支持账号密码调用 API,请填写具有 <code>read:user</code> 权限的 Personal Access Token。
                </div>
              ) : null}
            </div>
            {error ? (
              <div className="login-error" role="alert">
                {error}
              </div>
            ) : null}
            <button type="submit" className="btn primary login-submit" disabled={busy}>
              {busy ? '正在验证身份...' : '登录'}
            </button>
          </form>
          <div className="login-switch">
            还没有账号?
            <Link to={`/register?next=${encodeURIComponent(next)}`}>立即注册</Link>
          </div>
          <div className="login-foot">
            <div>本地账号由服务端校验密码哈希;GitHub 由服务端调用 <code>/user</code> 校验访问令牌;Gitea 由服务端调用自建实例的 <code>/api/v1/user</code> 校验;登录成功后创建 HttpOnly 会话 Cookie。</div>
            <div className="muted">
              本地开发未连接代码托管平台时会自动使用演示登录兜底(可用环境变量 <code>WB_ALLOW_DEV_FALLBACK=0</code> 关闭)。
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

export function RegisterPage() {
  const navigate = useNavigate();
  const location = useLocation();
  const qc = useQueryClient();
  const rawNext = new URLSearchParams(location.search).get('next') || '/requirements';
  const next = rawNext.startsWith('/') && !rawNext.startsWith('//') ? rawNext : '/requirements';
  const [giteaUrl, setGiteaUrl] = useState(() => {
    try {
      return localStorage.getItem('wb-gitea-url') || '';
    } catch {
      return '';
    }
  });
  const [username, setUsername] = useState('');
  const [email, setEmail] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [password, setPassword] = useState('');
  const [password2, setPassword2] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [theme, setThemeState] = useState<Theme>(() => getTheme());

  useEffect(() => {
    let alive = true;
    api<{ csrf_token: string }>('/api/summary', { noAuthRedirect: true })
      .then((s) => {
        if (!alive) return;
        setCsrfToken(s.csrf_token);
        navigate(next, { replace: true });
      })
      .catch(() => {
        // no active session: stay on register page
      });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const toggleTheme = () => {
    const t: Theme = theme === 'dark' ? 'light' : 'dark';
    setTheme(t);
    setThemeState(t);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const url = giteaUrl.trim();
    const user = username.trim();
    const mail = email.trim();
    if (!url) {
      setError('请填写 Gitea 网址');
      return;
    }
    if (!/^https?:\/\/[^\s/]+/i.test(url)) {
      setError('Gitea 网址格式不正确,需要以 http:// 或 https:// 开头');
      return;
    }
    if (!/^[A-Za-z0-9][A-Za-z0-9_-]{2,31}$/.test(user)) {
      setError('用户名需为 3-32 位字母/数字/下划线/连字符,且以字母或数字开头');
      return;
    }
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(mail)) {
      setError('请填写合法的邮箱地址');
      return;
    }
    if (password.length < 8 || password.length > 128) {
      setError('密码长度需为 8-128 位');
      return;
    }
    if (password !== password2) {
      setError('两次输入的密码不一致');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const res = await api<{
        me: { username: string };
        gitea_url: string;
        gitea_linked: boolean;
        local_only: boolean;
        demo_fallback: boolean;
        csrf_token: string;
      }>('/api/auth/register', {
        method: 'POST',
        body: {
          gitea_url: url,
          username: user,
          email: mail,
          display_name: displayName.trim(),
          password,
        },
        noAuthRedirect: true,
      });
      setCsrfToken(res.csrf_token);
      try {
        localStorage.setItem('wb-gitea-url', res.gitea_url);
      } catch {
        // ignore storage errors
      }
      qc.clear();
      if (res.gitea_linked) toast.success('注册成功,已在 Gitea 创建用户并自动登录');
      else if (res.demo_fallback) toast.info('注册成功,已创建本地演示账号并自动登录');
      else if (res.local_only) toast.info('本地账号已创建并自动登录(未配置 Gitea Admin Token,未同步创建 Gitea 用户)');
      else toast.success('注册成功,已自动登录');
      navigate(next, { replace: true });
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="login-page">
      <button
        type="button"
        className="btn small theme-btn login-theme"
        onClick={toggleTheme}
        aria-label="切换亮色或暗色模式"
      >
        <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
        <span>{theme === 'dark' ? '亮色' : '暗色'}</span>
      </button>
      <div className="login-shell">
        <div className="login-brand">
          <div className="brand-mark">W</div>
          <div>
            <div className="login-brand-name">Mini Workflow</div>
            <div className="login-brand-sub">AI 研发工作台</div>
          </div>
        </div>
        <div className="card login-card">
          <div className="login-head">
            <h1>注册账号</h1>
            <p>创建工作台账号并绑定 Gitea 实例;注册后自动登录进入工作台。</p>
          </div>
          <form className="login-form" onSubmit={submit}>
            <div className="field">
              <label htmlFor="register-gitea-url">Gitea 网址</label>
              <input
                id="register-gitea-url"
                value={giteaUrl}
                onChange={(e) => setGiteaUrl(e.target.value)}
                placeholder="https://git.example.com"
                autoFocus
                autoComplete="url"
                disabled={busy}
              />
              <div className="login-field-hint">
                填写服务端可访问的 Gitea 根地址;配置了 <code>WB_GITEA_ADMIN_TOKEN</code> 时会同时在 Gitea 创建用户,否则仅创建工作台本地账号。
              </div>
            </div>
            <div className="field">
              <label htmlFor="register-username">用户名</label>
              <input
                id="register-username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="3-32 位字母/数字/下划线/连字符"
                autoComplete="username"
                disabled={busy}
              />
            </div>
            <div className="field">
              <label htmlFor="register-email">邮箱</label>
              <input
                id="register-email"
                type="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="you@example.com"
                autoComplete="email"
                disabled={busy}
              />
            </div>
            <div className="field">
              <label htmlFor="register-display-name">显示名称(可选)</label>
              <input
                id="register-display-name"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                placeholder="例如:kexer"
                autoComplete="name"
                disabled={busy}
              />
            </div>
            <div className="field">
              <label htmlFor="register-password">密码</label>
              <div className="password-wrap">
                <input
                  id="register-password"
                  type={showPassword ? 'text' : 'password'}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="至少 8 位"
                  autoComplete="new-password"
                  disabled={busy}
                />
                <button
                  type="button"
                  className="btn small ghost pwd-toggle"
                  onClick={() => setShowPassword((v) => !v)}
                  disabled={busy}
                >
                  {showPassword ? '隐藏' : '显示'}
                </button>
              </div>
            </div>
            <div className="field">
              <label htmlFor="register-password2">确认密码</label>
              <input
                id="register-password2"
                type={showPassword ? 'text' : 'password'}
                value={password2}
                onChange={(e) => setPassword2(e.target.value)}
                placeholder="再次输入密码"
                autoComplete="new-password"
                disabled={busy}
              />
            </div>
            {error ? (
              <div className="login-error" role="alert">
                {error}
              </div>
            ) : null}
            <button type="submit" className="btn primary login-submit" disabled={busy}>
              {busy ? '正在创建账号...' : '注册并进入工作台'}
            </button>
          </form>
          <div className="login-switch">
            已有账号?
            <Link to={`/login?next=${encodeURIComponent(next)}`}>返回登录</Link>
          </div>
          <div className="login-foot">
            <div>本地账号密码仅保存 PBKDF2-SHA256 哈希,不保存明文;Gitea Admin Token 只在服务端环境变量中使用。</div>
            <div className="muted">
              若 Gitea 不可达且开启开发兜底,将创建本地演示账号;可用 <code>WB_ALLOW_DEV_FALLBACK=0</code> 关闭。
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

export function NotFoundPage() {
  return (
    <div className="card empty">
      页面不存在。<Link to="/requirements">返回需求列表</Link>
    </div>
  );
}

