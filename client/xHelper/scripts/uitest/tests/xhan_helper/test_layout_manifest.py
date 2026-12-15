"""布局 bug 样例清单：防止「修过但没样例」和「样例悄悄消失」。

只在 `--regress` 检查（`XHAN_UITEST_FULL=1`）；过滤运行（-k/-m）跳过，
否则清单和选中集天然不一致。协调器分片时由开跑前预检覆盖。

清单 = `targets/xhan_helper/baseline/layout-bugs.json`；bug 文档里打 `<!-- layout -->` 标记的必须登记。
"""

from __future__ import annotations

import os
from pathlib import Path

import pytest

from uitest.drivers import inventory

UITEST_DIR = Path(__file__).resolve().parents[2]
BASELINE = UITEST_DIR / "targets/xhan_helper/baseline"
REPO = UITEST_DIR.parents[3]


@pytest.mark.regress
def test_layout_bug_samples(request):
    """布局 bug 样例清单：automated 样例必须被收集，标记文档必须登记。"""
    if os.environ.get("XHAN_UITEST_FULL") != "1":
        pytest.skip("只在 --regress 检查")
    if request.config.option.keyword or request.config.option.markexpr:
        pytest.skip("过滤运行不检查清单完整性")
    if os.environ.get("XHAN_UITEST_SHARDED") == "1":
        pytest.skip("协调器分片运行：清单已由开跑前预检覆盖")

    problem = inventory.layout_problems(
        REPO, [item.nodeid for item in request.session.items], BASELINE / "layout-bugs.json"
    )
    assert not problem, problem
