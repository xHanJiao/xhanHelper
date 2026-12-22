#!/usr/bin/env python3
"""设备队列的 SQLite 仓储（stdlib sqlite3，无第三方依赖）。

唯一碰 queue.db 的模块：建表 / `PRAGMA user_version` 迁移 / enqueue / claim /
状态转换 / 取消 / 指标与 profile / daemon 状态与事件 / 保留裁剪 / 恢复。

    python3 -m uitest.drivers.queue_store --self-test
"""

from __future__ import annotations

import argparse
import contextlib
import hashlib
import importlib
import json
import math
import os
import secrets
import sqlite3
import sys
import time
from dataclasses import dataclass
from pathlib import Path

SCHEMA_VERSION = 1
TERMINAL_STATUSES = ("succeeded", "failed", "interrupted", "timeout", "canceled", "skipped")
ALL_STATUSES = ("queued", "running") + TERMINAL_STATUSES
TERMINAL_SQL = "(" + ",".join(f"'{s}'" for s in TERMINAL_STATUSES) + ")"


class QueueVersionError(RuntimeError):
    pass


class MigrationError(RuntimeError):
    pass


def _target_config():
    return importlib.import_module("uitest.targets.xhan_helper.config")


def default_state_dir() -> Path:
    override = os.environ.get("XHAN_UITEST_QUEUE_DIR")
    if override:
        return Path(override).expanduser()
    return Path(_target_config().QUEUE_STATE_DIR)


def default_app_id() -> str:
    return str(_target_config().QUEUE_APP_ID)


def default_runner() -> str:
    return str(_target_config().QUEUE_RUNNER)


def db_path_for(state_dir: Path | str | None = None) -> Path:
    return (Path(state_dir) if state_dir else default_state_dir()) / "queue.db"


def logs_dir_for(state_dir: Path | str | None = None) -> Path:
    return (Path(state_dir) if state_dir else default_state_dir()) / "logs"


def log_path_for(state_dir: Path | str | None, job_id: str) -> Path:
    return logs_dir_for(state_dir) / f"{job_id}.log"


def config_path_for(state_dir: Path | str | None = None) -> Path:
    return (Path(state_dir) if state_dir else default_state_dir()) / "config.json"


def daemon_env_path_for(state_dir: Path | str | None = None) -> Path:
    return (Path(state_dir) if state_dir else default_state_dir()) / "daemon.env"


def worktree_hash(worktree: str | Path) -> str:
    return hashlib.sha256(str(worktree).encode("utf-8")).hexdigest()[:8]


def new_job_id(now: float | None = None) -> str:
    stamp = time.strftime("%Y%m%d-%H%M%S", time.localtime(now if now is not None else time.time()))
    return f"job-{stamp}-{secrets.token_hex(2)}"


def p90(values: list[float]) -> float:
    """最近 N 条样本的 p90（nearest-rank；空列表返回 0）。"""
    if not values:
        return 0.0
    ordered = sorted(float(v) for v in values)
    rank = max(1, math.ceil(0.9 * len(ordered)))
    return ordered[rank - 1]


SCHEMA_STATEMENTS = [
    """
    CREATE TABLE jobs (
      id               TEXT PRIMARY KEY,
      name             TEXT NOT NULL DEFAULT '',
      app_id           TEXT NOT NULL,
      worktree         TEXT NOT NULL,
      runner           TEXT NOT NULL,
      mode             TEXT NOT NULL,
      request_json     TEXT NOT NULL DEFAULT '{}',
      resources_json   TEXT NOT NULL DEFAULT '{}',
      status           TEXT NOT NULL CHECK (status IN (
                         'queued','running','succeeded','failed',
                         'interrupted','timeout','canceled','skipped')),
      created_at       REAL NOT NULL,
      started_at       REAL,
      finished_at      REAL,
      pid              INTEGER,
      pgid             INTEGER,
      resolved_mode    TEXT NOT NULL DEFAULT '',
      cancel_requested INTEGER NOT NULL DEFAULT 0,
      rc               INTEGER,
      run_dir          TEXT NOT NULL DEFAULT '',
      report           TEXT NOT NULL DEFAULT '',
      error            TEXT NOT NULL DEFAULT '',
      attempts         INTEGER NOT NULL DEFAULT 0
    )
    """,
    "CREATE INDEX idx_jobs_status_created ON jobs(status, created_at, id)",
    """
    CREATE TABLE job_events (
      id       INTEGER PRIMARY KEY AUTOINCREMENT,
      job_id   TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
      at       REAL NOT NULL,
      kind     TEXT NOT NULL,
      message  TEXT NOT NULL DEFAULT ''
    )
    """,
    """
    CREATE TABLE job_metrics (
      id                INTEGER PRIMARY KEY AUTOINCREMENT,
      job_id            TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
      attempt           INTEGER NOT NULL DEFAULT 1,
      outcome           TEXT NOT NULL DEFAULT 'completed',
      peak_mem_mb       REAL,
      min_mem_free_pct  REAL,
      max_swapout_rate  REAL,
      peak_load         REAL,
      effective_slots   INTEGER,
      wall_seconds      REAL,
      measured_at       REAL NOT NULL,
      UNIQUE(job_id, attempt)
    )
    """,
    "CREATE INDEX idx_job_metrics_measured ON job_metrics(measured_at)",
    """
    CREATE TABLE resource_profiles (
      profile_key       TEXT PRIMARY KEY,
      samples           INTEGER NOT NULL DEFAULT 0,
      peak_mem_p90_mb   REAL NOT NULL DEFAULT 0,
      peak_mem_max_mb   REAL NOT NULL DEFAULT 0,
      recent_peak_mb    REAL NOT NULL DEFAULT 0,
      updated_at        REAL NOT NULL
    )
    """,
    """
    CREATE TABLE daemon_state (
      id             INTEGER PRIMARY KEY CHECK (id = 1),
      pid            INTEGER NOT NULL,
      worktree       TEXT NOT NULL,
      started_at     REAL NOT NULL,
      version        INTEGER NOT NULL,
      state          TEXT NOT NULL,
      current_job    TEXT NOT NULL DEFAULT '',
      resource_json  TEXT NOT NULL DEFAULT '',
      updated_at     REAL NOT NULL DEFAULT 0,
      shutdown_clean INTEGER NOT NULL DEFAULT 0
    )
    """,
    """
    CREATE TABLE daemon_events (
      id       INTEGER PRIMARY KEY AUTOINCREMENT,
      at       REAL NOT NULL,
      kind     TEXT NOT NULL,
      message  TEXT NOT NULL DEFAULT ''
    )
    """,
    "CREATE INDEX idx_daemon_events_at ON daemon_events(at)",
]


def _migrate_v0_to_v1(conn: sqlite3.Connection) -> None:
    for statement in SCHEMA_STATEMENTS:
        conn.execute(statement)


MIGRATIONS = {1: _migrate_v0_to_v1}


def configure_connection(conn: sqlite3.Connection) -> None:
    conn.isolation_level = None
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA busy_timeout = 5000")
    conn.execute("PRAGMA foreign_keys = ON")
    conn.execute("PRAGMA journal_mode = WAL")
    conn.execute("PRAGMA synchronous = NORMAL")


def read_user_version(conn: sqlite3.Connection) -> int:
    return int(conn.execute("PRAGMA user_version").fetchone()[0])


def backup_path_for(db_path: Path, old_version: int, now: float | None = None) -> Path:
    stamp = time.strftime("%Y%m%d-%H%M%S", time.localtime(now if now is not None else time.time()))
    base = db_path.with_name(f"{db_path.name}.bak-{old_version}-{stamp}")
    candidate = base
    suffix = 1
    while candidate.exists():
        candidate = base.with_name(f"{base.name}-{suffix}")
        suffix += 1
    return candidate


def backup_database(conn: sqlite3.Connection, db_path: Path, old_version: int,
                    now: float | None = None) -> Path:
    """用 SQLite backup API 生成迁移前备份（不复制 -wal/-shm，单文件一致快照）。"""
    target = backup_path_for(db_path, old_version, now)
    dest = sqlite3.connect(str(target))
    try:
        conn.backup(dest)
    finally:
        dest.close()
    try:
        os.chmod(target, 0o600)
    except OSError as exc:
        print(f"[queue] warning: chmod {target} 失败：{exc}", file=sys.stderr)
    return target


def prune_backups(db_path: Path, keep: int = 3, log=None) -> list[Path]:
    if keep < 1:
        keep = 1
    pattern = f"{db_path.name}.bak-*"
    backups = sorted(
        db_path.parent.glob(pattern),
        key=lambda p: (p.stat().st_mtime, p.name),
        reverse=True,
    )
    removed: list[Path] = []
    for path in backups[keep:]:
        try:
            path.unlink()
            removed.append(path)
        except OSError as exc:
            (log or (lambda msg: print(msg, file=sys.stderr)))(f"[queue] warning: 删除旧备份 {path} 失败：{exc}")
    return removed


def migrate(conn: sqlite3.Connection, db_path: Path, *,
            target_version: int | None = None,
            migrations: dict[int, object] | None = None,
            keep_backups: int = 3, log=None) -> int:
    """把库升到 target_version；写迁移前备份、单事务、失败回滚、高版本拒跑。"""
    target = SCHEMA_VERSION if target_version is None else int(target_version)
    steps = MIGRATIONS if migrations is None else migrations
    version = read_user_version(conn)
    if version > target:
        raise QueueVersionError(
            f"queue.db 版本 {version} 高于当前代码支持的 {target}；请升级 daemon 或恢复旧备份"
        )
    if version == target:
        return version
    backup = backup_database(conn, db_path, version)
    conn.execute("BEGIN IMMEDIATE")
    try:
        current = version
        while current < target:
            step = steps.get(current + 1)
            if step is None:
                raise MigrationError(f"缺少 v{current}→v{current + 1} 迁移函数")
            step(conn)
            current += 1
            conn.execute(f"PRAGMA user_version = {int(current)}")
        conn.execute("COMMIT")
    except BaseException as exc:
        with contextlib.suppress(sqlite3.Error):
            conn.execute("ROLLBACK")
        if isinstance(exc, (MigrationError, QueueVersionError)):
            raise MigrationError(f"queue.db 迁移失败（已回滚；备份：{backup}）：{exc}") from exc
        raise MigrationError(f"queue.db 迁移失败（已回滚；备份：{backup}）：{exc}") from exc
    prune_backups(db_path, keep=keep_backups, log=log)
    return target


@dataclass
class EnqueueResult:
    id: str
    deduplicated: bool


class QueueStore:
    """一个进程一个连接；写操作用短事务 `BEGIN IMMEDIATE`，不跨测试进程等待。"""

    def __init__(self, db_path: Path | str, *, initialize: bool = True,
                 log=None, auto_migrate: bool = True, keep_backups: int = 3):
        self.db_path = Path(db_path)
        self.db_path.parent.mkdir(parents=True, exist_ok=True)
        try:
            os.chmod(self.db_path.parent, 0o700)
        except OSError as exc:
            (log or (lambda msg: print(msg, file=sys.stderr)))(
                f"[queue] warning: chmod {self.db_path.parent} 失败：{exc}")
        self.conn = sqlite3.connect(str(self.db_path), timeout=5.0, isolation_level=None)
        configure_connection(self.conn)
        self._secure_files()
        self.version = read_user_version(self.conn)
        if initialize:
            if self.version == 0:
                if auto_migrate:
                    self.version = migrate(self.conn, self.db_path, keep_backups=keep_backups, log=log)
                else:
                    raise QueueVersionError(f"队列库未初始化：{self.db_path}")
            elif self.version > SCHEMA_VERSION:
                raise QueueVersionError(
                    f"queue.db 版本 {self.version} 高于当前代码支持的 {SCHEMA_VERSION}")
            elif self.version < SCHEMA_VERSION:
                if not auto_migrate:
                    raise QueueVersionError(f"队列库版本 {self.version} 需要迁移")
                self.version = migrate(self.conn, self.db_path, keep_backups=keep_backups, log=log)
        else:
            if self.version != SCHEMA_VERSION:
                raise QueueVersionError(
                    f"队列库版本不符（{self.version}，需要 {SCHEMA_VERSION}）：{self.db_path}")

    def _secure_files(self) -> None:
        for suffix in ("", "-wal", "-shm"):
            path = Path(str(self.db_path) + suffix)
            if path.exists():
                try:
                    os.chmod(path, 0o600)
                except OSError as exc:
                    print(f"[queue] warning: chmod {path} 失败：{exc}", file=sys.stderr)

    @classmethod
    def open_existing(cls, db_path: Path | str, *, log=None) -> "QueueStore":
        return cls(db_path, initialize=False, log=log)

    def close(self) -> None:
        self.conn.close()

    def __enter__(self) -> "QueueStore":
        return self

    def __exit__(self, *exc) -> None:
        self.close()

    @contextlib.contextmanager
    def transaction(self):
        self.conn.execute("BEGIN IMMEDIATE")
        try:
            yield self.conn
        except BaseException:
            with contextlib.suppress(sqlite3.Error):
                self.conn.execute("ROLLBACK")
            raise
        else:
            self.conn.execute("COMMIT")

    @staticmethod
    def _row(row: sqlite3.Row | None) -> dict | None:
        return dict(row) if row is not None else None

    def _event(self, conn: sqlite3.Connection, job_id: str, kind: str,
               message: str = "", at: float | None = None) -> None:
        conn.execute(
            "INSERT INTO job_events(job_id, at, kind, message) VALUES (?, ?, ?, ?)",
            (job_id, at if at is not None else time.time(), kind, message),
        )

    # ---------- enqueue / read ----------

    def enqueue(self, *, worktree: str, mode: str, request: dict | None = None,
                resources: dict | None = None, app_id: str | None = None,
                runner: str | None = None, name: str = "",
                allow_duplicate: bool = False, now: float | None = None) -> EnqueueResult:
        app = app_id or default_app_id()
        run = runner or default_runner()
        ts = time.time() if now is None else float(now)
        req_json = json.dumps(request or {}, ensure_ascii=False, sort_keys=True)
        res_json = json.dumps(resources or {}, ensure_ascii=False, sort_keys=True)
        with self.transaction() as conn:
            if not allow_duplicate:
                if mode == "targeted":
                    existing = conn.execute(
                        "SELECT id FROM jobs WHERE worktree=? AND mode=? AND status='queued' "
                        "AND request_json=? ORDER BY created_at, id LIMIT 1",
                        (worktree, mode, req_json),
                    ).fetchone()
                else:
                    existing = conn.execute(
                        "SELECT id FROM jobs WHERE worktree=? AND mode=? AND status='queued' "
                        "ORDER BY created_at, id LIMIT 1",
                        (worktree, mode),
                    ).fetchone()
                if existing is not None:
                    return EnqueueResult(id=existing["id"], deduplicated=True)
            job_id = new_job_id(ts)
            for _ in range(5):
                try:
                    conn.execute(
                        "INSERT INTO jobs(id, name, app_id, worktree, runner, mode, "
                        "request_json, resources_json, status, created_at) "
                        "VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?)",
                        (job_id, name, app, worktree, run, mode, req_json, res_json, ts),
                    )
                    break
                except sqlite3.IntegrityError:
                    job_id = new_job_id(ts)
            else:
                raise RuntimeError("无法生成不冲突的 job id")
            self._event(conn, job_id, "submitted", "", at=ts)
        return EnqueueResult(id=job_id, deduplicated=False)

    def get_job(self, job_id: str) -> dict | None:
        row = self.conn.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
        return self._row(row)

    def job_events(self, job_id: str, limit: int | None = None) -> list[dict]:
        sql = "SELECT id, job_id, at, kind, message FROM job_events WHERE job_id=? ORDER BY id"
        args: list = [job_id]
        if limit is not None:
            sql = ("SELECT * FROM (SELECT id, job_id, at, kind, message FROM job_events "
                   "WHERE job_id=? ORDER BY id DESC LIMIT ?) ORDER BY id")
            args.append(int(limit))
        return [dict(row) for row in self.conn.execute(sql, args).fetchall()]

    def last_event_kind(self, job_id: str) -> str:
        row = self.conn.execute(
            "SELECT kind FROM job_events WHERE job_id=? ORDER BY id DESC LIMIT 1", (job_id,)
        ).fetchone()
        return row["kind"] if row is not None else ""

    def add_job_event(self, job_id: str, kind: str, message: str = "",
                      now: float | None = None) -> None:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            self._event(conn, job_id, kind, message, at=ts)

    def fail_queued(self, job_id: str, error: str, *, rc: int = 3,
                    event_kind: str = "failed", now: float | None = None) -> bool:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            cur = conn.execute(
                "UPDATE jobs SET status='failed', rc=?, finished_at=?, error=? "
                "WHERE id=? AND status='queued'",
                (int(rc), ts, error, job_id),
            )
            if cur.rowcount == 0:
                return False
            self._event(conn, job_id, event_kind, error, at=ts)
        return True

    def append_error(self, job_id: str, message: str) -> None:
        if not message:
            return
        with self.transaction() as conn:
            row = conn.execute("SELECT error FROM jobs WHERE id=?", (job_id,)).fetchone()
            if row is None:
                return
            current = row["error"] or ""
            updated = f"{current}; {message}" if current else message
            conn.execute("UPDATE jobs SET error=? WHERE id=?", (updated, job_id))

    def queued_fifo(self) -> list[dict]:
        rows = self.conn.execute(
            "SELECT * FROM jobs WHERE status='queued' ORDER BY created_at, id"
        ).fetchall()
        return [dict(row) for row in rows]

    def next_queued(self) -> dict | None:
        row = self.conn.execute(
            "SELECT * FROM jobs WHERE status='queued' ORDER BY created_at, id LIMIT 1"
        ).fetchone()
        return self._row(row)

    def queued_ahead(self, job: dict) -> int:
        row = self.conn.execute(
            "SELECT COUNT(*) AS n FROM jobs WHERE status='queued' AND "
            "(created_at < ? OR (created_at = ? AND id < ?))",
            (job["created_at"], job["created_at"], job["id"]),
        ).fetchone()
        return int(row["n"])

    def list_running(self) -> list[dict]:
        rows = self.conn.execute("SELECT * FROM jobs WHERE status='running' ORDER BY created_at, id").fetchall()
        return [dict(row) for row in rows]

    def recent_terminal(self, limit: int = 10) -> list[dict]:
        rows = self.conn.execute(
            f"SELECT * FROM jobs WHERE status IN {TERMINAL_SQL} "
            "ORDER BY finished_at DESC, id DESC LIMIT ?",
            (int(limit),),
        ).fetchall()
        return [dict(row) for row in rows]

    # ---------- state transitions ----------

    def claim(self, job_id: str, *, resolved_mode: str, effective_slots: int = 0,
              message: str = "", now: float | None = None) -> bool:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            row = conn.execute("SELECT status FROM jobs WHERE id=?", (job_id,)).fetchone()
            if row is None or row["status"] != "queued":
                return False
            conn.execute(
                "UPDATE jobs SET status='running', started_at=?, resolved_mode=? "
                "WHERE id=? AND status='queued'",
                (ts, resolved_mode, job_id),
            )
            msg = message or f"slots={effective_slots}"
            self._event(conn, job_id, "claimed", msg, at=ts)
        return True

    def mark_attempt_started(self, job_id: str, pid: int, pgid: int,
                             message: str = "", now: float | None = None) -> bool:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            cur = conn.execute(
                "UPDATE jobs SET pid=?, pgid=? WHERE id=? AND status='running'",
                (int(pid), int(pgid), job_id),
            )
            if cur.rowcount == 0:
                return False
            self._event(conn, job_id, "attempt_started", message, at=ts)
        return True

    def cancel_requested(self, job_id: str) -> int:
        row = self.conn.execute(
            "SELECT cancel_requested FROM jobs WHERE id=?", (job_id,)
        ).fetchone()
        return int(row["cancel_requested"]) if row is not None else 0

    def cancel(self, job_id: str, *, force: bool = False, now: float | None = None) -> dict | None:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            row = conn.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
            if row is None:
                return None
            status = row["status"]
            if status == "queued":
                mark = 2 if force else 1
                conn.execute(
                    "UPDATE jobs SET status='canceled', rc=143, finished_at=?, "
                    "cancel_requested=?, error='canceled' WHERE id=? AND status='queued'",
                    (ts, mark, job_id),
                )
                self._event(conn, job_id, "canceled", "canceled while queued", at=ts)
            elif status == "running":
                mark = 2 if force else max(1, int(row["cancel_requested"]))
                conn.execute(
                    "UPDATE jobs SET cancel_requested=? WHERE id=? AND status='running'",
                    (mark, job_id),
                )
                self._event(conn, job_id, "cancel_requested",
                            "force" if force else "", at=ts)
            out = conn.execute("SELECT * FROM jobs WHERE id=?", (job_id,)).fetchone()
            return dict(out)

    def cancel_running(self, *, force: bool = False, now: float | None = None) -> list[dict]:
        """单事务给所有 running job 写 cancel_requested（stop 命令用，避免查询/取消竞态）。"""
        ts = time.time() if now is None else float(now)
        results: list[dict] = []
        with self.transaction() as conn:
            rows = conn.execute(
                "SELECT * FROM jobs WHERE status='running' ORDER BY created_at, id"
            ).fetchall()
            for row in rows:
                mark = 2 if force else max(1, int(row["cancel_requested"]))
                conn.execute(
                    "UPDATE jobs SET cancel_requested=? WHERE id=? AND status='running'",
                    (mark, row["id"]),
                )
                self._event(conn, row["id"], "cancel_requested",
                            "force" if force else "", at=ts)
                out = conn.execute("SELECT * FROM jobs WHERE id=?", (row["id"],)).fetchone()
                if out is not None:
                    results.append(dict(out))
        return results

    def finish(self, job_id: str, status: str, *, rc: int, error: str = "",
               run_dir: str | None = None, report: str | None = None,
               message: str = "", now: float | None = None) -> bool:
        if status not in ("succeeded", "failed", "interrupted", "timeout", "canceled"):
            raise ValueError(f"非法终态：{status}")
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            row = conn.execute("SELECT status, run_dir, report FROM jobs WHERE id=?", (job_id,)).fetchone()
            if row is None or row["status"] != "running":
                return False
            new_run_dir = row["run_dir"] if run_dir is None else run_dir
            new_report = row["report"] if report is None else report
            cur = conn.execute(
                "UPDATE jobs SET status=?, rc=?, finished_at=?, error=?, run_dir=?, report=?, "
                "cancel_requested=0 WHERE id=? AND status='running'",
                (status, int(rc), ts, error, new_run_dir, new_report, job_id),
            )
            if cur.rowcount == 0:
                return False
            kind = {
                "succeeded": "finished",
                "failed": "failed",
                "interrupted": "interrupted",
                "timeout": "timeout",
                "canceled": "canceled",
            }[status]
            self._event(conn, job_id, kind, message or f"status={status} rc={rc}", at=ts)
        return True

    def mark_skipped(self, job_id: str, reason: str, now: float | None = None) -> bool:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            cur = conn.execute(
                "UPDATE jobs SET status='skipped', rc=0, finished_at=?, error=? "
                "WHERE id=? AND status='queued'",
                (ts, reason, job_id),
            )
            if cur.rowcount == 0:
                return False
            self._event(conn, job_id, "skipped", reason, at=ts)
        return True

    def preempt(self, job_id: str, *, reason: str, max_attempts: int,
                now: float | None = None) -> tuple[int, bool]:
        """抢占重排：attempts+1；到顶转 failed rc=3。返回 (attempts, terminal)。"""
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            row = conn.execute(
                "SELECT attempts, status FROM jobs WHERE id=?", (job_id,)
            ).fetchone()
            if row is None or row["status"] != "running":
                return int(row["attempts"]) if row is not None else 0, True
            attempts = int(row["attempts"]) + 1
            if attempts >= max(1, int(max_attempts)):
                conn.execute(
                    "UPDATE jobs SET status='failed', rc=3, finished_at=?, attempts=?, "
                    "pid=NULL, pgid=NULL, error=? WHERE id=? AND status='running'",
                    (ts, attempts, f"resource_preempted x{attempts}: {reason}", job_id),
                )
                self._event(conn, job_id, "preempted_resource",
                            f"attempt={attempts} {reason} (max attempts reached)", at=ts)
                self._event(conn, job_id, "failed",
                            f"resource_preempted x{attempts}: {reason}", at=ts)
                return attempts, True
            conn.execute(
                "UPDATE jobs SET status='queued', attempts=?, started_at=NULL, finished_at=NULL, "
                "pid=NULL, pgid=NULL, cancel_requested=0, error=? WHERE id=? AND status='running'",
                (attempts, f"preempted: {reason}", job_id),
            )
            self._event(conn, job_id, "preempted_resource",
                        f"attempt={attempts} {reason}", at=ts)
            return attempts, False

    def update_error(self, job_id: str, error: str) -> None:
        with self.transaction() as conn:
            conn.execute("UPDATE jobs SET error=? WHERE id=?", (error, job_id))

    def cancel_unfinished(self, now: float | None = None) -> dict:
        """purge --force：把 queued/running 全部标 canceled（保留行直到目录删除）。"""
        ts = time.time() if now is None else float(now)
        counts = {"queued": 0, "running": 0}
        with self.transaction() as conn:
            queued = conn.execute("SELECT id FROM jobs WHERE status='queued'").fetchall()
            for row in queued:
                conn.execute(
                    "UPDATE jobs SET status='canceled', rc=143, finished_at=?, error='purged' "
                    "WHERE id=? AND status='queued'",
                    (ts, row["id"]),
                )
                self._event(conn, row["id"], "canceled", "purged", at=ts)
            running = conn.execute("SELECT id FROM jobs WHERE status='running'").fetchall()
            for row in running:
                conn.execute(
                    "UPDATE jobs SET status='canceled', rc=143, finished_at=?, error='purged', "
                    "cancel_requested=2 WHERE id=? AND status='running'",
                    (ts, row["id"]),
                )
                self._event(conn, row["id"], "canceled", "purged", at=ts)
            counts["queued"] = len(queued)
            counts["running"] = len(running)
        return counts

    def count_unfinished(self) -> dict:
        row = self.conn.execute(
            "SELECT "
            "SUM(CASE WHEN status='queued' THEN 1 ELSE 0 END) AS queued, "
            "SUM(CASE WHEN status='running' THEN 1 ELSE 0 END) AS running "
            "FROM jobs"
        ).fetchone()
        return {"queued": int(row["queued"] or 0), "running": int(row["running"] or 0)}

    # ---------- metrics / profiles ----------

    def record_metrics(self, job_id: str, *, attempt: int, outcome: str,
                       peak_mem_mb: float | None, min_mem_free_pct: float | None,
                       max_swapout_rate: float | None, peak_load: float | None,
                       effective_slots: int | None, wall_seconds: float | None,
                       measured_at: float | None = None) -> None:
        ts = time.time() if measured_at is None else float(measured_at)
        self.conn.execute(
            "INSERT OR REPLACE INTO job_metrics(job_id, attempt, outcome, peak_mem_mb, "
            "min_mem_free_pct, max_swapout_rate, peak_load, effective_slots, wall_seconds, measured_at) "
            "VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            (job_id, int(attempt), outcome, peak_mem_mb, min_mem_free_pct,
             max_swapout_rate, peak_load, effective_slots, wall_seconds, ts),
        )

    def job_metrics(self, job_id: str) -> list[dict]:
        rows = self.conn.execute(
            "SELECT * FROM job_metrics WHERE job_id=? ORDER BY attempt", (job_id,)
        ).fetchall()
        return [dict(row) for row in rows]

    def get_profile(self, profile_key: str) -> dict | None:
        row = self.conn.execute(
            "SELECT * FROM resource_profiles WHERE profile_key=?", (profile_key,)
        ).fetchone()
        return self._row(row)

    def _profile_stats(self, app_id: str, mode: str, worktree: str | None,
                       keep_samples: int, recent_peak_count: int) -> dict:
        where = (
            "j.app_id=? AND COALESCE(NULLIF(j.resolved_mode,''), j.mode)=? "
            "AND m.peak_mem_mb IS NOT NULL"
        )
        args: list = [app_id, mode]
        if worktree is not None:
            where += " AND j.worktree=?"
            args.append(worktree)
        completed = self.conn.execute(
            "SELECT m.peak_mem_mb FROM job_metrics m JOIN jobs j ON j.id=m.job_id "
            f"WHERE {where} AND m.outcome='completed' "
            "ORDER BY m.measured_at DESC, m.id DESC",
            args,
        ).fetchall()
        values = [float(row["peak_mem_mb"]) for row in completed]
        recent = self.conn.execute(
            "SELECT m.peak_mem_mb FROM job_metrics m JOIN jobs j ON j.id=m.job_id "
            f"WHERE {where} AND m.outcome IN ('completed','preempted') "
            "ORDER BY m.measured_at DESC, m.id DESC LIMIT ?",
            [*args, int(recent_peak_count)],
        ).fetchall()
        recent_values = [float(row["peak_mem_mb"]) for row in recent]
        return {
            "samples": len(values),
            "peak_mem_p90_mb": p90(values[:max(1, int(keep_samples))]) if values else 0.0,
            "peak_mem_max_mb": max(values) if values else 0.0,
            "recent_peak_mb": max(recent_values) if recent_values else 0.0,
        }

    def refresh_profiles(self, job: dict, *, keep_samples: int = 10,
                         recent_peak_count: int = 3, now: float | None = None) -> None:
        ts = time.time() if now is None else float(now)
        app_id = job["app_id"]
        mode = job.get("resolved_mode") or job["mode"]
        worktree = job["worktree"]
        keys = [
            (f"{app_id}:mode:{mode}", None),
            (f"{app_id}:{worktree_hash(worktree)}:{mode}", worktree),
        ]
        with self.transaction() as conn:
            for key, wt in keys:
                stats = self._profile_stats(app_id, mode, wt, keep_samples, recent_peak_count)
                conn.execute(
                    "INSERT OR REPLACE INTO resource_profiles(profile_key, samples, "
                    "peak_mem_p90_mb, peak_mem_max_mb, recent_peak_mb, updated_at) "
                    "VALUES (?, ?, ?, ?, ?, ?)",
                    (key, stats["samples"], stats["peak_mem_p90_mb"],
                     stats["peak_mem_max_mb"], stats["recent_peak_mb"], ts),
                )

    def record_metrics_and_profiles(self, job: dict, *, attempt: int, outcome: str,
                                    peak_mem_mb: float | None,
                                    min_mem_free_pct: float | None,
                                    max_swapout_rate: float | None,
                                    peak_load: float | None,
                                    effective_slots: int | None,
                                    wall_seconds: float | None,
                                    keep_samples: int = 10,
                                    recent_peak_count: int = 3,
                                    measured_at: float | None = None) -> None:
        ts = time.time() if measured_at is None else float(measured_at)
        with self.transaction() as conn:
            conn.execute(
                "INSERT OR REPLACE INTO job_metrics(job_id, attempt, outcome, peak_mem_mb, "
                "min_mem_free_pct, max_swapout_rate, peak_load, effective_slots, wall_seconds, measured_at) "
                "VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                (job["id"], int(attempt), outcome, peak_mem_mb, min_mem_free_pct,
                 max_swapout_rate, peak_load, effective_slots, wall_seconds, ts),
            )
        self.refresh_profiles(job, keep_samples=keep_samples,
                              recent_peak_count=recent_peak_count, now=ts)

    # ---------- daemon state / events ----------

    def daemon_state(self) -> dict | None:
        row = self.conn.execute("SELECT * FROM daemon_state WHERE id=1").fetchone()
        return self._row(row)

    def write_daemon_state(self, *, pid: int, worktree: str, started_at: float,
                           version: int, state: str, current_job: str = "",
                           resource_json: str = "", updated_at: float | None = None,
                           shutdown_clean: int = 0) -> None:
        ts = time.time() if updated_at is None else float(updated_at)
        with self.transaction() as conn:
            conn.execute(
                "INSERT OR REPLACE INTO daemon_state(id, pid, worktree, started_at, version, "
                "state, current_job, resource_json, updated_at, shutdown_clean) "
                "VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                (int(pid), worktree, float(started_at), int(version), state,
                 current_job, resource_json, ts, int(shutdown_clean)),
            )

    def update_daemon_state(self, *, now: float | None = None, **fields) -> None:
        allowed = {"state", "current_job", "resource_json", "updated_at", "shutdown_clean",
                   "pid", "worktree", "started_at", "version"}
        updates = {key: value for key, value in fields.items() if key in allowed}
        if now is not None:
            updates["updated_at"] = float(now)
        if "resource_json" in updates and not isinstance(updates["resource_json"], str):
            updates["resource_json"] = json.dumps(updates["resource_json"], ensure_ascii=False)
        if not updates:
            return
        cols = ", ".join(f"{key}=?" for key in updates)
        with self.transaction() as conn:
            conn.execute(f"UPDATE daemon_state SET {cols} WHERE id=1", [*updates.values()])

    def daemon_event(self, kind: str, message: str = "", now: float | None = None) -> None:
        ts = time.time() if now is None else float(now)
        with self.transaction() as conn:
            conn.execute(
                "INSERT INTO daemon_events(at, kind, message) VALUES (?, ?, ?)",
                (ts, kind, message),
            )

    def daemon_events(self, limit: int | None = None) -> list[dict]:
        if limit is None:
            rows = self.conn.execute(
                "SELECT * FROM daemon_events ORDER BY id").fetchall()
        else:
            rows = self.conn.execute(
                "SELECT * FROM (SELECT * FROM daemon_events ORDER BY id DESC LIMIT ?) ORDER BY id",
                (int(limit),),
            ).fetchall()
        return [dict(row) for row in rows]

    def last_daemon_event(self, kind: str) -> dict | None:
        row = self.conn.execute(
            "SELECT * FROM daemon_events WHERE kind=? ORDER BY id DESC LIMIT 1", (kind,)
        ).fetchone()
        return self._row(row)

    # ---------- prune ----------

    def prune(self, *, keep_jobs: int = 100, keep_daemon_events: int = 200,
              logs_dir: Path | str | None = None, log=None) -> dict:
        logger = log or (lambda msg: print(msg, file=sys.stderr))
        deleted_jobs: list[str] = []
        deleted_logs: list[str] = []
        with self.transaction() as conn:
            rows = conn.execute(
                f"SELECT id FROM jobs WHERE status IN {TERMINAL_SQL} "
                "ORDER BY finished_at DESC, id DESC LIMIT -1 OFFSET ?",
                (max(0, int(keep_jobs)),),
            ).fetchall()
            deleted_jobs = [row["id"] for row in rows]
            if deleted_jobs:
                placeholders = ",".join("?" for _ in deleted_jobs)
                conn.execute(f"DELETE FROM jobs WHERE id IN ({placeholders})", deleted_jobs)
            if keep_daemon_events > 0:
                conn.execute(
                    "DELETE FROM daemon_events WHERE id NOT IN "
                    "(SELECT id FROM daemon_events ORDER BY id DESC LIMIT ?)",
                    (int(keep_daemon_events),),
                )
        directory = Path(logs_dir) if logs_dir is not None else None
        if directory is not None:
            for job_id in deleted_jobs:
                path = directory / f"{job_id}.log"
                try:
                    path.unlink()
                    deleted_logs.append(job_id)
                except FileNotFoundError:
                    pass
                except OSError as exc:
                    logger(f"[queue] warning: 删除日志 {path} 失败：{exc}")
        return {"deleted_jobs": deleted_jobs, "deleted_logs": deleted_logs}


def self_test() -> int:
    import tempfile

    with tempfile.TemporaryDirectory() as tmp:
        db = Path(tmp) / "queue.db"
        with QueueStore(db) as store:
            first = store.enqueue(worktree="/w/a", mode="fast", app_id="app", runner="run.sh",
                                  request={}, resources={}, now=100.0)
            assert not first.deduplicated
            second = store.enqueue(worktree="/w/a", mode="fast", app_id="app", runner="run.sh",
                                   request={}, resources={}, now=101.0)
            assert second.deduplicated and second.id == first.id
            assert store.claim(first.id, resolved_mode="fast", effective_slots=1, now=102.0)
            done = store.finish(first.id, "succeeded", rc=0, now=103.0)
            assert done
            assert store.get_job(first.id)["status"] == "succeeded"
            store.cancel(first.id, now=104.0)
            assert store.get_job(first.id)["status"] == "succeeded"
        assert p90([1, 2, 3, 4, 5, 6, 7, 8, 9, 10]) == 9.0
        assert worktree_hash("/w/a") == worktree_hash("/w/a")
    print("[queue_store] self-test PASS")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args(argv)
    if args.self_test:
        return self_test()
    parser.print_help()
    return 0


if __name__ == "__main__":
    sys.exit(main())
