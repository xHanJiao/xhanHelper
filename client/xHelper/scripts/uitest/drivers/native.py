"""macOS 原生 UI 驱动：agent-desktop 主、Peekaboo 兜底。

只驱动测试实例（按 instance.json 的 pid 找窗口），不按坐标点击。
菜单/文件面板会短暂抢前台，调用方用 `focus()` 串行并恢复原前台 App。
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import time
from contextlib import contextmanager
from pathlib import Path

from . import locks

DOCK_ITEMS_SCRIPT = Path(__file__).with_name("dock_items.swift")


class NativeError(RuntimeError):
    pass


def ownership_errors(instance: dict, state: dict) -> list[str]:
    """实例清单与桥自报身份必须一致；不一致时不要继续点（可能点错 App）。"""
    errors: list[str] = []
    expected_pid = int(instance.get("pid") or 0)
    actual_pid = int(state.get("pid") or 0)
    if not expected_pid:
        errors.append("实例清单缺 pid")
    elif actual_pid != expected_pid:
        errors.append(f"pid 不一致：清单 {expected_pid} / 桥 {actual_pid or '缺失'}")
    expected_bundle = str(instance.get("bundle_id") or "")
    actual_bundle = str(state.get("bundle_id") or "")
    if expected_bundle and actual_bundle != expected_bundle:
        errors.append(f"bundle id 不一致：清单 {expected_bundle} / 桥 {actual_bundle or '缺失'}")
    expected_slug = str(instance.get("slug") or "")
    actual_slug = str(state.get("test_instance") or "")
    if expected_slug and actual_slug != expected_slug:
        errors.append(f"slug 不一致：清单 {expected_slug} / 桥 {actual_slug or '缺失'}")
    return errors


def tools_available() -> bool:
    return all(shutil.which(name) for name in ("agent-desktop", "peekaboo"))


def pick_windows(data: list[dict], pid: int) -> list[dict]:
    """只留本实例 pid 的窗口；同名 dev/prod App 的窗口不能混进来。"""
    return [window for window in data if window.get("pid") == pid]


def window_area(window: dict) -> float:
    bounds = window.get("bounds") or {}
    return float(bounds.get("width") or 0) * float(bounds.get("height") or 0)


def _run_json(cmd: list[str], timeout: float = 60) -> dict:
    bad = [arg for arg in cmd if not isinstance(arg, str)]
    if bad:
        raise NativeError(f"命令参数必须是字符串（收到 {bad!r}）")
    try:
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired as exc:
        raise NativeError(f"{cmd[0]} 超时（{timeout}s）") from exc
    text = proc.stdout.strip()
    if not text:
        raise NativeError(f"{cmd[0]} 没有输出：{proc.stderr[-400:]}")
    try:
        return json.loads(text)
    except json.JSONDecodeError as exc:
        raise NativeError(f"{cmd[0]} 输出不是 JSON：{text[-400:]}") from exc


def _run_system_events(script: str, error_prefix: str, timeout: float = 15) -> None:
    """System Events 会合成真实键盘/点击（Esc / 退出全屏 / Dock 点击）。"""
    proc = subprocess.run(
        ["osascript", "-e", script], capture_output=True, text=True, timeout=timeout
    )
    if proc.returncode != 0:
        raise NativeError(f"{error_prefix}{proc.stderr.strip()}")


class NativeDriver:
    def __init__(self, instance: dict, bridge):
        self.instance = instance
        self.bridge = bridge
        self.pid = int(instance["pid"])
        self.bundle_id = instance["bundle_id"]
        self.front_bundle = instance.get("front_bundle") or ""
        self._main_window: str | None = None
        self._peek_window: int | None = None

    def verify_ownership(self) -> None:
        """开跑前核对桥与主窗都属于 instance.json 记录的 pid（design.md §12）。"""
        errors = ownership_errors(self.instance, self.state(timeout=10))
        if errors:
            raise NativeError("实例归属不明：" + "；".join(errors))
        mains = self.main_windows()
        if not mains:
            raise NativeError(f"主窗口不属于测试实例 pid={self.pid}（窗口可能来自同名 dev/prod）")
        if not any(w.get("accessible", True) for w in mains):
            # 窗口在别的 Space 时 AX 不可读：按 pid/window-id 拉回当前 Space 一次，
            # focus() 退出时会把前台还给用户。之后整个 module 都能正常读树。
            with self.focus():
                pass
            deadline = time.time() + 3
            while time.time() < deadline:
                if any(w.get("accessible", True) for w in self.main_windows()):
                    return
                time.sleep(0.2)
            raise NativeError(f"主窗口无法激活到当前 Space（pid={self.pid}）")

    # ---------- agent-desktop ----------

    def agent(self, *args: str, timeout: float = 60) -> dict:
        bad = [arg for arg in args if not isinstance(arg, str)]
        if bad:
            raise NativeError(
                f"agent-desktop 参数必须是字符串（收到 {bad!r}；通常是元素没有 ref_id）"
            )
        # 同名实例必须按 pid / window-id 定位；--app 只看名字，会把用户自己的
        # dev/prod 窗口混进来（或反过来读不到测试实例）。list-apps 是唯一例外。
        if args and args[0] != "list-apps":
            scoped = [arg for arg in args if arg == "--app" or arg.startswith("--app=")]
            if scoped:
                raise NativeError(
                    f"agent-desktop {args[0]} 不允许按应用名定位（{scoped[0]}）；"
                    f"改用 --window-id（实例 pid={self.pid}）"
                )
        if args and args[0] == "close-app":
            raise NativeError(f"close-app 按名字会关错同名 App；按 pid 终止（pid={self.pid}）")
        return _run_json(["agent-desktop", *args], timeout=timeout)

    def windows(self) -> list[dict]:
        # 不能带 --app：同名 dev/prod 同时在跑时，按名字拿到的清单可能只含另一个进程。
        payload = self.agent("list-windows")
        if not payload.get("ok"):
            raise NativeError(f"list-windows 失败：{payload.get('error')}")
        return pick_windows(payload.get("data") or [], self.pid)

    def main_window_id(self) -> str:
        if self._main_window:
            return self._main_window
        wins = self.main_windows()
        if not wins:
            raise NativeError(f"找不到测试实例窗口（pid={self.pid}）")
        # 按面积不是按宽度：1440×30 的菜单栏窗口比主窗更「宽」，会抢走 main。
        wins.sort(key=window_area, reverse=True)
        self._main_window = wins[0]["id"]
        return self._main_window

    def main_windows(self) -> list[dict]:
        """主窗候选：宽度 > 500，排除 CEF 的 1×1 停车窗。

        优先 accessible；窗口在别的 Space 时先返回不可读的候选，交给 verify_ownership
        拉回当前 Space，而不是把它误判成「窗口不存在」。
        """
        wins = [w for w in self.windows()
                if (w.get("bounds") or {}).get("width", 0) > 500]
        return [w for w in wins if w.get("accessible", True)] or wins

    def main_window_state(self) -> dict | None:
        """主窗当前状态；关闭后可能仍留在 list-windows 里（visible=false）或返回 None。

        `visible` / `minimized` 由 list-windows 提供；不同系统/内核版本不保证上报
        `minimized`，所以调用方要把 `visible=false` 同时当作关闭/最小化处理。
        """
        wins = self.main_windows()
        if not wins:
            return None
        wins.sort(key=window_area, reverse=True)
        window = wins[0]
        return {
            "id": window.get("id"),
            "visible": bool(window.get("visible", True)),
            "minimized": bool(window.get("minimized", False)),
            "bounds": window.get("bounds") or {},
        }

    def parking_window_visible(self) -> bool:
        """CEF 后台 tab 的 1×1 停车窗（docs/bugs/092 的复现前提）。"""
        return any(
            0 < (w.get("bounds") or {}).get("width", 0) <= 10
            and 0 < (w.get("bounds") or {}).get("height", 0) <= 10
            for w in self.windows()
        )

    def dismiss_sheets(self) -> None:
        """失败兜底：关掉残留的确认 sheet，别让它挡住后续前台操作。

        只找不点：一条用例正常跑完时不该有 sheet，这里不能引入等待。
        """
        try:
            payload = self.agent(
                "find", "--window-id", self.main_window_id(), "--role", "button",
                "--name", "取消", "--exact", "--surface", "sheet", "--limit", "0",
            )
        except NativeError:
            return
        matches = (payload.get("data") or {}).get("matches") or []
        if matches and matches[0].get("ref_id"):
            try:
                self.click_ref(matches[0]["ref_id"])
            except NativeError as exc:
                print(f"warning: 关闭残留 sheet 失败：{exc}", file=sys.stderr)

    def click_traffic_light(self, name: str) -> None:
        """点主窗标准红绿灯（AX name: Close / Minimize / Full Screen），不按坐标。"""
        self.dismiss_sheets()
        window_id = self.main_window_id()
        last_error: Exception | None = None
        # AX 树偶尔读到一半超时（CEF 子树的 known flake），重找重试；别因此假红。
        for _ in range(3):
            try:
                button = self._find_in_window(
                    window_id, "--role", "button", "--name", name, "--exact"
                )
                if button:
                    self.click_ref(button["ref_id"])
                    return
            except NativeError as exc:
                last_error = exc
            time.sleep(0.5)
        detail = f"：{last_error}" if last_error else ""
        raise NativeError(f"主窗口没有 {name} 按钮{detail}")

    def exit_native_fullscreen(self) -> None:
        """退出原生全屏：菜单「显示 > 退出全屏幕」。

        Esc / ctrl+cmd+f 会被 CEF 的 OnPreKeyEvent 吃掉，全屏窗口的 AX 绿钮 AXPress
        返回 kAXErrorFailure（2026-12-10 实测）；菜单项是唯一稳定入口。
        """
        script = f'''
tell application "System Events"
  tell (first process whose unix id is {self.pid})
    click menu bar item "显示" of menu bar 1
    delay 0.3
    click menu item "退出全屏幕" of menu 1 of menu bar item "显示" of menu bar 1
  end tell
end tell
'''
        _run_system_events(script, "退出原生全屏失败：")

    def dock_items(self) -> list[dict]:
        """Dock 每一顶的 AX 索引 / 标题 / URL / 是否运行。"""
        proc = subprocess.run(
            ["xcrun", "swift", str(DOCK_ITEMS_SCRIPT)],
            capture_output=True, text=True, timeout=120,
        )
        if proc.returncode != 0:
            raise NativeError(f"读取 Dock 失败：{proc.stderr.strip()[-400:]}")
        try:
            return json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise NativeError(f"Dock 输出不是 JSON：{proc.stdout[-400:]}") from exc

    def click_dock_icon(self) -> None:
        """点本实例的 Dock 图标（真实 reopen 路径）。

        `open -a` / `open -b` / NSRunningApplication.activate 都不会触发
        applicationShouldHandleReopen（2026-12-10 实测）；只有点 Dock 图标才会。
        同一条 app 路径可能同时跑用户 dev 实例与测试实例，URL 区分不开，只能逐个
        点「同路径且运行中」的项，直到本 pid 的主窗回来。
        """
        app = self.instance["app"]
        candidates = [
            item for item in self.dock_items()
            if item.get("running") and item.get("url") == app
        ]
        if not candidates:
            raise NativeError(f"Dock 里没有运行中的同路径实例：{app}")
        # 最近启动的实例排在 Dock 后面：测试实例通常是最后一个，先点它（用户 dev 实例在
        # 同一路径时不会被先激活，少了 2s 空等）；点错也只是激活另一个同名实例。
        for item in reversed(candidates):
            script = (
                'tell application "System Events" to tell process "Dock" '
                f'to click UI element {int(item["index"]) + 1} of list 1'
            )
            _run_system_events(script, f"点击 Dock 第 {int(item['index']) + 1} 项失败：")
            deadline = time.time() + 3
            while time.time() < deadline:
                state = self.main_window_state()
                # 关闭的窗口会以 visible=false 留在 list-windows 里；必须等真正可见
                # 且不在最小化，才能确认 Dock 唤回生效。
                if state is not None and state.get("visible") and not state.get("minimized"):
                    return
                time.sleep(0.2)
        raise NativeError(f"点击 Dock 后主窗口没有回来（候选：{candidates}）")

    def peek_window_id(self) -> int:
        if self._peek_window:
            return self._peek_window
        payload = self.peek("window", "list", "--pid", str(self.pid), "--json")
        wins = (payload.get("data") or {}).get("windows") or []
        wins = [w for w in wins if (w.get("bounds") or {}).get("width", 0) > 500]
        wins.sort(key=lambda w: (w.get("bounds") or {}).get("width", 0), reverse=True)
        if not wins:
            raise NativeError("Peekaboo 找不到主窗口")
        self._peek_window = int(wins[0]["window_id"])
        return self._peek_window

    def _find_match(self, args: list[str], label: str) -> dict:
        """find 偶发读树不完整（CEF/大列表并存时返回空）：同一查询再试一次。"""
        last = None
        for attempt in range(2):
            payload = self.agent(*args)
            matches = (payload.get("data") or {}).get("matches") or []
            if payload.get("ok") and matches:
                return matches[0]
            last = payload.get("error")
            if attempt == 0:
                time.sleep(0.4)
        raise NativeError(f"找不到{label}：{last}")

    def find_native(self, native_id: str, surface: str | None = None) -> dict:
        args = ["find", "--native-id", native_id, "--window-id", self.main_window_id()]
        if surface:
            args += ["--surface", surface]
        return self._find_match(args, f" {native_id}")

    def find_button(self, native_id: str, surface: str | None = None) -> dict:
        """按 identifier 找按钮；顶栏有同 id 的隐藏宽度探针（Image），必须按 role 过滤。"""
        args = ["find", "--native-id", native_id, "--role", "button",
                "--window-id", self.main_window_id()]
        if surface:
            args += ["--surface", surface]
        return self._find_match(args, f"按钮 {native_id}")

    def find_all_native(self, native_id: str, surface: str | None = None) -> list[dict]:
        """同一 identifier 的所有匹配（同 id 的多张卡片）。"""
        args = ["find", "--window-id", self.main_window_id(),
                "--native-id", native_id, "--limit", "0"]
        if surface:
            args += ["--surface", surface]
        payload = self.agent(*args)
        matches = (payload.get("data") or {}).get("matches") or []
        if not payload.get("ok") or not matches:
            raise NativeError(f"找不到 {native_id}：{payload.get('error')}")
        return matches

    def bounds(self, native_id: str, surface: str | None = None) -> dict:
        """按 identifier 取 AX bounds（屏幕坐标，左上原点）。

        `find` 对非交互元素（如分隔线手柄）会直接带 bounds 但 ref_id 为 null；
        交互元素才走 `get --property bounds`。
        """
        return self.bounds_of(self.find_native(native_id, surface=surface))

    def bounds_of(self, match: dict) -> dict:
        value = match.get("bounds")
        if not isinstance(value, dict) or not value:
            ref = match.get("ref_id")
            if not ref:
                raise NativeError(f"元素没有 bounds 也没有可用 ref：{match}")
            payload = self.agent("get", ref, "--property", "bounds")
            value = (payload.get("data") or {}).get("value") or {}
        if not isinstance(value, dict) or not value:
            raise NativeError(f"取 bounds 失败：{value or match}")
        try:
            return {k: float(value[k]) for k in ("x", "y", "width", "height")}
        except (KeyError, TypeError, ValueError) as exc:
            raise NativeError(f"bounds 字段不全：{value}") from exc

    def hover_native(self, native_id: str, surface: str | None = None) -> dict:
        """把真实指针移到元素中心（`--headed`）：只给悬停才出现的控件用。

        会移动鼠标，调用方必须已持有 `native.focus()` 并把测试实例切到前台。
        """
        element = self.find_native(native_id, surface)
        payload = self.agent("hover", element["ref_id"], "--headed")
        if not payload.get("ok"):
            raise NativeError(f"悬停 {native_id} 失败：{payload.get('error')}")
        return payload

    def drag_xy(
        self,
        x1: float,
        y1: float,
        x2: float,
        y2: float,
        duration_ms: int = 350,
        drop_delay_ms: int = 250,
    ) -> dict:
        """屏幕坐标拖拽；只给 focus/regress 用例用（会移动真实鼠标）。"""
        payload = self.agent(
            "drag",
            f"--from-xy={x1},{y1}",
            f"--to-xy={x2},{y2}",
            "--headed",
            "--duration",
            str(duration_ms),
            "--drop-delay",
            str(drop_delay_ms),
            timeout=30,
        )
        if not payload.get("ok"):
            raise NativeError(f"拖拽 ({x1},{y1})→({x2},{y2}) 失败：{payload.get('error')}")
        return payload

    def click_button(self, native_id: str, surface: str | None = None,
                     headed: bool = False) -> dict:
        element = self.find_button(native_id, surface)
        args = ["click", element["ref_id"]]
        if headed:
            args.append("--headed")
        payload = self.agent(*args)
        if not payload.get("ok"):
            raise NativeError(f"点击按钮 {native_id} 失败：{payload.get('error')}")
        return payload

    def click_radio(self, name: str, window_id: str | None = None) -> dict:
        """点 segmented Picker 的某一档（AX role=radiobutton，按用户可见文案）。"""
        args = ["find", "--window-id", window_id or self.main_window_id(),
                "--role", "radiobutton", "--name", name, "--exact", "--limit", "0"]
        element = self._find_match(args, f"单选档位 {name}")
        payload = self.agent("click", element["ref_id"])
        if not payload.get("ok"):
            raise NativeError(f"点击档位 {name} 失败：{payload.get('error')}")
        return payload

    def click_named_button(self, name: str, surface: str | None = None,
                           timeout: float = 10) -> dict:
        """按可见文案点按钮；surface=sheet 用于确认框（不依赖系统按钮的 identifier）。"""
        deadline = time.time() + timeout
        last = ""
        while time.time() < deadline:
            # 始终带 window-id：同名 dev/prod 也在跑时，按应用名会串到别的实例。
            args = ["find", "--window-id", self.main_window_id(), "--role", "button",
                    "--name", name, "--exact", "--limit", "0"]
            if surface:
                args += ["--surface", surface]
            payload = self.agent(*args)
            matches = (payload.get("data") or {}).get("matches") or []
            if payload.get("ok") and matches:
                ref = matches[0].get("ref_id")
                if not ref:
                    raise NativeError(f"按钮 {name!r} 没有 ref_id：{matches[0]}")
                result = self.agent("click", ref)
                if not result.get("ok"):
                    raise NativeError(f"点击按钮 {name!r} 失败：{result.get('error')}")
                return result
            last = str(payload.get("error") or "")
            time.sleep(0.3)
        raise NativeError(f"等不到按钮 {name!r}（{timeout}s）{('：' + last) if last else ''}")

    def click_button_retry(self, native_id: str, retries: int = 3,
                           surface: str | None = None, headed: bool = False) -> None:
        """侧栏开合有动画，AXPress 偶尔在过渡帧失败；只对按钮重试。"""
        for attempt in range(retries):
            try:
                self.click_button(native_id, surface, headed=headed)
                return
            except NativeError:
                if attempt == retries - 1:
                    raise
                time.sleep(0.5)

    def wait_native(self, native_id: str, timeout: float = 30, surface: str | None = None) -> dict:
        deadline = time.time() + timeout
        last = ""
        while time.time() < deadline:
            try:
                return self.find_native(native_id, surface)
            except NativeError as exc:
                last = str(exc)
                time.sleep(0.4)
        raise NativeError(f"等不到 {native_id}（{timeout}s）：{last}")

    def wait_text(self, text: str, timeout: float = 30, role: str = "statictext") -> dict:
        """按可见文本等元素，且要求 name/value 与 text 完全相等。

        为什么不用 `find --text` 直接认：它按包含匹配，用户自己那条消息里也有同样的
        字（比如提示词里写了测试标记），会把「输入框/用户气泡」当成助手回复。
        """
        deadline = time.time() + timeout
        last = ""
        while time.time() < deadline:
            try:
                payload = self.agent(
                    "find", "--window-id", self.main_window_id(),
                    "--role", role, "--text", text, "--limit", "0",
                )
                matches = (payload.get("data") or {}).get("matches") or []
                for match in matches:
                    if text in (match.get("name"), match.get("value")):
                        return match
            except NativeError as exc:
                last = str(exc)
            time.sleep(0.5)
        raise NativeError(f"等不到文本 {text!r}（{timeout}s）{('：' + last) if last else ''}")

    def wait_text_element(self, native_id: str, text: str, timeout: float = 20) -> dict:
        """静态文本双证：identifier 存在 + 同文案的静态文本存在。

        Text 在 `find` 里通常没有 ref_id（不能 get/click）；返回的 match 仅用于断言。
        """
        self.wait_native(native_id, timeout=timeout)
        return self.wait_text(text, timeout=min(timeout, 10))

    def require_ref(self, match: dict, label: str = "元素") -> str:
        """取可交互元素的 ref_id；Text/分隔线没有 ref 时给出明确错误。"""
        ref = match.get("ref_id")
        if not ref:
            raise NativeError(f"{label}不可交互（没有 ref_id）：{match}")
        return ref

    def _sidebar_scroll_areas(self) -> list[str]:
        """右栏里所有可滚动区域，按面积从大到小排序。

        右栏可能同时有外层面板 ScrollView 和内层列表/网格 ScrollView；外层先滚
        不会触发列表分页，所以调用方要逐个试。
        """
        state = self.bridge.state()
        sidebar = (state.get("layout") or {}).get("right_sidebar") or {}
        if not sidebar:
            raise NativeError("bridge.state 没有 right_sidebar 布局，无法定位滚动区")
        payload = self.agent(
            "find", "--window-id", self.main_window_id(),
            "--role", "scrollarea", "--limit", "0",
        )
        matches = (payload.get("data") or {}).get("matches") or []
        if not payload.get("ok") or not matches:
            raise NativeError(f"右栏找不到可滚动区域：{payload.get('error')}")
        left = float(sidebar["x"])
        right = left + float(sidebar["width"])
        found: list[tuple[float, str]] = []
        skipped_no_ref = 0
        for match in matches:
            ref = match.get("ref_id")
            if not ref:
                skipped_no_ref += 1
                continue
            try:
                box = self.bounds_of(match)
            except NativeError:
                continue
            if box["x"] + box["width"] > left + 5 and box["x"] < right - 5:
                found.append((box["width"] * box["height"], ref))
        if not found:
            detail = f"（{skipped_no_ref} 个 scrollarea 没有 ref_id，不可交互）" if skipped_no_ref else ""
            raise NativeError(f"右栏找不到可滚动区域{detail}")
        found.sort(reverse=True)
        return [ref for _, ref in found]

    def _sidebar_scroll_area(self) -> str:
        return self._sidebar_scroll_areas()[0]

    def scroll_sidebar_to_top(self) -> None:
        """把右栏列表滚回顶部（best-effort；面板重开后新数据在最上面）。"""
        try:
            refs = self._sidebar_scroll_areas()
        except NativeError:
            return
        for ref in refs:
            try:
                for _ in range(2):
                    self.agent("scroll", ref, "--direction", "up", "--amount", "1000")
            except NativeError:
                continue

    def scroll_sidebar_until(self, native_id: str, timeout: float = 30,
                             pause: float = 0.4) -> dict:
        """语义滚动右栏，直到 identifier 出现。

        不走 snapshot / scroll-to：CEF 同存时整窗 snapshot 会失败或很慢，导致 60s
        一次有效滚动都没投出去。`find --role scrollarea` + AX Scroll 足够触发列表
        的 onAppear 分页。
        """
        deadline = time.time() + timeout
        last = ""
        refs: list[str] = []
        ref_index = 0
        while time.time() < deadline:
            try:
                return self.find_native(native_id)
            except NativeError as exc:
                last = str(exc)
            try:
                if not refs:
                    refs = self._sidebar_scroll_areas()
                    ref_index = 0
                ref = refs[ref_index % len(refs)]
                payload = self.agent(
                    "scroll", ref, "--direction", "down", "--amount", "300"
                )
                ref_index += 1
                if not payload.get("ok"):
                    raise NativeError(f"滚动失败：{payload.get('error')}")
            except NativeError as exc:
                last = str(exc)
                refs = []  # 列表重挂/引用失效：下一轮重新找滚动区
                ref_index = 0
            time.sleep(pause)
        raise NativeError(f"滚动 {timeout:.0f}s 仍看不到 {native_id}{('：' + last) if last else ''}")

    def type_native(self, native_id: str, text: str, timeout: float = 30,
                    headed: bool = False) -> dict:
        """输入文本；SwiftUI TextField 的 AX set-value 不触发绑定，headed 走物理键盘。"""
        element = self.wait_native(native_id, timeout=timeout)
        args = ["type", element["ref_id"], text]
        if headed:
            args.append("--headed")
        payload = self.agent(*args)
        if not payload.get("ok"):
            raise NativeError(f"输入到 {native_id} 失败：{payload.get('error')}")
        return payload

    def clear_native(self, native_id: str, timeout: float = 30) -> dict:
        element = self.wait_native(native_id, timeout=timeout)
        payload = self.agent("clear", element["ref_id"])
        if not payload.get("ok"):
            raise NativeError(f"清空 {native_id} 失败：{payload.get('error')}")
        return payload

    def set_value_native(self, native_id: str, text: str, timeout: float = 30) -> dict:
        """直接写 AX value（SwiftUI TextField 在 headless 下拒绝物理键入）。"""
        element = self.wait_native(native_id, timeout=timeout)
        payload = self.agent("set-value", element["ref_id"], text)
        if not payload.get("ok"):
            raise NativeError(f"写值到 {native_id} 失败：{payload.get('error')}")
        return payload

    def click_native(self, native_id: str, surface: str | None = None) -> dict:
        element = self.find_native(native_id, surface)
        payload = self.agent("click", element["ref_id"])
        if not payload.get("ok"):
            raise NativeError(f"点击 {native_id} 失败：{payload.get('error')}")
        return payload

    def right_click_native(self, native_id: str, surface: str | None = None) -> dict:
        """右键元素打开上下文菜单：agent-desktop 语义 right-click 优先，Peekaboo --right 兜底。"""
        errors: list[str] = []
        try:
            element = self.find_native(native_id, surface)
            ref = element.get("ref_id")
            if not ref:
                raise NativeError(f"元素没有 ref_id：{element}")
            payload = self.agent("right-click", ref)
            if payload.get("ok"):
                return payload
            errors.append(f"agent-desktop：{payload.get('error')}")
        except NativeError as exc:
            errors.append(f"agent-desktop：{exc}")
        try:
            payload = self.peek_see_window()
            data = payload.get("data") or {}
            match = next(
                (e for e in data.get("ui_elements") or []
                 if str(e.get("identifier") or "") == native_id),
                None,
            )
            if not match:
                raise NativeError(f"窗口树里找不到 identifier={native_id}")
            return self.peek_click(
                data.get("snapshot_id", ""), match["id"], self.peek_window_id(), right=True
            )
        except NativeError as exc:
            errors.append(f"Peekaboo：{exc}")
        raise NativeError(f"右键 {native_id} 失败：" + "；".join(errors))

    def mouse_wheel(self, x: float, y: float, dy: int = -10) -> dict:
        """在屏幕坐标投物理滚轮（分页/长列表用；要求目标 App 在前台）。"""
        payload = self.agent(
            "mouse-wheel", "--x", str(int(x)), "--y", str(int(y)),
            "--dy", str(dy), "--headed", timeout=30,
        )
        if not payload.get("ok"):
            raise NativeError(f"滚轮失败：{payload.get('error')}")
        return payload

    def click_ref(self, ref: str, headed: bool = False) -> dict:
        if not ref:
            raise NativeError("click_ref 需要 ref_id，收到空值（Text 元素不能点）")
        args = ["click", ref]
        if headed:
            # 点 popover 行会关弹层/抢焦点，agent-desktop 的交互策略只允许 headed。
            args.append("--headed")
        payload = self.agent(*args)
        if not payload.get("ok"):
            raise NativeError(f"点击 {ref} 失败：{payload.get('error')}")
        return payload

    def press(self, combo: str, window_id: str) -> dict:
        # 必须带 window-id：同机可能还有用户自己的同名 App，按名字会 AMBIGUOUS_TARGET。
        payload = self.agent("press", combo, "--window-id", window_id)
        if not payload.get("ok"):
            raise NativeError(f"按键 {combo} 失败：{payload.get('error')}")
        return payload

    def press_foreground(self, key: str) -> dict:
        """发全局按键给最前台 App（Peekaboo --foreground → CGEvent）。

        CEF 页面全屏后窗口在 AX 里不可见（agent-desktop / Peekaboo 都找不到窗口的
        focused element，`press` 被拒），只能走全局投递；调用方先确保目标 App 在最前。
        """
        return self.peek("press", key, "--foreground", "--json")

    def press_escape_foreground(self) -> None:
        """给最前台 App 发 Esc（System Events 全局按键）。

        sheet 开着时 agent-desktop/Peekaboo 的窗口聚焦校验会失败（key 是 sheet 不是主窗），
        这里直接投全局 key code 53；调用方必须先把测试实例拉到前台。
        """
        _run_system_events(
            'tell application "System Events" to key code 53', "发送 Esc 失败："
        )

    def _peek_press(self, key: str) -> None:
        self.peek("press", key, "--pid", str(self.pid), "--foreground", "--json")

    def close_menu(self) -> None:
        try:
            self.press("escape", window_id=self.main_window_id())
        except NativeError:
            # 不能退回 --app 按名字发送（会撞用户 App）；用 pid 定向。
            self._peek_press("escape")

    # ---------- Peekaboo ----------

    def peek(self, *args: str, timeout: float = 120) -> dict:
        payload = _run_json(["peekaboo", *args], timeout=timeout)
        if payload.get("success") is False:
            error = payload.get("error") or {}
            raise NativeError(f"Peekaboo {args[0] if args else ''} 失败：{error.get('message') or error}")
        return payload

    def peek_see_window(self) -> dict:
        return self.peek(
            "see", "--pid", str(self.pid), "--window-id", str(self.peek_window_id()), "--json"
        )

    def peek_see_app(self) -> dict:
        return self.peek("see", "--pid", str(self.pid), "--json")

    def peek_identifiers(self) -> set[str]:
        """Peekaboo 窗口树里的 identifier 集合（agent-desktop 读树不全时的兜底）。"""
        payload = self.peek_see_window()
        data = payload.get("data") or {}
        return {
            str(element.get("identifier"))
            for element in data.get("ui_elements") or []
            if element.get("identifier")
        }

    def peek_has_identifier(self, identifier: str, timeout: float = 5) -> bool:
        deadline = time.time() + timeout
        while time.time() < deadline:
            if identifier in self.peek_identifiers():
                return True
            time.sleep(0.3)
        return False

    def peek_click(self, snapshot_id: str, element_id: str, window_id: int | None = None,
                   right: bool = False) -> dict:
        args = [
            "click", "--on", element_id, "--snapshot", snapshot_id, "--pid", str(self.pid),
        ]
        if window_id is not None:
            args += ["--window-id", str(window_id)]
        if right:
            args.append("--right")
        payload = self.peek(*args, "--json")
        if not payload.get("success"):
            raise NativeError(f"Peekaboo 点击 {element_id} 失败：{payload.get('error')}")
        return payload

    def _menu_match(self, label: str) -> tuple[dict | None, str]:
        payload = self.peek_see_app()
        data = payload.get("data") or {}
        match = next(
            (e for e in data.get("ui_elements") or []
             if e.get("label") == label or e.get("title") == label),
            None,
        )
        return match, data.get("snapshot_id", "")

    def wait_menu_item(self, label: str, timeout: float = 6) -> tuple[dict, str]:
        deadline = time.time() + timeout
        while time.time() < deadline:
            match, snapshot_id = self._menu_match(label)
            if match:
                return match, snapshot_id
            time.sleep(0.3)
        raise NativeError(f"菜单里找不到 {label}")

    def open_overflow_menu(self) -> dict:
        payload = self.peek_see_window()
        data = payload.get("data") or {}
        match = next(
            (e for e in data.get("ui_elements") or []
             if e.get("label") == "更多" or e.get("identifier") == "topbar.overflow"),
            None,
        )
        if not match:
            raise NativeError("找不到顶栏「更多」按钮")
        result = self.peek_click(data["snapshot_id"], match["id"], self.peek_window_id())
        self.wait_menu_item("清除浏览数据")
        return result

    def activate_menu_item(self, index: int) -> None:
        """菜单已打开时，用 Down×index + Return 选中第 index 项（1-based）。

        不按菜单项坐标点：SwiftUI Menu popup 的坐标点击偶发 “No pressable element”。
        """
        for _ in range(index):
            self._peek_press("down")
            time.sleep(0.2)
        self._peek_press("return")

    def peek_button(self, label: str) -> dict | None:
        payload = self.peek_see_app()
        data = payload.get("data") or {}
        match = next(
            (e for e in data.get("ui_elements") or []
             if e.get("role") == "button"
             and (e.get("label") == label or e.get("title") == label)),
            None,
        )
        if not match:
            return None
        return {"snapshot_id": data.get("snapshot_id", ""), "element": match}

    def peek_has_button(self, label: str) -> bool:
        return self.peek_button(label) is not None

    def peek_click_button(self, label: str) -> bool:
        found = self.peek_button(label)
        if not found:
            return False
        self.peek_click(found["snapshot_id"], found["element"]["id"])
        return True

    def menu_entries(self) -> list[dict]:
        """当前菜单条目的 Peekaboo 元素（按 AX 顺序；角色随系统可能为 other/menuitem）。"""
        payload = self.peek_see_app()
        return [
            e for e in (payload.get("data") or {}).get("ui_elements") or []
            if e.get("role") in ("other", "menuitem", "menu_item")
            and (e.get("label") or e.get("title"))
        ]

    def menu_label_list(self) -> list[str]:
        return [str(e.get("label") or e.get("title")) for e in self.menu_entries()]

    def menu_labels(self) -> set[str]:
        return set(self.menu_label_list())

    # ---------- 状态 / 前台 ----------

    def state(self, timeout: float = 60) -> dict:
        return self.bridge.state(timeout=timeout)

    def wait_front(self, bundle_id: str, timeout: float = 8) -> bool:
        deadline = time.time() + timeout
        while time.time() < deadline:
            if self.state().get("frontmost", "") == bundle_id:
                return True
            time.sleep(0.2)
        return False

    def activate(self, timeout: float = 8) -> None:
        """把测试实例拉到前台（物理拖拽 / 键盘用例用；focus() 只负责改完还回去）。

        不能用 `open -b`：测试实例和普通 dev app 共用同一份 .app 路径，LaunchServices
        会把激活请求落到已在运行的普通 app 上。按 PID + window-id 聚焦才能命中本实例。
        """
        self.dismiss_sheets()
        window_id = self.main_window_id()
        self.peek(
            "window", "focus", "--pid", str(self.pid),
            "--window-id", window_id.removeprefix("w-"),
            "--bring-to-current-space", "--json",
        )
        if not self.wait_front(self.bundle_id, timeout=timeout):
            raise NativeError(f"无法把测试实例拉到前台：{self.bundle_id}")

    def _bundle_running(self, bundle_id: str) -> bool:
        try:
            out = subprocess.run(
                ["lsappinfo", "list"], capture_output=True, text=True, timeout=5
            ).stdout
        except Exception as exc:
            print(f"warning: lsappinfo 失败：{exc}", file=sys.stderr)
            return False
        return f'bundleID="{bundle_id}"' in out

    def ensure_user_front(self) -> dict:
        front = self.state().get("frontmost", "")
        # 只在原前台 App 还活着时切回去；别为了测试把用户已退出的 App 拉起来。
        if front == self.bundle_id:
            target = self.front_bundle
            if not target or not self._bundle_running(target):
                # 启动时记录的前台可能是上一轮的测试实例（已退出）或为空；
                # 无人值守跑时用 Finder 兜底，保证「后台行为」有可恢复的前台。
                target = "com.apple.finder"
            subprocess.run(["open", "-b", target], check=False)
            self.wait_front(target)
        return self.state()

    @contextmanager
    def focus(self):
        fd = locks.acquire("focus")
        before = ""
        try:
            before = self.state().get("frontmost", "")
            yield before
        finally:
            try:
                try:
                    # 面板没关时桥会被 app-modal 阻塞；失败路径别等满 60s。
                    current = self.state(timeout=5).get("frontmost", "")
                except Exception as exc:
                    print(f"warning: 读前台失败：{exc}", file=sys.stderr)
                    current = None  # 读不到也必须尝试还原，别把用户卡在测试实例前台
                if before and current != before and self._bundle_running(before):
                    subprocess.run(["open", "-b", before], check=False)
                    if current is None:
                        print(f"warning: 读不到前台，已尝试恢复：{before}", file=sys.stderr)
                    elif not self.wait_front(before):
                        print(f"warning: 前台未恢复：{before}", file=sys.stderr)
            finally:
                os.close(fd)

    # ---------- 窗口 / 文件面板 ----------

    def resize(self, width: int, height: int) -> None:
        self.bridge.resize_window(width, height)
        time.sleep(0.4)
        self._main_window = None
        self._peek_window = None

    def panel_window(self) -> dict | None:
        """文件面板是 app-modal 的独立窗口（宽度 > 500，且不是主窗）。

        不能用窗口标题排除主窗：测试实例的标题带 `[uitest:<slug>]`（design.md §12），
        按标题认会把主窗当成面板。
        """
        try:
            main_id = self.main_window_id()
        except NativeError:
            main_id = None
        for window in self.windows():
            bounds = window.get("bounds") or {}
            if window.get("id") == main_id:
                continue
            # 关闭的设置窗只是隐藏，仍留在 list-windows 里；不看 visible/accessible
            # 会把它当成文件面板，后续 AX 查找直接 ACTION_NOT_SUPPORTED。
            if not window.get("visible", True) or not window.get("accessible", True):
                continue
            # 可见的设置窗同样满足「非主窗 + 宽 > 500」，但它不是文件面板。
            if str(window.get("title") or "").endswith("设置"):
                continue
            if bounds.get("width", 0) > 500:
                return window
        return None

    def wait_panel(self, timeout: float = 15) -> dict:
        deadline = time.time() + timeout
        while time.time() < deadline:
            panel = self.panel_window()
            if panel:
                return panel
            time.sleep(0.3)
        raise NativeError("文件面板没有出现")

    def _wait_panel_gone(self, timeout: float) -> bool:
        deadline = time.time() + timeout
        while time.time() < deadline:
            if not self.panel_window():
                return True
            time.sleep(0.3)
        return False

    def _find_in_window(self, window_id: str, *args: str) -> dict | None:
        payload = self.agent("find", "--window-id", window_id, *args)
        if not payload.get("ok"):
            raise NativeError(f"窗口内查找失败：{payload.get('error')}")
        matches = (payload.get("data") or {}).get("matches") or []
        return matches[0] if matches else None

    def close_panels(self) -> None:
        """失败兜底：关掉菜单/面板，别把用户卡在模态框里（面板期间不能调桥）。"""
        try:
            self.close_menu()
        except NativeError:
            pass
        for _ in range(3):
            panel = self.panel_window()
            if panel:
                button = self._find_in_window(panel["id"], "--role", "button", "--name", "取消")
                try:
                    if button:
                        self.click_ref(button["ref_id"])
                    else:
                        self._peek_press("escape")
                except NativeError as exc:
                    print(f"warning: 关闭文件面板失败：{exc}", file=sys.stderr)
                time.sleep(0.5)
                continue
            # app-modal NSAlert 不是常规窗口；用 Peekaboo 按 pid 关。
            if self.peek_click_button("取消"):
                time.sleep(0.5)
                continue
            return
        if self.panel_window():
            raise NativeError("文件面板没有关闭（bridge 会被 app-modal 阻塞）")

    def open_file_panel(self) -> None:
        """打开「打开文件…」面板；测试实例的默认目录由 LocalPaths.testOpenDirectory 指定。

        面板是 app-modal：打开期间 bridge 会被阻塞，直到面板关闭。后台打开会让窗口
        被系统收走、runModal 不返回，所以先激活实例；面板期间只用 AX 交互。
        """
        self.activate()
        self.bridge.call("open_file_panel")
        self.wait_panel()

    def choose_file_in_panel(self, name: str) -> None:
        """选中文件；AXOpen 会直接打开并关闭面板（不关就点「打开」）。"""
        panel = self.wait_panel()
        match = self._find_in_window(panel["id"], "--role", "textfield", "--value", name)
        if not match:
            raise NativeError(f"文件面板里找不到 {name}")
        self.click_ref(match["ref_id"])
        if self._wait_panel_gone(3):
            return
        button = self._find_in_window(panel["id"], "--role", "button", "--name", "打开")
        if not button:
            raise NativeError("文件面板里找不到「打开」按钮")
        self.click_ref(button["ref_id"])
        if not self._wait_panel_gone(10):
            raise NativeError("文件面板没有关闭（bridge 会被 app-modal 阻塞）")
