"""面板状态矩阵：loading / error / retry，用故障代理稳定制造。

只在 `--regress`（代理已启动、后端自起）跑；`--ship`/普通档会 skip。
四个面板共用 PageContainer 的错误/加载 UI：错误重试保留账单/图片两个代表，
加载态保留账单；账单/文档搜索空态分别并入各自搜索用例。
"""

from __future__ import annotations

import pytest

from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import faults
from uitest.targets.xhan_helper.fake_ark import make_png
from uitest.targets.xhan_helper.seed import BILL_ITEM

pytestmark = [pytest.mark.regress, pytest.mark.slow]

LIST_PATHS = {
    "账单": r"^/api/bills\?",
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
def state_data(api) -> dict:
    """图片面板一条可断言的种子数据（账单固定有 seed.py 的 BILL_ITEM）。"""
    return {"图片": api.upload_image(make_png(320, 240))}


def _wait_ready(native: NativeDriver, panel: str, data: dict, timeout: float = 20) -> None:
    if panel == "账单":
        native.wait_text(BILL_ITEM, timeout=timeout)
    elif panel == "图片":
        # 共享库里图片可能超过一页：滚动触发分页，别只等首屏。
        native.scroll_sidebar_until(f"image.tile.{data['图片']}", timeout=timeout)
    else:
        raise AssertionError(f"未知面板：{panel}")


@pytest.mark.parametrize("panel", ["账单", "图片"])
def test_panel_error_retry(panel, native, open_panel, state_data):
    """列表接口 500：显示错误 + 重试；清掉故障后点重试恢复真实数据。"""
    faults.inject(LIST_PATHS[panel], status=500)
    open_panel(panel)
    native.wait_native("page.error", timeout=20)
    native.wait_native("page.retry", timeout=5)

    faults.clear()
    native.click_button_retry("page.retry")
    _wait_ready(native, panel, state_data)


def test_panel_loading(native, open_panel, state_data):
    """账单列表接口延迟 4s：先出 loading，再出数据（不是白屏）。"""
    faults.inject(LIST_PATHS["账单"], delay=4.0)
    open_panel("账单")
    # regress 共享库里有很多行，AX 扫描本身就要一两秒：窗口留够，别用 3s 卡死。
    native.wait_native("page.loading", timeout=10)
    _wait_ready(native, "账单", state_data, timeout=30)
