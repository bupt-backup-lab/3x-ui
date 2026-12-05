# xui-monitor

轻量级、纯 Go 静态编译的 `3x-ui` 外挂监控服务（常驻内存约 8~15 MB），数据持久化在本地 SQLite 中，内置适配手机浏览器的单页 Web 看板与 API 接口，并提供配套的暴力猴（Violentmonkey）增强脚本。

## 核心功能

* **每日流量统计 & 总和统计**：定时采集 `/panel/api/inbounds/trafficSnapshot`，首次发现客户端自动从 `/panel/api/clients/usageHistory/:email` 导入历史总计，兼容面板重置清零，按天累加统计。
* **每日 24h 网速曲线**：按固定时间桶（默认 `60s`）仅记录有流量变动的窗口，支持 `1m / 5m / 15m / 1h` 粒度切换与上传/下载双线折线图。
* **永久历史连接 IP**：定时拉取 `/panel/api/server/clientIps`（突破面板 30 分钟自动淘汰限制），永久记录每个客户端的真实 IP、首次/末次活跃时间、出现次数，并在单 IP 独占在线时段附带近似流量归因。
* **访问域名历史记录**：增量 `tail` Xray 访问日志（自动兼容 3x-ui 日志截断清理），按天与总计去重汇总目标域名与出站方式。
* **暴力猴增强脚本**：[`userscript/xui-monitor.user.js`](./userscript/xui-monitor.user.js) 可直接在 3x-ui 面板列表注入每日/总计流量与详情弹窗（含手机适配）。

---

## 快速部署（Podman + 宿主机 systemd）

### 1. 在 3x-ui 面板做好两项配置
1. **签发 API Token**：面板设置 → API Tokens → 创建一个作用域为 `admin` 的 Token。
2. **开启 Xray 访问日志与域名嗅探**（用于记录访问域名；若不需要域名记录可跳过）：
   * **方式 A（推荐，无需改容器挂载）**：进入 **Xray 配置 → 高级配置**（JSON 编辑器，因「基础配置」里的下拉框仅提供 `none` 和 `./access.log` 两个固定选项），找到 `"log"` 块，将 `"access": "none"` 修改为：
     `"/etc/x-ui/xray-access.log"`
     （该目录对应你在 Podman 中挂载到 `/etc/x-ui` 的宿主机目录，**无需修改或重建容器**；改完点击左上角 **「保存」** 并重启 Xray）。
   * **方式 B（使用基础配置下拉框）**：在 **Xray 配置 → 基础配置 → 日志 → 访问日志** 选择 `./access.log`（容器内工作目录为 `/app`，即 `/app/access.log`），并在 Podman Compose `volumes` 中提前创建空文件并挂载 `- /path/to/xray-access.log:/app/access.log:Z`。
   * 进入 **入站**，编辑你的入站配置，确认 **Sniffing（流量探测）** 已开启（否则日志中只会记录目标 IP 而非域名）。

### 2. 下载或编译二进制放到宿主机
从 GitHub Actions 的 `Build xui-monitor` 任务下载 `xui-monitor-linux` Artifact 中的 `xui-monitor-linux-amd64`：
```bash
mkdir -p /opt/xui-monitor
mv xui-monitor-linux-amd64 /opt/xui-monitor/xui-monitor
chmod +x /opt/xui-monitor/xui-monitor
```

### 3. 配置 `monitor.env`（所有选项均可在此文件修改）
```bash
cp deploy/monitor.env.example /opt/xui-monitor/monitor.env
chmod 600 /opt/xui-monitor/monitor.env
```

常用参数说明（改完 `systemctl restart xui-monitor` 生效）：
* `XUI_PANEL_URL`：宿主机访问 3x-ui 的地址（如 `http://127.0.0.1:<端口>/<面板根路径>`）
* `XUI_API_TOKEN`：面板签发的 `admin` API Token
* `MONITOR_LISTEN`：默认 `127.0.0.1:8090`；**刚搭好想先直接从浏览器测试，可临时设为 `0.0.0.0:8090`（放行对应防火墙端口），验证正常后再改回 `127.0.0.1:8090` 交给 Nginx**
* `MONITOR_BASE_PATH`：Nginx 子路径反代前缀（如 `/my-secret-monitor`）；直接用 IP:端口调试根路径时留空即可
* `MONITOR_PASSWORD`：Web 看板登录密码 & API Bearer Token
* `XRAY_ACCESS_LOG`：宿主机上的 Xray 访问日志路径（如 `<宿主机db挂载目录>/xray-access.log`；留空则关闭域名采集）

### 4. 注册并启动 systemd 服务
```bash
cp deploy/xui-monitor.service /etc/systemd/system/xui-monitor.service
systemctl daemon-reload
systemctl enable --now xui-monitor
systemctl status xui-monitor
```

### 5. 配置 Nginx 子路径反代
将 [`deploy/nginx-subpath.conf.example`](./deploy/nginx-subpath.conf.example) 里的 `location` 块加入你的 Nginx `server { listen 443 ... }` 中（放在 `location /` 之前），把路径改成你在 `MONITOR_BASE_PATH` 中设置的秘密子路径，然后执行 `nginx -t && systemctl reload nginx`。

### 6. 安装暴力猴脚本（可选）
在浏览器安装 Violentmonkey / Tampermonkey 后导入 [`userscript/xui-monitor.user.js`](./userscript/xui-monitor.user.js)，打开 3x-ui 面板后点击右下角 `📊 监控设置`，填入反代地址（例如 `https://你的域名/你的子路径`）和 `MONITOR_PASSWORD` 即可。
