"""灵阅面板：列表/词云切换、搜索、分页。

数据由 `fixtures.py` 直写自起测试 SQLite；分页用唯一 stamp 检索隔离本次种子。
"""

from __future__ import annotations

import urllib.parse

import pytest

from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures

pytestmark = pytest.mark.regress


@pytest.fixture(scope="module")
def artifacts_data(auth) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        base = fixtures.seed_artifacts(conn, auth["user_id"], count=2)
        # 接口每页 30，种子 32 页才会触发第二页。
        paged = fixtures.seed_artifacts(conn, auth["user_id"], count=32)
    finally:
        conn.close()
    assert len(base) == 2 and len(paged) == 32
    stamp = paged[0]["title"].rsplit("-", 1)[-1]
    return {"base": base, "paged": paged, "stamp": stamp}


def _search(native: NativeDriver, text: str) -> None:
    native.click_button_retry("panel.search.toggle")
    with native.focus():
        native.activate()
        native.click_native("panel.search.input")
        native.type_native("panel.search.input", text, headed=True)
    native.click_button_retry("panel.search.submit")


def _clear_search(native: NativeDriver) -> None:
    native.click_button_retry("panel.search.toggle")
    native.click_button_retry("panel.search.clear")


def _to_list(native: NativeDriver, row_id: str) -> None:
    """切回列表模式（前一用例失败时可能停在词云）。"""
    native.click_radio("列表")
    native.wait_native(f"artifact.row.{row_id}", timeout=20)


def test_artifact_modes_switch(native, open_panel, artifacts_data):
    """列表 → 词云 → 列表：标题与内容都切换。"""
    first = artifacts_data["base"][0]
    open_panel("灵阅")
    _to_list(native, first["id"])

    native.click_radio("词云")
    native.wait_text("uitest", timeout=20)
    with pytest.raises(NativeError):
        native.find_native(f"artifact.row.{first['id']}")

    _to_list(native, first["id"])


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_artifact_search_filters_and_clears(native, open_panel, artifacts_data):
    """按标题搜索只剩命中那页；清空后同批另一页回来。"""
    hit, other = artifacts_data["base"]
    open_panel("灵阅")
    _to_list(native, hit["id"])
    native.wait_native(f"artifact.row.{other['id']}", timeout=20)

    _search(native, hit["title"])
    native.wait_native(f"artifact.row.{hit['id']}", timeout=20)
    with pytest.raises(NativeError):
        native.find_native(f"artifact.row.{other['id']}")

    _clear_search(native)
    native.wait_native(f"artifact.row.{other['id']}", timeout=20)


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_artifact_pagination_loads_more(native, api, open_panel, artifacts_data):
    """检索 32 页后滚到底：第二页出现，第一页末尾仍在。"""
    stamp = artifacts_data["stamp"]
    query = urllib.parse.urlencode({"keyword": stamp, "limit": 30, "offset": 0})
    first_page = (api.get(f"/api/artifacts?{query}") or {}).get("items") or []
    query = urllib.parse.urlencode({"keyword": stamp, "limit": 30, "offset": 30})
    second_page = (api.get(f"/api/artifacts?{query}") or {}).get("items") or []
    assert len(first_page) == 30 and second_page, "分页用例需要 >30 页灵阅"

    open_panel("灵阅")
    _to_list(native, artifacts_data["base"][0]["id"])
    _search(native, stamp)
    native.wait_native(f"artifact.row.{first_page[0]['id']}", timeout=20)

    native.scroll_sidebar_until(f"artifact.row.{second_page[0]['id']}", timeout=40)

    native.wait_native(f"artifact.row.{first_page[-1]['id']}", timeout=5)
