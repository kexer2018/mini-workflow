// ============================================================
// Mini Workflow 原型 - 可复用 UI 组件(无构建依赖 Vanilla JS)
// 说明:app.js 负责状态与视图;本文件只提供可复用展示组件与反馈组件,
//       避免每个页面重复拼装徽标 / 按钮 / 页头 / 弹窗头 / 指标 / Toast。
// ============================================================
window.WBUI = (function () {
  const ESC_MAP = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ESC_MAP[c]);
  }

  function icon(name) {
    return (typeof ICONS !== 'undefined' && ICONS[name]) || '';
  }

  function badge(text, color, opts) {
    const o = opts || {};
    const dot = o.dot ? '<span class="badge-dot"></span>' : '';
    return `<span class="badge ${esc(color || 'slate')}">${dot}${esc(text)}</span>`;
  }

  function kebab(key) {
    return String(key).replace(/[A-Z]/g, (m) => '-' + m.toLowerCase());
  }

  function button(opts) {
    const o = opts || {};
    const cls = ['btn', o.variant || '', o.size === 'small' ? 'small' : '', o.className || '']
      .filter(Boolean)
      .join(' ');
    const dataset = Object.keys(o.dataset || {})
      .map((k) => ` data-${kebab(k)}="${esc(o.dataset[k])}"`)
      .join('');
    const title = o.title ? ` title="${esc(o.title)}"` : '';
    const aria = o.ariaLabel ? ` aria-label="${esc(o.ariaLabel)}"` : '';
    const inner = o.raw || esc(o.label || '');
    if (o.href) {
      return `<a class="${cls}" href="${esc(o.href)}"${title}${aria}${dataset}>${inner}</a>`;
    }
    const type = o.type || (o.submit ? 'submit' : 'button');
    const action = o.action ? ` data-action="${esc(o.action)}"` : '';
    const disabled = o.disabled ? ' disabled' : '';
    return `<button type="${type}" class="${cls}"${action}${title}${aria}${disabled}${dataset}>${inner}</button>`;
  }

  function pageHead(opts) {
    const o = opts || {};
    return `<div class="page-head">
      <div>
        <h1>${esc(o.title || '')}</h1>
        ${o.sub ? `<p class="page-sub">${esc(o.sub)}</p>` : ''}
      </div>
      ${o.actions ? `<div class="page-actions">${o.actions}</div>` : ''}
    </div>`;
  }

  function empty(text, small) {
    return `<div class="empty${small ? ' small' : ''}">${esc(text)}</div>`;
  }

  function modalHead(titleHtml) {
    return `<div class="modal-head">
      <h2>${titleHtml}</h2>
      <button type="button" class="icon-close" data-action="close-modal" aria-label="关闭">✕</button>
    </div>`;
  }

  function metric(opts) {
    const o = opts || {};
    const pct = Math.min(100, Math.round((o.used / Math.max(1, o.max)) * 100));
    return `<div class="metric">
      <div class="metric-top">
        <span class="metric-label">${esc(o.label)}</span>
        <span class="metric-val ${o.tone || ''}">${esc(o.value)}</span>
      </div>
      <div class="metric-bar"><span class="${o.tone || ''}" style="transform:scaleX(${(pct / 100).toFixed(3)})"></span></div>
      <div class="metric-sub">${esc(o.sub || '')}</div>
    </div>`;
  }

  function phaseStepper(order, current, labels) {
    const phases = order || [];
    const cur = Math.max(0, phases.indexOf(current));
    return `<div class="phase-steps">${phases
      .map((p, idx) => {
        const st = idx < cur ? 'done' : idx === cur ? 'current' : '';
        const dot = idx < cur ? '✓' : String(idx + 1);
        return `<span class="phase-step ${st}"><span class="phase-dot">${dot}</span>${esc((labels && labels[p]) || p)}</span>`;
      })
      .join('<span class="phase-arrow">›</span>')}</div>`;
  }

  // ---------------- Toast(独立挂载在 body,不随 #app 重渲染,避免动画重播) ----------------
  const TOAST_GLYPH = { success: '✓', error: '!', warning: '!', info: 'i' };
  let toastRoot = null;
  let activeToast = null;

  function ensureToastRoot() {
    if (toastRoot && toastRoot.isConnected) return toastRoot;
    toastRoot = document.createElement('div');
    toastRoot.id = 'wb-toast-root';
    toastRoot.className = 'toast-stack';
    toastRoot.setAttribute('role', 'region');
    toastRoot.setAttribute('aria-live', 'polite');
    toastRoot.setAttribute('aria-label', '消息提示');
    document.body.appendChild(toastRoot);
    return toastRoot;
  }

  function inferToastType(text) {
    const t = String(text || '');
    if (/失败|无法|不能|不可|未通过|过期|错误|请输入|请选择|请先|尚未|没有可/.test(t)) return 'warning';
    if (/已复制|已创建|已新增|已删除|已合并|已保存|已更新|已取消|已忽略|已重新打开|已标记|已采纳|已完成|绑定到账号|移除公钥/.test(t)) {
      return 'success';
    }
    return 'info';
  }

  function showToast(message, opts) {
    const o = typeof opts === 'string' ? { type: opts } : opts || {};
    const text = String(message == null ? '' : message);
    const type = o.type || inferToastType(text);
    const duration = o.duration != null ? o.duration : type === 'error' ? 4200 : type === 'warning' ? 3400 : 2600;
    const root = ensureToastRoot();

    // 单槽位 latest-wins:相同文案展示中再次触发 -> 合并并重启计时/进度,不新建节点
    if (
      activeToast &&
      activeToast.el.isConnected &&
      !activeToast.el.classList.contains('is-leaving') &&
      activeToast.text === text &&
      activeToast.type === type
    ) {
      activeToast.restart();
      return activeToast.el;
    }

    // 新反馈立即替换旧反馈(清理旧定时器/节点),保证同屏最多 1 条,避免 Toast 风暴
    if (activeToast) activeToast.removeNow();
    while (root.firstChild) root.removeChild(root.firstChild);

    const el = document.createElement('div');
    el.className = `toast toast-${type}`;
    el.setAttribute('role', type === 'error' ? 'alert' : 'status');
    el.style.setProperty('--toast-duration', `${duration}ms`);

    const ico = document.createElement('span');
    ico.className = 'toast-ico';
    ico.setAttribute('aria-hidden', 'true');
    ico.textContent = TOAST_GLYPH[type] || 'i';

    const msg = document.createElement('span');
    msg.className = 'toast-msg';
    msg.textContent = text;

    const close = document.createElement('button');
    close.type = 'button';
    close.className = 'toast-close';
    close.setAttribute('aria-label', '关闭提示');
    close.textContent = '✕';

    const bar = document.createElement('span');
    bar.className = 'toast-progress';
    bar.setAttribute('aria-hidden', 'true');

    let timer = null;
    let remaining = duration;
    let startedAt = 0;
    let hovering = false;

    const schedule = (ms) => {
      remaining = ms;
      startedAt = Date.now();
      clearTimeout(timer);
      timer = setTimeout(dismiss, ms);
    };

    const restart = () => {
      el.classList.remove('is-paused', 'is-leaving');
      el.style.setProperty('--toast-duration', `${duration}ms`);
      bar.style.animation = 'none';
      void bar.offsetWidth;
      bar.style.animation = '';
      hovering = false;
      schedule(duration);
    };

    const dismiss = () => {
      if (el.classList.contains('is-leaving')) return;
      clearTimeout(timer);
      el.classList.add('is-leaving');
      if (activeToast && activeToast.el === el) activeToast = null;
      setTimeout(() => el.remove(), 200);
    };

    const removeNow = () => {
      clearTimeout(timer);
      if (activeToast && activeToast.el === el) activeToast = null;
      el.remove();
    };

    close.addEventListener('click', dismiss);
    el.append(ico, msg, close, bar);
    root.appendChild(el);
    activeToast = { el, text, type, restart, removeNow };

    schedule(duration);
    el.addEventListener('mouseenter', () => {
      if (hovering) return;
      hovering = true;
      el.classList.add('is-paused');
      clearTimeout(timer);
      remaining = Math.max(250, remaining - (Date.now() - startedAt));
    });
    el.addEventListener('mouseleave', () => {
      if (!hovering) return;
      hovering = false;
      el.classList.remove('is-paused');
      schedule(remaining);
    });
    return el;
  }

  return {
    esc,
    icon,
    badge,
    button,
    pageHead,
    empty,
    modalHead,
    metric,
    phaseStepper,
    Toast: { show: showToast, inferType: inferToastType },
  };
})();
