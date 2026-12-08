#!/usr/bin/env bash
set -euo pipefail

# xui-monitor 管理脚本（支持一键安装 / 升级 / 卸载 / 查看状态与完整日志）
# 用法示例：
#   bash install.sh install
#   bash install.sh update
#   bash install.sh uninstall [--purge]
#   bash install.sh status | logs | restart

BIN_PATH="/usr/local/bin/xui-monitor"
CONF_DIR="/etc/xui-monitor"
ENV_FILE="${CONF_DIR}/monitor.env"
DATA_DIR="/var/lib/xui-monitor"
LOG_DIR="/var/log/xui-monitor"
LOG_FILE="${LOG_DIR}/monitor.log"
SERVICE_PATH="/etc/systemd/system/xui-monitor.service"

ACTION="install"
DEFAULT_REPO="bupt-backup-lab/3x-ui"
REPO="${XUI_MONITOR_REPO:-${DEFAULT_REPO}}"
TAG="${XUI_MONITOR_TAG:-xui-monitor-latest}"
LOCAL_BIN=""
PURGE="false"
SHOW_FILE_LOG="false"
TMP_WORK_DIR=""

cleanup_tmp() {
  if [[ -n "${TMP_WORK_DIR:-}" && -d "${TMP_WORK_DIR:-}" ]]; then
    rm -rf "${TMP_WORK_DIR}"
  fi
}
trap cleanup_tmp EXIT

info()  { printf '\033[1;34m[INFO]\033[0m %s\n' "$*"; }
ok()    { printf '\033[1;32m[OK]\033[0m %s\n' "$*"; }
warn()  { printf '\033[1;33m[WARN]\033[0m %s\n' "$*"; }
err()   { printf '\033[1;31m[ERR]\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
xui-monitor 安装与管理脚本

子命令:
  install            安装二进制、配置目录、日志目录与 systemd 服务（默认）
  update             仅更新二进制并重启服务（完整保留配置、SQLite 数据库与历史日志）
  uninstall          停止并卸载 systemd 服务与二进制（默认保留数据与日志）
  status             查看服务运行状态、数据库与日志文件占用
  logs               查看实时 systemd 日志（加 --file 则追踪文件日志）
  restart            重启 xui-monitor 服务

选项:
  --repo OWNER/REPO  GitHub 仓库（默认: bupt-backup-lab/3x-ui；也可用环境变量 XUI_MONITOR_REPO）
  --tag TAG          Release 标签（默认: xui-monitor-latest）
  --local-bin PATH   使用本地已下载/编译的二进制（离线安装/升级）
  --purge            与 uninstall 联用，同时删除配置、SQLite 数据库和日志文件
  --file             与 logs 联用，追踪 /var/log/xui-monitor/monitor.log
  -h, --help         显示帮助
EOF
}

if [[ $# -gt 0 ]]; then
  case "$1" in
    install|update|uninstall|status|logs|restart)
      ACTION="$1"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
  esac
fi

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo)       REPO="${2:-}"; shift 2 ;;
    --tag)        TAG="${2:-}"; shift 2 ;;
    --local-bin)  LOCAL_BIN="${2:-}"; shift 2 ;;
    --purge)      PURGE="true"; shift ;;
    --file)       SHOW_FILE_LOG="true"; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            err "未知参数: $1（使用 --help 查看用法）" ;;
  esac
done

require_root() {
  if [[ "$(id -u)" -ne 0 ]]; then
    err "请使用 root 权限或 sudo 运行此脚本"
  fi
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) err "不支持的 CPU 架构: $(uname -m)（目前提供 linux-amd64 / linux-arm64）" ;;
  esac
}

normalize_repo_and_tag() {
  local raw="$REPO"
  raw="${raw#https://github.com/}"
  raw="${raw#http://github.com/}"
  raw="${raw#github.com/}"
  raw="${raw#/}"
  if [[ "$raw" =~ ^([^/]+/[^/]+)/releases/tag/([^/?#]+) ]]; then
    REPO="${BASH_REMATCH[1]}"
    if [[ "$TAG" == "xui-monitor-latest" || -z "$TAG" ]]; then
      TAG="${BASH_REMATCH[2]}"
    fi
  elif [[ "$raw" =~ ^([^/]+/[^/]+) ]]; then
    REPO="${BASH_REMATCH[1]}"
  fi
  REPO="${REPO%.git}"
  REPO="${REPO%/}"
}

auto_detect_repo() {
  if [[ -n "$REPO" ]]; then
    normalize_repo_and_tag
    return
  fi
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    local remote
    remote="$(git config --get remote.origin.url || true)"
    if [[ "$remote" =~ github\.com[:/]([^/]+/[^/.]+)(\.git)?$ ]]; then
      REPO="${BASH_REMATCH[1]}"
      info "已从当前 git 仓库自动识别 GitHub 仓库: ${REPO}"
    fi
  fi
}

download_binary() {
  local arch asset base_url tmpdir
  arch="$(detect_arch)"
  asset="xui-monitor-linux-${arch}"
  TMP_WORK_DIR="$(mktemp -d)"
  tmpdir="$TMP_WORK_DIR"

  if [[ -n "$LOCAL_BIN" ]]; then
    [[ -f "$LOCAL_BIN" ]] || err "找不到本地二进制文件: $LOCAL_BIN"
    cp -f "$LOCAL_BIN" "${tmpdir}/${asset}"
  else
    auto_detect_repo
    [[ -n "$REPO" ]] || err "请通过 --repo OWNER/REPO 指定 GitHub 仓库，或使用 --local-bin 指定本地二进制路径"
    base_url="https://github.com/${REPO}/releases/download/${TAG}"
    info "正在下载 ${base_url}/${asset} ..."
    curl -fL --retry 3 -o "${tmpdir}/${asset}" "${base_url}/${asset}"
    if command -v od >/dev/null 2>&1 && [[ "$(od -An -tx1 -N4 "${tmpdir}/${asset}" | tr -d ' \r\n')" != "7f454c46" ]]; then
      err "下载的文件不是有效的 Linux 可执行程序（可能仓库/标签路径有误或返回了 HTML 网页），请检查 --repo (${REPO}) 与 --tag (${TAG})"
    fi
    if curl -fsSL -o "${tmpdir}/SHA256SUMS.txt" "${base_url}/SHA256SUMS.txt"; then
      info "正在校验 SHA256..."
      local sum_line
      sum_line="$(grep -E "^[0-9a-fA-F]{64}[[:space:]]+(\./)?${asset}\$" "${tmpdir}/SHA256SUMS.txt" || true)"
      if [[ -z "$sum_line" ]]; then
        err "SHA256SUMS.txt 中未找到 ${asset} 的有效校验行，请检查 Release 资源是否完整"
      fi
      (cd "$tmpdir" && printf '%s\n' "$sum_line" | sha256sum -c -)
    else
      warn "未找到 SHA256SUMS.txt，跳过校验"
    fi
  fi

  install -m 0755 "${tmpdir}/${asset}" "$BIN_PATH"
  rm -rf "$tmpdir"
  TMP_WORK_DIR=""
  ok "已安装二进制至 ${BIN_PATH}"
}

write_default_env_if_missing() {
  mkdir -p "$CONF_DIR" "$DATA_DIR" "$LOG_DIR"
  chmod 750 "$CONF_DIR" "$DATA_DIR" "$LOG_DIR"

  if [[ -f "$ENV_FILE" ]]; then
    info "检测到已有配置文件 ${ENV_FILE}，保留原配置不覆盖"
    return
  fi

  local script_dir=""
  if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  fi

  if [[ -n "$script_dir" && -d "${script_dir}/.git" && -f "${script_dir}/deploy/monitor.env.example" ]]; then
    cp "${script_dir}/deploy/monitor.env.example" "$ENV_FILE"
  elif [[ -n "$REPO" ]]; then
    curl -fsSL "https://github.com/${REPO}/releases/download/${TAG}/monitor.env.example" -o "$ENV_FILE" || true
  fi

  if [[ ! -s "$ENV_FILE" ]]; then
    cat > "$ENV_FILE" <<'EOF'
# xui-monitor 核心配置（chmod 600）
MONITOR_LISTEN=127.0.0.1:8090
MONITOR_BASE_PATH=/your_secret_monitor_path
MONITOR_PASSWORD=请修改为强密码
# 建议留空（监控页面同域名反代及油猴 GM_xmlhttpRequest 均无需设置）
MONITOR_CORS_ORIGINS=

XUI_PANEL_URL=http://127.0.0.1:2053/your_3xui_base_path
XUI_API_TOKEN=你的3xui后台APIToken
XUI_INSECURE_TLS=false

XRAY_ACCESS_LOG=/root/docker/3xui/logs/access.log
MONITOR_DB_PATH=/var/lib/xui-monitor/monitor.db
MONITOR_LOG_FILE=/var/log/xui-monitor/monitor.log

TRAFFIC_INTERVAL=15s
IP_INTERVAL=60s
LOG_INTERVAL=3s
SPEED_BUCKET_SECONDS=60
SPEED_RETENTION_DAYS=0
DOMAIN_RETENTION_DAYS=0
TZ=Asia/Shanghai
EOF
  fi

  chmod 600 "$ENV_FILE"
  ok "已生成默认配置文件: ${ENV_FILE}（权限 600）"
}

write_systemd_service() {
  cat > "$SERVICE_PATH" <<EOF
[Unit]
Description=3x-ui Lightweight Traffic & Behavior Monitor (xui-monitor)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
EnvironmentFile=${ENV_FILE}
ExecStart=${BIN_PATH}
Restart=always
RestartSec=3s
StandardOutput=journal
StandardError=journal
LimitNOFILE=65536
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ReadWritePaths=${DATA_DIR} ${LOG_DIR}
ProtectHome=read-only

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  ok "已写入 systemd 服务: ${SERVICE_PATH}"
}

cmd_install() {
  require_root
  download_binary
  write_default_env_if_missing
  write_systemd_service
  systemctl enable xui-monitor
  systemctl restart xui-monitor

  echo ""
  ok "xui-monitor 安装并启动完成！"
  echo "接下来请检查/修改配置："
  echo "  1) 编辑配置: nano ${ENV_FILE}"
  echo "     - 填写 XUI_PANEL_URL（含 3x-ui 根路径）与 XUI_API_TOKEN"
  echo "     - 设置强密码 MONITOR_PASSWORD 与随机子路径 MONITOR_BASE_PATH"
  echo "     - 确认 XRAY_ACCESS_LOG 指向宿主机实际 access.log（如 /root/docker/3xui/logs/access.log）"
  echo "     - 如需读取容器外路径且文件在 /root 下，请在 service 中保持 ProtectHome=read-only（已默认配置）"
  echo "  2) 修改配置后重启: systemctl restart xui-monitor"
  echo "  3) 查看运行日志:   journalctl -u xui-monitor -n 100 -f  或  tail -f ${LOG_FILE}"
}

cmd_update() {
  require_root
  if [[ -f "$BIN_PATH" ]]; then
    cp -f "$BIN_PATH" "${BIN_PATH}.bak"
    info "已备份当前版本至 ${BIN_PATH}.bak（如需快速回退可恢复此文件）"
  fi
  download_binary
  if [[ -f "$SERVICE_PATH" ]]; then
    systemctl restart xui-monitor
    ok "xui-monitor 已升级/切换至 ${TAG} 并重启（原有配置、数据库与历史日志均已保留）"
  else
    warn "未检测到 systemd 服务文件，正在补充安装服务..."
    write_default_env_if_missing
    write_systemd_service
    systemctl enable --now xui-monitor
  fi
}

cmd_uninstall() {
  require_root
  if systemctl list-unit-files | grep -q '^xui-monitor\.service'; then
    info "停止并禁用 xui-monitor 服务..."
    systemctl stop xui-monitor || true
    systemctl disable xui-monitor || true
  fi

  if [[ -f "$SERVICE_PATH" ]]; then
    rm -f "$SERVICE_PATH"
    systemctl daemon-reload
    ok "已删除 systemd 服务文件: ${SERVICE_PATH}"
  fi

  if [[ -f "$BIN_PATH" ]]; then
    rm -f "$BIN_PATH"
    ok "已删除二进制文件: ${BIN_PATH}"
  fi

  if [[ "$PURGE" == "true" ]]; then
    rm -rf "$CONF_DIR" "$DATA_DIR" "$LOG_DIR"
    ok "已彻底清理配置(${CONF_DIR})、数据库(${DATA_DIR})及日志(${LOG_DIR})"
  else
    warn "已保留配置(${CONF_DIR})、数据库(${DATA_DIR})和完整日志(${LOG_DIR})。如需一并删除请加 --purge"
  fi
}

cmd_status() {
  if [[ -x "$BIN_PATH" ]]; then
    echo "当前版本: $("$BIN_PATH" -version 2>/dev/null || echo '未知 (<= v2.4.0)')"
  fi
  if command -v systemctl >/dev/null 2>&1; then
    systemctl status xui-monitor --no-pager || true
  fi
  echo ""
  echo "文件占用情况:"
  ls -lh "$BIN_PATH" "${BIN_PATH}.bak" "$ENV_FILE" "$LOG_FILE" "${DATA_DIR}/monitor.db"* 2>/dev/null || true
}

cmd_logs() {
  if [[ "$SHOW_FILE_LOG" == "true" ]]; then
    [[ -f "$LOG_FILE" ]] || err "文件日志尚不存在: ${LOG_FILE}"
    tail -n 100 -f "$LOG_FILE"
  else
    journalctl -u xui-monitor -n 100 -f --no-pager
  fi
}

cmd_restart() {
  require_root
  systemctl restart xui-monitor
  ok "xui-monitor 已重启"
}

case "$ACTION" in
  install)   cmd_install ;;
  update)    cmd_update ;;
  uninstall) cmd_uninstall ;;
  status)    cmd_status ;;
  logs)      cmd_logs ;;
  restart)   cmd_restart ;;
  *)         usage; exit 1 ;;
esac
