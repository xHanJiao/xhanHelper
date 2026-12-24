#!/usr/bin/env python3
"""UI 测试数据工厂：给自起测试后端 / 测试实例数据根造确定性数据。

只写两处，别处一律拒绝：

- `XHAN_UITEST_OUT/backend-data/xhan_helper.db`（`run_uitest.sh --ship/--regress` 的
  APP_ENV=test SQLite 库）；
- `~/Library/Application Support/xhanHelper-dev-<slug>/Books/`（测试实例本地书架）。

不碰 dev MySQL / prod SQLite / 正常 App 的数据根。文档 / 灵阅没有创建 API、书架没有
服务端接口，所以直接落库 / 落盘；账单也可走 API，但这里统一用同一套夹具。

CLI（调试用；测试里直接 import 调用）：

    python3 fixtures.py --auth <dev-auth.json> --slug uitest-probe --seed
    python3 fixtures.py --auth <dev-auth.json> --cleanup
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sqlite3
import sys
import uuid
from datetime import datetime, timedelta, timezone
from pathlib import Path

MARKER = "UITEST"
DB_NAME = "xhan_helper.db"
TEST_DATA_ROOT_PREFIX = "xhanHelper-dev-"


class FixtureGuardError(RuntimeError):
    """目标不是自起测试库 / 测试实例数据根：拒绝写入。"""


def _db_path() -> Path | None:
    out = os.environ.get("XHAN_UITEST_OUT")
    if not out:
        return None
    path = Path(out) / "backend-data" / DB_NAME
    return path if path.is_file() else None


def _guard_db(path: Path) -> Path:
    text = str(path).lower()
    if (
        path.name != DB_NAME
        or path.parent.name != "backend-data"
        or "uitest" not in text
    ):
        raise FixtureGuardError(f"拒绝写非测试库：{path}")
    return path


def connect() -> sqlite3.Connection:
    """连自起测试库；复用外部后端（无本地库）时抛 FixtureGuardError，调用方 skip。"""
    path = _db_path()
    if path is None:
        raise FixtureGuardError("没有自起测试库（XHAN_UITEST_OUT/backend-data）")
    conn = sqlite3.connect(_guard_db(path), timeout=10)
    conn.row_factory = sqlite3.Row
    return conn


def books_dir(slug: str) -> Path:
    """测试实例的本地书架目录（仅 uitest-* slug）。"""
    if "uitest" not in slug.lower():
        raise FixtureGuardError(f"拒绝写非测试实例书架：slug={slug!r}")
    root = Path.home() / "Library/Application Support" / f"{TEST_DATA_ROOT_PREFIX}{slug}"
    if "uitest" not in str(root).lower():
        raise FixtureGuardError(f"拒绝写非测试数据根：{root}")
    return root / "Books"


def list_books(slug: str) -> list[str]:
    """当前测试实例书架上的书 id（只读；给「有书/空态」分支断言用）。"""
    root = books_dir(slug)
    if not root.is_dir():
        return []
    return sorted(
        path.name for path in root.iterdir()
        if path.is_dir() and path.name.startswith("uitest-book-")
    )


def _now_iso(delta: timedelta = timedelta()) -> str:
    # glebarez/sqlite 落库格式：YYYY-MM-DD HH:MM:SS.ffffff+08:00
    return (datetime.now().astimezone() + delta).isoformat(sep=" ", timespec="microseconds")


def _swift_iso(delta: timedelta = timedelta()) -> str:
    # BookStore 用 JSONDecoder .iso8601（不带毫秒）
    return (datetime.now(timezone.utc) + delta).strftime("%Y-%m-%dT%H:%M:%SZ")


def user_id_from_auth(path: str | Path) -> str:
    return json.loads(Path(path).read_text(encoding="utf-8"))["user_id"]


# ---------------------------------------------------------------- 账单


BILL_PRESETS = [
    ("UITEST早餐豆浆", 8.0, "餐饮", "餐饮", "现金", "uitest", ""),
    ("UITEST午餐外卖", 35.0, "餐饮", "外卖", "现金", "uitest", ""),
    ("UITEST地铁通勤", 6.0, "交通", "地铁", "现金", "uitest", ""),
    ("UITEST房租", 3200.0, "居住", "房租", "公积金", "uitest", "月度固定支出"),
    ("UITEST药品", 58.5, "医疗", "买药", "现金", "配偶", "换季常备药"),
    ("UITEST长备注项目", 128.0, "学习", "驾照培训", "现金", "uitest", "这条备注刻意写得很长，" * 12),
]


def seed_bills(conn: sqlite3.Connection, user_id: str, count: int = 6) -> list[dict]:
    """按预设种账单；count 超出预设时循环补到目标条数（分页测试用）。"""
    rows = []
    today = datetime.now().astimezone().date()
    for i in range(count):
        item, amount, c1, c2, pay, owner, remark = BILL_PRESETS[i % len(BILL_PRESETS)]
        uid = str(uuid.uuid4())
        title = f"{MARKER}-{item}-{i + 1:02d}"
        when = _now_iso(timedelta(days=-(i % 28)))
        conn.execute(
            """
            INSERT INTO bills
              (id, user_id, item, amount, category1, category2, consume_type, date,
               pay_type, owner, remark, status, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, '一次性', ?, ?, ?, ?, 1, ?, ?)
            """,
            (uid, user_id, title, amount, c1, c2,
             (today - timedelta(days=i % 28)).isoformat(), pay, owner, remark, when, when),
        )
        rows.append({"id": uid, "item": title, "amount": amount, "date": when[:10]})
    conn.commit()
    return rows


# ---------------------------------------------------------------- 文档


def seed_documents(
    conn: sqlite3.Connection,
    user_id: str,
    *,
    finished: int = 1,
    internal: int = 1,
    trash: int = 1,
) -> list[dict]:
    """成品 / 底稿 / 回收站文档；每篇正文带唯一标记，供 UI 断言。"""
    stamp = uuid.uuid4().hex[:8]
    rows: list[dict] = []
    idx = 0
    for audience, n, status in (
        ("finished", finished, 0),
        ("internal", internal, 0),
        ("finished", trash, 1),
    ):
        for _ in range(n):
            idx += 1
            uid = str(uuid.uuid4())
            title = f"{MARKER}-文档{idx:02d}-{stamp}"
            body_marker = f"UITEST_DOC_BODY_{stamp}_{idx}"
            content = (
                f"# {title}\n\n{body_marker}\n\n"
                + "\n".join(f"第 {line} 行：UI 测试正文。" for line in range(1, 21))
            )
            when = _now_iso(timedelta(minutes=-idx))
            conn.execute(
                """
                INSERT INTO documents
                  (id, user_id, title, content, tags, audience, status,
                   conversation_id, created_at, updated_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)
                """,
                (uid, user_id, title, content, f"{MARKER.lower()},fixture",
                 audience, status, when, when),
            )
            rows.append({
                "id": uid, "title": title, "content": content,
                "audience": audience, "status": status,
                "body_marker": body_marker,
            })
    conn.commit()
    return rows


# ---------------------------------------------------------------- 灵阅


def seed_artifacts(
    conn: sqlite3.Connection,
    user_id: str,
    *,
    count: int = 2,
    conversation_id: str = "",
) -> list[dict]:
    stamp = uuid.uuid4().hex[:8]
    rows: list[dict] = []
    for i in range(count):
        uid = str(uuid.uuid4())
        title = f"{MARKER}-灵阅{i + 1:02d}-{stamp}"
        summary = f"UI 测试页面摘要 {stamp}-{i}"
        body = (
            f"<!doctype html><html><head><meta charset='utf-8'><title>{title}</title></head>"
            f"<body><h1>{title}</h1><p data-testid='uitest-artifact'>{summary}</p></body></html>"
        )
        when = _now_iso(timedelta(minutes=-(i + 1)))
        conn.execute(
            """
            INSERT INTO artifacts
              (id, user_id, conversation_id, title, summary, tags, html, source_html,
               share_token, created_at, deleted_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, NULL)
            """,
            (uid, user_id, conversation_id, title, summary, f"{MARKER.lower()},fixture",
             body, body, when),
        )
        rows.append({"id": uid, "title": title, "summary": summary})
    conn.commit()
    return rows


# ---------------------------------------------------------------- 记忆


def seed_memories(conn: sqlite3.Connection, user_id: str, *, count: int = 1) -> list[dict]:
    """普通记忆：正文以 UITEST 开头，供 push_card 卡片断言与 cleanup 识别。"""
    stamp = uuid.uuid4().hex[:8]
    rows: list[dict] = []
    for i in range(count):
        uid = str(uuid.uuid4())
        topic = f"主题{i + 1}{stamp[:4]}"
        content = f"UITEST 记忆正文 {stamp}-{i}：喜欢周末整理旅行手账。"
        when = _now_iso(timedelta(minutes=-(i + 1)))
        conn.execute(
            """
            INSERT INTO user_memories
              (id, user_id, memory_key, content_hash, memory_value, topic, tags,
               source, rating, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, 'conversation', 0, ?, ?)
            """,
            (uid, user_id, topic, uuid.uuid4().hex, content, topic,
             f"{MARKER.lower()},fixture", when, when),
        )
        rows.append({"id": uid, "topic": topic, "content": content})
    conn.commit()
    return rows


# ---------------------------------------------------------------- 备忘


def seed_reminders(conn: sqlite3.Connection, user_id: str, *, count: int = 2) -> list[dict]:
    stamp = uuid.uuid4().hex[:6]
    rows: list[dict] = []
    for i in range(count):
        uid = str(uuid.uuid4())
        overdue = i % 2 == 0
        deadline = _now_iso(timedelta(days=-1 if overdue else 1))
        content = f"{MARKER}-备忘{i + 1}-{stamp}"
        conn.execute(
            """
            INSERT INTO reminders
              (id, user_id, conversation_id, content, deadline, recurrence_rule, status,
               notification_title, notification_body, trigger_message, trigger_message_msg_id,
               acknowledged_at, mentioned_at, created_at, updated_at)
            VALUES (?, ?, '', ?, ?, '', 'pending', '', '', '', '',
                    '1970-01-01 00:00:00+00:00', '1970-01-01 00:00:00+00:00', ?, ?)
            """,
            (uid, user_id, content, deadline, deadline, deadline),
        )
        rows.append({"id": uid, "content": content, "overdue": overdue})
    conn.commit()
    return rows


# ---------------------------------------------------------------- 会话


def seed_conversations(conn: sqlite3.Connection, user_id: str, *, count: int = 2) -> list[dict]:
    stamp = uuid.uuid4().hex[:6]
    rows: list[dict] = []
    for i in range(count):
        uid = str(uuid.uuid4())
        title = f"{MARKER}-会话{i + 1}-{stamp}"
        when = _now_iso(timedelta(minutes=-(i + 1)))
        conn.execute(
            """
            INSERT INTO conversations
              (id, user_id, title, is_deleted, is_default, last_extracted_msg_id,
               last_extracted_at, agent_id, parent_id, mode, extra, pinned_at,
               created_at, updated_at)
            VALUES (?, ?, ?, 0, 0, NULL, NULL, NULL, NULL, 'work',
                    '{"used_tool_ids":[]}', NULL, ?, ?)
            """,
            (uid, user_id, title, when, when),
        )
        for j, (role, text) in enumerate((
            ("user", f"{MARKER} 会话 {i + 1} 用户消息 {stamp}"),
            ("assistant", f"{MARKER} 会话 {i + 1} 助手回复 {stamp}"),
        )):
            conn.execute(
                """
                INSERT INTO messages
                  (id, conversation_id, user_id, role, content, is_internal,
                   is_sub_agent, status, created_at)
                VALUES (?, ?, ?, ?, ?, 0, 0, 1, ?)
                """,
                (str(uuid.uuid4()), uid, user_id, role, text,
                 _now_iso(timedelta(minutes=-(i + 1), seconds=j))),
            )
        rows.append({"id": uid, "title": title})
    conn.commit()
    return rows


def seed_fork_rewind_conversation(conn: sqlite3.Connection, user_id: str) -> dict:
    """两轮对话 + tool 轮：供消息菜单（fork/rewind）UI 基线断言。

    消息顺序固定（created_at 递增）：user1 → assistant1(tool_calls) → tool1 →
    user2 → assistant2；返回会话与各消息 id。直写测试库，仅用于 UI 测试实例。
    """
    stamp = uuid.uuid4().hex[:8]
    cid = str(uuid.uuid4())
    title = f"{MARKER}-分叉会话-{stamp}"

    def when(seconds_offset: int) -> str:
        return _now_iso(timedelta(seconds=seconds_offset))

    user1 = f"{MARKER} 第 1 轮用户问 {stamp}"
    assistant1 = f"{MARKER} 第 1 轮助手答 {stamp}"
    tool1 = f"{MARKER} 第 1 轮工具结果 {stamp}"
    user2 = f"{MARKER} 第 2 轮用户问 {stamp}"
    assistant2 = f"{MARKER} 第 2 轮助手答 {stamp}"
    created = when(-300)
    updated = when(-196)
    conn.execute(
        """
        INSERT INTO conversations
          (id, user_id, title, is_deleted, is_default, last_extracted_msg_id,
           last_extracted_at, agent_id, parent_id, mode, extra, pinned_at,
           created_at, updated_at)
        VALUES (?, ?, ?, 0, 0, NULL, NULL, NULL, NULL, 'work',
                '{"used_tool_ids":[]}', NULL, ?, ?)
        """,
        (cid, user_id, title, created, updated),
    )
    # 单轮 tool 调用：assistant1 带 tool_calls_json，tool1 是对应内部工具结果
    # （前端分页排除 role=tool；对 user2 做 exclusive rewind 时更早的 tool1 保持 status=1）。
    call_id = f"call_{stamp}"
    calls = f'[{{"id":"{call_id}","type":"function","function":{{"name":"datetime__now","arguments":"{{}}"}}}}]'
    rows = [
        (str(uuid.uuid4()), "user", user1, -300, None, None, 0),
        (str(uuid.uuid4()), "assistant", assistant1, -298, calls, None, 0),
        (str(uuid.uuid4()), "tool", tool1, -297, None, call_id, 1),
        (str(uuid.uuid4()), "user", user2, -200, None, None, 0),
        (str(uuid.uuid4()), "assistant", assistant2, -198, None, None, 0),
    ]
    for msg_id, role, content, offset, tool_calls, tool_call_id, is_internal in rows:
        conn.execute(
            """
            INSERT INTO messages
              (id, conversation_id, user_id, role, content, tool_calls_json,
               tool_call_id, is_internal, is_sub_agent, status, created_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 1, ?)
            """,
            (msg_id, cid, user_id, role, content, tool_calls, tool_call_id,
             is_internal, when(offset)),
        )
    # 按位置命名（role 有重复 user/assistant）
    labels = ("user1", "assistant1", "tool1", "user2", "assistant2")
    out = {label: row[0] for label, row in zip(labels, rows)}
    conn.commit()
    return {
        "id": cid,
        "title": title,
        "message_ids": out,
        "texts": {
            "user1": user1,
            "assistant1": assistant1,
            "tool1": tool1,
            "user2": user2,
            "assistant2": assistant2,
        },
    }


# ---------------------------------------------------------------- 书架（本地）


BOOK_TEXT = "UITEST_BOOK_BODY_{stamp}"


def seed_books(slug: str, *, stamp: str | None = None) -> list[dict]:
    """两本最小可读书：一本未读、一本有进度；正文带唯一标记。"""
    stamp = stamp or uuid.uuid4().hex[:8]
    root = books_dir(slug)
    root.mkdir(parents=True, exist_ok=True)
    # 每次种书先清掉上一批同前缀书，避免上次中断留下的目录混进本次首页/书架。
    for old in root.iterdir():
        if old.is_dir() and old.name.startswith("uitest-book-"):
            shutil.rmtree(old, ignore_errors=True)
    rows: list[dict] = []
    for i, with_progress in enumerate((False, True)):
        book_id = f"uitest-book-{stamp}-{i}"
        book_dir = root / book_id
        content_dir = book_dir / "content"
        content_dir.mkdir(parents=True, exist_ok=True)
        body_marker = BOOK_TEXT.format(stamp=stamp) + f"_{i}"
        chapter = (
            "<!doctype html><html><head><meta charset='utf-8'><title>第一章</title></head>"
            f"<body><h1>第一章</h1><p id='uitest-book'>{body_marker}</p></body></html>"
        )
        (content_dir / "chapter1.xhtml").write_text(chapter, encoding="utf-8")
        imported = _swift_iso(timedelta(minutes=-(i + 1)))
        meta = {
            "id": book_id,
            "title": f"{MARKER} 样书 {i + 1}",
            "author": "UI 测试",
            "language": "zh",
            "chapterCount": 1,
            "chapters": [{
                "index": 0, "href": "chapter1.xhtml", "title": "第一章",
                "charCount": len(body_marker),
            }],
            "toc": [],
            "coverFile": None,
            "sourceBytes": len(chapter.encode()),
            "sourceSHA256": f"{stamp}{i}".ljust(64, "0")[:64],
            "importedAt": imported,
            "parserVersion": 5,
        }
        percent = None
        if with_progress:
            offset = max(1, len(body_marker) // 2)
            percent = round(offset / max(1, len(body_marker)) * 100)
            meta["progress"] = {
                "chapterIndex": 0,
                "sectionIndex": 0,
                "offset": offset,
                "updatedAt": _swift_iso(),
            }
        (book_dir / "meta.json").write_text(
            json.dumps(meta, ensure_ascii=False, sort_keys=True, indent=2),
            encoding="utf-8",
        )
        rows.append({
            "id": book_id, "title": meta["title"], "body_marker": body_marker,
            "progress": meta.get("progress"), "percent": percent,
        })
    return rows


def cleanup_books(slug: str) -> int:
    root = books_dir(slug)
    if not root.is_dir():
        return 0
    removed = 0
    for path in root.iterdir():
        if path.is_dir() and path.name.startswith("uitest-book-"):
            shutil.rmtree(path, ignore_errors=True)
            removed += 1
    return removed


# ---------------------------------------------------------------- 汇总


def cleanup(conn: sqlite3.Connection, user_id: str) -> dict:
    """删掉带 MARKER 的夹具行（只动本用户、只动夹具）。"""
    counts = {}
    tables = {
        "documents": ("title",),
        "artifacts": ("title",),
        "bills": ("item",),
        "user_memories": ("memory_value",),
        "reminders": ("content",),
    }
    for table, (column,) in tables.items():
        cur = conn.execute(
            f"DELETE FROM {table} WHERE user_id = ? AND {column} LIKE ?",
            (user_id, f"{MARKER}%"),
        )
        counts[table] = cur.rowcount
    ids = [row[0] for row in conn.execute(
        "SELECT id FROM conversations WHERE user_id = ? AND title LIKE ?",
        (user_id, f"{MARKER}%"),
    )]
    if ids:
        conn.executemany("DELETE FROM messages WHERE conversation_id = ?", [(i,) for i in ids])
        conn.executemany("DELETE FROM conversations WHERE id = ?", [(i,) for i in ids])
    counts["conversations"] = len(ids)
    conn.commit()
    return counts


def seed_all(conn: sqlite3.Connection, user_id: str, slug: str) -> dict:
    return {
        "bills": seed_bills(conn, user_id, count=6),
        "documents": seed_documents(conn, user_id),
        "artifacts": seed_artifacts(conn, user_id),
        "reminders": seed_reminders(conn, user_id),
        "conversations": seed_conversations(conn, user_id),
        "books": seed_books(slug),
    }


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--auth", required=True, help="dev-auth.json")
    parser.add_argument("--slug", default=os.environ.get("XHAN_UITEST_SLUG", "uitest-probe"))
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--seed", action="store_true")
    group.add_argument("--cleanup", action="store_true")
    args = parser.parse_args()

    user_id = user_id_from_auth(args.auth)
    try:
        conn = connect()
    except FixtureGuardError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    with conn:
        if args.cleanup:
            print(json.dumps(cleanup(conn, user_id), ensure_ascii=False))
            print(f"==> 清掉书架 {cleanup_books(args.slug)} 本")
            return 0
        data = seed_all(conn, user_id, args.slug)
    print(json.dumps({
        key: (len(value) if isinstance(value, list) else value)
        for key, value in data.items()
    }, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(main())
