"""B9 大数据量 smoke：100 文档 / 100 账单 / 100 图片能滚到最早一条。

AX 树是虚拟化的，快照只含当前窗口，不适合做全量去重；这里只断言
首屏有数据、目标不在首屏、滚动后能到达。不设硬性能门。
"""

from __future__ import annotations

import pytest

from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures
from uitest.targets.xhan_helper.fake_ark import make_png

pytestmark = [pytest.mark.regress, pytest.mark.slow]


def _open_list(native: NativeDriver, open_panel, panel: str) -> None:
    native.resize(1180, 800)
    open_panel(panel)
    if panel in ("文档", "灵阅"):
        native.click_radio("列表")


def _connect_or_skip():
    try:
        return fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))


def test_scale_documents_100(native, bridge, api, auth, open_panel):
    """100 篇文档：首屏渲染，滚动后出现第一页之后的文档。"""
    conn = _connect_or_skip()
    try:
        docs = fixtures.seed_documents(
            conn, auth["user_id"], finished=100, internal=0, trash=0
        )
    finally:
        conn.close()
    total = int((api.get("/api/documents?limit=0") or {}).get("total") or 0)
    assert total >= 100, f"接口只看到 {total} 篇文档"

    # seed_documents 按 idx 递减时间：rows[0] 最新。取第一页之外的第一篇，
    # 不追求滚到最旧（累积测试库里那样会白等）。
    first_ids = {
        row.get("id") for row in
        (api.get("/api/documents?limit=24&offset=0") or {}).get("documents") or []
    }
    target = next(doc["id"] for doc in docs if doc["id"] not in first_ids)

    _open_list(native, open_panel, "文档")
    native.wait_native(f"document.row.{docs[0]['id']}", timeout=30)
    native.scroll_sidebar_until(f"document.row.{target}", timeout=60)


def test_scale_bills_100(native, bridge, api, auth, open_panel):
    """100 条账单：首屏有行，滚动后出现第一页之后的账单。"""
    conn = _connect_or_skip()
    try:
        bills = fixtures.seed_bills(conn, auth["user_id"], count=100)
    finally:
        conn.close()
    total = int((api.get("/api/bills?limit=0") or {}).get("total") or 0)
    assert total >= 100, f"接口只看到 {total} 条账单"

    # 取第一页之外的第一条，避免累积测试库把目标推到很深。
    first_ids = {
        row.get("id") for row in
        (api.get("/api/bills?limit=50&offset=0") or {}).get("bills") or []
    }
    target = next(bill["id"] for bill in bills if bill["id"] not in first_ids)

    _open_list(native, open_panel, "账单")
    native.wait_native(f"bill.row.{bills[0]['id']}", timeout=30)
    native.scroll_sidebar_until(f"bill.row.{target}", timeout=60)


def test_scale_images_100(native, bridge, api, open_panel):
    """100 张图片：首屏加载，滚动后出现第一页之后的图片。"""
    ids = [api.upload_image(make_png(40 + i, 40)) for i in range(100)]
    first_ids = {
        row.get("id") for row in
        (api.get("/api/images?limit=50&offset=0") or {}).get("items") or []
    }
    target = next(image_id for image_id in ids if image_id not in first_ids)

    _open_list(native, open_panel, "图片")
    native.wait_native(f"image.tile.{ids[-1]}", timeout=30)
    native.scroll_sidebar_until(f"image.tile.{target}", timeout=90)
