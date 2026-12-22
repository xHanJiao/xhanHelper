"""用例目录生成器：标题/标记/缺失说明与渲染格式。"""

from __future__ import annotations

import pytest
from pathlib import Path

from uitest.drivers.catalog import collect, problems, render


pytestmark = pytest.mark.no_app


def _write(path: Path, text: str) -> None:
    path.write_text(text, encoding="utf-8")


def test_collect_titles_and_markers(tmp_path: Path):
    """收集 docstring 首行与 pytest 标记；parametrize 不算运行标记。"""
    _write(
        tmp_path / "test_a.py",
        (
            "import pytest\n"
            "pytestmark = pytest.mark.intrusive\n"
            "@pytest.mark.regress\n"
            "@pytest.mark.parametrize('x', [1])\n"
            "def test_one(x):\n"
            '    """第一条说明 | 带竖线。"""\n'
            "def test_two():\n"
            "    pass\n"
        ),
    )
    _write(
        tmp_path / "test_b.py",
        'import pytest\n'
        '@pytest.mark.no_app\n'
        'def test_three():\n    """第三条。"""\n',
    )

    cases = collect(tmp_path)

    assert [case.name for case in cases] == ["test_one", "test_two", "test_three"]
    assert cases[0].title == "第一条说明 | 带竖线。"
    assert cases[0].markers == ("intrusive", "regress")
    assert cases[1].markers == ("intrusive",)
    assert cases[1].title == ""
    assert cases[2].file == "test_b.py"
    assert cases[2].markers == ("no_app",)


def test_missing_intrusive_reason_fails_check(tmp_path: Path):
    """侵入用例没写理由：清单预检直接失败（理由可写在函数上或模块 pytestmark 上）。"""
    _write(
        tmp_path / "test_a.py",
        (
            "import pytest\n"
            '@pytest.mark.intrusive("真实 Esc 关闭浮层")\n'
            "def test_ok():\n"
            '    """说明。"""\n'
            "@pytest.mark.intrusive\n"
            "def test_bad():\n"
            '    """说明。"""\n'
        ),
    )
    _write(
        tmp_path / "test_b.py",
        (
            "import pytest\n"
            'pytestmark = [pytest.mark.intrusive("⌘N 全局快捷键")]\n'
            "def test_module_level():\n"
            '    """说明。"""\n'
        ),
    )

    cases = {case.name: case for case in collect(tmp_path)}
    assert cases["test_ok"].intrusive_reason == "真实 Esc 关闭浮层"
    assert cases["test_module_level"].intrusive_reason == "⌘N 全局快捷键"
    problem = problems(tmp_path, tmp_path / "CASES.md")
    assert problem and "没写理由" in problem and "test_bad" in problem


def test_render_groups_and_escapes(tmp_path: Path):
    """渲染按文件分组、转义表格竖线、缺说明显式标出。"""
    _write(
        tmp_path / "test_a.py",
        'def test_one():\n    """带 | 竖线。"""\ndef test_two():\n    pass\n',
    )

    text = render(collect(tmp_path))

    assert "## test_a（`test_a.py`）" in text
    assert "| `test_one` | 带 \\| 竖线。 | — | — |" in text
    assert "| `test_two` | （缺说明） | — | — |" in text
