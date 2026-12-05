// ==UserScript==
// @name         3x-ui Monitor 面板增强
// @namespace    https://github.com/mhsanaei/3x-ui
// @version      1.0.0
// @description  在 3x-ui 客户端页面展示当日流量、历史总流量、24h 网速曲线、历史 IP 与访问域名（适配手机端）
// @match        https://*/*/panel/*
// @match        http://*/*/panel/*
// @grant        GM_getValue
// @grant        GM_setValue
// @grant        GM_xmlhttpRequest
// @connect      *
// ==/UserScript==

(function () {
  'use strict';

  const KEY_URL = 'xui_monitor_url';
  const KEY_TOKEN = 'xui_monitor_token';

  const getUrl = () => (GM_getValue(KEY_URL, '') || '').replace(/\/+$/, '');
  const getToken = () => GM_getValue(KEY_TOKEN, '');

  function fmtBytes(b) {
    b = Number(b || 0);
    if (b < 1024) return b + ' B';
    const u = ['KB', 'MB', 'GB', 'TB', 'PB'];
    let i = -1;
    do { b /= 1024; i++; } while (b >= 1024 && i < u.length - 1);
    return b.toFixed(b >= 100 ? 1 : 2) + ' ' + u[i];
  }

  function fmtBps(bps) {
    bps = Number(bps || 0);
    if (bps < 1000) return bps.toFixed(0) + ' bps';
    if (bps < 1e6) return (bps / 1e3).toFixed(1) + ' Kbps';
    return (bps / 1e6).toFixed(2) + ' Mbps';
  }

  function fmtTime(sec) {
    if (!sec) return '-';
    const d = new Date(sec > 1e12 ? sec : sec * 1000);
    const p = (n) => String(n).padStart(2, '0');
    return `${d.getMonth() + 1}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
  }

  function todayStr() {
    const d = new Date();
    const p = (n) => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`;
  }

  function requestJSON(path) {
    const base = getUrl();
    const token = getToken();
    return new Promise((resolve, reject) => {
      GM_xmlhttpRequest({
        method: 'GET',
        url: base + path,
        headers: token ? { Authorization: 'Bearer ' + token } : {},
        onload: (res) => {
          if (res.status === 401) {
            reject(new Error('认证失败，请点击右下角「监控设置」填写正确密码'));
            return;
          }
          if (res.status < 200 || res.status >= 300) {
            reject(new Error('HTTP ' + res.status));
            return;
          }
          try {
            resolve(JSON.parse(res.responseText));
          } catch (e) {
            reject(e);
          }
        },
        onerror: () => reject(new Error('无法连接监控服务')),
      });
    });
  }

  const style = document.createElement('style');
  style.textContent = `
    .xm-fab {
      position: fixed; right: 14px; bottom: 16px; z-index: 9999;
      background: #0284c7; color: #fff; border: none; border-radius: 999px;
      padding: 9px 14px; font-size: 13px; font-weight: 600;
      box-shadow: 0 4px 14px rgba(0,0,0,.35); cursor: pointer;
    }
    .xm-chip {
      display: inline-flex; flex-wrap: wrap; gap: 6px; align-items: center;
      margin-top: 4px; padding: 3px 8px; border-radius: 6px;
      background: rgba(2, 132, 199, 0.14); border: 1px solid rgba(56, 189, 248, 0.35);
      font-size: 11px; color: #38bdf8; cursor: pointer;
    }
    .xm-modal-mask {
      position: fixed; inset: 0; background: rgba(0,0,0,0.65); z-index: 10000;
      display: flex; align-items: center; justify-content: center; padding: 10px;
    }
    .xm-modal {
      width: 100%; max-width: 780px; max-height: 90vh; overflow-y: auto;
      background: #111827; color: #e2e8f0; border: 1px solid #263244;
      border-radius: 12px; padding: 14px; font-size: 13px;
    }
    .xm-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 10px; }
    .xm-btn { background: #1e293b; color: #e2e8f0; border: 1px solid #334155; border-radius: 7px; padding: 6px 10px; cursor: pointer; }
    .xm-btn.pri { background: #0284c7; border-color: #0284c7; color: #fff; }
    .xm-table { width: 100%; border-collapse: collapse; font-size: 12px; margin-top: 8px; }
    .xm-table th, .xm-table td { padding: 6px 8px; border-bottom: 1px solid #263244; text-align: left; }
    .xm-canvas { width: 100%; height: 180px; background: #0b1120; border-radius: 8px; display: block; margin-top: 8px; }
  `;
  document.head.appendChild(style);

  const fab = document.createElement('button');
  fab.className = 'xm-fab';
  fab.textContent = '📊 监控设置';
  fab.onclick = openConfigModal;
  document.body.appendChild(fab);

  function openConfigModal() {
    const suggested = getUrl() || (window.location.origin + '/your_monitor_path');
    const mask = document.createElement('div');
    mask.className = 'xm-modal-mask';
    mask.innerHTML = `
      <div class="xm-modal" style="max-width:420px;">
        <div class="xm-head"><strong>xui-monitor 设置</strong><button class="xm-btn" id="xmClose">关闭</button></div>
        <div style="margin-bottom:8px;">
          <div style="margin-bottom:4px;color:#94a3b8;">监控服务反代地址（不含末尾斜杠）</div>
          <input id="xmUrl" style="width:100%;padding:8px;background:#1e293b;color:#fff;border:1px solid #334155;border-radius:6px;" value="${suggested}" />
        </div>
        <div style="margin-bottom:12px;">
          <div style="margin-bottom:4px;color:#94a3b8;">访问密码（MONITOR_PASSWORD）</div>
          <input id="xmTok" type="password" style="width:100%;padding:8px;background:#1e293b;color:#fff;border:1px solid #334155;border-radius:6px;" value="${getToken()}" />
        </div>
        <div style="display:flex;gap:8px;justify-content:flex-end;">
          <button class="xm-btn" id="xmOpenPage">打开完整看板</button>
          <button class="xm-btn pri" id="xmSave">保存并刷新</button>
        </div>
      </div>`;
    document.body.appendChild(mask);
    mask.querySelector('#xmClose').onclick = () => mask.remove();
    mask.querySelector('#xmOpenPage').onclick = () => {
      const u = mask.querySelector('#xmUrl').value.trim().replace(/\/+$/, '');
      if (u) window.open(u + '/', '_blank');
    };
    mask.querySelector('#xmSave').onclick = () => {
      GM_setValue(KEY_URL, mask.querySelector('#xmUrl').value.trim().replace(/\/+$/, ''));
      GM_setValue(KEY_TOKEN, mask.querySelector('#xmTok').value.trim());
      mask.remove();
      summaryCache = null;
      refreshBadges();
    };
  }

  async function openClientModal(email) {
    const mask = document.createElement('div');
    mask.className = 'xm-modal-mask';
    mask.innerHTML = `<div class="xm-modal"><div class="xm-head"><strong>${email} 监控详情</strong><button class="xm-btn" id="xmClose">关闭</button></div><div id="xmBody">加载中...</div></div>`;
    document.body.appendChild(mask);
    mask.querySelector('#xmClose').onclick = () => mask.remove();
    mask.onclick = (e) => { if (e.target === mask) mask.remove(); };

    const body = mask.querySelector('#xmBody');
    try {
      const date = todayStr();
      const [detail, speed, domains] = await Promise.all([
        requestJSON('/api/client?email=' + encodeURIComponent(email)),
        requestJSON(`/api/client/speed?email=${encodeURIComponent(email)}&date=${date}&bucket=300`),
        requestJSON(`/api/client/domains?email=${encodeURIComponent(email)}&date=all&limit=50`),
      ]);
      body.innerHTML = `
        <div style="display:flex;flex-wrap:wrap;gap:10px;margin-bottom:8px;">
          <span>总计: <strong>${fmtBytes(detail.totalUp + detail.totalDown)}</strong></span>
          <span>今日: <strong>${fmtBytes(speed.dayUp + speed.dayDown)}</strong></span>
          <span>峰值: ↑${fmtBps(speed.peakUpBps)} ↓${fmtBps(speed.peakDownBps)}</span>
        </div>
        <canvas class="xm-canvas" id="xmCanvas"></canvas>
        <div style="margin-top:12px;font-weight:700;">历史连接 IP（${detail.ips.length}）</div>
        <div style="overflow-x:auto;">
          <table class="xm-table">
            <thead><tr><th>IP</th><th>首次</th><th>最近</th><th>次数</th><th>近似流量</th></tr></thead>
            <tbody>${detail.ips.slice(0, 30).map((i) => `<tr><td>${i.ip}</td><td>${fmtTime(i.firstSeen)}</td><td>${fmtTime(i.lastSeen)}</td><td>${i.hits}</td><td>${fmtBytes(i.approxUp + i.approxDown)}</td></tr>`).join('') || '<tr><td colspan="5">暂无</td></tr>'}</tbody>
          </table>
        </div>
        <div style="margin-top:12px;font-weight:700;">常访问域名 Top ${domains.domains.length}</div>
        <div style="overflow-x:auto;">
          <table class="xm-table">
            <thead><tr><th>域名</th><th>出站</th><th>次数</th><th>最近</th></tr></thead>
            <tbody>${domains.domains.map((d) => `<tr><td>${d.domain}</td><td>${d.outbound || '-'}</td><td>${d.hits}</td><td>${fmtTime(d.lastSeen)}</td></tr>`).join('') || '<tr><td colspan="4">暂无</td></tr>'}</tbody>
          </table>
        </div>`;

      const canvas = body.querySelector('#xmCanvas');
      const rect = canvas.getBoundingClientRect();
      const dpr = window.devicePixelRatio || 1;
      const w = Math.max(280, Math.floor(rect.width)), h = 180;
      canvas.width = w * dpr; canvas.height = h * dpr;
      const ctx = canvas.getContext('2d');
      ctx.scale(dpr, dpr);
      const pts = speed.points || [];
      if (pts.length > 0) {
        let maxV = Math.max(1024, ...pts.map((p) => Math.max(p.upBps, p.downBps))) * 1.15;
        const plot = (k, col) => {
          ctx.beginPath();
          pts.forEach((p, idx) => {
            const x = 10 + ((w - 20) * idx) / Math.max(1, pts.length - 1);
            const y = h - 18 - (p[k] / maxV) * (h - 30);
            if (idx === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
          });
          ctx.strokeStyle = col; ctx.lineWidth = 1.6; ctx.stroke();
        };
        plot('downBps', '#34d399');
        plot('upBps', '#38bdf8');
      }
    } catch (e) {
      body.innerHTML = `<div style="color:#f87171;">${e.message}</div>`;
    }
  }

  let summaryCache = null;
  let lastFetch = 0;

  async function refreshBadges() {
    if (!getUrl()) return;
    try {
      if (!summaryCache || Date.now() - lastFetch > 15000) {
        summaryCache = await requestJSON('/api/clients/batch-summary?date=' + todayStr());
        lastFetch = Date.now();
      }
      const clients = summaryCache.clients || {};
      const emails = Object.keys(clients).sort((a, b) => b.length - a.length);
      if (!emails.length) return;

      document.querySelectorAll('tbody tr, .ant-card, .client-card').forEach((el) => {
        if (el.dataset.xmDone) return;
        const text = el.textContent || '';
        const matched = emails.find((em) => text.includes(em));
        if (!matched) return;
        const info = clients[matched];
        const target = el.querySelector('td') || el;
        const chip = document.createElement('div');
        chip.className = 'xm-chip';
        chip.textContent = `今日 ${fmtBytes(info.todayUp + info.todayDown)} · 总 ${fmtBytes(info.totalUp + info.totalDown)} · ${info.ipCount} IP · ${info.domainCount} 域名 ▸`;
        chip.onclick = (e) => { e.stopPropagation(); openClientModal(matched); };
        target.appendChild(chip);
        el.dataset.xmDone = '1';
      });
    } catch (_) {}
  }

  let timer = null;
  const obs = new MutationObserver(() => {
    clearTimeout(timer);
    timer = setTimeout(refreshBadges, 500);
  });
  obs.observe(document.body, { childList: true, subtree: true });
  setTimeout(refreshBadges, 1200);
})();
