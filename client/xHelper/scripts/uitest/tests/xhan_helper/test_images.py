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
