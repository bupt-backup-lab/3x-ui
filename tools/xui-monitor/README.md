# xui-monitor

轻量级、纯 Go 静态编译的 `3x-ui` 外挂监控服务（常驻内存约 8~15 MB），数据持久化在本地 SQLite 中，内置适配手机浏览器的单页 Web 看板与 API 接口，并提供配套的暴力猴（Violentmonkey）增强脚本。

## 核心功能

* **每日流量统计 & 总和统计**：定时采集 `/panel/api/inbounds/trafficSnapshot`，首次发现客户端自动从 `/panel/api/clients/usageHistory/:email` 导入历史总计，兼容面板重置清零，按天累加统计。
* **每日 24h 网速曲线**：按固定时间桶（默认 `60s`）仅记录有流量变动的窗口，支持 `1m / 5m / 15m / 1h` 粒度切换与上传/下载双线折线图。
* **永久历史连接 IP**：定时拉取 `/panel/api/server/clientIps`（突破面板 30 分钟自动淘汰限制），永久记录每个客户端的真实 IP、首次/末次活跃时间、出现次数，并在单 IP 独占在线时段附带近似流量归因。
* **访问域名历史记录**：增量 `tail` Xray `access.log`（自动兼容 3x-ui 日志截断清理），按天与总计去重汇总目标域名与出站方式。
* **暴力猴增强脚本**：[`userscript/xui-monitor.user.js`](./userscript/xui-monitor.user.js) 可直接在 3x-ui 面板列表注入每日/总计流量与详情弹窗（含手机适配）。

---

## 快速部署（Podman + 宿主机 systemd）

### 1. 在 3x-ui 面板做好两项配置
1. **签发 API Token**：面板设置 → API Tokens → 创建一个作用域为 `admin` 的 Token。
2. **开启 Xray 访问日志与域名嗅探**（用于域名记录）：
   * 面板 Xray 配置中将 `"log"` 的 `"access"` 改为：`/etc/x-ui/xray-access.log`（利用已挂载的 `/root/docker/3xui/db:/etc/x-ui:Z`，**无需修改或重建容器**）；
   * 确保入站配置已开启 `Sniffing`（域名嗅探）。

### 2. 下载或编译二进制放到宿主机
从 GitHub Actions Artifact 下载 `xui-monitor-linux-amd64`：
```bash
mkdir -p /opt/xui-monitor
mv xui-monitor-linux-amd64 /opt/xui-monitor/xui-monitor
chmod +x /opt/xui-monitor/xui-monitor
```

### 3. 准备配置文件与 systemd 服务
```bash
cp deploy/monitor.env.example /opt/xui-monitor/monitor.env
chmod 600 /opt/xui-monitor/monitor.env
# 编辑 /opt/xui-monitor/monitor.env：填入 XUI_API_TOKEN、MONITOR_BASE_PATH、MONITOR_PASSWORD

cp deploy/xui-monitor.service /etc/systemd/system/xui-monitor.service
systemctl daemon-reload
systemctl enable --now xui-monitor
systemctl status xui-monitor
```

### 4. 配置 Nginx 子路径反代
将 [`deploy/nginx-subpath.conf.example`](./deploy/nginx-subpath.conf.example) 里的 `location` 块加入你的 Nginx `server { listen 443 ... }` 中（放在 `location /` 之前），把路径改成你在 `MONITOR_BASE_PATH` 中设置的秘密子路径，然后执行 `nginx -t && systemctl reload nginx`。

### 5. 安装暴力猴脚本（可选）
在浏览器安装 Violentmonkey / Tampermonkey 后导入 [`userscript/xui-monitor.user.js`](./userscript/xui-monitor.user.js)，打开 3x-ui 面板后点击右下角 `📊 监控设置`，填入反代地址（例如 `https://xuicorona.936889.xyz/你的子路径`）和 `MONITOR_PASSWORD` 即可。
