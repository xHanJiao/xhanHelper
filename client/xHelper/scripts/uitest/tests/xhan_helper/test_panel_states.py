"""面板状态矩阵：loading / error / retry / 搜索无结果，用故障代理稳定制造。

只在 `--regress`（代理已启动、后端自起）跑；`--ship`/普通档会 skip。
"""

from __future__ import annotations

import pytest

from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import faults, fixtures
from uitest.targets.xhan_helper.fake_ark import make_png
from uitest.targets.xhan_helper.seed import BILL_ITEM

pytestmark = [pytest.mark.regress, pytest.mark.slow]

LIST_PATHS = {
    "账单": r"^/api/bills\?",
    "文档": r"^/api/documents\?",
    "灵阅": r"^/api/artifacts\?",
    "图片": r"^/api/images\?",
}


@pytest.fixture(autouse=True)
def _fault_proxy():
    if not faults.proxy_url():
        pytest.skip("需要 --regress 的故障代理")
    faults.clear()
    yield
    faults.clear()


@pytest.fixture(scope="module")
def state_data(api, auth) -> dict:
    """每个面板一条可断言的种子数据。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        docs = fixtures.seed_documents(conn, auth["user_id"], finished=1, internal=0, trash=0)
        arts = fixtures.seed_artifacts(conn, auth["user_id"], count=1)
    finally:
        conn.close()
    return {
        "文档": docs[0]["id"],
        "灵阅": arts[0]["id"],
        "图片": api.upload_image(make_png(320, 240)),
    }


def _wait_ready(native: NativeDriver, panel: str, data: dict, timeout: float = 20) -> None:
    if panel == "账单":
        native.wait_text(BILL_ITEM, timeout=timeout)
    elif panel == "文档":
        native.wait_native(f"document.row.{data['文档']}", timeout=timeout)
    elif panel == "灵阅":
        native.wait_native(f"artifact.row.{data['灵阅']}", timeout=timeout)
    elif panel == "图片":
        # 共享库里图片可能超过一页：滚动触发分页，别只等首屏。
        native.scroll_sidebar_until(f"image.tile.{data['图片']}", timeout=timeout)
    else:
        raise AssertionError(f"未知面板：{panel}")


@pytest.mark.parametrize("panel", ["账单", "文档", "灵阅", "图片"])
def test_panel_error_retry(panel, native, open_panel, state_data):
    """列表接口 500：显示错误 + 重试；清掉故障后点重试恢复真实数据。"""
    faults.inject(LIST_PATHS[panel], status=500)
    open_panel(panel)
    native.wait_native("page.error", timeout=20)
    native.wait_native("page.retry", timeout=5)

    faults.clear()
    native.click_button_retry("page.retry")
    _wait_ready(native, panel, state_data)


@pytest.mark.parametrize("panel", ["账单", "文档"])
def test_panel_loading(panel, native, open_panel, state_data):
    """列表接口延迟 4s：先出 loading，再出数据（不是白屏）。"""
    faults.inject(LIST_PATHS[panel], delay=4.0)
    open_panel(panel)
    # regress 共享库里有很多行，AX 扫描本身就要一两秒：窗口留够，别用 3s 卡死。
    native.wait_native("page.loading", timeout=10)
    _wait_ready(native, panel, state_data, timeout=30)


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_bills_search_empty_and_clear(native, open_panel):
    """账单搜索无结果：显示空结果提示，「清除筛选」恢复种子行。"""
    open_panel("账单")
    native.wait_text(BILL_ITEM, timeout=20)

    native.click_button_retry("panel.search.toggle")
    with native.focus():
        native.activate()
        native.click_native("panel.search.input")
        native.type_native("panel.search.input", "UITEST_NO_SUCH_BILL", headed=True)
    native.click_button_retry("panel.search.submit")
    native.wait_text("没有符合条件的账单", timeout=15)

    native.click_button_retry("bill.filter.clear")
    native.wait_text(BILL_ITEM, timeout=15)


@pytest.mark.intrusive("面板搜索框物理键盘；等 set_value_native 实验")
def test_documents_search_empty_and_clear(native, open_panel, state_data):
    """文档搜索无结果：空态文案正确，清空搜索后文档行回来。"""
    open_panel("文档")
    native.wait_native(f"document.row.{state_data['文档']}", timeout=20)

    native.click_button_retry("panel.search.toggle")
    with native.focus():
        native.activate()
        native.click_native("panel.search.input")
        native.type_native("panel.search.input", "UITEST_NO_SUCH_DOC", headed=True)
    native.click_button_retry("panel.search.submit")
    native.wait_text("未找到匹配的文档", timeout=20)

    native.click_button_retry("panel.search.toggle")
    native.click_button_retry("panel.search.clear")
    native.wait_native(f"document.row.{state_data['文档']}", timeout=20)
