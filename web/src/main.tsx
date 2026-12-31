import { Component, Fragment, useEffect, useState, type ErrorInfo, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Link, Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, setCsrfToken } from './api';
import type { Summary } from './types';
import { Icon, ToastHost, getTheme, setTheme, type Theme } from './ui';
import { RequirementDetailPage, RequirementsPage, TaskRedirectPage } from './pages/Requirements';
import { PullDetailPage, PullsPage } from './pages/Pulls';
import { RunDetailPage, RunsPage } from './pages/Runs';
import { AssistantsPage, LoginPage, NotFoundPage, NotificationsPage, RegisterPage, ReposPage, SshKeysPage } from './pages/Other';
import './app.css';

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 4000,
      refetchOnWindowFocus: false,
      retry: 1,
    },
  },
});

const SSE_KEYS: Record<string, string[]> = {
  'comment.created': ['comments', 'requirement', 'requirements'],
  'comment.updated': ['comments', 'requirement', 'requirements', 'runs', 'run'],
  'run.updated': ['runs', 'run', 'host', 'comments', 'requirement', 'requirements', 'pull', 'pulls', 'summary', 'tasks-compact', 'task'],
  'pull.updated': ['pulls', 'pull', 'repos', 'comments', 'requirements', 'summary'],
  'finding.updated': ['pull', 'pulls'],
  'check.updated': ['pull', 'pulls'],
  'task.updated': ['requirement', 'requirements', 'comments', 'tasks-compact', 'task'],
  'binding.updated': ['requirement', 'requirements', 'comments', 'tasks-compact', 'task'],
  'attachment.updated': ['requirement'],
  'notification.created': ['notifications', 'summary'],
  'notification.updated': ['notifications', 'summary'],
  'requirement.created': ['requirements', 'requirement'],
  'requirement.updated': ['requirements', 'requirement'],
  'host.updated': ['host'],
};

function crumbFor(pathname: string): string {
  if (pathname === '/requirements') return '需求';
  if (pathname.startsWith('/requirements/')) return '需求 / 需求详情';
  if (pathname.startsWith('/tasks/')) return '任务';
  if (pathname === '/pulls') return '代码仓库 / 代码评审';
  if (pathname.startsWith('/pulls/')) return '代码仓库 / 代码评审 / PR 详情';
  if (pathname === '/runs') return '运行中心 / 运行队列';
  if (pathname.startsWith('/runs/')) return '运行中心 / 运行队列 / Run 详情';
  if (pathname === '/repos') return '代码仓库 / 仓库列表';
  if (pathname === '/assistants') return 'AI 控制面 / 助手设置';
  if (pathname === '/notifications') return '通知';
  if (pathname.startsWith('/settings/ssh-keys') || pathname === '/ssh-keys') return '代码仓库 / SSH Key';
  return '工作台';
}

function Crumb({ text }: { text: string }) {
  const parts = text.split(' / ');
  return (
    <div className="crumb">
      {parts.map((part, i) => (
        <Fragment key={`${part}-${i}`}>
          {i > 0 ? <span className="sep">/</span> : null}
          <span className={i === parts.length - 1 ? 'current' : ''}>{part}</span>
        </Fragment>
      ))}
    </div>
  );
}

function AppShell() {
  const location = useLocation();
  const qc = useQueryClient();
  const [theme, setThemeState] = useState<Theme>(() => getTheme());
  const [ready, setReady] = useState(false);
  const [repoMenuOpen, setRepoMenuOpen] = useState(true);
  const inRepoGroup =
    location.pathname === '/repos' ||
    location.pathname.startsWith('/repos/') ||
    location.pathname === '/pulls' ||
    location.pathname.startsWith('/pulls/') ||
    location.pathname.startsWith('/settings/ssh-keys') ||
    location.pathname.startsWith('/ssh-keys');
  useEffect(() => {
    if (inRepoGroup) setRepoMenuOpen(true);
  }, [location.pathname, inRepoGroup]);
  const summaryQuery = useQuery({
    queryKey: ['summary'],
    queryFn: () => api<Summary>('/api/summary'),
    staleTime: 5000,
    refetchInterval: 30000,
  });
  const summary = summaryQuery.data;

  useEffect(() => {
    if (summary?.csrf_token) {
      setCsrfToken(summary.csrf_token);
      setReady(true);
    }
  }, [summary]);

  const loggedIn = !!summary;
  useEffect(() => {
    if (!loggedIn) return;
    const es = new EventSource('/api/events');
    const pending = new Set<string>();
    let timer: number | null = null;
    const flush = () => {
      timer = null;
      const keys = Array.from(pending);
      pending.clear();
      keys.forEach((k) => qc.invalidateQueries({ queryKey: [k] }));
    };
    const queue = (prefix: string) => {
      pending.add(prefix);
      if (timer == null) timer = window.setTimeout(flush, 120);
    };
    es.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data) as { type?: string };
        if (!msg?.type) return;
        const keys = SSE_KEYS[msg.type];
        if (keys) keys.forEach(queue);
      } catch {
        // ignore malformed events; reconnect resyncs via invalidation
      }
    };
    // On initial open and every automatic reconnect, resync mounted queries so
    // events dropped during a connection gap can never leave a run stuck in UI.
    es.onopen = () => {
      ['summary', 'requirements', 'requirement', 'comments', 'runs', 'run', 'host', 'pull', 'pulls', 'notifications', 'assistants', 'repos', 'tasks-compact'].forEach(queue);
    };
    return () => {
      es.close();
      if (timer != null) window.clearTimeout(timer);
    };
  }, [loggedIn, qc]);

  if (summaryQuery.isLoading || (!ready && !summaryQuery.isError)) {
    return <div className="app-boot">加载工作台...</div>;
  }
  if (summaryQuery.isError || !summary) {
    return (
      <div className="app-boot">
        <div className="card" style={{ maxWidth: 460, padding: 24 }}>
          <h2 style={{ marginTop: 0 }}>无法连接后端服务</h2>
          <p className="page-sub">请确认后端服务已启动。</p>
          <button type="button" className="btn primary" onClick={() => summaryQuery.refetch()}>重试</button>
        </div>
      </div>
    );
  }

  const runCount = summary.active_run_count + summary.queued_run_count;
  const navItems = [
    { section: 'requirements', label: '需求', href: '/requirements', icon: 'req', badge: 0 },
    { section: 'runs', label: '运行队列', href: '/runs', icon: 'runs', badge: runCount },
    { section: 'assistants', label: '助手设置', href: '/assistants', icon: 'bot', badge: 0 },
    { section: 'notifications', label: '通知', href: '/notifications', icon: 'bell', badge: summary.unread_notifications },
  ];
  const activeSection = (section: string) => {
    if (section === 'ssh-keys') return location.pathname.startsWith('/settings/ssh-keys') || location.pathname.startsWith('/ssh-keys');
    return location.pathname === `/${section}` || location.pathname.startsWith(`/${section}/`);
  };
  const toggleTheme = () => {
    const next = theme === 'dark' ? 'light' : 'dark';
    setTheme(next);
    setThemeState(next);
  };

  const giteaUrl = summary.me.gitea_url || '未配置 Gitea 地址';
  const userInitial = (summary.me.display_name || summary.me.username || 'U').slice(0, 1).toUpperCase();
  return (
    <div className="app">
      <aside className="sidebar">
        <Link className="brand" to="/requirements">
          <div className="brand-mark">W</div>
          <div>
            <div className="brand-name">Mini Workflow</div>
            <div className="brand-sub">AI 研发工作台</div>
          </div>
        </Link>

        <div className="workspace">
          <div className="workspace-dot">{userInitial}</div>
          <div style={{ minWidth: 0 }}>
            <div className="workspace-name">{summary.me.username} / 工作台</div>
            <div className="workspace-meta">{summary.me.role} · Gitea 已连接</div>
          </div>
          <Icon name="chevron" />
        </div>

        <nav className="nav">
          <div className="nav-section">工作台</div>
          {navItems.filter((it) => it.section === 'requirements').map((it) => (
            <Link key={it.section} className={`nav-link ${activeSection(it.section) ? 'active' : ''}`} to={it.href}>
              <span className="nav-ico"><Icon name={it.icon} /></span>
              <span className="nav-label-text">{it.label}</span>
              {it.badge ? <span className="nav-count">{it.badge}</span> : null}
            </Link>
          ))}

          <div className={`nav-group ${repoMenuOpen ? 'open' : ''} ${inRepoGroup ? 'has-active' : ''}`}>
            <button
              type="button"
              className="nav-link nav-group-head"
              onClick={() => setRepoMenuOpen((v) => !v)}
              aria-expanded={repoMenuOpen}
              aria-controls="nav-repo-submenu"
            >
              <span className="nav-ico"><Icon name="repo" /></span>
              <span className="nav-label-text">代码仓库</span>
              <span className="chevron"><Icon name="chevron" /></span>
            </button>
            {repoMenuOpen ? (
              <div className="nav-children" id="nav-repo-submenu">
                <Link className={`nav-child ${activeSection('repos') ? 'active' : ''}`} to="/repos">
                  <Icon name="repo" /><span>仓库列表</span>
                </Link>
                <Link className={`nav-child ${activeSection('pulls') ? 'active' : ''}`} to="/pulls">
                  <Icon name="pr" /><span>代码评审</span>
                  {summary.open_pr_count ? <span className="nav-count">{summary.open_pr_count}</span> : null}
                </Link>
                <Link className={`nav-child ${activeSection('ssh-keys') ? 'active' : ''}`} to="/settings/ssh-keys">
                  <Icon name="key" /><span>SSH Key</span>
                </Link>
              </div>
            ) : null}
          </div>

          {navItems.filter((it) => it.section !== 'requirements').map((it) => (
            <Link key={it.section} className={`nav-link ${activeSection(it.section) ? 'active' : ''}`} to={it.href}>
              <span className="nav-ico"><Icon name={it.icon} /></span>
              <span className="nav-label-text">{it.label}</span>
              {it.badge ? <span className="nav-count">{it.badge}</span> : null}
            </Link>
          ))}
        </nav>

        <div className="sidebar-foot">
          <div className="conn-card">
            <div className="conn-head"><span className="conn-dot" />Gitea 连接正常</div>
            <div className="conn-url mono">{giteaUrl}</div>
            <div className="conn-meta"><span>{summary.me.username}</span><span>实时同步</span></div>
          </div>
        </div>
      </aside>

      <div className="main">
        <header className="topbar">
          <div className="topbar-left">
            <Crumb text={crumbFor(location.pathname)} />
            <div className="global-search">
              <Icon name="search" />
              <span>搜索需求、任务、PR…</span>
              <span className="kbd">⌘ K</span>
            </div>
          </div>
          <div className="topbar-right">
            <button type="button" className="icon-btn" onClick={toggleTheme} title="切换亮色 / 暗色模式" aria-label="切换亮色或暗色模式">
              <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
            </button>
            <Link className="icon-btn" to="/notifications" title="通知">
              <Icon name="bell" />
              {summary.unread_notifications ? <span className="notif-dot" /> : null}
            </Link>
            <div className="user-btn" title={summary.me.gitea_url || '本地开发会话'}>
              <span className="avatar">{userInitial}</span>
              <span>
                <span className="user-name" style={{ display: 'block' }}>{summary.me.display_name}</span>
                <span className="user-role">{summary.me.role} · {summary.me.auth_method}</span>
              </span>
            </div>
            <button
              type="button"
              className="btn small ghost logout-btn"
              title="退出登录"
              onClick={async () => {
                try {
                  await api('/api/auth/logout', { method: 'POST', noAuthRedirect: true });
                } catch {
                  // ignore logout network errors; cookie is cleared on best effort
                }
                setCsrfToken('');
                qc.clear();
                window.location.assign('/login');
              }}
            >
              退出
            </button>
          </div>
        </header>
        <main className="content page-enter" key={location.pathname}>
          <Routes>
            <Route path="/" element={<Navigate to="/requirements" replace />} />
            <Route path="/login" element={<Navigate to="/requirements" replace />} />
            <Route path="/requirements" element={<RequirementsPage />} />
            <Route path="/requirements/:id" element={<RequirementDetailPage />} />
            <Route path="/tasks/:id" element={<TaskRedirectPage />} />
            <Route path="/pulls" element={<PullsPage />} />
            <Route path="/pulls/:id" element={<PullDetailPage />} />
            <Route path="/runs" element={<RunsPage />} />
            <Route path="/runs/:id" element={<RunDetailPage />} />
            <Route path="/repos" element={<ReposPage />} />
            <Route path="/assistants" element={<AssistantsPage />} />
            <Route path="/notifications" element={<NotificationsPage />} />
            <Route path="/settings/ssh-keys" element={<SshKeysPage />} />
            <Route path="/ssh-keys" element={<SshKeysPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Routes>
        </main>
      </div>
    </div>
  );
}

class ErrorBoundary extends Component<{ children: ReactNode }, { error: Error | null }> {
  state = { error: null as Error | null };
  static getDerivedStateFromError(error: Error) {
    return { error };
  }
  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('App render error', error, info);
  }
  render() {
    if (this.state.error) {
      return (
        <div className="app-boot">
          <div className="card" style={{ maxWidth: 720, padding: 24 }}>
            <h2 style={{ marginTop: 0 }}>前端渲染出错</h2>
            <pre style={{ whiteSpace: 'pre-wrap', fontSize: 12 }}>{String(this.state.error?.stack || this.state.error?.message || this.state.error)}</pre>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}

function RouterRoot() {
  const location = useLocation();
  if (location.pathname === '/login') return <LoginPage />;
  if (location.pathname === '/register') return <RegisterPage />;
  return <AppShell />;
}

function App() {
  return (
    <ErrorBoundary>
      <BrowserRouter>
        <RouterRoot />
        <ToastHost />
      </BrowserRouter>
    </ErrorBoundary>
  );
}

createRoot(document.getElementById('root') as HTMLElement).render(
  <QueryClientProvider client={queryClient}>
    <App />
  </QueryClientProvider>,
);
