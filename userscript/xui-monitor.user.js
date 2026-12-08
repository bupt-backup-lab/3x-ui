// ==UserScript==
// @name         3x-ui 历史流量统计 & 监控增强
// @namespace    https://github.com/MHSanaei/3x-ui
// @version      2.5.1
// @description  单悬浮按钮接入 3x-ui 历史流量(usageHistory)与已用流量设置 + xui-monitor 深度监控(今日日限额/24h速率/在用IP/域名/自动标签)，数据异常绝不静默伪造零值，支持暗色模式且绝不修改原页面表格排版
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
    Boolean(document.querySelector('meta[name="base-path"]')) &&
    (typeof pageWin.X_UI_CUR_VER === 'string' || /\/panel\b/.test(location.pathname));
  if (!isPanelPage) return;

  // xui-monitor 外部监控服务的连接配置键（非 3x-ui 面板密码！）
  // - xui_monitor_url:   xui-monitor 的访问地址（例如 https://panel.example.com/monitor ）
  // - xui_monitor_token: xui-monitor 服务自己的 MONITOR_PASSWORD（不是 3x-ui 后台管理员密码）
  const KEY_URL = 'xui_monitor_url';
  const KEY_TOKEN = 'xui_monitor_token';
  const KEY_ALIASES = 'xui_monitor_aliases_v1';
  const KEY_THEME = 'xui_monitor_us_theme'; // 'auto' | 'dark' | 'light'

  const CONCURRENCY = 6;
  const UNIT_MULTIPLIER = { B: 1, KB: 1024, MB: 1024 ** 2, GB: 1024 ** 3 };

  let cachedCsrfToken = null;
  let batchSummary = {};
  let hasValidMonitorSummary = false;
  let monitorFetchError = '';
  let panelFetchWarning = '';
  let lastLoadedAt = 0;
  let isLoadingOverview = false;
  let batchActiveUniqueIps = 0;
  let batchActiveWindowSec = 180;
  let batchActiveIpList = [];
  let rows = [];
  let controller = null;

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

  function normalizeIP(ip) {
    return String(ip ?? '').trim().replace(/^\[|\]$/g, '');
  }

  const TAG_META = {
    ai: { label: 'AI / GPT', cls: 'accent' },
    google: { label: 'Google', cls: 'ok' },
    apple: { label: 'Apple', cls: '' },
    microsoft: { label: '微软', cls: 'accent' },
    dev: { label: '开发/GitHub', cls: 'ok' },
    telegram: { label: 'Telegram', cls: 'accent' },
    social: { label: '社交/IM', cls: '' },
    cn: { label: '国内/微信QQ', cls: 'warn' },
    mail: { label: '邮箱', cls: '' },
    'udp-punch': { label: 'UDP打洞', cls: 'warn' },
    dns: { label: 'DNS', cls: '' },
    blocked: { label: '已拦截', cls: 'off' },
    ip: { label: '纯IP', cls: '' },
  };
  const CORE_TAG_ORDER = ['ai', 'google', 'apple', 'microsoft', 'dev', 'telegram', 'social', 'cn', 'mail', 'udp-punch', 'dns', 'blocked', 'ip'];

  function renderTagBadges(tags, proto) {
    const list = Array.isArray(tags) ? tags : [];
    const html = list.map((t) => {
      const m = TAG_META[t] || { label: t, cls: '' };
      return `<span class="xm-tag ${m.cls}">${esc(m.label)}</span>`;
    });
    if (proto === 'udp' && !list.includes('udp-punch')) {
      html.push('<span class="xm-tag">UDP</span>');
    }
    return html.join(' ');
  }

  const KEY_GEO_CACHE = 'xui_monitor_geo_cache_v1';
  function getGeoCache() {
    try {
      return JSON.parse(storeGet(KEY_GEO_CACHE, '{}') || '{}') || {};
    } catch {
      return {};
    }
  }
  function saveGeoCache(cache) {
    try {
      const keys = Object.keys(cache);
      if (keys.length > 300) {
        keys.slice(0, keys.length - 300).forEach((k) => delete cache[k]);
      }
      storeSet(KEY_GEO_CACHE, JSON.stringify(cache));
    } catch {}
  }
  const geoCache = getGeoCache();

  async function lookupGeoIP(rawIp) {
    const ip = normalizeIP(rawIp);
    if (!ip) throw new Error('无效 IP');
    if (geoCache[ip]) return geoCache[ip];
    const geo = await gmRequest('GET', `https://ipwho.is/${encodeURIComponent(ip)}?lang=zh-CN`);
    if (geo && geo.success !== false) {
      const loc = [geo.country, geo.region, geo.city, geo.connection?.isp || geo.isp].filter(Boolean).join(' · ') || '未知';
      geoCache[ip] = loc;
      saveGeoCache(geoCache);
      return loc;
    }
    throw new Error(geo?.message || '查询失败');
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

  function detectPanelDark() {
    if (
      document.documentElement.classList.contains('dark') ||
      document.body.classList.contains('dark') ||
      document.documentElement.getAttribute('data-theme') === 'dark' ||
      document.body.getAttribute('data-theme') === 'dark' ||
      Boolean(document.querySelector('.is-dark, [data-prefers-color="dark"]'))
    ) {
      return true;
    }
    // Check computed background color of AntD layout / body
    try {
      for (const el of [document.querySelector('.ant-layout'), document.body]) {
        if (!el) continue;
        const bg = getComputedStyle(el).backgroundColor;
        const m = bg && bg.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
        if (m && bg !== 'rgba(0, 0, 0, 0)') {
          const lum = (0.299 * +m[1] + 0.587 * +m[2] + 0.114 * +m[3]) / 255;
          if (lum < 0.45) return true;
        }
      }
    } catch {}
    return Boolean(window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  }

  function resolveIsDark() {
    const pref = storeGet(KEY_THEME, 'auto');
    if (pref === 'dark') return true;
    if (pref === 'light') return false;
    return detectPanelDark();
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
      headers: { 'X-Requested-With': 'XMLHttpRequest', Accept: 'application/json' },
      signal,
    });
    if (res.status === 401 || res.status === 403) {
      throw new Error(`PANEL_SESSION_EXPIRED (HTTP ${res.status})`);
    }
    const ct = (res.headers.get('content-type') || '').toLowerCase();
    if (!ct.includes('application/json')) {
      throw new Error('PANEL_SESSION_EXPIRED (面板返回非 JSON 页面，请刷新网页或重新登录)');
    }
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

  // ---- External xui-monitor API via GM_xmlhttpRequest ----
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

  async function monitorGet(pathAndQuery, retries = 1) {
    const { url, token } = getMonitorCfg();
    if (!url) throw new Error('NO_MONITOR_URL');
    const headers = {};
    if (token) headers['X-Monitor-Token'] = token;
    const sep = pathAndQuery.includes('?') ? '&' : '?';
    const bustUrl = `${url}${pathAndQuery}${sep}_t=${Date.now()}`;
    let lastErr = null;
    for (let attempt = 0; attempt <= retries; attempt++) {
      try {
        return await gmRequest('GET', bustUrl, headers);
      } catch (err) {
        lastErr = err;
        if (attempt < retries && !String(err?.message || '').includes('HTTP 401')) {
          await new Promise((r) => setTimeout(r, 350));
          continue;
        }
        break;
      }
    }
    throw lastErr || new Error('Monitor request failed');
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

  // ---- Styles (strictly scoped to #xm-* modal & FAB, zero leakage to 3x-ui page) ----
  function injectStyles() {
    if (document.getElementById('xm-style')) return;
    const style = document.createElement('style');
    style.id = 'xm-style';
    style.textContent = `
      #xm-fab {
        position: fixed;
        right: 20px;
        bottom: 20px;
        z-index: 9990;
        padding: 10px 16px;
        border-radius: 999px;
        border: 1px solid rgba(255,255,255,0.22);
        background: #1677ff;
        color: #fff;
        font-size: 13px;
        font-weight: 600;
        cursor: pointer;
        box-shadow: 0 6px 20px rgba(0, 0, 0, 0.28);
        transition: transform .15s ease, background .15s ease;
      }
      #xm-fab:hover { background: #4096ff; transform: translateY(-1px); }

      #xm-backdrop, #xm-edit-backdrop {
        position: fixed;
        inset: 0;
        background: rgba(2, 6, 23, 0.62);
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
        --xm-bg: #ffffff;
        --xm-bg-2: #f8fafc;
        --xm-border: #e2e8f0;
        --xm-text: #0f172a;
        --xm-muted: #64748b;
        --xm-accent: #1677ff;
        box-sizing: border-box;
        background: var(--xm-bg);
        color: var(--xm-text);
        border-radius: 14px;
        border: 1px solid var(--xm-border);
        box-shadow: 0 22px 55px rgba(0, 0, 0, 0.40);
        display: flex;
        flex-direction: column;
        overflow: hidden;
        font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", sans-serif;
      }
      #xm-modal { width: min(1180px, 97vw); max-height: 90vh; }
      #xm-edit-modal { width: min(450px, 95vw); max-height: 90vh; }
      #xm-modal *, #xm-edit-modal * { box-sizing: border-box; }
      #xm-modal.dark, #xm-edit-modal.dark {
        --xm-bg: #0f172a;
        --xm-bg-2: #162033;
        --xm-border: #26354d;
        --xm-text: #f1f5f9;
        --xm-muted: #94a3b8;
        --xm-accent: #38bdf8;
        color-scheme: dark;
      }

      /* Domain text must NEVER turn dark blue */
      .xm-domain-text, .xm-domain-text a {
        color: var(--xm-text) !important;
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
        background: var(--xm-bg-2);
        border-bottom: 1px solid var(--xm-border);
        flex-wrap: wrap;
        flex-shrink: 0;
      }
      .xm-tabs {
        display: flex; gap: 6px; padding: 0 16px;
        background: var(--xm-bg-2);
        border-bottom: 1px solid var(--xm-border);
        overflow-x: auto;
        flex-shrink: 0;
      }
      .xm-tab {
        padding: 9px 12px; border: none; border-bottom: 2px solid transparent;
        background: transparent; color: var(--xm-muted); font-size: 13px; font-weight: 600;
        cursor: pointer; white-space: nowrap; flex-shrink: 0;
      }
      .xm-tab.active { color: var(--xm-accent); border-bottom-color: var(--xm-accent); }

      .xm-body { flex: 1; min-height: 0; overflow-y: auto; padding: 14px 16px; background: var(--xm-bg); }

      .xm-btn {
        padding: 6px 11px; border-radius: 7px; border: 1px solid var(--xm-border);
        background: var(--xm-bg-2); color: var(--xm-text); font-size: 12.5px; cursor: pointer;
        white-space: nowrap;
      }
      .xm-btn:hover { border-color: var(--xm-accent); }
      .xm-btn.sm { padding: 3px 8px; font-size: 12px; border-radius: 6px; }
      .xm-btn.primary { background: #1677ff; border-color: #1677ff; color: #fff; font-weight: 600; }
      .xm-btn:disabled { opacity: 0.5; cursor: not-allowed; }

      .xm-input, .xm-select {
        padding: 6px 10px; border-radius: 7px; border: 1px solid var(--xm-border);
        background: var(--xm-bg-2); color: var(--xm-text); font-size: 12.5px; outline: none;
      }
      .xm-input:focus, .xm-select:focus { border-color: var(--xm-accent); }
      .xm-select option { background: var(--xm-bg); color: var(--xm-text); }

      .xm-toolbar {
        display: flex; flex-wrap: wrap; gap: 8px; align-items: center; justify-content: space-between;
        margin-bottom: 10px;
      }
      .xm-pills { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 10px; }
      .xm-pill {
        padding: 3px 10px; border-radius: 999px; font-size: 12px; cursor: pointer;
        border: 1px solid var(--xm-border); background: var(--xm-bg-2); color: var(--xm-text);
      }
      .xm-pill.active { background: #1677ff; color: #fff; border-color: #1677ff; }

      .xm-summary {
        display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
        gap: 8px; margin-bottom: 12px;
      }
      .xm-kpi {
        padding: 9px 12px; border-radius: 9px; border: 1px solid var(--xm-border);
        background: var(--xm-bg-2);
      }
      .xm-kpi-label { font-size: 11.5px; color: var(--xm-muted); }
      .xm-kpi-val { font-size: 16px; font-weight: 700; margin-top: 2px; font-variant-numeric: tabular-nums; }

      .xm-table-wrap { overflow-x: auto; border: 1px solid var(--xm-border); border-radius: 10px; }
      .xm-table { width: 100%; border-collapse: collapse; font-size: 12.5px; }
      .xm-table th, .xm-table td {
        padding: 9px 10px; border-bottom: 1px solid var(--xm-border);
        text-align: left; vertical-align: middle; color: var(--xm-text);
      }
      .xm-table th {
        background: var(--xm-bg-2); color: var(--xm-muted); font-weight: 600; white-space: nowrap;
      }
      .xm-table tr:hover td { background: var(--xm-bg-2); }
      .xm-num { font-family: ui-monospace, monospace; font-variant-numeric: tabular-nums; white-space: nowrap; }

      .xm-tag {
        display: inline-block; padding: 1px 7px; border-radius: 999px; font-size: 11px;
        border: 1px solid var(--xm-border); color: var(--xm-text); background: var(--xm-bg-2);
      }
      .xm-tag.ok { color: #059669; border-color: rgba(5,150,105,0.4); background: rgba(5,150,105,0.12); }
      .xm-tag.off { color: #dc2626; border-color: rgba(220,38,38,0.4); background: rgba(220,38,38,0.12); }
      .xm-tag.accent { color: #0284c7; border-color: rgba(2,132,199,0.4); background: rgba(2,132,199,0.12); }
      .xm-tag.warn { color: #d97706; border-color: rgba(217,119,6,0.4); background: rgba(217,119,6,0.12); }
      #xm-modal.dark .xm-tag.ok { color: #34d399; }
      #xm-modal.dark .xm-tag.off { color: #f87171; }
      #xm-modal.dark .xm-tag.accent { color: #38bdf8; }
      #xm-modal.dark .xm-tag.warn { color: #fbbf24; }

      .xm-cards { display: none; flex-direction: column; gap: 10px; }
      .xm-card {
        border: 1px solid var(--xm-border); border-radius: 10px; padding: 11px;
        background: var(--xm-bg-2);
      }
      @media (max-width: 780px) {
        #xm-backdrop { padding: 0; align-items: flex-end; }
        #xm-modal { width: 100vw; max-height: 92vh; border-radius: 16px 16px 0 0; }
        .xm-desktop-only { display: none; }
        .xm-cards { display: flex; }
        #xm-fab { right: 14px; bottom: 14px; padding: 8px 14px; font-size: 12.5px; }
      }

      .xm-speed-wrap { position: relative; height: 210px; width: 100%; margin: 8px 0 12px; }
      .xm-speed-wrap canvas { width: 100%; height: 100%; display: block; touch-action: pan-y; }
      .xm-speed-crosshair {
        position: absolute; top: 12px; bottom: 26px; width: 1px;
        background: #fbbf24; opacity: 0.8; pointer-events: none; display: none;
      }
      .xm-speed-tip {
        position: absolute; z-index: 20; pointer-events: none; display: none;
        background: var(--xm-bg-2); color: var(--xm-text); border: 1px solid var(--xm-border);
        border-radius: 7px; padding: 5px 8px; font-size: 11.5px; line-height: 1.45;
        font-family: ui-monospace, monospace; font-variant-numeric: tabular-nums;
        box-shadow: 0 8px 20px rgba(0, 0, 0, 0.25); white-space: nowrap;
      }

      /* Non-squished IP & Domain card/list layouts */
      .xm-ip-section { margin-bottom: 14px; }
      .xm-ip-head {
        display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center;
        gap: 6px 10px; margin-bottom: 8px;
      }
      .xm-ip-title {
        font-size: 13px; font-weight: 700; display: flex; align-items: center; gap: 7px; flex-wrap: wrap;
      }
      .xm-ip-list { display: flex; flex-direction: column; gap: 8px; }
      .xm-ip-card {
        border: 1px solid var(--xm-border); border-radius: 10px; padding: 10px 12px;
        background: var(--xm-bg-2); display: flex; flex-direction: column; gap: 6px;
      }
      .xm-ip-card.active-ip {
        border-color: rgba(16, 185, 129, 0.55);
        background: linear-gradient(180deg, rgba(16, 185, 129, 0.08), var(--xm-bg-2));
      }
      .xm-ip-top {
        display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; flex-wrap: wrap;
      }
      .xm-ip-addr-wrap {
        display: flex; align-items: center; gap: 6px; flex-wrap: wrap; min-width: 0; flex: 1 1 220px;
      }
      .xm-ip-addr {
        font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 13px; font-weight: 600;
        color: var(--xm-text); word-break: break-all; cursor: pointer;
      }
      .xm-ip-addr:hover { text-decoration: underline; }
      .xm-ip-meta {
        display: flex; flex-wrap: wrap; gap: 4px 12px; font-size: 11.5px; color: var(--xm-muted);
        padding-top: 6px; border-top: 1px dashed var(--xm-border); font-variant-numeric: tabular-nums;
      }
      .xm-ip-meta b { color: var(--xm-text); }
      .xm-dot { width: 8px; height: 8px; border-radius: 50%; display: inline-block; flex-shrink: 0; }
      .xm-dot.on { background: #10b981; box-shadow: 0 0 7px #10b981; }
      .xm-dot.off { background: var(--xm-muted); opacity: 0.45; }

      .xm-dom-list {
        border: 1px solid var(--xm-border); border-radius: 10px; overflow: hidden; background: var(--xm-bg);
      }
      .xm-dom-row {
        padding: 9px 11px; border-bottom: 1px solid var(--xm-border);
        display: flex; flex-direction: column; gap: 5px;
      }
      .xm-dom-row:last-child { border-bottom: none; }
      .xm-dom-row:hover { background: var(--xm-bg-2); }
      .xm-dom-top {
        display: flex; justify-content: space-between; align-items: flex-start; gap: 8px;
      }
      .xm-dom-domain {
        font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12.5px; font-weight: 600;
        color: var(--xm-text) !important; text-decoration: none !important;
        word-break: break-word; overflow-wrap: anywhere; flex: 1; min-width: 0; cursor: pointer;
      }
      .xm-dom-domain:hover { text-decoration: underline !important; }
      .xm-dom-right { display: inline-flex; align-items: center; gap: 6px; flex-shrink: 0; }
      .xm-dom-meta {
        display: flex; justify-content: space-between; align-items: center; gap: 6px; flex-wrap: wrap;
      }
      .xm-dom-tags { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; min-width: 0; }
      .xm-hit-bar { width: 64px; height: 4px; border-radius: 999px; background: var(--xm-border); overflow: hidden; flex-shrink: 0; }
      .xm-hit-bar-fill { height: 100%; background: var(--xm-accent); border-radius: 999px; }
      .xm-dom-times { font-family: ui-monospace, monospace; font-size: 11px; color: var(--xm-muted); white-space: nowrap; }

      .xm-kpi.clickable { cursor: pointer; transition: border-color .15s; }
      .xm-kpi.clickable:hover { border-color: var(--xm-accent); }
      .xm-active-panel {
        border: 1px solid var(--xm-border); border-radius: 10px; padding: 10px 12px;
        margin-bottom: 12px; background: var(--xm-bg);
      }
      .xm-active-grid {
        display: grid; grid-template-columns: repeat(auto-fill, minmax(250px, 1fr)); gap: 8px; margin-top: 8px;
      }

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

  // ---- Main Modal & UI (Pure FAB, zero native table mutation) ----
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
          <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
            <button type="button" class="xm-btn sm" id="xm-theme-toggle">🌙 暗色</button>
            <button type="button" class="xm-btn sm" id="xm-refresh-all" title="同时向两处拉取最新数据：① 向 3x-ui 面板拉取最新当前周期流量/配额/分组；② 向 xui-monitor 服务拉取最新今日真实流量、全期累计、日限额与在用 IP/域名（如在单客户端详情页，同步刷新曲线与明细）">↻ 刷新</button>
            <button type="button" class="xm-btn sm" id="xm-open-web" title="在新标签页打开完整监控面板">↗ 独立面板</button>
            <button type="button" class="xm-btn sm" id="xm-close">✕ 关闭</button>
          </div>
        </div>
        <div class="xm-tabs" id="xm-main-tabs">
          <button type="button" class="xm-tab active" data-tab="overview">📊 总览 & 设流量</button>
          <button type="button" class="xm-tab" data-tab="detail">📈 单客户端监控</button>
          <button type="button" class="xm-tab" data-tab="settings">⚙ 监控连接设置</button>
        </div>
        <div class="xm-body" id="xm-body"></div>
      </div>
    `;
    document.body.appendChild(backdrop);

    const editBackdrop = document.createElement('div');
    editBackdrop.id = 'xm-edit-backdrop';
    editBackdrop.innerHTML = `
      <div id="xm-edit-modal" role="dialog" aria-modal="true">
        <div class="xm-header">
          <div id="xm-edit-title" style="font-weight:700;font-size:14px">设已用流量</div>
          <button type="button" class="xm-btn sm" id="xm-edit-close">✕</button>
        </div>
        <div class="xm-body">
          <div id="xm-edit-meta" style="font-size:12px;color:var(--xm-muted);margin-bottom:10px"></div>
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
          <div id="xm-edit-preview" style="font-size:12px;padding:8px 10px;border-radius:8px;border:1px dashed var(--xm-border);margin-bottom:8px"></div>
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
    const themeToggleBtn = document.getElementById('xm-theme-toggle');

    const uiState = {
      tab: 'overview',
      search: '',
      group: '',
      qf: 'all',
      sortKey: 'lifetimeTotal',
      sortDir: 'desc',
      statusText: '准备就绪',
      detailEmail: '',
      detailTab: 'traffic',
      speedDate: '',
      speedRange: 'day',
      showActiveIpPanel: false,
      ipQuery: '',
      domScope: 'date',
      domHideIp: false,
      domOutbound: '',
      domTag: '',
      domQuery: '',
      editMode: 'total',
      editingRow: null,
    };

    function syncThemeClass() {
      const dark = resolveIsDark();
      modal.classList.toggle('dark', dark);
      editModal.classList.toggle('dark', dark);
      themeToggleBtn.textContent = dark ? '☀ 亮色' : '🌙 暗色';
    }

    themeToggleBtn.onclick = () => {
      const next = resolveIsDark() ? 'light' : 'dark';
      storeSet(KEY_THEME, next);
      syncThemeClass();
    };

    function setTab(tab) {
      uiState.tab = tab;
      modal.querySelectorAll('#xm-main-tabs .xm-tab').forEach((t) => {
        t.classList.toggle('active', t.dataset.tab === tab);
      });
      renderActiveTab();
    }

    function setRefreshBtnBusy(busy) {
      const btn = document.getElementById('xm-refresh-all');
      if (!btn) return;
      btn.disabled = busy;
      btn.textContent = busy ? '↻ 刷新中...' : '↻ 刷新';
    }

    async function loadOverviewData(forceNativeHistory = false) {
      if (controller) controller.abort();
      controller = new AbortController();
      const { signal } = controller;
      const base = getBasePrefix();
      const hasMonitorCfg = Boolean(getMonitorCfg().url);
      isLoadingOverview = true;
      setRefreshBtnBusy(true);
      monitorFetchError = '';
      panelFetchWarning = '';
      uiState.statusText = '正在拉取客户端列表与监控汇总...';
      if (uiState.tab === 'overview') renderOverviewTab();

      try {
        const panelPromise = panelFetchJson(`${base}/panel/api/clients/list`, signal)
          .then((data) => ({ ok: true, data }))
          .catch((err) => ({ ok: false, err }));

        const monitorPromise = hasMonitorCfg
          ? monitorGet('/api/clients/batch-summary')
              .then((data) => ({ ok: true, data }))
              .catch((err) => ({ ok: false, err }))
          : Promise.resolve({ ok: false, unconfigured: true });

        const [panelRes, monRes] = await Promise.all([panelPromise, monitorPromise]);

        if (signal.aborted) return;

        // If 3x-ui panel session failed (e.g. expired cookie / SPA redirect), fall back to xui-monitor /api/overview
        // so read-only data remains 100% accurate without forcing a full browser reload.
        if (!panelRes.ok) {
          if (panelRes.err?.name === 'AbortError') return;
          if (hasMonitorCfg) {
            try {
              const ov = await monitorGet('/api/overview');
              if (signal.aborted) return;
              const ovClients = Array.isArray(ov?.clients) ? ov.clients : [];
              hasValidMonitorSummary = true;
              batchActiveUniqueIps = Number(ov?.activeIps || 0);
              batchActiveWindowSec = Number(ov?.activeWindowSeconds || 180);
              batchActiveIpList = Array.isArray(ov?.activeIpList) ? ov.activeIpList : [];
              batchSummary = {};
              rows = ovClients.map((c) => {
                const curUp = Number(c.currentUp || 0);
                const curDown = Number(c.currentDown || 0);
                const lifeUp = Number(c.totalUp || 0);
                const lifeDown = Number(c.totalDown || 0);
                const todayUp = Number(c.todayUp || 0);
                const todayDown = Number(c.todayDown || 0);
                batchSummary[c.email] = {
                  email: c.email,
                  online: Boolean(c.online),
                  todayUp,
                  todayDown,
                  totalUp: lifeUp,
                  totalDown: lifeDown,
                  dailyLimitBytes: Number(c.dailyLimitBytes || 0),
                  dailyLimitSource: c.dailyLimitSource || '',
                  pausedByDailyQuota: Boolean(c.pausedByDailyQuota),
                  pausedDate: c.pausedDate || '',
                  activeIpCount: Number(c.activeIpCount || 0),
                  ipCount: Number(c.ipCount || 0),
                  domainCount: Number(c.domainCount || 0),
                };
                return {
                  email: c.email || '',
                  group: c.group || '',
                  enable: c.enabled ? 1 : 0,
                  limit: Number(c.quotaTotal || 0),
                  currentUp: curUp,
                  currentDown: curDown,
                  currentTotal: curUp + curDown,
                  lifetimeUp: lifeUp,
                  lifetimeDown: lifeDown,
                  lifetimeTotal: lifeUp + lifeDown,
                  windowCount: 0,
                  todayTotal: todayUp + todayDown,
                  dailyLimitBytes: Number(c.dailyLimitBytes || 0),
                  dailyLimitSource: c.dailyLimitSource || '',
                  pausedByDailyQuota: Boolean(c.pausedByDailyQuota),
                  activeIpCount: Number(c.activeIpCount || 0),
                  ipCount: Number(c.ipCount || 0),
                  domainCount: Number(c.domainCount || 0),
                  online: Boolean(c.online),
                  hasMonitor: true,
                  error: '',
                };
              });
              lastLoadedAt = Date.now();
              panelFetchWarning = `3x-ui 面板会话受限（${panelRes.err?.message || '请刷新网页重新登录以使用设流量'}），当前已自动使用 xui-monitor 后端实测数据`;
              uiState.statusText = `已加载 ${rows.length} 个客户端（来自 xui-monitor 后端 · ${new Date(lastLoadedAt).toLocaleTimeString()}）`;
              if (uiState.tab === 'overview') renderOverviewTab();
              return;
            } catch (ovErr) {
              monitorFetchError = ovErr?.message || 'xui-monitor 查询失败';
            }
          }
          throw panelRes.err || new Error('3x-ui 面板请求失败');
        }

        const clients = panelRes.data;
        if (monRes.ok && monRes.data && monRes.data.clients) {
          batchSummary = monRes.data.clients;
          hasValidMonitorSummary = true;
          batchActiveUniqueIps = Number(monRes.data.activeUniqueIps || 0);
          batchActiveWindowSec = Number(monRes.data.activeWindowSeconds || 180);
          batchActiveIpList = Array.isArray(monRes.data.activeIpList) ? monRes.data.activeIpList : [];
        } else {
          hasValidMonitorSummary = false;
          batchSummary = {};
          batchActiveUniqueIps = 0;
          batchActiveIpList = [];
          if (hasMonitorCfg && !monRes.unconfigured) {
            monitorFetchError = monRes.err?.message || 'xui-monitor 接口返回异常';
          }
        }

        if (!Array.isArray(clients) || !clients.length) {
          rows = [];
          lastLoadedAt = Date.now();
          uiState.statusText = '当前面板暂无客户端';
          if (uiState.tab === 'overview') renderOverviewTab();
          return;
        }

        const needNativeFetch = forceNativeHistory || !hasMonitorCfg;

        if (!needNativeFetch) {
          rows = clients.map((c) => {
            const curUp = c?.traffic?.up || 0;
            const curDown = c?.traffic?.down || 0;
            const mon = hasValidMonitorSummary ? (batchSummary[c.email] || null) : null;
            const lifeUp = mon ? Math.max(curUp, mon.totalUp || 0) : curUp;
            const lifeDown = mon ? Math.max(curDown, mon.totalDown || 0) : curDown;
            return {
              email: c.email || '',
              group: c.group || '',
              enable: c.enable ? 1 : 0,
              limit: c.totalGB || 0,
              currentUp: curUp,
              currentDown: curDown,
              currentTotal: curUp + curDown,
              lifetimeUp: lifeUp,
              lifetimeDown: lifeDown,
              lifetimeTotal: lifeUp + lifeDown,
              windowCount: 0,
              todayTotal: mon ? ((mon.todayUp || 0) + (mon.todayDown || 0)) : null,
              dailyLimitBytes: mon ? Number(mon.dailyLimitBytes || 0) : 0,
              dailyLimitSource: mon ? (mon.dailyLimitSource || '') : '',
              pausedByDailyQuota: mon ? Boolean(mon.pausedByDailyQuota) : false,
              activeIpCount: mon ? (mon.activeIpCount || 0) : null,
              ipCount: mon ? (mon.ipCount || 0) : null,
              domainCount: mon ? (mon.domainCount || 0) : null,
              online: mon ? Boolean(mon.online) : false,
              hasMonitor: Boolean(mon),
              error: '',
            };
          });
          lastLoadedAt = Date.now();
          uiState.statusText = hasValidMonitorSummary
            ? `已加载 ${rows.length} 个客户端（实时融合 xui-monitor · ${new Date(lastLoadedAt).toLocaleTimeString()}）`
            : `已加载 ${rows.length} 个客户端基础状态（⚠ 监控服务未连上，今日/IP/域名暂不可用，绝不伪造零值）`;
          if (uiState.tab === 'overview') renderOverviewTab();
          return;
        }

        let done = 0;
        const total = clients.length;
        uiState.statusText = `正在并发获取 usageHistory: 0 / ${total}`;
        if (uiState.tab === 'overview') renderOverviewTab();

        rows = await runPool(clients, CONCURRENCY, async (c) => {
          const curUp = c?.traffic?.up || 0;
          const curDown = c?.traffic?.down || 0;
          const mon = hasValidMonitorSummary ? (batchSummary[c.email] || null) : null;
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
            todayTotal: mon ? ((mon.todayUp || 0) + (mon.todayDown || 0)) : null,
            dailyLimitBytes: mon ? Number(mon.dailyLimitBytes || 0) : 0,
            dailyLimitSource: mon ? (mon.dailyLimitSource || '') : '',
            pausedByDailyQuota: mon ? Boolean(mon.pausedByDailyQuota) : false,
            activeIpCount: mon ? (mon.activeIpCount || 0) : null,
            ipCount: mon ? (mon.ipCount || 0) : null,
            domainCount: mon ? (mon.domainCount || 0) : null,
            online: mon ? Boolean(mon.online) : false,
            hasMonitor: Boolean(mon),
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

        lastLoadedAt = Date.now();
        uiState.statusText = `已加载 ${rows.length} 个客户端${hasValidMonitorSummary ? '（已同步 3x-ui 原生归档 + xui-monitor）' : '（未配置监控服务 URL，仅显示面板历史）'} · ${new Date(lastLoadedAt).toLocaleTimeString()}`;
        if (uiState.tab === 'overview') renderOverviewTab();
      } catch (err) {
        if (err?.name === 'AbortError') return;
        uiState.statusText = '加载失败: ' + (err?.message || err);
        if (uiState.tab === 'overview') renderOverviewTab();
      } finally {
        isLoadingOverview = false;
        setRefreshBtnBusy(false);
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
          if (uiState.qf === 'activeMultiIp' && (r.activeIpCount || 0) < 2) return false;
          if (uiState.qf === 'multiIp' && (r.ipCount || 0) < 2) return false;
          if (uiState.qf === 'pausedDaily' && !r.pausedByDailyQuota) return false;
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
      const groups = [...new Set(rows.map((r) => r.group).filter(Boolean))];
      const existingDyn = document.getElementById('xm-ov-dynamic');
      const existingProg = document.getElementById('xm-ov-progress');
      const existingGroupSel = document.getElementById('xm-group');
      if (existingDyn && existingProg && existingGroupSel) {
        existingProg.textContent = uiState.statusText;
        existingGroupSel.innerHTML = `<option value="">全部分组</option>${groups.map((g) => `<option value="${esc(g)}" ${uiState.group === g ? 'selected' : ''}>${esc(g)}</option>`).join('')}`;
        renderOverviewDynamic();
        return;
      }

      bodyEl.innerHTML = `
        <div style="font-size:12px;color:var(--xm-muted);margin-bottom:8px" id="xm-ov-progress">${esc(uiState.statusText)}</div>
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
              <option value="activeIpCount:desc" ${uiState.sortKey === 'activeIpCount' ? 'selected' : ''}>按当前在用 IP ↓</option>
              <option value="ipCount:desc" ${uiState.sortKey === 'ipCount' ? 'selected' : ''}>按历史 IP 数 ↓</option>
              <option value="email:asc" ${uiState.sortKey === 'email' ? 'selected' : ''}>按名称 A-Z</option>
            </select>
            <button type="button" class="xm-btn sm" id="xm-sync-native" title="强制逐个向 3x-ui 拉取原生 usageHistory 跨周期历史归档（较慢；正常已配置 xui-monitor 时无需点击）">🔄 同步原生归档</button>
          </div>
        </div>
        <div id="xm-ov-dynamic"></div>
      `;

      document.getElementById('xm-search').oninput = (e) => { uiState.search = e.target.value; renderOverviewDynamic(); };
      document.getElementById('xm-group').onchange = (e) => { uiState.group = e.target.value; renderOverviewDynamic(); };
      document.getElementById('xm-sort').onchange = (e) => {
        const [k, d] = e.target.value.split(':');
        uiState.sortKey = k;
        uiState.sortDir = d;
        renderOverviewDynamic();
      };
      document.getElementById('xm-sync-native').onclick = () => void loadOverviewData(true);
      renderOverviewDynamic();
    }

    function renderOverviewDynamic() {
      const container = document.getElementById('xm-ov-dynamic');
      if (!container) return;
      const aliases = getAliases();
      const list = getFilteredRows();
      const sumLife = list.reduce((s, r) => s + r.lifetimeTotal, 0);
      const sumCur = list.reduce((s, r) => s + r.currentTotal, 0);
      const sumToday = list.reduce((s, r) => s + (r.todayTotal || 0), 0);
      const winMin = Math.max(1, Math.round((batchActiveWindowSec || 180) / 60));
      const todayLabel = hasValidMonitorSummary ? fmtBytes(sumToday) : '—';

      container.innerHTML = `
        ${monitorFetchError ? `
          <div style="padding:9px 12px;border-radius:9px;border:1px solid rgba(239,68,68,0.45);background:rgba(239,68,68,0.12);color:#ef4444;font-size:12.5px;margin-bottom:10px;display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap">
            <span>⚠ xui-monitor 连接异常（${esc(monitorFetchError)}），为保证准确性，今日流量/IP/域名显示为 —，请检查监控配置或点击重试</span>
            <button type="button" class="xm-btn sm" id="xm-retry-mon">↻ 重试</button>
          </div>
        ` : ''}
        ${panelFetchWarning ? `
          <div style="padding:9px 12px;border-radius:9px;border:1px solid rgba(245,158,11,0.45);background:rgba(245,158,11,0.12);color:#d97706;font-size:12.5px;margin-bottom:10px;display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap">
            <span>ℹ ${esc(panelFetchWarning)}</span>
            <button type="button" class="xm-btn sm" onclick="location.reload()">刷新网页重登</button>
          </div>
        ` : ''}
        <div class="xm-summary">
          <div class="xm-kpi"><div class="xm-kpi-label">筛选客户端</div><div class="xm-kpi-val">${list.length} / ${rows.length}</div></div>
          <div class="xm-kpi"><div class="xm-kpi-label">历史累计合计</div><div class="xm-kpi-val">${fmtBytes(sumLife)}</div></div>
          <div class="xm-kpi"><div class="xm-kpi-label">今日流量合计</div><div class="xm-kpi-val">${todayLabel}</div></div>
          <div class="xm-kpi clickable" id="xm-kpi-active-ips" title="点击查看当前节点同时在用 IP 分布">
            <div class="xm-kpi-label">当前同时使用 IP (近 ${winMin} 分)</div>
            <div class="xm-kpi-val" style="color:${hasValidMonitorSummary && batchActiveUniqueIps > 0 ? '#10b981' : 'var(--xm-text)'}">
              ${hasValidMonitorSummary ? batchActiveUniqueIps : '—'} <span style="font-size:12px;font-weight:500;color:var(--xm-muted)">${uiState.showActiveIpPanel ? '▾ 收起' : '▸ 明细'}</span>
            </div>
          </div>
        </div>

        ${uiState.showActiveIpPanel ? `
          <div class="xm-active-panel">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap">
              <div style="font-size:12.5px;font-weight:700;display:flex;align-items:center;gap:6px">
                <span class="xm-dot ${batchActiveIpList.length ? 'on' : 'off'}"></span>
                <span>当前节点同时在用 IP (${batchActiveIpList.length} 个独立 IP)</span>
              </div>
              <button type="button" class="xm-btn sm" id="xm-close-active-panel">✕ 收起</button>
            </div>
            ${batchActiveIpList.length ? `
              <div class="xm-active-grid">
                ${batchActiveIpList.map((item) => {
                  const cleanIp = normalizeIP(item.ip);
                  const cached = geoCache[cleanIp];
                  const emails = Array.isArray(item.emails) ? item.emails : [];
                  return `
                    <div class="xm-ip-card active-ip">
                      <div class="xm-ip-top">
                        <div class="xm-ip-addr-wrap">
                          <span class="xm-dot on"></span>
                          <span class="xm-ip-addr" data-copy="${esc(cleanIp)}">${esc(cleanIp)}</span>
                        </div>
                        ${cached
                          ? `<span class="xm-tag" style="white-space:normal">📍 ${esc(cached)}</span>`
                          : `<button type="button" class="xm-btn sm" data-geo-ip="${esc(cleanIp)}">🔍 归属地</button>`}
                      </div>
                      <div style="display:flex;flex-wrap:wrap;gap:5px">
                        ${emails.map((em) => `<button type="button" class="xm-pill" data-open-detail="${esc(em)}" data-detail-tab="ips" style="font-size:11px;padding:2px 8px">${esc(em)}</button>`).join('')}
                      </div>
                      <div class="xm-ip-meta"><span>最近活跃: <b>${fmtTime(item.lastSeen)}</b></span></div>
                    </div>
                  `;
                }).join('')}
              </div>
            ` : `<div style="font-size:12px;color:var(--xm-muted);margin-top:6px">当前暂无活跃连接 IP（近 ${winMin} 分钟内无活动）</div>`}
          </div>
        ` : ''}

        <div class="xm-pills">
          <button type="button" class="xm-pill ${uiState.qf === 'all' ? 'active' : ''}" data-qf="all">全部</button>
          <button type="button" class="xm-pill ${uiState.qf === 'today' ? 'active' : ''}" data-qf="today">仅今日活跃</button>
          <button type="button" class="xm-pill ${uiState.qf === 'activeMultiIp' ? 'active' : ''}" data-qf="activeMultiIp">当前多 IP (≥2)</button>
          <button type="button" class="xm-pill ${uiState.qf === 'quota80' ? 'active' : ''}" data-qf="quota80">配额 ≥ 80%</button>
          <button type="button" class="xm-pill ${uiState.qf === 'pausedDaily' ? 'active' : ''}" data-qf="pausedDaily">日限已暂停</button>
          <button type="button" class="xm-pill ${uiState.qf === 'multiIp' ? 'active' : ''}" data-qf="multiIp">历史多 IP (≥2)</button>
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
                <th>今日 / 日限</th>
                <th>IP (当前/历史) · 域名</th>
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
                  <td>${r.pausedByDailyQuota ? '<span class="xm-tag off">日限暂停</span>' : (r.enable ? '<span class="xm-tag ok">启用</span>' : '<span class="xm-tag off">停用</span>')}</td>
                  <td class="xm-num">
                    <div><b>${fmtBytes(r.lifetimeTotal)}</b></div>
                    <div style="font-size:11px;color:var(--xm-muted)">↑${fmtBytes(r.lifetimeUp)} ↓${fmtBytes(r.lifetimeDown)}</div>
                  </td>
                  <td class="xm-num">${fmtBytes(r.currentTotal)} / ${r.limit > 0 ? fmtBytes(r.limit) : '∞'}</td>
                  <td class="xm-num">${r.hasMonitor ? (r.dailyLimitBytes > 0 ? `${fmtBytes(r.todayTotal)} / ${fmtBytes(r.dailyLimitBytes)}` : fmtBytes(r.todayTotal)) : '—'}</td>
                  <td class="xm-num">
                    ${r.hasMonitor
                      ? `<span class="xm-tag ${r.activeIpCount >= 2 ? 'warn' : r.activeIpCount > 0 ? 'ok' : ''}">${r.activeIpCount || 0}</span>/${r.ipCount} IP · ${r.domainCount} 域`
                      : '—'}
                  </td>
                  <td style="white-space:nowrap">
                    <button type="button" class="xm-btn sm" data-edit-email="${esc(r.email)}" ${panelFetchWarning ? 'disabled title="面板会话过期，请刷新网页重登后再改流量"' : ''}>⚙ 设流量</button>
                    <button type="button" class="xm-btn sm" data-alias-email="${esc(r.email)}" title="设置本地备注(仅保存在当前浏览器)">🏷 备注</button>
                    <button type="button" class="xm-btn sm primary" data-open-detail="${esc(r.email)}">📈 监控</button>
                  </td>
                </tr>
              `).join('') : '<tr><td colspan="8" style="text-align:center;padding:20px;color:var(--xm-muted)">暂无数据</td></tr>'}
            </tbody>
          </table>
        </div>

        <div class="xm-cards">
          ${list.map((r) => `
            <div class="xm-card">
              <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;margin-bottom:6px">
                <div><strong>${esc(r.email)}</strong> ${aliases[r.email] ? `<span class="xm-tag">${esc(aliases[r.email])}</span>` : ''} ${r.pausedByDailyQuota ? '<span class="xm-tag off">日限暂停</span>' : ''}</div>
                <div style="display:flex;gap:5px;flex-wrap:wrap">
                  <button type="button" class="xm-btn sm" data-edit-email="${esc(r.email)}" ${panelFetchWarning ? 'disabled' : ''}>⚙ 设流量</button>
                  <button type="button" class="xm-btn sm" data-alias-email="${esc(r.email)}">🏷 备注</button>
                  <button type="button" class="xm-btn sm primary" data-open-detail="${esc(r.email)}">📈 监控</button>
                </div>
              </div>
              <div style="display:grid;grid-template-columns:1fr 1fr;gap:4px 8px;font-size:12px">
                <div>历史: <b>${fmtBytes(r.lifetimeTotal)}</b></div>
                <div>今日: <b>${r.hasMonitor ? (r.dailyLimitBytes > 0 ? `${fmtBytes(r.todayTotal)} / ${fmtBytes(r.dailyLimitBytes)}` : fmtBytes(r.todayTotal)) : '—'}</b></div>
                <div>当前: ${fmtBytes(r.currentTotal)} / ${r.limit > 0 ? fmtBytes(r.limit) : '∞'}</div>
                <div>行为: ${r.hasMonitor ? `<span class="xm-tag ${r.activeIpCount >= 2 ? 'warn' : r.activeIpCount > 0 ? 'ok' : ''}">${r.activeIpCount || 0} 在用</span> / ${r.ipCount} IP · ${r.domainCount} 域` : '—'}</div>
              </div>
            </div>
          `).join('')}
        </div>
      `;

      const retryMonBtn = document.getElementById('xm-retry-mon');
      if (retryMonBtn) retryMonBtn.onclick = () => void loadOverviewData();

      const kpiActive = document.getElementById('xm-kpi-active-ips');
      if (kpiActive) kpiActive.onclick = () => { uiState.showActiveIpPanel = !uiState.showActiveIpPanel; renderOverviewDynamic(); };
      const closeActive = document.getElementById('xm-close-active-panel');
      if (closeActive) closeActive.onclick = () => { uiState.showActiveIpPanel = false; renderOverviewDynamic(); };
      container.querySelectorAll('[data-qf]').forEach((b) => {
        b.onclick = () => { uiState.qf = b.dataset.qf; renderOverviewDynamic(); };
      });
    }

    async function renderDetailTab() {
      const { url } = getMonitorCfg();
      if (!url) {
        bodyEl.innerHTML = `
          <div style="padding:20px;border:1px dashed var(--xm-border);border-radius:10px">
            <h3 style="margin:0 0 8px">尚未配置 xui-monitor 服务地址</h3>
            <p style="font-size:13px;color:var(--xm-muted);margin:0 0 12px">配置监控服务地址和访问密码后，即可在这里查看单个客户端的 24 小时速率曲线、历史连接 IP（支持归属地反查）和访问域名记录。</p>
            <button type="button" class="xm-btn primary" id="xm-go-settings">前往「⚙ 监控连接设置」</button>
          </div>
        `;
        document.getElementById('xm-go-settings').onclick = () => setTab('settings');
        return;
      }

      if (!uiState.detailEmail && rows.length) uiState.detailEmail = rows[0].email;
      const email = uiState.detailEmail;
      if (!email) {
        bodyEl.innerHTML = '<div style="padding:20px;color:var(--xm-muted)">请先在「总览 & 设流量」中选择要查看监控详情的客户端。</div>';
        return;
      }

      bodyEl.innerHTML = '<div style="padding:18px;color:var(--xm-muted)">正在从 xui-monitor 加载监控数据...</div>';
      try {
        const detail = await monitorGet(`/api/client?email=${encodeURIComponent(email)}`);
        const tot = (detail.totalUp || 0) + (detail.totalDown || 0);
        const ips = Array.isArray(detail.ips) ? detail.ips : [];
        const activeIps = Array.isArray(detail.activeIps) ? detail.activeIps : ips.filter((i) => i.isActive);
        const activeWinMin = Math.max(1, Math.round((detail.activeWindowSeconds || 180) / 60));
        const daily = Array.isArray(detail.daily) ? detail.daily : [];
        const todayDate = daily[0]?.date || new Date().toISOString().slice(0, 10);

        bodyEl.innerHTML = `
          <div class="xm-toolbar">
            <div>
              <strong style="font-size:15px">${esc(detail.email)}</strong>
              <span class="xm-tag ${detail.online ? 'ok' : ''}">${detail.online ? '在线' : '离线'}</span>
              <span style="font-size:12px;color:var(--xm-muted);margin-left:6px">总计 ${fmtBytes(tot)} · 当前 ${activeIps.length} 在用 / ${ips.length} 历史 IP</span>
            </div>
            <div class="xm-pills" style="margin:0">
              <button type="button" class="xm-pill ${uiState.detailTab === 'traffic' ? 'active' : ''}" data-dtab="traffic">速率 & 每日</button>
              <button type="button" class="xm-pill ${uiState.detailTab === 'ips' ? 'active' : ''}" data-dtab="ips">连接 IP (${activeIps.length}/${ips.length})</button>
              <button type="button" class="xm-pill ${uiState.detailTab === 'domains' ? 'active' : ''}" data-dtab="domains">访问域名</button>
            </div>
          </div>
          <div id="xm-detail-inner"></div>
        `;
        bodyEl.querySelectorAll('[data-dtab]').forEach((b) => {
          b.onclick = () => { uiState.detailTab = b.dataset.dtab; renderDetailTab(); };
        });

        const inner = document.getElementById('xm-detail-inner');
        const speedDates = daily.map((d) => d.date);
        if (!speedDates.includes(todayDate)) speedDates.unshift(todayDate);
        if (!uiState.speedDate || !speedDates.includes(uiState.speedDate)) {
          uiState.speedDate = speedDates[0] || todayDate;
        }

        if (uiState.detailTab === 'traffic') {
          const selDate = uiState.speedDate;
          let lastSpeedPayload = null;
          inner.innerHTML = `
            <div style="display:flex;flex-wrap:wrap;justify-content:space-between;align-items:center;gap:8px;margin-bottom:8px">
              <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                <strong style="font-size:13px">速率曲线</strong>
                <button type="button" class="xm-btn sm" id="xm-sp-prev" title="前一天">◀</button>
                <select id="xm-sp-date" class="xm-select">
                  ${speedDates.map((dt) => `<option value="${esc(dt)}" ${dt === selDate ? 'selected' : ''}>${esc(dt)}</option>`).join('')}
                </select>
                <button type="button" class="xm-btn sm" id="xm-sp-next" title="后一天">▶</button>
                <button type="button" class="xm-pill ${uiState.speedRange === 'day' ? 'active' : ''}" data-xm-srange="day">全天 24h</button>
                <button type="button" class="xm-pill ${uiState.speedRange === 'active' ? 'active' : ''}" data-xm-srange="active">活跃区间</button>
              </div>
              <div id="xm-sp-peak" class="xm-num" style="font-size:12px;color:var(--xm-muted)">加载速率...</div>
            </div>
            <div class="xm-speed-wrap">
              <canvas id="xm-speed-canvas"></canvas>
              <div class="xm-speed-crosshair" id="xm-speed-crosshair"></div>
              <div class="xm-speed-tip" id="xm-speed-tip"></div>
            </div>
            <div style="font-size:12px;color:var(--xm-muted);margin:6px 0">点击下方日期行可切换查看该天的 24 小时速率曲线：</div>
            <div class="xm-table-wrap">
              <table class="xm-table">
                <thead><tr><th>日期</th><th>上传</th><th>下载</th><th>合计</th><th>峰值 ↑ / ↓</th></tr></thead>
                <tbody>
                  ${daily.length ? daily.map((d) => `
                    <tr data-xm-speed-date="${esc(d.date)}" style="cursor:pointer;${d.date === selDate ? 'background:rgba(56,189,248,0.12);' : ''}">
                      <td class="xm-num">${esc(d.date)}</td>
                      <td class="xm-num">${fmtBytes(d.up)}</td>
                      <td class="xm-num">${fmtBytes(d.down)}</td>
                      <td class="xm-num"><b>${fmtBytes((d.up || 0) + (d.down || 0))}</b></td>
                      <td class="xm-num" style="font-size:11.5px;color:var(--xm-muted)">${(d.peakUpBps || d.peakDownBps) ? `↑${fmtSpeed(d.peakUpBps)} · ↓${fmtSpeed(d.peakDownBps)}` : '-'}</td>
                    </tr>
                  `).join('') : '<tr><td colspan="5" style="text-align:center;color:var(--xm-muted)">暂无每日记录</td></tr>'}
                </tbody>
              </table>
            </div>
          `;
          const loadSpeedForDate = async (dt) => {
            uiState.speedDate = dt;
            const selEl = document.getElementById('xm-sp-date');
            if (selEl) selEl.value = dt;
            inner.querySelectorAll('[data-xm-speed-date]').forEach((tr) => {
              tr.style.background = tr.dataset.xmSpeedDate === dt ? 'rgba(56,189,248,0.12)' : '';
            });
            const speed = await monitorGet(`/api/client/speed?email=${encodeURIComponent(email)}&date=${encodeURIComponent(dt)}&bucket=60`);
            lastSpeedPayload = speed;
            const pk = document.getElementById('xm-sp-peak');
            if (pk) pk.textContent = `当日 ↑${fmtBytes(speed.dayUp)} / ↓${fmtBytes(speed.dayDown)} · 峰值 ↑${fmtSpeed(speed.peakUpBps)} / ↓${fmtSpeed(speed.peakDownBps)}`;
            drawMiniSpeed(document.getElementById('xm-speed-canvas'), speed);
          };
          document.getElementById('xm-sp-date').onchange = (e) => void loadSpeedForDate(e.target.value);
          document.getElementById('xm-sp-prev').onclick = () => {
            const idx = speedDates.indexOf(uiState.speedDate);
            if (idx >= 0 && idx + 1 < speedDates.length) void loadSpeedForDate(speedDates[idx + 1]);
          };
          document.getElementById('xm-sp-next').onclick = () => {
            const idx = speedDates.indexOf(uiState.speedDate);
            if (idx > 0) void loadSpeedForDate(speedDates[idx - 1]);
          };
          inner.querySelectorAll('[data-xm-srange]').forEach((btn) => {
            btn.onclick = () => {
              uiState.speedRange = btn.dataset.xmSrange;
              inner.querySelectorAll('[data-xm-srange]').forEach((b) => b.classList.toggle('active', b === btn));
              if (lastSpeedPayload) drawMiniSpeed(document.getElementById('xm-speed-canvas'), lastSpeedPayload);
            };
          });
          inner.querySelectorAll('[data-xm-speed-date]').forEach((tr) => {
            tr.onclick = () => void loadSpeedForDate(tr.dataset.xmSpeedDate);
          });
          await loadSpeedForDate(selDate);
        } else if (uiState.detailTab === 'ips') {
          const renderIpCard = (ip, forceActive) => {
            const cleanIp = normalizeIP(ip.ip);
            const cached = geoCache[cleanIp];
            const isAct = Boolean(ip.isActive || forceActive);
            return `
              <div class="xm-ip-card ${isAct ? 'active-ip' : ''}">
                <div class="xm-ip-top">
                  <div class="xm-ip-addr-wrap">
                    <span class="xm-dot ${isAct ? 'on' : 'off'}"></span>
                    <span class="xm-ip-addr" data-copy="${esc(cleanIp)}" title="点击复制 IP">${esc(cleanIp)}</span>
                    ${isAct ? '<span class="xm-tag ok">当前使用</span>' : ''}
                  </div>
                  <div>
                    ${cached
                      ? `<span class="xm-tag" style="white-space:normal">📍 ${esc(cached)}</span>`
                      : `<button type="button" class="xm-btn sm" data-geo-ip="${esc(cleanIp)}">🔍 查归属地</button>`}
                  </div>
                </div>
                <div class="xm-ip-meta">
                  <span>检测 <b>${ip.hits || 0}</b> 次</span>
                  <span>近似 ↑ <b>${fmtBytes(ip.approxUp)}</b> · ↓ <b>${fmtBytes(ip.approxDown)}</b></span>
                  <span>最近活跃: <b>${fmtTime(ip.lastSeen)}</b></span>
                  <span>首次: ${fmtTime(ip.firstSeen)}</span>
                </div>
              </div>
            `;
          };

          const renderHistIps = (filterQ = '') => {
            const q = filterQ.trim().toLowerCase();
            const filtered = q ? ips.filter((i) => {
              const clean = normalizeIP(i.ip).toLowerCase();
              const geo = (geoCache[normalizeIP(i.ip)] || '').toLowerCase();
              return clean.includes(q) || geo.includes(q);
            }) : ips;
            const box = document.getElementById('xm-ip-history-list');
            if (!box) return;
            box.innerHTML = filtered.length
              ? filtered.map((ip) => renderIpCard(ip, false)).join('')
              : '<div style="padding:14px;text-align:center;color:var(--xm-muted);border:1px dashed var(--xm-border);border-radius:10px">暂无匹配的历史 IP</div>';
          };

          inner.innerHTML = `
            <div class="xm-ip-section">
              <div class="xm-ip-head">
                <div class="xm-ip-title">
                  <span class="xm-dot ${activeIps.length ? 'on' : 'off'}"></span>
                  <span>当前使用 IP (${activeIps.length})</span>
                  <span style="font-size:11.5px;font-weight:400;color:var(--xm-muted)">近 ${activeWinMin} 分钟活跃</span>
                  ${activeIps.length >= 2 ? `<span class="xm-tag warn">${activeIps.length} 个 IP 同时使用</span>` : ''}
                </div>
              </div>
              <div class="xm-ip-list">
                ${activeIps.length
                  ? activeIps.map((ip) => renderIpCard(ip, true)).join('')
                  : `<div style="padding:10px 12px;border:1px dashed var(--xm-border);border-radius:10px;font-size:12px;color:var(--xm-muted)">当前暂无活跃连接 IP（近 ${activeWinMin} 分钟内无活动）</div>`}
              </div>
            </div>

            <div class="xm-ip-section">
              <div class="xm-ip-head">
                <div class="xm-ip-title"><span>🕘 历史连接 IP (${ips.length})</span></div>
                <div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center">
                  ${ips.length > 4 ? `<input id="xm-ip-q" class="xm-input" placeholder="筛选 IP / 归属地..." value="${esc(uiState.ipQuery)}" style="min-width:150px;padding:4px 8px;font-size:12px">` : ''}
                  ${ips.length ? '<button type="button" class="xm-btn sm" id="xm-batch-geo">🌐 批量查归属地</button>' : ''}
                </div>
              </div>
              <div style="font-size:11.5px;color:var(--xm-muted);margin-bottom:8px">点击 IP 可复制（IPv6 已自动去除方括号）；点击「查归属地」按需查询公开地理位置。</div>
              <div class="xm-ip-list" id="xm-ip-history-list"></div>
            </div>
          `;
          renderHistIps(uiState.ipQuery);
          const ipFilterInput = document.getElementById('xm-ip-q');
          if (ipFilterInput) {
            ipFilterInput.oninput = (e) => {
              uiState.ipQuery = e.target.value;
              renderHistIps(uiState.ipQuery);
            };
          }
          const batchGeoBtn = document.getElementById('xm-batch-geo');
          if (batchGeoBtn) {
            batchGeoBtn.onclick = async () => {
              const btns = Array.from(inner.querySelectorAll('[data-geo-ip]')).slice(0, 20);
              if (!btns.length) return;
              batchGeoBtn.disabled = true;
              batchGeoBtn.textContent = `查询中 (0/${btns.length})...`;
              let done = 0;
              for (const btn of btns) {
                const ip = btn.dataset.geoIp;
                try {
                  const loc = await lookupGeoIP(ip);
                  inner.querySelectorAll(`[data-geo-ip="${CSS.escape(ip)}"]`).forEach((b) => {
                    b.replaceWith(Object.assign(document.createElement('span'), {
                      className: 'xm-tag',
                      style: 'white-space:normal',
                      textContent: '📍 ' + loc,
                    }));
                  });
                } catch {
                  btn.textContent = '重试';
                }
                done++;
                batchGeoBtn.textContent = `查询中 (${done}/${btns.length})...`;
              }
              batchGeoBtn.textContent = '✓ 已查询';
            };
          }
        } else if (uiState.detailTab === 'domains') {
          inner.innerHTML = `
            <div class="xm-toolbar" style="margin-bottom:6px">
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
            <div class="xm-pills" id="xm-dom-tags"></div>
            <div id="xm-dom-list" style="color:var(--xm-muted)">加载域名记录...</div>
          `;
          const loadDom = async () => {
            const qs = new URLSearchParams({
              email,
              date: uiState.domScope === 'all' ? 'all' : todayDate,
              limit: '300',
            });
            if (uiState.domQuery) qs.set('q', uiState.domQuery);
            if (uiState.domOutbound) qs.set('outbound', uiState.domOutbound);
            if (uiState.domTag) qs.set('tag', uiState.domTag);
            if (uiState.domHideIp) qs.set('hideIp', '1');
            const res = await monitorGet('/api/client/domains?' + qs.toString());
            const doms = res.domains || [];
            const tagCounts = res.tagCounts || {};
            const tagsBox = document.getElementById('xm-dom-tags');
            if (tagsBox) {
              const pills = [`<button type="button" class="xm-pill ${uiState.domTag === '' ? 'active' : ''}" data-xm-tag="">全部标签</button>`];
              CORE_TAG_ORDER.forEach((t) => {
                const cnt = Number(tagCounts[t] || 0);
                if (cnt > 0 || uiState.domTag === t) {
                  const m = TAG_META[t] || { label: t };
                  pills.push(`<button type="button" class="xm-pill ${uiState.domTag === t ? 'active' : ''}" data-xm-tag="${esc(t)}">${esc(m.label)} (${cnt})</button>`);
                }
              });
              tagsBox.innerHTML = pills.join('');
              tagsBox.querySelectorAll('[data-xm-tag]').forEach((b) => {
                b.onclick = () => { uiState.domTag = b.dataset.xmTag; void loadDom(); };
              });
            }
            const maxHits = doms.reduce((m, r) => Math.max(m, r.hits || 0), 1);
            document.getElementById('xm-dom-list').innerHTML = doms.length ? `
              <div style="font-size:12px;color:var(--xm-muted);margin-bottom:6px">显示 ${doms.length} / 共 ${res.total || doms.length} 条独立目标（点击域名可复制）</div>
              <div class="xm-dom-list">
                ${doms.map((d) => {
                  const pct = Math.max(4, Math.round(((d.hits || 0) / maxHits) * 100));
                  const firstShort = fmtTime(d.firstSeen).slice(5, 16);
                  const lastShort = fmtTime(d.lastSeen).slice(5, 19);
                  return `
                    <div class="xm-dom-row">
                      <div class="xm-dom-top">
                        <span class="xm-dom-domain" data-copy="${esc(d.domain)}" title="点击复制: ${esc(d.domain)}">${esc(d.domain)}</span>
                        <div class="xm-dom-right">
                          <span class="xm-tag ${d.outbound === 'blocked' ? 'off' : ''}">${esc(d.outbound)}</span>
                          <span class="xm-num" style="font-weight:700">${d.hits} 次</span>
                        </div>
                      </div>
                      <div class="xm-dom-meta">
                        <div class="xm-dom-tags">
                          <div class="xm-hit-bar"><div class="xm-hit-bar-fill" style="width:${pct}%"></div></div>
                          ${renderTagBadges(d.tags, d.proto) || '<span style="font-size:11px;color:var(--xm-muted)">未分类</span>'}
                        </div>
                        <div class="xm-dom-times" title="首次 ${fmtTime(d.firstSeen)} / 最近 ${fmtTime(d.lastSeen)}">首 ${firstShort} · 近 ${lastShort}</div>
                      </div>
                    </div>
                  `;
                }).join('')}
              </div>
            ` : '<div style="padding:16px;text-align:center;color:var(--xm-muted);border:1px dashed var(--xm-border);border-radius:10px">暂无域名记录</div>';
          };
          document.getElementById('xm-d-date').onclick = () => { uiState.domScope = 'date'; renderDetailTab(); };
          document.getElementById('xm-d-all').onclick = () => { uiState.domScope = 'all'; renderDetailTab(); };
          document.getElementById('xm-d-hideip').onchange = (e) => { uiState.domHideIp = e.target.checked; void loadDom(); };
          document.getElementById('xm-d-out').onchange = (e) => { uiState.domOutbound = e.target.value; void loadDom(); };
          document.getElementById('xm-d-go').onclick = () => { uiState.domQuery = document.getElementById('xm-d-q').value.trim(); void loadDom(); };
          document.getElementById('xm-d-q').onkeydown = (e) => {
            if (e.key === 'Enter') { uiState.domQuery = e.target.value.trim(); void loadDom(); }
          };
          await loadDom();
        }
      } catch (err) {
        bodyEl.innerHTML = `<div style="padding:16px;color:#ef4444">读取监控失败：${esc(err.message)}</div>`;
      }
    }

    function expandMiniSpeedGaps(points, stepSec) {
      if (!points || points.length < 2) return points || [];
      const out = [];
      for (let i = 0; i < points.length; i++) {
        const cur = points[i];
        if (i > 0) {
          const prev = points[i - 1];
          const gap = cur.t - prev.t;
          if (gap > stepSec * 1.5) {
            out.push({ t: prev.t + stepSec, upBps: 0, downBps: 0 });
            if (gap > stepSec * 2.5) {
              out.push({ t: cur.t - stepSec, upBps: 0, downBps: 0 });
            }
          }
        }
        out.push(cur);
      }
      return out;
    }

    function fmtMiniRulerTime(ts, dayStart) {
      if (dayStart > 0) {
        const sec = Math.max(0, Math.round(ts - dayStart));
        const h = Math.floor(sec / 3600);
        const m = Math.floor((sec % 3600) / 60);
        return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
      }
      const dt = new Date(ts * 1000);
      return `${String(dt.getHours()).padStart(2, '0')}:${String(dt.getMinutes()).padStart(2, '0')}`;
    }

    function drawMiniSpeed(canvas, speedPayload) {
      if (!canvas) return;
      const points = Array.isArray(speedPayload?.points) ? speedPayload.points : (Array.isArray(speedPayload) ? speedPayload : []);
      const stepSec = Number(speedPayload?.bucketSeconds) || 60;
      const dayStart = Number(speedPayload?.dayStart) || 0;
      const dayEnd = Number(speedPayload?.dayEnd) || 0;
      const crossEl = document.getElementById('xm-speed-crosshair');
      const tipEl = document.getElementById('xm-speed-tip');
      if (crossEl) crossEl.style.display = 'none';
      if (tipEl) tipEl.style.display = 'none';

      const rect = canvas.parentElement.getBoundingClientRect();
      const dpr = window.devicePixelRatio || 1;
      const w = Math.max(280, Math.floor(rect.width));
      const h = 210;
      canvas.width = w * dpr;
      canvas.height = h * dpr;
      const ctx = canvas.getContext('2d');
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.clearRect(0, 0, w, h);
      if (!points.length) {
        ctx.fillStyle = '#94a3b8';
        ctx.font = '13px sans-serif';
        ctx.fillText('当日暂无采样速率数据', 12, 90);
        return;
      }
      const plotPoints = expandMiniSpeedGaps(points, stepSec);
      const padL = 62, padR = 14, padT = 12, padB = 26;
      const plotW = w - padL - padR, plotH = h - padT - padB;
      const maxY = Math.max(1024, ...plotPoints.map((p) => Math.max(p.upBps || 0, p.downBps || 0)));

      let t0, t1;
      if (uiState.speedRange === 'day' && dayStart > 0 && dayEnd > dayStart) {
        t0 = dayStart;
        t1 = dayEnd;
      } else {
        const firstT = plotPoints[0].t;
        const lastT = plotPoints[plotPoints.length - 1].t;
        const anchor = dayStart > 0 ? dayStart : Math.floor(firstT / 86400) * 86400;
        t0 = anchor + Math.floor((firstT - 900 - anchor) / 1800) * 1800;
        t1 = anchor + Math.ceil((lastT + 900 - anchor) / 1800) * 1800;
        if (dayStart > 0) t0 = Math.max(dayStart, t0);
        if (dayEnd > dayStart) t1 = Math.min(dayEnd, t1);
        if (t1 - t0 < 3600) t1 = t0 + 3600;
      }
      const span = Math.max(stepSec, t1 - t0);
      const xOf = (t) => padL + ((t - t0) / span) * plotW;
      const yOf = (v) => padT + plotH - (v / maxY) * plotH;

      ctx.strokeStyle = 'rgba(148,163,184,0.22)';
      ctx.fillStyle = '#94a3b8';
      ctx.font = '11px monospace';
      for (let i = 0; i <= 2; i++) {
        const y = padT + (plotH * i) / 2;
        ctx.beginPath(); ctx.moveTo(padL, y); ctx.lineTo(w - padR, y); ctx.stroke();
        ctx.fillText(fmtSpeed(maxY * (1 - i / 2)), 4, y + 4);
      }

      // Time ruler: 30m minor ticks + 1h major vertical gridlines + aligned HH:MM labels
      const anchorOrigin = dayStart > 0 ? dayStart : (Math.floor(t0 / 3600) * 3600);
      const minorPx = (1800 / span) * plotW;
      const majorPx = (3600 / span) * plotW;
      if (minorPx >= 6) {
        ctx.save();
        ctx.strokeStyle = 'rgba(148,163,184,0.35)';
        ctx.lineWidth = 1;
        const firstMinor = anchorOrigin + Math.ceil((t0 - anchorOrigin) / 1800) * 1800;
        for (let ts = firstMinor; ts <= t1; ts += 1800) {
          if (((ts - anchorOrigin) % 3600) === 0) continue;
          const x = xOf(ts);
          ctx.beginPath(); ctx.moveTo(x, padT + plotH); ctx.lineTo(x, padT + plotH + 4); ctx.stroke();
          if (minorPx >= 14) {
            ctx.save();
            ctx.strokeStyle = 'rgba(148,163,184,0.12)';
            ctx.setLineDash([2, 4]);
            ctx.beginPath(); ctx.moveTo(x, padT); ctx.lineTo(x, padT + plotH); ctx.stroke();
            ctx.restore();
          }
        }
        ctx.restore();
      }
      if (majorPx >= 12) {
        ctx.save();
        const firstHour = anchorOrigin + Math.ceil((t0 - anchorOrigin) / 3600) * 3600;
        for (let ts = firstHour; ts <= t1; ts += 3600) {
          const x = xOf(ts);
          ctx.save();
          ctx.strokeStyle = 'rgba(148,163,184,0.25)';
          ctx.setLineDash([3, 3]);
          ctx.beginPath(); ctx.moveTo(x, padT); ctx.lineTo(x, padT + plotH); ctx.stroke();
          ctx.restore();
          ctx.strokeStyle = 'rgba(148,163,184,0.45)';
          ctx.beginPath(); ctx.moveTo(x, padT + plotH); ctx.lineTo(x, padT + plotH + 7); ctx.stroke();
        }
        ctx.restore();
      }

      const labelSteps = [1800, 3600, 7200, 10800, 14400, 21600];
      let labelStep = 21600;
      for (const s of labelSteps) {
        if ((s / span) * plotW >= 42) {
          labelStep = s;
          break;
        }
      }
      ctx.fillStyle = '#94a3b8';
      ctx.font = '10px monospace';
      const firstLbl = anchorOrigin + Math.ceil((t0 - anchorOrigin) / labelStep) * labelStep;
      for (let ts = firstLbl; ts <= t1; ts += labelStep) {
        const lbl = fmtMiniRulerTime(ts, dayStart);
        const x = xOf(ts);
        const tw = ctx.measureText(lbl).width;
        const drawX = Math.min(w - padR - tw, Math.max(padL, x - tw / 2));
        ctx.fillText(lbl, drawX, h - 6);
      }

      const linePoints = plotPoints.slice();
      if (linePoints[0].t - stepSec >= t0) {
        linePoints.unshift({ t: linePoints[0].t - stepSec, upBps: 0, downBps: 0 });
      }
      if (linePoints[linePoints.length - 1].t + stepSec <= t1) {
        linePoints.push({ t: linePoints[linePoints.length - 1].t + stepSec, upBps: 0, downBps: 0 });
      }

      const line = (key, color, fillAlpha) => {
        ctx.beginPath();
        linePoints.forEach((p, idx) => {
          const x = Math.min(w - padR, Math.max(padL, xOf(p.t)));
          const y = yOf(p[key] || 0);
          if (idx === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
        });
        ctx.strokeStyle = color; ctx.lineWidth = 1.8; ctx.stroke();
        ctx.lineTo(Math.min(w - padR, Math.max(padL, xOf(linePoints[linePoints.length - 1].t))), padT + plotH);
        ctx.lineTo(Math.min(w - padR, Math.max(padL, xOf(linePoints[0].t))), padT + plotH);
        ctx.closePath();
        ctx.fillStyle = fillAlpha;
        ctx.fill();
      };
      line('downBps', '#38bdf8', 'rgba(56, 189, 248, 0.14)');
      line('upBps', '#34d399', 'rgba(52, 211, 153, 0.10)');

      const showTip = (clientX, clientY) => {
        const r = canvas.getBoundingClientRect();
        const mx = clientX - r.left;
        if (mx < padL || mx > w - padR) {
          if (crossEl) crossEl.style.display = 'none';
          if (tipEl) tipEl.style.display = 'none';
          return;
        }
        const ratio = (mx - padL) / plotW;
        const targetT = t0 + ratio * span;
        let best = null, bestD = Infinity;
        for (const p of plotPoints) {
          const dist = Math.abs(p.t - targetT);
          if (dist < bestD) { bestD = dist; best = p; }
        }
        const nearSample = best && bestD <= Math.max(stepSec * 1.5, span / 80);
        const displayT = nearSample ? best.t : Math.round(targetT / stepSec) * stepSec;
        const upVal = nearSample ? best.upBps : 0;
        const downVal = nearSample ? best.downBps : 0;
        const cx = Math.min(w - padR, Math.max(padL, xOf(displayT)));
        if (crossEl) {
          crossEl.style.display = 'block';
          crossEl.style.left = cx + 'px';
        }
        if (tipEl) {
          tipEl.style.display = 'block';
          tipEl.innerHTML = `<div><b>${fmtMiniRulerTime(displayT, dayStart)}</b></div><div style="color:#34d399">↑ ${fmtSpeed(upVal)}</div><div style="color:#38bdf8">↓ ${fmtSpeed(downVal)}</div>`;
          const tipLeft = cx + 10 + 110 > w ? Math.max(padL, cx - 115) : cx + 10;
          tipEl.style.left = tipLeft + 'px';
          tipEl.style.top = Math.max(6, Math.min(h - 70, clientY - r.top - 22)) + 'px';
        }
      };
      canvas.onmousemove = (ev) => showTip(ev.clientX, ev.clientY);
      canvas.onmouseleave = () => {
        if (crossEl) crossEl.style.display = 'none';
        if (tipEl) tipEl.style.display = 'none';
      };
      canvas.ontouchstart = (ev) => {
        if (ev.touches && ev.touches[0]) showTip(ev.touches[0].clientX, ev.touches[0].clientY);
      };
      canvas.ontouchmove = (ev) => {
        if (ev.touches && ev.touches[0]) showTip(ev.touches[0].clientX, ev.touches[0].clientY);
      };
      canvas.ontouchend = () => {
        setTimeout(() => {
          if (crossEl) crossEl.style.display = 'none';
          if (tipEl) tipEl.style.display = 'none';
        }, 1200);
      };
    }

    function renderSettingsTab() {
      const cfg = getMonitorCfg();
      bodyEl.innerHTML = `
        <div style="max-width:640px">
          <h3 style="margin:0 0 8px;font-size:15px">连接外部 xui-monitor 服务</h3>
          <p style="font-size:12.5px;color:var(--xm-muted);margin:0 0 14px;line-height:1.6">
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
          void loadOverviewData();
        } catch (err) {
          st.innerHTML = `<span style="color:#ef4444">✗ 连接失败：${esc(err.message)}</span>`;
        }
      };
    }

    // ---- Edit Traffic Modal Logic ----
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
      renderActiveTab();
      if (!isLoadingOverview && (!rows.length || !lastLoadedAt || (Date.now() - lastLoadedAt > 15000))) {
        void loadOverviewData();
      }
    };
    document.getElementById('xm-close').onclick = () => backdrop.classList.remove('open');
    backdrop.onclick = (e) => { if (e.target === backdrop) backdrop.classList.remove('open'); };
    document.getElementById('xm-refresh-all').onclick = async () => {
      if (uiState.tab === 'detail') {
        await Promise.all([loadOverviewData(), renderDetailTab()]);
      } else {
        await loadOverviewData();
      }
    };

    document.getElementById('xm-open-web').onclick = () => {
      const { url } = getMonitorCfg();
      if (!url) {
        showToast('请先配置 xui-monitor 服务地址');
        setTab('settings');
        return;
      }
      window.open(url + '/', '_blank', 'noopener');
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

    document.addEventListener('click', async (e) => {
      const openDet = e.target.closest('[data-open-detail]');
      if (openDet) {
        uiState.detailEmail = openDet.dataset.openDetail;
        if (openDet.dataset.detailTab) uiState.detailTab = openDet.dataset.detailTab;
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
          const loc = await lookupGeoIP(ip);
          document.querySelectorAll(`#xm-modal [data-geo-ip="${CSS.escape(ip)}"]`).forEach((b) => {
            b.replaceWith(Object.assign(document.createElement('span'), {
              className: 'xm-tag',
              style: 'white-space:normal',
              textContent: '📍 ' + loc,
            }));
          });
        } catch (err) {
          geoBtn.disabled = false;
          geoBtn.textContent = err?.message || '查询失败';
        }
        return;
      }
      const copyEl = e.target.closest('[data-copy]');
      if (copyEl) {
        copyText(copyEl.dataset.copy);
      }
    });
  }

  buildUI();
})();
