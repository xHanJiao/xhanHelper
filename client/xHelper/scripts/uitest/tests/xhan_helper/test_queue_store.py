"""设备队列 SQLite 仓储：建表迁移、FIFO/去重、并发 claim、取消/终态、抢占重排、指标 profile、裁剪与 daemon 状态。"""

from __future__ import annotations

import sqlite3
import threading
import time
from pathlib import Path

import pytest

from uitest.drivers import queue_store
from uitest.drivers.queue_store import (
    MigrationError,
    QueueStore,
    QueueVersionError,
    migrate,
    p90,
    prune_backups,
    read_user_version,
)


pytestmark = pytest.mark.no_app


def _enqueue(store: QueueStore, *, worktree="/w/a", mode="fast", app="xhanHelper",
             name="", now=100.0, allow_duplicate=False, request=None, resources=None):
    return store.enqueue(
        worktree=worktree, mode=mode, app_id=app, runner="fake_runner.sh",
        name=name, now=now, allow_duplicate=allow_duplicate,
        request=request or {}, resources=resources or {},
    )


def test_schema_migrate_wal_and_high_version_guard(tmp_path):
    """空库升到 user_version=1（WAL/busy_timeout/外键生效）；高于支持版本拒开。"""
    db = tmp_path / "queue.db"
    store = QueueStore(db)
    try:
        assert store.version == 1
        assert read_user_version(store.conn) == 1
        assert (db.stat().st_mode & 0o777) == 0o600
        assert store.conn.execute("PRAGMA journal_mode").fetchone()[0].lower() == "wal"
        assert int(store.conn.execute("PRAGMA busy_timeout").fetchone()[0]) == 5000
        assert int(store.conn.execute("PRAGMA foreign_keys").fetchone()[0]) == 1
        tables = {row[0] for row in store.conn.execute(
            "SELECT name FROM sqlite_master WHERE type='table'")}
        assert {"jobs", "job_events", "job_metrics", "resource_profiles",
                "daemon_state", "daemon_events"} <= tables
        assert list(tmp_path.glob("queue.db.bak-0-*")), "v0→v1 迁移前应生成备份"
    finally:
        store.close()
    raw = sqlite3.connect(str(db))
    raw.execute("PRAGMA user_version = 99")
    raw.close()
    with pytest.raises(QueueVersionError):
        QueueStore(db)


def test_migration_failure_rolls_back_and_keeps_backup(tmp_path):
    """迁移失败单事务回滚、保留备份、版本不变；备份只留最近 3 份。"""
    db = tmp_path / "queue.db"
    conn = sqlite3.connect(str(db))
    conn.isolation_level = None

    def boom(_conn):
        _conn.execute("CREATE TABLE should_rollback (x INTEGER)")
        raise RuntimeError("boom")

    with pytest.raises(MigrationError) as excinfo:
        migrate(conn, db, target_version=1, migrations={1: boom})
    assert "备份" in str(excinfo.value)
    assert read_user_version(conn) == 0
    tables = {row[0] for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table'")}
    assert "should_rollback" not in tables
    backups = list(tmp_path.glob("queue.db.bak-0-*"))
    assert backups, "失败也要留迁移前备份"
    conn.close()
    for index in range(6):
        path = tmp_path / f"queue.db.bak-0-20260101-00000{index}"
        path.write_text("x")
        time.sleep(0.01)
    removed = prune_backups(db, keep=3)
    left = sorted(tmp_path.glob("queue.db.bak-*"))
    assert len(left) == 3
    assert len(removed) >= 3


def test_enqueue_fifo_dedupe_and_allow_duplicate(tmp_path):
    """FIFO 按 created_at,id；同 worktree+mode queued 去重，running 不去重，--allow-duplicate 强排。"""
    with QueueStore(tmp_path / "queue.db") as store:
        first = _enqueue(store, mode="fast", now=100.0)
        second = _enqueue(store, mode="ship", now=101.0)
        assert not first.deduplicated
        fifo = [job["id"] for job in store.queued_fifo()]
        assert fifo == [first.id, second.id]
        dup = _enqueue(store, mode="fast", now=102.0)
        assert dup.deduplicated and dup.id == first.id
        other_mode = _enqueue(store, mode="deep", now=103.0)
        assert not other_mode.deduplicated
        # targeted 去重必须同时匹配请求里的目标选择，不同 --only 不能互相吞掉。
        sel_a = {"select": {"kind": "only", "nodeids": ["tests/xhan_helper/t.py::a"]}}
        sel_b = {"select": {"kind": "only", "nodeids": ["tests/xhan_helper/t.py::b"]}}
        t_a = _enqueue(store, mode="targeted", request=sel_a, now=103.1)
        t_a_dup = _enqueue(store, mode="targeted", request=sel_a, now=103.2)
        t_b = _enqueue(store, mode="targeted", request=sel_b, now=103.3)
        assert not t_a.deduplicated
        assert t_a_dup.deduplicated and t_a_dup.id == t_a.id
        assert not t_b.deduplicated and t_b.id != t_a.id
        other_wt = _enqueue(store, worktree="/w/b", mode="fast", now=104.0)
        assert not other_wt.deduplicated
        forced = _enqueue(store, mode="fast", now=105.0, allow_duplicate=True)
        assert not forced.deduplicated and forced.id != first.id
        assert store.claim(first.id, resolved_mode="fast", effective_slots=2)
        # 仍有 forced 这个 queued 副本时，再提交 fast 去重到 forced；running 的 first 不参与去重。
        running_again = _enqueue(store, mode="fast", now=106.0)
        assert running_again.deduplicated and running_again.id == forced.id
        assert store.cancel(forced.id)["status"] == "canceled"
        fresh = _enqueue(store, mode="fast", now=107.0)
        assert not fresh.deduplicated and fresh.id != first.id
        assert store.get_job(first.id)["status"] == "running"


def test_concurrent_claim_only_one_wins(tmp_path):
    """两条独立连接并发 claim 同一个 queued job，只成功一次。"""
    db = tmp_path / "queue.db"
    with QueueStore(db) as seed:
        job = _enqueue(seed).id
    barrier = threading.Barrier(2)
    results: list[bool] = []

    def worker():
        conn = QueueStore.open_existing(db)
        try:
            barrier.wait(timeout=5)
            results.append(conn.claim(job, resolved_mode="fast", effective_slots=2))
        finally:
            conn.close()

    threads = [threading.Thread(target=worker) for _ in range(2)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join(timeout=10)
    assert sorted(results) == [False, True]
    with QueueStore.open_existing(db) as store:
        assert store.get_job(job)["status"] == "running"


def test_cancel_queued_running_and_terminal_idempotent(tmp_path):
    """queued cancel 立即终态；running 写 cancel_requested（--force=2）；终态不可变且重复 cancel 幂等。"""
    with QueueStore(tmp_path / "queue.db") as store:
        assert store.cancel("missing") is None
        queued = _enqueue(store, mode="safe", now=1.0).id
        canceled = store.cancel(queued)
        assert canceled["status"] == "canceled"
        assert canceled["rc"] == 143 and canceled["finished_at"] is not None
        again = store.cancel(queued)
        assert again["status"] == "canceled"
        assert len([e for e in store.job_events(queued) if e["kind"] == "canceled"]) == 1

        running = _enqueue(store, mode="fast", now=2.0).id
        assert store.claim(running, resolved_mode="fast", effective_slots=2)
        store.cancel(running)
        assert store.get_job(running)["status"] == "running"
        assert store.cancel_requested(running) == 1
        store.cancel(running, force=True)
        assert store.cancel_requested(running) == 2
        store2 = _enqueue(store, mode="fast", worktree="/w/other", now=3.0).id
        assert store.finish(running, "succeeded", rc=0)
        snap = store.get_job(running)
        assert snap["status"] == "succeeded" and snap["cancel_requested"] == 0
        assert store.finish(running, "failed", rc=1) is False
        assert store.get_job(running)["status"] == "succeeded"
        assert store2 != running


def test_skipped_and_terminal_states_and_events(tmp_path):
    """queued auto skip 终态 rc=0；每次状态转换都有 job_event；终态不可再改。"""
    with QueueStore(tmp_path / "queue.db") as store:
        job = _enqueue(store, mode="auto", now=1.0).id
        assert store.mark_skipped(job, "nightly: skip")
        snap = store.get_job(job)
        assert snap["status"] == "skipped" and snap["rc"] == 0
        kinds = [e["kind"] for e in store.job_events(job)]
        assert kinds == ["submitted", "skipped"]
        assert store.claim(job, resolved_mode="deep") is False
        job2 = _enqueue(store, mode="fast", now=2.0).id
        assert store.claim(job2, resolved_mode="fast", effective_slots=2)
        assert store.mark_attempt_started(job2, 1234, 1234, "attempt=1")
        assert store.finish(job2, "failed", rc=1, error="exit rc=1", report="/tmp/r.html")
        snap2 = store.get_job(job2)
        assert snap2["status"] == "failed" and snap2["rc"] == 1
        assert snap2["pid"] == 1234 and snap2["pgid"] == 1234
        assert snap2["report"] == "/tmp/r.html"
        kinds2 = [e["kind"] for e in store.job_events(job2)]
        assert kinds2[:4] == ["submitted", "claimed", "attempt_started", "failed"]
        assert store.finish(job2, "succeeded", rc=0) is False


def test_preempt_requeues_and_fails_after_max_attempts(tmp_path):
    """抢占 attempts+1 回队头（created_at 不变），到 3 次转 failed rc=3。"""
    with QueueStore(tmp_path / "queue.db") as store:
        job = _enqueue(store, mode="fast", now=50.0).id
        created = store.get_job(job)["created_at"]
        for expected in (1, 2):
            assert store.claim(job, resolved_mode="fast", effective_slots=2)
            attempts, terminal = store.preempt(job, reason="系统内存压力", max_attempts=3)
            assert attempts == expected and terminal is False
            snap = store.get_job(job)
            assert snap["status"] == "queued" and snap["started_at"] is None
            assert snap["pid"] is None and snap["created_at"] == created
            assert snap["attempts"] == expected
        assert store.claim(job, resolved_mode="fast", effective_slots=1)
        attempts, terminal = store.preempt(job, reason="系统内存压力", max_attempts=3)
        assert attempts == 3 and terminal is True
        snap = store.get_job(job)
        assert snap["status"] == "failed" and snap["rc"] == 3
        assert "resource_preempted x3" in snap["error"]
        assert any(e["kind"] == "preempted_resource" for e in store.job_events(job))


def test_metrics_profiles_p90_recent_peak_and_preempted(tmp_path):
    """profile p90 取最近 10 条 completed；recent_peak 含 preempted；key 带 app 前缀与 worktree hash。"""
    assert p90([]) == 0.0
    assert p90([100, 200, 300, 400, 500, 600, 700, 800, 900, 1000]) == 900.0
    with QueueStore(tmp_path / "queue.db") as store:
        job_ids = []
        for index in range(12):
            job_id = _enqueue(store, mode="fast", now=1000.0 + index).id
            assert store.claim(job_id, resolved_mode="fast", effective_slots=2)
            store.record_metrics_and_profiles(
                store.get_job(job_id), attempt=1, outcome="completed",
                peak_mem_mb=100.0 + index * 10, min_mem_free_pct=30.0,
                max_swapout_rate=0.0, peak_load=1.0, effective_slots=2,
                wall_seconds=10.0, measured_at=2000.0 + index,
                keep_samples=10, recent_peak_count=3)
            assert store.finish(job_id, "succeeded", rc=0)
            job_ids.append(job_id)
        mode_key = "xhanHelper:mode:fast"
        profile = store.get_profile(mode_key)
        assert profile is not None
        assert profile["samples"] == 12
        # 最近 10 条 completed 是 120..210 的峰值（index 2..11）
        assert profile["peak_mem_p90_mb"] == pytest.approx(200.0)
        assert profile["recent_peak_mb"] == pytest.approx(210.0)
        wt_key = f"xhanHelper:{queue_store.worktree_hash('/w/a')}:fast"
        assert store.get_profile(wt_key)["samples"] == 12

        preempt = _enqueue(store, mode="fast", worktree="/w/b", now=3000.0).id
        assert store.claim(preempt, resolved_mode="fast", effective_slots=1)
        store.record_metrics_and_profiles(
            store.get_job(preempt), attempt=1, outcome="preempted",
            peak_mem_mb=999.0, min_mem_free_pct=10.0, max_swapout_rate=0.0,
            peak_load=1.0, effective_slots=1, wall_seconds=2.0,
            measured_at=3001.0, keep_samples=10, recent_peak_count=3)
        mode_profile = store.get_profile(mode_key)
        assert mode_profile["recent_peak_mb"] == pytest.approx(999.0)
        wt_b_key = f"xhanHelper:{queue_store.worktree_hash('/w/b')}:fast"
        wt_profile = store.get_profile(wt_b_key)
        assert wt_profile["recent_peak_mb"] == pytest.approx(999.0)
        assert wt_profile["peak_mem_p90_mb"] == 0.0, "preempted 不进 p90"
        for index in range(3):
            done = _enqueue(store, mode="fast", worktree="/w/b", now=3100.0 + index).id
            assert store.claim(done, resolved_mode="fast", effective_slots=1)
            store.record_metrics_and_profiles(
                store.get_job(done), attempt=1, outcome="completed",
                peak_mem_mb=300.0, min_mem_free_pct=30.0, max_swapout_rate=0.0,
                peak_load=1.0, effective_slots=1, wall_seconds=2.0,
                measured_at=3101.0 + index, keep_samples=10, recent_peak_count=3)
            store.finish(done, "succeeded", rc=0)
        # 3 条 completed/preempted 后旧 999 滚出 recent window
        assert store.get_profile(wt_b_key)["recent_peak_mb"] == pytest.approx(300.0)
        assert store.get_profile(mode_key)["peak_mem_p90_mb"] == pytest.approx(300.0)


def test_prune_jobs_logs_events_metrics_keeps_profiles_and_limit(tmp_path):
    """终态只留最近 N 条并级联删事件/指标/日志；queued/running 与 profiles 不受影响。"""
    db = tmp_path / "queue.db"
    logs = tmp_path / "logs"
    logs.mkdir()
    with QueueStore(db) as store:
        old_queued = _enqueue(store, mode="fast", worktree="/w/q", now=1.0).id
        old_running = _enqueue(store, mode="fast", worktree="/w/r", now=2.0).id
        assert store.claim(old_running, resolved_mode="fast", effective_slots=2)
        terminal_ids = []
        for index in range(8):
            job_id = _enqueue(store, mode="fast", worktree="/w/t", now=10.0 + index).id
            assert store.claim(job_id, resolved_mode="fast", effective_slots=1)
            store.record_metrics_and_profiles(
                store.get_job(job_id), attempt=1, outcome="completed",
                peak_mem_mb=100.0 + index, min_mem_free_pct=30.0,
                max_swapout_rate=0.0, peak_load=1.0, effective_slots=1,
                wall_seconds=1.0, measured_at=20.0 + index)
            assert store.finish(job_id, "succeeded", rc=0, now=100.0 + index)
            (logs / f"{job_id}.log").write_text("log\n")
            terminal_ids.append(job_id)
        result = store.prune(keep_jobs=5, keep_daemon_events=5, logs_dir=logs)
        deleted = set(result["deleted_jobs"])
        assert deleted == set(terminal_ids[:3])
        assert store.get_job(old_queued) is not None
        assert store.get_job(old_running) is not None
        for job_id in deleted:
            assert store.get_job(job_id) is None
            assert store.job_events(job_id) == []
            assert store.job_metrics(job_id) == []
            assert not (logs / f"{job_id}.log").exists()
        assert store.get_profile("xhanHelper:mode:fast") is not None
        for job_id in terminal_ids[-5:]:
            assert (logs / f"{job_id}.log").exists()


def test_daemon_events_retention_and_daemon_state_single_row(tmp_path):
    """daemon_state 单行覆盖更新；daemon_events 按保留条数裁剪。"""
    with QueueStore(tmp_path / "queue.db") as store:
        store.write_daemon_state(pid=10, worktree="/w", started_at=1.0, version=1,
                                 state="idle", resource_json="{}", updated_at=2.0)
        store.update_daemon_state(state="running", current_job="j1", resource_json={"a": 1},
                                  updated_at=3.0)
        state = store.daemon_state()
        assert state["pid"] == 10 and state["state"] == "running"
        assert state["current_job"] == "j1" and '"a": 1' in state["resource_json"]
        assert store.conn.execute("SELECT COUNT(*) FROM daemon_state").fetchone()[0] == 1
        for index in range(12):
            store.daemon_event("tick", str(index), now=float(index))
        store.prune(keep_jobs=5, keep_daemon_events=5)
        events = store.daemon_events()
        assert len(events) == 5
        assert [event["message"] for event in events] == [str(i) for i in range(7, 12)]
        assert store.last_daemon_event("tick")["message"] == "11"


def test_cancel_unfinished_and_fail_queued_and_append_error(tmp_path):
    """purge --force 取消未完成；孤立 worktree 认领前 fail_queued rc=3；cleanup 错误追加不改终态。"""
    with QueueStore(tmp_path / "queue.db") as store:
        queued = _enqueue(store, mode="fast", now=1.0).id
        running = _enqueue(store, mode="fast", worktree="/w/r", now=2.0).id
        assert store.claim(running, resolved_mode="fast", effective_slots=2)
        assert store.count_unfinished() == {"queued": 1, "running": 1}
        info = store.cancel_unfinished()
        assert info == {"queued": 1, "running": 1}
        assert store.get_job(queued)["status"] == "canceled"
        assert store.get_job(running)["status"] == "canceled"
        assert store.count_unfinished() == {"queued": 0, "running": 0}

        bad = _enqueue(store, mode="fast", worktree="/w/missing", now=3.0).id
        assert store.fail_queued(bad, "worktree 或 runner 不存在", rc=3)
        snap = store.get_job(bad)
        assert snap["status"] == "failed" and snap["rc"] == 3
        assert "不存在" in snap["error"]
        assert store.fail_queued(bad, "again") is False

        done = _enqueue(store, mode="fast", worktree="/w/ok", now=4.0).id
        assert store.claim(done, resolved_mode="fast", effective_slots=1)
        assert store.finish(done, "succeeded", rc=0)
        store.append_error(done, "cleanup_error: slug x")
        snap = store.get_job(done)
        assert snap["status"] == "succeeded"
        assert "cleanup_error" in snap["error"]
