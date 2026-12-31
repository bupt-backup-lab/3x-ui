# `mainuse` 分支修改说明与维护指南

`mainuse` 分支基于上游 `main`（`bd2afcadb`，对应 **3X-UI `v3.13.5`** + `#7928`）创建，完整整合了原 `no-ads` 分支的去广告能力、GHCR 自动构建配置，并针对 `v3.13.x` 的新增代码与测试做了全量排查和适配。

- **基准版本**：`main` (`bd2afcadb`, `v3.13.5`)
- **镜像地址**：`ghcr.io/bupt-backup-lab/3x-ui:mainuse`（推送 `mainuse` 分支时同步打 `:latest` 标签）
- **构建平台**：`linux/amd64`、`linux/arm64/v8`

---

## 一、相对 `main` 做出了哪些修改

### 1. 前端：移除赞助商广告位、页面入口与相关死代码

| 文件 / 目录 | 修改类型 | 具体说明 |
| --- | --- | --- |
| [frontend/src/pages/login/LoginPage.tsx](frontend/src/pages/login/LoginPage.tsx) | 修改 | 移除 `SponsorSlot` 导入及登录页底部的 `<SponsorSlot slot="login" variant="compact" className="login-sponsor" />` |
| [frontend/src/pages/login/LoginPage.css](frontend/src/pages/login/LoginPage.css) | 修改 | 移除 `.login-sponsor` 样式规则 |
| [frontend/src/pages/index/IndexPage.tsx](frontend/src/pages/index/IndexPage.tsx) | 修改 | 移除 `SponsorSlot` 导入及仪表盘顶部的 `<SponsorSlot slot="dashboard" />` 横幅 |
| [frontend/src/routes/panelRoutes.tsx](frontend/src/routes/panelRoutes.tsx) | 修改 | 移除 `CrownOutlined` 图标、`SponsorsPage` 懒加载及 `/sponsors` 路由，侧边栏不再显示「赞助商 / Sponsors」菜单 |
| [frontend/src/components/command-palette/CommandPalette.tsx](frontend/src/components/command-palette/CommandPalette.tsx) | 修改 | 移除 `Ctrl+K` 命令面板中 `/sponsors` 的搜索关键词映射 |
| [frontend/src/api/queryKeys.ts](frontend/src/api/queryKeys.ts) | 修改 | 移除 `sponsors` React Query 缓存键 |
| [frontend/src/styles/page-shell.css](frontend/src/styles/page-shell.css) | 修改 | 移除 `.sponsors-page` 通用页面壳层选择器 |
| [frontend/vite.config.js](frontend/vite.config.js) | 修改 | 移除本地开发代理正则中的 `sponsors` 路径转发 |
| [frontend/src/test/overview-global-range.test.tsx](frontend/src/test/overview-global-range.test.tsx) | 修改 | 适配 `v3.13.x` 新增测试：移除对已删除模块 `@/components/sponsor/SponsorSlot` 的 `vi.mock(...)` |
| `frontend/src/components/sponsor/*` | 删除 | 删除 `SponsorCard.tsx`、`SponsorCard.css`、`SponsorCard.stories.tsx`、`SponsorSlot.tsx` |
| `frontend/src/pages/sponsors/*` | 删除 | 删除 `SponsorsPage.tsx`、`SponsorsPage.css` |
| `frontend/src/api/queries/useSponsorsQuery.ts` | 删除 | 删除前端拉取 `/sponsors` 的 Query Hook |
| `frontend/src/lib/sponsors.ts` | 删除 | 删除广告位过滤、本地隐藏冷却（`localStorage`）与多语言文案选择逻辑 |
| `frontend/src/test/sponsors.test.tsx` | 删除 | 删除仅针对已移除广告组件的单元测试 |

### 2. 后端：彻底禁用外网广告拉取，同时保持 API 契约兼容

| 文件 | 修改类型 | 具体说明 |
| --- | --- | --- |
| [internal/web/service/panel/sponsor.go](internal/web/service/panel/sponsor.go) | 修改 | 移除向 `https://raw.githubusercontent.com/MHSanaei/sponsors/...` 请求 `sponsors.json` 与 Logo 图片的所有网络逻辑及内存缓存；`GetSponsors()` 固定返回空列表 `&SponsorList{Sponsors: []Sponsor{}}`，`GetSponsorLogo()` 固定返回 `ErrSponsorLogoUnknown`。保留 `Sponsor` / `SponsorList` 结构体与方法签名，确保 `/sponsors` 路由和 OpenAPI 契约测试与上游保持一致。 |
| [internal/web/service/panel/sponsor_test.go](internal/web/service/panel/sponsor_test.go) | 修改 | 替换为 `TestGetSponsorsDisabled` 与 `TestGetSponsorLogoDisabled`，验证不会产生广告数据及 Logo 读取。 |

### 3. CI/CD：适配本 Fork 的 GHCR 容器镜像构建

| 文件 | 修改类型 | 具体说明 |
| --- | --- | --- |
| [.github/workflows/docker.yml](.github/workflows/docker.yml) | 修改 | 1. 触发分支调整为 `push.branches: [mainuse]`（同时保留 `v*.*.*` 标签与 `workflow_dispatch`）；<br>2. 推送目标改为 `ghcr.io/${{ github.repository }}`，当分支为 `mainuse` 时额外打 `:latest` 标签；<br>3. 移除上游私有的 Docker Hub 登录与推送；<br>4. 构建平台精简为 `linux/amd64,linux/arm64/v8`。 |

### 4. 文档：新增本分支说明

| 文件 | 修改类型 | 具体说明 |
| --- | --- | --- |
| [MAINUSE_GUIDE.md](MAINUSE_GUIDE.md) | 新增 | 记录 `mainuse` 分支基于 `v3.13.5` 的全部改动范围、排查结论与维护方式 |

---

## 二、`v3.13.5` 全量广告排查结论

在合并到 `v3.13.5` 时已对全仓库代码进行了重新检索，确认以下边界：

1. **未新增第三方赞助商广告位**：`v3.12.0 → v3.13.5` 期间，上游没有在面板、登录页、订阅 HTML 页面或 Telegram Bot 中新增新的赞助商广告位或第三方推广外链。
2. **有意保留的非广告项**：
   - **侧边栏作者项目图标**（[frontend/src/layouts/AppSidebar.tsx](frontend/src/layouts/AppSidebar.tsx)）：保留了与文档按钮、GitHub 版本徽标并列的 `DonateButton`（`https://donate.sanaei.dev/`），与原 `no-ads` 分支策略一致。
   - **MTProto 协议的 `adTag` 字段**（如 `internal/web/service/client_bulk.go`、翻译文案中的 `mtprotoAdTag`）：这是 Telegram MTProto 代理本身的官方协议参数（由节点管理员自行选填或留空），并非面板植入广告，予以保留。
   - **OpenAPI / 路由契约定义**（`internal/web/controller/index.go`、`frontend/public/openapi.json`、`frontend/src/generated/*`）：保留 `/sponsors` 空响应契约，避免破坏路由契约测试或后续文档生成。

---

## 三、兼容性说明

- **数据库与配置完全兼容**：本分支未修改任何 SQLite / PostgreSQL 表结构、面板配置项、Xray-core 配置生成逻辑或订阅输出格式，可直接挂载原有 `/etc/x-ui/x-ui.db` 平滑升级，也可随时无缝切回官方镜像。
- **与 `xui-monitor` 协同**：`xui-monitor` 所依赖的 `/panel/api/*` 接口在 `v3.13.5` 上保持兼容，且受益于上游的 Xray 重启死锁与竞态修复。

---

## 四、后续如何同步上游更新

当 `main` 继续同步上游新版本时，推荐在 `mainuse` 分支使用变基或合并方式跟进：

```bash
git checkout main
git pull origin main

git checkout mainuse
git rebase main
# 若不喜欢强制推送，也可用: git merge main
```

若发生冲突，遵循以下规则即可：
- 已删除的 `frontend/src/components/sponsor/*`、`frontend/src/pages/sponsors/*` 若与上游改动冲突，执行 `git rm` 保持删除。
- `IndexPage.tsx`、`LoginPage.tsx`、`panelRoutes.tsx`、`CommandPalette.tsx`、`overview-global-range.test.tsx` 保持不引入 `SponsorSlot` 与 `/sponsors` 路由。
- `internal/web/service/panel/sponsor.go` 保持空返回、无外网请求。
- `.github/workflows/docker.yml` 保留 `mainuse` 分支触发与 `ghcr.io/${{ github.repository }}` 推送配置。

---

## 五、Podman 容器升级指南（含 systemd 托管场景）

从旧版本（如 `3.12` / `no-ads`）升级到 `ghcr.io/bupt-backup-lab/3x-ui:mainuse` 时，**先确认容器是否由 `systemd` 托管**。若由 `systemd` 托管，必须先通过 `systemctl stop` 停服，再更新镜像与启动，避免 `Restart=always` 自动拉起旧容器或与 `podman compose up` 产生端口/名称冲突。

### 1. 查找与确认当前服务

```bash
# 查看容器名称、状态与主进程 PID
podman ps -a --format "table {{.Names}}\t{{.Status}}\t{{.Pid}}"

# 用查到的 PID 反查所属 systemd 服务名（rootless 环境加 --user）
systemctl status <PID>

# 或直接搜索包含 podman 的服务文件
ls -la /etc/systemd/system/*.service 2>/dev/null
grep -rn "podman" /etc/systemd/system/ ~/.config/systemd/user/ 2>/dev/null
```

查看服务文件里的 `ExecStart=` 启动模式（以系统级服务 `/etc/systemd/system/container-3xui.service` 为例；用户级服务请改用 `systemctl --user`）：

```bash
cat /etc/systemd/system/container-3xui.service
```

### 2. 场景 A：`podman generate systemd --new`（`ExecStart=` 为 `podman run --rm --replace ...`）

这是 Podman 4.x 常见模式：容器由 `systemd` 在启动时按服务文件里的 `podman run` 参数现拉现建，**升级后不需要、也不应再运行 `podman compose up`**。

```bash
# 1. 停止服务（ExecStopPost 会自动清理旧容器）
systemctl stop container-3xui.service

# 2. 查看数据库挂载路径并备份 SQLite 数据库
podman inspect <容器名> --format '{{json .Mounts}}'
cp -a /path/to/3xui/db/x-ui.db /path/to/3xui/db/x-ui.db.bak.$(date +%F)

# 3. 拉取 mainuse 新镜像
podman pull ghcr.io/bupt-backup-lab/3x-ui:mainuse

# 4. 更新 .service 文件中的镜像标签（若原本为 :latest 可跳过）
sed -i 's|ghcr.io/bupt-backup-lab/3x-ui:no-ads|ghcr.io/bupt-backup-lab/3x-ui:mainuse|' /etc/systemd/system/container-3xui.service
grep '3x-ui' /etc/systemd/system/container-3xui.service

# 5. 重载配置并启动服务
systemctl daemon-reload
systemctl start container-3xui.service
systemctl status container-3xui.service
```

> 可选：如果当初保留了 `docker-compose.yml` 作为留档模板，可同步把其中的 `image:` 改为 `ghcr.io/bupt-backup-lab/3x-ui:mainuse`，但日常启停统一只用 `systemctl start/stop/restart container-3xui.service`。

### 3. 场景 B：`podman generate systemd` 未加 `--new`（`ExecStart=` 为 `podman start ...`）

此模式下 `systemd` 绑定固定容器（或容器 ID），需先停服并按原参数重建同名容器：

```bash
# 1. 先检查并记录原容器的挂载、端口与环境变量
podman inspect <容器名>

# 2. 停止服务并备份数据库
systemctl stop <service-name>
cp -a /path/to/3xui/db/x-ui.db /path/to/3xui/db/x-ui.db.bak.$(date +%F)

# 3. 拉取新镜像并重建同名容器（仅 create，交由 systemd 启动）
podman pull ghcr.io/bupt-backup-lab/3x-ui:mainuse
podman rm <容器名>
podman create --name <容器名> <原网络/端口/挂载/环境变量参数> ghcr.io/bupt-backup-lab/3x-ui:mainuse

# 注：若 ExecStart= 写死的是旧容器哈希 ID 而非容器名，需重新生成服务文件并重载：
# podman generate systemd --name <容器名> --files
# mv container-<容器名>.service /etc/systemd/system/<service-name>
# systemctl daemon-reload

# 4. 启动服务
systemctl start <service-name>
systemctl status <service-name>
```

### 4. 场景 C：未用 systemd，纯 `podman compose` 或 `podman run`

- **`podman compose`**：将 `compose.yml` 中的 `image:` 改为 `ghcr.io/bupt-backup-lab/3x-ui:mainuse`，备份 `x-ui.db` 后执行 `podman compose pull && podman compose up -d`。
- **手动 `podman run`**：备份 `x-ui.db` → `podman pull ghcr.io/bupt-backup-lab/3x-ui:mainuse` → `podman stop <容器名> && podman rm <容器名>` → 用原参数与新镜像重新 `podman run -d ...`。

### 5. 升级后检查与清理

```bash
# 查看面板日志与内存占用（若限制了 -m 256m，建议确认内存余量）
podman logs --tail 50 <容器名>
podman stats --no-stream <容器名>

# 如部署了 xui-monitor，确认其已自动重连面板
systemctl status xui-monitor.service
journalctl -u xui-monitor.service -n 20 --no-pager

# 确认面板版本、入站与订阅一切正常后，清理旧镜像
podman image prune -f
```

