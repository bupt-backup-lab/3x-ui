# xui-monitor 详细技术文档与升级指南

本文档面向 `xui-monitor`（v2.5.0+）的日常运维、双层流量配额（月包 + 日限）、订阅页分组通知挂件、原理排查与按版本无损升级/回退（全部命令默认以 `root` 身份直接执行）。

---

## 目录

1. [架构与数据流总览](#1-架构与数据流总览)
2. [速率与流量统计原理及准确性](#2-速率与流量统计原理及准确性)
3. [IPv6 规范化与归属地查询](#3-ipv6-规范化与归属地查询)
4. [域名自动识别与标签分类规则](#4-域名自动识别与标签分类规则)
5. [30 天与长期历史数据保留策略](#5-30-天与长期历史数据保留策略)
6. [CPU、内存与磁盘 I/O 开销说明](#6-cpu内存与磁盘-io-开销说明)
7. [后续升级与按版本回退完整指南](#7-后续升级与按版本回退完整指南)
8. [备份与版本回滚](#8-备份与版本回滚)
9. [月 100GB + 日 20GB 双层限额配置指南](#9-月-100gb--日-20gb-双层限额配置指南)
10. [按分组发订阅通知与 Nginx 挂件接入（按需启用）](#10-按分组发订阅通知与-nginx-挂件接入按需启用)

---

## 1. 架构与数据流总览

`xui-monitor` 是一个轻量级 Go 单二进制伴侣进程，与 3x-ui 面板解耦运行：

```text
  3x-ui 面板 REST API                     Xray access.log
 (127.0.0.1 轮询 + 启停)                 (宿主机挂载文件增量读取)
          │                                       │
          ├─ 每 15s: /trafficSnapshot              └─ 每 3s: TailAccessLogChunk (每次 4MB)
          ├─ 每 15s: /clients/onlines + /server/status
          ├─ 每 60s: /server/clientIps
          ├─ 每 60s: /clients/list (分组/subId/备注元数据)
          └─ 达日限 / 次日 00:00: /clients/bulkDisable & bulkEnable
          │                                       │
          ▼                                       ▼
   ┌──────────────────────────────────────────────────────────┐
   │        xui-monitor (Go + modernc.org/sqlite WAL)         │
   │  • 内存状态缓存（跳过未变化行的重复 SQLite 写入）           │
   │  • 每日限额守护（按单人 > 分组 > 全局默认实时裁决）         │
   │  • 分组/全局订阅通知 & /sub-widget.js 公开挂件接口         │
   │  • 嵌入式 Web UI (web/index.html) + JSON API              │
   └──────────────────────────────────────────────────────────┘
          ▲                                       ▲
          │ HTTP/Cookie                           │ GM_xmlhttpRequest / X-Monitor-Token
   独立监控 Web UI                        Violentmonkey 油猴脚本
```

---

## 2. 速率与流量统计原理及准确性

### 2.1 流量统计原理

1. **首次发现客户端（Seed 基线）**：
   - 第一次在 `/panel/api/inbounds/trafficSnapshot` 中看到某客户端时，后端调用 `/panel/api/clients/usageHistory/<email>` 读取历史累计值作为 `client_totals.total_up/down` 基线。
   - **首次轮询不会把历史流量记入当天 `daily_traffic`**，避免刚部署监控就把过去几个月的流量算成“今日流量”。
2. **增量累计与重置识别（`calcCounterDelta`）**：
   - 每 `TRAFFIC_INTERVAL`（默认 `15s`）对比本次与上次原始计数器：
     - `curr >= prev`：`delta = curr - prev`
     - `curr < prev`（例如 3x-ui 重置流量后计数变小）：`delta = curr`
   - 增量同时写入 `client_totals`（全期累计）与按 `TZ` 时区日期聚合的 `daily_traffic`（每日流量）。

### 2.2 速率曲线原理

1. 每次 15s 轮询拿到的字节增量 `delta`，按 `SPEED_BUCKET_SECONDS`（默认 `60s`）对齐写入 `speed_buckets`。即每分钟内的约 4 次 15s 采样会累加到同一个分钟桶中。
2. 查询速率曲线（`GET /api/client/speed`）时，后端按 `bucket_bytes * 8 / 60` 换算成平均比特率，前端展示为 `KB/s` / `MB/s`（字节/秒）。
3. **空窗零值补齐**：图表渲染时会自动识别超过 1.5 倍桶宽度的空白区间并补 `0`，使离线时段回落到基线，不再在两个活跃时段之间拉出误导性斜线。
4. **停机恢复平滑摊平**：如果 `xui-monitor` 停服或重启导致单次轮询跨越多个时间桶（超过 `2 * bucketSeconds`），增量会自动均摊到当天受影响的时间桶中（最多回填 360 个桶），防止恢复瞬间在图表上出现假尖峰。
5. **顶部状态条「实时网速」**：来自 3x-ui `/panel/api/server/status` 的整机网卡实时吞吐，并非单个客户端的速率。

### 2.3 准确性边界与注意事项

- **非常准确的部分**：全期总流量、每日总流量、活跃时段分布直接来源于 Xray 内核的精确字节计数器，无采样丢包问题。
- **存在差异的场景**：
  1. **1 分钟平均 vs 瞬时峰值**：默认 60s 桶反映的是分钟级平均速率；若 3 秒跑满带宽随后空闲 57 秒，峰值会被平均到 `3/60`。如需更细颗粒度，可在 `monitor.env` 设为 `SPEED_BUCKET_SECONDS=15` 或 `30`（存储体积会对应翻倍）。
  2. **人工修改「设流量（`updateTraffic`）」**：若你在 3x-ui 面板人工把某用户当前周期流量从 `1 GB` 改大到 `50 GB`，下一次 15s 轮询会把差额 `+49 GB` 视为新增流量计入当日流量；若人工改小，则会按重置逻辑把新数值计入增量。
  3. **单 IP 近似流量（`approxUp/approxDown`）**：仅在过去 180 秒内该账号**只有 1 个活跃 IP** 时，才将增量归因到该 IP；多台设备同时在线时，只记录连接检测次数，不强行拆算流量。
  4. **与 VPS 服务商网卡账单的差异**：Xray 统计的是代理应用层数据，不包含 TCP/TLS 包头、重传以及被拦截连接消耗的网卡流量，因此 VPS 账单通常会比代理统计高约 5%–15%。

---

## 3. IPv6 规范化与归属地查询

- **入库自动去括号**：3x-ui 历史 IP 接口有时会返回带方括号的 IPv6（如 `[2001:db8::1]`）。`xui-monitor` 在解析和入库时会统一调用 `normalizeClientIP` 去除 `[]` 并通过 `net.ParseIP` 转为标准简写格式。
- **旧库自动合并迁移**：升级后首次启动 `xui-monitor`，`Store.migrate()` 会自动扫描 `client_ip_history` 中所有 `ip LIKE '[%]'` 的旧记录，把它们的检测次数、首次/最近活跃时间和近似流量合并到无括号的标准 IPv6 行中并清理旧行。
- **归属地查询与缓存**：独立 Web UI 与油猴脚本均已配备「🔍 查归属地」按钮（Web UI 额外支持「🌐 批量查归属地」），查询前会二次剥离 `[]` 并将结果缓存在浏览器 `localStorage`（最多保留 300 条），避免重复请求 `ipwho.is`。

---

## 4. 域名自动识别与标签分类规则

`logtail.go` 在解析 Xray `access.log` 时会保留传输协议（`tcp` / `udp` / `unix`），后端在 `tags.go` 中按域名后缀、端口、协议与已知 IP 段自动打标，并在 `GET /api/client/domains?tag=...` 中在 `limit` 截断前完成过滤，保证低频关键域名不会被高命中域名挤掉。

| 标签 ID | 界面展示 | 匹配规则说明 |
| --- | --- | --- |
| `ai` | **AI / GPT** | OpenAI (`openai.com`, `chatgpt.com`, `oaistatic.com`, `oaiusercontent.com`)、Anthropic/Claude、Gemini/AI Studio/CloudCode、Meta AI、沉浸式翻译、Perplexity、xAI/Grok、Cursor、DeepSeek、Copilot、Context7 等 |
| `google` | **Google** | `google.com`、`googleapis.com`、`gstatic.com`、`googlevideo.com`、`youtube.com`、`youtu.be`、`ytimg.com`、`gvt1.com`、`pki.goog`、`1e100.net` 等 |
| `apple` | **Apple** | `apple.com`、`apple.cn`、`icloud.com`、`icloud.com.cn`、`icloud-content.com`、`mzstatic.com`、`itunes.com`、`cdn-apple.com`、`apple-relay.*` 及 Apple `17.0.0.0/8` IP 段 |
| `microsoft` | **微软** | `microsoft.com`、`microsoftonline.com`、`live.com`、`office.com`、`bing.com`、`msn.com`、`windows.com`、`windowsupdate.com`、`azure.com`、`msftconnecttest.com`、`clarity.ms` 等 |
| `dev` | **开发/GitHub** | `github.com`、`githubusercontent.com`、`docker.com`、`npmjs.org`、`pypi.org`、`gitlab.com`、`supabase.co`、`jsdelivr.net`、`unpkg.com`、`sentry.io` 等 |
| `telegram` | **Telegram** | `telegram.org`、`t.me`、`tdesktop.com`、`telegra.ph`、`telesco.pe` 及官方 DC IPv4/IPv6 CIDR 段 |
| `social` | **社交/IM** | WhatsApp、Facebook/Instagram/Threads/Meta、Discord、Twitter/X、TikTok、Signal 等 |
| `cn` | **国内/微信QQ** | `*.cn`（如 `.com.cn`）、腾讯/微信/QQ（`qq.com`、`wechatos.net`）、网易（`163.com`、`126.net`）、百度、B站、阿里云/华为云等（可用于快速排查客户端是否误走全局代理） |
| `mail` | **邮箱** | 常见邮箱协议端口（`110`/`143`/`465`/`587`/`993`/`995`）、`imap.*`/`smtp.*`/`mail.*`、`proton.me`、`exmail.wechatos.net` 等 |
| `udp-punch` | **UDP打洞** | STUN/TURN/WebRTC 端口（`3478`、`5349`、`19302`–`19309` 含 IPv6）、特征域名（`stun.*` / `turn.*` / `ice.*`）、或带显式非标准端口的 `udp:` 流量（自动排除 UDP:443 QUIC 与 DNS/NTP） |
| `dns` | **DNS** | `53`/`853` 端口、常见 DoH 域名（`dns.google`、`cloudflare-dns.com`、`dns.cloudflare.com` 等）及 `1.1.1.1`/`8.8.8.8`/`9.9.9.9` 等公共 DNS IP |
| `blocked` | **已拦截** | `outbound == "blocked"` 的拦截记录 |
| `ip` | **纯IP** | 目标本身为 IPv4/IPv6 地址（未嗅探出域名或直连 IP） |

> 提示：单个目标可同时命中多个标签（例如 `gemini.google.com` 会同时带有 **AI / GPT** 和 **Google**；`udp:stun.l.google.com:19302` 会同时带有 **UDP打洞** 和 **Google**）。

---

## 5. 30 天与长期历史数据保留策略

在 `/etc/xui-monitor/monitor.env` 中通过两个环境变量控制（每 6 小时自动清理一次过期记录并触发 `PRAGMA wal_checkpoint(PASSIVE)`）：

```dotenv
# 速率曲线分钟桶保留天数：
#   0  = 永久保留（默认）
#   30 = 仅保留最近 30 天的每分钟速率曲线，超出自动清理
SPEED_RETENTION_DAYS=30

# 访问域名统计保留天数（0 = 永久保留，默认 0）
DOMAIN_RETENTION_DAYS=0
```

- **每日流量（`daily_traffic`）与历史 IP（`client_ip_history`）永远不会自动删除**，单用户详情页支持查看最近 365 天的每日流量及最近 35 天每天的峰值上下行速率。
- **体积估算（30 天速率）**：如果设为 `SPEED_RETENTION_DAYS=30`，每个全天候活跃客户端最多产生 `1440 × 30 = 43,200` 行速率桶（约 2–3 MB）；普通 10–30 个用户的个人/团队节点，数据库通常长期保持在几 MB ~ 二三十 MB 之间。

---

## 6. CPU、内存与磁盘 I/O 开销说明

v2.3.0 针对后台轮询、日志读取和油猴脚本做了一轮专项优化：

1. **后端进程（Go）**：
   - 常驻内存约 ~13 MB，稳态 CPU < 0.1%（systemd 配置 `MemoryMax=64M`）。
   - **日志分块读取（`TailAccessLogChunk`）**：每次最多读取 **4 MB** 新增日志即聚合落库并更新游标，即使首次接入上百 MB 的历史 `access.log`，内存峰值也保持平稳，不会触发 64 MB 内存上限被 OOM 重启。
   - **内存状态缓存防无效写入**：
     - `client_totals` 与 `client_ip_history` 的最近状态缓存在内存中，每 15s / 60s 轮询时**仅对数值或在线状态真正发生变化的客户端执行 SQLite 写入**，空闲用户零写盘开销。
     - `GetOverview` / `GetBatchSummary` 使用新增的覆盖索引（`idx_domain_stats_email_domain`、`idx_domain_stats_domain`）配合脏标记缓存，避免每次前端刷新都全表扫描 `daily_domain_stats`。
2. **独立 Web UI（`web/index.html`）**：
   - 切到浏览器后台标签页时自动暂停 15s 定时刷新，切回前台时立即补刷一次。
3. **油猴脚本（`userscript/xui-monitor.user.js` v2.5.0）**：
   - **请求风暴消除**：连接了 `xui-monitor` 后，打开或刷新面板改为“快速汇总模式”（仅 2 次请求：`/panel/api/clients/list` + `/api/clients/batch-summary`），不再对 3x-ui 面板并发轰炸 N 次 `usageHistory` 请求；如需查看周期归档窗口数，可点击工具栏「🔄 同步原生归档」按需拉取。
   - **数据准确性与无刷新恢复**：
     - 不再静默吞掉 `xui-monitor` 接口异常：若监控接口超时或鉴权失败，顶部会直接红色告警并保留 `—` 占位，**绝不伪造零值**；
     - 当浏览器中 `3x-ui` 面板登录会话过期（返回登录 HTML 或 `401`/`403`）时，自动无缝回退拉取 `xui-monitor` 后端的 `/api/overview` 实测数据（点击弹窗「↻ 刷新」即可工作，不再必须整页 F5 刷新）；
     - 修复了在「单客户端监控」标签页点击顶部「↻ 刷新」不更新详情的问题，以及搜索输入框在自动刷新时失焦的问题。

---

## 7. 后续升级与按版本回退完整指南

升级分为 **服务端（`xui-monitor` 二进制）** 和 **浏览器端（油猴脚本）** 两部分。数据库结构会在新版本启动时**自动无损迁移**，所有配置 `/etc/xui-monitor/monitor.env`、SQLite 数据 `/var/lib/xui-monitor/monitor.db` 和日志 `/var/log/xui-monitor/monitor.log` 都会完整保留。

### 第一步：发布或触发构建（如果你自己改了源码）

仓库已配置 GitHub Actions 自动构建（[`.github/workflows/monitor.yml`](../.github/workflows/monitor.yml)）：
- 推送代码到 `xui-monitor` 分支：自动构建测试并更新 `xui-monitor-latest` Release。
- **推送版本标签（推荐用于生产固定版本升级/回退）**：
  ```bash
  git tag monitor-v2.5.0
  git push origin monitor-v2.5.0
  ```
  Actions 会自动以该标签名创建独立 GitHub Release（并将版本号注入二进制，可通过 `xui-monitor -version` 查看）。

---

### 第二步：升级或切换指定版本（以 `root` 执行）

#### 方式 A：一键脚本无损升级 / 切换指定版本（最推荐）

```bash
# 1. 升级到最新版本（更新前会自动把旧二进制备份至 /usr/local/bin/xui-monitor.bak）
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | \
  bash -s -- update

# 2. 升级或回退到指定 Release 版本标签（例如 monitor-v2.5.0 或 monitor-v2.4.0）
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | \
  bash -s -- update --tag monitor-v2.5.0
```

*(如果你 Fork 了自己的仓库，请加上 `--repo 你的用户名/仓库名`。)*

#### 方式 B：手动下载指定版本二进制升级 / 回退

```bash
ARCH="amd64"   # ARM64 服务器改为 "arm64"
REPO="bupt-backup-lab/3x-ui"
TAG="monitor-v2.5.0"   # 或 xui-monitor-latest

cp -f /usr/local/bin/xui-monitor /usr/local/bin/xui-monitor.bak 2>/dev/null || true

cd /tmp
curl -fLO "https://github.com/${REPO}/releases/download/${TAG}/xui-monitor-linux-${ARCH}"
curl -fLO "https://github.com/${REPO}/releases/download/${TAG}/SHA256SUMS.txt"
grep " xui-monitor-linux-${ARCH}\$" SHA256SUMS.txt | sha256sum -c -

install -m 0755 "xui-monitor-linux-${ARCH}" /usr/local/bin/xui-monitor
systemctl restart xui-monitor
```

#### 验证升级/版本切换是否成功

```bash
# 1. 直接打印当前二进制版本号
xui-monitor -version

# 2. 查看服务状态与数据库文件大小
bash <(curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh) status

# 3. 查看启动日志
journalctl -u xui-monitor -n 30 --no-pager
```

---

### 第三步：升级暴力猴（Violentmonkey）油猴脚本

服务端升级完后，浏览器里的油猴脚本需要同步更新一次：

1. 打开 Violentmonkey 扩展管理面板 -> 点击 **「+」->「从 URL 安装」**（或编辑旧脚本覆盖粘贴）。
2. 最新脚本地址：
   `https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/userscript/xui-monitor.user.js`
3. 覆盖后，原有的 `xui_monitor_url`、`xui_monitor_token` 和本地备注均保存在扩展存储里，**无需重新配置**。
4. 刷新你的 `3x-ui` 面板网页即可生效。

---

## 8. 备份与版本回滚

建议在大版本升级前做一次热备份（1 秒完成）：

```bash
# 在线热备份 SQLite（不影响运行中的服务）
sqlite3 /var/lib/xui-monitor/monitor.db ".backup '/tmp/monitor-backup-$(date +%F).db'"
cp -f /usr/local/bin/xui-monitor /tmp/xui-monitor.bak
```

如果新版本遇到任何异常需要回退，有两种方式：

```bash
# 方式 1：直接用 install.sh update 自动留下的本地备份秒级回退
systemctl stop xui-monitor
install -m 0755 /usr/local/bin/xui-monitor.bak /usr/local/bin/xui-monitor
systemctl start xui-monitor

# 方式 2：通过 GitHub Release 指定旧版本标签直接回退
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | \
  bash -s -- update --tag monitor-v2.4.0
```

> 说明：新版本 SQLite 迁移仅使用向后兼容的 `CREATE TABLE IF NOT EXISTS` 与 `ALTER TABLE ADD COLUMN`，因此回退二进制通常无需回滚数据库；如确需连数据库一并还原，可在 `systemctl stop xui-monitor` 后用热备份文件覆盖 `/var/lib/xui-monitor/monitor.db`（同时删除旧 `-wal` / `-shm` 文件）再启动。

---

## 9. 月 100GB + 日 20GB 双层限额配置指南

以“**10 人组，每人每月 100GB（20 号重置、用完即停），且每日最多 20GB（超额停用、次日 0 点自动恢复）**”为例：

### 第一步：在原生 `3x-ui` 配置月度基础配额
1. 为这 10 个用户统一设置相同的 **分组（Group）**（例如 `vip10`）。
2. 每个客户端配置：
   - **总流量（`totalGB`）**：`100` GB
   - **流量重置（`trafficReset`）**：`每月（monthly）`
   - **每月重置日（`trafficResetDay`）**：`20`
3. 效果：当月累计达到 `100GB` 时，原生 `3x-ui` 会自动停用该客户端并在每月 20 号 00:00 清零恢复；你随时可以在面板里手动重置流量或手动启停。

### 第二步：在 `xui-monitor` 配置每日 20GB 限额
1. 确认 `/etc/xui-monitor/monitor.env` 中的 `XUI_API_TOKEN` 为 **Admin 权限**的 Token，且 `DAILY_QUOTA_ENABLED=true`、`TZ=Asia/Shanghai`。
2. 打开 `xui-monitor` 独立 Web UI，点击右上角 **「🛡 日限额与公告」** -> **「⏱ 每日流量限额」**：
   - 默认处于**关闭状态**，勾选 **「启用每日限额自动停用 & 次日 00:00 自动恢复」** 并点「保存全局设置」开启；
   - 在 **「2. 按分组批量设置每日限额」** 中选择 `vip10`，填入 `20` GB/天，点击保存；
   - 如需给某位用户单独放宽到 `30` GB 或设为 `0`（明确不限），在 **「3. 单个 / 批量客户端独立覆盖」** 中填写邮箱并保存（也可直接在客户端列表行点击 **「⚙ 日限」** 快捷调整）。
3. **自动执行与安全边界**：
   - 当某用户当日流量 `todayUp + todayDown >= 20GB` 时，`xui-monitor` 调用 `3x-ui` 的 `/panel/api/clients/bulkDisable` 停用该账号，并在本地记录暂停标记；
   - 次日 `00:00:02`（按 `TZ` 时区），`xui-monitor` 仅对昨日因日限额被暂停的账号调用 `/panel/api/clients/bulkEnable` 自动开启：
     - 你手动在 `3x-ui` 里关闭的账号，**不会**被误开启；
     - 当月 `100GB` 也已耗尽的账号，即使调用 `bulkEnable` 也会被原生 `3x-ui` 的 `DepletedClientEmails` 自动拦截，必须等每月 20 号月度重置才会恢复；
     - 当天你在 `xui-monitor` 中把某人的日限额从 `20GB` 调高到 `30GB`（或 `0`）时，会自动立即帮他恢复启用。

---

## 10. 按分组发订阅通知与 Nginx 挂件接入（按需启用）

`xui-monitor` 内置了零侵入订阅页挂件 `/sub-widget.js` 与公开查询接口 `/api/public/sub-info?subId=...`（仅返回该 `subId` 匹配的公告、今日用量与日限状态，不暴露邮箱、IP、访问域名等敏感信息）。

### 1. 编辑通知内容
在 `xui-monitor` Web UI 点击 **「🛡 日限额与公告」** -> **「📢 订阅页通知公告」**：
- 支持 **「按分组发送（支持多选）」**、**「全局所有用户」** 以及 **「指定客户端（支持多选）」**——点击下拉框可直接多选多个分组/客户端（标签右侧点 `×` 取消），也可一次为同组/多人发多条通知；已有通知卡片支持点击 **「复制」** 一键带入内容并重新多选目标批量发布；后台分三色独立展示，同区内支持拖拽排序并同步到前台；
- 填写标题与正文（如：`每月20号0点重置100GB；每日防滥用限额20GB；新增节点/维护通知...`）并保存，同一目标支持发送多条通知。正文中可直接点击编辑器上方的快捷格式栏使用安全 Markdown（`**加粗**`、`*斜体*`、`~~删除线~~`、`` `代码` ``、`## 标题`、`- / 1. 列表`、`> 引用`、`---`、`[文字](https://...)`），同时兼容纯文本单回车换行。

### 2. 随时在 Nginx 中启用 / 撤回（三种接入方案，★ 强烈推荐方案一零暴露反代）
参考模板 [`deploy/nginx-sub-notice.conf.example`](../deploy/nginx-sub-notice.conf.example)：

#### ★ 方案一（强烈推荐 · 隐私零暴露）：由 3x-ui 订阅站 Nginx 内部精确转发
如果你希望 **彻底隐藏 `xui-monitor` 的域名和随机后台路径**（用户按 F12 看 Network 与网页源码时，只能看到订阅站自己的 `/_sub_notice.js` 和 `/_sub_notice_info`），请按本方案配置：

1. 在 `3x-ui` 订阅站的 HTTPS `server { ... }` 块中加入以下两个精确匹配 `location =`（将 `/你的MONITOR_BASE_PATH` 替换为 `monitor.env` 里的 `MONITOR_BASE_PATH`；无前缀则省略）：

```nginx
location = /_sub_notice.js {
    proxy_pass http://127.0.0.1:8090/你的MONITOR_BASE_PATH/sub-widget.js;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
}

location = /_sub_notice_info {
    proxy_pass http://127.0.0.1:8090/你的MONITOR_BASE_PATH/api/public/sub-info;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
}
```

2. 在反代 `3x-ui` 订阅页面路径的 `location` 块中加入以下 3 行：

```nginx
proxy_set_header Accept-Encoding "";
sub_filter '</head>' '<script defer src="/_sub_notice.js" data-api="/_sub_notice_info"></script></head>';
sub_filter_once on;
```

> 即使 `xui-monitor` 与 `3x-ui` 不在同一台 VPS，也只需将上述 `127.0.0.1:8090` 改成内网 IP 或后台域名并加 `proxy_ssl_server_name on;`，用户浏览器侧依然零暴露。

#### 方案二（备选 · 同域名子路径直连，注意会暴露监控子路径）
```nginx
proxy_set_header Accept-Encoding "";
sub_filter '</head>' '<script defer src="/your_secret_monitor_path/sub-widget.js" data-api="/your_secret_monitor_path/api/public/sub-info"></script></head>';
sub_filter_once on;
```

#### 方案三（备选 · 独立域名跨站直连，注意！F12/源码会直接暴露监控域名与路径）
```nginx
proxy_set_header Accept-Encoding "";
sub_filter '</head>' '<script defer src="https://xui-monitor.example.com/sub-widget.js" data-api="https://xui-monitor.example.com/api/public/sub-info"></script></head>';
sub_filter_once on;
```

执行 `nginx -t && nginx -s reload` 后，该分组用户在浏览器打开订阅页面即可看到：
- 分组通知 / 全局公告卡片；
- 今日已用流量 / 日限额进度条（如 `12.40 GB / 20.00 GB`）；
- 若因日限额被暂停，顶部会出现醒目的红色提示“**今日流量已达单日上限，已自动暂停，明日 00:00 自动恢复**”。

日后如果不想展示了，只需注释掉 Nginx 里那 4 行并 `nginx -t && systemctl reload nginx` 即可无痕撤回。
