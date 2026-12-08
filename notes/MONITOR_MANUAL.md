# xui-monitor 核心版本文档、更新日志与完整使用指南

> 本文档统一汇总 `xui-monitor` 的功能原理、部署与运维方式，以及仅保留的核心稳定版本：**v2.5.9**、**v2.6.0** 与 **v2.8.0** 的完整演进与使用说明。后续所有新版本发布、新增能力与参数变更均直接在本文件中持续追加维护。

---

## 目录

1. [版本更新日志（v2.5.9 / v2.6.0 / v2.8.0）](#1-版本更新日志v259--v260--v280)
2. [系统架构与双账本核心原理](#2-系统架构与双账本核心原理)
3. [核心功能使用说明（倍率 / 日限额 / 订阅防刷 / 公告）](#3-核心功能使用说明倍率--日限额--订阅防刷--公告)
4. [网页端与油猴脚本各按钮口径对照](#4-网页端与油猴脚本各按钮口径对照)
5. [前置配置（3x-ui Token 与 Xray 日志）](#5-前置配置3x-ui-token-与-xray-日志)
6. [安装、按版本升级/回退、日志与卸载](#6-安装按版本升级回退日志与卸载)
7. [Nginx 反向代理、零暴露订阅挂件与防刷限流完整模板](#7-nginx-反向代理零暴露订阅挂件与防刷限流完整模板)
8. [性能开销、数据保留与测速差异说明](#8-性能开销数据保留与测速差异说明)
9. [方案对比、技术边界与选型建议（vs 魔改 3x-ui / 商业机场面板）](#9-方案对比技术边界与选型建议vs-魔改-3x-ui--商业机场面板)
10. [订阅防高频访问上线实战：实施、Cloudflare CDN 排查与验收清单](#10-订阅防高频访问上线实战实施cloudflare-cdn-排查与验收清单)

---

## 1. 版本更新日志（v2.5.9 / v2.6.0 / v2.8.0）

> 约定：每次发布新版本，请在本节顶部新增一节 `### vX.Y.Z`，写明 Release Tag、核心改动、数据库/配置兼容说明与使用注意事项。（已清理早期的 `v2.7.x` 过渡测试版本，生产仅保留 `v2.5.9`、`v2.6.0` 与整合完善的 `v2.8.0`。）

### v2.8.0（Tag：`monitor-v2.8.0`）— 当前完整生产版（日限额 + 动态倍率 + 防刷 + 三步 UI）
在 `v2.6.0` 基础上完整整合 **动态流量倍率**、**日限额联动**、**订阅防高频访问** 与 **桌面/移动端重构界面**：
- **1. 动态流量倍率（`1.0x ~ 5.0x`）与双账本严格隔离**：
  - 新增 `multiplier.go`、`traffic_multiplier_rules` 与 `traffic_multiplier_state` 表；
  - 优先级：**单个客户端（填 `1.0` 可明确豁免分组） > 分组 > 全局默认（`1` = 不影响其他人）**；
  - 支持 **周期门槛（GB）** 与 **单日门槛（GB）**，达到任一门槛后仅对后续新增增量生效，**绝不追溯历史旧流量**；
  - 通过 **回写步长（默认 `5 MB`）+ 空闲收尾（默认 `15 秒`）** 调用 `3x-ui` `/panel/api/clients/updateTraffic/<email>` 平滑补写差额，同一事务同步推进本地 `last_raw_up/down` 防止重复计费；监控首页与账本的「实际」列永远保持 **100% 真实 Xray 流量**；
  - 支持同一 `email` 跨多入站合并去重（`coalesceSnapshotClients`）、`ResetCount` 重置保护及清零后保留全期累计。
- **2. 日限额与流量倍率联动（默认开启，可随时开关）**：
  - `daily_traffic` 新增 `billed_up`、`billed_down` 列（兼容升级自动回填历史行），在增量产出当刻同步记入「真实增量 + 倍率额外差额」；
  - 开启 **「与流量倍率联动」**（`quota_include_multiplier`，默认开启）：例如设 `1 GB/天 + 2x 倍率`，真实跑满 `500 MB` 即折算满 `1.00 GB` 触发停用；且昨日留在「待补」队列的尾差次日写入 `3x-ui` 总配额时**绝不会错算成第二天的日限额**。
- **3. 订阅页「日限额进度展示」默认关闭且不建议开启**：
  - 新增 `quota_show_on_sub` 开关（默认 `false`），放在「⏱ 每日限额 → 第 1 步」并附二次确认；
  - 关闭时 `/api/public/sub-info` 不再向公开订阅页返回今日已用、限额与日限暂停状态，仅渲染 **📢 订阅公告**，不影响后台实际每日限额执行。
- **4. 采样提速与停用优先级优化（压低高带宽满速过冲）**：
  - `TRAFFIC_INTERVAL` 默认周期缩短为 **`5s`**（最低 `5s`）；
  - 采集周期内先执行日限额检查并立刻停用超额账号，再写入倍率差额。
- **5. 订阅页防高频点击 / 防刷 / 防 CC 双层保护**：
  - 后端 `/api/public/sub-info` 新增 `SUB_INFO_COOLDOWN_SECONDS=10`（同一 IP + 同 `subId` 冷却期重复请求返回 `429` + `Retry-After`，且单 IP 窗口内超过 12 个不同 `subId` 直接拦截枚举扫描）；
  - 前端 [web/sub-widget.js](../web/sub-widget.js) 新增 `sessionStorage` 短缓存与 `429` 优雅降级；
  - [deploy/nginx-sub-notice.conf.example](../deploy/nginx-sub-notice.conf.example) 与第 7 节提供 Nginx `limit_req_zone` 硬防刷与脱敏反代完整模板。
- **6. 桌面 / 移动端三步式策略 UI & 详尽提示**：
  - 策略抽屉统一改为 **1（总开关与推荐预设 `5MB/15s`、`10MB/30s`、`25MB/60s`）→ 2（分组/客户端同级切换）→ 3（执行状态与倍率账本队列）**；手机端自适应两行工具栏与全宽表单；
  - 为 Web UI 刷新/自动刷新、油猴脚本（`2.5.1`）刷新/同步按钮以及规则列表「编辑 / 恢复继承」按钮补充完整 `title` 悬浮说明。

### v2.6.0（Tag：`monitor-v2.6.0`）— 订阅公告复制批量发布版（无流量倍率）
- 在 `v2.5.9`（每日限额 + 安全 Markdown 公告）基础上新增：
  - **公告「复制」批量发布工作流**：已有公告支持一键复制标题与正文，复制模式锁定源目标勾选标记并可重新多选其它分组或客户端批量发布；
  - 明确区分「编辑已有通知」与「复制/新建发布」范围标识。

### v2.5.9（Tag：`monitor-v2.5.9`）— 日限额 + 安全 Markdown 订阅公告稳定基础版（无流量倍率）
- 包含基础监控、每日限额控制（按组/个人超额停用与次日 0 点恢复）及订阅页分组通知挂件（不含动态流量倍率）：
  - 重点实现 [web/sub-widget.js](../web/sub-widget.js) 的白名单安全 Markdown 渲染（支持标题、`加粗`、`斜体`、`删除线`、`行内代码`、有序/无序列表、引用、分割线及 `http(s)` 安全链接，阻止 `javascript:` 等 XSS）；
  - 后台公告编辑器配备快捷格式工具栏与实时草稿预览，支持 Nginx 同源精确双路径反代（`/_sub_notice.js` 与 `/_sub_notice_info`）隐藏监控后台地址。

---

## 2. 系统架构与双账本核心原理

```text
  3x-ui 面板 REST API                     Xray access.log
 (127.0.0.1 轮询 + 启停)                 (宿主机挂载文件增量读取)
          │                                       │
          ├─ 每 5s: /trafficSnapshot               └─ 每 3s: TailAccessLogChunk (每次 4MB)
          ├─ 即时联动: 日限额检查 -> /clients/bulkDisable & bulkEnable
          ├─ 平滑回写: 流量倍率差额 -> /clients/updateTraffic/<email>
          ├─ 每 60s: /server/clientIps 与 /clients/list
          │                                       │
          ▼                                       ▼
   ┌───────────────────────────────────────────────────────────┐
   │         xui-monitor (Go + modernc.org/sqlite WAL)         │
   │  • 真实账本：client_totals / daily_traffic.up,down        │
   │  • 折算日账：daily_traffic.billed_up,billed_down          │
   │  • 倍率队列：traffic_multiplier_state (待补/已注入/真实)  │
   │  • 公开挂件：/sub-widget.js + 限流版 /api/public/sub-info  │
   │  • 嵌入式 Web UI (web/index.html) + JSON API               │
   └───────────────────────────────────────────────────────────┘
          ▲                                       ▲
          │ HTTP/Cookie                           │ GM_xmlhttpRequest / X-Monitor-Token
   独立监控 Web UI                        Violentmonkey 油猴脚本
```

### 双账本为何不会“越算越多”？
1. 每次从 `3x-ui` 读到某个客户端的当前计数 `(c.Up, c.Down)` 时，`xui-monitor` 先与本地记录的 `last_raw_up/down` 做差得到**真实增量 `(deltaUp, deltaDown)`**；
2. 该真实增量写入真实账本（`client_totals`、`daily_traffic.up/down`、`speed_buckets`），同时如果该账号命中倍率规则 `M > 1.0`（且已过门槛）：
   - 额外差额 `extra = delta × (M - 1)` 记入 **`pending_up/down`（待补队列）**；
   - `daily_traffic.billed_up/down` 记入 **`delta + extra`**；
3. 当满足回写条件触发调用 `3x-ui` 的 `updateTraffic` 写入 `target = c + pending` 后，`xui-monitor` 会在**同一事务**内立刻把 `last_raw_up/down` 也推进到 `target`——因此 5 秒后下次采集看到 `target` 时不会再算一遍刚才自己写进去的差额，彻底杜绝滚雪球。

---

## 3. 核心功能使用说明（倍率 / 日限额 / 订阅防刷 / 公告）

### 3.1 动态流量倍率怎么配？「回写步长」和「空闲收尾」如何选择？

在监控 Web UI 右上角点击 **「🛡 策略 / 倍率 / 公告 → ⚖ 流量倍率」**，按页面 **1 → 2 → 3** 三步配置：
- **第 1 步**：勾选开启总开关（`启用动态流量倍率`）。保持全局默认倍率 = `1` 即可确保未加规则的其他人不被影响；
- **第 2 步**：在「👤 指定客户端」或「🏷 按分组批量」之间切换设置倍率（`1.0 ~ 5.0`）与起算门槛：
  - **优先级**：`单个客户端（填 1.0 可明确豁免分组） > 分组 > 全局默认`；
  - **两个门槛均填 `0`**：保存后从下一秒的新增流量开始立即生效；
  - **填了周期/单日门槛**（例如单日门槛 `5 GB`）：每天前 5 GB 按正常浏览/AI `1.0x` 放行，超过 `5 GB` 后的后续新增流量才乘倍率（不追溯前面那 5 GB）。
- **第 3 步**：查看每个用户的本周期 `实际` 消耗、`已注入 +XX` 与当前 `待补 +XX`；必要时可点右上角 `↻ 立即同步待写入` 或单独 `清空待补`。

#### 「回写步长」与「空闲收尾」解释与 3 组推荐预设
- **回写步长（MB 额外差额）**：仅当倍率**额外多出来的差额**攒满这个数值时，才写回一次 `3x-ui`（例如 `1.3x` 跑 `30 MB` 产生 `9 MB` 差额；若步长 `5 MB`，`9 >= 5` 立刻写回；若步长 `10 MB`，先暂存在第 3 步待补队列，等再多跑一点攒满 `10 MB` 再写）。
- **空闲收尾（秒）**：当用户跑了一点小流量（差额没攒满步长）就停止传输时，**彻底停流超过该秒数**后自动把残余零头补写入 `3x-ui`，不留尾巴。
- **是否越小越好？**：不是。设太小会导致全车并发下载时频繁写 `3x-ui` SQLite 数据库；设太大则会让小额测速延迟显示倍率。界面第 1 步已提供 3 组预设按键：

| 预设档位 | 步长 / 空闲秒 | 适用场景 | 优缺点对比 |
| :--- | :---: | :--- | :--- |
| **🧪 测试 / 实时（默认）** | **`5 MB / 15s`** | 功能调试、轻中度并发节点 | 灵敏、测 `30MB × 1.3 (+9MB)` 几秒就写回；高并发时写面板略频繁 |
| **⚖ 日常均衡最推荐** | **`10 MB / 30s`** | 多数拼车节点、日常看片/下载 | 以 `1.3x` 算约每真实跑 `33 MB` 写一次，极为平滑且写冲突极低 |
| **🚀 省写高并发** | **`25 MB / 60s`** | 多人高并发满速下载、降低小测速突兀感 | 数据库写入压力最小；但 NekoRay/v2rayN 测完需等停流 `60s` 后才补入面板 |

---

### 3.2 每日限额 & 与倍率联动（月 100GB + 日 X GB 双层控制）

在 **「🛡 策略 / 倍率 / 公告 → ⏱ 每日限额」** 按 **1 → 2 → 3** 三步配置：
- **第 1 步**：
  1. 勾选 `启用每日限额自动停用 & 次日 00:00 自动恢复`；
  2. **与流量倍率联动（推荐保持开启）**：若账号设为 `1 GB/天` 且挂了 `2x` 倍率，用户真跑满 `500 MB`（折算 `1.00 GB`）就会自动暂停；若取消勾选则恢复“仅按真实物理流量”判断；
  3. **在订阅页面向用户展示今日限额进度与停用提示（默认关闭 · 不建议开启）**：默认隐藏订阅页的日限进度条与停用卡片，避免终端用户盯盘对比或产生疑问；仅在需要向用户明示每日进度时开启。
- **第 2 步**：切换「🏷 按分组批量」或「👤 按客户端」设置每日上限（填 `0` 表示明确不限/放行）。
- **第 3 步**：查看今日因超额被暂停的账号及当时触发用量，点右侧「调整限额」可直接为单个用户临时调高今天限额（保存后立即自动恢复启用）。

**与 `3x-ui` 原生月配额的边界**：
- 手动在 `3x-ui` 里关闭的客户端，次日 `00:00:02` **不会**被误开启；
- 月总配额已用完的账号，即使日限到点恢复也会被原生 `3x-ui` 的 `DepletedClientEmails` 自动拦截，直到月度重置日才会恢复。

---

### 3.3 订阅公告发布与快捷格式（v2.5.9 / v2.6.0）

在 **「🛡 策略 / 倍率 / 公告 → 📢 订阅公告」** 管理：
- **目标分三区展示**：全局公告、按分组公告（支持下拉多选多个分组一次下发）、按客户端公告（支持多选多个客户端），同一分区内支持鼠标拖拽调整排序，前台按「全局 → 分组 → 个人」顺序展示且不泄漏分组名或内部标签；
- **复制发布（v2.6.0）**：在任意已有公告上点击 **「复制」**，自动带入内容并锁定源目标打勾提示，允许直接增删新目标批量派发给其它组/人；
- **安全 Markdown（v2.5.9）**：支持快捷工具栏插入标题、加粗、斜体、删除线、代码、列表、引用、分割线与链接，右侧提供实时渲染预览。

---

### 3.4 订阅页防高频刷新 / 防刷保护（v2.8.0）

1. **后端接口限流**：默认对公开接口 `/api/public/sub-info` 开启 **`SUB_INFO_COOLDOWN_SECONDS=10`** 秒冷却（同一 IP + 同一个 `subId` 10 秒内重复请求返回 `429 Too Many Requests` + `Retry-After`；同 IP 在 10 秒内连续请求超过 12 个不同 `subId` 也直接拦截），可在 `monitor.env` 改秒数或设 `0` 关闭。
2. **前端挂件防抖**：`sub-widget.js` 会把刚拿到的数据缓存在浏览器 `sessionStorage` 内（与服务端冷却秒数同步），用户在冷却期内连按 F5 刷新不再反复打后端。
3. **Nginx 订阅页入口硬防**：如需把 `3x-ui` 订阅页面 HTML 本身也防住恶意刷取或攻击，请参照第 7 节为 Nginx 加上 `limit_req_zone`。

---

## 4. 网页端与油猴脚本各按钮口径对照

| 界面位置 | 按钮名称 | 请求哪里 | 刷新什么数据 |
| :--- | :--- | :--- | :--- |
| **独立 Web UI 顶部** | `↻ 刷新` | **仅请求 `xui-monitor`（`/api/overview`）** | 拉取监控后台最新已汇总的数据（真实今日/全期、倍率账本、CPU/网速、在用 IP），**不会**重扫历史日志；后台每 `5s` 自己会自动采一次 `3x-ui` |
| **独立 Web UI 顶部** | `⏱ 自动: 开` | 浏览器定时器（每 15s 调 `/api/overview`） | 仅控制**本网页**是否自动向 `xui-monitor` 刷新展示；切后台标签自动暂停，关闭完全不影响后台每 `5s` 采集、日限与倍率执行 |
| **策略抽屉 · 日限额第 1 步** | `↻ 立即检查执行` | `POST /api/quota/reconcile` | 立刻按当前今日已用（含或不含倍率取决于开关）触发一次 `3x-ui` 启停对账 |
| **策略抽屉 · 倍率第 3 步** | `↻ 立即同步待写入` | `POST /api/multiplier/flush` | 先向 `3x-ui` 采一次新快照，再把第 3 步队列中标有 `待补` 的暂存差额提前强制写回面板（队列空时无需点） |
| **油猴弹窗顶部** | `↻ 刷新` | **同时请求 `3x-ui` + `xui-monitor`** | ① 向 `3x-ui` 拉取最新周期上下行/限额/分组；② 向 `xui-monitor` 拉取今日真实流量/累计/日限/在用 IP；如停在详情页则同步重刷曲线与域名表 |
| **油猴总览工具栏** | `🔄 同步原生归档` | 仅请求 `3x-ui` `usageHistory` | 按需逐个拉取 `3x-ui` 原生跨周期历史归档（较慢；正常已连接 `xui-monitor` 时无需点） |

---

## 5. 前置配置（3x-ui Token 与 Xray 日志）

1. **生成 3x-ui Admin API Token**：
   登录 `3x-ui` 面板 → **面板设置 → 面板 API** → 生成具有 **Admin 权限**的 Token，写入 `monitor.env` 的 `XUI_API_TOKEN`。
2. **开启 Xray `access.log` 与流量嗅探（Sniffing）**（仅统计流量/IP 不看域名可跳过）：
   - `3x-ui` 会把 `log.access` 强制写到容器内环境变量 `XUI_LOG_FOLDER` 目录下（默认 `/var/log/x-ui/`）；
   - Docker / Podman 部署请在 `docker-compose.yml` 挂载 `- /root/docker/3xui/logs:/var/log/x-ui:Z`（非 SELinux 去掉 `:Z`），如使用 `container-3xui.service` 请先 `systemctl stop container-3xui.service` 再 `up -d --force-recreate 3xui`；
   - 在 `3x-ui` 面板 **Xray 配置 → 日志** 将 Access Log 设为 `/var/log/x-ui/access.log`，并在入站规则勾选 `Sniffing`（`http`、`tls`）保存重启 Xray。

---

## 6. 安装、按版本升级/回退、日志与卸载

> 所有操作均完整保留 `/etc/xui-monitor/monitor.env`、SQLite 数据库 `/var/lib/xui-monitor/monitor.db` 与 `/var/log/xui-monitor/monitor.log`，并在更新前自动备份上一版二进制到 `/usr/local/bin/xui-monitor.bak`。

### 一键安装与升级/回退（root 执行）

```bash
# 1. 初次安装
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | bash
nano /etc/xui-monitor/monitor.env
systemctl restart xui-monitor

# 2. 升级到最新版本（或指定 Release 标签如 monitor-v2.8.0 / monitor-v2.7.2 / monitor-v2.6.0）
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | \
  bash -s -- update --tag monitor-v2.8.0

# 3. 回退到上一个本地备份（秒级回滚）
systemctl stop xui-monitor
install -m 0755 /usr/local/bin/xui-monitor.bak /usr/local/bin/xui-monitor
systemctl start xui-monitor

# 4. 查看版本、状态、日志
xui-monitor -version
bash <(curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh) status
tail -n 100 -f /var/log/xui-monitor/monitor.log
journalctl -u xui-monitor -n 100 -f --no-pager

# 5. 在线热备份 SQLite 数据库
sqlite3 /var/lib/xui-monitor/monitor.db ".backup '/tmp/monitor-backup-$(date +%F).db'"

# 6. 卸载（默认保留数据与配置；追加 --purge 则全部清除）
bash <(curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh) uninstall
```

### 更新暴力猴（Violentmonkey）油猴脚本
- 从 Release 下载或 URL 更新导入：`https://github.com/bupt-backup-lab/3x-ui/releases/download/monitor-v2.8.0/xui-monitor.user.js`（当前版本 `2.5.1`，覆盖后已填监控地址、Token 与本地备注完全保留）。

### 关键环境变量参考（[deploy/monitor.env.example](../deploy/monitor.env.example)）
- `MONITOR_BASE_PATH`：随机隐藏后台子路径（例如 `/your_secret_monitor_path`）；
- `MONITOR_PASSWORD`：独立 Web UI 与 API 访问密码；
- `TRAFFIC_INTERVAL=5s`：默认 5 秒采样与日限停用检查（最低 5s）；
- `SUB_INFO_COOLDOWN_SECONDS=10`：公开订阅接口单 IP+`subId` 冷却秒数（`0` 关闭）；
- `DAILY_QUOTA_ENABLED=true`、`TRAFFIC_MULTIPLIER_ENABLED=true`：总开关；
- `SPEED_RETENTION_DAYS=0` / `DOMAIN_RETENTION_DAYS=0`：`0` 为永久保留，可设为 `30` 定时清理过期分桶。

---

## 7. Nginx 反向代理、零暴露订阅挂件与防刷限流完整模板

以下提供可直接落地的**脱敏生产级双站点 Nginx 配置模板**（分别对应「`3x-ui` 订阅与面板站」和「`xui-monitor` 独立监控站」）。请把示例域名、路径、证书路径及端口（如 `3x-ui` 订阅/面板映射端口与 `MONITOR_LISTEN` 端口）替换为您服务器的实际值。

### 7.1 第一步：在 `nginx.conf` 的 `http { ... }` 块定义防刷限流区

```nginx
# 每个访客 IP 访问公开订阅页/公告接口：默认 10 秒 1 次（6r/m），允许少量并发 burst 避免误伤首次加载
limit_req_zone $binary_remote_addr zone=sub_limit:10m rate=6r/m;

# 若 Nginx 位于 Cloudflare 等 CDN 后面，务必配置 set_real_ip_from + real_ip_header CF-Connecting-IP;
# 否则 $binary_remote_addr 会变成 CDN 节点 IP，导致多用户共享同一限流配额。
```

### 7.2 第二步：`3x-ui` 订阅与面板站完整反代配置（含零暴露挂件 + 防高频点击 + 伪装站）

```nginx
# 3x-ui -> sub.example.com
server {
    listen 80;
    listen [::]:80;
    server_name sub.example.com;
    server_tokens off;

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name sub.example.com;
    server_tokens off;

    ssl_certificate     /path/to/ssl/server.crt;
    ssl_certificate_key /path/to/ssl/server.key;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_session_cache shared:SSL:10m;
    ssl_session_timeout 10m;
    ssl_prefer_server_ciphers off;

    # 已在 3x-ui 容器设置 XUI_SKIP_HSTS="true" 时由 Nginx 统一输出安全头
    add_header Strict-Transport-Security "max-age=31536000" always;
    add_header X-Content-Type-Options "nosniff" always;
    add_header Referrer-Policy "strict-origin-when-cross-origin" always;
    add_header X-Robots-Tag "noindex, nofollow" always;

    access_log /var/log/nginx/3xui.access.log;
    error_log  /var/log/nginx/3xui.error.log;
    client_max_body_size 100M;

    # 1) 同源精确转发挂件与公开接口（浏览器源码与 F12 看不到监控域名与真实管理路径）
    #    注意把 8090 改为 MONITOR_LISTEN 实际端口，把 /your_secret_monitor_path 改为 MONITOR_BASE_PATH
    location = /_sub_notice.js {
        proxy_pass http://127.0.0.1:8090/your_secret_monitor_path/sub-widget.js;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
    }

    location = /_sub_notice_info {
        limit_req zone=sub_limit burst=3 nodelay;
        limit_req_status 429;
        proxy_pass http://127.0.0.1:8090/your_secret_monitor_path/api/public/sub-info;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    # 2) 订阅服务反代（宿主机映射端口示例 2096；如自定义路径请同步修改正则）
    location ~ ^/(your_sub_path|json|clash|mihomo|clash-legacy)/ {
        # 防高频刷新与 CC 攻击；burst=4 容许浏览器与客户端正常导入请求，不拦截普通用户
        limit_req zone=sub_limit burst=4 nodelay;
        limit_req_status 429;

        proxy_pass http://127.0.0.1:2096;
        proxy_http_version 1.1;
        proxy_set_header Host               $host;
        proxy_set_header X-Real-IP          $remote_addr;
        proxy_set_header X-Forwarded-For    $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto  $scheme;
        proxy_set_header X-Forwarded-Scheme $scheme;
        proxy_set_header X-Forwarded-Host   $host;

        # 注入零暴露前端挂件（无需写 sub_filter_types text/html; 以免出现重复 MIME 警告）
        proxy_set_header Accept-Encoding "";
        sub_filter '</head>' '<script defer src="/_sub_notice.js" data-api="/_sub_notice_info"></script></head>';
        sub_filter_once on;
    }

    # 3) 3x-ui 管理面板反代（宿主机映射端口示例 2053；随机路径更隐蔽）
    location = /your_3xui_panel_path {
        return 301 https://$host/your_3xui_panel_path/;
    }

    location ^~ /your_3xui_panel_path/ {
        proxy_pass http://127.0.0.1:2053;
        proxy_set_header Host               $host;
        proxy_set_header X-Real-IP          $remote_addr;
        proxy_set_header X-Forwarded-For    $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto  $scheme;
        proxy_set_header X-Forwarded-Scheme $scheme;
        proxy_set_header X-Forwarded-Host   $host;

        # 需在 Nginx http{} 中配置 map $http_upgrade $ws_conn_upgrade（如 00-websocket-map.conf）
        proxy_http_version 1.1;
        proxy_set_header Upgrade    $http_upgrade;
        proxy_set_header Connection $ws_conn_upgrade;
        proxy_connect_timeout 10s;
        proxy_read_timeout    3600s;
        proxy_send_timeout    3600s;
    }

    # 4) 其余根路径返回伪装静态页（或 return 404;）
    location / {
        root /var/www/site;
        index index.html;
        try_files $uri $uri/ /index.html;
    }
}
```

### 7.3 第三步：`xui-monitor` 独立管理站反代配置（请勿把严格 `sub_limit` 加在此处）

```nginx
# xui-monitor -> monitor.example.com
server {
    listen 80;
    listen [::]:80;
    server_name monitor.example.com;
    server_tokens off;

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name monitor.example.com;
    server_tokens off;

    ssl_certificate     /path/to/ssl/server.crt;
    ssl_certificate_key /path/to/ssl/server.key;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_session_cache shared:SSL:10m;
    ssl_session_timeout 10m;
    ssl_prefer_server_ciphers off;

    add_header Strict-Transport-Security "max-age=31536000" always;
    add_header X-Content-Type-Options "nosniff" always;
    add_header Referrer-Policy "strict-origin-when-cross-origin" always;
    add_header X-Robots-Tag "noindex, nofollow" always;

    access_log /var/log/nginx/xui-monitor.access.log;
    error_log  /var/log/nginx/xui-monitor.error.log;

    location = /your_secret_monitor_path {
        return 301 https://$host/your_secret_monitor_path/;
    }

    location ^~ /your_secret_monitor_path/ {
        # 注意将 8090 改为 /etc/xui-monitor/monitor.env 中的 MONITOR_LISTEN 实际端口
        proxy_pass http://127.0.0.1:8090;
        proxy_http_version 1.1;
        proxy_set_header Host               $host;
        proxy_set_header X-Real-IP          $remote_addr;
        proxy_set_header X-Forwarded-For    $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto  $scheme;
        proxy_set_header X-Forwarded-Scheme $scheme;
        proxy_set_header X-Forwarded-Host   $host;
        proxy_set_header Upgrade            $http_upgrade;
        proxy_set_header Connection         $ws_conn_upgrade;
        proxy_buffering off;
        proxy_read_timeout 3600s;
    }
}
```
配置完成后执行 `nginx -t && nginx -s reload` 生效；如不需要在订阅页展示任何公告或挂件，注释掉订阅路径里的 `sub_filter` 三行并重载即可无痕撤回。

---

## 8. 性能开销、数据保留与测速差异说明

1. **资源占用**：常驻内存约 `13~18 MB`（`systemd` 限额 `64M`），日志以 **4 MB** 分块增量追踪、SQLite 使用内存脏缓存过滤空闲用户写入，即使设为 `5 秒` 采集仍维持极低 CPU（通常 `< 0.5%`）。
2. **高带宽满速下载下的限额误差边界**：虽然 v2.8.0 已将轮询缩至 `5s` 并把停用检查提到写回倍率之前，但受限于 `3x-ui` 自身向 Xray 采样以及切断已建立高速长连接的 TCP 缓冲耗时，在 `15~35 MB/s` 全速单文件下载下仍可能存在约 `几秒 × 带宽` 的正常缓冲余量；日常浏览/看视频场景误差通常仅几 MB~几十 MB。
3. **关于测速工具显示固定大小与倍率差值的缓解**：NekoRay / v2rayN 测速下载的是固定文件，面板总流量按倍率扣减后必然高于工具侧自身统计的纯下载值。保持默认的 **隐藏订阅页日限展示**、配合 Nginx/后端 `10s` 防刷冷却、并视情况适当调大步长（如 `10~25 MB / 30~60s`）或设置起算门槛，能最大程度降低用户因微对比测速产生困惑。

---

## 9. 方案对比、技术边界与选型建议（vs 魔改 3x-ui / 商业机场面板）

### 9.1 三种方案的本质架构差异

| 维度 | `xui-monitor`（外挂伴侣方案 · 本项目） | 直接魔改 `3x-ui` 源码 | 商业机场面板（V2Board / Xboard / SSPanel） |
| :--- | :--- | :--- | :--- |
| **实现原理** | 不改 `3x-ui` 源码，外部每 5s 轮询快照、双账本核算后通过 `updateTraffic` 与 `bulkDisable` 同步面板 | 直接改面板内部 Xray stats 入库采集函数，加库时乘倍率 | 节点端（XrayR / V2bX）上报原始流量，中心面板入库时按节点费率计算总账 |
| **上游维护成本** | **极低**（原生 `3x-ui` 可随时直接更新） | **高**（每次上游更新需手工合并分支冲突） | **独立重型系统**（需部署中心面板+多节点后端+数据库+Redis） |
| **功能相似度（单机/拼车）** | **~85%–90%**（满足双账本、门槛倍、日限联动、公告） | **~95%** | **100%**（商业零售全套） |

### 9.2 已知技术边界与未覆盖的场景（上线前必读）

1. **「先记 1x 后补差额」的非原子两段写入窗口**：
   - `3x-ui` 原生 API `/panel/api/clients/updateTraffic/<email>` 属于覆盖写（设置 `up/down` 总值）而非原子 `addTraffic`。极低概率下，若在 `xui-monitor` 读取快照后到调用 `updateTraffic` 写回前的几十毫秒内，恰好撞上 `3x-ui` 自己写入新流量，该微秒级增量会被覆盖掉（效果只会偏“少扣”，绝不会多扣）。
2. **开启倍率后请勿再用 `3x-ui` 手动「设流量」调大数值**：
   - `xui-monitor` 通过计数器增长来识别用户新流量。管理员若人工调大周期已用，监控会误判为新增流量并叠加倍率与日限；而执行 `3x-ui` 的「重置流量」归零则完全正常（自动清零周期账本且保留历史总累计）。
3. **不支持「同一条多节点订阅按节点自动算不同倍率」**：
   - 机场常见「`美国 1x / 香港 2x / 专线 3x`」，当前 [multiplier.go](../multiplier.go) 按**客户端 `email` / 分组**定倍率（适配一人一客户端）。若需对同一用户分节点差异计费，需将不同线路拆成独立 `email` 账号分别设置。
4. **刻意不支持低于 `1.0x` 的折扣倍率（如 `0.5x` 省流）**：
   - 因 `3x-ui` 先记入了 `1.0x`，外挂逆向往回扣减会引发高速下载竞态和 `resetCount` 重置误判，故系统严格限制在 `1.0x ~ 5.0x`。需要让利可改用“调高总配额/日限额”替代。
5. **暂不含「按时钟分时段倍率」与「跨多台独立 `3x-ui` 合并汇总余额」**：
   - 目前仅支持「周期门槛 / 单日门槛」触发变倍，不含按早晚高峰钟点调倍；且每套 `xui-monitor` 仅服务对应的那一个 `3x-ui` 实例。

### 9.3 落地选型建议

- **个人合租、熟人拼车、小团队防滥用与成本分摊（当前最佳）**：继续稳定使用 **`xui-monitor v2.8.0`**。推荐配置：**`5s` 轮询 + 倍率 `10MB / 30s`（或默认 `5MB / 15s`）+ 日限与倍率联动开启 + 订阅页日限展示保持关闭 + Nginx `limit_req` 防刷 + 公告写明基础规则**，兼顾超低内存（~15MB）、高隐蔽性与极低运维负担。
- **未来若转型面向公网售卖的商业多机零售机场**：需要多台跨国 VPS 统一共享配额、同一用户按国家节点各自 `0.2x~3x` 计费、工单与在线支付体系时，再直接切换为 Xboard / V2Board + XrayR 体系。

---

## 10. 订阅防高频访问上线实战：实施、Cloudflare CDN 排查与验收清单

### 10.1 开启订阅防刷与 Cloudflare 真实 IP 的利弊评估

**结论：在生产环境开启这套限流 + CDN 真实 IP 还原完全是正收益，也是套用 CDN 后的标准安全做法。**

- **核心收益**：
  1. **精确拦截单个捣乱 IP，绝不误伤正常用户**：限流严格落到每个真实访客 IP（`rate=6r/m` + `burst=4`），恶意刷取者自己吃 `429`，同车其他人访问完全不受影响；
  2. **三层流量削峰防穿透**：前端防抖挡掉普通连续 F5、`xui-monitor` 内存限流挡掉高频脚本查公告、`Nginx` 硬限流直接挡掉对 `3x-ui` 订阅入口的 CC/高频点击，数据库与容器零额外负载；
  3. **日志与应急封禁准确可靠**：Nginx 仅针对 Cloudflare 公示回源网段信任 `CF-Connecting-IP`，直连攻击者伪造请求头会被自动忽略，同时 `access.log` 记录到真实攻击者 IP；
  4. **防止后端枚举计数误伤**：`X-Real-IP` 透传准确后，多个不同正常用户不会挤在同一个 Cloudflare 节点 IP 上共用计数桶。
- **唯一需知晓的小边界**：
  - 当多名用户恰好共用同一公网出口（如同一公司内网 Wi-Fi 或学校宿舍）并在同一秒内集中刷新/导入订阅时，会共享该出口 IP 的 `burst` 名额。若遇到团队集中出口场景，把 `burst=4` 适当放宽到 `burst=8~10` 即可，不影响防刷能力。

---

### 10.2 三层联动实现步骤

1. **第一层（前端挂件自防抖 · [web/sub-widget.js](../web/sub-widget.js) `v2.8.0` 自带）**
   - 浏览器首次打开订阅页拉取 `/_sub_notice_info` 后，按 `subId` 存入 `sessionStorage` 并缓存 `10 秒`；用户在冷却期内普通按 `F5` 刷新直接复用本地缓存渲染，不重发接口请求。
2. **第二层（后端公开接口保护 · [server.go](../server.go) `v2.8.0` 自带）**
   - 读取 `SUB_INFO_COOLDOWN_SECONDS`（默认 `10` 秒）：同 IP + 同 `subId` 冷却期重发返回 HTTP `429` + `Retry-After`；单 IP 在一个窗口内连续请求超过 `12` 个不同 `subId` 直接判定为枚举扫描拦截。
3. **第三层（Nginx 订阅入口硬防刷 · 在订阅站点配置中启用）**
   - 在站点的 Nginx 配置（如 `/etc/nginx/conf.d/sub.conf` 顶部 `http` 上下文中）定义：`limit_req_zone $binary_remote_addr zone=sub_limit:10m rate=6r/m;`；
   - 在 `location = /_sub_notice_info` 中加：`limit_req zone=sub_limit burst=3 nodelay; limit_req_status 429;` 以及 `proxy_set_header X-Real-IP $remote_addr;`、`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`；
   - 在反代 `3x-ui` 订阅路径的 `location ~ ^/(your_sub_path|json|clash|...)/` 中加：`limit_req zone=sub_limit burst=4 nodelay; limit_req_status 429;`；
   - **切记**：不要把 `sub_limit` 加在 `xui-monitor` 私有后台路径（`MONITOR_BASE_PATH`）上。

---

### 10.3 Cloudflare CDN 导致限流“看似不生效”的典型故障与排查

#### 常见现象
- 后端 `/_sub_notice_info` 连续请求能看到 `429`（因为 `xui-monitor` 优先读取 Cloudflare 透传的 `X-Forwarded-For`）；
- 但从外网连发 6～8 次 `curl` 请求订阅地址时，Nginx 却全部放行返回 `200`/`404`，**迟迟不出 `429`**！

#### 排查步骤（按顺序定位）
1. **确认 Nginx 配置与实际加载行号**：
   ```bash
   grep -n "limit_req" /etc/nginx/conf.d/你的订阅站点.conf
   nginx -t && nginx -s reload
   ```
   确认 `limit_req zone=sub_limit ...` 与 `limit_req_status 429;` 确实写在匹配订阅路径的 `location` 内。
2. **检查 Nginx 日志里的客户端 IP（最关键一步）**：
   ```bash
   tail -n 10 /var/log/nginx/3xui.access.log
   ```
   - 如果日志第一列显示的是**每次都在变化的 Cloudflare 回源 IP**（常见 `104.22.x.x`、`104.23.x.x`、`172.64.x.x`、`172.70.x.x`、`162.158.x.x` 等），说明 Nginx 尚未启用 Cloudflare 真实 IP 还原！
   - **根因**：未配置 `realip` 模块时，Nginx 的 `$binary_remote_addr` 取的是 TCP 对端 IP；Cloudflare 每次回源可能轮换不同的边缘 IP，导致 8 次请求分散到了多个 Cloudflare IP 桶中，单个 IP 达不到 `burst=4` 触发门槛。
3. **直连本机绕过 CDN 做对照验证**：
   ```bash
   for i in $(seq 1 8); do
     curl -s --resolve sub.example.com:443:127.0.0.1 -o /dev/null -w "第${i}次: %{http_code}\n" "https://sub.example.com/your_sub_path/test123"
   done
   ```
   - 若直连本机时第 1～5 次放行、第 6～8 次立刻返回 `429`，即 **100% 实锤限流规则本身完全正确，问题纯粹出在 CDN 真实 IP 未还原**。
4. **解决与修复**：
   - 在 Nginx 启用 Cloudflare 真实 IP（通过 `nginx-tool` 菜单开启「Cloudflare 真实 IP」，或在 Nginx 引入 Cloudflare 官方 `set_real_ip_from` 网段列表并设置 `real_ip_header CF-Connecting-IP;`），随后执行 `nginx -t && nginx -s reload`。

---

### 10.4 上线后全链路验收清单

1. **后端接口冷却验收**：
   ```bash
   for i in 1 2 3; do
     curl -4 -s -o /dev/null -w "第${i}次 HTTP状态码: %{http_code}\n" "https://sub.example.com/_sub_notice_info?subId=test123"
   done
   ```
   - 验收标准：第 1 次 `200`，冷却期内后续请求返回 **`429`**；等待 10 秒后恢复 `200`。
2. **外网穿透 CDN 的 Nginx 订阅入口限流验收**：
   ```bash
   for i in $(seq 1 8); do
     curl -4 -s -o /dev/null -w "第${i}次 HTTP状态码: %{http_code}\n" "https://sub.example.com/your_sub_path/test123"
   done
   ```
   - 验收标准：前 5 次（`1 + burst=4`）正常到达 `3x-ui`（真实订阅返回 `200`，测试伪 ID 返回 `404`），**第 6、7、8 次被 Nginx 直接拦截并返回 `429`**。
   *(注意：使用 `-4` 强制单栈可避免本机同时有 IPv4/IPv6 双栈测试时各自独立拥有配额带来的混淆。)*
3. **日志真实 IP 验收**：
   ```bash
   tail -n 10 /var/log/nginx/3xui.access.log
   ```
   - 验收标准：首列已显示测试发起端的真实公网 IP，且能看到被拦截请求对应的 `429` 记录。
4. **浏览器前端防抖验收**：
   - 在浏览器打开真实订阅页并按 F12 查看 `Network`：首次出现 `_sub_notice_info`（`200`）；**10 秒内按 `F5` 普通刷新**，公告正常显示且不重发 `_sub_notice_info` 请求。


