"""文档面板：列表/词云/回收站切换、读者层级、搜索、回收站恢复、分页。

数据由 `fixtures.py` 直写自起测试 SQLite（文档没有创建 API）；分页用唯一 stamp
检索隔离本次种子，断言只看行 id 与稳定 identifier。
"""

from __future__ import annotations

import time
import urllib.parse

import pytest

from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures

pytestmark = pytest.mark.regress


@pytest.fixture(scope="module")
def docs_data(auth) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        # 1 篇回收站文档单独占位；成品/底稿各 2 篇给读者层级用。
        base = fixtures.seed_documents(conn, auth["user_id"], finished=2, internal=2, trash=1)
        # 分页：接口每页 24，种子 30 篇才会触发第二条。stamp 从标题里取。
        paged = fixtures.seed_documents(conn, auth["user_id"], finished=30, internal=0, trash=0)
    finally:
        conn.close()
    finished = [doc for doc in base if doc["audience"] == "finished" and doc["status"] == 0]
    internal = [doc for doc in base if doc["audience"] == "internal"]
    trash = [doc for doc in base if doc["status"] == 1]
    assert len(finished) == 2 and len(internal) == 2 and len(trash) == 1
    assert len(paged) == 30
    stamp = paged[0]["title"].rsplit("-", 1)[-1]
    return {
        "finished": finished,
        "internal": internal,
        "trash": trash[0],
        "paged": paged,
        "stamp": stamp,
    }


def _wait_gone(native: NativeDriver, native_id: str, timeout: float = 20) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在")


def _search(native: NativeDriver, text: str) -> None:
    """打开页头搜索并提交（物理键盘，调用方在 intrusive 用例里用）。"""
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
    """切回列表模式（前一用例失败时可能停在词云/回收站）。"""
    native.click_radio("列表")
    native.wait_native(f"document.row.{row_id}", timeout=20)


def _audience_label(native: NativeDriver, timeout: float = 10) -> str:
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        try:
            element = native.find_button("document.audience")
            return str(element.get("name") or "")
        except NativeError as exc:
            last = str(exc)
            time.sleep(0.3)
    raise AssertionError(f"等不到读者层级按钮（{last}）")


def test_document_modes_switch(native, open_panel, docs_data):
    """列表 → 词云 → 回收站 → 列表：每档标题与内容都切换。"""
    first = docs_data["finished"][0]
    open_panel("文档")
    _to_list(native, first["id"])

    native.click_radio("词云")
    native.wait_text("uitest", timeout=20)
    _wait_gone(native, f"document.row.{first['id']}")

    native.click_radio("回收站")
    native.wait_native(f"document.restore.{docs_data['trash']['id']}", timeout=20)

    _to_list(native, first["id"])


def test_document_audience_filter(native, open_panel, docs_data):
    """成品 → 底稿 → 全部 → 成品：行集合随读者层级变化。"""
    finished, internal = docs_data["finished"][0], docs_data["internal"][0]
    open_panel("文档")
    _to_list(native, finished["id"])
    with pytest.raises(NativeError):
        native.find_native(f"document.row.{internal['id']}")

    native.click_button_retry("document.audience")
    assert _audience_label(native).startswith("底稿")
    native.wait_native(f"document.row.{internal['id']}", timeout=20)
    _wait_gone(native, f"document.row.{finished['id']}")

    native.click_button_retry("document.audience")
    assert _audience_label(native).startswith("全部")
    native.wait_native(f"document.row.{finished['id']}", timeout=20)
    native.wait_native(f"document.row.{internal['id']}", timeout=20)

    native.click_button_retry("document.audience")
    assert _audience_label(native).startswith("成品")
    native.wait_native(f"document.row.{finished['id']}", timeout=20)
    _wait_gone(native, f"document.row.{internal['id']}")


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_document_search_filters_and_clears(native, open_panel, docs_data):
    """按标题搜索只剩命中那篇；清空后同批其它文档回来。"""
    hit, other = docs_data["finished"][0], docs_data["finished"][1]
    open_panel("文档")
    _to_list(native, hit["id"])
    native.wait_native(f"document.row.{other['id']}", timeout=20)

    _search(native, hit["title"])
    native.wait_native(f"document.row.{hit['id']}", timeout=20)
    with pytest.raises(NativeError):
        native.find_native(f"document.row.{other['id']}")

    _clear_search(native)
    native.wait_native(f"document.row.{other['id']}", timeout=20)


def test_document_trash_restore(native, open_panel, docs_data):
    """回收站点「恢复」：回收站行消失，回列表后同一篇重新出现。"""
    doc = docs_data["trash"]
    open_panel("文档")
    _to_list(native, docs_data["finished"][0]["id"])
    native.click_radio("回收站")
    native.wait_native(f"document.restore.{doc['id']}", timeout=20)

    native.click_button_retry(f"document.restore.{doc['id']}")
    _wait_gone(native, f"document.restore.{doc['id']}")

    native.click_radio("列表")
    native.wait_native(f"document.row.{doc['id']}", timeout=20)


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_document_pagination_loads_more(native, api, open_panel, docs_data):
    """检索 30 篇后滚到底：第二页文档出现，第一页末尾仍在（追加不是替换）。"""
    stamp = docs_data["stamp"]
    query = urllib.parse.urlencode({"keyword": stamp, "limit": 24, "offset": 0})
    first_page = (api.get(f"/api/documents?{query}") or {}).get("documents") or []
    query = urllib.parse.urlencode({"keyword": stamp, "limit": 24, "offset": 24})
    second_page = (api.get(f"/api/documents?{query}") or {}).get("documents") or []
    assert len(first_page) == 24 and second_page, "分页用例需要 >24 篇文档"

    open_panel("文档")
    _to_list(native, docs_data["finished"][0]["id"])
    _search(native, stamp)
    native.wait_native(f"document.row.{first_page[0]['id']}", timeout=20)

    native.scroll_sidebar_until(f"document.row.{second_page[0]['id']}", timeout=40)

    native.wait_native(f"document.row.{first_page[-1]['id']}", timeout=5)

    # 搜索词存在共享 DocumentViewModel 里，关 tab 也不清；留着会把后续种子文档过滤掉。
    _clear_search(native)
    native.wait_native(f"document.row.{first_page[0]['id']}", timeout=20)
