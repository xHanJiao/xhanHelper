"""从测试源码生成人话目录（CASES.md）。

说明取自测试函数 docstring 的第一行；用例按文件分组。生成结果由
`tests/xhan_helper/test_manifest.py` 校验，改说明必须同步重新生成。
"""

from __future__ import annotations

import argparse
import ast
import sys
from dataclasses import dataclass
from pathlib import Path

GROUP_TITLES = {
    "test_agent_journeys.py": "工具链路旅程",
    "test_browser_bridge.py": "浏览器 / 测试桥",
    "test_build_cache.py": "构建缓存",
    "test_catalog.py": "用例目录自身",
    "test_clean.py": "磁盘清理与分支预算",
    "test_contracts.py": "契约基线",
    "test_coordinator.py": "并行门自身",
    "test_deep_probe.py": "深度探针",
    "test_doctor.py": "实例诊断",
    "test_queue_store.py": "设备队列存储",
    "test_resource_guard.py": "资源保护与准入",
    "test_uitestd.py": "设备队列 CLI/daemon",
    "test_images.py": "图片库",
    "test_fork_rewind.py": "分叉与回退",
    "test_input_bar.py": "输入栏",
    "test_override_state.py": "构建残留",
    "test_journeys.py": "聊天旅程",
    "test_layout.py": "布局几何",
    "test_layout_manifest.py": "布局样例清单",
    "test_manifest.py": "用例清单",
    "test_native_ui.py": "原生 UI",
    "test_ownership.py": "实例归属",
    "test_panels.py": "右栏面板",
    "test_protocol.py": "桥协议",
    "test_state.py": "状态基线",
    "test_surfaces.py": "原生面板",
    "test_ui_contracts.py": "UI 契约",
    "test_window_chrome.py": "窗口 chrome",
}

PREAMBLE = """## 怎么跑

所有 UI 门统一提交设备队列（不要绕过队列直接跑 UI 门）：

- 开发完工作区先跑新增用例：`client/xHelper/scripts/uitest/uitestd submit --worktree . --new --wait`
  （自动只选相对 `main` 新增的 nodeid；改已有测试要显式列条目）
- 指定一两条：`client/xHelper/scripts/uitest/uitestd submit --worktree . --only tests/xhan_helper/test_x.py::test_name --wait`（`--only` 可重复）
- 日常快档（≤5 分钟，不碰鼠标/前台）：`client/xHelper/scripts/uitest/uitestd submit --worktree . --fast --wait`
- 其它档位同形：`--safe` / `--intrusive`（独占键鼠）/ `--deep`（夜间补差）/ `--regress`（完整回归）/ `--auto`（睡前）
- 新 worktree 缺 `server/.env` 先从主 worktree 复制一份（已 gitignore；至少含 `LLM_API_KEY` / `EMBEDDING_API_KEY`），否则自起后端报 `llm.api_key is required`
- 跑中要中止：`client/xHelper/scripts/uitest/uitestd stop`（取消当前运行中的 job，不用查 id）。
- 标 `intrusive` 的用例会独占物理鼠标/键盘；测试不会检测用户活动或自动暂停，要停就显式执行 `uitestd stop`。
"""


RUN_MARKERS = {"regress", "intrusive", "ship", "no_app"}


@dataclass(frozen=True)
class Case:
    file: str
    name: str
    title: str
    markers: tuple[str, ...]
    intrusive_reason: str = ""


def _markers_in(node: ast.AST) -> list[str]:
    """从 `pytest.mark.X` / `pytest.mark.X(...)` / 列表里取运行标记名。"""
    found: list[str] = []
    if isinstance(node, ast.Call):
        found += _markers_in(node.func)
    elif isinstance(node, (ast.List, ast.Tuple)):
        for item in node.elts:
            found += _markers_in(item)
    elif isinstance(node, ast.Attribute):
        owner = node.value
        if (
            isinstance(owner, ast.Attribute)
            and isinstance(owner.value, ast.Name)
            and owner.value.id == "pytest"
            and owner.attr == "mark"
            and node.attr in RUN_MARKERS
        ):
            found.append(node.attr)
    return found


def _module_markers(tree: ast.Module) -> list[str]:
    found: list[str] = []
    for node in tree.body:
        if (
            isinstance(node, ast.Assign)
            and any(isinstance(t, ast.Name) and t.id == "pytestmark" for t in node.targets)
        ):
            found += _markers_in(node.value)
    return found


def _markers(node: ast.FunctionDef, module: list[str]) -> tuple[str, ...]:
    found = list(module)
    for decorator in node.decorator_list:
        found += _markers_in(decorator)
    return tuple(dict.fromkeys(found))


def _intrusive_reason(node: ast.FunctionDef) -> str:
    """`@pytest.mark.intrusive("safe 为什么测不了")` 的第一个字符串参数；没有返回空串。"""
    for decorator in node.decorator_list:
        reason = _reason_from_marker(decorator)
        if reason is not None:
            return reason
    return ""


def _reason_from_marker(expr: ast.AST) -> str | None:
    """marker 表达式是 `pytest.mark.intrusive(...)` 时返回理由（可为空串），否则 None。"""
    if isinstance(expr, (ast.List, ast.Tuple)):
        for item in expr.elts:
            reason = _reason_from_marker(item)
            if reason is not None:
                return reason
        return None
    if not (isinstance(expr, ast.Call) and isinstance(expr.func, ast.Attribute)):
        return None
    owner = expr.func.value
    if not (
        isinstance(owner, ast.Attribute)
        and isinstance(owner.value, ast.Name)
        and owner.value.id == "pytest"
        and owner.attr == "mark"
        and expr.func.attr == "intrusive"
    ):
        return None
    if expr.args and isinstance(expr.args[0], ast.Constant):
        value = expr.args[0].value
        return value.strip() if isinstance(value, str) else ""
    return ""


def _module_intrusive_reason(tree: ast.Module) -> str:
    """模块级 `pytestmark` 里的 intrusive 理由（没有则空串）。"""
    for node in tree.body:
        if (
            isinstance(node, ast.Assign)
            and any(isinstance(t, ast.Name) and t.id == "pytestmark" for t in node.targets)
        ):
            return _reason_from_marker(node.value) or ""
    return ""


def collect(tests_dir: str | Path) -> list[Case]:
    tests_dir = Path(tests_dir)
    cases: list[Case] = []
    for path in sorted(tests_dir.rglob("test_*.py")):
        tree = ast.parse(path.read_text(encoding="utf-8"))
        module_markers = _module_markers(tree)
        module_reason = _module_intrusive_reason(tree)
        for node in tree.body:
            if not isinstance(node, ast.FunctionDef) or not node.name.startswith("test_"):
                continue
            doc = (ast.get_docstring(node) or "").strip().splitlines()
            markers = _markers(node, module_markers)
            cases.append(
                Case(
                    file=path.relative_to(tests_dir).as_posix(),
                    name=node.name,
                    title=doc[0].strip() if doc else "",
                    markers=markers,
                    intrusive_reason=(
                        _intrusive_reason(node) or module_reason
                        if "intrusive" in markers
                        else ""
                    ),
                )
            )
    return cases


def _cell(text: str) -> str:
    return text.replace("|", "\\|").replace("\n", " ").strip()


def render(cases: list[Case], title: str = "UI 用例目录") -> str:
    lines = [
        f"# {title}",
        "",
        "> 本文件由 `python3 -m uitest.drivers.catalog --write` 从测试源码生成；",
        "> 说明取自测试函数的 docstring 第一行。改说明请改 docstring 再重新生成，",
        "> `test_manifest.py` 会校验本文件是否最新。",
        "",
        PREAMBLE,
    ]
    current = None
    for case in cases:
        if case.file != current:
            current = case.file
            heading = GROUP_TITLES.get(Path(case.file).name, Path(case.file).stem)
            lines += [
                "",
                f"## {heading}（`{case.file}`）",
                "",
                "| 用例 | 验证什么 | 标记 | 侵入理由（safe 为什么测不了） |",
                "|---|---|---|---|",
            ]
        markers = "、".join(f"`{m}`" for m in case.markers) or "—"
        reason = _cell(case.intrusive_reason) if "intrusive" in case.markers else "—"
        lines.append(
            f"| `{case.name}` | {_cell(case.title) or '（缺说明）'} | {markers} | {reason or '**缺理由**'} |"
        )
    return "\n".join(lines).rstrip() + "\n"


def problems(tests_dir: str | Path, out: str | Path) -> str | None:
    """CASES.md 漂移、缺 docstring 说明或缺侵入理由：返回人能直接读的失败原因。"""
    cases = collect(tests_dir)
    missing = sorted(case.name for case in cases if not case.title)
    if missing:
        return f"这些用例缺 docstring 说明：{missing}"
    no_reason = sorted(
        case.name for case in cases if "intrusive" in case.markers and not case.intrusive_reason
    )
    if no_reason:
        return (
            "这些侵入用例没写理由（@pytest.mark.intrusive(\"safe 为什么测不了\")）："
            f"{no_reason}"
        )
    expected = render(cases)
    path = Path(out)
    actual = path.read_text(encoding="utf-8") if path.is_file() else ""
    if actual != expected:
        return (
            f"{path} 不是最新；在 client/xHelper/scripts 下运行：\n"
            "  python3 -m uitest.drivers.catalog --write"
        )
    return None


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--tests", default=str(Path(__file__).resolve().parents[1] / "tests/xhan_helper"))
    parser.add_argument("--out", default=str(Path(__file__).resolve().parents[1] / "CASES.md"))
    parser.add_argument("--title", default="UI 用例目录")
    parser.add_argument("--write", action="store_true", help="写回文件（默认打印到 stdout）")
    parser.add_argument("--check", action="store_true", help="写回前确认内容没变")
    args = parser.parse_args()

    text = render(collect(args.tests), args.title)
    if args.check:
        problem = problems(args.tests, args.out)
        if problem:
            print(f"error: {problem}", file=sys.stderr)
            return 1
        return 0
    if not args.write:
        print(text, end="")
        return 0
    Path(args.out).write_text(text, encoding="utf-8")
    print(f"已写入 {args.out}（{len(collect(args.tests))} 条用例）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
