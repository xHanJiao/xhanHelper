"""图片库网格：同行卡片顶边对齐；来源筛选三桶互斥。

回归 docs/bugs/090：没描述的图少两行描述高度（32pt），`LazyVGrid` 同行内垂直居中，
整张卡片下沉 16pt。夹具需要「有描述 / 无描述」混排——上传接口不写描述，测试实例的
后台任务又是关的，所以直接给测试 SQLite 库补 `description`；筛选用例同理给一张图改
`source`（唯一例外，只碰这两列，见 README）。
"""

from __future__ import annotations

import os
import sqlite3
import time
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.targets.xhan_helper.fake_ark import make_png
from uitest.drivers.native import NativeDriver, NativeError

OUT = Path(os.environ.get("XHAN_UITEST_OUT", ""))
DB = OUT / "backend-data" / "xhan_helper.db"


def _wait_gone(native: NativeDriver, native_id: str, timeout: float = 20) -> None:
    """等元素从 AX 里消失（筛选切换后旧来源的卡必须离开列表）。"""
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在列表里")


@pytest.fixture(autouse=True)
def _wide(native):
    native.resize(1379, 870)


def _open_images(native: NativeDriver, bridge) -> None:
    # 列表面板不随桥的 close_all_tabs 关闭；已开着就先点 tab 上的 ×，
    # 否则视图不重挂、`.task` 不会重拉列表，刚上传的图看不见。
    try:
        native.click_button("browser.tab.close.panel:图片")
        wait_for(
            lambda: not any(t["id"] == "panel:图片" for t in bridge.state()["sidebar"]["tabs"]),
            timeout=10,
            message="旧图片 tab 没有关闭",
        )
    except NativeError:
        pass  # 侧栏没开 / tab 本来就不在
    native.click_button_retry("topbar.open-图片")
    wait_for(
        lambda: bridge.state()["sidebar"]["active_tab_id"] == "panel:图片",
        timeout=15,
        message="右栏没有切到图片面板",
    )
    # tab 没关成（关闭按钮被 tab 溢出挤掉）时只会激活旧面板，.task 不重跑 → 新图看不见。
    # 显式回源一次，让刚上传/改库的图进入列表。
    time.sleep(0.4)
    bridge.call("refresh_active_panel")


def test_images_row_top_aligned(native, bridge, api):
    """图片网格同行卡片顶边对齐：有描述/无描述混排仍齐（090 回归）。"""
    if not DB.is_file():
        pytest.skip(f"复用外部后端时没有本地测试库（{DB}），这条只在 --ship 自起后端时跑")

    described = api.upload_image(make_png(320, 240))
    plain = api.upload_image(make_png(240, 320))
    with sqlite3.connect(DB, timeout=10) as conn:
        conn.execute(
            "UPDATE image_assets SET description = ? WHERE id = ?",
            ("UITEST 有描述的图片", described),
        )

    _open_images(native, bridge)
    native.wait_native(f"image.tile.{described}", timeout=20)
    native.wait_native(f"image.tile.{plain}", timeout=20)

    a = native.bounds(f"image.tile.{described}")
    b = native.bounds(f"image.tile.{plain}")
    assert abs(a["x"] - b["x"]) > 20, f"两张图不在同一行：{a} vs {b}"
    assert abs(a["y"] - b["y"]) <= 1.0, f"同行卡片顶边不齐：{a} vs {b}"


def test_image_lightbox_opens_and_closes(native, bridge, api):
    """点图 → 大图浮层 → 关闭按钮 → 回网格。"""
    image_id = api.upload_image(make_png(320, 240))
    _open_images(native, bridge)
    native.wait_native(f"image.tile.{image_id}", timeout=20)

    native.click_native(f"image.open.{image_id}")
    native.wait_native("image.lightbox.close", timeout=20)
    native.click_button_retry("image.lightbox.close")
    _wait_gone(native, "image.lightbox.close", timeout=10)
    native.wait_native(f"image.tile.{image_id}", timeout=10)


def test_image_delete_unreferenced(native, bridge, api):
    """聊天来源、未被引用的图：点删除直接消失，接口也不再返回。"""
    image_id = api.upload_image(make_png(280, 200))
    _open_images(native, bridge)
    native.wait_native(f"image.tile.{image_id}", timeout=20)

    native.click_button_retry(f"image.delete.{image_id}")
    _wait_gone(native, f"image.tile.{image_id}")

    items = (api.get("/api/images?limit=200") or {}).get("items") or []
    assert image_id not in {item.get("id") for item in items}


def test_image_multi_select_delete(native, bridge, api):
    """多选两张 → 批量删除 → 确认框 → 两张都消失。"""
    # 上传按内容去重：两张图必须不同尺寸，否则拿到同一个 id。
    ids = [api.upload_image(make_png(260, 180)), api.upload_image(make_png(240, 200))]
    # 普通右栏宽度下 tab-actions 会整组折进顶栏「更多」；PiP 铺开后多选按钮常驻。
    bridge.set_pip(True)
    try:
        _open_images(native, bridge)
        for image_id in ids:
            native.wait_native(f"image.tile.{image_id}", timeout=20)

        native.click_button_retry("topbar.tab-multiselect")
        native.wait_native("selection.delete", timeout=10)
        native.click_native(f"image.open.{ids[0]}")
        native.wait_text("已选 1 张", timeout=10)
        native.click_native(f"image.open.{ids[1]}")
        native.wait_text("已选 2 张", timeout=10)

        native.click_button_retry("selection.delete")
        native.click_named_button("删除", surface="sheet")
        for image_id in ids:
            _wait_gone(native, f"image.tile.{image_id}")
    finally:
        bridge.set_pip(False)


@pytest.mark.intrusive
def test_image_pagination_loads_more(native, bridge, api):
    """超过 50 张后滚到底：第一页之外的旧图出现（每页 50）。"""
    # 上传按内容去重：55 张尺寸各不相同，避免拿到同一个 id。
    ids = [api.upload_image(make_png(60 + i, 60)) for i in range(55)]
    oldest = ids[0]
    second_page = (api.get("/api/images?limit=50&offset=50") or {}).get("items") or []
    assert oldest in {item.get("id") for item in second_page}, "分页用例需要 >50 张图片"

    # PiP 铺满右栏 → 网格列数更多、总高度更短，物理滚动更容易触底。
    bridge.set_pip(True)
    try:
        _open_images(native, bridge)
        native.wait_native(f"image.tile.{ids[-1]}", timeout=30)
        with native.focus():
            native.activate()
            native.scroll_sidebar_until(f"image.tile.{oldest}", timeout=60)
    finally:
        bridge.set_pip(False)


def test_images_source_filter(native, bridge, api):
    """来源筛选：上传桶 / AI 生成桶互斥，切换后只显示对应来源（服务端过滤）。

    上传接口只写 source=chat；测试实例关后台任务、没有真实生成图，
    所以给测试 SQLite 的一张图改 source=generated（与补 description 同一个例外）。
    """
    if not DB.is_file():
        pytest.skip(f"复用外部后端时没有本地测试库（{DB}），这条只在 --ship 自起后端时跑")

    uploaded = api.upload_image(make_png(300, 220))
    generated = api.upload_image(make_png(220, 300))
    with sqlite3.connect(DB, timeout=10) as conn:
        conn.execute("UPDATE image_assets SET source = 'generated' WHERE id = ?", (generated,))

    _open_images(native, bridge)
    native.wait_native(f"image.tile.{uploaded}", timeout=20)
    native.wait_native(f"image.tile.{generated}", timeout=20)

    native.click_button_retry("image.filter.generated")
    native.wait_native(f"image.tile.{generated}", timeout=20)
    _wait_gone(native, f"image.tile.{uploaded}")

    native.click_button_retry("image.filter.uploaded")
    native.wait_native(f"image.tile.{uploaded}", timeout=20)
    _wait_gone(native, f"image.tile.{generated}")

    native.click_button_retry("image.filter.all")
    native.wait_native(f"image.tile.{uploaded}", timeout=20)
    native.wait_native(f"image.tile.{generated}", timeout=20)

    # 空态 +「显示全部」：删掉唯一的生成图，切回 AI 生成应只剩空态
    api.delete(f"/api/images/{generated}")
    native.click_button_retry("image.filter.generated")
    native.wait_text("没有 AI 生成的图片。", timeout=15)
    native.click_button_retry("page.emptyAction")
    native.wait_native(f"image.tile.{uploaded}", timeout=20)
    _wait_gone(native, f"image.tile.{generated}")
