"""账单列表：搜索、分类/owner 筛选、统计、分页。

种子 60 条（列表接口每页 50，必须跨页才触发加载更多）；期望值按 API 的行 id /
金额算，不猜文案。数据工厂只写自起测试库。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures


@pytest.fixture(scope="module")
def bills_data(api, auth) -> list[dict]:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        rows = fixtures.seed_bills(conn, auth["user_id"], count=60)
    finally:
        conn.close()
    return rows


def _assert_static_text(native: NativeDriver, native_id: str, expected: str) -> None:
    """identifier 存在 + 同文案的静态文本存在；Text 在 find 里没有 ref，不能走 get。"""
    native.wait_text_element(native_id, expected, timeout=20)


def _all_bills(api) -> tuple[int, float]:
    """当前用户的账单条数与总额（翻页取全，期望值不依赖种子之外的其它测试数据）。"""
    total = 0
    amount = 0.0
    offset = 0
    while True:
        resp = api.get(f"/api/bills?limit=200&offset={offset}") or {}
        rows = resp.get("bills") or []
        total = int(resp.get("total") or 0)
        amount += sum(float(row.get("amount") or 0) for row in rows)
        offset += len(rows)
        if not rows or offset >= total:
            return total, round(amount, 2)


def _find_button(native: NativeDriver, name: str) -> bool:
    payload = native.agent(
        "find", "--window-id", native.main_window_id(),
        "--role", "button", "--name", name, "--limit", "0",
    )
    return bool((payload.get("data") or {}).get("matches"))


def _wait_button(native: NativeDriver, name: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if _find_button(native, name):
            return
        time.sleep(0.3)
    raise AssertionError(f"按钮 {name!r} 过了 {timeout}s 还没出现")


def _wait_button_gone(native: NativeDriver, name: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if not _find_button(native, name):
            return
        time.sleep(0.3)
    raise AssertionError(f"按钮 {name!r} 过了 {timeout}s 还在")


@pytest.fixture(autouse=True)
def _reset_pip(bridge):
    """统计面板要整宽右栏；用例结束还原布局，别泄漏给后面的套件。"""
    yield
    try:
        bridge.set_pip(False)
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 还原 PiP 失败：{exc}")


def test_bills_search_filters_and_clears(native, bridge, open_panel, bills_data):
    """搜「早餐豆浆」只剩匹配行；清空后种子行回来；搜索无结果断空态并清除恢复。"""
    open_panel("账单")
    breakfast, rent = bills_data[0], bills_data[3]
    native.wait_native(f"bill.row.{breakfast['id']}", timeout=20)
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)

    bridge.set_panel_search("账单", "早餐豆浆")

    native.wait_native(f"bill.row.{breakfast['id']}", timeout=20)
    with pytest.raises(NativeError):
        native.find_native(f"bill.row.{rent['id']}")

    # 搜索后功能区已收起：再点页头 🔍 打开，用面板里的清空按钮恢复。
    native.click_button_retry("panel.search.toggle")
    native.click_button_retry("panel.search.clear")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)

    # 搜索无结果（原 test_panel_states::test_bills_search_empty_and_clear）：空态文案 + 清除恢复。
    bridge.set_panel_search("账单", "UITEST_NO_SUCH_BILL")
    native.wait_text("没有符合条件的账单", timeout=15)
    native.click_button_retry("bill.filter.clear")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)


def test_bills_filters_apply_and_clear(native, open_panel, bills_data):
    """表头筛选层开合；分类与 owner 筛选各自生效并清除。"""
    open_panel("账单")
    breakfast, transit, medication, rent = (
        bills_data[0], bills_data[2], bills_data[4], bills_data[3]
    )
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)

    # 表头筛选按钮：打开出现「应用」，再点一次收起（原 test_panels::test_panel_bill_filter_opens_and_closes）。
    native.click_button_retry("bill.filter.date")
    _wait_button(native, "应用")
    native.click_button_retry("bill.filter.date")
    _wait_button_gone(native, "应用")

    # 分类筛选：餐饮行在，交通/居住行不在。
    open_panel("账单")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)
    native.click_button_retry("bill.filter.category")
    native.click_button_retry("bill.filter.category.餐饮")
    native.click_button_retry("bill.filter.apply")

    native.wait_native(f"bill.row.{breakfast['id']}", timeout=20)
    for absent in (transit, rent):
        with pytest.raises(NativeError):
            native.find_native(f"bill.row.{absent['id']}")

    # 清掉分类筛选，别把「只看餐饮」泄漏给后面的用例。
    native.click_button_retry("bill.filter.category")
    native.click_button_retry("bill.filter.clear")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)

    # owner 筛选：配偶行在，租金（uitest）行不在。
    open_panel("账单")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)
    native.click_button_retry("bill.filter.owner")
    native.click_button_retry("bill.filter.owner.配偶")
    native.click_button_retry("bill.filter.apply")

    native.wait_native(f"bill.row.{medication['id']}", timeout=20)
    with pytest.raises(NativeError):
        native.find_native(f"bill.row.{rent['id']}")

    native.click_button_retry("bill.filter.owner")
    native.click_button_retry("bill.filter.clear")
    native.wait_native(f"bill.row.{rent['id']}", timeout=20)


def test_bills_stats_total(native, bridge, api, open_panel):
    """统计面板的笔数/合计 = 接口当前账单全集。"""
    total, amount = _all_bills(api)

    # 金额列在最右：普通右栏宽度放不下统计按钮，PiP 铺满后再点（结束由 _reset_pip 还原）。
    bridge.set_pip(True)
    time.sleep(0.4)
    open_panel("账单")
    native.click_button_retry("bill.filter.stats")
    _assert_static_text(native, "bill.stats.count", str(total))
    _assert_static_text(native, "bill.stats.total", f"¥{amount:.2f}")


def test_bills_pagination_loads_more(native, bridge, api, open_panel, bills_data):
    """滚到底触发加载更多：第二页的行出现，第一页末尾的行还在（追加不是替换）。"""
    first_page = (api.get("/api/bills?limit=50&offset=0") or {}).get("bills") or []
    second_page = (api.get("/api/bills?limit=50&offset=50") or {}).get("bills") or []
    assert len(first_page) == 50 and second_page, "分页用例需要 >50 条账单"

    open_panel("账单")
    native.wait_native(f"bill.row.{first_page[0]['id']}", timeout=20)

    target = second_page[0]["id"]
    native.scroll_sidebar_until(f"bill.row.{target}", timeout=30)

    native.wait_native(f"bill.row.{first_page[-1]['id']}", timeout=5)
