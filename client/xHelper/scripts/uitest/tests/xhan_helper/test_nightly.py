"""夜间门纯逻辑：fast 标记、源码 mtime、等待空闲。

不启动 App、不跑 xcodebuild。
"""

from __future__ import annotations

import os

import pytest

from uitest.drivers import nightly, user_idle


def test_nightly_decide_modes():
    """选档：无标记/源码变了走完整，fast 红则跳过，fast 绿只跑侵入。"""
    assert nightly.decide(None, 0) == ("regress", "没有 --fast 记录")
    assert nightly.decide({"rc": 0, "finished_at": 100}, 99)[0] == "deep"
    assert nightly.decide({"rc": 0, "finished_at": 100}, 101)[0] == "regress"
    assert nightly.decide({"rc": 1, "finished_at": 100}, 99)[0] == "skip"
    assert nightly.decide({"rc": 0, "finished_at": "bad"}, 0)[0] == "regress"


def test_nightly_newest_mtime_skips_generated_dirs(tmp_path):
    """源码新鲜度只看源码：node_modules 等生成目录不参与。"""
    src = tmp_path / "src"
    src.mkdir()
    source = src / "a.go"
    source.write_text("x", encoding="utf-8")
    os.utime(source, (100, 100))
    generated = src / "node_modules" / "x.js"
    generated.parent.mkdir()
    generated.write_text("x", encoding="utf-8")
    os.utime(generated, (200, 200))
    doc = src / "README.md"
    doc.write_text("x", encoding="utf-8")
    os.utime(doc, (300, 300))
    assert nightly.newest_source_mtime([src]) == pytest.approx(100.0)


def test_nightly_fast_marker_roundtrip(tmp_path):
    """fast 标记写入后能读回 rc / commit / 报告路径。"""
    path = tmp_path / "last-fast.json"
    run_dir = tmp_path / "run"
    report = run_dir / "report.html"
    nightly.write_fast_marker(0, run_dir, report, {"commit": "abc"}, path=path)
    marker = nightly.load_marker(path)
    assert marker["rc"] == 0
    assert marker["commit"] == "abc"
    assert marker["report"] == str(report)


def test_user_idle_wait_returns_when_reached(monkeypatch):
    """等待空闲：达到阈值就返回当前 idle 秒数。"""
    values = iter([0.0, 3.0, 5.0])
    monkeypatch.setattr(user_idle, "hid_idle_seconds", lambda: next(values))
    monkeypatch.setattr(user_idle.time, "sleep", lambda _: None)
    assert user_idle.wait_until_idle(5, timeout=10) == 5.0


def test_user_idle_wait_times_out(monkeypatch):
    """等待空闲：超时返回 None，夜间入口据此不启动。"""
    monkeypatch.setattr(user_idle, "hid_idle_seconds", lambda: 0.0)
    assert user_idle.wait_until_idle(5, timeout=0) is None
