"""UI 契约：主窗稳定 identifier（含无 engineSwitch 负向断言，需要运行中的测试实例）。"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import wait_tab_loaded
from uitest.drivers.native import NativeError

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

    # 2026-12-06 起不再给用户切内核：地址栏没有 engineSwitch 入口。
    with pytest.raises(NativeError):
        native.find_native("browser.engineSwitch")

    native.resize(900, 800)
    missing = []
    for identifier in AX["narrow"]:
        try:
            native.wait_native(identifier, timeout=10)
        except Exception:
            missing.append(identifier)
    assert not missing, f"窄窗丢了 identifier：{missing}"

    native.resize(1379, 870)
