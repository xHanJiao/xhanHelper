"""B7：破坏性操作的二次确认（文档 / 灵阅 / 引用图 / 书架）。

文档与灵阅用数据工厂直写自起测试 SQLite；引用图只改测试库的 `referenced` 列；
书架用本地 fixture。每条都同时断言「取消保留」与「确认消失/进回收站」，
不只断言弹窗出现过。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures
from uitest.targets.xhan_helper.fake_ark import make_png

@pytest.fixture(autouse=True)
def _cleanup_modal(native):
    """失败也关掉确认 sheet / 菜单，别把 app-modal 留给下一条。"""
    yield
    try:
        native.dismiss_sheets()
        native.close_menu()
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原失败
        print(f"warning: 清理确认框/菜单失败：{exc}")


def _wait_gone(native: NativeDriver, native_id: str, timeout: float = 20) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在")


def _open(native: NativeDriver, open_panel, panel: str) -> None:
    # 1379 宽 + 窗口 x=130 会把卡片右上角「更多」推到屏幕外（1440 逻辑宽），
    # 那里点不到；1180 宽保证整窗可见。
    native.resize(1180, 800)
    open_panel(panel)
    if panel in ("文档", "灵阅"):
        native.click_radio("列表")


def _center(box: dict) -> tuple[float, float]:
    return box["x"] + box["width"] / 2, box["y"] + box["height"] / 2


def _menu_button(native: NativeDriver, row_id: str, name: str) -> dict:
    """卡片内的「更多」按钮：按与行元素最近的距离认领。

    `document.row.*` 的 AX bounds 只覆盖标题（不是整卡），菜单按钮在卡片右上角，
    按包含关系找不到；同面板多张卡时取中心距离最近的那颗。
    Menu 的 AX 元素拿不到 identifier（SwiftUI 不透传），只能按位置挑。
    """
    row = native.bounds(row_id)
    deadline = time.time() + 5
    matches: list[dict] = []
    while time.time() < deadline:
        payload = native.agent(
            "find", "--window-id", native.main_window_id(),
            "--role", "menubutton", "--limit", "0",
        )
        matches = (payload.get("data") or {}).get("matches") or []
        if matches:
            break
        time.sleep(0.3)
    if not matches:
        raise AssertionError(f"{row_id} 附近找不到菜单按钮 {name!r}")

    # 卡片 identifier 会继承到菜单按钮上（SwiftUI Menu 不透传自己的 id）；
    # 先按 native_id 精确认领，再退回按可见文案 + 最近位置。
    for match in matches:
        raw = match.get("native_id")
        value = raw.get("value") if isinstance(raw, dict) else raw
        if value == row_id:
            return match

    named = [
        match for match in matches
        if (match.get("name") or match.get("title")) in (name, "更多", "更多操作")
    ] or matches
    rx, ry = _center(row)
    row_bottom = row["y"] + row["height"]

    # 顶栏「更多」也是 menubutton；按纵向距离排除它（卡片菜单在标题同一行附近）。
    near = []
    for match in named:
        try:
            mx, my = _center(native.bounds_of(match))
        except NativeError:
            continue
        if row["y"] - 80 <= my <= row_bottom + 80:
            near.append((mx, my, match))
    if near:
        return min(near, key=lambda item: (item[0] - rx) ** 2 + (item[1] - ry) ** 2)[2]

    def distance(match: dict) -> float:
        mx, my = _center(native.bounds_of(match))
        return (mx - rx) ** 2 + (my - ry) ** 2

    return min(named, key=distance)


def _choose_menu_item(native: NativeDriver, row_id: str, item: str, menu_name: str = "更多操作") -> None:
    """在已激活的测试实例里打开卡片菜单并选一项（会抢焦点，调用方在 intrusive 用例里用）。"""
    button = _menu_button(native, row_id, menu_name)
    native.click_ref(button["ref_id"], headed=True)
    opened = True
    try:
        match, snapshot = native.wait_menu_item(item)
        native.peek_click(snapshot, match["id"])
        opened = False
    finally:
        if opened:
            try:
                native.close_menu()
            except NativeError as exc:
                print(f"warning: 关闭卡片菜单失败：{exc}")


def _document(auth) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        rows = fixtures.seed_documents(conn, auth["user_id"], finished=1, internal=0, trash=0)
    finally:
        conn.close()
    return rows[0]


def _artifact(auth) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        rows = fixtures.seed_artifacts(conn, auth["user_id"], count=1)
    finally:
        conn.close()
    return rows[0]


def _document_in_trash(api, doc_id: str) -> bool:
    data = api.get("/api/documents/trash?limit=200") or {}
    return doc_id in {item.get("id") for item in data.get("documents") or []}


@pytest.mark.intrusive("右键菜单 + 确认框")
def test_document_delete_confirm(native, bridge, api, auth, open_panel):
    """文档卡片菜单删除：取消保留；确认后列表消失并进回收站。"""
    doc = _document(auth)
    _open(native, open_panel, "文档")
    native.wait_native(f"document.row.{doc['id']}", timeout=30)

    with native.focus():
        native.activate()
        _choose_menu_item(native, f"document.row.{doc['id']}", "删除")
        native.click_named_button("取消", surface="sheet")
    native.wait_native(f"document.row.{doc['id']}", timeout=10)
    assert not _document_in_trash(api, doc["id"]), "取消后文档不应进回收站"

    with native.focus():
        native.activate()
        _choose_menu_item(native, f"document.row.{doc['id']}", "删除")
        native.click_named_button("删除", surface="sheet")
    _wait_gone(native, f"document.row.{doc['id']}")
    wait_for(
        lambda: _document_in_trash(api, doc["id"]),
        timeout=10,
        message="确认删除后文档没有进回收站",
    )


@pytest.mark.intrusive("右键菜单 + 确认框")
def test_artifact_delete_confirm(native, bridge, api, auth, open_panel):
    """灵阅卡片菜单删除：取消保留；确认后列表与接口都消失。"""
    item = _artifact(auth)
    _open(native, open_panel, "灵阅")
    # 面板里可能积累了很多灵阅卡片；按标题过滤到这一张，菜单按钮的 AX 查找才稳。
    native.click_button_retry("panel.search.toggle")
    with native.focus():
        native.activate()
        native.type_native("panel.search.input", item["title"], headed=True)
    native.click_button_retry("panel.search.submit")
    native.wait_native(f"artifact.row.{item['id']}", timeout=30)

    with native.focus():
        native.activate()
        _choose_menu_item(native, f"artifact.row.{item['id']}", "删除")
        native.click_named_button("取消", surface="sheet")
    native.wait_native(f"artifact.row.{item['id']}", timeout=10)

    with native.focus():
        native.activate()
        _choose_menu_item(native, f"artifact.row.{item['id']}", "删除")
        native.click_named_button("删除", surface="sheet")
    _wait_gone(native, f"artifact.row.{item['id']}")
    wait_for(
        lambda: item["id"] not in {
            row.get("id") for row in (api.get("/api/artifacts?limit=100") or {}).get("items") or []
        },
        timeout=10,
        message="确认删除后灵阅还在接口列表里",
    )


def test_image_referenced_delete_confirm(native, bridge, api, open_panel):
    """被消息引用的图：删除前必须确认；取消保留，确认后消失。"""
    image_id = api.upload_image(make_png(320, 200))
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        conn.execute("UPDATE image_assets SET referenced = 1 WHERE id = ?", (image_id,))
        conn.commit()
    finally:
        conn.close()

    open_panel("图片")
    native.wait_native(f"image.tile.{image_id}", timeout=20)

    native.click_button_retry(f"image.delete.{image_id}")
    native.click_named_button("取消", surface="sheet")
    native.wait_native(f"image.tile.{image_id}", timeout=10)

    native.click_button_retry(f"image.delete.{image_id}")
    native.click_named_button("删除", surface="sheet")
    _wait_gone(native, f"image.tile.{image_id}")
    wait_for(
        lambda: image_id not in {
            row.get("id") for row in (api.get("/api/images?limit=200") or {}).get("items") or []
        },
        timeout=10,
        message="确认删除后被引用图还在接口列表里",
    )


@pytest.mark.intrusive("右键菜单 + 确认框")
def test_book_delete_confirm(native, bridge, slug, open_panel):
    """书架卡片菜单删除：取消保留原文件；确认后目录与卡片都消失。"""
    books = fixtures.seed_books(slug)
    book = books[0]
    book_dir = fixtures.books_dir(slug) / book["id"]
    try:
        open_panel("书架")
        native.wait_native(f"book.row.{book['id']}", timeout=30)

        with native.focus():
            native.activate()
            native.hover_native(f"book.row.{book['id']}")
            _choose_menu_item(native, f"book.row.{book['id']}", "删除", menu_name="更多")
            native.click_named_button("取消", surface="sheet")
        time.sleep(0.4)
        assert book_dir.is_dir(), "取消后书目录被删了"
        native.wait_native(f"book.row.{book['id']}", timeout=10)

        with native.focus():
            native.activate()
            native.hover_native(f"book.row.{book['id']}")
            _choose_menu_item(native, f"book.row.{book['id']}", "删除", menu_name="更多")
            native.click_named_button("删除", surface="sheet")
        wait_for(lambda: not book_dir.exists(), timeout=15, message="确认删除后书目录还在")
        _wait_gone(native, f"book.row.{book['id']}", timeout=20)
    finally:
        fixtures.cleanup_books(slug)
