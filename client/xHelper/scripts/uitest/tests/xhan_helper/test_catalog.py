"""用例目录生成器：标题/标记/缺失说明与渲染格式。"""

from __future__ import annotations

from pathlib import Path

from uitest.drivers.catalog import collect, render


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
        'def test_three():\n    """第三条。"""\n',
    )

    cases = collect(tmp_path)

    assert [case.name for case in cases] == ["test_one", "test_two", "test_three"]
    assert cases[0].title == "第一条说明 | 带竖线。"
    assert cases[0].markers == ("intrusive", "regress")
    assert cases[1].markers == ("intrusive",)
    assert cases[1].title == ""
    assert cases[2].file == "test_b.py"


def test_render_groups_and_escapes(tmp_path: Path):
    """渲染按文件分组、转义表格竖线、缺说明显式标出。"""
    _write(
        tmp_path / "test_a.py",
        'def test_one():\n    """带 | 竖线。"""\ndef test_two():\n    pass\n',
    )

    text = render(collect(tmp_path))

    assert "## test_a（`test_a.py`）" in text
    assert "| `test_one` | 带 \\| 竖线。 | — |" in text
    assert "| `test_two` | （缺说明） | — |" in text
