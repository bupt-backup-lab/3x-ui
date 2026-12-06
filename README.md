# xui-monitor — 3x-ui 轻量级流量与行为监控伴侣

`xui-monitor` 是一个面向容器化（Podman / Docker）或裸机部署的 `3x-ui` 的**纯只读**轻量级监控伴侣：

- **极低资源占用**：单 Go 静态二进制 + 嵌入式单页 Web UI + 纯 Go SQLite（`modernc.org/sqlite`，开启 WAL 模式），无 CGO、无需额外数据库容器，实测常驻内存约 ~13 MB、CPU < 0.1%。
- **高精度与高性能采集**：内存状态缓存跳过空闲客户端无效写盘、4 MB 分块增量读取 `access.log` 防止大日志爆内存、覆盖索引加速总览查询、停机恢复自动摊平速率桶避免假尖峰。
- **严格只读安全**：Web 监控面板仅通过只读 API 拉取 3x-ui 状态与历史，绝不修改或重置 3x-ui 面板上的任何流量和配置；公网暴露仅靠随机子路径 + 强密码保护。
- **永久历史与 30 天快捷管理**：支持每日流量永久留存、速率分桶按需配置永久或 30 天保留（`SPEED_RETENTION_DAYS=30`）、每日峰值速率展示及完整文件日志追踪。

> 📖 **完整工作原理、准确性分析、资源开销与运维手册**：请参阅 [详细技术文档与升级指南 (`docs/GUIDE.md`)](docs/GUIDE.md)

---

## 核心功能

### 1. 独立监控 Web UI（亮 / 暗主题自适应，移动端友好）
- **服务器实时状态条**：展示 CPU 使用率、内存占用、系统运行时长、Xray 运行状态与版本、实时上下行网速（页面切入后台时自动暂停轮询）。
- **全站 KPI 与 14–30 天每日趋势图**：柱状图展示全站每日上传/下载对比，点击任意日期柱子即可切换当天的详细视图。
- **全站反查 IP / 访问域名**：输入任意 IP 片段或域名关键字（如 `1.1.1.1`、`youtube.com`），快速定位关联的客户端账号并直达详情。
- **客户端多维视图**：分组筛选、配额进度条、到期天数提醒、在线状态、今日流量、历史总流量、历史 IP 数、域名数及 CSV 导出。
- **滑出式详情抽屉**：
  - **24 小时速率曲线 & 30 天每日峰值**：高分屏 Canvas 折线图（离线空窗自动零值补齐，不再误导连线）+ 日期切换/前一天后一天快捷翻页 + 每日上传/下载与峰值速率明细（点击日期行直接联动切换曲线）。
  - **历史连接 IP（IPv6 自动去括号 + 归属地查询）**：入库与旧数据迁移自动剥离 IPv6 的 `[]`，支持单条与批量按需查询归属地（本地缓存不重复发请求），单 IP 在线时近似估算上传/下载归因。
  - **访问域名记录与自动标签**：分块增量追踪 Xray `access.log` 并保留 `tcp`/`udp` 协议标识，自动识别并打标 **AI / GPT**、**Google**、**Apple**、**微软**、**开发/GitHub**、**UDP打洞**、**Telegram**、**社交/IM**、**国内/微信QQ**、**邮箱**、**DNS**、**已拦截**、**纯IP**，支持按标签/出站/关键字筛选、隐藏纯 IP 与 CSV 导出。

### 2. 统一暴力猴（Violentmonkey）油猴脚本
脚本路径：[`userscript/xui-monitor.user.js`](userscript/xui-monitor.user.js)

- **零侵入单悬浮入口**：只在右下角保留 1 个统一悬浮按钮 **「📊 历史/监控」**，不修改原版 `3x-ui` 表格/移动端卡片任何 DOM，彻底避免页面变形；顶部提供 **「↗ 独立面板」** 直达完整 Web UI，内置 **🌙 暗色 / ☀ 亮色** 主题切换。
- **快速汇总模式**：接入 `xui-monitor` 后总览仅需 2 次请求，不再并发轰炸 3x-ui `usageHistory`（仍保留「🔄 同步原生归档」按钮按需拉取周期窗口）；搜索框支持实时局部筛选不失焦，操作列始终将高频功能 **「📈 监控」** 放在末尾（设流量 -> 备注 -> 监控）。
- **整合两大能力**：
  - **3x-ui 原生能力**：支持迁移或校准周期用的 **「⚙ 设流量」**（调用 `updateTraffic` 并自动处理 CSRF Token）、分组与状态快速气泡筛选、浏览器本地备注。
  - **xui-monitor 深度能力**：直接在面板弹窗内查看任意历史日期的 24h 速率曲线与每日峰值、IPv6 无括号历史 IP（支持按需 **「🔍 查归属地」**）以及带自动分类标签的访问域名记录。

---

## 前置准备：配置 3x-ui 与 Xray 访问日志

在部署 `xui-monitor` 之前，建议先完成以下 3 项检查（若仅统计流量与 IP、不采集访问域名，可跳过第 2 项）：

### 1. 生成 3x-ui API Token
登录 3x-ui 后台 -> **面板设置 -> 面板 API（或 API Token）** -> 启用并生成一个 Token（对应后文的 `XUI_API_TOKEN`）。

### 2. 开启 Xray `access.log` 与域名嗅探（Sniffing）
根据新版 `3x-ui` 源码中的 `resolveXrayLogPaths` 逻辑：**无论面板里填写什么路径，3x-ui 都会把 `log.access` 的文件名强制限定在容器内环境变量 `XUI_LOG_FOLDER` 指定的目录下（默认 `/var/log/x-ui/`）**。

因此如果你使用 Docker / Podman 部署 3x-ui，推荐在 `docker-compose.yml` 中显式挂载日志目录：

```yaml
services:
  3xui:
    volumes:
      - /root/docker/3xui/db:/etc/x-ui:Z      # 非 SELinux 系统（Ubuntu/Debian）可去掉 :Z
      - /root/docker/3xui/logs:/var/log/x-ui:Z # 容器内 XUI_LOG_FOLDER 默认目录
```

> **Podman + Systemd 用户必读避坑**：
> 如果你为 3xui 生成了 systemd 托管服务（如 `container-3xui.service`），执行 `podman stop && podman rm` 时 systemd 可能会立即重建旧容器，导致新加的 `volumes` 挂载看起来“没生效”。修改 `docker-compose.yml` 后请按以下顺序重建：
> ```bash
> systemctl stop container-3xui.service   # 如使用了 systemd 托管容器
> podman-compose -f /root/docker/docker-compose.yml up -d --force-recreate 3xui
> ```
> 若你的宿主机上运行了多套 compose 或快捷脚本（如 `tp up`），请确认操作的是包含 `3xui` 的那份 `docker-compose.yml`。

然后在 3x-ui 面板中：
1. **Xray 配置 -> 日志**：将 **Access Log（访问日志）** 设为 `/var/log/x-ui/access.log`（或直接填 `access.log`），保存并重启 Xray。此时宿主机 `/root/docker/3xui/logs/access.log` 就会实时写入日志。
2. **入站规则 -> Sniffing（流量嗅探）**：建议为对应入站开启 `Sniffing`（勾选 `http`、`tls`），否则 Xray 访问日志里只会记录目标 IP（如 `1.1.1.1:53`）而解析不出域名。

---

## 部署方式一：使用一键安装 / 管理脚本（推荐）

仓库根目录提供了 [`install.sh`](install.sh)，支持一键安装、**无损升级（保留配置、SQLite 数据库与历史日志）**、卸载（默认保留数据，支持 `--purge` 彻底清理）及日志查看（默认指向 `bupt-backup-lab/3x-ui` 仓库 Release；如为自行 Fork 的仓库可加 `--repo 你的用户名/仓库名`）。

### 安装

```bash
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | sudo bash
```

安装完成后编辑配置文件并重启生效：

```bash
sudo nano /etc/xui-monitor/monitor.env
sudo systemctl restart xui-monitor
```

### 日常管理、无损升级、日志与卸载

> 后续升级只需更新服务端二进制与浏览器油猴脚本两部分；原有配置 `/etc/xui-monitor/monitor.env`、SQLite 数据库与历史日志均完整保留，新版本启动时自动迁移表结构。详细步骤与回滚方案见 [docs/GUIDE.md](docs/GUIDE.md#7-后续升级完整指南服务端--油猴脚本)。

```bash
# 1. 服务端无损升级并重启（完整保留配置、SQLite 数据库与历史日志）
curl -fsSL https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/install.sh | \
  sudo bash -s -- update

# 2. 查看运行状态及数据库/日志大小
sudo bash /path/to/install.sh status

# 3. 查看完整实时日志（journald）
sudo bash /path/to/install.sh logs

# 4. 查看持久化的文件日志 (/var/log/xui-monitor/monitor.log)
sudo bash /path/to/install.sh logs --file

# 5. 卸载服务与二进制（默认保留配置、数据库和完整日志，方便日后恢复）
sudo bash /path/to/install.sh uninstall

# 6. 彻底卸载（同时删除配置、SQLite 数据库及全部日志文件）
sudo bash /path/to/install.sh uninstall --purge
```

> **提示（关于 30 天保留与油猴脚本升级）**：
> - 如需只保留最近 30 天的每分钟速率数据（每日流量仍永久保留），在 `/etc/xui-monitor/monitor.env` 设置 `SPEED_RETENTION_DAYS=30` 后执行 `sudo systemctl restart xui-monitor`。
> - 服务端升级后，请在浏览器 Violentmonkey 扩展中从 `https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/userscript/xui-monitor.user.js` 覆盖更新油猴脚本（已保存的监控地址、密码与本地备注不会丢失）。

---

## 部署方式二：纯手动完整部署 / 升级 / 卸载

如果你不希望运行一键脚本，以下每一步均可手动完成：

### 1. 创建目录与下载静态二进制（并校验 SHA256）

```bash
# 根据 CPU 架构选择 amd64 或 arm64
ARCH="amd64"   # ARM64 服务器请改为 "arm64"
REPO="bupt-backup-lab/3x-ui"
TAG="xui-monitor-latest"

sudo mkdir -p /etc/xui-monitor /var/lib/xui-monitor /var/log/xui-monitor
sudo chmod 750 /etc/xui-monitor /var/lib/xui-monitor /var/log/xui-monitor

cd /tmp
curl -fLO "https://github.com/${REPO}/releases/download/${TAG}/xui-monitor-linux-${ARCH}"
curl -fLO "https://github.com/${REPO}/releases/download/${TAG}/SHA256SUMS.txt"
grep " xui-monitor-linux-${ARCH}\$" SHA256SUMS.txt | sha256sum -c -

sudo install -m 0755 "xui-monitor-linux-${ARCH}" /usr/local/bin/xui-monitor
```

*(也可从 GitHub Actions Workflow Artifacts 下载，或在本机 Go 环境执行 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o xui-monitor .` 后上传至 `/usr/local/bin/xui-monitor`。)*

### 2. 创建环境配置文件

```bash
sudo curl -fsSL "https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/deploy/monitor.env.example" \
  -o /etc/xui-monitor/monitor.env
sudo chmod 600 /etc/xui-monitor/monitor.env
sudo nano /etc/xui-monitor/monitor.env
```

务必修改其中的 `MONITOR_BASE_PATH`、`MONITOR_PASSWORD`、`XUI_PANEL_URL`、`XUI_API_TOKEN` 及 `XRAY_ACCESS_LOG`。确保保留：
- `MONITOR_LOG_FILE=/var/log/xui-monitor/monitor.log`（运行日志将追加写入该文件，永不自动截断）
- `SPEED_RETENTION_DAYS=0` 与 `DOMAIN_RETENTION_DAYS=0`（永久保留完整监控历史）

### 3. 安装并启动 systemd 服务

```bash
sudo curl -fsSL "https://raw.githubusercontent.com/bupt-backup-lab/3x-ui/xui-monitor/deploy/xui-monitor.service" \
  -o /etc/systemd/system/xui-monitor.service

sudo systemctl daemon-reload
sudo systemctl enable --now xui-monitor
sudo systemctl status xui-monitor --no-pager
```

### 4. 查看与备份完整日志 / 数据

`xui-monitor` 同时保留两份日志来源：
- **文件日志**：`/var/log/xui-monitor/monitor.log`（由程序以 `O_APPEND` 追加写入，包含完整启动信息、API/日志采集异常与启动自检提示）
  ```bash
  sudo tail -n 200 -f /var/log/xui-monitor/monitor.log
  ```
- **systemd journald 日志**：
  ```bash
  sudo journalctl -u xui-monitor -n 200 -f --no-pager
  ```

如需要完整备份历史数据与日志：
```bash
# 使用 sqlite3 在线热备份（或在 stop 后直接复制 .db / -wal / -shm）
sudo sqlite3 /var/lib/xui-monitor/monitor.db ".backup '/tmp/monitor-backup.db'"
```

### 5. 手动升级

```bash
# 下载新版二进制并校验后覆盖，再重启服务；配置与数据库原封不动保留
sudo install -m 0755 /tmp/xui-monitor-linux-amd64 /usr/local/bin/xui-monitor
sudo systemctl restart xui-monitor
```

### 6. 手动卸载

```bash
sudo systemctl stop xui-monitor
sudo systemctl disable xui-monitor
sudo rm -f /etc/systemd/system/xui-monitor.service /usr/local/bin/xui-monitor
sudo systemctl daemon-reload

# 如果确认不再需要历史数据、配置和日志，再执行下面这一行彻底删除：
# sudo rm -rf /etc/xui-monitor /var/lib/xui-monitor /var/log/xui-monitor
```

---

## Nginx 反向代理子路径配置

参考模板：[`deploy/nginx-subpath.conf.example`](deploy/nginx-subpath.conf.example)

将以下规则添加到你现有的 HTTPS `server { ... }` 块中（位于 `location /` 之前），并保证子路径与 `/etc/xui-monitor/monitor.env` 中的 `MONITOR_BASE_PATH` 完全一致：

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

重载 Nginx：
```bash
sudo nginx -t && sudo systemctl reload nginx
```

---

## 暴力猴（Violentmonkey）脚本使用说明

1. 在浏览器中安装 Violentmonkey 扩展，点击「+ 新建脚本」或从 GitHub Release 下载 [`xui-monitor.user.js`](userscript/xui-monitor.user.js) 导入。
2. 登录你的 `3x-ui` 面板，点击右下角 **「📊 历史/监控」** 悬浮按钮即可使用原生的历史总流量统计与「设已用流量」功能。
3. 切换到弹窗中的 **「⚙ 监控连接设置」** 标签页，填入两项配置：
   - **`xui_monitor_url`（监控服务地址）**：你通过 Nginx 反代出来的地址，例如 `https://panel.example.com/your_secret_monitor_path`（末尾不加 `/`）。
   - **`xui_monitor_token`（监控访问密码）**：你在 `/etc/xui-monitor/monitor.env` 中设置的 `MONITOR_PASSWORD`。
   - *(注意：这两项仅用于鉴权读取外部的 `xui-monitor` 监控服务，**不是** `3x-ui` 的后台管理密码或 API Token；3x-ui 面板自身的功能直接复用你当前的浏览器登录会话。)*
4. 点击「保存并测试连接」通过后，在「📊 总览 & 设流量」表格中点击对应客户端行的 **「📈 监控」** 即可直达该客户端的 24h 速率、历史 IP（支持按需查询归属地）与访问域名视图。

---

## 完整环境变量参考

| 变量名 | 默认值 | 说明 |
| --- | --- | --- |
| `MONITOR_LISTEN` | `127.0.0.1:8090` | HTTP 监听地址 |
| `MONITOR_BASE_PATH` | `""` | 反向代理子路径前缀（如 `/your_secret_monitor_path`） |
| `MONITOR_PASSWORD` / `MONITOR_TOKEN` | `""` | 监控面板与 API 鉴权密码 |
| `MONITOR_CORS_ORIGINS` | `""` | **通常留空即可**（仅非油猴 `GM_xmlhttpRequest` 且跨域调用的普通网页才需填 Origin，逗号分隔） |
| `XUI_PANEL_URL` | **必填** | 3x-ui 面板访问地址（含自身根路径） |
| `XUI_API_TOKEN` | **必填** | 3x-ui 后台生成的 API Token |
| `XUI_INSECURE_TLS` | `false` | 若 `XUI_PANEL_URL` 为自签名 HTTPS 则设为 `true` |
| `XRAY_ACCESS_LOG` | `""` | 宿主机上的 Xray `access.log` 路径；留空则关闭域名采集 |
| `MONITOR_DB_PATH` | `./monitor.db` | SQLite 数据库路径（生产建议 `/var/lib/xui-monitor/monitor.db`） |
| `MONITOR_LOG_FILE` | `""` | 持久化日志文件路径（追加写入不截断；生产建议 `/var/log/xui-monitor/monitor.log`） |
| `TRAFFIC_INTERVAL` | `15s` | 流量与服务器状态采集周期（最低 `5s`） |
| `IP_INTERVAL` | `60s` | 在线客户端与 IP 归因轮询周期（最低 `10s`） |
| `LOG_INTERVAL` | `3s` | Xray `access.log` 增量读取周期（最低 `1s`） |
| `SPEED_BUCKET_SECONDS` | `60` | 速率曲线分桶秒数（最低 `5`） |
| `SPEED_RETENTION_DAYS` | `0` | 速率分桶保留天数（`0` = 永久保留） |
| `DOMAIN_RETENTION_DAYS` | `0` | 访问域名记录保留天数（`0` = 永久保留） |
| `TZ` | 系统时区 | 日期边界与时间戳展示时区（如 `Asia/Shanghai`） |

---

## 常见问题排查

- **域名列只看到 `1.1.1.1:53` 等 IP、看不到域名或看不到具体网页 URL？**
  1. HTTP/TLS 加密流量只会把端口和 SNI 域名暴露给代理服务器，代理看不到具体的 URL 路径与网页内容（属正常加密边界）。
  2. 请在 3x-ui 入站配置中开启 **Sniffing（嗅探）**，这样客户端发起 HTTPS / DNS 请求时才会记录域名而非纯 IP；页面内可勾选 **「隐藏纯 IP」** 来专注查看真实域名。
- **日志中出现零星未知海外 IP 与 `:3478` 端口访问，是被攻击了吗？**
  - UDP `:3478` 通常是浏览器或即时通讯工具（WhatsApp、Telegram、Zoom、Discord 等）的 **WebRTC STUN/TURN 探针**；连带出现的各类云厂商 IP 往往是正常应用的 CDN、测速节点或推送长连。
- **`XRAY_ACCESS_LOG` 配置正确但权限拒绝（Permission Denied）？**
  - 检查 `/etc/systemd/system/xui-monitor.service` 中是否存在 `ProtectHome=yes` 导致无法读取 `/root/...` 下的日志；模板及 `install.sh` 默认已设为 `ProtectHome=read-only`。
