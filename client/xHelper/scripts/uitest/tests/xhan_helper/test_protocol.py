"""桥协议校验：版本/命令集不符合时必须显式报错。"""

from __future__ import annotations

import pytest

from uitest.protocol import (
    PROTOCOL_VERSION,
    ProtocolError,
    check_capabilities,
    check_health,
)


pytestmark = pytest.mark.no_app


def test_health_accepts_current_version():
    """当前协议版本通过校验，并原样返回 payload。"""
    payload = {"ok": True, "protocol": PROTOCOL_VERSION}
    assert check_health(payload) is payload


def test_health_rejects_other_version():
    """协议版本不一致或缺字段必须报 ProtocolError（不静默降级）。"""
    with pytest.raises(ProtocolError):
        check_health({"ok": True, "protocol": PROTOCOL_VERSION + 1})
    with pytest.raises(ProtocolError):
        check_health({"ok": True})


def test_capabilities_requires_commands():
    """capabilities 必须带非空 commands。"""
    payload = {"ok": True, "protocol": PROTOCOL_VERSION, "commands": ["state"]}
    assert check_capabilities(payload) is payload
    with pytest.raises(ProtocolError):
        check_capabilities({"ok": True, "protocol": PROTOCOL_VERSION, "commands": []})
