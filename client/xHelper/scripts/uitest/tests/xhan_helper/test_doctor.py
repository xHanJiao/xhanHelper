"""doctor 的纯逻辑：进程解析、bundle 归属、冲突判定。"""

from __future__ import annotations

import pytest
from uitest.targets.xhan_helper.doctor import (
    APP_BUNDLE,
    DEV_BUNDLE,
    Entry,
    arg_slug,
    classify_bundle,
    entry_problem,
    parse_processes,
    review,
)


pytestmark = pytest.mark.no_app

PS = """\
  20719 /Applications/xhanHelper.app/Contents/MacOS/xhanHelper
  84016 /Users/me/Library/Developer/Xcode/DerivedData/xHelper-abc/Build/Products/Debug/xhanHelper.app/Contents/MacOS/xhanHelper --test-instance uitest-probe
  84017 /Users/me/Library/Developer/Xcode/DerivedData/xHelper-abc/Build/Products/Debug/xhanHelper.app/Contents/Frameworks/xhanHelper Helper.app/Contents/MacOS/xhanHelper Helper --type=gpu
  90001 /Users/me/My Apps/xhanHelper.app/Contents/MacOS/xhanHelper --test-instance=uitest-b
  1 /sbin/launchd
"""


def _entry(pid, bundle, role, slug, args_slug_value="", problem=""):
    return Entry(
        pid=pid, app="", bundle_id=bundle, role=role, slug=slug,
        data_root="", bridge_port=None, frontmost=False,
        args_slug=args_slug_value, problem=problem,
    )


def test_parse_processes_skips_helpers_and_keeps_paths_with_spaces():
    """ps 解析：跳过 CEF Helper，路径含空格也能认出 App。"""
    parsed = parse_processes(PS)
    assert [item["pid"] for item in parsed] == [20719, 84016, 90001]
    assert parsed[2]["app"] == "/Users/me/My Apps/xhanHelper.app"
    assert arg_slug(parsed[1]["args"]) == "uitest-probe"
    assert arg_slug(parsed[2]["args"]) == "uitest-b"
    assert arg_slug(parsed[0]["args"]) == ""


def test_classify_bundles():
    """bundle id → prod / dev / uitest:<slug> / other。"""
    assert classify_bundle(APP_BUNDLE) == ("prod", "")
    assert classify_bundle(DEV_BUNDLE) == ("dev", "")
    assert classify_bundle(f"{DEV_BUNDLE}.uitest-probe") == ("uitest", "uitest-probe")
    assert classify_bundle("com.apple.Safari") == ("other", "")


def test_entry_problem_only_flags_mismatch():
    """slug 与 --test-instance 对不上才算归属问题。"""
    assert entry_problem("prod", "", "") == ""
    assert entry_problem("uitest", "a", "a") == ""
    assert "不一致" in entry_problem("uitest", "a", "b")
    assert "缺 --test-instance" in entry_problem("uitest", "a", "")
    assert "非测试" in entry_problem("dev", "", "a")


def test_review_flags_duplicate_and_mismatch():
    """同一 bundle 双开、slug 不一致都要报出来。"""
    entries = [
        _entry(1, APP_BUNDLE, "prod", ""),
        _entry(2, APP_BUNDLE, "prod", ""),
        _entry(3, f"{DEV_BUNDLE}.a", "uitest", "a", "b", "bundle 不一致"),
    ]
    problems = review(entries, None, set(), [])
    text = "\n".join(problems)
    assert "双开" in text
    assert "pid 3" in text and "不一致" in text


def test_review_flags_override_residue_only_without_live_slug():
    """override 残留只在没有同 slug 实例时报警。"""
    text = "// UITEST-MANAGED: build_instance.sh slug=old\nXHAN_BUNDLE_SUFFIX = .old\n"
    problems = review([], text, set(), [])
    assert any("残留" in problem and "old" in problem for problem in problems)

    problems = review([], text, {"old"}, [])
    assert not any("残留" in problem for problem in problems)


def test_review_ignores_historical_instances_but_flags_wrong_owner():
    """历史实例清单换 pid 不算问题，清单与 pid 身份不符才是。"""
    entries = [_entry(7, f"{DEV_BUNDLE}.live", "uitest", "live")]
    problems = review(entries, None, {"live"}, [{"slug": "live", "pid": 999}])
    assert not problems  # 历史清单换 pid 是常态

    problems = review(entries, None, {"live"}, [{"slug": "other", "pid": 7}])
    assert any("实际是" in problem for problem in problems)
