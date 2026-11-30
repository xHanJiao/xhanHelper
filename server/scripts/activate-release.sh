#!/usr/bin/env bash
# activate-release.sh — 远端激活一个已上传的 xhan-helper.tmp
#
# 由 deploy-remote.sh 通过 ssh 调用，也可在服务器上手动执行：
#   cd "$DEPLOY_PATH" && bash scripts/activate-release.sh
#
# 环境变量（一般不用改）：
#   GIT_SHA          本次发布的 commit（只用于日志）
#   HEALTH_URL       默认从 conf/config.prod.yaml 的 server.port 拼 http://127.0.0.1:<port>/api/health
#   HEALTH_TIMEOUT   健康检查总时长，默认 60 秒
#   HEALTH_INTERVAL  健康检查间隔，默认 2 秒
#   SKIP_SCHEMA=1    跳过部署前后 schema 快照（本地自测用）
#   SKIP_LOCK=1      跳过 flock（本地自测用）
#   RESTART_CMD      覆盖重启命令（本地自测用；默认 systemd 或 control 脚本）
#   CHECK_CONFIG=0   跳过 -check-config（本地自测用）
#   FORCE_DEPLOY=1   跳过 activity 重建门禁（确认要打断重建时用）

set -euo pipefail

APP_DIR="${APP_DIR:-$(cd "$(dirname "$0")/.." && pwd)}"
cd "$APP_DIR"

BINARY="xhan-helper"
LOG_FILE="$APP_DIR/logs/deploy.log"
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-600}"
HEALTH_INTERVAL="${HEALTH_INTERVAL:-2}"
GIT_SHA="${GIT_SHA:-unknown}"
ROLLBACK_TMP="$APP_DIR/$BINARY.rollback.tmp"

mkdir -p "$(dirname "$LOG_FILE")"
trap 'rm -f "$ROLLBACK_TMP"' EXIT

log() {
    printf '[%s] %s\n' "$(date '+%F %T')" "$*" | tee -a "$LOG_FILE"
}

# 非交互 ssh 不会自动加载 profile；先补生产变量，否则 -check-config 必失败。
# 关闭 errexit/nounset 再 source：真实 rc 文件里常有 zsh 专属命令或失败命令，不能让它们中止部署。
set +eu
for f in ~/.zshrc ~/.zprofile ~/.bashrc ~/.bash_profile; do
    if [ -f "$f" ]; then
        # shellcheck disable=SC1090
        . "$f" >/dev/null 2>&1 || true
    fi
done
if [ -f "$APP_DIR/.env.prod" ]; then
    set -a
    if ! . "$APP_DIR/.env.prod"; then
        set -eu
        log ".env.prod 加载失败"
        exit 1
    fi
    set +a
fi
set -eu
cd "$APP_DIR" || exit 1

# 部署锁：避免两个部署同时替换二进制。
if [ "${SKIP_LOCK:-0}" != "1" ] && command -v flock >/dev/null 2>&1; then
    exec 9>"/tmp/xhan-helper-deploy.lock"
    if ! flock -n 9; then
        log "另一个部署或重启正在进行，退出"
        exit 1
    fi
fi

if [ -z "${HEALTH_URL:-}" ]; then
    PORT=$(awk '
        /^server:[[:space:]]*$/ { in_server = 1; next }
        in_server && /^[^[:space:]]/ { in_server = 0 }
        in_server && /^[[:space:]]+port:[[:space:]]*[0-9]+/ { print $2; exit }
    ' conf/config.prod.yaml)
    if [ -z "$PORT" ]; then
        log "无法从 conf/config.prod.yaml 解析 server.port"
        exit 1
    fi
    HEALTH_URL="http://127.0.0.1:$PORT/api/health"
fi

health_ok() {
    local body
    body=$(curl -fsS -m 3 "$HEALTH_URL" 2>/dev/null) || return 1
    printf '%s' "$body" | grep -Eq '"status"[[:space:]]*:[[:space:]]*"(starting|ready)"'
}

# 连续两次 200 才算健康，挡住「起来一下又崩」。
wait_health() {
    local ok=0
    local deadline=$((SECONDS + HEALTH_TIMEOUT))
    while [ "$SECONDS" -lt "$deadline" ]; do
        if health_ok; then
            ok=$((ok + 1))
            if [ "$ok" -ge 2 ]; then
                return 0
            fi
        else
            ok=0
        fi
        sleep "$HEALTH_INTERVAL"
    done
    return 1
}

restart_service() {
    if [ -n "${RESTART_CMD:-}" ]; then
        bash -c "$RESTART_CMD"
        return
    fi
    if systemctl cat xhan-helper.service >/dev/null 2>&1; then
        sudo -n systemctl restart xhan-helper
        return
    fi
    bash scripts/control-xhan-helper.sh
}

schema_snapshot() {
    local phase="$1"
    if [ "${SKIP_SCHEMA:-0}" = "1" ]; then
        return 0
    fi
    if bash scripts/dump-db.sh --schema-only >>"$LOG_FILE" 2>&1; then
        log "schema 快照（${phase}）完成"
    else
        # 快照是兜底参考，不是发布门禁；失败要留痕，但不阻断发布。
        log "schema 快照（${phase}）失败，继续发布"
    fi
}

backup_config() {
    # deploy-remote.sh 已在上传前备份过旧配置；手动激活则无条件刷新，避免还原成更老的版本。
    if [ "${CONFIG_PREBAKED:-0}" = "1" ]; then
        return 0
    fi
    local f
    for f in conf/config.yaml conf/config.prod.yaml; do
        if [ -f "$f" ]; then
            cp -p "$f" "$f.prev"
        fi
    done
}

restore_config() {
    local f
    for f in conf/config.yaml conf/config.prod.yaml; do
        if [ -f "$f.prev" ]; then
            cp -p "$f.prev" "$f"
        fi
    done
}

dump_recent_logs() {
    if systemctl cat xhan-helper.service >/dev/null 2>&1; then
        journalctl -u xhan-helper -n 50 --no-pager >>"$LOG_FILE" 2>&1 || true
        return
    fi
    local latest
    latest=$(ls -t logs/xhan-helper-*.log 2>/dev/null | head -1 || true)
    if [ -n "$latest" ]; then
        tail -50 "$latest" >>"$LOG_FILE" 2>&1 || true
    fi
}

if [ ! -f "$BINARY.tmp" ]; then
    log "未找到 $BINARY.tmp，先上传再激活"
    exit 1
fi

schema_snapshot "部署前"

chmod +x "$BINARY.tmp"
backup_config

if [ "${CHECK_CONFIG:-1}" = "1" ]; then
    CHECK_OUT=$(APP_ENV=prod "./$BINARY.tmp" -check-config 2>&1) || {
        if printf '%s' "$CHECK_OUT" | grep -q 'flag provided but not defined'; then
            log "当前二进制不支持 -check-config，跳过配置预检"
        else
            printf '%s\n' "$CHECK_OUT" | tee -a "$LOG_FILE"
            restore_config
            log "配置校验失败，已还原旧配置，保留旧进程"
            exit 1
        fi
    }
fi

# 活动埋点全量重建是分钟级 IO 任务；中途重启会让它下次从头再来（2026-11-30 事故）。
# 只拦「正在重建」，不拦「待重建」：后者等墙钟夜间窗口即可，重启不会触发重建。
# 用当前运行的二进制查状态；旧版本没有该 flag 时跳过，不阻断发布。
activity_gate() {
    local out
    out=$(APP_ENV=prod "./$BINARY" -activity-status 2>&1) || {
        if printf '%s' "$out" | grep -q 'flag provided but not defined'; then
            log "当前二进制不支持 -activity-status，跳过 activity 门禁"
        else
            log "activity 状态不可读，跳过门禁：$out"
        fi
        return 0
    }
    if printf '%s' "$out" | grep -q '"running":true'; then
        if [ "${FORCE_DEPLOY:-0}" = "1" ]; then
            log "activity 正在全量重建，FORCE_DEPLOY=1 强制继续：$out"
            return 0
        fi
        log "activity 正在全量重建，拒绝重启（等重建完成，或 FORCE_DEPLOY=1）：$out"
        return 1
    fi
    log "activity 状态：$out"
    return 0
}

if ! activity_gate; then
    restore_config
    log "activity 重建中，保留旧进程"
    exit 1
fi

if [ -f "$BINARY" ]; then
    cp -p "$BINARY" "$BINARY.prev"
    log "已备份当前版本 → $BINARY.prev"
fi

mv "$BINARY.tmp" "$BINARY"
chmod +x "$BINARY"
log "已替换二进制，sha=${GIT_SHA}，开始重启"

if ! restart_service; then
    RESTART_OK=0
    log "重启命令失败，开始回滚"
    dump_recent_logs
else
    RESTART_OK=1
fi

if [ "$RESTART_OK" = "1" ] && wait_health; then
    log "部署成功 sha=$GIT_SHA"
    schema_snapshot "部署后"
    exit 0
fi

log "健康检查失败（${HEALTH_URL}），开始回滚"
restore_config
dump_recent_logs

if [ -f "$BINARY.prev" ]; then
    # 不能 cp 覆盖运行中的可执行文件（Linux 会返回 ETXTBSY）；先写临时文件再 rename。
    cp -p "$BINARY.prev" "$ROLLBACK_TMP"
    chmod +x "$ROLLBACK_TMP"
    mv "$ROLLBACK_TMP" "$BINARY"
    if restart_service; then
        log "已恢复上一版本，等待健康检查"
    else
        log "恢复上一版本后重启失败"
    fi
    if wait_health; then
        log "回滚完成，服务已恢复健康"
    else
        log "回滚后仍不健康，需要人工介入"
    fi
else
    log "没有 .prev 可回滚，需要人工介入"
fi

exit 1
