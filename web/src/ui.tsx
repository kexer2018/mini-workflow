import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { createPortal } from 'react-dom';

export const ICONS: Record<string, string> = {
  req: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h12M8 12h12M8 18h12"/><path d="M4 6h.01M4 12h.01M4 18h.01"/></svg>',
  pr: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="6" r="2.4"/><circle cx="6" cy="18" r="2.4"/><circle cx="18" cy="18" r="2.4"/><path d="M6 8.4v7.2M18 15.6V9a3 3 0 0 0-3-3h-4"/><path d="M13 4l-2 2 2 2"/></svg>',
  repo: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"/></svg>',
  bot: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="8" width="16" height="11" rx="3"/><path d="M12 4v4M8.5 13h.01M15.5 13h.01M9 16h6"/></svg>',
  bell: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9a6 6 0 1 1 12 0c0 6 2.5 6.5 3 8H3c.5-1.5 3-2 3-8z"/><path d="M10 20a2 2 0 0 0 4 0"/></svg>',
  key: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="15" r="4"/><path d="M11 12l8-8M16 4l3 3M13 7l3 3"/></svg>',
  runs: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.01M7 17h.01M11 7h6M11 17h6"/></svg>',
  sun: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>',
  moon: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20.5 14.5A8.5 8.5 0 1 1 9.5 3.5a7 7 0 0 0 11 11z"/></svg>',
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
};

export const RUN_KIND_LABEL: Record<string, string> = {
  decompose: '需求拆解',
  implement: '代码实现',
  review: '代码评审',
  diagnose: 'CI 诊断',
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
}: {
  title: ReactNode;
  onClose: () => void;
  onSubmit?: (e: FormEvent) => void;
  children: ReactNode;
  footer?: ReactNode;
  error?: string;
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
      <div className="modal" role="dialog" aria-modal="true">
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

export function Empty({ children, small }: { children: ReactNode; small?: boolean }) {
  return <div className={`empty ${small ? 'small' : ''}`}>{children}</div>;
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
