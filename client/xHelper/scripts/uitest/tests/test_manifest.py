"""用例清单完整性：防止有人删/改名测试后，门还是「全绿」。

只在 `--regress` 检查（`XHAN_UITEST_FULL=1`）；过滤运行（-k/-m）跳过，
否则清单和选中集天然不一致。
"""

from __future__ import annotations

import json
import os
from pathlib import Path

import pytest

BASELINE = Path(__file__).resolve().parents[1] / "baseline"
EXPECTED = set(json.loads((BASELINE / "suite.json").read_text()))


@pytest.mark.regress
def test_suite_inventory(request):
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
        "确认是预期变更后更新 baseline/suite.json"
    )
