"""实例归属自检：桥/主窗必须属于 instance.json 的 pid、bundle、slug。"""

from __future__ import annotations

import ast
from pathlib import Path

import pytest

from uitest.drivers.native import NativeDriver, NativeError, ownership_errors, pick_windows


pytestmark = pytest.mark.no_app

UITEST_DIR = Path(__file__).resolve().parents[2]

INSTANCE = {
    "pid": 42,
    "bundle_id": "xhanx.cn.xHelperMac.dev.uitest-probe",
    "slug": "uitest-probe",
}
STATE = {
    "pid": 42,
    "bundle_id": "xhanx.cn.xHelperMac.dev.uitest-probe",
    "test_instance": "uitest-probe",
}


def _driver(pid: int = 11041) -> NativeDriver:
    return NativeDriver({**INSTANCE, "pid": pid}, None)


def test_pick_windows_keeps_only_instance_pid():
    """同名 dev/prod App 同时在跑时，只留本实例 pid 的窗口。"""
    data = [
        {"id": "w-user", "pid": 27395, "title": "xhanHelper"},
        {"id": "w-test", "pid": 11041, "title": "xhanHelper [uitest:uitest-probe]"},
    ]
    assert [w["id"] for w in pick_windows(data, 11041)] == ["w-test"]


def test_windows_use_full_list_and_pid(monkeypatch):
    """窗口清单永远走全量 list-windows，再按 pid 收窄，不再传 --app。"""
    driver = _driver()
    calls = []

    def fake_agent(*args, timeout=60):
        calls.append(args)
        return {
            "ok": True,
            "data": [
                {"id": "w-user", "pid": 27395, "title": "xhanHelper"},
                {"id": "w-test", "pid": 11041, "title": "xhanHelper [uitest:uitest-probe]"},
            ],
        }

    monkeypatch.setattr(driver, "agent", fake_agent)
    assert [w["id"] for w in driver.windows()] == ["w-test"]
    assert calls == [("list-windows",)]


def test_main_window_prefers_area_over_width(monkeypatch):
    """1440×30 的菜单栏窗口比 1379×870 的主窗更宽，不能按宽度抢走 main。"""
    driver = _driver()
    windows = [
        {"id": "w-menubar", "pid": 11041, "bounds": {"width": 1440, "height": 30}},
        {"id": "w-main", "pid": 11041, "bounds": {"width": 1379, "height": 870}},
    ]
    monkeypatch.setattr(driver, "windows", lambda: windows)
    assert driver.main_window_id() == "w-main"


def test_main_windows_falls_back_to_offscreen(monkeypatch):
    """窗口在别的 Space（accessible=false）也要算主窗候选，交给 verify 拉回。"""
    driver = _driver()
    windows = [
        {"id": "w-small", "pid": 11041, "bounds": {"width": 1}, "accessible": False},
        {"id": "w-main", "pid": 11041, "bounds": {"width": 1379}, "accessible": False},
    ]
    monkeypatch.setattr(driver, "windows", lambda: windows)
    assert [w["id"] for w in driver.main_windows()] == ["w-main"]


@pytest.mark.parametrize("args", [
    # 拼出来，别让下面的全仓扫描把这条"故意违规"当成真调用。
    ("find", "--" + "app", "xhanHelper"),
    ("close-app", "xhanHelper"),
])
def test_agent_rejects_name_targeting(args):
    """driver 层直接拦住按应用名定位/关闭，避免同名实例串台。"""
    with pytest.raises(NativeError, match="--window-id|按 pid"):
        _driver().agent(*args)


def test_no_name_scoped_agent_calls():
    """drivers / 用例 / target 脚本里不允许再出现 agent-desktop 的 --app 参数。"""
    offenders = []
    paths = [
        *UITEST_DIR.glob("drivers/*.py"),
        *UITEST_DIR.glob("tests/xhan_helper/*.py"),
        *UITEST_DIR.glob("targets/*/*.py"),
    ]
    for path in paths:
        tree = ast.parse(path.read_text(encoding="utf-8"))
        for node in ast.walk(tree):
            if not isinstance(node, ast.Call):
                continue
            func = node.func
            name = func.attr if isinstance(func, ast.Attribute) else getattr(func, "id", "")
            # 只看真正投递给 agent-desktop 的调用；argparse / startswith 等不算。
            if name not in {"agent", "run_json", "_run_json", "run"}:
                continue
            for arg in node.args:
                for sub in ast.walk(arg):
                    if (isinstance(sub, ast.Constant) and isinstance(sub.value, str)
                            and (sub.value == "--app" or sub.value.startswith("--app="))):
                        offenders.append(f"{path.relative_to(UITEST_DIR)}:{node.lineno}")
    assert not offenders, "改用 pid / --window-id：" + "、".join(offenders)


def test_matching_identity_has_no_errors():
    """pid / bundle / slug 全一致时不报错。"""
    assert ownership_errors(INSTANCE, STATE) == []


def test_pid_mismatch_is_reported():
    """桥的 pid 与实例清单不一致要报错。"""
    state = {**STATE, "pid": 43}
    assert any("pid" in error for error in ownership_errors(INSTANCE, state))


def test_bundle_and_slug_mismatch_are_reported():
    """bundle id / slug 与实例清单不一致要报错。"""
    state = {**STATE, "bundle_id": "xhanx.cn.xHelperMac.dev.other"}
    assert any("bundle" in error for error in ownership_errors(INSTANCE, state))
    state = {**STATE, "test_instance": "other"}
    assert any("slug" in error for error in ownership_errors(INSTANCE, state))


def test_missing_pid_or_bridge_fields_is_reported():
    """清单缺 pid、桥缺身份字段都不能当通过。"""
    assert ownership_errors({}, STATE)
    assert ownership_errors(INSTANCE, {})
