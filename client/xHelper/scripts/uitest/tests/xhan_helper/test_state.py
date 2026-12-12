"""状态基线：归一化 / diff / 政策分类 / 记录 / 报告读取。"""

from __future__ import annotations

import json

from uitest.drivers import report, state
from uitest.drivers.bridge_client import wait_for
from uitest.targets.xhan_helper import config as target
from uitest.targets.xhan_helper import state_adapter


def _raw_state():
    return {
        "window": {
            "content_width": 1180,
            "content_height": 760,
            "min_width": 914,
            "content_min_width": 914,
            "x": 0,
            "y": 0,
        },
        "sidebar": {
            "open": True,
            "pip": False,
            "width": 840,
            "active_tab_id": "home",
            "tabs": [
                {"id": "panel:文档", "kind": "panel", "engine": "cef", "agent": False},
                {"id": "home", "kind": "home", "engine": "compat", "agent": False},
            ],
            "split": {"ids": [], "left_active": "", "right_active": "", "width": 0},
        },
        "chat": {
            "conversation_id": "c1",
            "mode": "work",
            "ephemeral": False,
            "full_trust": False,
            "draft_text": "",
            "draft_attachments": 0,
            "tab_count": 1,
            "tab_ids": ["chat-1"],
            "current_tab_id": "chat-1",
            "plan": {
                "state": "none",
                "goal": "",
                "todo_count": 0,
                "modal": False,
                "minimized": False,
                "dismissed": False,
                "expanded": False,
            },
        },
        "panels": {
            "documents": {
                "keyword": "",
                "mode": "list",
                "audience": "finished",
                "search_fields": ["content", "title"],
                "active_tags": [],
                "selecting": False,
                "selected_count": 0,
            },
            "bills": {
                "keyword": "",
                "categorys": [],
                "start_date": "",
                "end_date": "",
                "owner": "",
            },
            "artifacts": {
                "keyword": "",
                "mode": "list",
                "active_tags": [],
                "selected_tags": [],
                "min_tag_count": 1,
                "selecting": False,
                "selected_count": 0,
            },
            "images": {"filter": "all", "selecting": False, "selected_count": 0},
            "memories": {
                "cloud_mode": False,
                "min_topic_count": 1,
                "active_topic": "",
                "edit_mode": False,
                "selected_count": 0,
            },
        },
        "browser": {
            "active_tab_id": "",
            "tabs": [
                {
                    "id": "browser-0",
                    "engine": "cef",
                    "agent": False,
                    "owner": "",
                    "url": "https://example.com",
                    "title": "Example",
                    "loading": False,
                }
            ],
        },
        "default_engine": "cef",
        "appearance": "system",
        "font_scale": 1.0,
        "modal": "",
    }


def test_normalize_tabs_are_stable_maps():
    """tab 列表归一化成按 id 的 map：顺序变化不算泄漏。"""
    first = state_adapter.normalize(_raw_state())
    raw = _raw_state()
    raw["sidebar"]["tabs"].reverse()
    second = state_adapter.normalize(raw)

    assert first == second
    assert first["sidebar"]["tabs"]["panel:文档"] == {
        "kind": "panel",
        "engine": "cef",
        "agent": False,
    }
    assert first["browser"]["tabs"]["browser-0"]["engine"] == "cef"


def test_drop_ignored_removes_volatile_paths():
    """policy.ignore 能递归去掉 tab 的 URL/标题/加载态，保留内核与 agent。"""
    normalized = state_adapter.normalize(_raw_state())
    policy = state.load_policy(target.STATE_POLICY_PATH)
    filtered = state.drop_ignored(normalized, policy["ignore"])

    tab = filtered["browser"]["tabs"]["browser-0"]
    assert tab["engine"] == "cef"
    assert "url" not in tab and "title" not in tab and "loading" not in tab
    assert "x" not in filtered["window"]


def test_diff_catches_nested_changes_and_ignores_noise():
    """嵌套字段能定位；浮点噪声（≤0.5）不算变化。"""
    before = {"window": {"content_width": 1180.0}, "chat": {"draft_text": ""}}
    after = {"window": {"content_width": 1180.3}, "chat": {"draft_text": "abc"}}
    changes = state.diff(before, after)

    assert changes == [
        {"path": "chat.draft_text", "before": "", "after": "abc"},
    ]


def test_classify_prefers_specific_policy():
    """更具体的 allowed 覆盖通用的 must_restore；未知字段归 unclassified。"""
    policy = {
        "ignore": [],
        "must_restore": ["panels.*", "window.*"],
        "allowed": ["panels.documents.keyword"],
    }

    assert state.classify("panels.documents.keyword", policy) == "allowed"
    assert state.classify("panels.bills.keyword", policy) == "must_restore"
    assert state.classify("chat.mode", policy) == "unclassified"


def test_record_and_meta_roundtrip(tmp_path):
    """JSONL 只追加不覆盖；坏行跳过；meta 可读回。"""
    path = tmp_path / "state" / "leaks.jsonl"
    state.write_record(path, {"test": "a", "changes": [{"path": "x"}]})
    state.write_record(path, {"test": "b", "changes": []})
    with path.open("a", encoding="utf-8") as fh:
        fh.write("{broken\n")

    records = state.read_records(path)
    assert [r["test"] for r in records] == ["a", "b"]

    meta_path = tmp_path / "state" / "meta.json"
    state.write_meta(meta_path, {"probed": 2, "leaks": 1})
    assert json.loads(meta_path.read_text()) == {"probed": 2, "leaks": 1}


def test_report_reads_state_leaks(tmp_path):
    """报告能读 run 根和 job 子目录的 state/leaks.jsonl，并跳过坏行。"""
    (tmp_path / "state").mkdir()
    (tmp_path / "state" / "leaks.jsonl").write_text(
        json.dumps({"test": "root", "changes": [{"path": "chat.mode"}]}) + "\n", encoding="utf-8"
    )
    (tmp_path / "safe-0" / "state").mkdir(parents=True)
    (tmp_path / "safe-0" / "state" / "leaks.jsonl").write_text(
        json.dumps({"test": "job", "changes": [{"path": "sidebar.tabs"}]}) + "\n{broken\n",
        encoding="utf-8",
    )
    (tmp_path / "safe-0" / "state" / "meta.json").write_text(
        json.dumps({"probed": 3}), encoding="utf-8"
    )

    records = report.parse_state_records(tmp_path)
    metas = report.parse_state_meta(tmp_path)
    assert sorted(r["test"] for r in records) == ["job", "root"]
    assert metas == [{"probed": 3}]


def test_state_bridge_fields(bridge):
    """桥暴露状态基线所需的只读字段（panels / 草稿 / 分屏 / 计划）。"""

    def ready():
        current = bridge.state()
        return current if "panels" in current else None

    current = wait_for(ready, timeout=10, message="桥没有 panels 字段（ContentView 未 attach registry）")
    assert "draft_text" in current["chat"]
    assert "plan" in current["chat"]
    assert "split" in current["sidebar"]
    for panel in ("documents", "bills", "artifacts", "images", "memories"):
        assert panel in current["panels"], current["panels"]
    assert "keyword" in current["panels"]["documents"]
