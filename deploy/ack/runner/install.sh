#!/usr/bin/env bash
# LoopForge Runner 安装脚本（在 ECS 执行机上以 root 运行）
#
# 它做四件事：检查 Docker、从平台下载 Runner 二进制、写 /etc/loopforge/runner.env、
# 安装并启动 systemd 服务。不安装 Docker，不覆盖已存在的配置。
#
# 用法（把本文件拷到 ECS 上，与 agentflow-runner.service 放在同一目录，然后以 root 运行）：
#   SERVER_URL=http://loopforge-internal.example.com \
#   BOOTSTRAP_TOKEN=<平台 AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN> \
#   ISOLATED_IMAGE=registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3 \
#   bash install.sh
#
# 可选：RUNNER_NAME、LABELS、CONCURRENCY、WORKSPACE_ROOT、BROWSER_IMAGE。
set -euo pipefail

SERVER_URL="${SERVER_URL:?必须设置 SERVER_URL（平台内网地址，且沙箱容器能访问）}"
BOOTSTRAP_TOKEN="${BOOTSTRAP_TOKEN:?必须设置 BOOTSTRAP_TOKEN（与平台 AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN 相同）}"
ISOLATED_IMAGE="${ISOLATED_IMAGE:?必须设置 ISOLATED_IMAGE（与平台版本一致的沙箱镜像）}"
BROWSER_IMAGE="${BROWSER_IMAGE:-$ISOLATED_IMAGE}"
RUNNER_NAME="${RUNNER_NAME:-$(hostname -s)}"
LABELS="${LABELS:-cloud}"
CONCURRENCY="${CONCURRENCY:-4}"
WORKSPACE_ROOT="${WORKSPACE_ROOT:-/data/loopforge/workspaces}"
STATE_DIR="${STATE_DIR:-/var/lib/loopforge-runner}"
CLI_ROOT="${CLI_ROOT:-/data/loopforge/cli}"

fail() { printf '✗ %s\n' "$1" >&2; exit 1; }
info() { printf '· %s\n' "$1"; }

[[ "$(id -u)" == "0" ]] || fail "请以 root 运行（Runner 需要操作宿主 Docker）"

# ---- 1. Docker ------------------------------------------------------------
command -v docker >/dev/null 2>&1 || fail "未安装 Docker。请先安装 Docker 24+ 并启动：systemctl enable --now docker"
docker info >/dev/null 2>&1 || fail "Docker 守护进程不可用。检查 systemctl status docker"
info "Docker 就绪：$(docker version --format '{{.Server.Version}}')"

# ---- 2. 目录 --------------------------------------------------------------
mkdir -p "$WORKSPACE_ROOT" "$STATE_DIR" "$CLI_ROOT" /etc/loopforge /data/loopforge
chmod 700 "$STATE_DIR"

# ---- 3. Runner 二进制 -----------------------------------------------------
case "$(uname -m)" in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  *) fail "不支持的架构：$(uname -m)" ;;
esac
info "从平台下载 Runner 二进制（linux/$ARCH）"
curl -fsSL "$SERVER_URL/deploy/agentflow-runner?os=linux&arch=$ARCH" -o /usr/local/bin/agentflow-runner \
  || fail "下载失败。确认 $SERVER_URL 可达，且平台镜像内已打包 runner 二进制"
chmod 755 /usr/local/bin/agentflow-runner
/usr/local/bin/agentflow-runner -h >/dev/null 2>&1 || true
info "已安装 /usr/local/bin/agentflow-runner"

# ---- 4. 配置（不覆盖已有文件）--------------------------------------------
if [[ -f /etc/loopforge/runner.env ]]; then
  info "/etc/loopforge/runner.env 已存在，保留原配置。如需重置请先删除它。"
else
  cat >/etc/loopforge/runner.env <<EOF
AGENTFLOW_SERVER_URL=${SERVER_URL}
AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN=${BOOTSTRAP_TOKEN}
AGENTFLOW_RUNNER_NAME=${RUNNER_NAME}
AGENTFLOW_RUNNER_CONCURRENCY=${CONCURRENCY}
AGENTFLOW_RUNNER_STATE_PATH=${STATE_DIR}/state.json
AGENTFLOW_ISOLATED_IMAGE=${ISOLATED_IMAGE}
AGENTFLOW_BROWSER_IMAGE=${BROWSER_IMAGE}
AGENTFLOW_MANAGED_CLI_ROOT=${CLI_ROOT}
EOF
  chmod 600 /etc/loopforge/runner.env
  info "已写入 /etc/loopforge/runner.env"
fi

# ---- 5. systemd -----------------------------------------------------------
UNIT_SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/agentflow-runner.service"
if [[ -f "$UNIT_SRC" ]]; then
  # 以单元文件为模板，把标签与工作区根替换成实际参数，避免两处不一致。
  sed -e "s#-labels cloud#-labels ${LABELS}#" \
      -e "s#-workspace /data/loopforge/workspaces#-workspace ${WORKSPACE_ROOT}#" \
      "$UNIT_SRC" >/etc/systemd/system/agentflow-runner.service
else
  cat >/etc/systemd/system/agentflow-runner.service <<EOF
[Unit]
Description=LoopForge Runner (sandbox execution machine)
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
Type=simple
EnvironmentFile=/etc/loopforge/runner.env
ExecStart=/usr/local/bin/agentflow-runner -labels ${LABELS} -workspace ${WORKSPACE_ROOT}
Restart=always
RestartSec=5
User=root
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
fi
chmod 644 /etc/systemd/system/agentflow-runner.service
# 标签必须与平台 AGENTFLOW_CLOUD_RUNNER_LABEL 一致，脚本已按 LABELS 参数写入单元。
systemctl daemon-reload
systemctl enable --now agentflow-runner

# ---- 6. 结果 --------------------------------------------------------------
sleep 3
if systemctl is-active --quiet agentflow-runner; then
  info "Runner 已启动。最近日志："
  journalctl -u agentflow-runner -n 15 --no-pager || true
  printf '\n完成。请到平台「设置 → 执行机器」确认 %s 显示在线，然后试跑一次对话工作区。\n' "$RUNNER_NAME"
else
  fail "Runner 启动失败，查看：journalctl -u agentflow-runner -n 50 --no-pager"
fi
