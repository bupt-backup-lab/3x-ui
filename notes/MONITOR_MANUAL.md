# xui-monitor 核心版本文档、更新日志与完整使用指南

> 本文档统一汇总 `xui-monitor` 的功能原理、部署与运维方式，以及自 **v2.5.9**、**v2.6.0** 至 **v2.7.x / v2.8.0** 的详细版本演进与使用说明。后续所有新版本发布、新增能力与参数变更均直接在本文件中持续追加维护。

---

## 目录

1. [版本更新日志（v2.5.9 ～ v2.8.0）](#1-版本更新日志v259--v280)
2. [系统架构与双账本核心原理](#2-系统架构与双账本核心原理)
3. [核心功能使用说明（倍率 / 日限额 / 订阅防刷 / 公告）](#3-核心功能使用说明倍率--日限额--订阅防刷--公告)
4. [网页端与油猴脚本各按钮口径对照](#4-网页端与油猴脚本各按钮口径对照)
5. [前置配置（3x-ui Token 与 Xray 日志）](#5-前置配置3x-ui-token-与-xray-日志)
6. [安装、按版本升级/回退、日志与卸载](#6-安装按版本升级回退日志与卸载)
7. [Nginx 反向代理、零暴露订阅挂件与防刷限流配置](#7-nginx-反向代理零暴露订阅挂件与防刷限流配置)
8. [性能开销、数据保留与测速差异说明](#8-性能开销数据保留与测速差异说明)

---

## 1. 版本更新日志（v2.5.9 ～ v2.8.0）

> 约定：每次发布新版本，请在本节顶部新增一节 `### vX.Y.Z`，写明 Release Tag、核心改动、数据库/配置兼容说明与使用注意事项。

### v2.8.0（Tag：`monitor-v2.8.0`）— 当前最新
- **1. 日限额与流量倍率联动（默认开启，可随时开关）**：
  - `daily_traffic` 表新增 `billed_up`、`billed_down` 列（兼容升级自动将既有行回填为 `up`/`down`）；
  - 在采集快照产生实际增量的当刻，同步记录「实际增量 + 按当时规则折算出的倍率额外差额」到 `billed_up/down`；
  - 开关 **「与流量倍率联动」**（`quota_include_multiplier`，默认开启）：设 `1 GB/天 + 2x 倍率` 时，客户端真实跑满 **`500 MB`** 即折算满 `1.00 GB` 并触发日限额自动暂停；监控后台首页的「今日流量 / 全期总流量」仍严格保持 **100% 真实 Xray 流量**；
  - **跨零点严格隔离**：即便前一天停用时还留有 `待补` 倍率零头到次日 `00:00` 才写入 `3x-ui` 总配额，也绝不会错算进第二天的日限额中。
- **2. 订阅页「日限额进度展示」默认关闭且不建议开启**：
  - 新增 `quota_show_on_sub` 开关（默认 `false`），放在「⏱ 每日限额 → 第 1 步」并带明确警示与二次确认；
  - 关闭时，`/api/public/sub-info` 不返回日限额、今日用量与日限暂停字段，订阅页挂件只展示 **📢 订阅公告**（不影响后台实际每日限额执行）。
- **3. 采样提速与停用优先级优化（压缩高带宽满速过冲误差）**：
  - `TRAFFIC_INTERVAL` 默认轮询周期从 `15s` 下调至 **`5s`**（最低允许 `5s`）；
  - 主循环改为「采集入库 → **立即执行日限额检查并停用超额账号** → 再执行倍率 `updateTraffic` 写回」，减少高网速下载时的等待延迟。
- **4. 订阅页防高频点击 / 防刷 / 防 CC 保护**：
  - 服务端新增 `SUB_INFO_COOLDOWN_SECONDS`（默认 `10` 秒，`0` 为关闭）：同一 IP + 同一 `subId` 在冷却窗口内重复访问 `/api/public/sub-info` 返回 HTTP `429` + `Retry-After`，且单 IP 在一个周期内最多只允许试探 `12` 个不同 `subId`（防枚举扫描）；
  - 前端 [web/sub-widget.js](../web/sub-widget.js) 新增 `sessionStorage` 短缓存与 `429` 优雅降级；
  - [deploy/nginx-sub-notice.conf.example](../deploy/nginx-sub-notice.conf.example) 与后台 Nginx 片段内置 `limit_req_zone` 硬限流参考模板。
- **5. 文档体系整理**：
  - 所有版本文档、使用手册与后续变更统一收口到本文件，彻底移除外部暴露的 Markdown 文件。

### v2.7.2（Tag：`monitor-v2.7.2`）
- **三步式策略抽屉重构 & 桌面/移动端独立排版优化**：
  - 电脑端采用宽抽屉（`min(920px, 95vw)`），手机端（`<=760px`）自动适配为两行规整工具栏、全屏抽屉、等宽三标签页（带开关状态点 `●`/`○`）与全宽单列表单；
  - 抽屉头部强制高亮提醒：**必须开启对应「第 1 步总开关」，规则才会生效**；
  - 「⏱ 每日限额」与「⚖ 流量倍率」统一为 **1（总开关与默认参数）→ 2（分组/客户端同级分段切换设置）→ 3（执行状态与账本）**，并将 `↻ 立即同步待写入` 移至第 3 步队列标题栏并显示待写人数；
  - 在流量倍率第 1 步加入 3 组一键推荐预设：`5MB / 15s`（测试/实时）、`10MB / 30s`（日常均衡推荐）、`25MB / 60s`（省写高并发）。
- **详细悬浮说明（`title`）**：
  - 为 Web UI 首页「↻ 刷新」「⏱ 自动」及 Violentmonkey 油猴脚本（升至 `2.5.1`）工具栏「↻ 刷新」「🔄 同步原生归档」补充明确的数据来源与统计口径说明。

### v2.7.1（Tag：`monitor-v2.7.1`）
- **默认值调优 & 易错提醒**：
  - 倍率默认回写步长由 `25 MB` 下调为 **`5 MB`**，空闲收尾由 `30s` 下调为 **`15s`**；
  - 未开启总开关时在策略页顶部弹出醒目提醒与一键开启按钮，保存规则时弹窗引导一并启用总开关；
  - 增设巡检与倍率回写最近一次执行摘要/错误诊断条；
  - 后端新增 `coalesceSnapshotClients`，修复同一客户端 `email` 跨多个入站时被覆盖漏记的问题；
  - 修复移动端参数表单挤成一列错位的问题。

### v2.7.0（Tag：`monitor-v2.7.0`）
- **动态流量倍率核心上线（双账本隔离架构）**：
  - 新增 `multiplier.go` 与数据库表 `traffic_multiplier_rules` / `traffic_multiplier_state`；
  - 支持按 **单客户端（`1.0x` 可明确豁免分组） > 分组 > 全局默认** 设置 `1.0x ~ 5.0x` 倍率；
  - 支持 **周期门槛（GB）** 与 **单日门槛（GB）**，达到任一门槛后仅对后续新增增量生效，**绝不追溯历史旧流量**；
  - 通过 **回写步长 + 空闲收尾** 调用 `3x-ui` `/panel/api/clients/updateTraffic/<email>` 平滑补写额外差额，同时同步推进 `last_raw_up/down` 防止下一轮重复叠加，保证 `xui-monitor` 真实账本 100% 不被污染；
  - 新增 `ResetCount` 识别与客户端流量重置后的周期账本清零保护，全期累计完整保留。

### v2.6.0（Tag：`monitor-v2.6.0`）
- **订阅公告「复制发布」工作流与编辑标识清晰化**：
  - 为已有订阅公告卡片增加 **「复制」** 按钮：点击后自动带入原标题与正文，允许重新多选多个目标分组或客户端一键批量发布到其它组；
  - **编辑锁定提示**：在进入复制发布模式时锁定来源目标勾选标记，并明确区分「编辑已有通知」与「新建/复制发布通知」的范围标签。

### v2.5.9（Tag：`monitor-v2.5.9`）
- **订阅公告安全 Markdown 渲染 & 所见即所得编辑器**：
  - 后端/前端挂件 [web/sub-widget.js](../web/sub-widget.js) 实现白名单安全 Markdown 解析：支持标题（`# ~ ###`）、**加粗**、*斜体*、`~~删除线~~`、`` `行内代码` ``、无序/有序列表、引用 `>`、分割线 `---` 与超链接 `[文字](https://...)`（严格过滤仅允许 `http://`、`https://` 或 `/` 相对路径，阻止 `javascript:` 等 XSS 载荷），并向下兼容纯文本单回车换行；
  - 管理后台公告编辑器新增 **可点击快捷格式工具栏** 与 **实时草稿预览区**。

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

## 7. Nginx 反向代理、零暴露订阅挂件与防刷限流配置

### 7.1 监控后台反代（[deploy/nginx-subpath.conf.example](../deploy/nginx-subpath.conf.example)）
```nginx
location = /your_secret_monitor_path {
    return 301 https://$host/your_secret_monitor_path/;
}
location ^~ /your_secret_monitor_path/ {
    proxy_pass http://127.0.0.1:8090;
    proxy_http_version 1.1;
    proxy_set_header Host               $host;
    proxy_set_header X-Real-IP          $remote_addr;
    proxy_set_header X-Forwarded-For    $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto  $scheme;
    proxy_set_header X-Forwarded-Scheme $scheme;
    proxy_set_header X-Forwarded-Host   $host;
}
```

### 7.2 订阅页零暴露挂件 + 防刷限流（[deploy/nginx-sub-notice.conf.example](../deploy/nginx-sub-notice.conf.example)）

1. **在 `nginx.conf` 的 `http { ... }` 块顶部** 定义每 IP 速率限制区（每 10 秒 1 次 = `6r/m`）：
```nginx
limit_req_zone $binary_remote_addr zone=sub_limit:10m rate=6r/m;
```

2. **在 `3x-ui` 订阅站点的 HTTPS `server { ... }` 块内**加入同源双路径精确转发（浏览器源码与 F12 看不到监控域名与真实后台路径）：
```nginx
location = /_sub_notice.js {
    proxy_pass http://127.0.0.1:8090/你的MONITOR_BASE_PATH/sub-widget.js;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
}

location = /_sub_notice_info {
    limit_req zone=sub_limit burst=3 nodelay;
    limit_req_status 429;
    proxy_pass http://127.0.0.1:8090/你的MONITOR_BASE_PATH/api/public/sub-info;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

3. **在反代 `3x-ui` 订阅路径的 `location` 内**加入注入与防刷指令（注意：**不要把 `limit_req` 加到您的监控管理后台路径上**）：
```nginx
limit_req zone=sub_limit burst=4 nodelay;
limit_req_status 429;
proxy_set_header Accept-Encoding "";
sub_filter '</head>' '<script defer src="/_sub_notice.js" data-api="/_sub_notice_info"></script></head>';
sub_filter_once on;
```
执行 `nginx -t && nginx -s reload` 即生效；不用时注释掉即可无痕撤回。

---

## 8. 性能开销、数据保留与测速差异说明

1. **资源占用**：常驻内存约 `13~18 MB`（`systemd` 限额 `64M`），日志以 **4 MB** 分块增量追踪、SQLite 使用内存脏缓存过滤空闲用户写入，即使设为 `5 秒` 采集仍维持极低 CPU（通常 `< 0.5%`）。
2. **高带宽满速下载下的限额误差边界**：虽然 v2.8.0 已将轮询缩至 `5s` 并把停用检查提到写回倍率之前，但受限于 `3x-ui` 自身向 Xray 采样以及切断已建立高速长连接的 TCP 缓冲耗时，在 `15~35 MB/s` 全速单文件下载下仍可能存在约 `几秒 × 带宽` 的正常缓冲余量；日常浏览/看视频场景误差通常仅几 MB~几十 MB。
3. **关于测速工具显示固定大小与倍率差值的缓解**：NekoRay / v2rayN 测速下载的是固定文件，面板总流量按倍率扣减后必然高于工具侧自身统计的纯下载值。保持默认的 **隐藏订阅页日限展示**、配合 Nginx/后端 `10s` 防刷冷却、并视情况适当调大步长（如 `10~25 MB / 30~60s`）或设置起算门槛，能最大程度降低用户因微对比测速产生困惑。
