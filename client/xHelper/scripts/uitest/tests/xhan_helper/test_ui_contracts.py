"""UI 契约：主窗稳定 identifier 与桥状态基线字段（需要运行中的测试实例）。"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import wait_for, wait_tab_loaded

BASELINE = Path(__file__).resolve().parents[2] / "targets/xhan_helper/baseline"
AX: dict[str, list[str]] = json.loads((BASELINE / "ax.json").read_text())


@pytest.fixture
def _clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception:
        pass


def test_ax_inventory(native, bridge, web, _clean_tabs):
    """主窗稳定 identifier 一个都不能少；新增不拦（增量不该让基线红）。"""
    native.resize(1379, 870)
    url = web["url"]("index.html?contracts=1")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)

    missing = []
    for identifier in AX["main"]:
        try:
            native.wait_native(identifier, timeout=10)
        except Exception:
            missing.append(identifier)
    assert not missing, f"主窗丢了 identifier：{missing}"

    native.resize(900, 800)
    missing = []
    for identifier in AX["narrow"]:
        try:
            native.wait_native(identifier, timeout=10)
        except Exception:
            missing.append(identifier)
    assert not missing, f"窄窗丢了 identifier：{missing}"

    native.resize(1379, 870)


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
