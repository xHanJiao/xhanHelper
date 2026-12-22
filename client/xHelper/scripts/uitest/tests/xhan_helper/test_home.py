"""首页：问候 / 六张入口卡 / 最近条目上限 / 卡与行的二次点击。

数据用数据工厂 + 上传接口种，断言只认稳定 id 与唯一标记。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures
from uitest.targets.xhan_helper.fake_ark import make_png

CARDS = ["浏览器", "账单", "书架", "灵阅", "文档", "图片"]


@pytest.fixture(autouse=True)
def _reset_pip(bridge):
    """首页用例靠 PiP 铺满右栏；每个用例结束还原，别把布局泄漏给后面的套件。"""
    yield
    try:
        bridge.set_pip(False)
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 还原 PiP 失败：{exc}")


@pytest.fixture(scope="module")
def home_data(api, auth, slug) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        bills = fixtures.seed_bills(conn, auth["user_id"], count=4)
        docs = fixtures.seed_documents(conn, auth["user_id"], finished=4, internal=0, trash=0)
        arts = fixtures.seed_artifacts(conn, auth["user_id"], count=4)
    finally:
        conn.close()
    images = [api.upload_image(make_png(220 + i * 10, 200)) for i in range(4)]
    books = fixtures.seed_books(slug)
    yield {
        "账单": bills,
        "文档": docs,
        "灵阅": arts,
        "图片": images,
        "书架": books,
    }
    fixtures.cleanup_books(slug)


def _active_tab(bridge) -> str:
    return str((bridge.state().get("sidebar") or {}).get("active_tab_id") or "")


def _wait_row(native: NativeDriver, ids: list[str], timeout: float = 20) -> str:
    """首页行：先等 agent-desktop；它的树偶尔漏行，再用 Peekaboo 确认一次。"""
    try:
        return _wait_any(native, ids, timeout=min(10, timeout))
    except AssertionError:
        for native_id in ids:
            if native.peek_has_identifier(native_id, timeout=max(3, timeout - 10)):
                return native_id
        raise


def _wait_any(native: NativeDriver, ids: list[str], timeout: float = 20) -> str:
    last = ""
    for _ in range(int(timeout / 0.4)):
        for native_id in ids:
            try:
                native.find_native(native_id)
                return native_id
            except NativeError as exc:
                last = str(exc)
        time.sleep(0.4)
    raise AssertionError(f"等不到任一行：{ids[:3]}…（{last}）")


def test_home_greeting_and_cards(native, bridge, open_panel, open_home, home_data):
    """问候行 + 六张卡都在；首页行来自真实数据，最近条目最多 3 条。"""
    # 书架数据由 BookViewModel 持有：先进一次书架触发 load，再回首页。
    open_panel("书架")
    open_home()

    native.wait_native("home.greeting", timeout=15)
    native.wait_native("home.stats", timeout=15)
    for card in CARDS:
        native.wait_native(f"home.card.{card}", timeout=15)

    # 五类最近条目至少有一条（账单只看最新那笔，排序受历史种子影响）。
    _wait_row(native, [f"home.row.bill:{b['id']}" for b in home_data["账单"]])
    _wait_row(native, [f"home.row.book:{home_data['书架'][0]['id']}"])
    _wait_row(native, [f"home.row.artifact:{home_data['灵阅'][0]['id']}"])
    _wait_row(native, [f"home.row.document:{home_data['文档'][0]['id']}"])
    _wait_row(native, [f"home.row.image:{home_data['图片'][-1]}"])

    # 文档/灵阅/图片各 4 条夹具，首页只显示最近 3 条 → 最旧的一条不在。
    oldest_ids = (
        f"home.row.document:{home_data['文档'][-1]['id']}",
        f"home.row.artifact:{home_data['灵阅'][-1]['id']}",
        f"home.row.image:{home_data['图片'][0]}",
    )
    for native_id in oldest_ids:
        with pytest.raises(NativeError):
            native.find_native(native_id)
        assert not native.peek_has_identifier(native_id, timeout=1), (
            f"第 4 条不该出现在首页：{native_id}"
        )


def test_home_card_opens_panel(native, bridge, open_home, home_data):
    """点首页卡主体 → 对应面板 tab 成为 active（五个入口循环）。"""
    for panel in ["账单", "书架", "灵阅", "文档", "图片"]:
        open_home()
        native.click_button_retry(f"home.card.{panel}")
        wait_for(
            lambda: _active_tab(bridge) == f"panel:{panel}",
            timeout=15,
            message=f"首页卡没有打开面板 {panel}",
        )


def test_home_recent_row_opens_detail(native, bridge, open_home, home_data):
    """点首页最近条目 → 文档/灵阅打开对应 tab，图片打开灯箱（三类循环）。"""
    for kind in ("文档", "灵阅", "图片"):
        open_home()
        if kind == "文档":
            item = home_data["文档"][0]
            native.wait_native(f"home.row.document:{item['id']}", timeout=20)
            native.click_native(f"home.row.document:{item['id']}")
            wait_for(lambda: _active_tab(bridge) == f"document:{item['id']}",
                     timeout=15, message="文档阅读器没有打开")
            native.wait_text(item["body_marker"], timeout=20)
        elif kind == "灵阅":
            item = home_data["灵阅"][0]
            native.wait_native(f"home.row.artifact:{item['id']}", timeout=20)
            native.click_native(f"home.row.artifact:{item['id']}")
            wait_for(lambda: _active_tab(bridge) == f"artifact:{item['id']}",
                     timeout=15, message="灵阅详情没有打开")
        else:
            item = home_data["图片"][-1]
            native.wait_native(f"home.row.image:{item}", timeout=20)
            native.click_native(f"home.row.image:{item}")
            # 关闭按钮在大图从网络加载完才出现（加载中是 ProgressView）。
            native.wait_native("image.lightbox.close", timeout=20)
            native.click_button_retry("image.lightbox.close")
            wait_for(lambda: not _lightbox_open(native), timeout=10, message="灯箱没有关闭")


def _lightbox_open(native: NativeDriver) -> bool:
    try:
        native.find_native("image.lightbox.close")
        return True
    except NativeError:
        return False
