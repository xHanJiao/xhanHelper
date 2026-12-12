"""xhanHelper 的状态语义：把 bridge.state() 归一化成稳定、可 diff 的结构。

只在这里出现 App 字段名；drivers/state.py 保持通用。
"""

from __future__ import annotations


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
            "tabs": _tab_map(sidebar.get("tabs"), ("kind", "engine", "agent")),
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
                browser.get("tabs"), ("engine", "agent", "owner", "url", "title", "loading")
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
