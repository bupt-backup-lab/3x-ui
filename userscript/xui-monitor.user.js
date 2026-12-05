// ==UserScript==
// @name         3x-ui 历史流量统计 & 监控增强
// @namespace    https://github.com/MHSanaei/3x-ui
// @version      2.0.0
// @description  整合 3x-ui 原生历史流量(usageHistory)与已用流量迁移设置 + xui-monitor 实时监控(今日流量/24h速率曲线/历史IP归属地/访问域名)，不破坏原生 AntD 表格排版
// @match        *://*/*/panel/*
// @match        *://*/panel/*
// @grant        GM_xmlhttpRequest
// @grant        GM_getValue
// @grant        GM_setValue
// @grant        unsafeWindow
// @connect      *
// @run-at       document-idle
// ==/UserScript==

(function () {
  'use strict';

  const pageWin = typeof unsafeWindow !== 'undefined' ? unsafeWindow : window;
  const isPanelPage =
    typeof document.querySelector('meta[name="base-path"]') !== 'undefined' &&
    Boolean(document.querySelector('meta[name="base-path"]')) &&
    (typeof pageWin.X_UI_CUR_VER === 'string' || /\/panel\b/.test(location.pathname));
  if (!isPanelPage) return;

  // xui-monitor 外部监控服务的连接配置键（非 3x-ui 面板密码！）
  // - xui_monitor_url:   xui-monitor 的访问地址（例如 https://panel.example.com/monitor ）
  // - xui_monitor_token: xui-monitor 服务自己的 MONITOR_PASSWORD（不是 3x-ui 后台管理员密码）
  const KEY_URL = 'xui_monitor_url';
  const KEY_TOKEN = 'xui_monitor_token';
  const KEY_ALIASES = 'xui_monitor_aliases_v1';

  const CONCURRENCY = 6;
  const UNIT_MULTIPLIER = { B: 1, KB: 1024, MB: 1024 ** 2, GB: 1024 ** 3 };

  let cachedCsrfToken = null;
  let knownEmails = new Set();
  let batchSummary = {}; // email -> { online, todayUp, todayDown, totalUp, totalDown, ipCount, domainCount }
  let rows = [];
  let controller = null;
  let injectTimer = null;

  function storeGet(key, fallback = '') {
    try {
      if (typeof GM_getValue === 'function') {
        const v = GM_getValue(key, undefined);
        if (v !== undefined && v !== null) return String(v);
      }
    } catch {}
    try {
      const v = localStorage.getItem(key);
      if (v !== null) return v;
    } catch {}
    return fallback;
  }

  function storeSet(key, val) {
    try {
      if (typeof GM_setValue === 'function') GM_setValue(key, String(val ?? ''));
    } catch {}
    try {
      localStorage.setItem(key, String(val ?? ''));
    } catch {}
  }

  function getMonitorCfg() {
    return {
      url: storeGet(KEY_URL, '').trim().replace(/\/+$/, ''),
      token: storeGet(KEY_TOKEN, '').trim(),
    };
  }

  function getAliases() {
    try {
      return JSON.parse(storeGet(KEY_ALIASES, '{}') || '{}') || {};
    } catch {
      return {};
    }
  }

  function setAlias(email, alias) {
    const map = getAliases();
    if (!alias || !alias.trim()) delete map[email];
    else map[email] = alias.trim();
    storeSet(KEY_ALIASES, JSON.stringify(map));
  }

  function getBasePrefix() {
    const raw =
      pageWin.X_UI_BASE_PATH ||
      document.querySelector('meta[name="base-path"]')?.getAttribute('content') ||
      '/';
    return raw && raw !== '/' ? raw.replace(/\/$/, '') : '';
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
    const n = Number(bytes) || 0;
    if (n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), units.length - 1);
    const val = n / Math.pow(1024, i);
    return `${i === 0 || val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)} ${units[i]}`;
  }

  function fmtSpeed(bitsPerSec) {
    return fmtBytes((Number(bitsPerSec || 0)) / 8) + '/s';
  }

  function fmtTime(ts) {
    if (!ts) return '-';
    const num = Number(ts);
    if (Number.isFinite(num) && num > 0) {
      const ms = num < 1e12 ? num * 1000 : num;
      const d = new Date(ms);
      const pad = (x) => String(x).padStart(2, '0');
      return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
    }
    return String(ts).replace('T', ' ').slice(0, 19);
  }

  function detectDarkTheme() {
    return (
      document.documentElement.classList.contains('dark') ||
      document.body.classList.contains('dark') ||
      Boolean(document.querySelector('.is-dark'))
    );
  }

  function showToast(msg) {
    let el = document.getElementById('xm-toast');
    if (!el) {
      el = document.createElement('div');
      el.id = 'xm-toast';
      document.body.appendChild(el);
    }
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(showToast._t);
    showToast._t = setTimeout(() => el.classList.remove('show'), 1800);
  }

  async function copyText(txt) {
    try {
      await navigator.clipboard.writeText(txt);
      showToast('已复制: ' + txt);
    } catch {
      const ta = document.createElement('textarea');
      ta.value = txt;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
      showToast('已复制: ' + txt);
    }
  }

  // ---- 3x-ui Same-Origin APIs ----
  async function panelFetchJson(url, signal) {
    const res = await fetch(url, {
      method: 'GET',
      credentials: 'same-origin',
      headers: { 'X-Requested-With': 'XMLHttpRequest' },
      signal,
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const json = await res.json();
    if (!json?.success) throw new Error(json?.msg || 'API request failed');
    return json.obj;
  }

  async function getCsrfToken(forceRefresh = false) {
    if (!forceRefresh && cachedCsrfToken) return cachedCsrfToken;
    if (!forceRefresh) {
      const metaToken = document.querySelector('meta[name="csrf-token"]')?.getAttribute('content');
      if (metaToken) {
        cachedCsrfToken = metaToken;
        return cachedCsrfToken;
      }
    }
    const base = getBasePrefix();
    for (const path of [`${base}/panel/csrf-token`, `${base}/csrf-token`]) {
      try {
        const res = await fetch(path, {
          method: 'GET',
          credentials: 'same-origin',
          headers: { 'X-Requested-With': 'XMLHttpRequest' },
        });
        if (!res.ok) continue;
        const json = await res.json();
        if (json?.success && typeof json.obj === 'string' && json.obj) {
          cachedCsrfToken = json.obj;
          return cachedCsrfToken;
        }
      } catch {}
    }
    return cachedCsrfToken || '';
  }

  async function panelPostJson(url, bodyObj) {
    const doPost = async (token) => {
      const headers = { 'Content-Type': 'application/json', 'X-Requested-With': 'XMLHttpRequest' };
      if (token) headers['X-CSRF-Token'] = token;
      return fetch(url, {
        method: 'POST',
        credentials: 'same-origin',
        headers,
        body: JSON.stringify(bodyObj),
      });
    };
    let token = await getCsrfToken(false);
    let res = await doPost(token);
    if (res.status === 403) {
      token = await getCsrfToken(true);
      res = await doPost(token);
    }
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const json = await res.json();
    if (!json?.success) throw new Error(json?.msg || '保存失败');
    return json;
  }

  // ---- External xui-monitor API via GM_xmlhttpRequest (bypasses CORS/CSP cleanly) ----
  function gmRequest(method, url, headers = {}, data = null) {
    return new Promise((resolve, reject) => {
      if (typeof GM_xmlhttpRequest === 'function') {
        GM_xmlhttpRequest({
          method,
          url,
          headers,
          data: data ? JSON.stringify(data) : undefined,
          timeout: 12000,
          onload: (resp) => {
            if (resp.status >= 200 && resp.status < 300) {
              try {
                resolve(JSON.parse(resp.responseText));
              } catch {
                reject(new Error('Invalid JSON response'));
              }
            } else {
              reject(new Error(`HTTP ${resp.status}`));
            }
          },
          onerror: () => reject(new Error('Network error')),
          ontimeout: () => reject(new Error('Request timeout')),
        });
      } else {
        fetch(url, {
          method,
          headers,
          credentials: 'include',
          body: data ? JSON.stringify(data) : undefined,
        })
          .then(async (r) => {
            if (!r.ok) throw new Error(`HTTP ${r.status}`);
            return r.json();
          })
          .then(resolve)
          .catch(reject);
      }
    });
  }

  async function monitorGet(pathAndQuery) {
    const { url, token } = getMonitorCfg();
    if (!url) throw new Error('NO_MONITOR_URL');
    const headers = {};
    if (token) headers['X-Monitor-Token'] = token;
    return gmRequest('GET', `${url}${pathAndQuery}`, headers);
  }

  async function runPool(items, concurrency, worker, signal) {
    const results = new Array(items.length);
    let idx = 0;
    async function next() {
      while (idx < items.length) {
        if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
        const cur = idx++;
        results[cur] = await worker(items[cur], cur);
      }
    }
    await Promise.all(Array.from({ length: Math.min(concurrency, items.length) }, () => next()));
    return results;
  }

  // ---- Styles ----
  function injectStyles() {
    if (document.getElementById('xm-style')) return;
    const style = document.createElement('style');
    style.id = 'xm-style';
    style.textContent = `
      /* Inline table cell enhancements: strictly single-line, zero checkbox interference */
      .xm-inline-wrap {
        display: inline-flex;
        align-items: center;
        gap: 5px;
        margin-left: 6px;
        vertical-align: middle;
        white-space: nowrap;
      }
      .xm-row-btn {
        display: inline-flex;
        align-items: center;
        gap: 3px;
        padding: 1px 6px;
        border-radius: 999px;
        border: 1px solid rgba(22, 119, 255, 0.35);
        background: rgba(22, 119, 255, 0.08);
        color: #1677ff;
        font-size: 11px;
        line-height: 1.45;
        cursor: pointer;
        white-space: nowrap;
        transition: all .15s;
      }
      .xm-row-btn:hover {
        background: #1677ff;
        color: #fff;
        border-color: #1677ff;
      }
      .xm-row-chip {
        font-size: 11px;
        color: #64748b;
        font-variant-numeric: tabular-nums;
      }
      .dark .xm-row-chip { color: #94a3b8; }

      /* Single unified bottom-right FAB */
      #xm-fab {
        position: fixed;
        right: 20px;
        bottom: 20px;
        z-index: 9990;
        padding: 10px 16px;
        border-radius: 999px;
        border: 1px solid rgba(255,255,255,0.2);
        background: #1677ff;
        color: #fff;
        font-size: 13px;
        font-weight: 600;
        cursor: pointer;
        box-shadow: 0 6px 20px rgba(0, 0, 0, 0.25);
        transition: transform .15s ease, background .15s ease;
      }
      #xm-fab:hover { background: #4096ff; transform: translateY(-1px); }

      #xm-backdrop, #xm-edit-backdrop {
        position: fixed;
        inset: 0;
        background: rgba(2, 6, 23, 0.58);
        display: none;
        align-items: center;
        justify-content: center;
        padding: 14px;
        box-sizing: border-box;
        backdrop-filter: blur(2px);
      }
      #xm-backdrop { z-index: 10000; }
      #xm-edit-backdrop { z-index: 10020; }
      #xm-backdrop.open, #xm-edit-backdrop.open { display: flex; }

      #xm-modal, #xm-edit-modal {
        box-sizing: border-box;
        background: #ffffff;
        color: #0f172a;
        border-radius: 14px;
        border: 1px solid #e2e8f0;
        box-shadow: 0 22px 55px rgba(0, 0, 0, 0.35);
        display: flex;
        flex-direction: column;
        overflow: hidden;
        font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", sans-serif;
      }
      #xm-modal { width: min(1180px, 97vw); max-height: 90vh; }
      #xm-edit-modal { width: min(450px, 95vw); max-height: 90vh; }
      #xm-modal *, #xm-edit-modal * { box-sizing: border-box; }
      #xm-modal.dark, #xm-edit-modal.dark {
        background: #0f172a;
        color: #f1f5f9;
        border-color: #24324d;
      }

      /* Domain text must NEVER turn dark blue */
      .xm-domain-text, .xm-domain-text a {
        color: inherit !important;
        text-decoration: none !important;
        border: none !important;
        font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
        font-size: 12.5px;
        cursor: pointer;
        word-break: break-all;
      }
      .xm-domain-text:hover { text-decoration: underline !important; }

      .xm-header {
        display: flex; align-items: center; justify-content: space-between;
        gap: 10px; padding: 12px 16px;
        border-bottom: 1px solid rgba(128,128,128,0.2);
      }
      .xm-tabs {
        display: flex; gap: 6px; padding: 0 16px;
        border-bottom: 1px solid rgba(128,128,128,0.2);
        overflow-x: auto;
      }
      .xm-tab {
        padding: 9px 12px; border: none; border-bottom: 2px solid transparent;
        background: transparent; color: #64748b; font-size: 13px; font-weight: 600;
        cursor: pointer; white-space: nowrap;
      }
      .dark .xm-tab { color: #94a3b8; }
      .xm-tab.active { color: #1677ff; border-bottom-color: #1677ff; }
      .dark .xm-tab.active { color: #38bdf8; border-bottom-color: #38bdf8; }

      .xm-body { flex: 1; overflow-y: auto; padding: 14px 16px; }

      .xm-btn {
        padding: 6px 11px; border-radius: 7px; border: 1px solid rgba(128,128,128,0.35);
        background: transparent; color: inherit; font-size: 12.5px; cursor: pointer;
        white-space: nowrap;
      }
      .xm-btn:hover { border-color: #1677ff; }
      .xm-btn.sm { padding: 3px 8px; font-size: 12px; border-radius: 6px; }
      .xm-btn.primary { background: #1677ff; border-color: #1677ff; color: #fff; font-weight: 600; }
      .xm-btn:disabled { opacity: 0.5; cursor: not-allowed; }

      .xm-input, .xm-select {
        padding: 6px 10px; border-radius: 7px; border: 1px solid rgba(128,128,128,0.35);
        background: transparent; color: inherit; font-size: 12.5px; outline: none;
      }
      .dark .xm-select option { background: #0f172a; color: #f1f5f9; }

      .xm-toolbar {
        display: flex; flex-wrap: wrap; gap: 8px; align-items: center; justify-content: space-between;
        margin-bottom: 10px;
      }
      .xm-pills { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 10px; }
      .xm-pill {
        padding: 3px 10px; border-radius: 999px; font-size: 12px; cursor: pointer;
        border: 1px solid rgba(128,128,128,0.3); background: transparent; color: inherit;
      }
      .xm-pill.active { background: #1677ff; color: #fff; border-color: #1677ff; }

      .xm-summary {
        display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
        gap: 8px; margin-bottom: 12px;
      }
      .xm-kpi {
        padding: 9px 12px; border-radius: 9px; border: 1px solid rgba(128,128,128,0.2);
        background: rgba(128,128,128,0.05);
      }
      .xm-kpi-label { font-size: 11.5px; opacity: 0.72; }
      .xm-kpi-val { font-size: 16px; font-weight: 700; margin-top: 2px; font-variant-numeric: tabular-nums; }

      .xm-table-wrap { overflow-x: auto; border: 1px solid rgba(128,128,128,0.18); border-radius: 10px; }
      .xm-table { width: 100%; border-collapse: collapse; font-size: 12.5px; }
      .xm-table th, .xm-table td {
        padding: 9px 10px; border-bottom: 1px solid rgba(128,128,128,0.16);
        text-align: left; vertical-align: middle;
      }
      .xm-table th {
        background: rgba(128,128,128,0.07); font-weight: 600; white-space: nowrap; cursor: pointer;
      }
      .xm-table tr:hover td { background: rgba(128,128,128,0.05); }
      .xm-num { font-family: ui-monospace, monospace; font-variant-numeric: tabular-nums; white-space: nowrap; }

      .xm-tag {
        display: inline-block; padding: 1px 7px; border-radius: 999px; font-size: 11px;
        border: 1px solid rgba(128,128,128,0.3);
      }
      .xm-tag.ok { color: #059669; border-color: rgba(5,150,105,0.4); background: rgba(5,150,105,0.1); }
      .xm-tag.off { color: #dc2626; border-color: rgba(220,38,38,0.4); background: rgba(220,38,38,0.1); }
      .dark .xm-tag.ok { color: #34d399; }
      .dark .xm-tag.off { color: #f87171; }

      .xm-cards { display: none; flex-direction: column; gap: 10px; }
      .xm-card {
        border: 1px solid rgba(128,128,128,0.24); border-radius: 10px; padding: 11px;
        background: rgba(128,128,128,0.04);
      }
      @media (max-width: 780px) {
        #xm-backdrop { padding: 0; align-items: flex-end; }
        #xm-modal { width: 100vw; max-height: 93vh; border-radius: 16px 16px 0 0; }
        .xm-desktop-only { display: none; }
        .xm-cards { display: flex; }
      }

      .xm-speed-wrap { height: 190px; width: 100%; margin: 8px 0 12px; }
      .xm-speed-wrap canvas { width: 100%; height: 100%; display: block; }

      #xm-toast {
        position: fixed; bottom: 24px; left: 50%; transform: translateX(-50%);
        background: #0f172a; color: #f8fafc; border: 1px solid #334155;
        padding: 8px 14px; border-radius: 999px; font-size: 12.5px; z-index: 10100;
        opacity: 0; pointer-events: none; transition: opacity .18s;
      }
      #xm-toast.show { opacity: 1; }
    `;
    document.head.appendChild(style);
  }

  // ---- Safe Inline Button Injection (Never touches checkbox col or measure row) ----
  async function syncLightSummaryForInline() {
    try {
      const base = getBasePrefix();
      const clients = await panelFetchJson(`${base}/panel/api/clients/list`);
      if (Array.isArray(clients)) {
        knownEmails = new Set(clients.map((c) => c.email).filter(Boolean));
      }
    } catch {}

    try {
      const { url } = getMonitorCfg();
      if (url) {
        const res = await monitorGet('/api/clients/batch-summary');
        if (res && res.clients) batchSummary = res.clients;
      }
    } catch {}
    injectInlineButtons();
  }

  function injectInlineButtons() {
    if (!knownEmails.size) return;

    // 1. Desktop AntD Table: exclude .ant-table-measure-row and checkbox column (.ant-table-selection-column)
    document.querySelectorAll('tr.ant-table-row:not(.ant-table-measure-row)').forEach((tr) => {
      if (tr.dataset.xmBound === '1') {
        updateInlineChip(tr);
        return;
      }
      const tds = Array.from(tr.querySelectorAll('td')).filter(
        (td) => !td.classList.contains('ant-table-selection-column')
      );
      for (const td of tds) {
        // Find exact text match node for email (usually first line of the client column)
        const walker = document.createTreeWalker(td, NodeFilter.SHOW_TEXT);
        let node;
        while ((node = walker.nextNode())) {
          const text = node.nodeValue ? node.nodeValue.trim() : '';
          if (text && knownEmails.has(text)) {
            const parent = node.parentElement;
            if (!parent || parent.closest('.xm-inline-wrap')) continue;
            const wrap = document.createElement('span');
            wrap.className = 'xm-inline-wrap';
            wrap.innerHTML = `<button type="button" class="xm-row-btn" data-xm-detail="${esc(text)}" title="查看今日/IP/域名/速率监控">📈</button><span class="xm-row-chip" data-xm-chip="${esc(text)}"></span>`;
            parent.insertAdjacentElement('afterend', wrap);
            tr.dataset.xmBound = '1';
            updateInlineChip(tr);
            return;
          }
        }
      }
    });

    // 2. Mobile Cards / Compact List items outside modal
    document.querySelectorAll('.ant-card, .ant-list-item').forEach((card) => {
      if (card.closest('#xm-modal') || card.dataset.xmBound === '1') return;
      const walker = document.createTreeWalker(card, NodeFilter.SHOW_TEXT);
      let node;
      while ((node = walker.nextNode())) {
        const text = node.nodeValue ? node.nodeValue.trim() : '';
        if (text && knownEmails.has(text)) {
          const parent = node.parentElement;
          if (!parent || parent.closest('.xm-inline-wrap')) continue;
          const wrap = document.createElement('span');
          wrap.className = 'xm-inline-wrap';
          wrap.innerHTML = `<button type="button" class="xm-row-btn" data-xm-detail="${esc(text)}" title="查看监控详情">📈</button>`;
          parent.insertAdjacentElement('afterend', wrap);
          card.dataset.xmBound = '1';
          return;
        }
      }
    });
  }

  function updateInlineChip(scope) {
    scope.querySelectorAll('[data-xm-chip]').forEach((el) => {
      const email = el.getAttribute('data-xm-chip');
      const s = batchSummary[email];
      if (!s) {
        el.textContent = '';
        return;
      }
      const today = (s.todayUp || 0) + (s.todayDown || 0);
      el.textContent = `今${fmtBytes(today)}·${s.ipCount || 0}IP`;
    });
  }

  // ---- Main Modal & UI ----
  function buildUI() {
    injectStyles();

    const fab = document.createElement('button');
    fab.id = 'xm-fab';
    fab.type = 'button';
    fab.textContent = '📊 历史/监控';
    document.body.appendChild(fab);

    const backdrop = document.createElement('div');
    backdrop.id = 'xm-backdrop';
    backdrop.innerHTML = `
      <div id="xm-modal" role="dialog" aria-modal="true">
        <div class="xm-header">
          <div style="font-size:15px;font-weight:700">3x-ui 历史流量 & 行为监控</div>
          <div style="display:flex;gap:8px;align-items:center">
            <button type="button" class="xm-btn sm" id="xm-refresh-all">↻ 刷新数据</button>
            <button type="button" class="xm-btn sm" id="xm-export-csv">⬇ 导出 CSV</button>
            <button type="button" class="xm-btn sm" id="xm-close">✕ 关闭</button>
          </div>
        </div>
        <div class="xm-tabs" id="xm-main-tabs">
          <button type="button" class="xm-tab active" data-tab="overview">📊 历史总览 & 设流量</button>
          <button type="button" class="xm-tab" data-tab="detail">📈 单客户端监控</button>
          <button type="button" class="xm-tab" data-tab="settings">⚙ 监控连接设置</button>
        </div>
        <div class="xm-body" id="xm-body"></div>
      </div>
    `;
    document.body.appendChild(backdrop);

    // Set Used Traffic Sub-Modal (from reference script)
    const editBackdrop = document.createElement('div');
    editBackdrop.id = 'xm-edit-backdrop';
    editBackdrop.innerHTML = `
      <div id="xm-edit-modal" role="dialog" aria-modal="true">
        <div class="xm-header">
          <div id="xm-edit-title" style="font-weight:700;font-size:14px">设已用流量</div>
          <button type="button" class="xm-btn sm" id="xm-edit-close">✕</button>
        </div>
        <div class="xm-body">
          <div id="xm-edit-meta" style="font-size:12px;opacity:.78;margin-bottom:10px"></div>
          <div class="xm-pills" style="margin-bottom:12px">
            <button type="button" class="xm-pill active" data-emode="total">按合计写入</button>
            <button type="button" class="xm-pill" data-emode="split">分别设置 ↑/↓</button>
          </div>
          <div id="xm-emode-total" style="display:flex;gap:8px;margin-bottom:10px">
            <input type="number" min="0" step="any" id="xm-e-total" class="xm-input" style="flex:1" placeholder="数值">
            <select id="xm-e-total-unit" class="xm-select">
              <option value="GB" selected>GB</option><option value="MB">MB</option><option value="KB">KB</option><option value="B">B</option>
            </select>
          </div>
          <div id="xm-emode-split" style="display:none;flex-direction:column;gap:8px;margin-bottom:10px">
            <div style="display:flex;gap:8px;align-items:center">
              <span style="width:42px;font-size:12px">上传 ↑</span>
              <input type="number" min="0" step="any" id="xm-e-up" class="xm-input" style="flex:1">
              <select id="xm-e-up-unit" class="xm-select"><option value="GB" selected>GB</option><option value="MB">MB</option><option value="KB">KB</option><option value="B">B</option></select>
            </div>
            <div style="display:flex;gap:8px;align-items:center">
              <span style="width:42px;font-size:12px">下载 ↓</span>
              <input type="number" min="0" step="any" id="xm-e-down" class="xm-input" style="flex:1">
              <select id="xm-e-down-unit" class="xm-select"><option value="GB" selected>GB</option><option value="MB">MB</option><option value="KB">KB</option><option value="B">B</option></select>
            </div>
          </div>
          <div id="xm-edit-preview" style="font-size:12px;padding:8px 10px;border-radius:8px;border:1px dashed rgba(128,128,128,0.4);margin-bottom:8px"></div>
          <div id="xm-edit-err" style="color:#ef4444;font-size:12px;min-height:18px;margin-bottom:6px"></div>
          <div style="display:flex;justify-content:flex-end;gap:8px">
            <button type="button" class="xm-btn" id="xm-edit-cancel">取消</button>
            <button type="button" class="xm-btn primary" id="xm-edit-save">保存到面板</button>
          </div>
        </div>
      </div>
    `;
    document.body.appendChild(editBackdrop);

    const modal = document.getElementById('xm-modal');
    const editModal = document.getElementById('xm-edit-modal');
    const bodyEl = document.getElementById('xm-body');

    const uiState = {
      tab: 'overview', // overview | detail | settings
      search: '',
      group: '',
      qf: 'all', // all | today | quota80 | multiIp | disabled
      sortKey: 'lifetimeTotal',
      sortDir: 'desc',
      statusText: '准备就绪',
      detailEmail: '',
      detailTab: 'traffic', // traffic | ips | domains
      domScope: 'date',
      domHideIp: false,
      domOutbound: '',
      domQuery: '',
      editMode: 'total',
      editingRow: null,
    };

    function syncThemeClass() {
      const dark = detectDarkTheme();
      modal.classList.toggle('dark', dark);
      editModal.classList.toggle('dark', dark);
    }

    function setTab(tab) {
      uiState.tab = tab;
      modal.querySelectorAll('#xm-main-tabs .xm-tab').forEach((t) => {
        t.classList.toggle('active', t.dataset.tab === tab);
      });
      renderActiveTab();
    }

    async function loadOverviewData() {
      if (controller) controller.abort();
      controller = new AbortController();
      const { signal } = controller;
      const base = getBasePrefix();
      uiState.statusText = '正在拉取客户端列表与历史归档...';
      if (uiState.tab === 'overview') renderActiveTab();

      try {
        const [clients, monitorRes] = await Promise.all([
          panelFetchJson(`${base}/panel/api/clients/list`, signal),
          getMonitorCfg().url
            ? monitorGet('/api/clients/batch-summary').catch(() => null)
            : Promise.resolve(null),
        ]);

        if (monitorRes && monitorRes.clients) {
          batchSummary = monitorRes.clients;
          injectInlineButtons();
        }

        if (!Array.isArray(clients) || !clients.length) {
          rows = [];
          uiState.statusText = '当前面板暂无客户端';
          renderActiveTab();
          return;
        }

        knownEmails = new Set(clients.map((c) => c.email).filter(Boolean));
        let done = 0;
        const total = clients.length;
        uiState.statusText = `正在并发获取 usageHistory: 0 / ${total}`;

        rows = await runPool(clients, CONCURRENCY, async (c) => {
          const curUp = c?.traffic?.up || 0;
          const curDown = c?.traffic?.down || 0;
          const mon = batchSummary[c.email] || {};
          const r = {
            email: c.email || '',
            group: c.group || '',
            enable: c.enable ? 1 : 0,
            limit: c.totalGB || 0,
            currentUp: curUp,
            currentDown: curDown,
            currentTotal: curUp + curDown,
            lifetimeUp: curUp,
            lifetimeDown: curDown,
            lifetimeTotal: curUp + curDown,
            windowCount: 0,
            todayTotal: (mon.todayUp || 0) + (mon.todayDown || 0),
            ipCount: mon.ipCount || 0,
            domainCount: mon.domainCount || 0,
            online: Boolean(mon.online),
            error: '',
          };
          if (c.email) {
            try {
              const hist = await panelFetchJson(
                `${base}/panel/api/clients/usageHistory/${encodeURIComponent(c.email)}`,
                signal
              );
              r.lifetimeUp = hist?.lifetimeUp ?? curUp;
              r.lifetimeDown = hist?.lifetimeDown ?? curDown;
              r.lifetimeTotal = r.lifetimeUp + r.lifetimeDown;
              r.currentUp = hist?.currentUp ?? curUp;
              r.currentDown = hist?.currentDown ?? curDown;
              r.currentTotal = r.currentUp + r.currentDown;
              r.windowCount = Array.isArray(hist?.windows) ? hist.windows.length : 0;
            } catch (err) {
              if (err?.name === 'AbortError') throw err;
              r.error = err?.message || 'Err';
            }
          }
          done++;
          uiState.statusText = `已拉取 ${done} / ${total}`;
          const prog = document.getElementById('xm-ov-progress');
          if (prog) prog.textContent = uiState.statusText;
          return r;
        }, signal);

        uiState.statusText = `已加载 ${rows.length} 个客户端${monitorRes ? '（已融合 xui-monitor 实时监控）' : '（未配置监控服务 URL，仅显示面板历史）'}`;
        if (uiState.tab === 'overview') renderActiveTab();
      } catch (err) {
        if (err?.name === 'AbortError') return;
        uiState.statusText = '加载失败: ' + (err?.message || err);
        if (uiState.tab === 'overview') renderActiveTab();
      }
    }

    function getFilteredRows() {
      const aliases = getAliases();
      const q = uiState.search.trim().toLowerCase();
      return rows
        .filter((r) => {
          if (uiState.group && (r.group || '') !== uiState.group) return false;
          if (q) {
            const hay = `${r.email} ${r.group} ${aliases[r.email] || ''}`.toLowerCase();
            if (!hay.includes(q)) return false;
          }
          if (uiState.qf === 'today' && (r.todayTotal || 0) <= 0 && !r.online) return false;
          if (uiState.qf === 'multiIp' && (r.ipCount || 0) < 2) return false;
          if (uiState.qf === 'disabled' && r.enable) return false;
          if (uiState.qf === 'quota80') {
            if (!r.limit || (r.currentTotal / r.limit) < 0.8) return false;
          }
          return true;
        })
        .sort((a, b) => {
          const dir = uiState.sortDir === 'asc' ? 1 : -1;
          if (uiState.sortKey === 'email' || uiState.sortKey === 'group') {
            return String(a[uiState.sortKey] || '').localeCompare(String(b[uiState.sortKey] || '')) * dir;
          }
          return ((Number(a[uiState.sortKey]) || 0) - (Number(b[uiState.sortKey]) || 0)) * dir;
        });
    }

    function renderActiveTab() {
      if (uiState.tab === 'overview') return renderOverviewTab();
      if (uiState.tab === 'detail') return renderDetailTab();
      if (uiState.tab === 'settings') return renderSettingsTab();
    }

    function renderOverviewTab() {
      const aliases = getAliases();
      const list = getFilteredRows();
      const groups = [...new Set(rows.map((r) => r.group).filter(Boolean))];
      const sumLife = list.reduce((s, r) => s + r.lifetimeTotal, 0);
      const sumCur = list.reduce((s, r) => s + r.currentTotal, 0);
      const sumToday = list.reduce((s, r) => s + (r.todayTotal || 0), 0);

      bodyEl.innerHTML = `
        <div style="font-size:12px;opacity:.75;margin-bottom:8px" id="xm-ov-progress">${esc(uiState.statusText)}</div>
        <div class="xm-summary">
          <div class="xm-kpi"><div class="xm-kpi-label">筛选客户端</div><div class="xm-kpi-val">${list.length} / ${rows.length}</div></div>
          <div class="xm-kpi"><div class="xm-kpi-label">历史累计合计</div><div class="xm-kpi-val">${fmtBytes(sumLife)}</div></div>
          <div class="xm-kpi"><div class="xm-kpi-label">当前周期已用</div><div class="xm-kpi-val">${fmtBytes(sumCur)}</div></div>
          <div class="xm-kpi"><div class="xm-kpi-label">今日流量合计</div><div class="xm-kpi-val">${fmtBytes(sumToday)}</div></div>
        </div>

        <div class="xm-toolbar">
          <div style="display:flex;gap:8px;flex-wrap:wrap;flex:1">
            <input id="xm-search" class="xm-input" placeholder="搜索邮箱 / 分组 / 本地备注..." value="${esc(uiState.search)}" style="min-width:190px;flex:0 1 260px">
            <select id="xm-group" class="xm-select">
              <option value="">全部分组</option>
              ${groups.map((g) => `<option value="${esc(g)}" ${uiState.group === g ? 'selected' : ''}>${esc(g)}</option>`).join('')}
            </select>
            <select id="xm-sort" class="xm-select">
              <option value="lifetimeTotal:desc" ${uiState.sortKey === 'lifetimeTotal' ? 'selected' : ''}>按历史总流量 ↓</option>
              <option value="todayTotal:desc" ${uiState.sortKey === 'todayTotal' ? 'selected' : ''}>按今日流量 ↓</option>
              <option value="currentTotal:desc" ${uiState.sortKey === 'currentTotal' ? 'selected' : ''}>按当前周期 ↓</option>
              <option value="ipCount:desc" ${uiState.sortKey === 'ipCount' ? 'selected' : ''}>按 IP 数 ↓</option>
              <option value="email:asc" ${uiState.sortKey === 'email' ? 'selected' : ''}>按名称 A-Z</option>
            </select>
          </div>
        </div>

        <div class="xm-pills">
          <button type="button" class="xm-pill ${uiState.qf === 'all' ? 'active' : ''}" data-qf="all">全部</button>
          <button type="button" class="xm-pill ${uiState.qf === 'today' ? 'active' : ''}" data-qf="today">仅今日活跃</button>
          <button type="button" class="xm-pill ${uiState.qf === 'quota80' ? 'active' : ''}" data-qf="quota80">配额 ≥ 80%</button>
          <button type="button" class="xm-pill ${uiState.qf === 'multiIp' ? 'active' : ''}" data-qf="multiIp">多 IP (≥2)</button>
          <button type="button" class="xm-pill ${uiState.qf === 'disabled' ? 'active' : ''}" data-qf="disabled">已停用</button>
        </div>

        <div class="xm-table-wrap xm-desktop-only">
          <table class="xm-table">
            <thead>
              <tr>
                <th>客户端 / 本地备注</th>
                <th>分组</th>
                <th>状态</th>
                <th>历史总流量 (↑/↓)</th>
                <th>当前周期 / 限额</th>
                <th>今日</th>
                <th>IP / 域名</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              ${list.length ? list.map((r) => `
                <tr>
                  <td>
                    <div><strong>${esc(r.email)}</strong> ${aliases[r.email] ? `<span class="xm-tag">${esc(aliases[r.email])}</span>` : ''}</div>
                  </td>
                  <td>${r.group ? `<span class="xm-tag">${esc(r.group)}</span>` : '—'}</td>
                  <td>${r.enable ? '<span class="xm-tag ok">启用</span>' : '<span class="xm-tag off">停用</span>'}</td>
                  <td class="xm-num">
                    <div><b>${fmtBytes(r.lifetimeTotal)}</b></div>
                    <div style="font-size:11px;opacity:.7">↑${fmtBytes(r.lifetimeUp)} ↓${fmtBytes(r.lifetimeDown)}</div>
                  </td>
                  <td class="xm-num">${fmtBytes(r.currentTotal)} / ${r.limit > 0 ? fmtBytes(r.limit) : '∞'}</td>
                  <td class="xm-num">${fmtBytes(r.todayTotal)}</td>
                  <td class="xm-num">${r.ipCount} IP · ${r.domainCount} 域</td>
                  <td style="white-space:nowrap">
                    <button type="button" class="xm-btn sm" data-open-detail="${esc(r.email)}">📈 监控</button>
                    <button type="button" class="xm-btn sm" data-edit-email="${esc(r.email)}">⚙ 设流量</button>
                    <button type="button" class="xm-btn sm" data-alias-email="${esc(r.email)}" title="设置本地备注(仅保存在当前浏览器)">🏷 备注</button>
                  </td>
                </tr>
              `).join('') : '<tr><td colspan="8" style="text-align:center;padding:20px;opacity:.7">暂无数据</td></tr>'}
            </tbody>
          </table>
        </div>

        <div class="xm-cards">
          ${list.map((r) => `
            <div class="xm-card">
              <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;margin-bottom:6px">
                <div><strong>${esc(r.email)}</strong> ${aliases[r.email] ? `<span class="xm-tag">${esc(aliases[r.email])}</span>` : ''}</div>
                <div style="display:flex;gap:5px">
                  <button type="button" class="xm-btn sm" data-open-detail="${esc(r.email)}">📈 监控</button>
                  <button type="button" class="xm-btn sm primary" data-edit-email="${esc(r.email)}">⚙ 设流量</button>
                </div>
              </div>
              <div style="display:grid;grid-template-columns:1fr 1fr;gap:4px 8px;font-size:12px">
                <div>历史: <b>${fmtBytes(r.lifetimeTotal)}</b></div>
                <div>今日: <b>${fmtBytes(r.todayTotal)}</b></div>
                <div>当前: ${fmtBytes(r.currentTotal)} / ${r.limit > 0 ? fmtBytes(r.limit) : '∞'}</div>
                <div>行为: ${r.ipCount} IP · ${r.domainCount} 域名</div>
              </div>
            </div>
          `).join('')}
        </div>
      `;

      document.getElementById('xm-search').oninput = (e) => { uiState.search = e.target.value; renderOverviewTab(); };
      document.getElementById('xm-group').onchange = (e) => { uiState.group = e.target.value; renderOverviewTab(); };
      document.getElementById('xm-sort').onchange = (e) => {
        const [k, d] = e.target.value.split(':');
        uiState.sortKey = k;
        uiState.sortDir = d;
        renderOverviewTab();
      };
      bodyEl.querySelectorAll('[data-qf]').forEach((b) => {
        b.onclick = () => { uiState.qf = b.dataset.qf; renderOverviewTab(); };
      });
    }

    async function renderDetailTab() {
      const { url } = getMonitorCfg();
      if (!url) {
        bodyEl.innerHTML = `
          <div style="padding:20px;border:1px dashed rgba(128,128,128,0.4);border-radius:10px">
            <h3 style="margin:0 0 8px">尚未配置 xui-monitor 服务地址</h3>
            <p style="font-size:13px;opacity:.8;margin:0 0 12px">配置监控服务地址和访问密码后，即可在这里查看单个客户端的 24 小时速率曲线、历史连接 IP（支持归属地反查）和访问域名记录。</p>
            <button type="button" class="xm-btn primary" id="xm-go-settings">前往「⚙ 监控连接设置」</button>
          </div>
        `;
        document.getElementById('xm-go-settings').onclick = () => setTab('settings');
        return;
      }

      if (!uiState.detailEmail && rows.length) uiState.detailEmail = rows[0].email;
      const email = uiState.detailEmail;
      if (!email) {
        bodyEl.innerHTML = '<div style="padding:20px;opacity:.75">请先打开「历史总览」或点击客户端表格中的 📈 按钮。</div>';
        return;
      }

      bodyEl.innerHTML = '<div style="padding:18px;opacity:.75">正在从 xui-monitor 加载监控数据...</div>';
      try {
        const detail = await monitorGet(`/api/client?email=${encodeURIComponent(email)}`);
        const tot = (detail.totalUp || 0) + (detail.totalDown || 0);
        const ips = Array.isArray(detail.ips) ? detail.ips : [];
        const daily = Array.isArray(detail.daily) ? detail.daily : [];
        const todayDate = daily[0]?.date || new Date().toISOString().slice(0, 10);

        bodyEl.innerHTML = `
          <div class="xm-toolbar">
            <div>
              <strong style="font-size:15px">${esc(detail.email)}</strong>
              <span class="xm-tag ${detail.online ? 'ok' : ''}">${detail.online ? '在线' : '离线'}</span>
              <span style="font-size:12px;opacity:.75;margin-left:6px">总计 ${fmtBytes(tot)} · ${ips.length} 个历史 IP</span>
            </div>
            <div class="xm-pills" style="margin:0">
              <button type="button" class="xm-pill ${uiState.detailTab === 'traffic' ? 'active' : ''}" data-dtab="traffic">速率 & 每日</button>
              <button type="button" class="xm-pill ${uiState.detailTab === 'ips' ? 'active' : ''}" data-dtab="ips">历史 IP (${ips.length})</button>
              <button type="button" class="xm-pill ${uiState.detailTab === 'domains' ? 'active' : ''}" data-dtab="domains">访问域名</button>
            </div>
          </div>
          <div id="xm-detail-inner"></div>
        `;
        bodyEl.querySelectorAll('[data-dtab]').forEach((b) => {
          b.onclick = () => { uiState.detailTab = b.dataset.dtab; renderDetailTab(); };
        });

        const inner = document.getElementById('xm-detail-inner');
        if (uiState.detailTab === 'traffic') {
          inner.innerHTML = `
            <div class="xm-speed-wrap"><canvas id="xm-speed-canvas"></canvas></div>
            <div class="xm-table-wrap">
              <table class="xm-table">
                <thead><tr><th>日期</th><th>上传</th><th>下载</th><th>合计</th></tr></thead>
                <tbody>
                  ${daily.length ? daily.map((d) => `
                    <tr>
                      <td class="xm-num">${esc(d.date)}</td>
                      <td class="xm-num">${fmtBytes(d.up)}</td>
                      <td class="xm-num">${fmtBytes(d.down)}</td>
                      <td class="xm-num"><b>${fmtBytes((d.up || 0) + (d.down || 0))}</b></td>
                    </tr>
                  `).join('') : '<tr><td colspan="4" style="text-align:center;opacity:.7">暂无每日记录</td></tr>'}
                </tbody>
              </table>
            </div>
          `;
          const speed = await monitorGet(`/api/client/speed?email=${encodeURIComponent(email)}&date=${encodeURIComponent(todayDate)}&bucket=60`);
          drawMiniSpeed(document.getElementById('xm-speed-canvas'), speed.points || []);
        } else if (uiState.detailTab === 'ips') {
          inner.innerHTML = `
            <div style="font-size:12px;opacity:.75;margin-bottom:8px">点击 IP 可复制；点击「查归属地」按需查询公开地理位置（不自动外发全部 IP）。</div>
            <div class="xm-table-wrap">
              <table class="xm-table">
                <thead><tr><th>IP 地址</th><th>次数</th><th>近似上传</th><th>近似下载</th><th>最近活跃</th><th>归属地 / ASN</th></tr></thead>
                <tbody>
                  ${ips.length ? ips.map((ip) => `
                    <tr>
                      <td><span class="xm-domain-text" data-copy="${esc(ip.ip)}">${esc(ip.ip)}</span></td>
                      <td class="xm-num">${ip.hits}</td>
                      <td class="xm-num">${fmtBytes(ip.approxUp)}</td>
                      <td class="xm-num">${fmtBytes(ip.approxDown)}</td>
                      <td class="xm-num">${fmtTime(ip.lastSeen)}</td>
                      <td><button type="button" class="xm-btn sm" data-geo-ip="${esc(ip.ip)}">🔍 查归属地</button></td>
                    </tr>
                  `).join('') : '<tr><td colspan="6" style="text-align:center;opacity:.7">暂无历史 IP</td></tr>'}
                </tbody>
              </table>
            </div>
          `;
        } else if (uiState.detailTab === 'domains') {
          inner.innerHTML = `
            <div class="xm-toolbar">
              <div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center">
                <button type="button" class="xm-pill ${uiState.domScope === 'date' ? 'active' : ''}" id="xm-d-date">当日 (${esc(todayDate)})</button>
                <button type="button" class="xm-pill ${uiState.domScope === 'all' ? 'active' : ''}" id="xm-d-all">全部历史</button>
                <input id="xm-d-q" class="xm-input" placeholder="过滤域名..." value="${esc(uiState.domQuery)}">
                <select id="xm-d-out" class="xm-select">
                  <option value="" ${uiState.domOutbound === '' ? 'selected' : ''}>全部出站</option>
                  <option value="blocked" ${uiState.domOutbound === 'blocked' ? 'selected' : ''}>仅 blocked</option>
                  <option value="direct" ${uiState.domOutbound === 'direct' ? 'selected' : ''}>仅 direct</option>
                </select>
                <label style="font-size:12px;display:inline-flex;align-items:center;gap:4px;cursor:pointer">
                  <input type="checkbox" id="xm-d-hideip" ${uiState.domHideIp ? 'checked' : ''}> 隐藏纯 IP
                </label>
                <button type="button" class="xm-btn sm primary" id="xm-d-go">查询</button>
              </div>
            </div>
            <div id="xm-dom-list">加载域名记录...</div>
          `;
          const loadDom = async () => {
            const qs = new URLSearchParams({
              email,
              date: uiState.domScope === 'all' ? 'all' : todayDate,
              limit: '300',
            });
            if (uiState.domQuery) qs.set('q', uiState.domQuery);
            if (uiState.domOutbound) qs.set('outbound', uiState.domOutbound);
            if (uiState.domHideIp) qs.set('hideIp', '1');
            const res = await monitorGet('/api/client/domains?' + qs.toString());
            const doms = res.domains || [];
            document.getElementById('xm-dom-list').innerHTML = `
              <div class="xm-table-wrap">
                <table class="xm-table">
                  <thead><tr><th>目标域名 / 地址</th><th>出站</th><th>次数</th><th>最近访问</th></tr></thead>
                  <tbody>
                    ${doms.length ? doms.map((d) => `
                      <tr>
                        <td><span class="xm-domain-text" data-copy="${esc(d.domain)}">${esc(d.domain).replace(/\./g, '.<wbr>')}</span></td>
                        <td><span class="xm-tag ${d.outbound === 'blocked' ? 'off' : ''}">${esc(d.outbound)}</span></td>
                        <td class="xm-num">${d.hits}</td>
                        <td class="xm-num">${fmtTime(d.lastSeen)}</td>
                      </tr>
                    `).join('') : '<tr><td colspan="4" style="text-align:center;opacity:.7">暂无域名记录</td></tr>'}
                  </tbody>
                </table>
              </div>
            `;
          };
          document.getElementById('xm-d-date').onclick = () => { uiState.domScope = 'date'; renderDetailTab(); };
          document.getElementById('xm-d-all').onclick = () => { uiState.domScope = 'all'; renderDetailTab(); };
          document.getElementById('xm-d-hideip').onchange = (e) => { uiState.domHideIp = e.target.checked; loadDom(); };
          document.getElementById('xm-d-out').onchange = (e) => { uiState.domOutbound = e.target.value; loadDom(); };
          document.getElementById('xm-d-go').onclick = () => { uiState.domQuery = document.getElementById('xm-d-q').value.trim(); loadDom(); };
          await loadDom();
        }
      } catch (err) {
        bodyEl.innerHTML = `<div style="padding:16px;color:#ef4444">读取监控失败：${esc(err.message)}</div>`;
      }
    }

    function drawMiniSpeed(canvas, points) {
      if (!canvas) return;
      const rect = canvas.parentElement.getBoundingClientRect();
      const dpr = window.devicePixelRatio || 1;
      const w = Math.max(280, Math.floor(rect.width));
      const h = 190;
      canvas.width = w * dpr;
      canvas.height = h * dpr;
      const ctx = canvas.getContext('2d');
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      if (!points.length) {
        ctx.fillStyle = '#94a3b8';
        ctx.font = '13px sans-serif';
        ctx.fillText('当日暂无采样速率数据', 12, 90);
        return;
      }
      const padL = 62, padR = 12, padT = 12, padB = 22;
      const plotW = w - padL - padR, plotH = h - padT - padB;
      const maxY = Math.max(1024, ...points.map((p) => Math.max(p.upBps || 0, p.downBps || 0)));
      ctx.strokeStyle = 'rgba(148,163,184,0.22)';
      ctx.fillStyle = '#94a3b8';
      ctx.font = '11px monospace';
      for (let i = 0; i <= 2; i++) {
        const y = padT + (plotH * i) / 2;
        ctx.beginPath(); ctx.moveTo(padL, y); ctx.lineTo(w - padR, y); ctx.stroke();
        ctx.fillText(fmtSpeed(maxY * (1 - i / 2)), 4, y + 4);
      }
      const t0 = points[0].t, t1 = Math.max(t0 + 60, points[points.length - 1].t);
      const xOf = (t) => padL + ((t - t0) / (t1 - t0)) * plotW;
      const yOf = (v) => padT + plotH - (v / maxY) * plotH;
      const line = (key, color) => {
        ctx.beginPath();
        points.forEach((p, idx) => idx === 0 ? ctx.moveTo(xOf(p.t), yOf(p[key] || 0)) : ctx.lineTo(xOf(p.t), yOf(p[key] || 0)));
        ctx.strokeStyle = color; ctx.lineWidth = 1.8; ctx.stroke();
      };
      line('downBps', '#38bdf8');
      line('upBps', '#34d399');
    }

    function renderSettingsTab() {
      const cfg = getMonitorCfg();
      bodyEl.innerHTML = `
        <div style="max-width:640px">
          <h3 style="margin:0 0 8px;font-size:15px">连接外部 xui-monitor 服务</h3>
          <p style="font-size:12.5px;opacity:.8;margin:0 0 14px;line-height:1.6">
            <b>重要说明：</b><br>
            1. <b>3x-ui 原生功能</b>（历史总量 <code>usageHistory</code>、设已用流量、导出）直接使用你当前已登录的 3x-ui 浏览器会话，无需额外密码。<br>
            2. 下方两项仅用于连接独立运行的 <b>xui-monitor</b> 监控后端（读取今日流量、24h 速率、IP 历史与访问域名）：<br>
            • <code>${KEY_URL}</code>：你给 xui-monitor 反代出来的地址，例如 <code>https://panel.example.com/monitor</code>（末尾不加 <code>/</code>）<br>
            • <code>${KEY_TOKEN}</code>：你在 <code>monitor.env</code> 中设置的 <code>MONITOR_PASSWORD</code>（如果 <code>MONITOR_PASSWORD</code> 留空则此处也可留空）。
          </p>
          <div style="display:flex;flex-direction:column;gap:10px">
            <label style="font-size:12.5px">
              <div style="margin-bottom:4px;font-weight:600">监控服务 URL (<code>${KEY_URL}</code>)</div>
              <input id="xm-cfg-url" class="xm-input" style="width:100%" value="${esc(cfg.url)}" placeholder="https://your-domain.com/monitor">
            </label>
            <label style="font-size:12.5px">
              <div style="margin-bottom:4px;font-weight:600">监控面板密码 (<code>${KEY_TOKEN}</code>)</div>
              <input id="xm-cfg-token" type="password" class="xm-input" style="width:100%" value="${esc(cfg.token)}" placeholder="对应 monitor.env 中的 MONITOR_PASSWORD">
            </label>
            <div style="display:flex;gap:8px;align-items:center">
              <button type="button" class="xm-btn primary" id="xm-cfg-save">保存并测试连接</button>
              <span id="xm-cfg-status" style="font-size:12.5px"></span>
            </div>
          </div>
        </div>
      `;
      document.getElementById('xm-cfg-save').onclick = async () => {
        const u = document.getElementById('xm-cfg-url').value.trim().replace(/\/+$/, '');
        const tk = document.getElementById('xm-cfg-token').value.trim();
        storeSet(KEY_URL, u);
        storeSet(KEY_TOKEN, tk);
        const st = document.getElementById('xm-cfg-status');
        if (!u) {
          st.textContent = '已清空监控 URL（将仅使用 3x-ui 原生历史流量功能）';
          return;
        }
        st.textContent = '正在测试连接...';
        try {
          await monitorGet('/api/clients/batch-summary');
          st.innerHTML = '<span style="color:#10b981;font-weight:600">✓ 连接并鉴权成功！</span>';
          await syncLightSummaryForInline();
        } catch (err) {
          st.innerHTML = `<span style="color:#ef4444">✗ 连接失败：${esc(err.message)}</span>`;
        }
      };
    }

    // ---- Edit Traffic Modal Logic (from reference 1.1.0) ----
    function computeEditBytes() {
      if (uiState.editMode === 'total') {
        const v = Number(document.getElementById('xm-e-total').value);
        if (!Number.isFinite(v) || v < 0) return null;
        return { upload: 0, download: Math.round(v * (UNIT_MULTIPLIER[document.getElementById('xm-e-total-unit').value] || 1)) };
      }
      const up = Number(document.getElementById('xm-e-up').value || 0);
      const dn = Number(document.getElementById('xm-e-down').value || 0);
      if (!Number.isFinite(up) || up < 0 || !Number.isFinite(dn) || dn < 0) return null;
      return {
        upload: Math.round(up * (UNIT_MULTIPLIER[document.getElementById('xm-e-up-unit').value] || 1)),
        download: Math.round(dn * (UNIT_MULTIPLIER[document.getElementById('xm-e-down-unit').value] || 1)),
      };
    }

    function updateEditPreview() {
      const r = uiState.editingRow;
      if (!r) return;
      const p = computeEditBytes();
      const prev = document.getElementById('xm-edit-preview');
      if (!p) { prev.textContent = '请输入有效非负数字'; return; }
      const tot = p.upload + p.download;
      const rem = r.limit > 0 ? fmtBytes(Math.max(0, r.limit - tot)) : '∞';
      prev.innerHTML = `将写入：<b>↑ ${fmtBytes(p.upload)}</b> / <b>↓ ${fmtBytes(p.download)}</b>（合计 <b>${fmtBytes(tot)}</b>，预计剩余 <b>${rem}</b>）`;
    }

    function openEditModal(email) {
      const r = rows.find((x) => x.email === email);
      if (!r) return;
      uiState.editingRow = r;
      syncThemeClass();
      document.getElementById('xm-edit-title').textContent = `设已用流量 — ${r.email}`;
      document.getElementById('xm-edit-meta').textContent = `当前周期：↑ ${fmtBytes(r.currentUp)} / ↓ ${fmtBytes(r.currentDown)}（限额 ${r.limit > 0 ? fmtBytes(r.limit) : '∞'}）`;
      document.getElementById('xm-e-total').value = (r.currentTotal / UNIT_MULTIPLIER.GB).toFixed(2);
      document.getElementById('xm-e-up').value = (r.currentUp / UNIT_MULTIPLIER.GB).toFixed(2);
      document.getElementById('xm-e-down').value = (r.currentDown / UNIT_MULTIPLIER.GB).toFixed(2);
      document.getElementById('xm-edit-err').textContent = '';
      setEditMode('total');
      editBackdrop.classList.add('open');
    }

    function setEditMode(mode) {
      uiState.editMode = mode;
      editModal.querySelectorAll('[data-emode]').forEach((b) => b.classList.toggle('active', b.dataset.emode === mode));
      document.getElementById('xm-emode-total').style.display = mode === 'total' ? 'flex' : 'none';
      document.getElementById('xm-emode-split').style.display = mode === 'split' ? 'flex' : 'none';
      updateEditPreview();
    }

    // ---- Events ----
    fab.onclick = () => {
      syncThemeClass();
      backdrop.classList.add('open');
      if (!rows.length) void loadOverviewData();
      else renderActiveTab();
    };
    document.getElementById('xm-close').onclick = () => backdrop.classList.remove('open');
    backdrop.onclick = (e) => { if (e.target === backdrop) backdrop.classList.remove('open'); };
    document.getElementById('xm-refresh-all').onclick = () => void loadOverviewData();

    document.getElementById('xm-export-csv').onclick = () => {
      const list = getFilteredRows();
      const headers = ['Email', 'Group', 'Enabled', 'LifetimeBytes', 'CurrentBytes', 'QuotaBytes', 'TodayBytes', 'IPCount', 'DomainCount'];
      const escCell = (v) => `"${String(v ?? '').replace(/"/g, '""')}"`;
      const csv = [headers.join(','), ...list.map((r) => [r.email, r.group, r.enable, r.lifetimeTotal, r.currentTotal, r.limit, r.todayTotal, r.ipCount, r.domainCount].map(escCell).join(','))].join('\n');
      const a = document.createElement('a');
      a.href = URL.createObjectURL(new Blob(['\uFEFF' + csv], { type: 'text/csv;charset=utf-8;' }));
      a.download = `3x-ui-clients-${new Date().toISOString().slice(0, 10)}.csv`;
      a.click();
    };

    modal.querySelectorAll('#xm-main-tabs .xm-tab').forEach((t) => {
      t.onclick = () => setTab(t.dataset.tab);
    });

    editModal.querySelectorAll('[data-emode]').forEach((b) => {
      b.onclick = () => setEditMode(b.dataset.emode);
    });
    ['xm-e-total', 'xm-e-total-unit', 'xm-e-up', 'xm-e-up-unit', 'xm-e-down', 'xm-e-down-unit'].forEach((id) => {
      document.getElementById(id).addEventListener('input', updateEditPreview);
    });
    const closeEdit = () => { editBackdrop.classList.remove('open'); uiState.editingRow = null; };
    document.getElementById('xm-edit-close').onclick = closeEdit;
    document.getElementById('xm-edit-cancel').onclick = closeEdit;
    document.getElementById('xm-edit-save').onclick = async () => {
      const r = uiState.editingRow;
      if (!r) return;
      const parsed = computeEditBytes();
      if (!parsed) { document.getElementById('xm-edit-err').textContent = '请输入有效非负数字'; return; }
      const btn = document.getElementById('xm-edit-save');
      btn.disabled = true;
      try {
        await panelPostJson(`${getBasePrefix()}/panel/api/clients/updateTraffic/${encodeURIComponent(r.email)}`, parsed);
        showToast(`已更新 ${r.email} 当前周期流量`);
        closeEdit();
        void loadOverviewData();
      } catch (err) {
        document.getElementById('xm-edit-err').textContent = `保存失败：${err.message}`;
      } finally {
        btn.disabled = false;
      }
    };

    // Global delegation for inline table buttons, modal actions, IP geolocation & copy
    document.addEventListener('click', async (e) => {
      const rowBtn = e.target.closest('[data-xm-detail]');
      if (rowBtn) {
        e.stopPropagation();
        uiState.detailEmail = rowBtn.dataset.xmDetail;
        syncThemeClass();
        backdrop.classList.add('open');
        setTab('detail');
        return;
      }
      const openDet = e.target.closest('[data-open-detail]');
      if (openDet) {
        uiState.detailEmail = openDet.dataset.openDetail;
        setTab('detail');
        return;
      }
      const editBtn = e.target.closest('[data-edit-email]');
      if (editBtn) {
        openEditModal(editBtn.dataset.editEmail);
        return;
      }
      const aliasBtn = e.target.closest('[data-alias-email]');
      if (aliasBtn) {
        const em = aliasBtn.dataset.aliasEmail;
        const cur = getAliases()[em] || '';
        const next = window.prompt(`为 ${em} 设置本地备注（仅保存在当前浏览器，留空清除）：`, cur);
        if (next !== null) {
          setAlias(em, next);
          renderOverviewTab();
        }
        return;
      }
      const geoBtn = e.target.closest('[data-geo-ip]');
      if (geoBtn) {
        const ip = geoBtn.dataset.geoIp;
        geoBtn.disabled = true;
        geoBtn.textContent = '查询中...';
        try {
          const geo = await gmRequest('GET', `https://ipwho.is/${encodeURIComponent(ip)}?lang=zh-CN`);
          if (geo && geo.success !== false) {
            const loc = [geo.country, geo.region, geo.city, geo.connection?.isp || geo.isp].filter(Boolean).join(' · ');
            geoBtn.replaceWith(document.createTextNode(loc || '未知'));
          } else {
            geoBtn.textContent = geo?.message || '查询失败';
          }
        } catch {
          geoBtn.textContent = '请求失败';
        }
        return;
      }
      const copyEl = e.target.closest('[data-copy]');
      if (copyEl) {
        copyText(copyEl.dataset.copy);
      }
    });

    // Observe AntD table re-renders / pagination / tab switches cleanly with debounce
    const observer = new MutationObserver(() => {
      clearTimeout(injectTimer);
      injectTimer = setTimeout(injectInlineButtons, 300);
    });
    observer.observe(document.body, { childList: true, subtree: true });

    void syncLightSummaryForInline();
    setInterval(syncLightSummaryForInline, 30000);
  })();
  </script>
</body>
</html>
