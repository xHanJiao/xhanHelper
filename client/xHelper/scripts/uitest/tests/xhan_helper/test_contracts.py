"""基线契约：路由鉴权、热点接口字段、主窗 AX identifier。

这些断言只认「集合/字段还在」，不认文案和顺序；新增字段不会红，删/改名会红。
"""

from __future__ import annotations

import json
import urllib.error
import urllib.request
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import wait_tab_loaded

BASELINE = Path(__file__).resolve().parents[2] / "targets/xhan_helper/baseline"
SHAPES: dict[str, list[str]] = json.loads((BASELINE / "api-shapes.json").read_text())
AX: dict[str, list[str]] = json.loads((BASELINE / "ax.json").read_text())


@pytest.fixture(autouse=True)
def _clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception:
        pass


def _raw_json(base: str, path: str) -> tuple[int, dict]:
    with urllib.request.urlopen(base + path, timeout=10) as response:
        return response.status, json.loads(response.read().decode())


def _status(base: str, path: str) -> int:
    try:
        with urllib.request.urlopen(base + path, timeout=10) as response:
            return response.status
    except urllib.error.HTTPError as exc:
        return exc.code


def test_health_without_auth(api):
    """无 token 访问 /api/health 返回 200，状态 ready/starting。"""
    status, body = _raw_json(api.base, "/api/health")
    assert status == 200
    assert body.get("status") in ("ready", "starting")


@pytest.mark.parametrize("path", list(SHAPES) + ["/api/admin/users"])
def test_api_requires_auth(api, path):
    """业务接口不带 token 一律 401。"""
    assert _status(api.base, path) == 401, f"{path} 没带 token 也应该 401"


def test_unknown_api_route_is_404(api):
    """未知 /api 路由返回 404。"""
    assert _status(api.base, "/api/definitely-not-a-route") == 404


@pytest.mark.parametrize(("path", "keys"), SHAPES.items())
def test_api_shape(api, path, keys):
    """列表接口的热点字段一个都不少（新增字段不拦）。"""
    data = api.get(path)
    assert isinstance(data, dict), f"{path} 的 data 不是对象"
    missing = set(keys) - set(data)
    assert not missing, f"{path} 少了字段：{sorted(missing)}"


def test_ax_inventory(native, bridge, web):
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
