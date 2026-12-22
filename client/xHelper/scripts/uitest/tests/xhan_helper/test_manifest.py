"""用例清单完整性：防止有人删/改名测试后，门还是「全绿」。

- 用例集合与 `targets/xhan_helper/baseline/suite.json` 对账（只在 `--regress`）；
- `CASES.md` 与测试源码同步、每条用例有中文说明（默认档就跑，成本很低）。

过滤运行（-k/-m）时跳过清单对账，否则清单和选中集天然不一致。
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from uitest.drivers import inventory
from uitest.drivers.catalog import collect, render


pytestmark = pytest.mark.no_app

UITEST_DIR = Path(__file__).resolve().parents[2]
TESTS_DIR = Path(__file__).resolve().parent
BASELINE = UITEST_DIR / "targets/xhan_helper/baseline"
CASES = UITEST_DIR / "CASES.md"
EXPECTED = set(json.loads((BASELINE / "suite.json").read_text()))


@pytest.mark.regress
def test_suite_inventory(request):
    """收集到的用例集合必须与 baseline/suite.json 完全一致。"""
    if os.environ.get("XHAN_UITEST_FULL") != "1":
        pytest.skip("只在 --regress 检查")
    if request.config.option.keyword or request.config.option.markexpr:
        pytest.skip("过滤运行不检查清单完整性")
    if os.environ.get("XHAN_UITEST_SHARDED") == "1":
        pytest.skip("协调器分片运行：清单已由开跑前预检覆盖")

    problem = inventory.suite_problems(
        [item.nodeid for item in request.session.items], sorted(EXPECTED)
    )
    assert not problem, problem


def test_case_catalog_is_current():
    """每条用例都有中文说明，CASES.md 与源码生成结果一致。"""
    cases = collect(TESTS_DIR)
    missing = sorted(case.name for case in cases if not case.title)
    assert not missing, f"这些用例缺 docstring 说明：{missing}"

    expected = render(cases)
    actual = CASES.read_text(encoding="utf-8") if CASES.is_file() else ""
    assert actual == expected, (
        "CASES.md 与测试源码不同步；在 client/xHelper/scripts 下运行：\n"
        "  python3 -m uitest.drivers.catalog --write\n"
        f"（当前 {len(cases)} 条用例）"
    )


NO_APP_FORBIDDEN_FIXTURES = frozenset({"bridge", "native", "open_panel", "open_home"})


def no_app_fixture_offenders(usage: dict[str, list[str]]) -> dict[str, list[str]]:
    """只检查带 no_app 标记的 nodeid：fixture 闭包不能含需要 App 的夹具。"""
    return {
        nodeid: sorted(NO_APP_FORBIDDEN_FIXTURES & set(fixtures))
        for nodeid, fixtures in usage.items()
        if NO_APP_FORBIDDEN_FIXTURES & set(fixtures)
    }


def _collect_no_app_fixture_closure() -> dict[str, list[str]]:
    """子进程收集全部用例，返回 no_app 标记 nodeid 的完整 fixture 闭包（含 autouse）。"""
    script = (
        "import json, sys, pytest\n"
        "class Collector:\n"
        "    def pytest_collection_modifyitems(self, session, config, items):\n"
        "        data = {item.nodeid: sorted(item.fixturenames) for item in items\n"
        "                if item.get_closest_marker('no_app')}\n"
        "        print('NOAPP_CLOSURE=' + json.dumps(data, ensure_ascii=False))\n"
        "pytest.main(['tests/xhan_helper', '--collect-only', '-q',\n"
        "             '-p', 'no:cacheprovider'], plugins=[Collector()])\n"
    )
    env = {**os.environ, "PYTHONPATH": str(UITEST_DIR.parent)}
    proc = subprocess.run(
        [sys.executable, "-c", script], cwd=UITEST_DIR, env=env,
        capture_output=True, text=True, timeout=60,
    )
    assert proc.returncode == 0, proc.stdout + proc.stderr
    line = next(
        (line for line in proc.stdout.splitlines() if line.startswith("NOAPP_CLOSURE=")),
        None,
    )
    assert line is not None, proc.stdout + proc.stderr
    return json.loads(line.split("=", 1)[1])


def test_no_app_files_have_no_bridge_fixture():
    """带 no_app 标记的用例（按 nodeid，不按模块）闭包不含 bridge/native/open_panel/open_home。"""
    usage = _collect_no_app_fixture_closure()
    assert usage, "没有收集到任何 no_app 用例"
    # test_session 模块里的 UI 用例仍用 bridge，但不在 no_app 集合里；同一模块的 API 用例才是 no_app。
    private_api = ("tests/xhan_helper/test_session.py::"
                   "test_private_image_not_exposed_by_public_url")
    panel_ui = "tests/xhan_helper/test_session.py::test_panel_error_keeps_draft_and_retry"
    assert private_api in usage and "bridge" not in usage[private_api]
    assert panel_ui not in usage
    assert no_app_fixture_offenders(usage) == {}

    # 反例：no_app 用例请求 bridge 必须被护栏抓住。
    assert no_app_fixture_offenders({"tests/x.py::test_bad": ["bridge", "request"]}) == {
        "tests/x.py::test_bad": ["bridge"],
    }


def test_driver_layer_has_no_target_constants():
    """drivers/protocol 不出现 App 标识与固定路径（target 注入边界）。

    只扫身份/路径类常量；平台级菜单/控件文案与 AX identifier 允许留在 drivers，
    见 design.md §4.4「已知例外」。
    """
    hits: list[str] = []
    for folder in (UITEST_DIR / "drivers", UITEST_DIR / "protocol"):
        for path in sorted(folder.rglob("*")):
            if path.suffix not in {".py", ".swift"}:
                continue
            text = path.read_text(encoding="utf-8")
            for token in ("xhanHelper", "xhanx.cn", "Application Support", "8080"):
                if token in text:
                    hits.append(f"{path.relative_to(UITEST_DIR)}：{token}")
    assert not hits, (
        "drivers/protocol 混入了 App 特征（应由 targets 注入）：\n" + "\n".join(hits)
    )
