#!/usr/bin/env bash
# install-systemd.sh — 一次性把 xhan-helper 切成 systemd 托管（root 执行）
#
# 用法:
#   cd "$DEPLOY_PATH"
#   cp deploy/systemd.env.example .env.prod && $EDITOR .env.prod && chmod 600 .env.prod
#   sudo bash scripts/install-systemd.sh
#
# 安装内容:
#   /etc/systemd/system/xhan-helper.service
#   /etc/systemd/system/xhan-helper-health.service + .timer
#   /usr/local/bin/xhan-helper-health-check
#   /etc/sudoers.d/xhan-helper（只允许部署用户免密 restart/status）
#
# 回滚见 docs/design/backend-hardening/design.md 的「切换命令」。

set -euo pipefail

if [ "$(id -u)" -ne 0 ]; then
    echo "❌ 请用 root 执行：sudo bash scripts/install-systemd.sh"
    exit 1
fi
if ! command -v curl >/dev/null 2>&1; then
    echo "❌ 缺少 curl，健康检查 timer 无法工作；先安装 curl"
    exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ENV_FILE="$PROJECT_DIR/.env.prod"
BINARY="$PROJECT_DIR/xhan-helper"
UNIT_DIR="/etc/systemd/system"

if [ ! -f "$ENV_FILE" ]; then
    echo "❌ 缺少 $ENV_FILE"
    echo "   cp deploy/systemd.env.example .env.prod && \$EDITOR .env.prod && chmod 600 .env.prod"
    exit 1
fi
PERM=$(stat -c %a "$ENV_FILE")
if [ "$PERM" != "600" ]; then
    echo "❌ $ENV_FILE 权限是 ${PERM}，应为 600（里面是生产密钥）"
    exit 1
fi
if [ ! -x "$BINARY" ]; then
    echo "❌ 找不到可执行文件 ${BINARY}，先完成一次部署"
    exit 1
fi

SERVICE_USER="${SERVICE_USER:-$(stat -c %U "$PROJECT_DIR")}"
if [ "$SERVICE_USER" = "root" ]; then
    echo "❌ 项目目录属主是 root；请用 SERVICE_USER=<部署用户> sudo bash scripts/install-systemd.sh"
    exit 1
fi
SERVICE_GROUP=$(id -gn "$SERVICE_USER")
SYSTEMCTL=$(command -v systemctl)

ENV_OWNER=$(stat -c %U "$ENV_FILE")
if [ "$ENV_OWNER" != "$SERVICE_USER" ]; then
    echo "❌ $ENV_FILE 属主是 $ENV_OWNER，应为 $SERVICE_USER（否则 systemd 读不到）"
    echo "   chown $SERVICE_USER:$SERVICE_GROUP .env.prod"
    exit 1
fi

PORT=$(awk '
    /^server:[[:space:]]*$/ { in_server = 1; next }
    in_server && /^[^[:space:]]/ { in_server = 0 }
    in_server && /^[[:space:]]+port:[[:space:]]*[0-9]+/ { print $2; exit }
' "$PROJECT_DIR/conf/config.prod.yaml")
if [ -z "$PORT" ]; then
    echo "❌ 无法从 conf/config.prod.yaml 解析 server.port"
    exit 1
fi
HEALTH_URL="http://127.0.0.1:$PORT/api/health"

echo "=== 安装 systemd unit ==="
echo "  项目: $PROJECT_DIR"
echo "  用户: $SERVICE_USER:$SERVICE_GROUP"
echo "  健康: $HEALTH_URL"

install -m 0644 "$PROJECT_DIR/deploy/systemd/xhan-helper.service" "$UNIT_DIR/xhan-helper.service"
sed -i \
    -e "s|__PROJECT_DIR__|$PROJECT_DIR|g" \
    -e "s|__SERVICE_USER__|$SERVICE_USER|g" \
    -e "s|__SERVICE_GROUP__|$SERVICE_GROUP|g" \
    "$UNIT_DIR/xhan-helper.service"

install -m 0644 "$PROJECT_DIR/deploy/systemd/xhan-helper-health.service" "$UNIT_DIR/xhan-helper-health.service"
install -m 0644 "$PROJECT_DIR/deploy/systemd/xhan-helper-health.timer" "$UNIT_DIR/xhan-helper-health.timer"
install -m 0755 "$PROJECT_DIR/deploy/systemd/health-check.sh" /usr/local/bin/xhan-helper-health-check
sed -i "s|__HEALTH_URL__|$HEALTH_URL|g" /usr/local/bin/xhan-helper-health-check

echo "=== 安装 sudoers（仅 restart/status） ==="
SUDOERS_FILE="/etc/sudoers.d/xhan-helper"
cat >"$SUDOERS_FILE" <<EOF
$SERVICE_USER ALL=(root) NOPASSWD: $SYSTEMCTL restart xhan-helper, $SYSTEMCTL status xhan-helper
EOF
chmod 440 "$SUDOERS_FILE"
if ! visudo -cf "$SUDOERS_FILE" >/dev/null; then
    rm -f "$SUDOERS_FILE"
    echo "❌ sudoers 校验失败，已删除"
    exit 1
fi

echo "=== 停旧进程并启动 systemd ==="
systemctl daemon-reload

if systemctl is-active --quiet xhan-helper; then
    systemctl restart xhan-helper || true
else
    # 首次切换：先停掉 nohup 起的旧进程，释放端口。
    PIDS=$(ps -ef | grep -v grep | grep -E '[.]/xhan-helper$' | awk '{print $2}' || true)
    if [ -n "$PIDS" ]; then
        echo "  停止旧 nohup 进程: $PIDS"
        # shellcheck disable=SC2086
        kill $PIDS 2>/dev/null || true
        for _ in {1..10}; do
            ALIVE=0
            for PID in $PIDS; do
                if ps -p "$PID" >/dev/null 2>&1; then ALIVE=1; fi
            done
            [ "$ALIVE" = "0" ] && break
            sleep 1
        done
        # shellcheck disable=SC2086
        kill -9 $PIDS 2>/dev/null || true
        sleep 1
    fi
    systemctl enable xhan-helper.service
    systemctl start xhan-helper.service || true
fi

systemctl enable --now xhan-helper-health.timer

STATE=""
for _ in {1..60}; do
    STATE=$(systemctl is-active xhan-helper 2>/dev/null || true)
    if [ "$STATE" = "active" ] || [ "$STATE" != "activating" ]; then
        break
    fi
    sleep 1
done

case "$STATE" in
    active)
        # 防「起来一下就退出」：Type=simple 下 systemctl 会先报 active。
        sleep 3
        if ! systemctl is-active --quiet xhan-helper; then
            echo "❌ 服务启动后立即退出（$(systemctl is-active xhan-helper 2>/dev/null || true)）"
            systemctl status --no-pager xhan-helper || true
            journalctl -u xhan-helper -n 50 --no-pager || true
            exit 1
        fi
        systemctl status --no-pager xhan-helper || true
        ;;
    activating)
        echo "⚠️ 服务仍在启动（AutoMigrate/向量预热可能较久），查看：journalctl -u xhan-helper -f"
        ;;
    *)
        echo "❌ 服务未进入 active（$STATE）"
        systemctl status --no-pager xhan-helper || true
        journalctl -u xhan-helper -n 50 --no-pager || true
        exit 1
        ;;
esac

echo ""
echo "✅ 安装完成。查看日志：journalctl -u xhan-helper -f"
echo "   回滚见 docs/design/backend-hardening/design.md"
