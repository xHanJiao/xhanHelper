"""测试桥协议：版本与响应信封校验。

只放跨 App 通用的协议约束；App 名、bundle id、命令清单等特征不在这里。
桥实现见各 App 的 Debug-only bridge，命令集合由 `/capabilities` 运行时返回。
"""

from __future__ import annotations

PROTOCOL_VERSION = 1


class ProtocolError(RuntimeError):
    """桥返回的协议版本/信封不兼容。"""


def check_health(payload: dict) -> dict:
    version = payload.get("protocol")
    if version != PROTOCOL_VERSION:
        raise ProtocolError(f"桥协议版本 {version!r} != {PROTOCOL_VERSION}")
    return payload


def check_capabilities(payload: dict) -> dict:
    check_health(payload)
    commands = payload.get("commands")
    if not isinstance(commands, list) or not commands:
        raise ProtocolError("capabilities 缺 commands 列表")
    return payload
