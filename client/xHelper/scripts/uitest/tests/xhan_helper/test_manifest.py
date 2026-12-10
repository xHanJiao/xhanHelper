"""用例清单完整性：防止有人删/改名测试后，门还是「全绿」。

- 用例集合与 `targets/xhan_helper/baseline/suite.json` 对账（只在 `--regress`）；
- `CASES.md` 与测试源码同步、每条用例有中文说明（默认档就跑，成本很低）。

过滤运行（-k/-m）时跳过清单对账，否则清单和选中集天然不一致。
"""

from __future__ import annotations

import json
import os
from pathlib import Path

import pytest

from uitest.drivers.catalog import collect, render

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

    got = {item.nodeid for item in request.session.items}
    missing = sorted(EXPECTED - got)
    extra = sorted(got - EXPECTED)
    assert not missing and not extra, (
        "用例清单变了：\n"
        f"少了：{missing}\n"
        f"多了：{extra}\n"
        "确认是预期变更后更新 targets/xhan_helper/baseline/suite.json"
    )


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
