#!/usr/bin/env python3
"""故障代理控制口：测试里按需注入 500 / 延迟，结束后清空。

代理只在 `run_uitest.sh --regress` 启动；`--ship` 不启，依赖它的用例应 skip。
"""

from __future__ import annotations

import json
import os
import urllib.request


class FaultProxyError(RuntimeError):
    pass


def proxy_url() -> str | None:
    return os.environ.get("XHAN_UITEST_FAULT_PROXY") or None


def _request(method: str, body: dict | None = None) -> dict:
    base = proxy_url()
    if not base:
        raise FaultProxyError("没有故障代理（只有 --regress 启动）")
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(
        base.rstrip("/") + "/__fault",
        data=data,
        headers={"Content-Type": "application/json"} if data else {},
        method=method,
    )
    with urllib.request.urlopen(req, timeout=10) as response:
        return json.loads(response.read().decode())


def inject(path: str, *, status: int | None = None,
           delay: float | None = None, times: int | None = None) -> dict:
    return _request("POST", {"path": path, "status": status, "delay": delay, "times": times})


def clear() -> None:
    if proxy_url():
        _request("DELETE")
