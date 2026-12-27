"""xhanHelper 测试目标常量：App 特征的唯一来源。

drivers/ 与 protocol/ 不允许出现这里的名字/路径；需要时由本模块注入。
"""

from __future__ import annotations

import os
import subprocess
import tempfile
from pathlib import Path

APP_NAME = "xhanHelper"
BUNDLE_ID_PREFIX = "xhanx.cn.xHelperMac.dev"
DEFAULT_SLUG = "uitest-probe"
DEFAULT_SERVER = "http://localhost:8080"
REPORT_TITLE = "xhanHelper UI 测试报告"
LOCK_DIR = Path.home() / "Library/Caches/xhanHelper-uitest/locks"
BRIDGE_INFO_FILE = "test-bridge.json"
WORKSPACE_MODULE = "uitest.targets.xhan_helper.workspace"

# 基准 app 构建输入（xHelperMac xcodebuild 真正会读的文件）：这些内容 + 工具链版本没变
# 且上次产物还在时，coordinator 可跳过 xcodebuild 复用基准 app。
APP_BUILD_INPUTS = (
    "client/xHelper/xHelper",
    "client/xHelper/xHelperMac",
    "client/xHelper/CEF",
    "client/xHelper/xHelper.xcodeproj/project.pbxproj",
    "client/xHelper/xHelper.xcodeproj/project.xcworkspace/contents.xcworkspacedata",
    "client/xHelper/xHelper.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved",
    "client/xHelper/xHelper.xcodeproj/xcshareddata/xcschemes/xHelperMac.xcscheme",
    "client/xHelper/Local.xcconfig",
    "client/xHelper/CEF_VERSION",
    "client/xHelper/CEF_VARIANT",
    "client/xHelper/CEF_CODECS_SHA256",
    "client/xHelper/CEF_VERSION_AT",
    "client/xHelper/scripts/fetch-cef.sh",
    "client/xHelper/scripts/check-cef-version.sh",
    "client/xHelper/scripts/uitest/run_uitest.sh",
    "client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh",
    "client/packages/beautiful-mermaid-swift-main/Package.swift",
    "client/packages/beautiful-mermaid-swift-main/Sources",
)

# 设备队列（uitestd）目标常量：drivers/ 不写 App 标识/路径，需要时从这里注入。
QUEUE_APP_ID = APP_NAME
QUEUE_STATE_DIR = Path.home() / "Library/Application Support" / f"{APP_NAME}-uitest"
QUEUE_RUNNER = "client/xHelper/scripts/uitest/run_parallel.sh"
QUEUE_ADAPTER = "uitest.targets.xhan_helper.adapter"
QUEUE_DAEMON_LABEL = f"cn.xhan.{APP_NAME}.uitestd"
QUEUE_DAEMON_LOG_DIR = Path.home() / "Library/Logs"
QUEUE_HELPER_APP_NAME = f"{APP_NAME}Uitestd.app"
QUEUE_HELPER_BUNDLE_ID = QUEUE_DAEMON_LABEL
TARGET_DIR = Path(__file__).resolve().parent
QUEUE_HELPER_SOURCE = TARGET_DIR / "uitestd_helper.swift"
CEF_FULLSCREEN_SCRIPT = TARGET_DIR / "cef_fullscreen.cjs"
CEF_START_PAGE_SCRIPT = TARGET_DIR / "cef_start_page.cjs"
CEF_INCOGNITO_SCRIPT = TARGET_DIR / "cef_incognito.cjs"
STATE_POLICY_PATH = TARGET_DIR / "state_policy.json"


def data_root(slug: str) -> Path:
    """测试实例的数据根（Application Support）。"""
    return Path.home() / "Library/Application Support" / f"{APP_NAME}-dev-{slug}"


def log_root(slug: str) -> Path:
    """测试实例的后端日志根。"""
    return Path.home() / "Library/Logs" / f"{APP_NAME}-dev-{slug}"


def bridge_info_path(slug: str) -> Path:
    return data_root(slug) / BRIDGE_INFO_FILE


def instance_path(repo_root: Path, slug: str) -> Path:
    return Path(repo_root) / ".opencode/uitest/instances" / f"{slug}.json"


def instance_bundle_id(slug: str) -> str:
    return f"{BUNDLE_ID_PREFIX}.{slug}"


def system_temp_dir() -> Path:
    """系统临时根（/var/folders/.../T）。

    worker 的 TMPDIR 会被重定向到分支工作区；此时由 coordinator 写入
    XHAN_UITEST_SYSTEM_TMPDIR 保留真实系统临时根，供清理 CEF 克隆/残留使用。
    daemon 从 launchd 启动时若缺少有效 TMPDIR，用 getconf 取用户真实临时根
    （CEF 的 _dirhelper 写的是这里，不是 /tmp）。
    """
    override = os.environ.get("XHAN_UITEST_SYSTEM_TMPDIR")
    if override and override.rstrip("/") != "/tmp":
        return Path(override)
    raw = os.environ.get("TMPDIR")
    if raw and raw.rstrip("/") != "/tmp":
        return Path(raw)
    try:
        out = subprocess.check_output(
            ["getconf", "DARWIN_USER_TEMP_DIR"], text=True,
            stderr=subprocess.DEVNULL,
        ).strip()
    except (OSError, subprocess.CalledProcessError):
        out = ""
    if out and Path(out).is_dir():
        return Path(out)
    return Path(raw or tempfile.gettempdir())


def sign_clone_base() -> Path:
    """Chromium CodeSignCloneManager 固定写的 X 目录（不随 worker TMPDIR 变）。"""
    return system_temp_dir().parent / "X"


def sign_clone_root(slug: str) -> Path:
    return sign_clone_base() / f"{instance_bundle_id(slug)}.code_sign_clone"


def test_sign_clone_prefix() -> str:
    return f"{BUNDLE_ID_PREFIX}."


def chromium_url_fetcher_roots(slug: str | None = None) -> list[Path]:
    """Chromium url_fetcher 临时目录（测试实例前缀）。"""
    tmp = system_temp_dir()
    if not tmp.is_dir():
        return []
    if slug is not None:
        prefix = f"{instance_bundle_id(slug)}.chromium_chrome_url_fetcher_"
        return sorted(
            p for p in tmp.iterdir()
            if not p.is_symlink() and (p.is_dir() or p.is_file()) and p.name.startswith(prefix)
        )
    prefix = f"{BUNDLE_ID_PREFIX}."
    return sorted(
        p for p in tmp.iterdir()
        if not p.is_symlink() and (p.is_dir() or p.is_file())
        and p.name.startswith(prefix) and ".chromium_chrome_url_fetcher_" in p.name
    )


def peekaboo_snapshot_root() -> Path:
    return system_temp_dir() / "peekaboo-see"


def cef_probe_temp_roots() -> tuple[Path, Path]:
    return (
        system_temp_dir() / "xh-cef-fingerprint-probe",
        system_temp_dir() / "xh-cef-devtools-probe",
    )
