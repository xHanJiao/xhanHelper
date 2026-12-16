#!/bin/bash
# 浏览器控制通道探针回归（CEF 进程内 CDP）：起本地 strict-CSP fixture → 拉起测试实例跑
# `--cef-devtools-probe` → 断言 JSON 报告。**改 CEF 控制层 / 升级 CEF 后必须跑。**
#
# 用法：
#   client/xHelper/scripts/browser-cdp-probe.sh [xhanHelper.app 路径]
#   XHAN_CDP_PROBE_SLUG=cdp-probe XHAN_CDP_PROBE_REPORT=/tmp/o.json ...
#
# 注：探针本身只覆盖 CEF 语义（strict-CSP / isolated world / 主世界零足迹 / Input.* / parked focus）；
# 生产 BrowserToolProvider 的 26 工具链路由 uitestd UI 用例（test_browser_agent_tools.py）覆盖。
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CLIENT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ROOT="$(cd "$CLIENT_DIR/../.." && pwd)"
APP="${1:-}"
SLUG="${XHAN_CDP_PROBE_SLUG:-cdp-probe}"

if [ -z "$APP" ]; then
  for candidate in \
    "$ROOT/.opencode/uitest/DerivedData/Build/Products/Debug/xhanHelper.app" \
    "$HOME"/Library/Developer/Xcode/DerivedData/*/Build/Products/Debug/xhanHelper.app; do
    [ -d "$candidate" ] && APP="$candidate" && break
  done
fi
[ -n "$APP" ] && [ -d "$APP" ] || {
  echo "找不到 xhanHelper.app：先运行 client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh <slug> --bridge，或把 .app 路径当第一个参数传进来" >&2
  exit 2
}

REPORT="${XHAN_CDP_PROBE_REPORT:-$HOME/Library/Application Support/xhanHelper-dev-$SLUG/cef-devtools-probe.json}"
FIXTURE_LOG="$(mktemp -t cdp-fixture.XXXXXX)"
PROBE_TIMEOUT="${XHAN_CDP_PROBE_TIMEOUT:-45}"

cleanup() {
  # 探针进程的 NSApp.terminate 有时被 App 退出确认链路拦住：读完报告后按唯一 slug 收掉
  pkill -f -- "--test-instance $SLUG --cef-devtools-probe" 2>/dev/null || true
  if [ -n "${FIXTURE_PID:-}" ]; then
    kill "$FIXTURE_PID" 2>/dev/null || true
    wait "$FIXTURE_PID" 2>/dev/null || true
  fi
  rm -f "$FIXTURE_LOG"
}
trap cleanup EXIT

python3 "$SCRIPT_DIR/browser-fixtures.py" --port 0 >"$FIXTURE_LOG" 2>&1 &
FIXTURE_PID=$!
BASE_URL=""
for _ in $(seq 1 50); do
  if grep -q '^LISTENING ' "$FIXTURE_LOG" 2>/dev/null; then
    BASE_URL="$(sed -n 's/^LISTENING //p' "$FIXTURE_LOG" | head -1)"
    break
  fi
  sleep 0.1
done
[ -n "$BASE_URL" ] || { echo "FAIL fixture 服务没起来：$(cat "$FIXTURE_LOG" 2>/dev/null)" >&2; exit 2; }

if pgrep -f "$APP/Contents/MacOS/xhanHelper --test-instance $SLUG" >/dev/null; then
  pkill -f "$APP/Contents/MacOS/xhanHelper --test-instance $SLUG" 2>/dev/null || true
  sleep 0.5
fi
rm -f "$REPORT"
mkdir -p "$(dirname "$REPORT")"

echo "探针启动：$APP"
echo "fixture：$BASE_URL/csp"
open -n "$APP" --args --test-instance "$SLUG" "--cef-devtools-probe=$BASE_URL/csp"

for _ in $(seq 1 $((PROBE_TIMEOUT * 2))); do
  [ -s "$REPORT" ] && break
  sleep 0.5
done

if [ ! -s "$REPORT" ]; then
  echo "FAIL ${PROBE_TIMEOUT}s 内没等到报告：$REPORT" >&2
  echo "     排查：Console 里过滤 [cef] / [cef-probe]" >&2
  exit 1
fi

python3 - "$REPORT" <<'PY'
import json, sys

path = sys.argv[1]
report = json.load(open(path))
fails = []


def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + ("" if ok or not detail else "\n     实际：" + str(detail)[:300]))
    if not ok:
        fails.append(name)


def cdp_value(entry):
    """devTools() 外壳 → Runtime.evaluate 的 value（string/number）或 None。"""
    if not isinstance(entry, dict) or entry.get("ok") is not True:
        return None
    root = (entry.get("result") or {}).get("result")
    if isinstance(root, dict) and "value" in root:
        return root["value"]
    return None


def cdp_json(entry):
    value = cdp_value(entry)
    if not isinstance(value, str):
        return None
    try:
        return json.loads(value)
    except Exception:
        return None


if "error" in report:
    check("探针拿到结果", False, report["error"])
    print("\n%d 项未过" % len(fails))
    sys.exit(1)

# 1) strict-CSP 页：CDP Runtime.evaluate 可用，页面自身 eval 仍被 CSP 拦（对照）
check("CDP Runtime.evaluate 基础求值", cdp_value(report.get("cdpRuntimeEvalSimple")) == 2,
      report.get("cdpRuntimeEvalSimple"))
state = cdp_json(report.get("cdpPageState")) or {}
check("strict-CSP 页脚本已运行", state.get("pageScriptRan") is True, state)
check("页面自身 eval 仍被 CSP 拦（对照）",
      isinstance(state.get("pageEvalBlocked"), str) and "Content Security Policy" in state["pageEvalBlocked"],
      state)

# 2) CDP 通道 smoke（DOM/AX/frame tree/isolated world；全程不调 *.enable）
check("DOM.getDocument 可用", report.get("domGetDocument", {}).get("ok") is True)
check("DOMSnapshot.captureSnapshot 可用", report.get("domSnapshotCapture", {}).get("ok") is True)
check("Accessibility.getFullAXTree 可用", report.get("axFullTree", {}).get("ok") is True)
check("Page.getFrameTree 可用", report.get("pageFrameTree", {}).get("ok") is True)
iso = report.get("createIsolatedWorld") or {}
check("Page.createIsolatedWorld 可用", iso.get("ok") is True and "executionContextId" in (iso.get("result") or {}), iso)
check("isolated world 可读 DOM", cdp_value(report.get("isolatedDomText")) == "click me", report.get("isolatedDomText"))
check("isolated world 内可 eval（不受页面 CSP 限制）",
      cdp_value(report.get("isolatedEval")) == "eval=2", report.get("isolatedEval"))

# 3) Input.*：可信点击 + 中文 insertText
click_state = cdp_json(report.get("cdpInputClickState")) or {}
evs = click_state.get("ev") or []
check("CDP 点击产生可信事件（mousedown/mouseup/click 全 isTrusted）",
      len(evs) >= 3 and all(e.get("trusted") is True for e in evs) and click_state.get("clicked") == 1,
      click_state)
ua = click_state.get("ua") or {}
check("CDP 点击带 userActivation", ua.get("has") is True and ua.get("active") is True, ua)
check("Input.insertText 写入中文", cdp_value(report.get("cdpInputValue")) == "hello中文",
      report.get("cdpInputValue"))

# 4) 焦点模拟
focus_after = cdp_json(report.get("visibilityAfter")) or {}
check("Emulation.setFocusEmulationEnabled 可用", report.get("emulationFocus", {}).get("ok") is True,
      report.get("emulationFocus"))
check("焦点模拟后 hasFocus = true", focus_after.get("focus") is True, focus_after)

# 5) parked 后台标签：默认 focus=false，模拟后 focus=true，且 CDP 输入可用
parked = report.get("parkedTab") or {}
check("parked 标签加载并跑起探针", parked.get("ok", True) is not False and bool(parked), parked)
pstate_before = cdp_json(parked.get("pageState")) or {}
pstate_after = cdp_json(parked.get("pageStateAfterFocus")) or {}
pclick = cdp_json(parked.get("clickState")) or {}
check("parked 标签模拟前 hasFocus=false", pstate_before.get("focus") is False, pstate_before)
check("parked 标签模拟后 hasFocus=true", pstate_after.get("focus") is True, pstate_after)
check("parked 标签 CDP 点击成功", pclick.get("clicked") == 1, pclick)
check("parked 标签 Emulation.setFocusEmulationEnabled 可用",
      parked.get("emulationFocus", {}).get("ok") is True, parked.get("emulationFocus"))

# 6) 旧探针项已清理（不再依赖 xh_eval / EvalWrapper）
for legacy in ("evalWrapper", "evalRawSimple", "evalRawNestedEval"):
    check("旧 eval 探针项已删除：%s" % legacy, legacy not in report)

if fails:
    print("\n%d 项未过：%s" % (len(fails), "、".join(fails)))
    sys.exit(1)
print("\nCDP 通道探针全过（strict-CSP / isolated world / 可信输入 / parked focus）")
PY
RC=$?
if [ $RC -eq 0 ]; then
  echo "报告：$REPORT"
fi
exit $RC
