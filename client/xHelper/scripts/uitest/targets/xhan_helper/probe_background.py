#!/usr/bin/env python3
"""P0a 探针：Peekaboo 与 agent-desktop 能否在后台驱动 xhanHelper 的 SwiftUI 工具栏。

默认只做「引擎切换 → 恢复」这一组可逆动作；它不启动 App，要求 xhanHelper 已在运行、
浏览器右栏已打开、且当前是 http(s) 页面。

会写站点引擎偏好（App 的既有行为），脚本在结束时把偏好恢复原样。
--include-menu 会打开顶栏 `⋯` 菜单。实测 Peekaboo 打开它会抢前台，agent-desktop 直接
POLICY_DENIED，所以默认关闭；开启后脚本会尝试把前台 App 还回去。

用法（仓库根目录）：
  python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --dry-run
  python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py
  python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --include-menu
  python3 client/xHelper/scripts/uitest/targets/xhan_helper/probe_background.py --self-test

输出目录默认 .opencode/html/uitest-probe/<时间戳>/（已被 gitignore）。
"""

import argparse
import base64
import datetime as dt
import html
import json
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path

APP = "xhanHelper"
ENGINE_HELP_PREFIX = "当前："
ENGINE_CEF = "主引擎（Chromium）"
ENGINE_COMPAT = "兼容模式（WebKit）"
MENU_NAMES = ("更多", "更多按钮")
PREFS_KEYS = ("xhan_engine_preferences_prod", "xhan_engine_preferences_dev")


class ProbeError(RuntimeError):
    pass


def repo_root() -> Path:
    return Path(__file__).resolve().parents[6]


def run(cmd, timeout=120):
    t0 = time.perf_counter()
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    except FileNotFoundError as exc:
        raise ProbeError("找不到命令：%s" % cmd[0]) from exc
    except subprocess.TimeoutExpired as exc:
        raise ProbeError("命令超时（%ss）：%s" % (timeout, " ".join(cmd))) from exc
    return {
        "cmd": cmd,
        "rc": p.returncode,
        "out": p.stdout,
        "err": p.stderr,
        "ms": int((time.perf_counter() - t0) * 1000),
    }


def run_json(cmd, timeout=120):
    r = run(cmd, timeout)
    try:
        payload = json.loads(r["out"])
    except json.JSONDecodeError as exc:
        raise ProbeError(
            "%s 返回非 JSON（rc=%s）：%s / %s"
            % (cmd[0], r["rc"], r["out"][:300], r["err"][:300])
        ) from exc
    return r, payload


def which(name):
    return shutil.which(name)


def front_app():
    r = run(["lsappinfo", "front"], timeout=15)
    asn = r["out"].strip().rstrip(":")
    if not asn.startswith("ASN:"):
        raise ProbeError("拿不到前台 App：%r" % r["out"])
    name_out = run(["lsappinfo", "info", "-only", "name", asn], timeout=15)["out"]
    bid_out = run(["lsappinfo", "info", "-only", "bundleID", asn], timeout=15)["out"]
    name_match = re.search(r'"([^"]+)"', name_out)
    bid_match = re.search(r'bundleID="([^"]+)"', bid_out)
    return {
        "asn": asn,
        "name": name_match.group(1) if name_match else "?",
        "bundle_id": bid_match.group(1) if bid_match else None,
    }


def build_mouse_helper(outdir: Path) -> Path:
    src = outdir / "mousepos.swift"
    src.write_text("import AppKit\nprint(NSEvent.mouseLocation)\n", encoding="utf-8")
    binary = outdir / "mousepos"
    r = run(["swiftc", "-O", str(src), "-o", str(binary)], timeout=180)
    if r["rc"] != 0:
        raise ProbeError("编译 mousepos 失败：%s" % r["err"][:500])
    return binary


def mouse_pos(helper: Path):
    out = run([str(helper)], timeout=15)["out"].strip()
    m = re.match(r"\(([-\d.]+), ([-\d.]+)\)", out)
    if not m:
        raise ProbeError("读不到鼠标位置：%r" % out)
    return {"x": float(m.group(1)), "y": float(m.group(2))}


def app_metrics(pid):
    main = run(["ps", "-p", str(pid), "-o", "command="], timeout=15)["out"].strip()
    if "/Contents/MacOS/" not in main:
        raise ProbeError("拿不到 pid %s 的 App 路径" % pid)
    prefix = main.rsplit("/MacOS/", 1)[0]
    r = run(["ps", "-axo", "pid=,rss=,%cpu=,command="], timeout=15)
    rss_kb = 0
    cpu = 0.0
    count = 0
    for line in r["out"].splitlines():
        parts = line.strip().split(None, 3)
        if len(parts) < 4 or prefix not in parts[3]:
            continue
        rss_kb += int(parts[1])
        cpu += float(parts[2])
        count += 1
    return {"processes": count, "rss_mb": round(rss_kb / 1024.0, 1), "cpu_pct": round(cpu, 1)}


def app_pids(app):
    r = run(["ps", "-axo", "pid=,command="], timeout=15)
    suffix = "/%s.app/Contents/MacOS/%s" % (app, app)
    pids = []
    for line in r["out"].splitlines():
        parts = line.strip().split(None, 1)
        if len(parts) != 2:
            continue
        executable = parts[1].split(None, 1)[0]
        if executable.endswith(suffix):
            pids.append(int(parts[0]))
    if not pids:
        raise ProbeError("%s 未运行（没找到 %s）" % (app, suffix))
    return sorted(pids)


def bundle_id_for_pid(pid):
    """按目标 pid 解析 bundle id（同名多实例时不能按 app 名字取，会取到别的实例）。"""
    r = run(["lsappinfo", "find", "pid=%d" % pid], timeout=15)
    asn = r["out"].strip().splitlines()[0].strip() if r["rc"] == 0 and r["out"].strip() else ""
    if asn:
        r = run(["lsappinfo", "info", "-only", "bundleID", asn], timeout=15)
        parts = r["out"].split('"') if r["rc"] == 0 else []
        if len(parts) >= 3 and parts[1]:
            return parts[1]
    raise ProbeError("拿不到 pid %d 的 bundle id" % pid)


# ---------- 偏好快照 / 恢复 ----------


def prefs_path(bid):
    candidates = [
        Path.home() / "Library/Preferences" / ("%s.plist" % bid),
        Path.home() / "Library/Containers" / bid / "Data/Library/Preferences" / ("%s.plist" % bid),
    ]
    for path in candidates:
        if path.exists():
            return path
    return None


def prefs_snapshot(plist: Path):
    stored = {}
    for key in PREFS_KEYS:
        r = run(["plutil", "-extract", key, "json", "-o", "-", str(plist)], timeout=15)
        if r["rc"] == 0:
            try:
                stored[key] = json.loads(r["out"])
            except json.JSONDecodeError as exc:
                raise ProbeError("偏好 %s 不是合法 JSON：%s" % (key, r["out"][:300])) from exc
        elif "No value at that key path" in r["err"]:
            stored[key] = None
        else:
            raise ProbeError("读取偏好 %s 失败：%s" % (key, (r["err"] or r["out"])[:300]))
    return stored


def restore_prefs(plist: Path, stored):
    domain = str(plist.with_suffix(""))
    for key, value in stored.items():
        if value is None:
            run(["defaults", "delete", domain, key], timeout=15)
            continue
        args = ["defaults", "write", domain, key, "-dict"]
        for k in sorted(value):
            args.extend([k, str(value[k])])
        run(args, timeout=15)
    now = prefs_snapshot(plist)
    time.sleep(0.5)
    now_again = prefs_snapshot(plist)
    return now == stored and now_again == stored, now_again


def screen_locked():
    r = run(["ioreg", "-n", "Root", "-d1", "-a"], timeout=15)
    if r["rc"] != 0:
        raise ProbeError("读锁屏状态失败：%s" % (r["err"] or r["out"])[:300])
    return bool(re.search(r"<key>CGSSessionScreenIsLocked</key>\s*<true\s*/>", r["out"]))


# ---------- 窗口 / 元素 ----------


def area(bounds):
    return float(bounds.get("width", 0)) * float(bounds.get("height", 0))


def agent_window(app, pid):
    _, payload = run_json(["agent-desktop", "list-windows", "--app", app])
    if not payload.get("ok"):
        raise ProbeError("agent-desktop list-windows 失败：%s" % payload.get("error"))
    windows = payload.get("data") or []
    if isinstance(windows, dict):
        windows = windows.get("windows") or []
    usable = [
        w for w in windows
        if w.get("pid") == pid and w.get("visible") and area(w.get("bounds", {})) > 10000
    ]
    if not usable:
        summary = [
            {"id": w.get("id"), "pid": w.get("pid"), "accessible": w.get("accessible"),
             "bounds": w.get("bounds")}
            for w in windows[:6]
        ]
        raise ProbeError("pid %s 没有可访问窗口：%s" % (pid, summary))
    win = max(usable, key=lambda w: area(w.get("bounds", {})))
    return {"id": win["id"], "pid": win["pid"], "bounds": win["bounds"]}


def peekaboo_window(app, pid):
    _, payload = run_json(["peekaboo", "window", "list", "--pid", str(pid), "--json"])
    if not payload.get("success"):
        raise ProbeError("peekaboo window list 失败：%s" % payload.get("error"))
    windows = (payload.get("data") or {}).get("windows") or []
    usable = [w for w in windows if w.get("observation_capability") == "combined_eligible"]
    if not usable:
        summary = [
            {
                "id": w.get("window_id"),
                "capability": w.get("observation_capability"),
                "reason": w.get("observation_capability_reason"),
            }
            for w in windows[:4]
        ]
        warnings = (payload.get("data") or {}).get("inventory_warnings") or []
        raise ProbeError("pid %s 没有可观察窗口：%s；%s" % (pid, summary, warnings[:2]))
    win = max(usable, key=lambda w: area(w.get("bounds", {})))
    return {
        "id": win["window_id"],
        "pid": (payload.get("data") or {}).get("target_application_info", {}).get("pid", pid),
        "bounds": win.get("bounds", {}),
    }


def flatten(node, acc):
    if not isinstance(node, dict):
        return
    if node.get("ref_id"):
        acc.append(node)
    for child in node.get("children") or []:
        flatten(child, acc)


def agent_surface_names(app, surface, window_id):
    try:
        _, payload = run_json([
            "agent-desktop", "snapshot", "--app", app, "--window-id", window_id,
            "--surface", surface, "--compact",
        ], timeout=30)
    except ProbeError:
        return None
    if not payload.get("ok"):
        return None
    nodes = []
    flatten((payload.get("data") or {}).get("tree"), nodes)
    return sorted({str(n.get("name")) for n in nodes if n.get("name")})


def find_agent_engine(nodes):
    idx = next((i for i, n in enumerate(nodes) if n.get("name") == "倾斜矩形上的照片"), None)
    if idx is not None:
        for node in nodes[idx + 1:]:
            if node.get("role") == "button" and node.get("name") in ("地球仪键", "Safari浏览器", "Safari"):
                return node
    return None


def peekaboo_engine(elements):
    return next(
        (e for e in elements if str(e.get("help") or "").startswith(ENGINE_HELP_PREFIX)),
        None,
    )


class Peekaboo:
    name = "peekaboo"

    def __init__(self, app, win):
        self.app = app
        self.wid = win["id"]
        self.pid = win["pid"]

    def observe(self):
        _, payload = run_json([
            "peekaboo", "see", "--pid", str(self.pid), "--window-id", str(self.wid),
            "--tree", "--no-screenshot", "--json",
        ])
        if not payload.get("success"):
            raise ProbeError("peekaboo see 失败：%s" % payload.get("error"))
        data = payload.get("data") or {}
        elements = data.get("ui_elements") or []
        return {
            "snapshot_id": data.get("snapshot_id"),
            "elements": elements,
            "engine": peekaboo_engine(elements),
        }

    def click_engine(self, obs):
        engine = obs.get("engine")
        if not engine:
            raise ProbeError("快照里找不到引擎切换按钮")
        _, payload = run_json([
            "peekaboo", "click", "--on", engine["id"], "--snapshot", obs["snapshot_id"],
            "--pid", str(self.pid), "--window-id", str(self.wid), "--json",
        ])
        if not payload.get("success"):
            raise ProbeError("peekaboo click 失败：%s" % payload.get("error"))
        return payload

    def tab_closes(self, obs):
        out = []
        for element in obs["elements"]:
            if element.get("identifier") != "xmark":
                continue
            help_text = str(element.get("help") or "")
            if help_text.startswith("全部关闭"):
                continue
            bounds = element.get("bounds") or {}
            if 82 <= float(bounds.get("y", 0)) <= 95:
                out.append((float(bounds.get("x", 0)), element["id"], help_text))
        return sorted(out)

    def close_tab(self, obs, target_x, target_label):
        matches = [
            c for c in self.tab_closes(obs)
            if abs(c[0] - target_x) <= 2 and (not target_label or c[2] == target_label)
        ]
        if len(matches) != 1:
            return False
        _, element_id, _ = matches[0]
        _, payload = run_json([
            "peekaboo", "click", "--on", element_id, "--snapshot", obs["snapshot_id"],
            "--pid", str(self.pid), "--window-id", str(self.wid), "--json",
        ])
        return bool(payload.get("success"))

    def screenshot(self, path):
        _, payload = run_json([
            "peekaboo", "see", "--pid", str(self.pid), "--window-id", str(self.wid),
            "--json", "--path", str(path),
        ], timeout=180)
        return bool(payload.get("success")) and path.exists()


class AgentDesktop:
    name = "agent-desktop"

    def __init__(self, app, win):
        self.app = app
        self.wid = win["id"]

    def observe(self):
        _, payload = run_json([
            "agent-desktop", "snapshot", "--window-id", self.wid, "-i", "--compact",
        ])
        if not payload.get("ok"):
            raise ProbeError("agent-desktop snapshot 失败：%s" % payload.get("error"))
        data = payload.get("data") or {}
        nodes = []
        flatten(data.get("tree"), nodes)
        return {
            "snapshot_id": data.get("snapshot_id"),
            "nodes": nodes,
            "engine": find_agent_engine(nodes),
        }

    def click_engine(self, obs):
        engine = obs.get("engine")
        if not engine:
            raise ProbeError("快照里找不到引擎切换按钮")
        _, payload = run_json(["agent-desktop", "click", engine["ref_id"]])
        if not payload.get("ok"):
            raise ProbeError("agent-desktop click 失败：%s" % payload.get("error"))
        return payload

    def tab_closes(self, obs):
        refs = [
            n for n in obs["nodes"]
            if n.get("role") == "button" and n.get("name") == "关闭"
        ]
        out = []
        for node in refs:
            _, payload = run_json(
                ["agent-desktop", "get", node["ref_id"], "--property", "bounds"], timeout=30
            )
            value = ((payload.get("data") or {}).get("value") or {})
            y = float(value.get("y", 0))
            if 82 <= y <= 95:
                # 关闭按钮的 name 恒为「关闭」，标题在 tab chip 上；agent 这边只能靠坐标
                out.append((float(value.get("x", 0)), node["ref_id"], None))
        return sorted(out)

    def close_tab(self, obs, target_x, target_label):
        matches = [
            c for c in self.tab_closes(obs)
            if abs(c[0] - target_x) <= 2 and (not target_label or c[2] == target_label)
        ]
        if len(matches) != 1:
            return False
        _, ref, _ = matches[0]
        _, payload = run_json(["agent-desktop", "click", ref])
        return bool(payload.get("ok"))

    def screenshot(self, path):
        _, payload = run_json([
            "agent-desktop", "screenshot", "--window-id", self.wid, str(path),
        ], timeout=180)
        return bool(payload.get("ok")) and path.exists()


MAKERS = {"peekaboo": Peekaboo, "agent-desktop": AgentDesktop}


def engine_state(obs):
    engine = obs.get("engine") or {}
    help_text = str(engine.get("help") or "")
    # 兼容模式的 help 里也含「主引擎（Chromium）」，必须按「当前：」后的前缀判
    if help_text.startswith("当前：主引擎"):
        return "cef"
    if help_text.startswith("当前：兼容模式"):
        return "compat"
    # agent-desktop 的 snapshot 不带 help，引擎状态在 name 上
    name = str(engine.get("name") or engine.get("label") or "")
    if name == "地球仪键":
        return "cef"
    if name in ("Safari浏览器", "Safari"):
        return "compat"
    return "unknown"


def wait_engine(tool, expected, timeout=30, samples=None):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        obs = tool.observe()
        last = engine_state(obs)
        if samples is not None:
            samples.append({"t": round(time.time(), 2), "state": last})
        if last == expected:
            return obs
        time.sleep(0.4)
    raise ProbeError("等待引擎状态 %s 超时（最后看到 %s）" % (expected, last))


def click_summary(tool_name, payload):
    if tool_name == "peekaboo":
        outcome = payload.get("outcome") or {}
        return {
            "state": outcome.get("state"),
            "mechanism": outcome.get("delivery_mechanism"),
            "effect": outcome.get("effect"),
        }
    return (payload.get("data") or {}).get("disposition") or {}


def record_new_tab(tool, baseline, timeout=6, interval=0.3):
    """点击后立刻轮询，谁先长到 baseline+1 谁就是新 tab。

    超过 baseline+1 视为有人插队：不记录、不关闭。
    """
    deadline = time.time() + timeout
    while time.time() < deadline:
        obs = tool.observe()
        closes = tool.tab_closes(obs)
        count = len(closes)
        if count == baseline + 1 and closes:
            return obs, closes[-1]
        if count > baseline + 1:
            return None, None
        time.sleep(interval)
    return None, None


def close_new_tab(tool, baseline, original_state, probe_x, probe_label):
    """只关点击后立刻记录的那一颗 tab（坐标，Peekaboo 再叠加标题）。

    成功标准：tab 数比关之前少 1。用户后来插的 tab 留在原处；找不到/多个就停手。
    """
    obs = tool.observe()
    closes = tool.tab_closes(obs)
    matches = [
        c for c in closes
        if abs(c[0] - probe_x) <= 2 and (not probe_label or c[2] == probe_label)
    ]
    count_before = len(closes)
    state = engine_state(obs)
    if not matches:
        # 已经不在了：只接受“回到原引擎 + 回到基线计数”
        return state == original_state and count_before == baseline, count_before, state
    if len(matches) != 1:
        return False, count_before, state
    if not tool.close_tab(obs, probe_x, probe_label):
        return False, count_before, state
    time.sleep(1)
    obs2 = tool.observe()
    count_after = len(tool.tab_closes(obs2))
    # 不看坐标是否还在：用户 tab 可能顶到同一位置；只看少了一颗
    return count_after == count_before - 1, count_after, engine_state(obs2)


def probe_tool(name, app, pid, wins, outdir, mouse_helper, cleanup=None):
    tool = MAKERS[name](app, wins[name])
    result = {"tool": name, "checks": [], "errors": [], "timings": {}, "metrics": {}}

    def check(key, ok, detail="", level="required"):
        result["checks"].append({"key": key, "ok": bool(ok), "detail": detail, "level": level})

    t0 = time.perf_counter()
    front0 = front_app()
    mouse0 = mouse_pos(mouse_helper)
    metrics0 = app_metrics(pid)
    result["metrics"]["before"] = metrics0
    result["front"] = {"before": front0}
    result["mouse"] = {"before": mouse0}
    tabs0 = None
    state0 = None
    probe = None

    try:
        obs0 = tool.observe()
        result["timings"]["observe_ms"] = int((time.perf_counter() - t0) * 1000)
        state0 = engine_state(obs0)
        check("observe", bool(obs0.get("engine")), "引擎状态=%s" % state0)
        if state0 == "unknown":
            raise ProbeError("读不出引擎状态（浏览器右栏可能没开）")
        tabs0 = len(tool.tab_closes(obs0))

        target_state = "compat" if state0 == "cef" else "cef"
        t_click = time.perf_counter()
        payload = tool.click_engine(obs0)
        result["timings"]["click_ms"] = int((time.perf_counter() - t_click) * 1000)
        result["click"] = click_summary(name, payload)
        result["engine_before"] = obs0.get("engine")
        (outdir / ("%s-click.json" % name)).write_text(
            json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8"
        )
        obs_new, probe = record_new_tab(tool, tabs0)
        tabs_after_click = len(tool.tab_closes(obs_new)) if obs_new else tabs0
        result["tabs_after_click"] = tabs_after_click
        result["probe_tab"] = probe
        check(
            "new_tab",
            probe is not None,
            "基线 %d，点击后 %d" % (tabs0, tabs_after_click),
        )

        samples = []
        obs1 = wait_engine(tool, target_state, samples=samples)
        result["wait_samples"] = samples
        check("switch", True, "%s → %s" % (state0, target_state))

        if probe is not None:
            ok_tabs, tabs_now, state_now = close_new_tab(
                tool, tabs0, state0, probe[0], probe[2]
            )
        else:
            ok_tabs, tabs_now, state_now = False, tabs_after_click, engine_state(obs1)
        if not ok_tabs and cleanup is not None and probe is not None:
            # agent-desktop 在窗口边缘可能点不到被裁掉的关闭按钮；用 Peekaboo 兜底收尾
            try:
                fb_obs = cleanup.observe()
                fb_closes = cleanup.tab_closes(fb_obs)
                fb_matches = [c for c in fb_closes if abs(c[0] - probe[0]) <= 2]
                if len(fb_matches) == 1 and cleanup.close_tab(fb_obs, probe[0], None):
                    time.sleep(1)
                    fb_after = cleanup.observe()
                    fb_count = len(cleanup.tab_closes(fb_after))
                    if fb_count == len(fb_closes) - 1 or fb_count == tabs0:
                        ok_tabs = True
                        tabs_now = fb_count
                        state_now = engine_state(fb_after)
                        result["cleanup_fallback"] = "peekaboo"
            except ProbeError as exc:
                result["errors"].append("兜底清理失败：%s" % exc)
        check(
            "close_new_tab",
            ok_tabs,
            "基线 %d，当前 %d%s" % (
                tabs0, tabs_now,
                "（agent 关闭失败，Peekaboo 兜底）" if result.get("cleanup_fallback") else "",
            ),
        )
        check(
            "restore_state",
            state_now == state0,
            "当前引擎 %s（原 %s）" % (state_now, state0),
            level="warn",
        )
        check(
            "tabs_back_to_baseline",
            tabs_now == tabs0,
            "基线 %d，当前 %d" % (tabs0, tabs_now),
            level="warn",
        )

        front1 = front_app()
        mouse1 = mouse_pos(mouse_helper)
        result["front"]["after"] = front1
        result["mouse"]["after"] = mouse1
        check(
            "front_app_unchanged",
            front0["name"] == front1["name"],
            "%s → %s" % (front0["name"], front1["name"]),
            level="warn",
        )
        check(
            "mouse_unchanged",
            mouse0 == mouse1,
            "%s → %s" % (mouse0, mouse1),
            level="warn",
        )

        shot = outdir / ("%s-window.png" % name)
        try:
            shot_ok = tool.screenshot(shot)
        except ProbeError as shot_exc:
            result["errors"].append("截图失败：%s" % shot_exc)
            shot_ok = False
        check("screenshot", shot_ok, str(shot))
        result["screenshot"] = str(shot)

        result["metrics"]["after"] = app_metrics(pid)
        result["tabs"] = {"before": tabs0, "after": tabs_now}
        result["engine_after"] = state_now
    except ProbeError as exc:
        result["errors"].append(str(exc))
        check("flow", False, str(exc))
        try:
            result.setdefault("front", {})["after"] = front_app()
            result.setdefault("mouse", {})["after"] = mouse_pos(mouse_helper)
        except ProbeError as sample_exc:
            result["errors"].append("失败采样失败：%s" % sample_exc)
        if tabs0 is not None and state0 is not None and probe is not None:
            try:
                ok_tabs, tabs_now, state_now = close_new_tab(
                    tool, tabs0, state0, probe[0], probe[2]
                )
                check("tabs_clean_after_error", ok_tabs, "基线 %d，当前 %d" % (tabs0, tabs_now))
                check(
                    "restore_state_after_error",
                    state_now == state0,
                    "当前引擎 %s（原 %s）" % (state_now, state0),
                )
            except ProbeError as cleanup_exc:
                result["errors"].append("清理 tab 失败：%s" % cleanup_exc)
    result["timings"]["total_ms"] = int((time.perf_counter() - t0) * 1000)
    result["verdict"] = verdict(result)
    return result


def verdict(result):
    required = [c for c in result["checks"] if c["level"] == "required"]
    if result["errors"] or any(not c["ok"] for c in required):
        return "FAIL"
    if any(not c["ok"] for c in result["checks"] if c["level"] == "warn"):
        return "WARN"
    return "PASS"


# ---------- 菜单（opt-in） ----------


def probe_menu(app, agent_win, peek_win, outdir):
    """返回菜单测试结论。可能抢前台，只应人工开启。"""
    result = {"checks": [], "errors": []}
    used_foreground = False

    def check(key, ok, detail="", level="required"):
        result["checks"].append({"key": key, "ok": bool(ok), "detail": detail, "level": level})

    agent = AgentDesktop(app, agent_win)
    peek = Peekaboo(app, peek_win)
    front0 = front_app()
    result["front_before"] = front0
    old_bounds = agent_win["bounds"]
    try:
        _, payload = run_json([
            "agent-desktop", "resize-window", "--window-id", agent_win["id"],
            "--width", "980", "--height", str(int(old_bounds["height"])),
        ])
        if not payload.get("ok"):
            raise ProbeError("resize 失败：%s" % payload.get("error"))
        time.sleep(1)

        # agent-desktop：预期 POLICY_DENIED
        obs = agent.observe()
        menu_ref = next(
            (n["ref_id"] for n in obs["nodes"] if n.get("role") == "menubutton" and n.get("name") in MENU_NAMES),
            None,
        )
        check("agent_desktop_found_menu", bool(menu_ref), str(menu_ref))
        if menu_ref:
            _, payload = run_json(["agent-desktop", "click", menu_ref])
            code = (payload.get("error") or {}).get("code")
            result["agent_desktop_error"] = code
            check("agent_desktop_denied", code == "POLICY_DENIED", code or "opened")

        # Peekaboo：实测能打开菜单；重点看它有没有把 App 抢到前台
        obs = peek.observe()
        menu = next(
            (e for e in obs["elements"] if str(e.get("label") or "") in MENU_NAMES),
            None,
        )
        check("peekaboo_found_menu", bool(menu), str(menu and menu.get("id")))
        if menu:
            surfaces = ("menu", "popover")
            surfaces_before = {
                s: agent_surface_names(app, s, agent_win["id"]) for s in surfaces
            }
            _, payload = run_json([
                "peekaboo", "click", "--on", menu["id"], "--snapshot", obs["snapshot_id"],
                "--pid", str(peek.pid), "--window-id", str(peek.wid), "--json",
            ])
            check("peekaboo_click_accepted", bool(payload.get("success")), str(payload.get("error")))
            time.sleep(1)
            front_open = front_app()
            result["front_open"] = front_open
            result["focus_stolen"] = front_open["name"] != front0["name"]
            # 焦点变化是本次实验要记录的现象，不作为 PASS/FAIL 门槛
            check(
                "focus_unchanged",
                not result["focus_stolen"],
                "%s → %s" % (front0["name"], front_open["name"]),
                level="warn",
            )
            surfaces_open = {
                s: agent_surface_names(app, s, agent_win["id"]) for s in surfaces
            }
            new_names = {
                s: sorted(set(surfaces_open[s] or []) - set(surfaces_before[s] or []))
                for s in surfaces
            }
            result["menu_surfaces"] = {
                "before": surfaces_before, "open": surfaces_open, "new": new_names,
            }
            check(
                "menu_surface_opened",
                any(new_names.values()),
                str(new_names),
                level="info",
            )
            shot = outdir / "menu-open.png"
            check("menu_open_screenshot", window_screenshot(peek.wid, shot), str(shot))
            result["screenshot"] = str(shot)

            # 先试后台 Escape；被拒才前台（前台会换走焦点，事后还回去）
            _, close = run_json([
                "peekaboo", "press", "escape", "--pid", str(peek.pid),
                "--window-id", str(peek.wid), "--json",
            ])
            if not close.get("success"):
                _, close = run_json([
                    "peekaboo", "press", "escape", "--pid", str(peek.pid),
                    "--foreground", "--json",
                ])
                used_foreground = True
            check("escape_closed", bool(close.get("success")), str(close.get("error")))
            surfaces_closed = {
                s: agent_surface_names(app, s, agent_win["id"]) for s in surfaces
            }
            still_open = {
                s: sorted(set(surfaces_closed[s] or []) - set(surfaces_before[s] or []))
                for s in surfaces
            }
            result["menu_surfaces"]["closed"] = surfaces_closed
            result["menu_surfaces"]["still_open"] = still_open
            check(
                "menu_surface_closed",
                not any(still_open.values()),
                str(still_open),
                level="info",
            )
            closed_shot = outdir / "menu-closed.png"
            check("menu_closed_screenshot", window_screenshot(peek.wid, closed_shot), str(closed_shot))
    except ProbeError as exc:
        result["errors"].append(str(exc))
        check("flow", False, str(exc))
    finally:
        # 不管前面哪一步失败，都先把前台还回去，再恢复窗口宽度
        try:
            if result.get("focus_stolen") or used_foreground:
                bid = front0.get("bundle_id")
                if bid:
                    run(["open", "-b", bid], timeout=15)
                    time.sleep(1)
                    restored = front_app()
                    result["front_restored"] = restored
                    check(
                        "front_restored",
                        restored["name"] == front0["name"],
                        "%s → %s" % (front0["name"], restored["name"]),
                    )
                else:
                    check("front_restored", False, "拿不到原前台 bundle id")
        except ProbeError as exc:
            result["errors"].append("恢复前台失败：%s" % exc)
            check("front_restored", False, str(exc))
        try:
            run([
                "agent-desktop", "resize-window", "--window-id", agent_win["id"],
                "--width", str(int(old_bounds["width"])), "--height", str(int(old_bounds["height"])),
            ], timeout=60)
        except ProbeError as exc:
            result["errors"].append("恢复窗口宽度失败：%s" % exc)
    result["verdict"] = verdict(result)
    return result


# ---------- 报告 ----------


def thumb_b64(path: Path, outdir: Path):
    if not path or not path.exists():
        return None
    thumb = outdir / ("thumb-" + path.name)
    r = run(["sips", "-Z", "1200", str(path), "--out", str(thumb)], timeout=60)
    source = thumb if r["rc"] == 0 and thumb.exists() else path
    return "data:image/png;base64," + base64.b64encode(source.read_bytes()).decode()


def window_screenshot(window_id, path):
    r = run(["screencapture", "-x", "-l", str(window_id), str(path)], timeout=30)
    return r["rc"] == 0 and path.exists()


def report_markdown(report):
    lines = ["# 后台 UI 驱动探针（P0a）", ""]
    meta = report["meta"]
    lines += [
        "- 时间：%s" % meta["started_at"],
        "- App：%s（pid %s）" % (meta["app"], meta["pid"]),
        "- 前台 App（开始时）：%s" % meta["front_app"]["name"],
        "- 内存：%.1f MB / %s 个进程" % (
            meta["app_metrics"]["rss_mb"], meta["app_metrics"]["processes"]),
        "",
    ]
    for name, res in report["tools"].items():
        lines.append("## %s — **%s**" % (name, res["verdict"]))
        lines.append("")
        for c in res["checks"]:
            if c["ok"]:
                mark = "✅"
            elif c["level"] == "warn":
                mark = "⚠️"
            elif c["level"] == "info":
                mark = "ℹ️"
            else:
                mark = "❌"
            lines.append("- %s `%s` %s" % (mark, c["key"], c["detail"]))
        if res.get("errors"):
            lines.append("")
            lines.append("错误：" + "；".join(res["errors"]))
        lines.append("")
    if "menu" in report:
        menu = report["menu"]
        lines += ["## 菜单（opt-in）— **%s**" % menu["verdict"], ""]
        for c in menu["checks"]:
            mark = "✅" if c["ok"] else "❌"
            lines.append("- %s `%s` %s" % (mark, c["key"], c["detail"]))
        if menu.get("focus_stolen"):
            lines.append("- 注意：打开菜单时前台被切到 %s" % menu.get("front_open", {}).get("name"))
        lines.append("")
    lines += [
        "## 口径",
        "",
        "- 前台/鼠标变化标 ⚠️：测试期间你本人在用电脑，位置变化不一定是工具造成的。",
        "- 菜单测试默认不跑，因为它会打开真实菜单并可能抢前台。",
        "",
    ]
    return "\n".join(lines)


def report_html(report, thumbs):
    def esc(text):
        return html.escape(str(text))

    def checks_table(checks):
        rows = []
        for c in checks:
            if c["ok"]:
                mark = "✅"
            elif c.get("level") == "warn":
                mark = "⚠️"
            elif c.get("level") == "info":
                mark = "ℹ️"
            else:
                mark = "❌"
            rows.append(
                "<tr><td>%s</td><td><code>%s</code></td><td>%s</td></tr>"
                % (mark, esc(c["key"]), esc(c["detail"]))
            )
        return "<table>%s</table>" % "".join(rows)

    tool_cards = []
    for name, res in report["tools"].items():
        img = thumbs.get(name)
        img_html = ('<img alt="%s window" src="%s">' % (esc(name), img)) if img else ""
        tool_cards.append(
            """
<section class="card">
  <h2>%s <span class="badge %s">%s</span></h2>
  %s
  %s
  <details><summary>指标</summary><pre>%s</pre></details>
</section>"""
            % (
                esc(name), esc(res["verdict"].lower()), esc(res["verdict"]),
                checks_table(res["checks"]), img_html,
                esc(json.dumps(res.get("timings", {}), ensure_ascii=False, indent=2)),
            )
        )
    menu_html = ""
    if "menu" in report:
        menu = report["menu"]
        menu_html = """
<section class="card">
  <h2>菜单（opt-in） <span class="badge %s">%s</span></h2>
  %s
  %s
</section>""" % (
            esc(menu["verdict"].lower()), esc(menu["verdict"]),
            checks_table(menu["checks"]),
            ('<img alt="menu" src="%s">' % thumbs["menu"]) if thumbs.get("menu") else "",
        )
    meta = report["meta"]
    template = """<!doctype html>
<html lang="zh-CN" data-theme="light">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>后台 UI 驱动探针（P0a）</title>
<style>
:root{--bg:#F7EEDD;--bg2:#EFE2C8;--fg:#3B2E1F;--muted:#3B2E1F99;--accent:#2F7D63;--card:#ffffff99;--line:#3B2E1F22}
html[data-theme="dark"]{--bg:#1C1C1E;--bg2:#141416;--fg:#FFFFFF;--muted:#FFFFFF99;--accent:#92C8B4;--card:#FFFFFF0d;--line:#FFFFFF22}
*{box-sizing:border-box}body{margin:0;padding:32px 24px 96px;background:linear-gradient(160deg,var(--bg),var(--bg2));color:var(--fg);font:16px/1.6 -apple-system,"PingFang SC",sans-serif}
main{max-width:980px;margin:0 auto}h1{font-size:28px;margin:0 0 8px}h2{font-size:18px;margin:0 0 12px}
.meta{color:var(--muted);font-size:14px;margin-bottom:24px}
.card{background:var(--card);border:1px solid var(--line);border-radius:16px;padding:20px;margin:16px 0;box-shadow:0 2px 12px #0000000d}
table{width:100%;border-collapse:collapse;font-size:14px}td{padding:6px 8px;border-bottom:1px solid var(--line);vertical-align:top}
code{font-family:ui-monospace,Menlo,monospace;font-size:13px}
.badge{font-size:12px;padding:2px 8px;border-radius:999px;border:1px solid var(--line);margin-left:6px}
.badge.pass{color:var(--accent);border-color:var(--accent)}.badge.fail{color:#c0392b}.badge.warn{color:#b7791f}
html[data-theme="dark"] .badge.fail{color:#ff8a80}html[data-theme="dark"] .badge.warn{color:#ffd54f}
img{max-width:100%;border-radius:10px;margin-top:12px;border:1px solid var(--line)}
details{margin-top:12px;color:var(--muted)}pre{overflow:auto;font-size:12px}
.ui{position:fixed;left:50%;transform:translateX(-50%);bottom:16px;display:flex;gap:8px;align-items:center;padding:8px 12px;background:var(--card);border:1px solid var(--line);border-radius:999px;backdrop-filter:blur(12px);z-index:10}
.ui button{border:1px solid var(--line);background:transparent;color:var(--fg);border-radius:999px;padding:4px 10px;cursor:pointer;font-size:13px}
.ui button.active{border-color:var(--accent);color:var(--accent)}
.ui .spacer{width:8px}
</style>
</head>
<body>
<main>
<h1>后台 UI 驱动探针（P0a）</h1>
<div class="meta">__META__</div>
__CARDS__
__MENU__
<section class="card">
  <h2>口径</h2>
  <p>前台 App / 鼠标变化标 ⚠️：测试时你本人在用电脑，变化不一定是工具造成的。菜单测试默认不跑，因为它会打开真实菜单并可能抢前台。</p>
</section>
</main>
<div class="ui">
  <button type="button" data-theme="light">浅色</button>
  <button type="button" data-theme="dark">深色</button>
  <span class="spacer"></span>
  <button type="button" data-font="15">小</button>
  <button type="button" data-font="16">中</button>
  <button type="button" data-font="18">大</button>
</div>
<script>
(function(){
  var root=document.documentElement;
  function theme(name){root.dataset.theme=name;document.querySelectorAll('[data-theme]').forEach(function(b){b.classList.toggle('active',b.dataset.theme===name);});}
  document.querySelectorAll('[data-theme]').forEach(function(b){b.addEventListener('click',function(){theme(b.dataset.theme);});});
  document.querySelectorAll('[data-font]').forEach(function(b){b.addEventListener('click',function(){document.body.style.fontSize=b.dataset.font+'px';document.querySelectorAll('[data-font]').forEach(function(x){x.classList.toggle('active',x===b);});});});
  theme('light');document.querySelector('[data-font="16"]').classList.add('active');
})();
</script>
</body>
</html>"""
    meta_line = "%s · %s（pid %s）· 开始时前台：%s · %s 个进程 / %.1f MB" % (
        esc(meta["started_at"]), esc(meta["app"]), esc(meta["pid"]),
        esc(meta["front_app"]["name"]), meta["app_metrics"]["processes"],
        meta["app_metrics"]["rss_mb"],
    )
    return (
        template
        .replace("__META__", meta_line)
        .replace("__CARDS__", "".join(tool_cards))
        .replace("__MENU__", menu_html)
    )


# ---------- self test ----------


class SeqTool:
    """每次 observe 前进一格的 fake，用来测 record_new_tab 的时序。"""

    def __init__(self, counts):
        self.counts = list(counts)
        self.i = 0

    def observe(self):
        count = self.counts[min(self.i, len(self.counts) - 1)]
        self.i += 1
        return {"tabs": count, "engine": {"help": "当前：主引擎（Chromium）"}}

    def tab_closes(self, obs):
        return [
            (100.0 * (i + 1), "id%d" % (i + 1), "tab%d" % (i + 1))
            for i in range(obs["tabs"])
        ]


class FakeTool:
    def __init__(self, tabs, states, close_works=True):
        self.tabs = list(tabs)
        self.states = list(states)
        self.close_works = close_works
        self.i = 0
        self.closed = 0

    def observe(self):
        i = min(self.i, len(self.tabs) - 1)
        return {"tabs": self.tabs[i], "engine": {"help": self.states[i]}}

    def tab_closes(self, obs):
        return [
            (100.0 * (i + 1), "id%d" % (i + 1), "tab%d" % (i + 1))
            for i in range(obs["tabs"])
        ]

    def close_tab(self, obs, target_x, target_label):
        if not self.close_works:
            return False
        self.i += 1
        self.closed += 1
        return True


def self_test():
    nodes = [
        {"ref_id": "e1", "role": "button", "name": "刷新"},
        {"ref_id": "e2", "role": "button", "name": "倾斜矩形上的照片"},
        {"ref_id": "e3", "role": "button", "name": "地球仪键"},
        {"ref_id": "e4", "role": "button", "name": "个人收藏"},
    ]
    assert (find_agent_engine(nodes) or {}).get("ref_id") == "e3"
    assert (find_agent_engine(nodes[:3]) or {}).get("ref_id") == "e3"
    assert find_agent_engine(nodes[3:]) is None

    elements = [
        {"id": "a", "help": "首页"},
        {"id": "b", "help": "当前：主引擎（Chromium）· 点击用兼容模式（WebKit）打开本页"},
    ]
    assert (peekaboo_engine(elements) or {}).get("id") == "b"

    # 兼容模式的 help 也含「主引擎（Chromium）」，必须按前缀判
    cef = {"engine": {"help": "当前：主引擎（Chromium）· 点击用兼容模式（WebKit）打开本页"}}
    compat = {"engine": {"help": "当前：兼容模式（WebKit）· 点击用主引擎（Chromium）打开本页"}}
    assert engine_state(cef) == "cef"
    assert engine_state(compat) == "compat"
    assert engine_state({"engine": {"name": "地球仪键"}}) == "cef"
    assert engine_state({"engine": {"name": "Safari浏览器"}}) == "compat"
    assert engine_state({"engine": {}}) == "unknown"

    # 点击后立刻记录新 tab；超过基线 +1 视为用户插队
    seq = SeqTool([2, 3])
    _, probe = record_new_tab(seq, 2, timeout=0.2, interval=0.01)
    assert probe is not None and probe[0] == 300.0
    seq = SeqTool([2, 4])
    assert record_new_tab(seq, 2, timeout=0.2, interval=0.01) == (None, None)
    seq = SeqTool([2, 2, 2])
    assert record_new_tab(seq, 2, timeout=0.05, interval=0.01) == (None, None)

    # 只关点击后记录的那一颗；找不到唯一匹配/关不掉都停手
    ok_tool = FakeTool([3, 2], [compat["engine"]["help"], cef["engine"]["help"]])
    assert close_new_tab(ok_tool, 2, "cef", 300.0, "tab3") == (True, 2, "cef")
    missing_tool = FakeTool([3], [compat["engine"]["help"]])
    assert close_new_tab(missing_tool, 2, "cef", 400.0, "tab4")[0] is False
    assert missing_tool.closed == 0
    broken_tool = FakeTool([3], [compat["engine"]["help"]], close_works=False)
    assert close_new_tab(broken_tool, 2, "cef", 300.0, "tab3")[0] is False
    # 用户自己开的那颗在目标位置（x 对上但标题不同）：不能关
    user_tool = FakeTool([3], [compat["engine"]["help"]])
    assert close_new_tab(user_tool, 2, "cef", 300.0, "user-tab")[0] is False
    assert user_tool.closed == 0

    fake_report = {
        "meta": {
            "started_at": "2026-12-02 22:00:00",
            "app": "xhanHelper",
            "pid": 1,
            "front_app": {"name": "OpenCode"},
            "app_metrics": {"processes": 1, "rss_mb": 1.0},
        },
        "tools": {
            "agent-desktop": {
                "verdict": "PASS",
                "checks": [{"key": "x", "ok": True, "detail": "d", "level": "required"}],
                "timings": {},
            }
        },
    }
    page = report_html(fake_report, {})
    assert "__META__" not in page and "__CARDS__" not in page and "PASS" in page
    print("self-test ok")


# ---------- main ----------


def main():
    parser = argparse.ArgumentParser(description="Peekaboo / agent-desktop 后台驱动探针")
    parser.add_argument("--app", default=APP)
    parser.add_argument("--pid", type=int, default=None, help="多个同名实例时指定目标 PID")
    parser.add_argument("--tool", choices=("both", "peekaboo", "agent-desktop"), default="both")
    parser.add_argument("--out", type=Path, default=None)
    parser.add_argument("--include-menu", action="store_true", help="打开顶栏 ⋯ 菜单（会抢前台）")
    parser.add_argument("--dry-run", action="store_true", help="只做环境检查，不点击")
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args()

    if args.self_test:
        self_test()
        return 0

    if screen_locked():
        raise SystemExit("屏幕已锁定（CGSSessionScreenIsLocked=true）；先解锁并保持屏幕常亮。")

    selected = ["peekaboo", "agent-desktop"] if args.tool == "both" else [args.tool]
    needed = set(selected)
    if args.include_menu:
        needed |= {"peekaboo", "agent-desktop"}
    missing = [name for name in sorted(needed) if not which(name)]
    if missing:
        raise SystemExit("缺少命令：%s" % ", ".join(missing))

    started = dt.datetime.now().astimezone()
    outdir = args.out or (repo_root() / ".opencode/html/uitest-probe" / started.strftime("%Y%m%d-%H%M%S"))
    outdir.mkdir(parents=True, exist_ok=True)

    pids = app_pids(args.app)
    if args.pid is not None:
        if args.pid not in pids:
            raise SystemExit("pid %s 不是运行中的 %s：%s" % (args.pid, args.app, pids))
        pid = args.pid
    elif len(pids) == 1:
        pid = pids[0]
    else:
        raise SystemExit("发现多个 %s 实例：%s；用 --pid 指定目标。" % (args.app, pids))
    bid = bundle_id_for_pid(pid)
    plist = prefs_path(bid)
    if not plist:
        message = "找不到 %s 的偏好 plist，无法安全恢复站点引擎偏好" % bid
        if args.dry_run:
            print("警告：%s（真实运行会中止）" % message)
            stored_prefs = None
        else:
            raise SystemExit(message + "；先启动一次 App 让它落盘。")
    else:
        stored_prefs = prefs_snapshot(plist)
    mouse_helper = build_mouse_helper(outdir)
    start_front = front_app()
    start_metrics = app_metrics(pid)

    windows = {}
    for name in sorted(needed):
        windows[name] = (
            agent_window(args.app, pid)
            if name == "agent-desktop"
            else peekaboo_window(args.app, pid)
        )
    if len(windows) == 2 and windows["peekaboo"]["id"] != int(str(windows["agent-desktop"]["id"]).split("-")[-1]):
        raise SystemExit(
            "两个工具看到的窗口不一致：%s vs %s"
            % (windows["agent-desktop"]["id"], windows["peekaboo"]["id"])
        )

    cleanup = None
    if "agent-desktop" in selected and which("peekaboo"):
        cleanup_win = windows.get("peekaboo")
        if cleanup_win is None:
            try:
                cleanup_win = peekaboo_window(args.app, pid)
            except ProbeError as exc:
                print("提示：Peekaboo 清理兜底不可用（%s）" % exc)
        if cleanup_win is not None:
            cleanup = Peekaboo(args.app, cleanup_win)
            windows["peekaboo"] = cleanup_win

    print("App %s pid=%s windows=%s" % (
        args.app, pid, {k: v["id"] for k, v in windows.items()}))
    print("前台：%s；内存：%.1f MB" % (start_front["name"], start_metrics["rss_mb"]))
    if args.dry_run:
        print("dry-run：环境检查通过，未点击。")
        return 0

    report = {
        "meta": {
            "started_at": started.strftime("%Y-%m-%d %H:%M:%S %Z"),
            "os": run(["sw_vers", "-productVersion"], timeout=15)["out"].strip(),
            "app": args.app,
            "bundle_id": bid,
            "pid": pid,
            "windows": windows,
            "front_app": start_front,
            "app_metrics": start_metrics,
            "prefs_before": stored_prefs,
            "tool_versions": {
                "peekaboo": run(["peekaboo", "--version"], timeout=15)["out"].strip()
                if which("peekaboo") else None,
                "agent-desktop": run(["agent-desktop", "version"], timeout=15)["out"].strip()
                if which("agent-desktop") else None,
            },
        },
        "tools": {},
    }
    try:
        for name in selected:
            print("== %s ==" % name)
            report["tools"][name] = probe_tool(
                name, args.app, pid, windows, outdir, mouse_helper,
                cleanup=cleanup if name == "agent-desktop" else None,
            )
            print("   %s" % report["tools"][name]["verdict"])
            if plist and stored_prefs is not None:
                try:
                    ok, _ = restore_prefs(plist, stored_prefs)
                except ProbeError as exc:
                    ok = False
                    report["meta"]["prefs_restore_error_%s" % name] = str(exc)
                report["meta"]["prefs_restored_after_%s" % name] = ok
                print("   站点偏好恢复：%s" % ("ok" if ok else "失败"))
        if args.include_menu:
            print("== menu ==")
            report["menu"] = probe_menu(
                args.app, windows["agent-desktop"], windows["peekaboo"], outdir
            )
            print("   %s" % report["menu"]["verdict"])
    finally:
        if plist and stored_prefs is not None:
            try:
                ok, now = restore_prefs(plist, stored_prefs)
            except ProbeError as exc:
                ok, now = False, {"error": str(exc)}
                report["meta"]["prefs_restore_error"] = str(exc)
            report["meta"]["prefs_restored"] = {"ok": ok, "now": now}
            print("站点偏好恢复：%s" % ("ok" if ok else "失败，请检查 " + str(plist)))

    thumbs = {}
    for name, res in report["tools"].items():
        shot = Path(res.get("screenshot", "")) if res.get("screenshot") else None
        thumbs[name] = thumb_b64(shot, outdir)
    if "menu" in report:
        shot = Path(report["menu"].get("screenshot", "")) if report["menu"].get("screenshot") else None
        thumbs["menu"] = thumb_b64(shot, outdir)

    (outdir / "report.json").write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
    (outdir / "report.md").write_text(report_markdown(report), encoding="utf-8")
    (outdir / "report.html").write_text(report_html(report, thumbs), encoding="utf-8")
    print("报告：%s/report.html" % outdir)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except ProbeError as exc:
        print("错误：%s" % exc, file=sys.stderr)
        sys.exit(2)
