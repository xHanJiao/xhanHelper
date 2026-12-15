"""xhanHelper 测试目标常量：App 特征的唯一来源。

drivers/ 与 protocol/ 不允许出现这里的名字/路径；需要时由本模块注入。
"""

from __future__ import annotations

from pathlib import Path

APP_NAME = "xhanHelper"
BUNDLE_ID_PREFIX = "xhanx.cn.xHelperMac.dev"
DEFAULT_SLUG = "uitest-probe"
DEFAULT_SERVER = "http://localhost:8080"
REPORT_TITLE = "xhanHelper UI 测试报告"
LOCK_DIR = Path.home() / "Library/Caches/xhanHelper-uitest/locks"
BRIDGE_INFO_FILE = "test-bridge.json"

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
