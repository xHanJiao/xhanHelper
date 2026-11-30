#!/usr/bin/env bash
# deploy-remote.sh — 上传并激活一个新版本（本地执行）
#
# 用法: bash scripts/deploy-remote.sh [full|backend|only]
#   full     前端 + 后端（默认）
#   backend  仅后端
#   only     仅上传已编译产物（同 backend，但不做任何构建；构建由 Makefile 负责）
#
# 依赖 server/.env: DEPLOY_USER / DEPLOY_HOST / DEPLOY_PATH
# 远端由 scripts/activate-release.sh 完成：schema 快照 → 配置预检 → 备份 .prev
# → 替换 → 重启 → 健康检查 → 失败自动回滚。

set -euo pipefail

MODE="${1:-full}"
case "$MODE" in
    full|backend|only) ;;
    *)
        echo "❌ 未知模式: ${MODE}（可选 full / backend / only）"
        exit 1
        ;;
esac

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$PROJECT_DIR"

if [ -f .env ]; then
    set -a
    # shellcheck disable=SC1091
    . ./.env
    set +a
fi

: "${DEPLOY_USER:?请在 server/.env 设置 DEPLOY_USER}"
: "${DEPLOY_HOST:?请在 server/.env 设置 DEPLOY_HOST}"
: "${DEPLOY_PATH:?请在 server/.env 设置 DEPLOY_PATH}"

BINARY="dist/xhan-helper"
FRONTEND_DIST="../front-end/dist"

if [ ! -f "$BINARY" ]; then
    echo "❌ 未找到 ${BINARY}，请先执行 make build-linux"
    exit 1
fi
if [ "$MODE" = "full" ] && [ ! -d "$FRONTEND_DIST" ]; then
    echo "❌ 未找到 ${FRONTEND_DIST}，请先执行 make build-frontend"
    exit 1
fi

GIT_SHA=$(git -C "$PROJECT_DIR" rev-parse --short HEAD 2>/dev/null || echo unknown)
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-600}"
REMOTE="$DEPLOY_USER@$DEPLOY_HOST"
REMOTE_PATH=$(printf '%q' "$DEPLOY_PATH")

echo "========================================"
echo "       部署到阿里云服务器（${MODE}）"
echo "       sha=$GIT_SHA"
echo "========================================"

if [ "$MODE" = "full" ]; then
    echo "→ 上传前端（暂存 dist.new）..."
    ssh "$REMOTE" "rm -rf $REMOTE_PATH/front-end/dist.new"
    scp -r "$FRONTEND_DIST" "$REMOTE:$DEPLOY_PATH/front-end/dist.new"
else
    echo "→ 跳过前端（${MODE}）"
fi

echo "→ 上传二进制..."
scp "$BINARY" "$REMOTE:$DEPLOY_PATH/xhan-helper.tmp"

echo "→ 备份远端旧配置..."
ssh "$REMOTE" "cd $REMOTE_PATH && for f in conf/config.yaml conf/config.prod.yaml; do if [ -f \"\$f\" ]; then cp -p \"\$f\" \"\$f.prev\" || exit 1; fi; done"

echo "→ 上传配置、控制脚本、迁移文件..."
scp conf/config.yaml conf/config.prod.yaml "$REMOTE:$DEPLOY_PATH/conf/"
scp scripts/control-xhan-helper.sh scripts/activate-release.sh scripts/dump-db.sh scripts/install-systemd.sh "$REMOTE:$DEPLOY_PATH/scripts/"
scp -r deploy/ "$REMOTE:$DEPLOY_PATH/"
scp -r migrations/ "$REMOTE:$DEPLOY_PATH/"
if [ -f "${NGINX_CONF:-nginx-helper.conf}" ]; then
    scp "${NGINX_CONF:-nginx-helper.conf}" "$REMOTE:$DEPLOY_PATH/"
else
    echo "⚠️  本地无 nginx-helper.conf，跳过 nginx 配置归档"
fi

echo "→ 激活..."
# shellcheck disable=SC2029  # 远端展开是预期行为
if ! ssh "$REMOTE" "cd $REMOTE_PATH && chmod +x xhan-helper.tmp scripts/control-xhan-helper.sh scripts/activate-release.sh scripts/dump-db.sh scripts/install-systemd.sh && GIT_SHA='$GIT_SHA' HEALTH_TIMEOUT='$HEALTH_TIMEOUT' CONFIG_PREBAKED=1 bash scripts/activate-release.sh"; then
    echo ""
    echo "❌ 部署失败（已尝试自动回滚），远端日志："
    echo "========================================"
    ssh "$REMOTE" "tail -80 $REMOTE_PATH/logs/deploy.log </dev/null" || true
    echo "========================================"
    exit 1
fi

echo "→ 完成"
if [ "$MODE" = "full" ]; then
    echo "→ 切换前端..."
    if ! ssh "$REMOTE" "cd $REMOTE_PATH/front-end && rm -rf dist.old && if [ -d dist ]; then mv dist dist.old; fi && if mv dist.new dist; then rm -rf dist.old; else [ -d dist.old ] && mv dist.old dist; exit 1; fi"; then
        echo "❌ 后端已更新，但前端切换失败；检查 $DEPLOY_PATH/front-end"
        exit 1
    fi
fi
if [ -f "${NGINX_CONF:-nginx-helper.conf}" ]; then
    echo "提示：若本次更新过 nginx 配置，需手动覆盖到 /etc/nginx/sites-enabled/ 后执行 sudo nginx -t && sudo systemctl reload nginx"
fi
echo "✅ 部署完成！"
