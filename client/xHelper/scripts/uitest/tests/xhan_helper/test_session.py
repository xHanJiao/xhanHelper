"""B9 会话/安全底线：401 时面板进错误态且草稿不丢；私有图片不走公开 URL。

401 用故障代理注入；恢复后点重试必须回到真实数据。
"""

from __future__ import annotations

import urllib.error
import urllib.request

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import faults, fixtures
from uitest.targets.xhan_helper.fake_ark import make_png

pytestmark = pytest.mark.regress


@pytest.fixture(autouse=True)
def _fault_proxy():
    if not faults.proxy_url():
        pytest.skip("需要 --regress 的故障代理")
    faults.clear()
    yield
    faults.clear()


def _connect_or_skip():
    try:
        return fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))


@pytest.fixture(autouse=True)
def _clear_draft(native):
    """失败也不把草稿留给下一条（字号/截图用例会看到）。"""
    yield
    try:
        native.clear_native("chat.input")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原失败
        print(f"warning: 清理聊天草稿失败：{exc}")


@pytest.mark.intrusive("物理键盘写聊天草稿；等 set_draft_text")
def test_panel_error_keeps_draft_and_retry(native, bridge, auth, open_panel):
    """列表接口 500：面板显示错误态、聊天草稿不丢；清规则后重试恢复。

    401 会按产品设计强制登出并清本地会话，不能在同一条共享测试实例上注入；
    登出与未发内容恢复由 `UnsentDraftStore` 的路径覆盖（手工 + 单测）。
    """
    conn = _connect_or_skip()
    try:
        doc = fixtures.seed_documents(
            conn, auth["user_id"], finished=1, internal=0, trash=0
        )[0]
    finally:
        conn.close()

    marker = f"UITEST_DRAFT_{auth['user_id'][:8]}"
    native.resize(1180, 800)
    with native.focus():
        native.activate()
        native.type_native("chat.input", marker, headed=True)
    wait_for(
        lambda: marker in (native.wait_native("chat.input").get("value") or ""),
        timeout=10,
        message="草稿没有进入输入框",
    )

    faults.inject(r"^/api/documents\?", status=500)
    try:
        open_panel("文档")
        native.wait_native("page.error", timeout=20)
        wait_for(
            lambda: marker in (native.wait_native("chat.input").get("value") or ""),
            timeout=5,
            message="面板报错后聊天草稿被清掉了",
        )
    finally:
        faults.clear()

    native.click_button_retry("page.retry")
    native.wait_native(f"document.row.{doc['id']}", timeout=20)
    native.clear_native("chat.input")


def test_private_image_not_exposed_by_public_url(api, auth):
    """私有图片：公开 URL 404，私有接口无 token 401、带 token 200。"""
    image_id = api.upload_image(make_png(291, 211))
    item = next(
        row for row in (api.get("/api/images?limit=200") or {}).get("items") or []
        if row.get("id") == image_id
    )
    base = auth["server"]
    ext = {"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif",
           "image/webp": "webp"}[item["mime"]]
    public_url = f"{base}/images/{image_id}.{ext}"
    private_url = f"{base}/api/images/{image_id}/file"

    with pytest.raises(urllib.error.HTTPError) as public_error:
        urllib.request.urlopen(public_url, timeout=10)
    assert public_error.value.code == 404, "私有图片不应能从公开 URL 读取"

    with pytest.raises(urllib.error.HTTPError) as auth_error:
        urllib.request.urlopen(private_url, timeout=10)
    assert auth_error.value.code == 401, "私有图片接口无 token 应 401"

    request = urllib.request.Request(
        private_url, headers={"Authorization": f"Bearer {auth['token']}"}
    )
    with urllib.request.urlopen(request, timeout=10) as response:
        assert response.status == 200
        assert response.headers.get("Content-Type", "").startswith("image/")
