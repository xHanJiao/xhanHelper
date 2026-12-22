"""override 自愈：用户文件要还原，脚本残留不能当用户文件。"""

from __future__ import annotations

import pytest
from pathlib import Path

from uitest.targets.xhan_helper.override_state import begin, end, is_managed, managed_slug


pytestmark = pytest.mark.no_app

USER = 'XHAN_BUNDLE_SUFFIX = .my-own\n// 用户自己的设置\n'


def _paths(tmp_path: Path) -> tuple[Path, Path]:
    return tmp_path / "Local.override.xcconfig", tmp_path / "backup.xcconfig"


def test_begin_end_restores_user_file(tmp_path):
    """用户手写文件：begin 备份、end 原样还原。"""
    override, backup = _paths(tmp_path)
    override.write_text(USER)

    warnings = begin(override, backup, "uitest-a")
    try:
        assert not warnings
        text = override.read_text()
        assert is_managed(text) and managed_slug(text) == "uitest-a"
        assert backup.read_text() == USER
    finally:
        end(override, backup)
    assert override.read_text() == USER
    assert not backup.exists()


def test_residue_from_killed_run_is_healed(tmp_path):
    """被 SIGKILL 的上一轮（脚本文件 + 备份）→ 下一次运行仍还原用户文件。"""
    override, backup = _paths(tmp_path)
    override.write_text(
        "// UITEST-MANAGED: build_instance.sh slug=old-run\nXHAN_BUNDLE_SUFFIX = .old-run\n"
    )
    backup.write_text(USER)

    warnings = begin(override, backup, "uitest-b")
    assert any("残留" in warning and "old-run" in warning for warning in warnings), warnings
    # 脚本残留绝不能被当成用户文件再备份一次（否则 old-run 永久化）
    assert backup.read_text() == USER
    end(override, backup)
    assert override.read_text() == USER


def test_managed_without_backup_is_removed(tmp_path):
    """没有用户原文件时，end 直接删掉脚本文件。"""
    override, backup = _paths(tmp_path)
    begin(override, backup, "uitest-c")
    end(override, backup)
    assert not override.exists()
    assert not backup.exists()


def test_stale_backup_restored_when_override_missing(tmp_path):
    """备份在、override 不见了（被杀在还原中途）：下一次 end 仍还原用户文件。"""
    override, backup = _paths(tmp_path)
    backup.write_text(USER)
    warnings = begin(override, backup, "uitest-d")
    assert any("备份" in warning for warning in warnings), warnings
    end(override, backup)
    assert override.read_text() == USER


def test_live_slug_not_reported_as_residue(tmp_path):
    """同 slug 实例还在跑时只提示备份，不误报残留。"""
    override, backup = _paths(tmp_path)
    override.write_text(
        "// UITEST-MANAGED: build_instance.sh slug=live\nXHAN_BUNDLE_SUFFIX = .live\n"
    )
    warnings = begin(override, backup, "uitest-e", live_slugs={"live"})
    assert not any("残留" in warning for warning in warnings), warnings
    end(override, backup)
