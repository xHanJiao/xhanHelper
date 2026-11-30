#!/usr/bin/env bash
# 由 install-systemd.sh 安装到 /usr/local/bin，由 xhan-helper-health.timer 每分钟调用。
# systemd 的 Restart=always 只处理进程退出；这个脚本处理「进程在但 HTTP 卡死」。
set -euo pipefail

SERVICE="xhan-helper"
HEALTH_URL="__HEALTH_URL__"
STARTUP_GRACE="${STARTUP_GRACE:-600}"

if ! command -v curl >/dev/null 2>&1; then
    echo "curl not found; health check disabled"
    exit 1
fi

# 同一时间只跑一个探针；锁放在 root 专属目录，避免 /tmp 符号链接攻击。
install -d -m 0700 /run/xhan-helper
exec 9>"/run/xhan-helper/health.lock"
flock -n 9 || exit 0

STATE=$(systemctl is-active "$SERVICE" 2>/dev/null || true)
case "$STATE" in
    active)
        ;;
    activating)
        # 启动中（AutoMigrate 可能较久），不在这个阶段重试。
        exit 0
        ;;
    failed)
        RESULT=$(systemctl show -p Result --value "$SERVICE" 2>/dev/null || true)
        if [ "$RESULT" = "start-limit-hit" ]; then
            echo "service hit start limit; manual intervention required"
            exit 0
        fi
        # 确定性失败不要每分钟重启一次；10 分钟内只试一次。
        NOW=$(date +%s)
        LAST=0
        if [ -f /run/xhan-helper/restart.stamp ]; then
            LAST=$(cat /run/xhan-helper/restart.stamp 2>/dev/null || echo 0)
        fi
        if [ $((NOW - LAST)) -lt 600 ]; then
            exit 0
        fi
        echo "$NOW" >/run/xhan-helper/restart.stamp
        echo "service failed ($RESULT), restarting (cooldown 10m)"
        systemctl restart "$SERVICE" || true
        exit 0
        ;;
    *)
        # inactive 可能是手动停服；不要和运维抢，崩溃退出由 Restart=always 处理。
        exit 0
        ;;
esac

PID=$(systemctl show -p MainPID --value "$SERVICE")
if [ -z "$PID" ] || [ "$PID" = "0" ]; then
    exit 0
fi

# 启动宽限内不判卡死，避免在 AutoMigrate 期间误杀（默认 10 分钟，可用 STARTUP_GRACE 覆盖）。
AGE=$(ps -o etimes= -p "$PID" 2>/dev/null | tr -d ' ' || echo 0)
if [ "${AGE:-0}" -lt "$STARTUP_GRACE" ]; then
    exit 0
fi

if curl -fsS -m 5 "$HEALTH_URL" | grep -Eq '"status"[[:space:]]*:[[:space:]]*"(starting|ready)"'; then
    exit 0
fi

echo "health check failed, restarting $SERVICE"
systemctl restart "$SERVICE"
