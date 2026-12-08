(function () {
  'use strict';

  const scriptEl =
    document.currentScript ||
    document.querySelector('script[src*="sub-widget.js"]');

  function resolveApiUrl() {
    const explicit = scriptEl && scriptEl.getAttribute('data-api');
    if (explicit) return explicit;
    if (scriptEl && scriptEl.src) {
      try {
        const u = new URL(scriptEl.src, location.href);
        u.pathname = u.pathname.replace(/\/sub-widget\.js$/, '/api/public/sub-info');
        u.search = '';
        return u.toString();
      } catch {}
    }
    return '/api/public/sub-info';
  }

  function resolveSubId() {
    if (window.SUB_DATA && typeof window.SUB_DATA.sId === 'string' && window.SUB_DATA.sId) {
      return window.SUB_DATA.sId;
    }
    const parts = location.pathname.split('/').filter(Boolean);
    return parts.length ? decodeURIComponent(parts[parts.length - 1]) : '';
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function fmtBytes(bytes) {
    const n = Number(bytes || 0);
    if (!Number.isFinite(n) || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    let v = n;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(2)} ${units[i]}`;
  }

  function fmtResetClock(unixSec, tz) {
    if (!unixSec) return '明日 00:00';
    try {
      const d = new Date(unixSec * 1000);
      const opts = { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false };
      if (tz) opts.timeZone = tz;
      return d.toLocaleString('zh-CN', opts);
    } catch {
      return '明日 00:00';
    }
  }

  function isDarkTheme() {
    const bg = getComputedStyle(document.body).backgroundColor || '';
    const m = bg.match(/\d+/g);
    if (m && m.length >= 3) {
      const lum = 0.299 * Number(m[0]) + 0.587 * Number(m[1]) + 0.114 * Number(m[2]);
      return lum < 128;
    }
    return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
  }

  function injectStyles() {
    if (document.getElementById('xui-mon-sub-style')) return;
    const style = document.createElement('style');
    style.id = 'xui-mon-sub-style';
    style.textContent = `
      #xui-mon-sub-box {
        margin: 12px 0 16px;
        display: flex;
        flex-direction: column;
        gap: 10px;
        font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", sans-serif;
      }
      .xms-card {
        border-radius: 10px;
        padding: 12px 14px;
        border: 1px solid #dbeafe;
        background: #eff6ff;
        color: #1e293b;
        font-size: 13px;
        line-height: 1.55;
      }
      .xms-card.warn {
        border-color: #fde68a;
        background: #fffbeb;
        color: #78350f;
      }
      .xms-card.danger {
        border-color: #fecaca;
        background: #fef2f2;
        color: #7f1d1d;
      }
      .xms-card.neutral {
        border-color: #e2e8f0;
        background: #f8fafc;
        color: #0f172a;
      }
      #xui-mon-sub-box.dark .xms-card {
        border-color: rgba(56, 189, 248, 0.35);
        background: rgba(14, 116, 144, 0.18);
        color: #e2e8f0;
      }
      #xui-mon-sub-box.dark .xms-card.warn {
        border-color: rgba(251, 191, 36, 0.38);
        background: rgba(180, 83, 9, 0.22);
        color: #fde68a;
      }
      #xui-mon-sub-box.dark .xms-card.danger {
        border-color: rgba(248, 113, 113, 0.4);
        background: rgba(185, 28, 28, 0.24);
        color: #fecaca;
      }
      #xui-mon-sub-box.dark .xms-card.neutral {
        border-color: #334155;
        background: rgba(30, 41, 59, 0.72);
        color: #f1f5f9;
      }
      .xms-title {
        font-weight: 700;
        font-size: 13.5px;
        margin-bottom: 4px;
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 8px;
        flex-wrap: wrap;
      }
      .xms-tag {
        font-size: 11px;
        font-weight: 600;
        padding: 1px 7px;
        border-radius: 999px;
        background: rgba(2, 132, 199, 0.12);
        color: #0369a1;
      }
      #xui-mon-sub-box.dark .xms-tag {
        background: rgba(56, 189, 248, 0.18);
        color: #7dd3fc;
      }
      .xms-content {
        white-space: pre-wrap;
        word-break: break-word;
      }
      .xms-bar {
        width: 100%;
        height: 7px;
        border-radius: 999px;
        background: rgba(148, 163, 184, 0.28);
        overflow: hidden;
        margin-top: 7px;
      }
      .xms-bar-fill {
        height: 100%;
        border-radius: 999px;
        background: #1677ff;
        transition: width .25s ease;
      }
      .xms-bar-fill.warn { background: #d97706; }
      .xms-bar-fill.danger { background: #dc2626; }
      .xms-meta {
        font-size: 11.5px;
        opacity: 0.78;
        margin-top: 5px;
      }
    `;
    document.head.appendChild(style);
  }

  function renderBox(data) {
    if (!data || !data.found) return;
    const hasDaily = Number(data.dailyLimitBytes || 0) > 0;
    const notices = Array.isArray(data.notices) ? data.notices : [];
    if (!data.pausedByDailyQuota && !hasDaily && !notices.length) return;

    injectStyles();
    let box = document.getElementById('xui-mon-sub-box');
    if (!box) {
      box = document.createElement('div');
      box.id = 'xui-mon-sub-box';
    }
    box.classList.toggle('dark', isDarkTheme());

    const parts = [];

    if (data.pausedByDailyQuota) {
      const resetTxt = fmtResetClock(data.resetAt, data.timezone);
      parts.push(`
        <div class="xms-card danger">
          <div class="xms-title">
            <span>⛔ 今日流量已达单日上限，账号已自动暂停</span>
            <span class="xms-tag">预计恢复: ${esc(resetTxt)}</span>
          </div>
          <div class="xms-content">今日已用 ${esc(fmtBytes(data.todayBytes))} / 单日上限 ${esc(fmtBytes(data.dailyLimitBytes))}。为防止单日异常消耗，系统已临时停用连接，将在次日 00:00 自动恢复（若当月总配额已用完则需等月度重置）。</div>
        </div>
      `);
    }

    if (hasDaily) {
      const pct = Math.min(100, Math.round((Number(data.todayBytes || 0) / Number(data.dailyLimitBytes)) * 100));
      const cls = pct >= 100 ? 'danger' : pct >= 80 ? 'warn' : '';
      const remain = Math.max(0, Number(data.dailyLimitBytes) - Number(data.todayBytes || 0));
      parts.push(`
        <div class="xms-card neutral">
          <div class="xms-title">
            <span>📊 今日流量限额：${esc(fmtBytes(data.todayBytes))} / ${esc(fmtBytes(data.dailyLimitBytes))} (${pct}%)</span>
            <span class="xms-tag">今日剩余 ${esc(fmtBytes(remain))}</span>
          </div>
          <div class="xms-bar"><div class="xms-bar-fill ${cls}" style="width:${pct}%"></div></div>
          <div class="xms-meta">单日限额每日 00:00 自动清零；月度总配额仍以面板上方总剩余为准。</div>
        </div>
      `);
    }

    notices.forEach((n) => {
      const scopeLabel = n.scope === 'group' ? (data.group ? `分组通知 · ${data.group}` : '分组通知')
        : n.scope === 'client' ? '专属通知' : '系统公告';
      const title = n.title ? esc(n.title) : '📢 通知公告';
      parts.push(`
        <div class="xms-card">
          <div class="xms-title">
            <span>${title}</span>
            <span class="xms-tag">${esc(scopeLabel)}</span>
          </div>
          <div class="xms-content">${esc(n.content)}</div>
        </div>
      `);
    });

    box.innerHTML = parts.join('');

    const mount = () => {
      const cardBody = document.querySelector('.sub-card .ant-card-body');
      const tabs = document.querySelector('.sub-tabs');
      if (cardBody && tabs && tabs.parentElement === cardBody) {
        if (box.parentElement !== cardBody) cardBody.insertBefore(box, tabs);
        return true;
      }
      if (cardBody) {
        if (box.parentElement !== cardBody) cardBody.prepend(box);
        return true;
      }
      const app = document.getElementById('app');
      if (app && app.firstElementChild) {
        if (box.parentElement !== app.firstElementChild) app.firstElementChild.prepend(box);
        return true;
      }
      return false;
    };

    if (!mount()) {
      const obs = new MutationObserver(() => {
        if (mount()) obs.disconnect();
      });
      obs.observe(document.body, { childList: true, subtree: true });
      setTimeout(() => obs.disconnect(), 10000);
    }
  }

  const subId = resolveSubId();
  if (!subId) return;
  const apiUrl = resolveApiUrl();
  fetch(`${apiUrl}?subId=${encodeURIComponent(subId)}`, { credentials: 'omit' })
    .then((r) => (r.ok ? r.json() : null))
    .then((data) => renderBox(data))
    .catch(() => {});
})();
