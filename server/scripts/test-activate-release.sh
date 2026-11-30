#!/usr/bin/env bash
# test-activate-release.sh — 本地演练 activate-release.sh 的成功/回滚两条路径。
# 不连数据库、不碰生产、不需要 Linux：用假二进制 + 假 curl 模拟健康检查。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ACTIVATE="$SCRIPT_DIR/activate-release.sh"
WORK=$(mktemp -d "${TMPDIR:-/tmp}/xhan-activate-test.XXXXXX")
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/home"

pass=0
fail=0
check() {
    local name="$1" cond="$2"
    if eval "$cond"; then
        echo "✅ $name"
        pass=$((pass + 1))
    else
        echo "❌ $name"
        fail=$((fail + 1))
    fi
}

setup_case() {
    local dir="$1" new_version="$2"
    mkdir -p "$dir/conf" "$dir/logs" "$dir/bin"
    printf 'server:\n  port: 18088\n' >"$dir/conf/config.prod.yaml"

    cat >"$dir/xhan-helper" <<'EOF'
#!/bin/sh
echo "old" > running
EOF
    cat >"$dir/xhan-helper.tmp" <<EOF
#!/bin/sh
echo "$new_version" > running
EOF
    cat >"$dir/restart-fake.sh" <<'EOF'
#!/bin/sh
./xhan-helper
EOF
    cat >"$dir/bin/curl" <<'EOF'
#!/bin/sh
v=$(cat running 2>/dev/null || true)
case "$v" in
    old|new) echo '{"status":"ready"}'; exit 0 ;;
    *) echo '{"status":"down"}'; exit 7 ;;
esac
EOF
    chmod +x "$dir/xhan-helper" "$dir/xhan-helper.tmp" "$dir/restart-fake.sh" "$dir/bin/curl"
}

run_activate() {
    local dir="$1" check_config="${2:-0}" restart_cmd="${3:-./restart-fake.sh}" prebaked="${4:-0}"
    (
        cd "$dir"
        PATH="$dir/bin:$PATH" \
        HOME="$WORK/home" \
        APP_DIR="$dir" \
        RESTART_CMD="$restart_cmd" \
        SKIP_SCHEMA=1 \
        SKIP_LOCK=1 \
        CHECK_CONFIG="$check_config" \
        CONFIG_PREBAKED="$prebaked" \
        HEALTH_TIMEOUT=4 \
        HEALTH_INTERVAL=1 \
        GIT_SHA=test \
        bash "$ACTIVATE"
    ) >"$dir/output.log" 2>&1
}

echo "=== case 1: 新版本健康，部署成功 ==="
CASE1="$WORK/success"
setup_case "$CASE1" "new"
if run_activate "$CASE1"; then
    check "退出码 0" "true"
else
    check "退出码 0" "false"
    cat "$CASE1/output.log"
fi
check "运行的是新版本" "[ \"\$(cat \"$CASE1/running\")\" = new ]"
check "保留了 .prev" "[ -f \"$CASE1/xhan-helper.prev\" ]"
check ".prev 是旧版本" "grep -q 'echo \"old\"' \"$CASE1/xhan-helper.prev\""
check "部署日志记录了成功" "grep -q '部署成功' \"$CASE1/logs/deploy.log\""

echo "=== case 2: 新版本不健康，自动回滚 ==="
CASE2="$WORK/rollback"
setup_case "$CASE2" "bad"
cp -p "$CASE2/conf/config.prod.yaml" "$CASE2/conf/config.prod.yaml.prev"
echo "# new-config" >>"$CASE2/conf/config.prod.yaml"
if run_activate "$CASE2" 0 "./restart-fake.sh" 1; then
    check "退出码非 0" "false"
else
    check "退出码非 0" "true"
fi
check "恢复了旧版本" "[ \"\$(cat \"$CASE2/running\")\" = old ]"
check "回滚时还原旧配置" "! grep -q 'new-config' \"$CASE2/conf/config.prod.yaml\""
check "部署日志记录了回滚" "grep -q '回滚完成' \"$CASE2/logs/deploy.log\""
check "没有残留 tmp" "[ ! -f \"$CASE2/xhan-helper.tmp\" ]"

echo "=== case 3: 配置预检失败，不动旧进程 ==="
CASE3="$WORK/checkfail"
setup_case "$CASE3" "new"
cat >"$CASE3/xhan-helper.tmp" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "-check-config" ]; then exit 1; fi
echo "new" > running
EOF
chmod +x "$CASE3/xhan-helper.tmp"
cp -p "$CASE3/conf/config.prod.yaml" "$CASE3/conf/config.prod.yaml.prev"
echo "# new-config" >>"$CASE3/conf/config.prod.yaml"
if run_activate "$CASE3" 1 "./restart-fake.sh" 1; then
    check "退出码非 0" "false"
else
    check "退出码非 0" "true"
fi
check "没有替换二进制" "[ -f \"$CASE3/xhan-helper.tmp\" ] && grep -q 'echo \"old\"' \"$CASE3/xhan-helper\""
check "没有生成 .prev" "[ ! -f \"$CASE3/xhan-helper.prev\" ]"
check "配置预检失败后还原旧配置" "! grep -q 'new-config' \"$CASE3/conf/config.prod.yaml\""
check "日志记录了配置校验失败" "grep -q '配置校验失败' \"$CASE3/logs/deploy.log\""

echo "=== case 4: 重启命令失败，不能误报成功 ==="
CASE4="$WORK/restartfail"
setup_case "$CASE4" "new"
cat >"$CASE4/restart-fail.sh" <<'EOF'
#!/bin/sh
exit 1
EOF
chmod +x "$CASE4/restart-fail.sh"
echo "old" >"$CASE4/running"
if run_activate "$CASE4" 0 "./restart-fail.sh"; then
    check "退出码非 0" "false"
else
    check "退出码非 0" "true"
fi
check "没有误报部署成功" "! grep -q '部署成功' \"$CASE4/logs/deploy.log\""
check "旧进程仍健康" "[ \"\$(cat \"$CASE4/running\")\" = old ]"

echo "=== case 5: -check-config 能读到 .env.prod ==="
CASE5="$WORK/envfile"
setup_case "$CASE5" "new"
printf 'TEST_ENV=ok\n' >"$CASE5/.env.prod"
cat >"$CASE5/xhan-helper.tmp" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "-check-config" ]; then [ "$TEST_ENV" = "ok" ] || exit 1; exit 0; fi
echo "new" > running
EOF
chmod +x "$CASE5/xhan-helper.tmp"
if run_activate "$CASE5" 1; then
    check ".env.prod 变量可用于预检" "true"
else
    check ".env.prod 变量可用于预检" "false"
    cat "$CASE5/output.log"
fi

echo "=== case 6: -check-config 能读到 shell profile ==="
CASE6="$WORK/profile"
setup_case "$CASE6" "new"
cat >"$WORK/home/.zshrc" <<'EOF'
false
setopt
export TEST_ENV=ok
EOF
cat >"$CASE6/xhan-helper.tmp" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "-check-config" ]; then [ "$TEST_ENV" = "ok" ] || exit 1; exit 0; fi
echo "new" > running
EOF
chmod +x "$CASE6/xhan-helper.tmp"
if run_activate "$CASE6" 1; then
    check "profile 变量可用于预检" "true"
else
    check "profile 变量可用于预检" "false"
    cat "$CASE6/output.log"
fi

echo "=== case 7: activity 正在重建，拒绝重启 ==="
CASE7="$WORK/activity-running"
setup_case "$CASE7" "new"
cat >"$CASE7/xhan-helper" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "-activity-status" ]; then
    echo '{"enabled":true,"running":true,"due":true}'
    exit 0
fi
echo "old" > running
EOF
chmod +x "$CASE7/xhan-helper"
echo "old" >"$CASE7/running"
if run_activate "$CASE7"; then
    check "退出码非 0" "false"
else
    check "退出码非 0" "true"
fi
check "没有替换二进制" "[ -f \"$CASE7/xhan-helper.tmp\" ] && grep -q 'echo \"old\"' \"$CASE7/xhan-helper\""
check "没有生成 .prev" "[ ! -f \"$CASE7/xhan-helper.prev\" ]"
check "旧进程没被重启" "[ \"\$(cat \"$CASE7/running\")\" = old ]"
check "日志说明了拒绝原因" "grep -q '正在全量重建' \"$CASE7/logs/deploy.log\""

echo "=== case 8: FORCE_DEPLOY=1 可越过 activity 门禁 ==="
CASE8="$WORK/activity-force"
setup_case "$CASE8" "new"
cat >"$CASE8/xhan-helper" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "-activity-status" ]; then
    echo '{"enabled":true,"running":true,"due":true}'
    exit 0
fi
echo "old" > running
EOF
chmod +x "$CASE8/xhan-helper"
if FORCE_DEPLOY=1 run_activate "$CASE8"; then
    check "退出码 0" "true"
else
    check "退出码 0" "false"
    cat "$CASE8/output.log"
fi
check "强制继续时部署新版本" "[ \"\$(cat \"$CASE8/running\")\" = new ]"
check "日志记录了强制越过" "grep -q 'FORCE_DEPLOY=1 强制继续' \"$CASE8/logs/deploy.log\""

echo ""
echo "通过 ${pass}，失败 $fail"
[ "$fail" -eq 0 ]
