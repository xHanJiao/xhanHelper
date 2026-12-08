"""图片库网格：同一行卡片必须顶边对齐。

回归 docs/bugs/090：没描述的图少两行描述高度（32pt），`LazyVGrid` 同行内垂直居中，
整张卡片下沉 16pt。夹具需要「有描述 / 无描述」混排——上传接口不写描述，测试实例的
后台任务又是关的，所以直接给测试 SQLite 库补 `description` 一列（唯一例外，见 README）。
"""

from __future__ import annotations

import os
import sqlite3
from pathlib import Path

import pytest

from bridge_client import wait_for
from fake_ark import make_png
from native import NativeDriver

OUT = Path(os.environ.get("XHAN_UITEST_OUT", ""))
DB = OUT / "backend-data" / "xhan_helper.db"


@pytest.fixture(autouse=True)
def _wide(native):
    native.resize(1379, 870)


def _open_images(native: NativeDriver, bridge) -> None:
    # 关掉重开：保证列表从顶部重新拉一次，刚补的描述生效
    bridge.call("close_all_tabs")
    native.click_button_retry("topbar.open-图片")
    wait_for(
        lambda: bridge.state()["sidebar"]["active_tab_id"] == "panel:图片",
        timeout=15,
        message="右栏没有切到图片面板",
    )


def test_images_row_top_aligned(native, bridge, api):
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
