"""实例归属自检：桥/主窗必须属于 instance.json 的 pid、bundle、slug。"""

from __future__ import annotations

from uitest.drivers.native import ownership_errors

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
