"""状态基线：归一化 / diff / 政策分类 / 记录 / 报告读取。"""

from __future__ import annotations

import copy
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


# ---- Phase B：归位计划 / 派生字段 / 假桥闭环 -------------------------------


def _raw(*, open: bool = True, width: float = 424.0, w: float = 1180.0,
         h: float = 760.0, tabs=None) -> dict:
    minimum = 822.0 if open else 750.0
    return {
        "window": {
            "content_width": w,
            "content_height": h,
            "min_width": minimum,
            "content_min_width": minimum,
        },
        "sidebar": {
            "open": open,
            "pip": False,
            "width": width,
            "active_tab_id": "home",
            "tabs": tabs
            or [{"id": "home", "kind": "home", "engine": "compat", "agent": False}],
            "split": {"ids": [], "left_active": "", "right_active": "", "width": 0},
        },
        "browser": {"active_tab_id": "", "tabs": []},
        "default_engine": "cef",
    }


def _plan(baseline_raw: dict, current_raw: dict) -> list[tuple[str, dict]]:
    baseline = state_adapter.normalize(baseline_raw)
    current = state_adapter.normalize(current_raw)
    return [
        (step["command"], step["args"])
        for step in state_adapter.restore_plan(baseline, current)
    ]


def test_restore_plan_clean_is_empty():
    """状态没变就不发任何命令。"""
    assert _plan(_raw(), _raw()) == []


def test_restore_plan_closes_extra_tabs():
    """多出来的 panel / browser tab 由 close_all_tabs 一条收掉。"""
    dirty = _raw(tabs=[
        {"id": "home", "kind": "home", "engine": "compat", "agent": False},
        {"id": "panel:图片", "kind": "panel", "engine": "compat", "agent": False},
    ])
    dirty["sidebar"]["active_tab_id"] = "panel:图片"
    dirty["browser"]["tabs"] = [
        {"id": "browser-0", "engine": "compat", "agent": False, "url": "", "title": "", "loading": False}
    ]
    dirty["browser"]["active_tab_id"] = "browser-0"

    assert _plan(_raw(), dirty) == [("close_all_tabs", {})]


def test_restore_plan_resizes_before_setting_width():
    """窗口先还原、再设宽度：窄窗口下先设宽会被 clamp 反超。"""
    dirty = _raw(width=986.0, w=1100.0)
    assert _plan(_raw(), dirty) == [
        ("set_sidebar_open", {"open": False}),
        ("resize_window", {"width": 1180, "height": 760}),
        ("set_sidebar_open", {"open": True}),
        ("set_sidebar_width", {"width": 424}),
    ]


def test_restore_plan_temp_opens_for_width_when_closed():
    """基线是关栏时，设宽度要临时开栏，最后再关回去并补一次窗口尺寸。"""
    dirty = _raw(open=False, width=986.0, w=900.0)
    assert _plan(_raw(open=False, w=900.0), dirty) == [
        ("set_sidebar_open", {"open": True}),
        ("set_sidebar_width", {"width": 424}),
        ("set_sidebar_open", {"open": False}),
        ("resize_window", {"width": 900, "height": 760}),
    ]


def test_restore_plan_pip_first_engine_last():
    """PiP 先退（否则设宽会被填满覆盖）；引擎偏好最后重置。"""
    dirty = _raw()
    dirty["sidebar"]["pip"] = True
    dirty["default_engine"] = "compat"
    steps = _plan(_raw(), dirty)

    assert steps[0] == ("set_pip", {"enabled": False})
    assert steps[-1] == ("reset_engine_preferences", {})


def test_residual_skips_derived_and_unresettable_fields():
    """派生字段与「没有桥命令」的字段只报告；其余 must_restore 残留才算失败。"""
    policy = {
        "ignore": [],
        "must_restore": ["window.*", "sidebar.width", "chat.mode", "appearance"],
        "allowed": [],
        "derived": ["window.min_width", "window.content_min_width"],
        "unresettable": ["appearance"],
    }
    changes = [
        {"path": "window.min_width", "before": 822.0, "after": 750.0},
        {"path": "window.content_min_width", "before": 822.0, "after": 750.0},
        {"path": "sidebar.width", "before": 424.0, "after": 986.0},
        {"path": "chat.mode", "before": "work", "after": "plan"},
        {"path": "appearance", "before": "system", "after": "light"},
        {"path": "chat.draft_text", "before": "", "after": "x"},
    ]

    residual = state.residual(changes, policy)
    assert [change["path"] for change in residual] == ["sidebar.width", "chat.mode"]
    assert [c["path"] for c in state.unresettable(changes, policy)] == ["appearance"]


class _FakeBridge:
    """只实现归位用到的桥命令；state 返回可归一化的原始结构。"""

    def __init__(self, raw: dict):
        self.raw = raw
        self.calls: list[str] = []

    def state(self, timeout: float = 60) -> dict:
        return copy.deepcopy(self.raw)

    def _sync_min(self) -> None:
        minimum = 822.0 if self.raw["sidebar"]["open"] else 750.0
        self.raw["window"]["min_width"] = minimum
        self.raw["window"]["content_min_width"] = minimum

    def call(self, command: str, **args) -> dict:
        self.calls.append(command)
        if command == "set_pip":
            self.raw["sidebar"]["pip"] = args["enabled"]
        elif command == "close_all_tabs":
            self.raw["sidebar"]["tabs"] = [
                {"id": "home", "kind": "home", "engine": "compat", "agent": False}
            ]
            self.raw["sidebar"]["active_tab_id"] = "home"
            self.raw["sidebar"]["split"]["ids"] = []
            self.raw["browser"]["tabs"] = []
            self.raw["browser"]["active_tab_id"] = ""
        elif command == "set_sidebar_open":
            self.raw["sidebar"]["open"] = args["open"]
            self._sync_min()
        elif command == "set_sidebar_width":
            self.raw["sidebar"]["width"] = float(args["width"])
        elif command == "resize_window":
            self.raw["window"]["content_width"] = float(args["width"])
            self.raw["window"]["content_height"] = float(args["height"])
            self._sync_min()
        elif command == "reset_engine_preferences":
            self.raw["default_engine"] = "cef"
        return {"ok": True}


def test_restore_drives_bridge_back_to_baseline():
    """脏状态按计划执行后回到基线，派生字段靠重算收敛。"""
    baseline = state_adapter.normalize(_raw())
    dirty = _raw(width=986.0, w=1100.0)
    dirty["sidebar"]["tabs"].append(
        {"id": "panel:图片", "kind": "panel", "engine": "compat", "agent": False}
    )
    dirty["sidebar"]["active_tab_id"] = "panel:图片"
    dirty["window"]["min_width"] = 750.0
    dirty["window"]["content_min_width"] = 750.0
    bridge = _FakeBridge(dirty)

    result = state_adapter.restore(bridge, baseline, interval=0.01)

    assert result["ok"] is True, result
    assert bridge.calls == [
        "close_all_tabs",
        "set_sidebar_open",
        "resize_window",
        "set_sidebar_open",
        "set_sidebar_width",
    ]
    restored = state_adapter.normalize(bridge.state())
    assert state_adapter.inputs_match(baseline, restored)
    assert state_adapter.derived_ok(restored)


def test_restore_skips_when_clean():
    """干净用例不调任何写命令，也不轮询。"""
    baseline = state_adapter.normalize(_raw())
    bridge = _FakeBridge(_raw())

    result = state_adapter.restore(bridge, baseline, interval=0.01)

    assert result["ok"] is True
    assert result["skipped"] is True
    assert bridge.calls == []


class _LateOverwriteBridge(_FakeBridge):
    """第一次 resize 后又被迟到的补宽（PiP 退出）改回开栏底线。"""

    def __init__(self, raw: dict):
        super().__init__(raw)
        self.resizes = 0

    def call(self, command: str, **args) -> dict:
        result = super().call(command, **args)
        if command == "resize_window":
            self.resizes += 1
            if self.resizes == 1:
                self.raw["window"]["content_width"] = 822.0
        return result


def test_settle_rejects_window_drift_that_gate_flags():
    """归位收敛不能把闸会报的 2pt 窗口漂移（1377→1379）当噪声放过。"""
    baseline = state_adapter.normalize(_raw())
    drifted = state_adapter.normalize(_raw(w=1182.0))
    assert state_adapter.inputs_match(baseline, drifted) is False


def test_restore_retries_window_after_late_overwrite():
    """迟到的布局副作用覆盖窗口尺寸后，归位补一次 resize 并重新收敛。"""
    baseline = state_adapter.normalize(_raw())
    dirty = _raw(width=986.0, w=430.0)
    bridge = _LateOverwriteBridge(dirty)

    result = state_adapter.restore(bridge, baseline, interval=0.01)

    assert result["ok"] is True, result
    assert bridge.calls.count("resize_window") == 2
    restored = state_adapter.normalize(bridge.state())
    assert restored["window"]["content_width"] == 1180.0
