"""布局 bug 样例清单：防止「修过但没样例」和「样例悄悄消失」。

只在 `--regress` 检查（`XHAN_UITEST_FULL=1`）；过滤运行（-k/-m）跳过，
否则清单和选中集天然不一致。

清单 = `targets/xhan_helper/baseline/layout-bugs.json`；bug 文档里打 `<!-- layout -->` 标记的必须登记。
"""

from __future__ import annotations

import json
import os
from pathlib import Path

import pytest

UITEST_DIR = Path(__file__).resolve().parents[2]
BASELINE = UITEST_DIR / "targets/xhan_helper/baseline"
REPO = UITEST_DIR.parents[3]
REGISTRY = json.loads((BASELINE / "layout-bugs.json").read_text())
TAG = "<!-- layout -->"


def _nodeid_matches(sample: str, nodeids: set[str]) -> bool:
    if sample in nodeids:
        return True
    return any(node.startswith(sample + "[") for node in nodeids)


@pytest.mark.regress
def test_layout_bug_samples(request):
    """布局 bug 样例清单：automated 样例必须被收集，标记文档必须登记。"""
    if os.environ.get("XHAN_UITEST_FULL") != "1":
        pytest.skip("只在 --regress 检查")
    if request.config.option.keyword or request.config.option.markexpr:
        pytest.skip("过滤运行不检查清单完整性")

    nodeids = {item.nodeid for item in request.session.items}
    errors: list[str] = []
    tagged: set[str] = set()

    for doc in (REPO / "docs/bugs").rglob("*.md"):
        try:
            if TAG in doc.read_text():
                tagged.add(str(doc.relative_to(REPO)))
        except OSError as exc:
            errors.append(f"读不了文档 {doc}：{exc}")

    for doc, entry in sorted(REGISTRY.items()):
        doc_path = REPO / doc
        status = entry.get("status", "")
        sample = entry.get("sample", "")
        note = entry.get("note", "")
        if not doc_path.is_file():
            errors.append(f"{doc}：文档不存在")
            continue
        if not status:
            errors.append(f"{doc}：缺 status")
            continue
        if status == "automated":
            if not sample:
                errors.append(f"{doc}：automated 缺 sample")
            elif not _nodeid_matches(sample, nodeids):
                errors.append(f"{doc}：样例没被收集：{sample}")
        elif status == "script":
            if not sample:
                errors.append(f"{doc}：script 缺 sample")
            elif not (REPO / sample).is_file():
                errors.append(f"{doc}：脚本不存在：{sample}")
        elif not note:
            errors.append(f"{doc}：{status} 必须写 note（为什么不用自动化 / 归哪条 track）")
        if doc in tagged and "回归样例" not in doc_path.read_text():
            errors.append(f"{doc}：打了 layout 标记但没写「回归样例：」行")

    for doc in sorted(tagged - set(REGISTRY)):
        errors.append(f"{doc}：打了 layout 标记但没进 targets/xhan_helper/baseline/layout-bugs.json")

    planned = sorted(doc for doc, entry in REGISTRY.items() if entry.get("status") == "planned")
    if planned:
        print(f"\n布局样例待落（planned）：{len(planned)} 条")
        for doc in planned:
            print(f"  - {doc}")

    assert not errors, "布局 bug 样例清单有问题：\n" + "\n".join(f"- {e}" for e in errors)
