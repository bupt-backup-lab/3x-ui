# 3x-ui 去广告分支（`no-ads`）说明与轻量级 Podman 部署指南

本分支（`no-ads`）在官方 [MHSanaei/3x-ui](https://github.com/MHSanaei/3x-ui) 的基础上移除了面板内置广告，并配置了 GitHub Actions 自动构建镜像推送至 GitHub Packages（GHCR）：

- 镜像地址：`ghcr.io/bupt-backup-lab/3x-ui:no-ads`（同时打有 `:latest` 标签）
- 支持架构：`linux/amd64`、`linux/arm64/v8`

---

## 一、兼容性与数据库说明

1. **完全兼容官方版本**
   - 本分支**没有改动**数据库结构（Schema）、面板设置项、Xray 核心配置、订阅输出或任何代理协议逻辑。
   - 你可以直接挂载官方版留下的 `/etc/x-ui/x-ui.db` 启动；日后若想切回官方镜像（`ghcr.io/mhsanaei/3x-ui`），也能无缝兼容。
2. **不需要使用大数据库（PostgreSQL）**
   - 3x-ui **默认使用内置轻量级 SQLite**（单文件 `/etc/x-ui/x-ui.db`），零额外数据库进程、内存占用极低。
   - 仓库中 `docker-compose.yml` 里的 `postgres` 服务带有 `profiles: ["postgres"]`，仅在你显式启用 `--profile postgres` 且设置 `XUI_DB_TYPE=postgres` 时才会使用，**日常轻量运行完全不需要它**。

---

## 二、本分支具体修改了什么

核心代码变更（提交 `7381a890`）：

1. **移除前端广告位与页面入口**
   - `frontend/src/pages/login/LoginPage.tsx`、`LoginPage.css`：移除登录页底部的 `<SponsorSlot slot="login" />` 广告卡片及样式。
   - `frontend/src/pages/index/IndexPage.tsx`：移除仪表盘顶部的 `<SponsorSlot slot="dashboard" />` 横幅广告。
   - `frontend/src/routes/panelRoutes.tsx`、`frontend/src/components/command-palette/CommandPalette.tsx`：移除侧边栏「赞助商 / Sponsors」菜单路由及 `Ctrl+K` 命令面板中的对应条目。
   - 删除未再使用的前端广告组件、页面、Query Hook、工具函数、样式和对应测试：`frontend/src/components/sponsor/`、`frontend/src/pages/sponsors/`、`frontend/src/api/queries/useSponsorsQuery.ts`、`frontend/src/lib/sponsors.ts`、`frontend/src/test/sponsors.test.tsx`，并清理 `frontend/src/api/queryKeys.ts`、`frontend/src/styles/page-shell.css`、`frontend/vite.config.js` 中的相关引用。
2. **禁用后端外网广告请求**
   - `internal/web/service/panel/sponsor.go`：移除从 `https://raw.githubusercontent.com/MHSanaei/sponsors/...` 拉取广告 JSON 与 Logo 的全部网络逻辑；`GetSponsors()` 固定返回空列表，`GetSponsorLogo()` 固定返回 `ErrSponsorLogoUnknown`。
   - `internal/web/service/panel/sponsor_test.go`：更新单元测试以验证禁用行为（保留 `Sponsor` / `SponsorList` 结构体与 `/sponsors` 空响应，以确保 OpenAPI 文档生成和路由契约测试与上游保持兼容）。
3. **适配本 Fork 的 GitHub Packages 构建**
   - `.github/workflows/docker.yml`：
     - 推送到 `no-ads` 分支、推送 `v*.*.*` 标签或手动触发 `workflow_dispatch` 时自动构建。
     - 推送目标改为 `ghcr.io/${{ github.repository }}`（生成 `:no-ads` 和 `:latest` 标签），移除上游私有的 Docker Hub 推送步骤。
     - 构建平台调整为常用的 `linux/amd64,linux/arm64/v8`，缩短构建耗时。

---

## 三、上游更新时如何维护与升级

### 1. 同步上游仓库代码（在本地 Git 仓库操作）

首次操作时添加上游远程仓库：

```bash
git remote add upstream https://github.com/MHSanaei/3x-ui.git
```

当上游发布新版本或更新时，建议先同步 `main` 分支，再将 `no-ads` 变基（或合并）到最新的 `upstream/main`：

```bash
# 1. 拉取上游最新代码
git fetch upstream

# 2. 更新 fork 的 main 分支（可选，保持同步）
git checkout main
git merge --ff-only upstream/main
git push origin main

# 3. 将 no-ads 分支基于最新 upstream/main 重新变基（推荐，历史清晰）
git checkout no-ads
git rebase upstream/main
```

> **如果不习惯 `rebase` 强推**，也可以在第 3 步改用 `git merge upstream/main`（无需 `--force-with-lease`）。

#### 遇到冲突怎么处理？
绝大多数上游更新（Xray 升级、协议修复、常规 UI 改进）不会冲突；若上游恰好改动了广告或发布流程，只需按以下原则保留即可：
- `LoginPage.tsx` / `IndexPage.tsx` / `panelRoutes.tsx` / `CommandPalette.tsx`：继续保持**不引入、不渲染** `SponsorSlot` 和 `/sponsors` 路由。
- 若上游修改了已删除的 `frontend/src/components/sponsor/*` 或 `frontend/src/pages/sponsors/*` 导致删除冲突：直接执行 `git rm` 保持删除状态。
- `internal/web/service/panel/sponsor.go` / `sponsor_test.go`：保持 `GetSponsors()` 返回空列表、不发外网请求。
- `.github/workflows/docker.yml`：保留推送到 `ghcr.io/${{ github.repository }}` 与 `no-ads` 分支触发规则。

解决完后推送到 GitHub：

```bash
# rebase 方式：
git push --force-with-lease origin no-ads

# 如果用的是 merge 方式：
# git push origin no-ads
```

推送成功后，GitHub Actions 会自动重新构建镜像并覆盖更新 `ghcr.io/bupt-backup-lab/3x-ui:no-ads`（和 `:latest`）。

### 2. 宿主机容器升级步骤

等 GitHub Actions 构建完成后，在服务器上执行：

```bash
# 1. 备份 SQLite 数据库（好习惯）
cp -a ./db/x-ui.db ./db/x-ui.db.bak.$(date +%F)

# 2. 拉取最新镜像
podman pull ghcr.io/bupt-backup-lab/3x-ui:no-ads

# 3. 用新镜像重建容器（数据在 ./db 中，不会丢失）
podman stop 3x-ui && podman rm 3x-ui
# 然后重新运行下方的 podman run 命令（或 podman compose up -d）
```

---

## 四、Podman + 桥接网络 + 宿主机原生 Nginx 轻量运行方案

你宿主机上已有原生 Nginx 且不想跑大数据库，这种架构非常合理、轻量且安全：
- **数据库**：只挂载 `./db/:/etc/x-ui/`，使用默认 SQLite（无 Postgres 容器）。
- **TLS 证书**：由宿主机原生 Nginx 统一终结 HTTPS，容器内面板只跑纯 HTTP，**无需**在容器内用 `acme.sh` 申请证书，因此可省略 `cert/` 和 `acme/` 挂载（如未来要在容器内自签或让 Xray 直接读证书，再挂载 `./cert/:/root/cert/` 即可）。
- **端口暴露**：面板端口 `2053` **仅映射给宿主机本地回环** `-p 127.0.0.1:2053:2053`，不直接暴露在公网，由宿主机 Nginx 反代；代理入站端口再按需映射出去。
- **权限与 Fail2ban 轻量化**：
  - 如果你不需要容器内 `fail2ban`（面板已有 Nginx 保护，或宿主机自带防火墙/fail2ban），建议设置 `XUI_ENABLE_FAIL2BAN=false`，这样**可以完全去掉** `--cap-add NET_ADMIN` 和 `--cap-add NET_RAW`，容器更轻量、Rootless Podman 也更容易运行。
  - 如果你希望保留 3x-ui 的「客户端 IP 数量限制自动封禁」功能，则保留 `XUI_ENABLE_FAIL2BAN=true` 并加上 `--cap-add=NET_ADMIN --cap-add=NET_RAW`。

### 方式 A：直接使用 `podman run`（桥接网络）

```bash
mkdir -p ./db

podman run -d \
  --name 3x-ui \
  --network bridge \
  --restart unless-stopped \
  --memory 256m \
  -p 127.0.0.1:2053:2053 \
  -p 8443:8443/tcp \
  -p 8443:8443/udp \
  -v "$PWD/db:/etc/x-ui:Z" \
  -e TZ=Asia/Shanghai \
  -e XRAY_VMESS_AEAD_FORCED=false \
  -e XUI_ENABLE_FAIL2BAN=false \
  -e XUI_SKIP_HSTS=true \
  -e XUI_GOGC=75 \
  ghcr.io/bupt-backup-lab/3x-ui:no-ads
```

**参数说明：**
- `--network bridge`：显式使用 Podman 桥接网络（默认即桥接；Rootless 下通常为 `pasta` / `slirp4netns` + 网桥）。
- `--memory 256m` + `XUI_GOGC=75`：轻量级内存控制。面板会自动识别 cgroup 内存上限并设置 Go 软限制（约 90%），`XUI_GOGC=75` 可进一步减少内存驻留；如果节点流量很大或开了较多入站，可放宽到 `384m` 或 `512m`。
- `-p 127.0.0.1:2053:2053`：只允许宿主机本地（即原生 Nginx）访问面板端口。若开启了独立订阅端口（如 `2096`），同样加一行 `-p 127.0.0.1:2096:2096` 交给 Nginx 反代。
- `-p 8443:8443/tcp` 等：替换为你实际的 Xray 入站端口（按需增减；纯 TCP 协议只需 `/tcp`，Hysteria2 / TUIC / WireGuard / AmneziaWG 需映射 `/udp`）。
- `-v "$PWD/db:/etc/x-ui:Z"`：如果宿主机**未开启 SELinux**（如 Debian/Ubuntu 默认状态），去掉 `:Z` 写成 `-v "$PWD/db:/etc/x-ui"` 即可；RHEL/CentOS/Fedora 开启了 SELinux 时保留 `:Z`。
- `-e XUI_SKIP_HSTS=true`：因为 HTTPS 由宿主机 Nginx 负责，跳过面板自身输出 HSTS 头，避免与 Nginx 重复或冲突。

### 方式 B：精简版 `compose.yml`（适用于 `podman compose` / `docker compose`）

如果你习惯用 Compose 文件管理，可以用下面这份去掉 `postgres` 和冗余功能的精简配置：

```yaml
services:
  3xui:
    image: ghcr.io/bupt-backup-lab/3x-ui:no-ads
    container_name: 3xui_app
    network_mode: bridge
    mem_limit: 256m
    # 若需启用 XUI_ENABLE_FAIL2BAN=true，再取消下面两行注释：
    # cap_add:
    #   - NET_ADMIN
    #   - NET_RAW
    volumes:
      - ./db:/etc/x-ui:Z   # 非 SELinux 系统（如 Ubuntu/Debian）可去掉 :Z
    environment:
      TZ: "Asia/Shanghai"
      XRAY_VMESS_AEAD_FORCED: "false"
      XUI_ENABLE_FAIL2BAN: "false"
      XUI_SKIP_HSTS: "true"
      XUI_GOGC: "75"
      # XUI_PORT: "2053"
      # XUI_INIT_WEB_BASE_PATH: "/panel/"
    ports:
      # 仅向宿主机本机暴露面板（交由宿主机原生 Nginx 反代）
      - "127.0.0.1:2053:2053"
      # 若启用了独立订阅端口，取消注释并按实际端口修改：
      # - "127.0.0.1:2096:2096"
      # 下方按需添加你的代理入站端口：
      - "8443:8443/tcp"
      - "8443:8443/udp"
    restart: unless-stopped
```

---

## 五、宿主机原生 Nginx 配置与桥接网络注意事项

### 1. Nginx 反向代理配置示例

3x-ui 面板使用 **WebSocket**（`/ws`）实时推送状态，Nginx 必须正确透传 `Upgrade` 和 `Connection` 请求头。

假设你的域名是 `panel.example.com`，面板开启了 Web 基础路径（例如 `/mypanel/`，强烈建议保留非 `/` 的基础路径作为安全纵深防御）：

```nginx
server {
    listen 80;
    server_name panel.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl http2;
    server_name panel.example.com;

    ssl_certificate     /etc/letsencrypt/live/panel.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/panel.example.com/privkey.pem;

    # 面板反代（若面板未设置 basePath 即为 /，则把下面改为 location /）
    location /mypanel/ {
        proxy_pass http://127.0.0.1:2053;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    # 可选：若启用了订阅功能且订阅路径为 /sub/（默认端口 2096）
    # location /sub/ {
    #     proxy_pass http://127.0.0.1:2096;
    #     proxy_http_version 1.1;
    #     proxy_set_header Host $host;
    #     proxy_set_header X-Real-IP $remote_addr;
    #     proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    #     proxy_set_header X-Forwarded-Proto $scheme;
    # }
}
```

### 2. 桥接网络下 `可信代理 CIDR` 与 `真实客户端 IP` 的注意点

1. **宿主机 Nginx 访问桥接容器时的源 IP**
   - 在 **Podman 桥接网络**下，宿主机 Nginx 请求 `127.0.0.1:2053` 时，容器内 3x-ui 看到的 TCP 来源地址通常是 **网桥网关或 NAT 地址**（例如 rootful Podman 常见为 `10.88.0.1`，rootless `pasta` / `slirp4netns` 常见为 `169.254.1.2` 或 `10.0.2.2`），而不是 `127.0.0.1`。
   - 而 3x-ui 默认的「可信代理 CIDR（`trustedProxyCidrs`）」仅为 `127.0.0.1/32,::1/128`。如果来源不在可信列表中，面板会忽略 Nginx 传递的 `X-Real-IP` / `X-Forwarded-For` / `X-Forwarded-Host`，导致：
     - 登录日志与失败限流将所有访问都识别为同一个网桥网关 IP；
     - 订阅链接或分享链接的 Host 可能无法正确识别为反代域名。
   - **解决方法**：首次通过 Nginx 登录面板后，查看容器日志确认连接来源 IP（`podman logs 3x-ui`），然后在面板 **「面板设置 → 安全设置 → 可信代理 CIDR」** 中把对应的网桥网段加上（例如 `127.0.0.1/32,::1/128,10.88.0.0/16,10.0.2.0/24,169.254.0.0/16`，按你宿主机实际使用的网络模式填即可）。
2. **Nginx 反代 Xray 传输（WS / gRPC / XHTTP）时**
   - 如果宿主机 443 端口已被原生 Nginx 占用，想让某个 Xray 入站走 Nginx 443 端口（如 WebSocket / XHTTP / gRPC），只需让容器内 Xray 监听一个回环映射端口（如 `-p 127.0.0.1:10086:10086`），在 Nginx 中按对应路径 `proxy_pass http://127.0.0.1:10086;` 即可。
   - 如果要用 **VLESS + REALITY** 走 443 端口：由于 REALITY 需要自己做 TLS 握手伪装，不能经过 Nginx HTTP 终结，此时可让代理走其他端口（如 `8443`），或用宿主机 Nginx 的 `stream`（四层 SNI 分流）将非面板域名的流量转发给容器内 REALITY 端口。
