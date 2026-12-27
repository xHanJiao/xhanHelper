"""xhanHelper 的状态语义：把 bridge.state() 归一化成稳定、可 diff 的结构。

只在这里出现 App 字段名；drivers/state.py 保持通用。
"""

from __future__ import annotations

import time

# 与闸的 diff 容差（0.5）保持一致：收敛时放过的漂移，闸也不会报。
_SETTLE_WINDOW_EPS = 0.5
_SETTLE_WIDTH_EPS = 0.5


def _num(value, digits: int = 1) -> float:
    try:
        return round(float(value), digits)
    except (TypeError, ValueError):
        return 0.0


def _int(value) -> int:
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


def _str(value) -> str:
    return str(value or "")


def _tab_map(tabs, fields: tuple[str, ...]) -> dict:
    out: dict[str, dict] = {}
    for tab in tabs or []:
        if not isinstance(tab, dict):
            continue
        tab_id = _str(tab.get("id"))
        if not tab_id:
            continue
        out[tab_id] = {field: tab.get(field) for field in fields}
    return out


def normalize(raw: dict) -> dict:
    window = raw.get("window") or {}
    sidebar = raw.get("sidebar") or {}
    chat = raw.get("chat") or {}
    browser = raw.get("browser") or {}
    panels = raw.get("panels") or {}
    split = sidebar.get("split") or {}
    plan = chat.get("plan") or {}

    normalized: dict = {
        "window": {
            "content_width": _num(window.get("content_width")),
            "content_height": _num(window.get("content_height")),
            "min_width": _num(window.get("min_width")),
            "content_min_width": _num(window.get("content_min_width")),
        },
        "sidebar": {
            "open": bool(sidebar.get("open")),
            "pip": bool(sidebar.get("pip")),
            "width": _num(sidebar.get("width")),
            "active_tab_id": _str(sidebar.get("active_tab_id")),
            "tabs": _tab_map(sidebar.get("tabs"), ("kind", "engine", "agent", "incognito")),
            "split": {
                "ids": sorted(_str(x) for x in split.get("ids") or []),
                "left_active": _str(split.get("left_active")),
                "right_active": _str(split.get("right_active")),
                "width": _num(split.get("width")),
            },
        },
        "chat": {
            "conversation_id": _str(chat.get("conversation_id")),
            "mode": _str(chat.get("mode")),
            "ephemeral": bool(chat.get("ephemeral")),
            "full_trust": bool(chat.get("full_trust")),
            "draft_text": _str(chat.get("draft_text")),
            "draft_attachments": _int(chat.get("draft_attachments")),
            "tab_count": _int(chat.get("tab_count")),
            "tab_ids": sorted(_str(x) for x in chat.get("tab_ids") or []),
            "current_tab_id": _str(chat.get("current_tab_id")),
            "plan": {
                "state": _str(plan.get("state")),
                "goal": _str(plan.get("goal")),
                "todo_count": _int(plan.get("todo_count")),
                "modal": bool(plan.get("modal")),
                "minimized": bool(plan.get("minimized")),
                "dismissed": bool(plan.get("dismissed")),
                "expanded": bool(plan.get("expanded")),
            },
        },
        "panels": _panels(panels),
        "browser": {
            "active_tab_id": _str(browser.get("active_tab_id")),
            "default_engine": _str(raw.get("default_engine")),
            "tabs": _tab_map(
                browser.get("tabs"), ("engine", "agent", "owner", "url", "title", "loading", "incognito")
            ),
        },
        "appearance": _str(raw.get("appearance")),
        "font_scale": _num(raw.get("font_scale"), digits=2),
        "modal": _str(raw.get("modal")),
    }
    return normalized


def _panels(raw: dict) -> dict:
    out: dict = {}
    documents = raw.get("documents") or {}
    if documents:
        out["documents"] = {
            "keyword": _str(documents.get("keyword")),
            "mode": _str(documents.get("mode")),
            "audience": _str(documents.get("audience")),
            "search_fields": sorted(_str(x) for x in documents.get("search_fields") or []),
            "active_tags": sorted(_str(x) for x in documents.get("active_tags") or []),
            "selecting": bool(documents.get("selecting")),
            "selected_count": _int(documents.get("selected_count")),
        }
    bills = raw.get("bills") or {}
    if bills:
        out["bills"] = {
            "keyword": _str(bills.get("keyword")),
            "categorys": sorted(_str(x) for x in bills.get("categorys") or []),
            "start_date": _str(bills.get("start_date")),
            "end_date": _str(bills.get("end_date")),
            "owner": _str(bills.get("owner")),
        }
    artifacts = raw.get("artifacts") or {}
    if artifacts:
        out["artifacts"] = {
            "keyword": _str(artifacts.get("keyword")),
            "mode": _str(artifacts.get("mode")),
            "active_tags": sorted(_str(x) for x in artifacts.get("active_tags") or []),
            "selected_tags": sorted(_str(x) for x in artifacts.get("selected_tags") or []),
            "min_tag_count": _int(artifacts.get("min_tag_count")),
            "selecting": bool(artifacts.get("selecting")),
            "selected_count": _int(artifacts.get("selected_count")),
        }
    images = raw.get("images") or {}
    if images:
        out["images"] = {
            "filter": _str(images.get("filter")),
            "selecting": bool(images.get("selecting")),
            "selected_count": _int(images.get("selected_count")),
        }
    memories = raw.get("memories") or {}
    if memories:
        out["memories"] = {
            "cloud_mode": bool(memories.get("cloud_mode")),
            "min_topic_count": _int(memories.get("min_topic_count")),
            "active_topic": _str(memories.get("active_topic")),
            "edit_mode": bool(memories.get("edit_mode")),
            "selected_count": _int(memories.get("selected_count")),
        }
    return out


# ---- Phase B：按会话基线归位 ---------------------------------------------
#
# 归位的目标是「会话基线」，不是「本条用例前的状态」：Phase A 的数据显示
# active_tab_id 的 before 大多已经被上一条用例弄脏，还原到 before 只会把脏
# 状态一路传下去。
#
# 分组固定为：退 PiP → 清标签 → 窗口尺寸 → 侧栏宽度 → 开合 → 引擎偏好。
# 派生字段（min_width / content_min_width）没有 setter，靠 App 自己重算；
# 这里只轮询「store == AppKit」并等两次采样稳定。


def _f(value, default: float = 0.0) -> float:
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _tab_ids(tabs) -> list[str]:
    if isinstance(tabs, dict):
        return sorted(str(key) for key in tabs)
    ids: list[str] = []
    for tab in tabs or []:
        if isinstance(tab, dict) and tab.get("id"):
            ids.append(str(tab["id"]))
    return sorted(ids)


def _tabs_dirty(baseline: dict, current: dict) -> bool:
    base_side = baseline.get("sidebar") or {}
    side = current.get("sidebar") or {}
    base_browser = baseline.get("browser") or {}
    browser = current.get("browser") or {}
    return (
        _tab_ids(side.get("tabs")) != _tab_ids(base_side.get("tabs"))
        or _str(side.get("active_tab_id")) != _str(base_side.get("active_tab_id"))
        or (side.get("split") or {}).get("ids") != (base_side.get("split") or {}).get("ids")
        or _tab_ids(browser.get("tabs")) != _tab_ids(base_browser.get("tabs"))
        or _str(browser.get("active_tab_id")) != _str(base_browser.get("active_tab_id"))
    )


def _window_dirty(baseline: dict, current: dict) -> bool:
    base_win = baseline.get("window") or {}
    win = current.get("window") or {}
    return (
        abs(_f(win.get("content_width")) - _f(base_win.get("content_width")))
        > _SETTLE_WINDOW_EPS
        or abs(_f(win.get("content_height")) - _f(base_win.get("content_height")))
        > _SETTLE_WINDOW_EPS
    )


def _window_step(baseline: dict) -> dict:
    base_win = baseline.get("window") or {}
    return {
        "command": "resize_window",
        "args": {
            "width": int(round(_f(base_win.get("content_width")))),
            "height": int(round(_f(base_win.get("content_height")))),
        },
    }


def restore_plan(baseline: dict, current: dict) -> list[dict]:
    """按固定顺序列出归位命令；只列有差异的步骤，不执行。"""
    steps: list[dict] = []
    base_side = baseline.get("sidebar") or {}
    side = current.get("sidebar") or {}
    base_open = bool(base_side.get("open"))

    if side.get("pip"):
        steps.append({"command": "set_pip", "args": {"enabled": False}})
    if _tabs_dirty(baseline, current):
        steps.append({"command": "close_all_tabs", "args": {}})

    window_dirty = _window_dirty(baseline, current)
    width_dirty = abs(_f(side.get("width")) - _f(base_side.get("width"))) > _SETTLE_WIDTH_EPS

    if window_dirty or width_dirty:
        # 关着再量窗口：开栏时底线更高，会把窄窗口夹大。
        if side.get("open"):
            steps.append({"command": "set_sidebar_open", "args": {"open": False}})
        if window_dirty:
            steps.append(_window_step(baseline))
        if width_dirty or base_open:
            steps.append({"command": "set_sidebar_open", "args": {"open": True}})
            if width_dirty:
                steps.append(
                    {
                        "command": "set_sidebar_width",
                        "args": {"width": int(round(_f(base_side.get("width"))))},
                    }
                )
        if not base_open:
            steps.append({"command": "set_sidebar_open", "args": {"open": False}})
            if width_dirty:
                # 临时开栏可能把窗口撑到开栏底线，关栏后补一次尺寸。
                steps.append(_window_step(baseline))
    elif bool(side.get("open")) != base_open:
        steps.append({"command": "set_sidebar_open", "args": {"open": base_open}})

    current_engine = _str((current.get("browser") or {}).get("default_engine"))
    base_engine = _str((baseline.get("browser") or {}).get("default_engine"))
    if current_engine != base_engine:
        steps.append({"command": "reset_engine_preferences", "args": {}})
    return steps


def inputs_match(baseline: dict, current: dict) -> bool:
    """输入字段是否已回到基线；派生字段不在这里卡。"""
    base_side = baseline.get("sidebar") or {}
    side = current.get("sidebar") or {}
    base_win = baseline.get("window") or {}
    win = current.get("window") or {}
    return (
        not _tabs_dirty(baseline, current)
        and bool(side.get("open")) == bool(base_side.get("open"))
        and bool(side.get("pip")) == bool(base_side.get("pip"))
        and abs(_f(side.get("width")) - _f(base_side.get("width"))) <= _SETTLE_WIDTH_EPS
        and abs(_f(win.get("content_width")) - _f(base_win.get("content_width")))
        <= _SETTLE_WINDOW_EPS
        and abs(_f(win.get("content_height")) - _f(base_win.get("content_height")))
        <= _SETTLE_WINDOW_EPS
    )


def derived_ok(current: dict) -> bool:
    """store 与 AppKit 是否一致（093 那类约束问题的直接信号）。"""
    win = current.get("window") or {}
    return (
        abs(_f(win.get("min_width")) - _f(win.get("content_min_width")))
        <= _SETTLE_WIDTH_EPS
    )


def _settle_key(current: dict) -> tuple:
    side = current.get("sidebar") or {}
    win = current.get("window") or {}
    return (
        round(_f(win.get("content_width")), 1),
        round(_f(win.get("content_height")), 1),
        round(_f(win.get("min_width")), 1),
        round(_f(win.get("content_min_width")), 1),
        round(_f(side.get("width")), 1),
        bool(side.get("open")),
        bool(side.get("pip")),
    )


def settle_gap(baseline: dict, current: dict) -> str:
    """没收敛时给人看的差异，进 leaks.jsonl / 报告。"""
    base_side = baseline.get("sidebar") or {}
    side = current.get("sidebar") or {}
    base_win = baseline.get("window") or {}
    win = current.get("window") or {}
    gaps: list[str] = []
    if _tabs_dirty(baseline, current):
        gaps.append(
            f"tabs={_tab_ids(side.get('tabs'))} != {_tab_ids(base_side.get('tabs'))}"
        )
    if bool(side.get("open")) != bool(base_side.get("open")):
        gaps.append(f"open={side.get('open')} != {base_side.get('open')}")
    if bool(side.get("pip")) != bool(base_side.get("pip")):
        gaps.append(f"pip={side.get('pip')} != {base_side.get('pip')}")
    if abs(_f(side.get("width")) - _f(base_side.get("width"))) > _SETTLE_WIDTH_EPS:
        gaps.append(f"width={side.get('width')} != {base_side.get('width')}")
    for key in ("content_width", "content_height"):
        if abs(_f(win.get(key)) - _f(base_win.get(key))) > _SETTLE_WINDOW_EPS:
            gaps.append(f"{key}={win.get(key)} != {base_win.get(key)}")
    if not derived_ok(current):
        gaps.append(
            f"min_width={win.get('min_width')} != content_min_width={win.get('content_min_width')}"
        )
    return "; ".join(gaps) or "unknown"


def wait_settled(bridge, baseline: dict, *, timeout: float = 2.0, interval: float = 0.05):
    """轮询到「输入回到基线 + 派生一致」且两次采样稳定；返回 (ok, gap, state)。"""
    deadline = time.monotonic() + timeout
    previous = None
    current = None
    while True:
        try:
            current = normalize(bridge.state(timeout=10))
        except Exception as exc:  # noqa: BLE001 — 归位失败要报告，不能吞
            return False, f"state: {exc}", None
        key = _settle_key(current)
        if inputs_match(baseline, current) and derived_ok(current):
            if previous is not None and key == previous:
                return True, "", current
        else:
            previous = None
            if time.monotonic() >= deadline:
                return False, settle_gap(baseline, current), current
            time.sleep(interval)
            continue
        previous = key
        if time.monotonic() >= deadline:
            return False, settle_gap(baseline, current), current
        time.sleep(interval)


def restore(bridge, baseline: dict, *, current: dict | None = None,
            timeout: float = 2.0, interval: float = 0.05) -> dict:
    """按基线归位；返回 {ok, steps, error, detail, state, skipped}。不抛异常。"""
    try:
        if current is None:
            current = normalize(bridge.state(timeout=10))
    except Exception as exc:  # noqa: BLE001 — 桥不可用时只记录
        return {"ok": False, "steps": [], "error": f"state: {exc}",
                "detail": "", "state": None, "skipped": False}

    steps = restore_plan(baseline, current)
    if (
        not steps
        and inputs_match(baseline, current)
        and derived_ok(current)
    ):
        return {"ok": True, "steps": [], "error": "", "detail": "",
                "state": current, "skipped": True}

    executed: list[str] = []
    error = ""
    for step in steps:
        try:
            bridge.call(step["command"], **step["args"])
            executed.append(step["command"])
        except Exception as exc:  # noqa: BLE001 — 例如有下载时 close_all_tabs 会拒绝
            error = f'{step["command"]}: {exc}'
            break

    ok, detail, final = wait_settled(
        bridge, baseline, timeout=timeout, interval=interval
    )
    if not ok and final is not None and _window_dirty(baseline, final) and not error:
        # 迟到的布局副作用（典型：退出 PiP 的补宽任务）可能覆盖刚还原的窗口尺寸；
        # 等它跑完后补一次，再重新收敛。
        try:
            bridge.call("resize_window", **_window_step(baseline)["args"])
            ok, detail, final = wait_settled(
                bridge, baseline, timeout=timeout, interval=interval
            )
        except Exception as exc:  # noqa: BLE001 — 归位失败要报告
            error = f"resize_window(retry): {exc}"
    return {
        "ok": ok and not error,
        "steps": executed,
        "error": error,
        "detail": detail,
        "state": final,
        "skipped": False,
    }
