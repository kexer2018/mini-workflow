import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { createPortal } from 'react-dom';

export const ICONS: Record<string, string> = {
  req: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h12M8 12h12M8 18h12"/><path d="M4 6h.01M4 12h.01M4 18h.01"/></svg>',
  pr: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="6" r="2.4"/><circle cx="6" cy="18" r="2.4"/><circle cx="18" cy="18" r="2.4"/><path d="M6 8.4v7.2M18 15.6V9a3 3 0 0 0-3-3h-4"/><path d="M13 4l-2 2 2 2"/></svg>',
  repo: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"/></svg>',
  code: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M10 9l-2.5 3L10 15M14 9l2.5 3L14 15"/></svg>',
  chevron: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 6l6 6-6 6"/></svg>',
  bot: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="8" width="16" height="11" rx="3"/><path d="M12 4v4M8.5 13h.01M15.5 13h.01M9 16h6"/></svg>',
  bell: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9a6 6 0 1 1 12 0c0 6 2.5 6.5 3 8H3c.5-1.5 3-2 3-8z"/><path d="M10 20a2 2 0 0 0 4 0"/></svg>',
  key: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="15" r="4"/><path d="M11 12l8-8M16 4l3 3M13 7l3 3"/></svg>',
  runs: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.01M7 17h.01M11 7h6M11 17h6"/></svg>',
  sun: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>',
  moon: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 14.5A8.5 8.5 0 1 1 9.5 3.5a7 7 0 0 0 11 11z"/></svg>',
  github: '<svg viewBox="0 0 24 24" fill="currentColor"><path d="M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12"/></svg>',
  gitea: '<svg viewBox="0 0 24 24" fill="currentColor"><path d="M4.209 4.603c-.247 0-.525.02-.84.088-.333.07-1.28.283-2.054 1.027C-.403 7.25.035 9.685.089 10.052c.065.446.263 1.687 1.21 2.768 1.749 2.141 5.513 2.092 5.513 2.092s.462 1.103 1.168 2.119c.955 1.263 1.936 2.248 2.89 2.367 2.406 0 7.212-.004 7.212-.004s.458.004 1.08-.394c.535-.324 1.013-.893 1.013-.893s.492-.527 1.18-1.73c.21-.37.385-.729.538-1.068 0 0 2.107-4.471 2.107-8.823-.042-1.318-.367-1.55-.443-1.627-.156-.156-.366-.153-.366-.153s-4.475.252-6.792.306c-.508.011-1.012.023-1.512.027v4.474l-.634-.301c0-1.39-.004-4.17-.004-4.17-1.107.016-3.405-.084-3.405-.084s-5.399-.27-5.987-.324c-.187-.011-.401-.032-.648-.032zm.354 1.832h.111s.271 2.269.6 3.597C5.549 11.147 6.22 13 6.22 13s-.996-.119-1.641-.348c-.99-.324-1.409-.714-1.409-.714s-.73-.511-1.096-1.52C1.444 8.73 2.021 7.7 2.021 7.7s.32-.859 1.47-1.145c.395-.106.863-.12 1.072-.12zm8.33 2.554c.26.003.509.127.509.127l.868.422-.529 1.075a.686.686 0 0 0-.614.359.685.685 0 0 0 .072.756l-.939 1.924a.69.69 0 0 0-.66.527.687.687 0 0 0 .347.763.686.686 0 0 0 .867-.206.688.688 0 0 0-.069-.882l.916-1.874a.667.667 0 0 0 .237-.02.657.657 0 0 0 .271-.137 8.826 8.826 0 0 1 1.016.512.761.761 0 0 1 .286.282c.073.21-.073.569-.073.569-.087.29-.702 1.55-.702 1.55a.692.692 0 0 0-.676.477.681.681 0 1 0 1.157-.252c.073-.141.141-.282.214-.431.19-.397.515-1.16.515-1.16.035-.066.218-.394.103-.814-.095-.435-.48-.638-.48-.638-.467-.301-1.116-.58-1.116-.58s0-.156-.042-.27a.688.688 0 0 0-.148-.241l.516-1.062 2.89 1.401s.48.218.583.619c.073.282-.019.534-.069.657-.24.587-2.1 4.317-2.1 4.317s-.232.554-.748.588a1.065 1.065 0 0 1-.393-.045l-.202-.08-4.31-2.1s-.417-.218-.49-.596c-.083-.31.104-.691.104-.691l2.073-4.272s.183-.37.466-.497a.855.855 0 0 1 .35-.077z"/></svg>',
  task: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M8.5 12l2.5 2.5 4.5-5"/></svg>',
  comment: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 5h16v11H9l-5 4V5z"/></svg>',
  search: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="6"/><path d="M20 20l-4.2-4.2"/></svg>',
  refresh: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20 11a8 8 0 1 0-2.3 6.3"/><path d="M20 4v7h-7"/></svg>',
  branch: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="5" r="2"/><circle cx="6" cy="19" r="2"/><circle cx="18" cy="7" r="2"/><path d="M6 7v10M18 9c0 4-6 3-12 5"/></svg>',
  eye: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/></svg>',
  eyeOff: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3l18 18"/><path d="M10.6 6.2A10.7 10.7 0 0 1 12 5c6.5 0 10 7 10 7a18 18 0 0 1-2.3 3.3"/><path d="M6.5 7.6A18 18 0 0 0 2 12s3.5 7 10 7c1.5 0 2.9-.3 4.1-.8"/></svg>',
  issue: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="8"/><circle cx="12" cy="12" r="2.4" fill="currentColor"/></svg>',
  trash: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 7h16M9 7V5h6v2M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12M10 11v6M14 11v6"/></svg>',
  undo: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 9h11a5 5 0 0 1 0 10h-6"/><path d="M8 5L4 9l4 4"/></svg>',
  spark: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l1.8 5.2L19 10l-5.2 1.8L12 17l-1.8-5.2L5 10l5.2-1.8L12 3z"/><path d="M19 16l.8 2.2L22 19l-2.2.8L19 22l-.8-2.2L16 19l2.2-.8L19 16z"/></svg>',
  check: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12l5 5L20 7"/></svg>',
  copy: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="8" y="8" width="11" height="11" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>',
  plus: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M12 5v14M5 12h14"/></svg>',
  clock: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>',
};

export function Icon({ name }: { name: string }) {
  return <span className="ui-icon" dangerouslySetInnerHTML={{ __html: ICONS[name] || '' }} />;
}

// ---------------- formatting ----------------
export function escapeHtml(value: unknown): string {
  return String(value ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function Markdown({ text }: { text: string }) {
  const html = useMemo(() => {
    let t = escapeHtml(text);
    t = t.replace(/`([^`\n]+)`/g, '<code>$1</code>');
    t = t.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
    t = t.replace(/\n/g, '<br>');
    return t;
  }, [text]);
  return <span dangerouslySetInnerHTML={{ __html: html }} />;
}

export function fmtTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
}

export function fmtDateTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (sameDay) return `${hh}:${mm}`;
  return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${hh}:${mm}`;
}

export function fmtBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

export function fmtDuration(ms?: number): string {
  if (ms == null) return '-';
  if (ms < 1000) return `${ms}ms`;
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  return `${m}m ${s % 60}s`;
}

export function shortSha(sha?: string): string {
  return (sha || '').slice(0, 7);
}

export const TASK_STATUS_META: Record<string, [string, string]> = {
  draft: ['草稿', 'slate'],
  open: ['待开发', 'blue'],
  in_progress: ['开发中', 'amber'],
  in_review: ['待评审', 'violet'],
  done: ['已完成', 'green'],
  closed: ['已关闭', 'slate'],
};

export const WAIT_REASON_LABEL: Record<string, string> = {
  user_quota: '等待用户并发配额',
  sandbox_slot: '等待沙箱槽位',
  provider_semaphore: '等待模型并发',
  worker_busy: 'Worker 执行容量已满',
  repo_index: '等待仓库索引',
};

export const RUN_KIND_LABEL: Record<string, string> = {
  decompose: '需求拆解',
  implement: '代码实现',
  review: '代码评审',
  diagnose: 'CI 诊断',
  repo_index: '仓库索引',
};

export const RUN_PHASE_LABEL: Record<string, string> = {
  prepare: 'prepare 准备',
  execute: 'execute 执行',
  publish: 'publish 发布',
  finalize: 'finalize 完成',
};

export const REQ_STATUS_LABEL: Record<string, [string, string]> = {
  pending_decompose: ['待拆解', 'slate'],
  in_progress: ['进行中', 'blue'],
  done: ['已完成', 'green'],
  closed: ['已关闭', 'slate'],
};

export const SEVERITY_META: Record<string, [string, string]> = {
  blocker: ['BLOCKER', 'red'],
  major: ['MAJOR', 'amber'],
  minor: ['MINOR', 'blue'],
  nit: ['NIT', 'slate'],
};

export const VERDICT_LABEL: Record<string, [string, string]> = {
  approved: ['approved', 'green'],
  changes_requested: ['changes_requested', 'amber'],
  partial: ['partial', 'amber'],
  invalid: ['invalid', 'red'],
};

export function Badge({ children, color }: { children: ReactNode; color?: string }) {
  return <span className={`badge ${color || 'slate'}`}>{children}</span>;
}

// ---------------- Toast (single-slot latest-wins, coalesces identical text) ----------------
export type ToastType = 'success' | 'info' | 'warning' | 'error';
type ToastItem = { id: number; text: string; type: ToastType; duration: number; nonce: number };

const TOAST_GLYPH: Record<ToastType, string> = { success: 'v', error: '!', warning: '!', info: 'i' };
let toastSeq = 0;
let pushToast: ((item: ToastItem) => void) | null = null;
let currentToast: ToastItem | null = null;

function inferToastType(text: string): ToastType {
  if (/失败|无法|不能|不可|未通过|过期|错误|请输入|请选择|请先|尚未|没有可|冲突|未配置|禁止/.test(text)) return 'warning';
  if (/已复制|已创建|已新增|已删除|已合并|已保存|已更新|已取消|已忽略|已重新打开|已标记|已采纳|已完成|绑定成功|移除|通过/.test(text)) return 'success';
  return 'info';
}

function showToast(text: string, type?: ToastType, duration?: number) {
  const t = type || inferToastType(text);
  const dur = duration ?? (t === 'error' ? 4200 : t === 'warning' ? 3400 : 2600);
  if (currentToast && currentToast.text === text && currentToast.type === t) {
    currentToast = { ...currentToast, duration: dur, nonce: currentToast.nonce + 1 };
  } else {
    currentToast = { id: ++toastSeq, text, type: t, duration: dur, nonce: 0 };
  }
  pushToast?.(currentToast);
}

type ToastFn = ((text: string, type?: ToastType) => void) & {
  success: (text: string) => void;
  info: (text: string) => void;
  warning: (text: string) => void;
  error: (text: string) => void;
};

export const toast: ToastFn = Object.assign(
  (text: string, type?: ToastType) => showToast(text, type),
  {
    success: (text: string) => showToast(text, 'success'),
    info: (text: string) => showToast(text, 'info'),
    warning: (text: string) => showToast(text, 'warning'),
    error: (text: string) => showToast(text, 'error'),
  },
);

export function ToastHost() {
  const [item, setItem] = useState<ToastItem | null>(null);
  const [paused, setPaused] = useState(false);
  const [leaving, setLeaving] = useState(false);
  const timerRef = useRef<number | null>(null);
  const remainingRef = useRef(0);
  const startedRef = useRef(0);

  const clearTimer = () => {
    if (timerRef.current != null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  };

  const dismiss = useCallback(() => {
    clearTimer();
    setLeaving(true);
    window.setTimeout(() => {
      setItem(null);
      setLeaving(false);
      setPaused(false);
      if (currentToast && currentToast.id === item?.id) currentToast = null;
    }, 180);
  }, [item]);

  const arm = useCallback((ms: number) => {
    clearTimer();
    startedRef.current = Date.now();
    remainingRef.current = ms;
    timerRef.current = window.setTimeout(() => dismiss(), Math.max(200, ms));
  }, [dismiss]);

  useEffect(() => {
    pushToast = (next) => {
      setLeaving(false);
      setPaused(false);
      setItem((prev) => {
        if (prev && prev.id === next.id && prev.nonce !== next.nonce) return { ...prev, nonce: next.nonce, duration: next.duration };
        return next;
      });
    };
    return () => {
      pushToast = null;
    };
  }, []);

  useEffect(() => {
    if (!item) return;
    remainingRef.current = item.duration;
    arm(item.duration);
    return clearTimer;
  }, [item, arm]);

  if (!item) return null;
  const onEnter = () => {
    if (paused || leaving) return;
    clearTimer();
    remainingRef.current = Math.max(400, remainingRef.current - (Date.now() - startedRef.current));
    setPaused(true);
  };
  const onLeave = () => {
    if (!paused || leaving) return;
    setPaused(false);
    arm(remainingRef.current);
  };
  return createPortal(
    <div id="wb-toast-root" className="toast-stack" role="region" aria-live="polite" aria-label="消息提示">
      <div
        key={`${item.id}-${item.nonce}`}
        className={`toast toast-${item.type} ${leaving ? 'is-leaving' : ''} ${paused ? 'is-paused' : ''}`}
        role={item.type === 'error' ? 'alert' : 'status'}
        style={{ ['--toast-duration' as string]: `${item.duration}ms` }}
        onMouseEnter={onEnter}
        onMouseLeave={onLeave}
      >
        <span className="toast-ico" aria-hidden="true">{TOAST_GLYPH[item.type]}</span>
        <span className="toast-msg">{item.text}</span>
        <button type="button" className="toast-close" aria-label="关闭提示" onClick={dismiss}>✕</button>
        <span className="toast-progress" aria-hidden="true" />
      </div>
    </div>,
    document.body,
  );
}

// ---------------- Modal ----------------
export function Modal({
  title,
  onClose,
  onSubmit,
  children,
  footer,
  error,
  wide,
  className,
}: {
  title: ReactNode;
  onClose: () => void;
  onSubmit?: (e: FormEvent) => void;
  children: ReactNode;
  footer?: ReactNode;
  error?: string;
  wide?: boolean;
  className?: string;
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    const prev = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      window.removeEventListener('keydown', onKey);
      document.body.style.overflow = prev;
    };
  }, [onClose]);

  const inner = (
    <>
      <div className="modal-head">
        <h2>{title}</h2>
        <button type="button" className="icon-close" data-action="close-modal" aria-label="关闭" onClick={onClose}>✕</button>
      </div>
      <div className="modal-body">
        {children}
        {error ? <div className="error-text">{error}</div> : null}
      </div>
      {footer ? <div className="modal-foot">{footer}</div> : null}
    </>
  );

  return createPortal(
    <div
      className="overlay modal-enter"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className={`modal${wide ? ' modal-wide' : ''}${className ? ` ${className}` : ''}`} role="dialog" aria-modal="true">
        {onSubmit ? (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              onSubmit(e);
            }}
          >
            {inner}
          </form>
        ) : (
          inner
        )}
      </div>
    </div>,
    document.body,
  );
}

export function PageHead({ title, sub, actions }: { title: string; sub?: string; actions?: ReactNode }) {
  return (
    <div className="page-head">
      <div>
        <h1>{title}</h1>
        {sub ? <p className="page-sub">{sub}</p> : null}
      </div>
      {actions ? <div className="page-actions">{actions}</div> : null}
    </div>
  );
}

export const LIST_PAGE_SIZE = 10;

export function fmtTimeoutSec(sec: number | undefined, inheritLabel = '继承默认'): string {
	if (!sec || sec <= 0) return inheritLabel;
	if (sec % 60 === 0) return `${sec / 60} 分钟`;
	return `${sec} 秒`;
}

export function timeoutSourceLabel(source?: string): string {
	switch (source) {
		case 'run_override':
			return '本次派发覆盖';
		case 'task':
			return '任务设置';
		case 'global_default':
			return '全局默认';
		case 'ai':
			return 'AI 建议';
		case 'suggested':
			return '系统建议';
		case 'manual':
			return '手动设置';
		default:
			return source || '';
	}
}

export function Pager({
	page, totalPages, total, pageSize, onChange, unit = '条', compact = false, standalone = false,
}: {
	page: number; totalPages: number; total: number; pageSize: number;
	onChange: (page: number) => void; unit?: string; compact?: boolean; standalone?: boolean;
}) {
	const pages = Math.max(1, totalPages || Math.ceil(total / Math.max(1, pageSize)));
	if (total <= pageSize && pages <= 1) return null;
	const current = Math.min(Math.max(1, page), pages);
	const candidates = new Set<number>([1, pages, current, current - 1, current + 1]);
	if (current <= 3) candidates.add(2);
	if (current >= pages - 2) candidates.add(pages - 1);
	const sorted = [...candidates].filter((n) => n >= 1 && n <= pages).sort((a, b) => a - b);
	const items: (number | string)[] = [];
	let last = 0;
	for (const n of sorted) {
		if (last && n - last > 1) items.push(`gap-${last}`);
		items.push(n);
		last = n;
	}
	return (
		<div className={`pager${compact ? ' compact' : ''}${standalone ? ' standalone' : ''}`} role="navigation" aria-label="分页">
			<span className="pager-info">共 {total} {unit} · 第 {current} / {pages} 页</span>
			<div className="pager-actions">
				<button type="button" className="pager-btn" disabled={current <= 1} onClick={() => onChange(current - 1)} aria-label="上一页">上一页</button>
				{items.map((it) => typeof it === 'number' ? (
					<button
						key={`p-${it}`}
						type="button"
						className={`pager-btn pager-num${it === current ? ' current' : ''}`}
						aria-current={it === current ? 'page' : undefined}
						onClick={() => { if (it !== current) onChange(it); }}
					>{it}</button>
				) : <span className="pager-gap" key={it}>…</span>)}
				<button type="button" className="pager-btn" disabled={current >= pages} onClick={() => onChange(current + 1)} aria-label="下一页">下一页</button>
			</div>
		</div>
	);
}

export function Empty({ children, small }: { children: ReactNode; small?: boolean }) {
	return <div className={`empty ${small ? 'small' : ''}`}>{children}</div>;
}

export function HelpTip({ text }: { text: string }) {
  return (
    <span className="help-tip" tabIndex={0} aria-label={text}>
      <span className="help-mark" aria-hidden="true">?</span>
      <span className="help-bubble" role="tooltip">{text}</span>
    </span>
  );
}

// helper for attachments / vision note
export function attachmentStatus(a: { kind: string; parse_status: string; parse_error?: string; filename: string }, visionSupported: boolean): [string, string] {
  if (a.kind === 'png' || a.kind === 'jpg' || a.kind === 'jpeg' || a.kind === 'webp') {
    return visionSupported ? ['vision 输入', 'blue'] : ['助手不支持 vision', 'slate'];
  }
  switch (a.parse_status) {
    case 'ready':
      return ['已抽取文本', 'green'];
    case 'pending':
      return ['排队解析...', 'slate'];
    case 'parsing':
      return ['解析中...', 'amber'];
    case 'failed':
      return [`解析失败${a.parse_error ? `:${a.parse_error}` : ''}`, 'red'];
    case 'skipped':
      return ['不解析', 'slate'];
    default:
      return ['待解析', 'slate'];
  }
}

// Theme context helper
export type Theme = 'light' | 'dark';
export function getTheme(): Theme {
  return document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
}
export function setTheme(t: Theme) {
  document.documentElement.setAttribute('data-theme', t);
  try {
    localStorage.setItem('wb-theme', t);
  } catch {
    // ignore
  }
}

export const ToastContext = createContext<typeof toast>(toast);
export function useToast() {
  return useContext(ToastContext);
}
