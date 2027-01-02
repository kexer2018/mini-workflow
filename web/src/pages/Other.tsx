import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api, errorText, setCsrfToken, uidempotencyKey } from '../api';
import type { Assistant, AssistantStats, Notification, ProviderInfo, PullRequest, Repository, Skill, SSHKey, Summary, Task } from '../types';
import { Badge, Empty, HelpTip, Icon, LIST_PAGE_SIZE, Modal, PageHead, Pager, RUN_KIND_LABEL, fmtDateTime, fmtDuration, fmtTime, getTheme, setTheme, toast, type Theme } from '../ui';

// ---------------- Repos ----------------
type ReposResponse = {
  items: Repository[];
  total: number;
  page: number;
  page_size: number;
  total_pages: number;
  stats: { total_repos: number; branch_count: number; open_pr_count: number };
};
type BranchesResponse = { branches: string[] };
type TasksResponse = { items: (Task & { requirement_title?: string })[] };

const LANG_COLORS: Record<string, string> = {
  go: '#00add8',
  typescript: '#3178c6',
  javascript: '#eab308',
  groovy: '#4298b8',
  python: '#3572a5',
  java: '#b07219',
  kotlin: '#a97bff',
  rust: '#dea584',
  ruby: '#701516',
  php: '#4f5d95',
  'c#': '#178600',
  'c++': '#f34b7d',
  swift: '#f05138',
  shell: '#89e051',
  vue: '#41b883',
  css: '#563d7c',
  html: '#e34c26',
  markdown: '#083fa1',
  sql: '#e38c00',
  dockerfile: '#384d54',
};

export function ReposPage() {
  const [cloneRepo, setCloneRepo] = useState<Repository | null>(null);
  const [prRepo, setPrRepo] = useState<Repository | null>(null);
  const [searchInput, setSearchInput] = useState('');
  const [query, setQuery] = useState('');
  const [tab, setTab] = useState<'all' | 'pr' | 'issue'>('all');
  const [page, setPage] = useState(1);
  const { data, isLoading, isFetching, refetch, dataUpdatedAt } = useQuery({
    queryKey: ['repos', query, tab, page],
    queryFn: () => api<ReposResponse>(`/api/repos?include=branches&page=${page}&page_size=${LIST_PAGE_SIZE}&q=${encodeURIComponent(query)}&filter=${tab}`),
  });
  const { data: summary } = useQuery({
    queryKey: ['summary'],
    queryFn: () => api<Summary>('/api/summary'),
  });
  useEffect(() => {
    const t = window.setTimeout(() => {
      setQuery(searchInput.trim().toLowerCase());
      setPage(1);
    }, 200);
    return () => window.clearTimeout(t);
  }, [searchInput]);
  useEffect(() => { setPage(1); }, [tab]);
  const repos = data?.items || [];
  const totalRepos = data?.total ?? 0;
  const totalPages = data?.total_pages ?? 1;
  const giteaUrl = summary?.me.gitea_url || 'Gitea';
  const totalCount = data?.stats?.total_repos ?? 0;
  const branchCount = data?.stats?.branch_count ?? 0;
  const openPrCount = data?.stats?.open_pr_count ?? 0;
  const lastSync = dataUpdatedAt ? fmtTime(new Date(dataUpdatedAt).toISOString()) : '刚刚';
  const openFirstPr = () => {
    if (repos[0]) setPrRepo(repos[0]);
    else toast.info('当前没有可用的代码仓库，请先在 Gitea 中创建仓库');
  };
  return (
    <div className="view-repos">
      <div className="page-head">
        <div>
          <div className="eyebrow"><Icon name="repo" /> 代码仓库 / 仓库列表</div>
          <h1>仓库列表</h1>
          <p>同步自 Gitea 实例 <span className="mono">{giteaUrl}</span>，分支、Issue 与 PR 状态保持实时投影。</p>
        </div>
        <div className="head-actions">
          <button type="button" className="btn" onClick={() => refetch()} disabled={isFetching}>
            <Icon name="refresh" />{isFetching ? '同步中...' : '刷新'}
          </button>
          <button type="button" className="btn primary" onClick={openFirstPr}>
            <Icon name="plus" />从分支创建 PR
          </button>
        </div>
      </div>

      <div className="stats">
        <div className="stat">
          <div className="stat-top"><span>可访问仓库</span><Icon name="repo" /></div>
          <div className="stat-val">{totalCount}</div>
          <div className="stat-sub">当前 Gitea 账号 {summary?.me.username || '-'}</div>
        </div>
        <div className="stat">
          <div className="stat-top"><span>活跃分支</span><Icon name="branch" /></div>
          <div className="stat-val">{branchCount}</div>
          <div className="stat-sub">默认分支 {repos[0]?.default_branch || 'main'}</div>
        </div>
        <div className="stat">
          <div className="stat-top"><span>待评审 PR</span><Icon name="pr" /></div>
          <div className="stat-val">{openPrCount}</div>
          <div className="stat-sub">来自 Gitea 仓库投影</div>
        </div>
        <div className="stat">
          <div className="stat-top"><span>上次同步</span><Icon name="check" /></div>
          <div className="stat-val" style={{ fontSize: 16, paddingTop: 3 }}>{lastSync}</div>
          <div className="stat-sub">Gitea API · 自动刷新</div>
        </div>
      </div>

      <div className="repos-layout">
        <section className="panel repos-panel">
          <div className="repo-toolbar">
            <label className="search-box">
              <Icon name="search" />
              <input
                value={searchInput}
                onChange={(e) => setSearchInput(e.target.value)}
                placeholder="搜索仓库名称 / 描述 / 语言"
                aria-label="搜索代码仓库"
              />
            </label>
            <div className="segmented" role="tablist" aria-label="仓库过滤">
              <button type="button" className={tab === 'all' ? 'on' : ''} onClick={() => setTab('all')}>全部</button>
              <button type="button" className={tab === 'pr' ? 'on' : ''} onClick={() => setTab('pr')}>有活跃 PR</button>
              <button type="button" className={tab === 'issue' ? 'on' : ''} onClick={() => setTab('issue')}>有未关闭 Issue</button>
            </div>
            <div className="toolbar-spacer" />
            <span className="toolbar-count">共 {totalRepos} 个仓库</span>
          </div>
          {isLoading ? (
            <Empty small>加载仓库中...</Empty>
          ) : repos.length === 0 ? (
            <Empty small>{query ? `没有匹配「${query}」的代码仓库` : totalCount === 0 ? '当前 Gitea 账号下没有可访问的代码仓库。' : '当前筛选条件下没有代码仓库。'}</Empty>
          ) : (
            <div className="repo-list">
              {repos.map((r) => (
                <article className="repo-item" key={r.id}>
                  <div className="repo-icon"><Icon name="repo" /></div>
                  <div className="repo-main">
                    <div className="repo-title-row">
                      <h3 className="repo-title">{r.name}</h3>
                      <span className="repo-full mono">{r.full_name}</span>
                      <span className="badge slate">{r.default_branch || 'main'}</span>
                    </div>
                    <p className="repo-desc">{r.description || '暂无描述'}</p>
                    <div className="repo-metrics">
                      <span className="repo-metric">
                        <span className="lang-dot" style={{ background: LANG_COLORS[(r.lang || '').toLowerCase()] || 'var(--muted-2)' }} />
                        {r.lang || '未知语言'}
                      </span>
                      <span className="repo-metric"><Icon name="issue" /><strong>{r.issue_count ?? 0}</strong> Issues</span>
                      <span className="repo-metric"><Icon name="pr" /><strong>{r.pr_count ?? 0}</strong> Pull requests</span>
                      <span className="repo-metric"><Icon name="branch" /><strong className="mono">{r.default_branch || 'main'}</strong></span>
                    </div>
                  </div>
                  <div className="repo-side">
                    <span className="updated">{r.updated_at || r.created_at ? `更新于 ${fmtDateTime(r.updated_at || r.created_at || '')}` : ''}</span>
                    <div className="repo-actions">
                      <button type="button" className="btn small ghost" onClick={() => setCloneRepo(r)}>
                        <Icon name="copy" />复制 / 查看
                      </button>
                      <button type="button" className="btn small primary" onClick={() => setPrRepo(r)}>从分支创建 PR</button>
                    </div>
                  </div>
                </article>
              ))}
            </div>
          )}
          <Pager page={data?.page ?? page} totalPages={totalPages} total={totalRepos} pageSize={data?.page_size ?? LIST_PAGE_SIZE} unit="个仓库" onChange={setPage} />
        </section>

        <aside className="rail">
          <div className="panel rail-card">
            <h3><Icon name="spark" />快速开始</h3>
            <ol className="steps">
              <li><span className="step-num">1</span><div>在 Gitea 创建或推送代码仓库<small>工作台会自动同步可见仓库</small></div></li>
              <li><span className="step-num">2</span><div>在需求中绑定仓库与分支<small>AI 将读取仓库上下文并拆解任务</small></div></li>
              <li><span className="step-num">3</span><div>派发开发助手并评审 PR<small>测试失败会自动在沙箱中修复</small></div></li>
            </ol>
          </div>
          <div className="panel rail-card">
            <h3><Icon name="repo" />同步状态</h3>
            <div className="kv">
              <div className="kv-row"><span>实例地址</span><span className="mono">{giteaUrl}</span></div>
              <div className="kv-row"><span>同步账号</span><span>{summary?.me.username || '-'}</span></div>
              <div className="kv-row"><span>最后同步</span><span className="sync-ok"><Icon name="check" />{lastSync}</span></div>
              <div className="kv-row"><span>仓库数量</span><span>{totalCount}</span></div>
            </div>
          </div>
        </aside>
      </div>

      {cloneRepo ? <CloneModal repo={cloneRepo} onClose={() => setCloneRepo(null)} /> : null}
      {prRepo ? <CreatePRModal repo={prRepo} onClose={() => setPrRepo(null)} /> : null}
    </div>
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
        <label>本地 IDE clone 命令<HelpTip text="需先在 SSH Key 页绑定公钥后再 clone" /></label>
        <div className="preview-box mono" style={{ userSelect: 'all' }}>{`git clone ${repo.ssh_url}`}</div>
      </div>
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
        <div className="empty small inline-loading"><span className="spinner small" /> 正在从 Gitea 拉取分支,服务端缓存 30-60s...</div>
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
            <label>关联任务<HelpTip text="可选,关联后 PR 会出现在对应任务下" /></label>
            <select value={taskId} onChange={(e) => setTaskId(e.target.value)}>
              <option value="">不关联任务</option>
              {tasks.map((t) => (
                <option key={t.id} value={t.id}>{t.requirement_title || t.requirement_id} / {t.title}</option>
              ))}
            </select>
          </div>
        </>
      )}
    </Modal>
  );
}

// ---------------- Assistants / Skills ----------------
type AssistantsResponse = { items: Assistant[]; providers: ProviderInfo[]; can_edit: boolean; stats?: AssistantStats };

const AVATAR_BY_KEY: Record<string, string> = { req: 'av-req', dev: 'av-dev', review: 'av-review', ops: 'av-ops' };
const ROSTER_CLASS: Record<string, string> = { req: '', dev: 'dev', review: 'review', ops: 'ops' };
const ASSISTANT_DESC: Record<string, string> = {
  req: '阅读需求正文、附件与仓库快照，输出结构化草稿任务、验收标准与仓库建议。仅负责需求拆解，不直接创建 Issue 或修改代码。',
  dev: '在隔离沙箱中读取仓库上下文、生成代码变更、运行测试并按审查建议修复，创建或更新 PR。',
  review: '读取 PR Diff 与仓库上下文，输出结构化 findings、严重级别与修复建议，不直接修改代码。',
  ops: '读取 CI 状态与日志、对照 PR Diff 定位失败原因，输出诊断结论与下一步建议；无 rerun 工具。',
};
const TOOL_DESCRIPTIONS: Record<string, string> = {
  list_repos: '列出当前用户可见仓库与默认分支',
  get_repo_meta: '读取保护分支、检查项与仓库索引快照',
  propose_tasks: '输出草稿任务、仓库建议与验收标准',
  read_repo_context: '按相关性读取仓库文件与上下文',
  sandbox_exec: '在隔离沙箱内执行测试 / 构建命令',
  apply_patch: '在工作区应用代码修改补丁',
  create_pr: '推送分支并创建或更新 Pull Request',
  get_pull_diff: '读取 PR 结构化 Diff 与行号映射',
  write_findings: '写入结构化审查意见与修复建议',
  get_ci_status: '读取提交状态检查项',
  get_ci_logs: '读取失败检查日志（截断）',
  write_diagnose: '写入 CI 诊断结论与建议',
};

export function AssistantsPage() {
  const qc = useQueryClient();
  const [assistantModal, setAssistantModal] = useState<Assistant | null>(null);
  const [skillModal, setSkillModal] = useState<{ assistant: Assistant; skill: Skill | null } | null>(null);
  const [selectedId, setSelectedId] = useState('');
  const [tab, setTab] = useState<'config' | 'skills' | 'logs'>('config');
  const [testBusy, setTestBusy] = useState(false);
  const { data, isLoading, isFetching, refetch } = useQuery({
    queryKey: ['assistants'],
    queryFn: () => api<AssistantsResponse>('/api/assistants'),
  });
  const assistants = data?.items || [];
  const providers = data?.providers || [];
  const stats = data?.stats;
  const canEdit = data?.can_edit !== false;
  const selected = assistants.find((a) => a.id === selectedId) || assistants[0] || null;
  const allSkills = assistants.flatMap((a) => a.skills.map((s) => ({ assistant: a, skill: s })));
  const recentRuns = assistants
    .flatMap((a) => (a.recent_runs || []).map((r) => ({ ...r, assistant: a })))
    .sort((x, y) => (y.ended_at || y.created_at).localeCompare(x.ended_at || x.created_at))
    .slice(0, 24);

  const testConnection = async () => {
    if (!selected || testBusy) return;
    const provider = providers.find((p) => p.id === selected.provider.toLowerCase() || p.name.toLowerCase() === selected.provider.toLowerCase());
    setTestBusy(true);
    try {
      const res = await api<{ models: string[] }>(`/api/assistants/${selected.id}/models`, {
        method: 'POST',
        body: {
          provider_id: provider?.id || providers[0]?.id || 'deepseek',
          base_url: selected.base_url || undefined,
          api_key: selected.api_key || undefined,
        },
        idempotencyKey: uidempotencyKey(),
      });
      toast.success(`连接成功 · ${res.models.length} 个可用模型`);
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setTestBusy(false);
    }
  };

  return (
    <div className="view-assistants">
      <div className="page-head">
        <div>
          <div className="eyebrow"><Icon name="bot" /> AI 控制面 / 助手与能力</div>
          <h1>助手设置</h1>
          <p>4 个内置业务账号 · Provider 路由 · 工具白名单 · Skill 版本化与调用观测</p>
        </div>
        <div className="head-actions">
          <button type="button" className="btn" onClick={() => refetch()} disabled={isFetching}>
            <Icon name="refresh" />{isFetching ? '刷新中...' : '刷新配置'}
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={!canEdit || !selected}
            onClick={() => selected && setSkillModal({ assistant: selected, skill: null })}
          >
            <Icon name="plus" />新建 Skill
          </button>
        </div>
      </div>

      <div className="asst-toolbar">
        <div className="stat-chips">
          <span className="stat-chip"><Icon name="bot" /><b>{stats?.assistants ?? assistants.length}</b> 内置助手</span>
          <span className="stat-chip"><Icon name="spark" /><b>{stats?.providers ?? providers.length}</b> Provider</span>
          <span className="stat-chip"><Icon name="task" /><b>{stats?.skills ?? allSkills.length}</b> Skills</span>
          <span className="stat-chip"><Icon name="runs" /><b>{stats?.calls_24h ?? 0}</b> 24h 调用 · 成功率 {stats?.success_rate ?? 0}%</span>
        </div>
        <div className="toolbar-spacer" />
        <div className="segmented" role="tablist" aria-label="助手设置视图">
          <button type="button" className={tab === 'config' ? 'on' : ''} onClick={() => setTab('config')}>助手配置</button>
          <button type="button" className={tab === 'skills' ? 'on' : ''} onClick={() => setTab('skills')}>Skill 库</button>
          <button type="button" className={tab === 'logs' ? 'on' : ''} onClick={() => setTab('logs')}>调用日志</button>
        </div>
      </div>

      {isLoading ? (
        <div className="panel rail-card"><Empty>加载助手中...</Empty></div>
      ) : tab === 'config' ? (
        <div className="asst-layout">
          <aside className="panel asst-roster">
            <div className="roster-head">
              <h2>业务助手</h2>
              <span className="badge slate">{assistants.filter((a) => a.enabled).length} 启用</span>
            </div>
            <div className="roster-list">
              {assistants.map((a) => (
                <button
                  type="button"
                  className={`roster-item ${selected?.id === a.id ? 'active' : ''}`}
                  key={a.id}
                  onClick={() => setSelectedId(a.id)}
                >
                  <span className={`roster-avatar ${ROSTER_CLASS[a.key] || ''}`}>{a.name.slice(0, 1)}</span>
                  <span className="roster-main">
                    <span className="roster-name">
                      {a.name}
                      {a.enabled ? <span className="roster-status" /> : null}
                    </span>
                    <span className="roster-bot">@{a.bot}</span>
                    <span className="roster-model"><b>{a.provider}</b> · {a.model}</span>
                    <span className="roster-tags">
                      {a.supports_vision ? <span className="mini-tag">vision</span> : null}
                      {a.key === 'dev' ? <span className="mini-tag">sandbox</span> : null}
                      <span className="mini-tag">{a.tools.length} tools</span>
                      <span className="mini-tag">{a.skills.length} skills</span>
                    </span>
                  </span>
                </button>
              ))}
            </div>
            <div className="roster-foot">
              <b>仅 admin 可修改</b> · 配置与 Skill 版本化保存，run 固定引用当时版本；修改仅对新 run 生效。
            </div>
          </aside>

          {selected ? (
            <div className="asst-detail">
              <section className="panel asst-hero">
                <div className={`asst-hero-avatar asst-av-${ROSTER_CLASS[selected.key] || 'req'}`}>{selected.name.slice(0, 1)}</div>
                <div className="asst-hero-main">
                  <div className="asst-hero-title">
                    <h2>{selected.name}</h2>
                    <span className={`badge ${selected.enabled ? 'green' : 'slate'}`}>{selected.enabled ? '已启用' : '已停用'}</span>
                    <span className="badge slate">业务账号</span>
                    {selected.supports_vision ? <span className="badge blue">vision</span> : null}
                    {selected.has_api_key ? <span className="badge green">独立 Key</span> : null}
                  </div>
                  <div className="asst-hero-sub">{ASSISTANT_DESC[selected.key] || selected.prompt || '业务助手'}</div>
                  <div className="asst-hero-meta">
                    <span>Provider <b>{selected.provider}</b></span><span className="sep" />
                    <span>Model <b className="mono">{selected.model}</b></span><span className="sep" />
                    <span>最近调用 <b>{selected.call_count_24h ? `${selected.call_count_24h} 次 / 24h` : '暂无调用'}</b></span><span className="sep" />
                    <span>版本 <b className="mono">v{selected.version}</b></span>
                  </div>
                </div>
                <div className="asst-hero-actions">
                  <button type="button" className="btn small" onClick={testConnection} disabled={testBusy}>
                    {testBusy ? '测试中...' : '测试连接'}
                  </button>
                  <button type="button" className="btn small primary" disabled={!canEdit} onClick={() => setAssistantModal(selected)}>编辑配置</button>
                </div>
              </section>

              <div className="asst-grid2">
                <section className="panel asst-card">
                  <h3>模型与 Provider <span className="sub">按用户 Profile 可覆盖</span></h3>
                  <div className="config-list">
                    <div className="config-row"><span className="lbl2">Provider</span><span className="val2">{selected.provider} <span className="badge slate">OpenAI-compatible</span></span></div>
                    <div className="config-row"><span className="lbl2">Model</span><span className="val2 mono">{selected.model}</span></div>
                    <div className="config-row"><span className="lbl2">API Base</span><span className="val2 mono" title={selected.base_url}>{selected.base_url || '使用服务商默认地址'}</span></div>
                    <div className="config-row"><span className="lbl2">能力</span><span className="val2">{selected.tools.length ? <span className="badge green">Tool Calling</span> : null}{selected.supports_vision ? <> <span className="badge blue">Vision</span></> : null} <span className="badge slate">JSON</span></span></div>
                    <div className="config-row"><span className="lbl2">凭据</span><span className="val2">{selected.has_api_key ? '当前账号独立 API Key' : '使用 Provider 默认配置'}</span></div>
                  </div>
                </section>

                <section className="panel asst-card">
                  <h3>运行约束 <span className="sub">服务端执行策略</span></h3>
                  <div className="config-list">
                    <div className="config-row"><span className="lbl2">Max steps</span><span className="val2 mono">{selected.max_steps}</span></div>
                    <div className="config-row"><span className="lbl2">状态</span><span className="val2">{selected.enabled ? '已启用' : '已停用'}</span></div>
                    <div className="config-row"><span className="lbl2">调用方式</span><span className="val2">Tool Calling + 结构化输出</span></div>
                    <div className="config-row"><span className="lbl2">输出约束</span><span className="val2">JSON schema 校验 · 证据必须可定位</span></div>
                    <div className="config-row"><span className="lbl2">更新时间</span><span className="val2 mono">{selected.updated_at ? fmtDateTime(selected.updated_at) : '-'}</span></div>
                  </div>
                </section>

                <section className="panel asst-card span2">
                  <h3>工具白名单 <span className="sub">服务端强制，不在配置弹窗中放宽</span></h3>
                  <div className="tool-grid">
                    {selected.tools.length === 0 ? (
                      <div className="empty small">未配置工具</div>
                    ) : selected.tools.map((t) => (
                      <div className="tool-item" key={t}>
                        <code>{t}</code>
                        <p>{TOOL_DESCRIPTIONS[t] || '服务端授权工具'}</p>
                      </div>
                    ))}
                  </div>
                </section>

                <section className="panel asst-card">
                  <h3>Skills <span className="sub">版本化 · 仅 .md</span></h3>
                  {selected.skills.length === 0 ? (
                    <Empty small>暂无 Skill，可点击「新建 Skill」创建</Empty>
                  ) : selected.skills.map((s) => (
                    <div className="skill-row2" key={s.id}>
                      <span className="skill-icon2">MD</span>
                      <div style={{ minWidth: 0 }}>
                        <div className="skill-name2">{s.name}</div>
                        <div className="skill-meta2">applies_to: {s.applies_to} · v{s.version}{s.updated_at ? ` · 更新于 ${fmtDateTime(s.updated_at).slice(5)}` : ''}</div>
                      </div>
                      <Badge color={s.builtin ? 'violet' : 'slate'}>{s.builtin ? '内置' : '已启用'}</Badge>
                      <button
                        type="button"
                        className="btn small ghost"
                        disabled={!canEdit || !!s.builtin}
                        title={s.builtin ? '内置 Skill 只读' : undefined}
                        onClick={() => !s.builtin && setSkillModal({ assistant: selected, skill: s })}
                      >
                        编辑
                      </button>
                    </div>
                  ))}
                  <div className="call-foot">
                    <span>run 记录引用版本，可回放当时 Prompt 组合</span>
                    <button type="button" className="link-btn" onClick={() => setTab('skills')}>管理 Skill →</button>
                  </div>
                </section>

                <section className="panel asst-card">
                  <h3>最近调用 <span className="sub">24h · {selected.call_count_24h ?? 0} 次</span></h3>
                  {(selected.recent_runs || []).length === 0 ? (
                    <Empty small>暂无调用记录</Empty>
                  ) : (selected.recent_runs || []).map((r) => (
                    <div className="call-row" key={r.id}>
                      <span className={`call-dot ${r.status === 'failed' ? 'fail' : r.status === 'running' || r.status === 'queued' ? 'run' : ''}`} />
                      <span className="call-name">{RUN_KIND_LABEL[r.kind] || r.kind} · {r.subject_title || r.id}</span>
                      <span className="call-meta">{fmtTime(r.ended_at || r.created_at)}</span>
                      <span className="call-dur">{r.duration_ms != null ? fmtDuration(r.duration_ms) : r.status}</span>
                    </div>
                  ))}
                  <div className="call-foot">
                    <span>成功率 {selected.success_rate_24h ?? 0}% · 24h 调用 {selected.call_count_24h ?? 0} 次</span>
                    <button type="button" className="link-btn" onClick={() => setTab('logs')}>查看全部调用 →</button>
                  </div>
                </section>
              </div>
            </div>
          ) : (
            <div className="panel rail-card"><Empty>暂无助手配置</Empty></div>
          )}
        </div>
      ) : tab === 'skills' ? (
        <section className="panel runs-panel">
          <div className="panel-head">
            <div>
              <h2>Skill 库 <span className="badge slate" style={{ marginLeft: 4 }}>{allSkills.length}</span></h2>
              <p>全部业务助手的版本化 .md Skill；内置 Skill 只读，自定义 Skill 仅 admin 可修改，版本条件防并发覆盖</p>
            </div>
            <button type="button" className="btn small primary" disabled={!canEdit || !selected} onClick={() => selected && setSkillModal({ assistant: selected, skill: null })}>
              <Icon name="plus" />新建 Skill
            </button>
          </div>
          {allSkills.length === 0 ? (
            <Empty small>暂无 Skill</Empty>
          ) : (
            <div style={{ padding: '4px 18px 10px' }}>
              {allSkills.map(({ assistant, skill }) => (
                <div className="skill-row2" key={skill.id}>
                  <span className="skill-icon2">MD</span>
                  <div style={{ minWidth: 0, flex: 1 }}>
                    <div className="skill-name2">{skill.name} <span className="mini-tag">{assistant.name}</span></div>
                    <div className="skill-meta2">applies_to: {skill.applies_to} · v{skill.version}{skill.description ? ` · ${skill.description}` : ''}{skill.updated_at ? ` · 更新于 ${fmtDateTime(skill.updated_at)}` : ''}</div>
                  </div>
                  <Badge color={skill.builtin ? 'violet' : 'slate'}>{skill.builtin ? '内置' : '已启用'}</Badge>
                  <button
                    type="button"
                    className="btn small ghost"
                    disabled={!canEdit || !!skill.builtin}
                    title={skill.builtin ? '内置 Skill 只读' : undefined}
                    onClick={() => !skill.builtin && setSkillModal({ assistant, skill })}
                  >
                    编辑
                  </button>
                </div>
              ))}
            </div>
          )}
        </section>
      ) : (
        <section className="panel runs-panel">
          <div className="panel-head">
            <div>
              <h2>调用日志 <span className="badge slate" style={{ marginLeft: 4 }}>{recentRuns.length}</span></h2>
              <p>最近助手 run 记录（来自 agent_run 投影，按时间倒序）</p>
            </div>
          </div>
          {recentRuns.length === 0 ? (
            <Empty small>暂无调用记录</Empty>
          ) : (
            <table className="run-table">
              <thead>
                <tr><th>RUN</th><th>助手</th><th>类型 / 目标</th><th>结果</th><th>耗时</th><th>时间</th></tr>
              </thead>
              <tbody>
                {recentRuns.map((r) => {
                  const cls = r.status === 'succeeded' ? 'ok' : r.status === 'failed' ? 'fail' : 'cancel';
                  return (
                    <tr key={r.id}>
                      <td className="mono"><Link className="run-link" to={`/runs/${r.id}`}>{r.id}</Link></td>
                      <td>{r.assistant.name}</td>
                      <td>{RUN_KIND_LABEL[r.kind] || r.kind} · {r.subject_title || '-'}</td>
                      <td><span className={`status-pill ${cls}`}>{r.status === 'succeeded' ? '✓ 成功' : r.status === 'failed' ? '✗ 失败' : r.status}</span></td>
                      <td className="mono">{r.duration_ms != null ? fmtDuration(r.duration_ms) : '-'}</td>
                      <td className="mono">{fmtDateTime(r.ended_at || r.created_at)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </section>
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
    </div>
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
  const initialProvider =
    providers.find((p) => p.id === assistant.provider.toLowerCase() || p.name.toLowerCase() === assistant.provider.toLowerCase())?.id ||
    providers[0]?.id ||
    'deepseek';
  const [providerId, setProviderId] = useState(initialProvider);
  const [model, setModel] = useState(assistant.model);
  const [models, setModels] = useState<string[]>(
    () => providers.find((p) => p.id === initialProvider)?.models || [],
  );
  const [modelsBusy, setModelsBusy] = useState(false);
  const [modelError, setModelError] = useState('');
  const [baseUrl, setBaseUrl] = useState(assistant.base_url || '');
  const [apiKey, setApiKey] = useState(assistant.api_key || '');
  const [showKey, setShowKey] = useState(false);
  const [clearKey, setClearKey] = useState(false);
  const [vision, setVision] = useState(assistant.supports_vision);
  const [prompt, setPrompt] = useState(assistant.prompt);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const provider = providers.find((p) => p.id === providerId);
  const isCustom = provider?.id === 'custom';
  const refreshModels = async () => {
    setModelsBusy(true);
    setModelError('');
    try {
      const res = await api<{ models: string[] }>(`/api/assistants/${assistant.id}/models`, {
        method: 'POST',
        body: {
          provider_id: providerId,
          base_url: baseUrl.trim() || undefined,
          api_key: apiKey.trim() || undefined,
        },
        idempotencyKey: uidempotencyKey(),
      });
      setModels(res.models);
      if (res.models.length === 0) {
        setModelError('接口未返回任何模型，可手动填写模型名称');
      } else {
        if (!model.trim() || (isCustom && !res.models.includes(model))) setModel(res.models[0]);
        toast.success(`已刷新模型列表（${res.models.length} 个）`);
      }
    } catch (err) {
      setModelError(errorText(err));
    } finally {
      setModelsBusy(false);
    }
  };
  const submit = async () => {
    if (!model.trim()) {
      setError('请填写模型名称');
      return;
    }
    if (baseUrl.trim() && !/^https?:\/\//i.test(baseUrl.trim())) {
      setError('Base URL 必须以 http:// 或 https:// 开头');
      return;
    }
    if (isCustom && !baseUrl.trim()) {
      setError('自定义 Provider 需要填写 Base URL');
      return;
    }
    setBusy(true);
    setError('');
    try {
      await api(`/api/assistants/${assistant.id}`, {
        method: 'PATCH',
        body: {
          provider_id: providerId,
          model: model.trim(),
          base_url: baseUrl.trim(),
          supports_vision: vision,
          system_prompt: prompt,
          version: assistant.version,
          ...(apiKey.trim() ? { api_key: apiKey.trim() } : (assistant.has_api_key || clearKey ? { clear_api_key: true } : {})),
        },
        idempotencyKey: uidempotencyKey(),
      });
      toast.success('助手配置已保存,仅对当前账号生效,新 run 生效');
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
      className="modal-assistant"
      footer={
        <>
          <span className="modal-foot-note">仅对当前账号生效，保存后新 run 使用此配置</span>
          <button type="button" className="btn" onClick={onClose}>取消</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? '保存中...' : '保存配置'}</button>
        </>
      }
    >
      <div className="asst-profile">
        <span className={`avatar lg ${AVATAR_BY_KEY[assistant.key] || 'av-req'}`}>{assistant.name.slice(0, 1)}</span>
        <div className="asst-profile-info">
          <div className="asst-profile-name">
            <h3>{assistant.name}</h3>
            <Badge color="slate">内置业务账号</Badge>
          </div>
          <div className="muted mono small">@{assistant.bot}</div>
        </div>
        <span className="asst-scope-pill"><Icon name="key" />个人配置</span>
      </div>
      <div className="asst-config">
        <section className="asst-section">
          <div className="asst-section-head">
            <div>
              <h3>模型接入</h3>
              <p>选择服务商并配置模型与凭据，刷新按钮可从服务商拉取可用模型。</p>
            </div>
            <span className="asst-state">{isCustom ? '自定义 · OpenAI 兼容' : provider?.name || '未选择'}</span>
          </div>
          <div className="form-row">
            <div className="field">
              <label>Provider</label>
              <select
                value={providerId}
                onChange={(e) => {
                  const nextId = e.target.value;
                  setProviderId(nextId);
                  setModels(providers.find((p) => p.id === nextId)?.models || []);
                  setModelError('');
                }}
              >
                {providers.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
              </select>
            </div>
            <div className="field">
              <label>Model<HelpTip text="点击右侧刷新按钮从 Provider 的 /models 接口拉取可用模型后选择" /></label>
              <div className="model-picker">
                {models.length > 0 ? (
                  <select value={model} onChange={(e) => setModel(e.target.value)}>
                    {model && !models.includes(model) ? <option value={model}>{model}（当前）</option> : null}
                    {!model ? <option value="">请选择模型</option> : null}
                    {models.map((m) => <option key={m} value={m}>{m}</option>)}
                  </select>
                ) : (
                  <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="输入模型名称，或刷新获取" spellCheck={false} />
                )}
                <button
                  type="button"
                  className="btn small icon-btn model-refresh"
                  onClick={refreshModels}
                  disabled={modelsBusy}
                  title="刷新模型列表"
                  aria-label="刷新模型列表"
                >
                  <Icon name="refresh" />
                </button>
              </div>
              {modelError ? <div className="error-text">{modelError}</div> : null}
            </div>
          </div>
          <div className="field">
            <label>Base URL<HelpTip text="每个助手可单独覆盖 Provider 默认地址；自定义 Provider 必填，按 OpenAI 兼容协议调用 /chat/completions" /></label>
            <input
              value={baseUrl}
              onChange={(e) => setBaseUrl(e.target.value)}
              placeholder={isCustom ? 'https://your-host/v1' : '留空使用服务商官方地址'}
              autoComplete="off"
              spellCheck={false}
            />
            <div className="field-hint">
              {isCustom
                ? <>按 OpenAI 兼容协议调用 <span className="mono">{baseUrl.trim().replace(/\/+$/, '') || 'https://your-host/v1'}/chat/completions</span></>
                : '留空使用服务商默认地址；也可填写兼容网关地址。'}
            </div>
          </div>
          <div className="field">
            <div className="field-label-row">
              <label>API Key<HelpTip text="每个助手可配置独立 Key；仅保存在本机数据库，只对当前账号可见" /></label>
              {assistant.has_api_key ? (
                clearKey ? (
                  <button type="button" className="btn small ghost asst-clear-btn" onClick={() => setClearKey(false)}>
                    <Icon name="undo" />Undo
                  </button>
                ) : (
                  <button
                    type="button"
                    className="btn small ghost asst-clear-btn danger"
                    onClick={() => { setClearKey(true); setApiKey(''); setShowKey(false); }}
                  >
                    <Icon name="trash" />Clear
                  </button>
                )
              ) : null}
            </div>
            <div className="secret-input">
              <input
                type={showKey ? 'text' : 'password'}
                value={apiKey}
                onChange={(e) => { setApiKey(e.target.value); if (e.target.value) setClearKey(false); }}
                placeholder={clearKey ? '保存后将清除 API Key' : '输入该助手的 API Key'}
                autoComplete="new-password"
                spellCheck={false}
              />
              <button
                type="button"
                className="secret-eye"
                onClick={() => setShowKey((v) => !v)}
                title={showKey ? '隐藏 API Key' : '显示 API Key'}
                aria-label={showKey ? '隐藏 API Key' : '显示 API Key'}
              >
                <Icon name={showKey ? 'eyeOff' : 'eye'} />
              </button>
            </div>
            <div className="field-hint">
              {clearKey ? '保存后将清除已保存的 API Key。' : '仅当前账号可见；留空保存会清除已保存的 Key。'}
            </div>
          </div>
          <label className="asst-toggle">
            <input type="checkbox" checked={vision} onChange={(e) => setVision(e.target.checked)} />
            <span className="asst-toggle-text">
              <strong>支持 vision 图片输入</strong>
              <small>开启后助手可接收图片附件（supports_vision）</small>
            </span>
          </label>
        </section>
        <section className="asst-section">
          <div className="asst-section-head">
            <div>
              <h3>行为配置</h3>
              <p>定义助手的角色设定与可调用的工具范围。</p>
            </div>
          </div>
          <div className="field">
            <div className="field-label-row">
              <label>System Prompt</label>
              <span className="field-count">{prompt.length.toLocaleString()} / 20,000</span>
            </div>
            <textarea rows={6} value={prompt} onChange={(e) => setPrompt(e.target.value)} />
          </div>
          <div className="field">
            <label>工具白名单<HelpTip text="服务端强制，助手只能使用这些工具" /></label>
            <div className="asst-tools">
              {assistant.tools.map((t) => <span className="chip mono" key={t}>{t}</span>)}
            </div>
          </div>
        </section>
      </div>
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
        <label>说明<HelpTip text="可选,一句话说明 Skill 用途" /></label>
        <input value={description} onChange={(e) => setDescription(e.target.value)} placeholder="一句话说明用途" />
      </div>
      <div className="field">
        <label>applies_to</label>
        <select value={appliesTo} onChange={(e) => setAppliesTo(e.target.value)}>
          {['decompose', 'implement', 'review', 'diagnose'].map((v) => <option key={v} value={v}>{v}</option>)}
        </select>
      </div>
      <div className="field">
        <label>内容<HelpTip text="支持 Markdown,最多 32KB" /></label>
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
    </Modal>
  );
}

// ---------------- Notifications ----------------
type NotificationsResponse = { items: Notification[]; unread_count: number; total: number; page: number; page_size: number; total_pages: number };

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
  const [page, setPage] = useState(1);
  const { data, isLoading } = useQuery({
    queryKey: ['notifications', page],
    queryFn: () => api<NotificationsResponse>(`/api/notifications?page=${page}&page_size=${LIST_PAGE_SIZE}`),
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
      <Pager standalone page={data?.page ?? page} totalPages={data?.total_pages ?? 1} total={data?.total ?? 0} pageSize={data?.page_size ?? LIST_PAGE_SIZE} onChange={setPage} />
    </>
  );
}

// ---------------- SSH keys ----------------
type SSHKeysResponse = {
  items: SSHKey[];
  clone_example: string;
  total: number;
  page: number;
  page_size: number;
  total_pages: number;
};

function maskPublicKey(key: string): string {
  const [type, blob] = key.trim().split(/\s+/);
  if (!type || !blob) return '****';
  return `${type} ${blob.slice(0, 6)}****`;
}

export function SshKeysPage() {
  const qc = useQueryClient();
  const [title, setTitle] = useState('');
  const [publicKey, setPublicKey] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [page, setPage] = useState(1);
  const { data, isLoading } = useQuery({
    queryKey: ['ssh-keys', page],
    queryFn: () => api<SSHKeysResponse>(`/api/me/ssh-keys?page=${page}&page_size=${LIST_PAGE_SIZE}`),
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
      toast.success('公钥已绑定到账号');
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
      <PageHead title="SSH Key" />
      <div className="card">
        <div className="card-head">
          <div><h2>已绑定的公钥</h2></div>
          <Badge color="slate">{data?.total ?? keys.length} 个</Badge>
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
                    <div className="mono small ssh-pub">{maskPublicKey(k.public_key)}</div>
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
        <Pager page={data?.page ?? page} totalPages={data?.total_pages ?? 1} total={data?.total ?? 0} pageSize={data?.page_size ?? LIST_PAGE_SIZE} unit="个公钥" onChange={setPage} />
      </div>
      <div className="card section">
        <div className="card-head">
          <div><h2>添加 SSH 公钥</h2></div>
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
            <label>公钥<HelpTip text="需为 OpenSSH 公钥格式,例如 ssh-ed25519 AAAA..." /></label>
            <textarea rows={4} value={publicKey} onChange={(e) => setPublicKey(e.target.value)} placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5... kexer@macbook" />
          </div>
          {error ? <div className="error-text">{error}</div> : null}
          <div className="ssh-form-foot">
            <span className="hint">示例 clone 地址<HelpTip text={cloneExample} /></span>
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

  useEffect(() => {
    let alive = true;
    api<{ gitea_url?: string }>('/api/auth/config', { noAuthRedirect: true })
      .then((cfg) => {
        if (!alive || !cfg.gitea_url) return;
        setGiteaUrl((prev) => prev || cfg.gitea_url || '');
      })
      .catch(() => {
        // optional prefill endpoint
      });
    return () => {
      alive = false;
    };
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
      else if (res.demo_fallback) toast.info(`未连接 ${platform.label}，已使用离线账号进入工作台`);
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
              <label>代码托管平台<HelpTip text="GitHub 使用用户名与访问令牌登录;Gitea 使用自建账号密码登录" /></label>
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
            </div>
            {platform.id === 'gitea' ? (
              <div className="field">
                <label htmlFor="login-gitea-url">Gitea 实例地址<HelpTip text="填写服务端可访问的 Gitea 根地址(含 http:// 或 https://),不要带 /api 或仓库路径" /></label>
                <input
                  id="login-gitea-url"
                  value={giteaUrl}
                  onChange={(e) => setGiteaUrl(e.target.value)}
                  placeholder="https://git.example.com"
                  autoFocus
                  autoComplete="url"
                  disabled={busy}
                />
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
              <label htmlFor="login-password">
                {platform.id === 'github' ? '访问令牌' : '密码'}
                {platform.id === 'github' ? <HelpTip text="填写具有 read:user 权限的 Personal Access Token" /> : null}
              </label>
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

  useEffect(() => {
    let alive = true;
    api<{ gitea_url?: string }>('/api/auth/config', { noAuthRedirect: true })
      .then((cfg) => {
        if (!alive || !cfg.gitea_url) return;
        setGiteaUrl((prev) => prev || cfg.gitea_url || '');
      })
      .catch(() => {
        // optional prefill endpoint
      });
    return () => {
      alive = false;
    };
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
      else if (res.demo_fallback) toast.info('注册成功，已创建本地账号并自动登录');
      else if (res.local_only) toast.info('本地账号已创建并自动登录');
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
              <label htmlFor="register-gitea-url">Gitea 实例地址<HelpTip text="填写服务端可访问的 Gitea 根地址" /></label>
              <input
                id="register-gitea-url"
                value={giteaUrl}
                onChange={(e) => setGiteaUrl(e.target.value)}
                placeholder="https://git.example.com"
                autoFocus
                autoComplete="url"
                disabled={busy}
              />
            </div>
            <div className="field">
              <label htmlFor="register-username">用户名<HelpTip text="3-32 位字母 / 数字 / 下划线 / 连字符" /></label>
              <input
                id="register-username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="请输入用户名"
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
              <label htmlFor="register-display-name">显示名称<HelpTip text="可选,其他成员看到的名字" /></label>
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
              <label htmlFor="register-password">密码<HelpTip text="至少 8 位" /></label>
              <div className="password-wrap">
                <input
                  id="register-password"
                  type={showPassword ? 'text' : 'password'}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="请输入密码"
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

