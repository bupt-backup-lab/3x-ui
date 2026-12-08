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
    if (document.body.classList.contains('dark')) return true;
    if (document.body.classList.contains('light')) return false;
    const subLayout = document.querySelector('.subscription-page');
    if (subLayout) {
      return subLayout.classList.contains('is-dark');
    }
    if (document.documentElement.style.colorScheme === 'dark') return true;
    if (document.documentElement.style.colorScheme === 'light') return false;

    const candidates = [document.querySelector('.sub-card'), document.body];
    for (const el of candidates) {
      if (!el) continue;
      const bg = getComputedStyle(el).backgroundColor || '';
      const m = bg.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)(?:,\s*([\d.]+))?\)/);
      if (m) {
        const alpha = m[4] === undefined ? 1 : Number(m[4]);
        if (alpha === 0) continue;
        const lum = 0.299 * Number(m[1]) + 0.587 * Number(m[2]) + 0.114 * Number(m[3]);
        return lum < 128;
      }
    }
    return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
  }

  function syncTheme() {
    const box = document.getElementById('xui-mon-sub-box');
    if (box) box.classList.toggle('dark', isDarkTheme());
  }

  function injectStyles() {
    if (document.getElementById('xui-mon-sub-style')) return;
    const style = document.createElement('style');
    style.id = 'xui-mon-sub-style';
    style.textContent = `
      #xui-mon-sub-box {
        margin: 16px 0 18px;
        display: flex;
        flex-direction: column;
        gap: 10px;
        font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", sans-serif;
        text-align: left;
      }
      .xms-card {
        border-radius: 10px;
        padding: 12px 14px;
        border: 1px solid #bfdbfe;
        border-left: 4px solid #1677ff;
        background: #f0f7ff;
        color: #0f172a;
        font-size: 13px;
        line-height: 1.6;
      }
      .xms-card.warn {
        border-color: #fcd34d;
        border-left-color: #d97706;
        background: #fffbeb;
        color: #78350f;
      }
      .xms-card.danger {
        border-color: #fca5a5;
        border-left-color: #dc2626;
        background: #fef2f2;
        color: #7f1d1d;
      }
      .xms-card.neutral {
        border-color: #e2e8f0;
        border-left-color: #64748b;
        background: #f8fafc;
        color: #0f172a;
      }
      #xui-mon-sub-box.dark .xms-card {
        border-color: rgba(56, 189, 248, 0.35);
        border-left-color: #38bdf8;
        background: rgba(14, 116, 144, 0.20);
        color: #f1f5f9;
      }
      #xui-mon-sub-box.dark .xms-card.warn {
        border-color: rgba(251, 191, 36, 0.40);
        border-left-color: #fbbf24;
        background: rgba(180, 83, 9, 0.24);
        color: #fef3c7;
      }
      #xui-mon-sub-box.dark .xms-card.danger {
        border-color: rgba(248, 113, 113, 0.45);
        border-left-color: #f87171;
        background: rgba(185, 28, 28, 0.28);
        color: #fee2e2;
      }
      #xui-mon-sub-box.dark .xms-card.neutral {
        border-color: #334155;
        border-left-color: #94a3b8;
        background: rgba(30, 41, 59, 0.78);
        color: #f1f5f9;
      }
      .xms-title {
        font-weight: 700;
        font-size: 14px;
        margin-bottom: 6px;
        display: flex;
        align-items: center;
        justify-content: flex-start;
        gap: 8px;
        flex-wrap: wrap;
        color: inherit;
      }
      .xms-tag {
        font-size: 11px;
        font-weight: 600;
        padding: 1px 8px;
        border-radius: 999px;
        background: rgba(22, 119, 255, 0.12);
        color: #0958d9;
        border: 1px solid rgba(22, 119, 255, 0.24);
      }
      .xms-card.warn .xms-tag {
        background: rgba(217, 119, 6, 0.14);
        color: #b45309;
        border-color: rgba(217, 119, 6, 0.28);
      }
      .xms-card.danger .xms-tag {
        background: rgba(220, 38, 38, 0.12);
        color: #b91c1c;
        border-color: rgba(220, 38, 38, 0.28);
      }
      #xui-mon-sub-box.dark .xms-tag {
        background: rgba(56, 189, 248, 0.18);
        color: #7dd3fc;
        border-color: rgba(56, 189, 248, 0.32);
      }
      #xui-mon-sub-box.dark .xms-card.warn .xms-tag {
        background: rgba(251, 191, 36, 0.18);
        color: #fde68a;
        border-color: rgba(251, 191, 36, 0.35);
      }
      #xui-mon-sub-box.dark .xms-card.danger .xms-tag {
        background: rgba(248, 113, 113, 0.20);
        color: #fecaca;
        border-color: rgba(248, 113, 113, 0.35);
      }
      .xms-content {
        word-break: break-word;
        color: inherit;
      }
      .xms-p { white-space: pre-wrap; margin: 2px 0; }
      .xms-gap { height: 7px; }
      .xms-h { font-weight: 700; margin: 5px 0 3px; color: inherit; }
      .xms-h1 { font-size: 15px; }
      .xms-h2 { font-size: 14px; }
      .xms-h3 { font-size: 13.5px; }
      .xms-list { margin: 4px 0; padding-left: 20px; }
      .xms-list li { margin: 2px 0; white-space: pre-wrap; }
      .xms-quote {
        margin: 5px 0;
        padding: 5px 10px;
        border-left: 3px solid rgba(2, 132, 199, 0.6);
        background: rgba(148, 163, 184, 0.14);
        border-radius: 0 6px 6px 0;
        white-space: pre-wrap;
      }
      .xms-hr { border: none; border-top: 1px dashed rgba(148, 163, 184, 0.45); margin: 8px 0; }
      .xms-code {
        font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
        font-size: 0.92em;
        padding: 1px 5px;
        border-radius: 4px;
        background: rgba(148, 163, 184, 0.22);
      }
      .xms-link { color: #0284c7; text-decoration: underline; word-break: break-all; }
      #xui-mon-sub-box.dark .xms-link { color: #38bdf8; }
      #xui-mon-sub-box.dark .xms-quote { border-left-color: rgba(56, 189, 248, 0.7); background: rgba(148, 163, 184, 0.12); }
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
        font-size: 12px;
        opacity: 0.78;
        margin-top: 6px;
      }
    `;
    document.head.appendChild(style);
  }

  function renderSafeMarkdown(raw) {
    const text = String(raw ?? '').replace(/\r\n?/g, '\n').replace(/\u0000/g, '');
    if (!text.trim()) return '';

    function renderInline(line) {
      let s = esc(line);
      const tokens = [];
      const putToken = (html) => {
        const idx = tokens.length;
        tokens.push(html);
        return `\u0000T${idx}\u0000`;
      };

      s = s.replace(/\\([\\*~`\[\]()>#+-])/g, (_, ch) => putToken(ch));
      s = s.replace(/`([^`\n]+)`/g, (_, code) => putToken(`<code class="xms-code">${code}</code>`));
      s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s<>"'`)]+)\)/gi, (_, label, url) => {
        return putToken(`<a class="xms-link" href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`);
      });
      s = s.replace(/(https?:\/\/[^\s<>"'`]+)/gi, (full) => {
        let url = full;
        let trail = '';
        while (url.length > 8 && /[.,;:!?)\]，。；！？、】）》」]$/.test(url)) {
          trail = url.slice(-1) + trail;
          url = url.slice(0, -1);
        }
        return putToken(`<a class="xms-link" href="${url}" target="_blank" rel="noopener noreferrer">${url}</a>`) + trail;
      });

      s = s.replace(/\*\*([^\n*](?:[^\n]*?[^\n*])?)\*\*/g, '<strong>$1</strong>');
      s = s.replace(/~~([^\n~](?:[^\n]*?[^\n~])?)~~/g, '<del>$1</del>');
      s = s.replace(/\*([^\s*](?:[^\n*]*[^\s*])?)\*/g, '<em>$1</em>');

      return s.replace(/\u0000T(\d+)\u0000/g, (_, i) => tokens[Number(i)] || '');
    }

    const lines = text.split('\n');
    const out = [];
    let listType = '';
    let olStart = 1;
    let listItems = [];
    let quoteLines = [];

    const flushList = () => {
      if (!listItems.length) return;
      const startAttr = listType === 'ol' && olStart !== 1 ? ` start="${olStart}"` : '';
      out.push(`<${listType} class="xms-list"${startAttr}>${listItems.map((it) => `<li>${renderInline(it)}</li>`).join('')}</${listType}>`);
      listType = '';
      olStart = 1;
      listItems = [];
    };
    const flushQuote = () => {
      if (!quoteLines.length) return;
      out.push(`<blockquote class="xms-quote">${quoteLines.map(renderInline).join('<br>')}</blockquote>`);
      quoteLines = [];
    };

    for (const line of lines) {
      const trimmed = line.trim();
      if (!trimmed) {
        flushList();
        flushQuote();
        out.push('<div class="xms-gap"></div>');
        continue;
      }
      if (/^(-{3,}|\*{3,}|_{3,})$/.test(trimmed)) {
        flushList();
        flushQuote();
        out.push('<hr class="xms-hr">');
        continue;
      }
      const hMatch = trimmed.match(/^(#{1,3})\s+(.+)$/);
      if (hMatch) {
        flushList();
        flushQuote();
        out.push(`<div class="xms-h xms-h${hMatch[1].length}">${renderInline(hMatch[2])}</div>`);
        continue;
      }
      const qMatch = line.match(/^\s*>\s?(.*)$/);
      if (qMatch) {
        flushList();
        quoteLines.push(qMatch[1]);
        continue;
      }
      const ulMatch = line.match(/^\s*[-*]\s+(.+)$/);
      if (ulMatch) {
        flushQuote();
        if (listType && listType !== 'ul') flushList();
        listType = 'ul';
        listItems.push(ulMatch[1]);
        continue;
      }
      const olMatch = line.match(/^\s*(\d+)\.\s+(.+)$/);
      if (olMatch) {
        flushQuote();
        if (listType && listType !== 'ol') flushList();
        if (listType !== 'ol') olStart = Number(olMatch[1]) || 1;
        listType = 'ol';
        listItems.push(olMatch[2]);
        continue;
      }
      flushList();
      flushQuote();
      out.push(`<div class="xms-p">${renderInline(line)}</div>`);
    }
    flushList();
    flushQuote();
    return out.join('');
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
      const title = n.title ? `📢 ${esc(n.title)}` : '📢 通知公告';
      let timeStr = '';
      if (n.updatedAt) {
        const dt = new Date(Number(n.updatedAt) * 1000);
        if (!Number.isNaN(dt.getTime())) {
          const pad = (v) => String(v).padStart(2, '0');
          timeStr = `${pad(dt.getMonth() + 1)}-${pad(dt.getDate())} ${pad(dt.getHours())}:${pad(dt.getMinutes())}`;
        }
      }
      const timeHtml = timeStr
        ? `<span style="margin-left:auto;font-size:11px;font-weight:400;opacity:.68">${esc(timeStr)}</span>`
        : '';
      parts.push(`
        <div class="xms-card">
          <div class="xms-title">
            <span>${title}</span>
            ${timeHtml}
          </div>
          <div class="xms-content">${renderSafeMarkdown(n.content)}</div>
        </div>
      `);
    });

    box.innerHTML = parts.join('');

    const mount = () => {
      const cardBody = document.querySelector('.sub-card .ant-card-body');
      const tabs = document.querySelector('.sub-tabs');
      if (cardBody && tabs && tabs.parentElement === cardBody) {
        if (box.parentElement !== cardBody) cardBody.insertBefore(box, tabs);
        syncTheme();
        return true;
      }
      if (cardBody) {
        if (box.parentElement !== cardBody) cardBody.prepend(box);
        syncTheme();
        return true;
      }
      const app = document.getElementById('app');
      if (app && app.firstElementChild) {
        if (box.parentElement !== app.firstElementChild) app.firstElementChild.prepend(box);
        syncTheme();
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

    // Reactively update widget theme when user clicks the 3x-ui light/dark toggle.
    const themeObs = new MutationObserver(syncTheme);
    themeObs.observe(document.body, { attributes: true, attributeFilter: ['class'] });
  }

  const subId = resolveSubId();
  if (!subId) return;
  const apiUrl = resolveApiUrl();
  const cacheKey = `xms_sub_cache_${subId}`;

  const readCache = () => {
    try {
      const raw = sessionStorage.getItem(cacheKey);
      if (!raw) return null;
      const obj = JSON.parse(raw);
      if (!obj || typeof obj.savedAt !== 'number' || !obj.data) return null;
      return obj;
    } catch {
      return null;
    }
  };

  const writeCache = (data, cooldownSec) => {
    try {
      sessionStorage.setItem(
        cacheKey,
        JSON.stringify({
          savedAt: Date.now(),
          cooldownMs: Math.max(0, Number(cooldownSec ?? 10)) * 1000,
          data,
        })
      );
    } catch {}
  };

  const cached = readCache();
  if (cached && cached.cooldownMs > 0 && Date.now() - cached.savedAt < cached.cooldownMs) {
    renderBox(cached.data);
    return;
  }

  fetch(`${apiUrl}?subId=${encodeURIComponent(subId)}`, { credentials: 'omit' })
    .then(async (r) => {
      if (r.status === 429) {
        if (cached && cached.data) {
          renderBox(cached.data);
        }
        return null;
      }
      if (!r.ok) return null;
      return r.json();
    })
    .then((data) => {
      if (!data) return;
      writeCache(data, data.cooldownSeconds);
      renderBox(data);
    })
    .catch(() => {
      if (cached && cached.data) renderBox(cached.data);
    });
})();
