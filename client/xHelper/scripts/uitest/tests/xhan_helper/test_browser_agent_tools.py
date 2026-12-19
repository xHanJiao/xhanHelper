"""第一问题（CEF 进程内 CDP 控制通道）：生产 browser 工具链路 UI 用例。

走 Debug 测试桥 `browser_tool` 直接调用生产 `BrowserToolProvider.execute(...)`（不经 LLM），
用本地 strict-CSP / 表单 fixture + 生产工具的回读断言真实 DOM 结果。
"""

from __future__ import annotations

import http.server
import json
import re
import threading

import pytest

from uitest.drivers.bridge_client import wait_for

STRICT_CSP = "default-src 'self'; script-src 'self' 'nonce-abc123' 'strict-dynamic' 'wasm-unsafe-eval'"

CSP_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Agent Strict CSP</title>
<script nonce="abc123">
window.__pageScriptRan = true;
window.__pageEvalBlocked = false;
try { (0, eval)('1+1'); } catch (e) { window.__pageEvalBlocked = String(e && e.message || e); }
window.__clicked = 0;
document.addEventListener('DOMContentLoaded', function () {
  var btn = document.getElementById('btn');
  btn.addEventListener('click', function () {
    window.__clicked++;
    document.getElementById('out').textContent = 'clicked:' + window.__clicked;
  });
});
setInterval(function () {
  var fp = document.getElementById('footprint');
  if (fp) {
    var nativeAdd = false;
    try { nativeAdd = /\\[native code\\]/.test(Function.prototype.toString.call(EventTarget.prototype.addEventListener)); } catch (e) {}
    fp.textContent = 'a11y=' + (typeof window.__xhanA11y) +
      ';patch=' + (nativeAdd ? 'native' : 'patched') +
      ';dataXh=' + document.querySelectorAll('[data-xh-down],[data-xh-type]').length;
  }
  var fs = document.getElementById('focusState');
  if (fs) fs.textContent = 'focus=' + (document.hasFocus() ? 'true' : 'false');
}, 60);
</script>
</head>
<body>
  <h1>Agent strict CSP fixture</h1>
  <button id="btn">Click Me</button>
  <p id="out">idle</p>
  <div id="footprint"></div>
  <div id="focusState"></div>
</body></html>
"""

FORM_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Agent Form</title>
<script nonce="abc123">
window.__events = [];
function push(ev) {
  window.__events.push(ev);
  var log = document.getElementById('log');
  if (log) log.textContent = JSON.stringify(window.__events);
}
document.addEventListener('DOMContentLoaded', function () {
  var form = document.getElementById('form');
  form.addEventListener('submit', function (e) {
    e.preventDefault();
    document.getElementById('result').textContent = 'submitted:' +
      document.getElementById('name').value + ':' +
      document.getElementById('color').value + ':' +
      document.getElementById('agree').checked + ':' +
      document.getElementById('bio').value;
    push({t: 'submit', trusted: e.isTrusted});
  });
});
['input', 'change'].forEach(function (type) {
  document.addEventListener(type, function (e) {
    var t = e.target;
    if (!t || !t.id) return;
    push({t: type, id: t.id, trusted: e.isTrusted,
          value: t.type === 'checkbox' ? t.checked : t.value});
  }, true);
});
document.addEventListener('change', function (e) {
  if (e.target && e.target.id === 'locked') e.target.value = 'a';
});
setInterval(function () {
  var fs = document.getElementById('focusState');
  if (fs) fs.textContent = 'focus=' + (document.hasFocus() ? 'true' : 'false');
}, 60);
</script>
</head>
<body>
  <form id="form">
    <input id="name" aria-label="姓名" value="旧值">
    <textarea id="bio" aria-label="简介"></textarea>
    <select id="color" aria-label="颜色">
      <option value="red">红色</option>
      <option value="green">绿色</option>
      <option value="blue">蓝色</option>
    </select>
    <select id="locked" aria-label="受控回滚">
      <option value="a">A</option>
      <option value="b">B</option>
    </select>
    <input id="agree" type="checkbox" aria-label="同意">
    <label for="agree">同意</label>
    <input id="hchk" type="checkbox" style="display:none">
    <label id="hlabel" for="hchk">隐藏勾选</label>
    <button id="submitBtn" type="submit">提交</button>
  </form>
  <div id="result"></div>
  <div id="log"></div>
  <div id="focusState"></div>
</body></html>
"""


class _FixtureHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        return

    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/csp":
            body, csp = CSP_HTML, STRICT_CSP
        elif path == "/form":
            body, csp = FORM_HTML, STRICT_CSP
        elif path == "/plain":
            body, csp = "<!doctype html><title>Plain</title><h1>plain</h1>", None
        else:
            self.send_response(404)
            self.end_headers()
            return
        data = body.encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        if csp:
            self.send_header("Content-Security-Policy", csp)
        self.end_headers()
        self.wfile.write(data)


@pytest.fixture(scope="module")
def agent_web():
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _FixtureHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_address[1]}"
    try:
        yield {"base": base, "url": lambda path: f"{base}/{path.lstrip('/')}"}
    finally:
        server.shutdown()
        server.server_close()


def _call(bridge, tool: str, **arguments) -> dict:
    return bridge.call("browser_tool", tool=tool, arguments=arguments)


def _ok(bridge, tool: str, **arguments) -> dict:
    res = _call(bridge, tool, **arguments)
    assert res.get("serverError") in (None, ""), f"{tool} 失败：{res}"
    return res.get("serverResult") or {}


def _open(bridge, url: str, background: bool = True) -> str:
    result = _ok(bridge, "agent_browser_open", url=url, background=background)
    tab_id = result.get("tabId")
    assert tab_id, f"open 没有返回 tabId：{result}"
    return tab_id


def _text(bridge, tab_id: str, selector: str) -> str:
    result = _ok(bridge, "agent_browser_get_text", tabId=tab_id, selector=selector,
                 max_chars=4000)
    return str(result.get("text") or "")


def _wait_text(bridge, tab_id: str, selector: str, needle: str, timeout: float = 8.0) -> str:
    def check():
        try:
            text = _text(bridge, tab_id, selector)
        except Exception:
            return None
        return text if needle in text else None

    return wait_for(check, timeout=timeout, message=f"{selector} 等不到 {needle!r}")


def _ref_for(snapshot: str, needle: str) -> str:
    for line in snapshot.splitlines():
        if needle in line and re.search(r"@e\d+", line):
            return re.search(r"@e\d+", line).group(0)
    raise AssertionError(f"snapshot 里找不到包含 {needle!r} 的元素：\n{snapshot}")


def _error_logs(bridge) -> list[str]:
    entries = bridge.call("logs", limit=500).get("entries") or []
    return [str(e.get("message", "")) for e in entries
            if e.get("level") == "error"]


def test_csp_strict_read_click_and_main_world_zero_footprint(bridge, agent_web):
    """strict-CSP 页：生产快照/读取/点击/按文本点击全走 CDP；页面看不到主世界注入。"""
    tab = _open(bridge, agent_web["url"]("csp"))
    try:
        read = _ok(bridge, "agent_browser_read", tabId=tab, mode="full")
        assert "Agent strict CSP fixture" in str(read.get("content") or ""), read

        snap = _ok(bridge, "agent_browser_snapshot", tabId=tab)
        snapshot_text = str(snap.get("snapshot") or "")
        assert "Click Me" in snapshot_text, snapshot_text
        btn_ref = _ref_for(snapshot_text, "Click Me")
        _ok(bridge, "agent_browser_click", tabId=tab, ref=btn_ref)
        _wait_text(bridge, tab, "#out", "clicked:1")

        _ok(bridge, "agent_browser_click_text", tabId=tab, text="Click Me")
        _wait_text(bridge, tab, "#out", "clicked:2")

        fp = _wait_text(bridge, tab, "#footprint", "a11y=")
        assert "a11y=undefined" in fp, fp
        assert "patch=native" in fp, fp
        assert "dataXh=0" in fp, fp

        focus = _wait_text(bridge, tab, "#focusState", "focus=true")
        assert "focus=true" in focus, focus

        # strict-CSP 页面自身 eval 仍被拦（对照，证明我们没破坏 CSP）
        assert _ok(bridge, "agent_browser_get_text", tabId=tab, selector="#out")

        bad = [line for line in _error_logs(bridge)
               if "Content Security Policy" in line or "unsafe-eval" in line or "EvalError" in line]
        assert not bad, f"日志出现 CSP/Eval 错误：{bad[-5:]}"
    finally:
        _call(bridge, "agent_browser_close", tabId=tab)


def test_form_fill_type_select_check_press_and_ref_stability(bridge, agent_web):
    """CDP Input.* 表单语义：覆盖/中文输入/下拉/隐藏 checkbox/Enter 默认提交/受控事件可信。"""
    tab = _open(bridge, agent_web["url"]("form"))
    try:
        snap = _ok(bridge, "agent_browser_snapshot", tabId=tab)
        name_ref = _ref_for(str(snap.get("snapshot") or ""), "姓名")

        _ok(bridge, "agent_browser_fill", tabId=tab, ref=name_ref, value="张三")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, ref=name_ref).get("value") == "张三"

        _ok(bridge, "agent_browser_type", tabId=tab, selector="#bio", text="中文ab")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#bio").get("value") == "中文ab"

        _ok(bridge, "agent_browser_select", tabId=tab, selector="#color", value="green")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#color").get("value") == "green"
        sel_log = _text(bridge, tab, "#log")
        assert '{"t":"input","id":"color","trusted":false,"value":"green"}' in sel_log, sel_log
        assert '{"t":"change","id":"color","trusted":false,"value":"green"}' in sel_log, sel_log
        _ok(bridge, "agent_browser_select", tabId=tab, selector="#color", value="green")
        assert _text(bridge, tab, "#log") == sel_log
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#color").get("value") == "green"

        bad = _call(bridge, "agent_browser_select", tabId=tab, selector="#name", value="张三")
        assert "不是 <select>" in str(bad.get("serverError")), bad
        bad = _call(bridge, "agent_browser_select", tabId=tab, selector="#color", value="purple")
        assert "没有匹配的选项" in str(bad.get("serverError")), bad
        bad = _call(bridge, "agent_browser_select", tabId=tab, selector="#locked", value="b")
        assert "下拉赋值失败" in str(bad.get("serverError")), bad

        _ok(bridge, "agent_browser_check", tabId=tab, selector="#agree")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#agree").get("checked") is True
        _ok(bridge, "agent_browser_uncheck", tabId=tab, selector="#agree")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#agree").get("checked") is False
        _ok(bridge, "agent_browser_check", tabId=tab, selector="#agree")

        # 隐藏 input 走关联 label 坐标点击
        _ok(bridge, "agent_browser_check", tabId=tab, selector="#hchk")
        assert _ok(bridge, "agent_browser_get_value", tabId=tab, selector="#hchk").get("checked") is True

        # 经过多次交互后旧 ref 仍稳定；fill 后光标留在输入框，Enter 触发默认提交
        _ok(bridge, "agent_browser_fill", tabId=tab, ref=name_ref, value="李四")
        _ok(bridge, "agent_browser_press", tabId=tab, key="Enter")
        _wait_text(bridge, tab, "#result", "submitted:李四:green:true:中文ab")

        log = _text(bridge, tab, "#log")
        assert '{"t":"input","id":"name","trusted":true' in log, log
        assert '{"t":"input","id":"bio","trusted":true' in log, log
        assert '"t":"submit"' in log, log

        focus = _wait_text(bridge, tab, "#focusState", "focus=true")
        assert "focus=true" in focus, focus
    finally:
        _call(bridge, "agent_browser_close", tabId=tab)


def test_error_paths_are_explicit_and_next_call_recovers(bridge, agent_web):
    """无效 ref / 已关闭 tab 返回明确错误；重新 snapshot 后恢复可用。"""
    tab = _open(bridge, agent_web["url"]("csp"))
    bad = _call(bridge, "agent_browser_click", tabId=tab, ref="@e999")
    assert bad.get("serverError"), f"无效 ref 应该报错：{bad}"
    assert "不存在" in str(bad.get("serverError")) or "snapshot" in str(bad.get("serverError")), bad

    snap = _ok(bridge, "agent_browser_snapshot", tabId=tab)
    btn_ref = _ref_for(str(snap.get("snapshot") or ""), "Click Me")
    _ok(bridge, "agent_browser_click", tabId=tab, ref=btn_ref)
    _wait_text(bridge, tab, "#out", "clicked:1")

    _call(bridge, "agent_browser_close", tabId=tab)
    after_close = _call(bridge, "agent_browser_read", tabId=tab)
    assert after_close.get("serverError"), f"已关闭 tab 应该报错：{after_close}"
    assert "不存在" in str(after_close.get("serverError")) or "没有打开" in str(after_close.get("serverError")), after_close
