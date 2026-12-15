"""Debug 测试桥客户端。

桥只在测试实例 + `--test-bridge` 时启动，端口/token 写在实例数据根的
`test-bridge.json`（0600）；路径由 target 决定，驱动只认文件。
这里只用标准库，方便 pytest / 临时脚本共用。
"""

from __future__ import annotations

import json
import os
import time
import urllib.error
import urllib.request
from pathlib import Path

from uitest.protocol import check_capabilities, check_health


class BridgeError(RuntimeError):
    pass


class Bridge:
    def __init__(self, info: dict):
        self.info = info
        self.slug = info.get("slug", "")
        self.port = int(info["port"])
        self.token = info["token"]
        self.base = f"http://127.0.0.1:{self.port}"

    @classmethod
    def from_info_file(cls, path: str | Path) -> "Bridge":
        path = Path(path)
        if not path.is_file():
            raise BridgeError(f"测试桥未启动：{path}（先启动带 --test-bridge 的测试实例）")
        return cls(json.loads(path.read_text()))

    @classmethod
    def wait_for_info_file(cls, path: str | Path, timeout: float = 60.0) -> "Bridge":
        deadline = time.time() + timeout
        last_error = ""
        while time.time() < deadline:
            try:
                bridge = cls.from_info_file(path)
                if bridge.health().get("ok"):
                    return bridge
            except Exception as exc:  # 启动期文件/端口尚未就绪
                last_error = str(exc)
            time.sleep(0.5)
        raise BridgeError(f"等待测试桥超时（{timeout}s）：{last_error}")

    def _request(self, path: str, payload: dict | None = None, timeout: float = 60) -> dict:
        data = None
        headers = {"Authorization": f"Bearer {self.token}"}
        if payload is not None:
            data = json.dumps(payload).encode()
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(self.base + path, data=data, headers=headers)
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                return json.loads(response.read())
        except urllib.error.HTTPError as exc:
            body = exc.read().decode(errors="replace")
            try:
                parsed = json.loads(body)
            except json.JSONDecodeError:
                parsed = {"error": body}
            raise BridgeError(f"{path} HTTP {exc.code}: {parsed.get('error', body)}") from exc
        except urllib.error.URLError as exc:
            raise BridgeError(f"{path} 连接失败：{exc.reason}") from exc

    def health(self) -> dict:
        return check_health(self._request("/health"))

    def capabilities(self) -> dict:
        return check_capabilities(self._request("/capabilities"))

    def call(self, command: str, **args) -> dict:
        return self._call(command, args)

    def _call(self, command: str, args: dict, timeout: float = 60) -> dict:
        response = self._request("/command", {"command": command, "args": args}, timeout=timeout)
        if not response.get("ok"):
            raise BridgeError(response.get("error", f"{command} 失败"))
        return response.get("result", {})

    def state(self, timeout: float = 60) -> dict:
        return self._call("state", {}, timeout=timeout)

    def browser_data(self) -> dict:
        """收藏 / 历史 / 下载的只读快照（桥不提供写入口）。"""
        return self._call("browser_data", {})

    def open_url(self, url: str, engine: str | None = None) -> dict:
        args = {"url": url}
        if engine:
            args["engine"] = engine
        return self.call("open_url", **args)

    def open_file(self, path: str | os.PathLike) -> dict:
        return self.call("open_file", path=str(path))

    def set_engine(self, engine: str, tab_id: str | None = None) -> dict:
        args = {"engine": engine}
        if tab_id:
            args["tab_id"] = tab_id
        return self.call("set_engine", **args)

    def select_tab(self, tab_id: str) -> dict:
        return self.call("select_tab", tab_id=tab_id)

    def resize_window(self, width: int, height: int) -> dict:
        return self.call("resize_window", width=width, height=height)

    def set_sidebar_width(self, width: int) -> dict:
        return self.call("set_sidebar_width", width=width)

    def set_sidebar_open(self, open: bool) -> dict:
        return self.call("set_sidebar_open", open=open)

    def set_pip(self, enabled: bool) -> dict:
        return self.call("set_pip", enabled=enabled)

    def set_draft_attachments(self, enabled: bool) -> dict:
        return self.call("set_draft_attachments", enabled=enabled)

    def refresh_conversations(self) -> dict:
        return self.call("refresh_conversations")

    def set_composer_overlays(self, enabled: bool, expanded: bool = False) -> dict:
        return self.call("set_composer_overlays", enabled=enabled, expanded=expanded)

    def set_panel_search(self, panel: str, keyword: str) -> dict:
        return self.call("set_panel_search", panel=panel, keyword=keyword)

    def set_font_scale(self, scale: float) -> dict:
        return self.call("set_font_scale", scale=scale)

    def set_draft_text(self, text: str) -> dict:
        return self.call("set_draft_text", text=text)

    def logs(self, limit: int = 100, timeout: float = 60) -> dict:
        return self._call("logs", {"limit": limit}, timeout=timeout)

    def clear_data(self) -> dict:
        return self.call("clear_data")

    def open_file_panel(self) -> dict:
        return self.call("open_file_panel")

    def quit(self) -> dict:
        return self.call("quit")


def wait_for(predicate, timeout: float = 20.0, interval: float = 0.25, message: str = ""):
    """轮询直到 predicate 返回真值；超时抛 AssertionError。"""
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = predicate()
        if last:
            return last
        time.sleep(interval)
    raise AssertionError(message or f"等待超时（{timeout}s），最后结果：{last!r}")


def browser_tab_by_url(state: dict, url: str) -> dict | None:
    for tab in state.get("browser", {}).get("tabs", []):
        if tab.get("url") == url:
            return tab
    return None


def wait_tab_loaded(bridge: Bridge, url: str, timeout: float = 30.0) -> dict:
    def check():
        state = bridge.state()
        tab = browser_tab_by_url(state, url)
        if tab and not tab.get("loading"):
            return tab
        return None

    return wait_for(check, timeout=timeout, message=f"页面未加载完成：{url}")
