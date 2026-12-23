#!/bin/bash
# 上下文治理（只认 compaction 检查点）+ 通用后处理水位（conversation_idle / postprocess_states）L3 冒烟
#
# 独立临时配置 + 临时文件 SQLite + 本地脚本化 mock LLM/Embedding，真实二进制走真实路由/认证/SSE/cron ticker。
# 不碰 prod 本地 SQLite，不读 server/.env，不依赖外网 key；trap 清理全部临时文件与进程。
#
# 覆盖 T-SMOKE-01..11（升级迁移在独立临时库 + 删除 marker 模拟升级前库；空闲处理用 sqlite 把 process_at 改到过去）。
# 用法: cd server && bash scripts/api-test-context-compaction.sh
set -u

cd "$(dirname "$0")/.." || exit 1

PORT=18086
MOCK_PORT=18801
BASE_URL="http://127.0.0.1:$PORT"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/xhan-ctx-compaction-smoke.XXXXXX")" || exit 1
CONF_DIR="$WORK/conf"
DB="$WORK/main.db"
BIN="$WORK/xhan-helper"
MOCK_LOG="$WORK/mock_requests.jsonl"
MOCK_SCRIPT="$WORK/mock_llm.py"
VERIFY_SCRIPT="$WORK/verify.py"
PASS=0
FAIL=0
SERVER_PID=""
MOCK_PID=""
SERVER_LOG="$WORK/server.log"

green() { echo -e "\033[32m$*\033[0m"; }
red()   { echo -e "\033[31m$*\033[0m"; }
pass() { green "  ✅ $1"; PASS=$((PASS + 1)); }
fail() { red "  ❌ $1"; [ -n "${2:-}" ] && red "     $2"; FAIL=$((FAIL + 1)); }

run_verify() {
    local desc="$1"; shift
    if python3 "$VERIFY_SCRIPT" "$@" > "$WORK/verify.out" 2>&1; then
        pass "$desc"
    else
        fail "$desc" "$(head -c 1500 "$WORK/verify.out")"
    fi
}

wait_verify() {
    local desc="$1" timeout="$2"; shift 2
    local i=0
    while [ "$i" -lt "$timeout" ]; do
        if python3 "$VERIFY_SCRIPT" "$@" > "$WORK/verify.out" 2>&1; then
            pass "$desc"
            return 0
        fi
        sleep 1
        i=$((i + 1))
    done
    fail "$desc" "等待 ${timeout}s 超时: $(head -c 1200 "$WORK/verify.out")"
    return 1
}

sqlq() { sqlite3 -cmd ".timeout 5000" "$DB" "$1"; }
sqlq_db() { local db="$1"; shift; sqlite3 -cmd ".timeout 5000" "$db" "$1"; }
wait_pending_idle() {
    local db="$1" conv="$2" i=0
    while [ "$i" -lt 50 ]; do
        local n
        n=$(sqlite3 -cmd ".timeout 5000" "$db" "select count(*) from delayed_tasks where task_type='conversation_idle' and status='pending' and task_meta like '%$conv%';")
        [ "$n" -ge 1 ] && return 0
        sleep 0.2
        i=$((i + 1))
    done
    return 1
}
force_idle_due() {
    local db="$1" like="$2"
    python3 - "$db" "$like" <<'PY'
import sqlite3, sys
db, like = sys.argv[1], sys.argv[2]
con = sqlite3.connect(db, timeout=5)
con.execute("PRAGMA busy_timeout=5000")
# 固定无小数微秒的过去时间：与 Go sqlite 驱动绑定 time.Time 的格式逐字节一致（MarkDoneIfUnchanged 依赖精确等值）
cur = con.execute("update delayed_tasks set process_at=? where task_type='conversation_idle' and status='pending' and task_meta like ?", ("2000-01-01 00:00:00+08:00", like))
con.commit()
if cur.rowcount < 1:
    raise SystemExit(f"force_idle_due matched 0 rows like={like}")
PY
}

stop_server() {
    if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" 2>/dev/null; then
        kill "$SERVER_PID" 2>/dev/null
        wait "$SERVER_PID" 2>/dev/null
    fi
    SERVER_PID=""
}

cleanup() {
    stop_server
    if [ -n "$MOCK_PID" ] && kill -0 "$MOCK_PID" 2>/dev/null; then
        kill "$MOCK_PID" 2>/dev/null
        wait "$MOCK_PID" 2>/dev/null
    fi
    rm -rf "$WORK"
    echo ""
    echo "清理：临时配置 / 二进制 / SQLite / mock 进程 / 请求日志已删除"
}
trap cleanup EXIT

for p in "$PORT" "$MOCK_PORT"; do
    if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
        red "端口 $p 已被占用，先清掉再跑："
        lsof -nP -iTCP:"$p" -sTCP:LISTEN
        exit 1
    fi
done

echo "【0】准备临时配置 / 脚本化 mock / 编译二进制"
mkdir -p "$CONF_DIR" "$WORK/images"
cp conf/config.yaml "$CONF_DIR/config.yaml"

# write_env_config <env> <db_path> <disable_background_tasks> <chat_yaml_block>
write_env_config() {
    local env="$1" dbpath="$2" bg="$3" chat_block="$4"
    cat > "$CONF_DIR/config.$env.yaml" <<EOF
server:
  port: $PORT
  registration_enabled: true
  disable_background_tasks: $bg
db:
  driver: sqlite
  database: $dbpath
chat:
$chat_block
compaction:
  threshold_tokens: 100000000
  keep_tokens: 20
  max_output_tokens: 2048
storage:
  image_dir: $WORK/images
llm:
  model: mock-flash
  strong_model: mock-strong
  base_url: http://127.0.0.1:$MOCK_PORT
  api_key: placeholder-llm-key
llm_bg:
  model: mock-flash
  strong_model: mock-strong
  base_url: http://127.0.0.1:$MOCK_PORT
  api_key: placeholder-llm-key
embedding:
  base_url: http://127.0.0.1:$MOCK_PORT
  model: mock-embedding
  api_key: placeholder-embedding-key
EOF
}
write_env_config ctxsmoke "$DB" false "  idle_postprocess_minutes: 1"
write_env_config ctxupgrade "$WORK/upgrade.db" false "  idle_postprocess_minutes: 1"
write_env_config ctxsmokeoff "$WORK/off.db" true "  idle_postprocess_minutes: 1"
write_env_config ctxlegacy "$WORK/legacy.db" false "  session_gap_minutes: 45"

cat > "$MOCK_SCRIPT" <<'PY'
import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = int(sys.argv[1])
LOG_PATH = sys.argv[2]
LOCK = threading.Lock()

SUMMARY = "\n".join([
    "## Objective",
    "SMOKE-MOCK-COMPACT-SUMMARY",
    "## Requirements",
    "保留需求",
    "## Decisions",
    "保留决策",
    "## Work State",
    "已完成/进行中/阻塞",
    "## Next Move",
    "下一步",
    "## Relevant Files",
    "相关文件",
    "## Important Context",
    "重要上下文",
])

PLAN = '{"assignments":[],"new_events":[],"event_updates":[],"merge":[]}'


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def log_message(self, *args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        raw = self.rfile.read(length)
        try:
            body = json.loads(raw.decode("utf-8"))
        except Exception:
            body = {"_raw": raw.decode("utf-8", "replace")}

        if "embedding" in self.path:
            with LOCK:
                with open(LOG_PATH, "a", encoding="utf-8") as f:
                    f.write(json.dumps({"path": self.path, "stream": False, "body": {"_embedding": True}}, ensure_ascii=False) + "\n")
            data = json.dumps({"data": {"embedding": [0.001] * 1024}}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return

        if self.path.endswith("/chat/completions"):
            with LOCK:
                with open(LOG_PATH, "a", encoding="utf-8") as f:
                    f.write(json.dumps({"path": self.path, "stream": bool(body.get("stream")), "body": body}, ensure_ascii=False) + "\n")
                    f.flush()
            if body.get("stream"):
                chunks = [
                    'data: {"id":"mock","choices":[{"index":0,"delta":{"content":"SMOKE-MOCK-REPLY"},"finish_reason":null}]}\n\n',
                    'data: {"id":"mock","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_cache_hit_tokens":2,"prompt_cache_miss_tokens":8}}\n\n',
                    'data: [DONE]\n\n',
                ]
                data = "".join(chunks).encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Cache-Control", "no-cache")
                self.end_headers()
                self.wfile.write(data)
                self.wfile.flush()
                return

            msgs = body.get("messages", [])
            sys_prompt = ""
            last_user = ""
            all_text = []
            for m in msgs:
                c = m.get("content", "")
                if isinstance(c, list):
                    c = json.dumps(c, ensure_ascii=False)
                all_text.append(c)
                if m.get("role") == "system" and not sys_prompt:
                    sys_prompt = c
                if m.get("role") == "user":
                    last_user = c
            if "结构化摘要" in last_user or "七个二级标题" in last_user:
                content = SUMMARY
            elif "用户画像提取助手" in sys_prompt:
                content = '{"称呼":["SMOKE用户"]}'
            elif "事件拼装" in sys_prompt:
                content = PLAN
            elif any("<profile_extraction" in x for x in all_text):
                if "SMOKE-THIRD" in last_user:
                    content = '{"职业阶段":["工程师"]}'
                else:
                    content = "{}"
            else:
                content = "{}"
            data = json.dumps({
                "id": "mock",
                "choices": [{"index": 0, "message": {"role": "assistant", "content": content}, "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 100, "completion_tokens": 50, "total_tokens": 150},
            }, ensure_ascii=False).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return

        self.send_response(404)
        self.end_headers()


ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
PY

cat > "$VERIFY_SCRIPT" <<'PY'
import json
import os
import re
import sqlite3
import sys
import time
from datetime import datetime, timezone


def fail(msg):
    print(msg)
    sys.exit(1)


def db_conn(path):
    con = sqlite3.connect(path)
    con.row_factory = sqlite3.Row
    return con


def parse_ts(s):
    if isinstance(s, (int, float)):
        return float(s)
    s = str(s).strip()
    try:
        return float(s)
    except ValueError:
        pass
    t = s.replace("Z", "+00:00")
    if " " in t and "T" not in t:
        t = t.replace(" ", "T", 1)
    t = re.sub(r"\.(\d+)", lambda m: "." + (m.group(1) + "000000")[:6], t)
    try:
        dt = datetime.fromisoformat(t)
    except Exception:
        fail(f"无法解析时间: {s!r}")
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.timestamp()


def load_records(path):
    recs = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                recs.append(json.loads(line))
    return recs


def parse_sse(path):
    raw = open(path, encoding="utf-8").read().replace("\r\n", "\n")
    frames = []
    for block in raw.split("\n\n"):
        if not block.strip():
            continue
        event = ""
        data_lines = []
        for line in block.split("\n"):
            if line.startswith(":"):
                continue
            if line.startswith("event: "):
                event = line[len("event: "):]
            elif line.startswith("data: "):
                data_lines.append(line[len("data: "):])
            elif line.startswith("data:"):
                data_lines.append(line[len("data:"):])
        if event:
            frames.append((event, "\n".join(data_lines)))
    return frames


def user_contents(rec):
    return [m.get("content", "") for m in rec["body"].get("messages", []) if m.get("role") == "user"]


def all_contents(rec):
    out = []
    for m in rec["body"].get("messages", []):
        c = m.get("content", "")
        if isinstance(c, list):
            c = json.dumps(c, ensure_ascii=False)
        out.append(c)
    return out


def system_prompt(rec):
    for m in rec["body"].get("messages", []):
        if m.get("role") == "system":
            c = m.get("content", "")
            if isinstance(c, list):
                c = json.dumps(c, ensure_ascii=False)
            return c
    return ""


def cmd_sse(path, conv_id):
    frames = parse_sse(path)
    names = [f[0] for f in frames]
    if "meta" not in names or "done" not in names:
        fail(f"SSE missing meta/done: {names}")
    if "error" in names:
        fail(f"SSE has error frame: {frames}")
    meta = json.loads([f[1] for f in frames if f[0] == "meta"][0])
    if not meta.get("turn_id") or meta.get("conversation_id") != conv_id:
        fail(f"meta payload wrong: {meta}")
    reply = "".join(json.loads(d).get("delta", "") for ev, d in frames if ev == "message")
    if reply != "SMOKE-MOCK-REPLY":
        fail(f"SSE reply={reply!r}")
    done = json.loads([f[1] for f in frames if f[0] == "done"][0])
    if done.get("conversation_id") != conv_id or not done.get("message_id") or not done.get("user_message_id"):
        fail(f"done payload wrong: {done}")


def cmd_marker_only(db):
    con = db_conn(db)
    rows = con.execute("select consumer, scope_type, scope_id from postprocess_states").fetchall()
    if len(rows) != 1:
        fail(f"expected marker only, got {[tuple(r) for r in rows]}")
    r = rows[0]
    if r["consumer"] != "_migration" or r["scope_type"] != "global" or r["scope_id"] != "postprocess_v1":
        fail(f"marker wrong: {tuple(r)}")


def cmd_marker(db):
    con = db_conn(db)
    cnt = con.execute("select count(*) from postprocess_states where consumer='_migration' and scope_type='global' and scope_id='postprocess_v1'").fetchone()[0]
    if cnt != 1:
        fail(f"marker count={cnt}")


def cmd_idle_task(db, conv, lo, hi):
    con = db_conn(db)
    rows = con.execute("select * from delayed_tasks where task_type='conversation_idle'").fetchall()
    matched = []
    for r in rows:
        meta = json.loads(r["task_meta"] or "{}")
        if meta.get("conv_id") == conv:
            matched.append((r, meta))
    if len(matched) != 1:
        fail(f"expected 1 conversation_idle task for {conv}, got {len(matched)}: {[(dict(r), m) for r, m in matched]}")
    r, meta = matched[0]
    if r["status"] != "pending":
        fail(f"task status={r['status']} want pending")
    if set(meta.keys()) != {"conv_id"}:
        fail(f"meta keys={sorted(meta.keys())} want only conv_id")
    diff = parse_ts(r["process_at"]) - time.time()
    if not (lo <= diff <= hi):
        fail(f"process_at diff={diff:.1f}s want [{lo},{hi}]")


def cmd_chat_extra(db, conv, prefix):
    con = db_conn(db)
    rows = con.execute("select id, content, extra from messages where conversation_id=? and role='user' and content like ? order by created_at desc limit 5", (conv, prefix + "%")).fetchall()
    if not rows:
        fail(f"no user message {prefix!r} in {conv}")
    extra = json.loads(rows[0]["extra"] or "{}")
    for bad in ("window_size", "session_start_msg_id"):
        if bad in extra:
            fail(f"new user message extra must not contain {bad}: {extra}")
    if extra.get("envelope_v") != 1:
        fail(f"new user message envelope_v wrong: {extra}")


def cmd_last_stream_no_legacy(log_path, required, forbidden):
    recs = [r for r in load_records(log_path) if r.get("stream") is True]
    if not recs:
        fail("no stream chat request")
    rec = recs[-1]
    users = user_contents(rec)
    current = users[-1] if users else ""
    all_text = "\n".join(all_contents(rec))
    for bad in ("<recent", "<summaries"):
        if bad in current:
            fail(f"current user must not inject {bad}: {current[:400]}")
    for req in [x for x in required.split("|") if x]:
        if req not in all_text:
            fail(f"stream history missing {req!r}")
    for bad in [x for x in forbidden.split("|") if x]:
        if bad in all_text:
            fail(f"stream history must not contain {bad!r}")


def cmd_profile_request(log_path, required, forbidden):
    recs = [r for r in load_records(log_path) if r.get("stream") is False and not r["body"].get("_embedding")]
    target = None
    for r in recs:
        if any("<profile_extraction" in c for c in all_contents(r)):
            target = r
    if target is None:
        fail("no profile_extraction request found")
    all_text = "\n".join(all_contents(target))
    for req in [x for x in required.split("|") if x]:
        if req not in all_text:
            fail(f"profile request missing {req!r}")
    for bad in [x for x in forbidden.split("|") if x]:
        if bad in all_text:
            fail(f"profile request must not contain {bad!r}")


def cmd_idle_done_with_states(db, conv, user):
    con = db_conn(db)
    rows = con.execute("select * from delayed_tasks where task_type='conversation_idle'").fetchall()
    ours = [r for r in rows if json.loads(r["task_meta"] or "{}").get("conv_id") == conv]
    if not any(r["status"] == "done" for r in ours):
        task_info = [(r["status"], r["retry_count"], r["process_at"]) for r in ours]
        state_info = [tuple(x) for x in con.execute("select consumer,scope_type,scope_id,last_error from postprocess_states").fetchall()]
        fail(f"no done idle task for {conv}: tasks={task_info} states={state_info}")
    if any(r["status"] == "pending" for r in ours):
        fail(f"idle task still pending for {conv}")
    p = con.execute("select cursor from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id=?", (conv,)).fetchone()
    if p is None or not p["cursor"]:
        fail(f"profile_extract state missing/empty for {conv}: {dict(p) if p else None}")
    e = con.execute("select cursor from postprocess_states where consumer='event_assemble' and scope_type='user' and scope_id=?", (user,)).fetchone()
    if e is None:
        fail(f"event_assemble state missing for {user}")


def cmd_fact(db, user, field, value, evidence):
    con = db_conn(db)
    rows = con.execute("select value, status, evidence_count from user_profile_facts where user_id=? and field=? and status='active'", (user, field)).fetchall()
    if len(rows) != 1 or rows[0]["value"] != value:
        fail(f"fact {field} want {value!r}, got {[tuple(r) for r in rows]}")
    if evidence and rows[0]["evidence_count"] != int(evidence):
        fail(f"fact {field} evidence_count={rows[0]['evidence_count']} want {evidence}")


def cmd_fact_count(db, user, want):
    con = db_conn(db)
    cnt = con.execute("select count(*) from user_profile_facts where user_id=? and status='active'", (user,)).fetchone()[0]
    if cnt != int(want):
        fail(f"active facts count={cnt} want {want}")


def cmd_ephemeral_purged(db, conv, user):
    con = db_conn(db)
    if con.execute("select count(*) from conversations where id=?", (conv,)).fetchone()[0] != 0:
        fail(f"ephemeral conversation row {conv} not physically deleted")
    if con.execute("select count(*) from messages where conversation_id=?", (conv,)).fetchone()[0] != 0:
        fail(f"ephemeral messages for {conv} not purged")
    if con.execute("select count(*) from postprocess_states where scope_type='conversation' and scope_id=?", (conv,)).fetchone()[0] != 0:
        fail(f"ephemeral conversation states for {conv} not purged")
    if con.execute("select count(*) from user_memories where source_conv_id=?", (conv,)).fetchone()[0] != 0:
        fail(f"ephemeral memories for {conv} not purged")
    if con.execute("select count(*) from postprocess_states where consumer='event_assemble' and scope_type='user' and scope_id=?", (user,)).fetchone()[0] != 1:
        fail(f"user-level event state for {user} must be preserved")
    rows = con.execute("select status, task_meta from delayed_tasks where task_type='ephemeral_purge'").fetchall()
    ours = [r for r in rows if json.loads(r["task_meta"] or "{}").get("conv_id") == conv]
    if not any(r["status"] == "done" for r in ours):
        fail(f"no done ephemeral_purge task for {conv}: {[r['status'] for r in ours]}")


def cmd_old_migration(db, user):
    con = db_conn(db)
    # 普通 pending session_end 转换
    t = con.execute("select * from delayed_tasks where id='task-old-normal'").fetchone()
    if t is None or t["task_type"] != "conversation_idle" or t["status"] != "pending":
        fail(f"old-normal task wrong: {dict(t) if t else None}")
    meta = json.loads(t["task_meta"] or "{}")
    if set(meta.keys()) != {"conv_id"} or meta.get("conv_id") != "old-normal":
        fail(f"old-normal meta wrong: {meta}")
    p = con.execute("select cursor from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='old-normal'").fetchone()
    if p is None:
        fail("old-normal profile state missing")
    cur = json.loads(p["cursor"] or "{}")
    if cur.get("id") != "old-normal-u1":
        fail(f"old-normal profile cursor={p['cursor']} want old-normal-u1")
    # 无痕 pending 转换但不写 profile/event 水位
    t2 = con.execute("select * from delayed_tasks where id='task-old-eph'").fetchone()
    if t2 is None or t2["task_type"] != "conversation_idle":
        fail(f"old-eph task wrong: {dict(t2) if t2 else None}")
    if con.execute("select count(*) from postprocess_states where scope_type='conversation' and scope_id='old-eph'").fetchone()[0] != 0:
        fail("old-eph must not have profile state")
    # failed 无痕 → 重新 pending，retry=0，process_at≈now
    t3 = con.execute("select * from delayed_tasks where id='task-old-failed-eph'").fetchone()
    if t3 is None or t3["task_type"] != "conversation_idle" or t3["status"] != "pending" or t3["retry_count"] != 0:
        fail(f"old-failed-eph task wrong: {dict(t3) if t3 else None}")
    if abs(parse_ts(t3["process_at"]) - time.time()) > 180:
        fail(f"old-failed-eph process_at not ~now: {t3['process_at']}")
    if con.execute("select count(*) from postprocess_states where scope_type='conversation' and scope_id='old-failed-eph'").fetchone()[0] != 0:
        fail("old-failed-eph must not have profile state")
    # failed 普通 → 保持 failed session_end
    t4 = con.execute("select * from delayed_tasks where id='task-old-failed-normal'").fetchone()
    if t4 is None or t4["task_type"] != "session_end" or t4["status"] != "failed":
        fail(f"old-failed-normal task wrong: {dict(t4) if t4 else None}")
    # 旧 compaction 保留
    if con.execute("select count(*) from conversation_compactions where id='old-cmp-row' and summary='OLD-COMPACT-SUMMARY'").fetchone()[0] != 1:
        fail("old compaction row missing/changed")
    cmd_marker(db)


def cmd_compact_ok(body_path):
    body = json.loads(open(body_path, encoding="utf-8").read())
    data = body.get("data") or {}
    comp = data.get("compaction") or {}
    if data.get("status") != "ok" or not comp.get("id") or comp.get("tokens_before", 0) <= 0 or comp.get("tokens_after", 0) <= 0:
        fail(f"compact response wrong: {body}")


def cmd_resource_extra(db, conv, substr):
    con = db_conn(db)
    rows = con.execute("select id, resource_extra, summary, trigger_mode from conversation_compactions where conversation_id=? order by created_at desc", (conv,)).fetchall()
    if not rows:
        fail(f"no compaction rows for {conv}")
    r = rows[0]
    if not r["resource_extra"]:
        fail(f"compaction {r['id']} resource_extra is null")
    if "SMOKE-MOCK-COMPACT-SUMMARY" not in (r["summary"] or ""):
        fail(f"compaction summary wrong: {r['summary']}")
    if substr not in r["resource_extra"]:
        fail(f"resource_extra missing {substr!r}: {r['resource_extra'][:600]}")
    if r["trigger_mode"] != "manual":
        fail(f"trigger_mode={r['trigger_mode']} want manual")


def cmd_usage_window(body_path, min_window):
    body = json.loads(open(body_path, encoding="utf-8").read())
    data = body.get("data") or {}
    want_keys = {"context_tokens", "context_window", "window_cost", "conversation_cost", "subagent_cost",
                 "subagent_window_cost", "subagent_count", "total_cost"}
    if set(data.keys()) != want_keys:
        fail(f"usage keys wrong: {sorted(data.keys())}")
    if data["window_cost"] <= float(min_window):
        fail(f"window_cost={data['window_cost']} want > {min_window}")
    if data["conversation_cost"] <= data["window_cost"]:
        fail(f"conversation_cost={data['conversation_cost']} should exceed window_cost={data['window_cost']} (pre-through cost must be excluded from window)")


def cmd_legacy_log(log_path, want_count):
    text = open(log_path, encoding="utf-8").read()
    cnt = text.count("session_gap_minutes is deprecated")
    if cnt != int(want_count):
        fail(f"deprecated log count={cnt} want {want_count}")


def cmd_no_tasks(db):
    con = db_conn(db)
    cnt = con.execute("select count(*) from delayed_tasks").fetchone()[0]
    if cnt != 0:
        fail(f"expected 0 delayed_tasks, got {cnt}")


def cmd_no_pending_tasks(db):
    con = db_conn(db)
    cnt = con.execute("select count(*) from delayed_tasks where status='pending'").fetchone()[0]
    if cnt != 0:
        fail(f"expected 0 pending delayed_tasks, got {cnt}")


def cmd_purge_task_exists(db, conv):
    con = db_conn(db)
    rows = con.execute("select * from delayed_tasks where task_type='ephemeral_purge'").fetchall()
    if not any(json.loads(r["task_meta"] or "{}").get("conv_id") == conv for r in rows):
        fail(f"no ephemeral_purge task for {conv}")


def main():
    cmd = sys.argv[1]
    a = sys.argv[2:]
    if cmd == "sse":
        cmd_sse(*a)
    elif cmd == "marker-only":
        cmd_marker_only(*a)
    elif cmd == "marker":
        cmd_marker(*a)
    elif cmd == "idle-task":
        cmd_idle_task(a[0], a[1], float(a[2]), float(a[3]))
    elif cmd == "chat-extra":
        cmd_chat_extra(*a)
    elif cmd == "last-stream-no-legacy":
        cmd_last_stream_no_legacy(*a)
    elif cmd == "profile-request":
        cmd_profile_request(*a)
    elif cmd == "idle-done-with-states":
        cmd_idle_done_with_states(*a)
    elif cmd == "fact":
        cmd_fact(*a)
    elif cmd == "fact-count":
        cmd_fact_count(*a)
    elif cmd == "ephemeral-purged":
        cmd_ephemeral_purged(*a)
    elif cmd == "old-migration":
        cmd_old_migration(*a)
    elif cmd == "compact-ok":
        cmd_compact_ok(*a)
    elif cmd == "resource-extra":
        cmd_resource_extra(*a)
    elif cmd == "usage-window":
        cmd_usage_window(*a)
    elif cmd == "legacy-log":
        cmd_legacy_log(*a)
    elif cmd == "no-tasks":
        cmd_no_tasks(*a)
    elif cmd == "no-pending-tasks":
        cmd_no_pending_tasks(*a)
    elif cmd == "purge-task-exists":
        cmd_purge_task_exists(*a)
    else:
        fail(f"unknown command {cmd}")


if __name__ == "__main__":
    main()
PY

python3 "$MOCK_SCRIPT" "$MOCK_PORT" "$MOCK_LOG" > "$WORK/mock.log" 2>&1 &
MOCK_PID=$!
export ALLOWED_USER=smokeuser
export LLM_API_KEY=placeholder-llm-key
export EMBEDDING_API_KEY=placeholder-embedding-key
export XHAN_LLM_BASE_URL="http://127.0.0.1:$MOCK_PORT"
export XHAN_EMBEDDING_BASE_URL="http://127.0.0.1:$MOCK_PORT"

go build -o "$BIN" ./cmd/xhan-helper/ || { red "编译失败"; exit 1; }
pass "临时二进制编译成功"

start_server() {
    local env="$1" allowed="${2:-smokeuser}"
    SERVER_LOG="$WORK/server_$env.log"
    ALLOWED_USER="$allowed" APP_ENV="$env" XHAN_CONF_DIR="$CONF_DIR" "$BIN" >> "$SERVER_LOG" 2>&1 &
    SERVER_PID=$!
    local i=0
    while [ "$i" -lt 80 ]; do
        sleep 0.5
        if curl -sf --max-time 2 "$BASE_URL/api/health" >/dev/null 2>&1; then
            return 0
        fi
        if ! kill -0 "$SERVER_PID" 2>/dev/null; then
            red "服务启动失败($env)，日志尾部："
            tail -60 "$SERVER_LOG"
            return 1
        fi
        i=$((i + 1))
    done
    red "服务启动超时($env)，日志尾部："
    tail -60 "$SERVER_LOG"
    return 1
}

api() {
    local method="$1" path="$2" body="${3:-}"
    if [ -n "$body" ]; then
        curl -sS --max-time 30 -X "$method" "$BASE_URL$path" -H "Authorization: Bearer ${TOKEN:-}" -H 'Content-Type: application/json' -d "$body"
    else
        curl -sS --max-time 30 -X "$method" "$BASE_URL$path" -H "Authorization: Bearer ${TOKEN:-}"
    fi
}

register_and_login() {
    local user="$1" pass="$2"
    curl -sS --max-time 20 -X POST "$BASE_URL/api/auth/register" -H 'Content-Type: application/json' \
        -d "{\"username\":\"$user\",\"password\":\"$pass\"}" > "$WORK/reg.json"
    curl -sS --max-time 20 -X POST "$BASE_URL/api/auth/login" -H 'Content-Type: application/json' \
        -d "{\"username\":\"$user\",\"password\":\"$pass\"}" > "$WORK/login.json"
    TOKEN=$(jq -r '.data.token // empty' "$WORK/login.json")
    USER_ID=$(jq -r '.data.user_id // .data.user.id // empty' "$WORK/login.json")
    if [ -z "$TOKEN" ] || [ -z "$USER_ID" ]; then
        fail "注册/登录失败: $(cat "$WORK/reg.json") $(cat "$WORK/login.json")"
        exit 1
    fi
}

create_conv() {
    local body="${1:-{\}}"
    api POST /api/conversations "$body" | jq -r '.data.id // empty'
}

chat() {
    local conv="$1" msg="$2" out="$3"
    curl -sS -N --max-time 40 -o "$out" -w '%{http_code}' \
        -X POST "$BASE_URL/api/chat" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
        -d "{\"conversation_id\":\"$conv\",\"message\":\"$msg\"}"
}

cone() { sqlite3 -cmd ".timeout 5000" "$DB" "$1"; }

echo "【1】T-SMOKE-01..03：首次启动迁移 marker / 空闲任务入队与 debounce"
start_server ctxsmoke || exit 1
run_verify "T-SMOKE-01 空库启动只写迁移 marker" marker-only "$DB"
run_verify "主配置默认加载无 session_gap_minutes deprecated 日志" legacy-log "$SERVER_LOG" 0

register_and_login smokeuser smokepass123
run_verify "空库启动无空闲任务" no-tasks "$DB"

CONV=$(create_conv '{}')
[ -n "$CONV" ] || { red "创建会话失败"; exit 1; }
CODE=$(chat "$CONV" "SMOKE-FIRST 第一条消息" "$WORK/first.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-02 首次 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-02 首次 chat HTTP 200"; fi
run_verify "T-SMOKE-02 SSE meta/message/done 正常" sse "$WORK/first.sse" "$CONV"
wait_pending_idle "$DB" "$CONV" || fail "等待首次 chat 入队超时"
run_verify "T-SMOKE-02 conversation_idle 入队（1 条，meta 仅 conv_id，process_at≈now+60s）" idle-task "$DB" "$CONV" 30 90
run_verify "T-SMOKE-02 新 user 消息 extra 无 window_size/session_start_msg_id" chat-extra "$DB" "$CONV" "SMOKE-FIRST"
run_verify "T-SMOKE-02 当前 user XML 无 <recent>/<summaries>" last-stream-no-legacy "$MOCK_LOG" "SMOKE-FIRST 第一条消息" "<recent|<summaries"

FIRST_PROC_AT=$(sqlq "select process_at from delayed_tasks where task_type='conversation_idle' and task_meta like '%$CONV%' limit 1;")
sleep 1
CODE=$(chat "$CONV" "SMOKE-SECOND 第二条消息" "$WORK/second.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-03 连续 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-03 连续 chat HTTP 200"; fi
run_verify "T-SMOKE-03 连续 SSE 正常" sse "$WORK/second.sse" "$CONV"
python3 - "$DB" "$CONV" "$FIRST_PROC_AT" <<'PY'
import sqlite3, sys, time
db, conv, first = sys.argv[1], sys.argv[2], sys.argv[3].strip()
for _ in range(50):
    con = sqlite3.connect(db)
    con.execute("PRAGMA busy_timeout=5000")
    row = con.execute("select process_at from delayed_tasks where task_type='conversation_idle' and status='pending' and task_meta like ? order by created_at desc limit 1", ("%" + conv + "%",)).fetchone()
    con.close()
    if row and str(row[0]).strip() != first:
        sys.exit(0)
    time.sleep(0.2)
sys.exit(1)
PY
if [ $? -eq 0 ]; then pass "T-SMOKE-03 debounce 已更新 process_at"; else fail "T-SMOKE-03 debounce 未更新 process_at"; fi
run_verify "T-SMOKE-03 debounce：仍 1 条 pending 任务，process_at 后移且≈now+60s" idle-task "$DB" "$CONV" 30 90
SECOND_PROC_AT=$(sqlq "select process_at from delayed_tasks where task_type='conversation_idle' and task_meta like '%$CONV%' limit 1;")
if python3 - "$FIRST_PROC_AT" "$SECOND_PROC_AT" <<'PY'
import sys, re
from datetime import datetime, timezone
def ts(s):
    s = s.strip().replace(" ", "T", 1)
    if s.endswith("Z"): s = s[:-1] + "+00:00"
    t = re.sub(r"\.(\d+)", lambda m: "." + (m.group(1) + "000000")[:6], s)
    d = datetime.fromisoformat(t)
    if d.tzinfo is None: d = d.replace(tzinfo=timezone.utc)
    return d.timestamp()
if not ts(sys.argv[2]) > ts(sys.argv[1]):
    sys.exit(1)
PY
then pass "T-SMOKE-03 process_at 确实后移"; else fail "T-SMOKE-03 process_at 后移" "$FIRST_PROC_AT -> $SECOND_PROC_AT"; fi
run_verify "T-SMOKE-03 当前 user 无 recent/summaries" last-stream-no-legacy "$MOCK_LOG" "SMOKE-SECOND 第二条消息" "<recent|<summaries"

echo "【2】T-SMOKE-04：强制到期触发首轮空闲后处理（profile 冷启动 + event 水位）"
force_idle_due "$DB" "%$CONV%" || fail "force_idle_due 失败"
wait_verify "T-SMOKE-04 首轮空闲完成，profile_extract/event_assemble 水位落库" 70 idle-done-with-states "$DB" "$CONV" "$USER_ID"
run_verify "T-SMOKE-04 冷启动写入画像事实" fact "$DB" "$USER_ID" "称呼" "SMOKE用户" 1

echo "【3】T-SMOKE-05 + T-SMOKE-07：增量只处理新消息；无痕会话空闲销毁与物理清理"
CODE=$(chat "$CONV" "SMOKE-THIRD 第三条增量 我是工程师" "$WORK/third.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-05 第三次 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-05 第三次 chat HTTP 200"; fi
run_verify "T-SMOKE-05 第三次 SSE 正常" sse "$WORK/third.sse" "$CONV"

CONV_E=$(create_conv '{}')
[ -n "$CONV_E" ] || { red "创建无痕会话失败"; exit 1; }
EPH_PATCH=$(api PATCH "/api/conversations/$CONV_E/ephemeral" '{"ephemeral":true}')
if printf '%s' "$EPH_PATCH" | jq -e '(.data.ephemeral == true) or (.ephemeral == true)' >/dev/null 2>&1; then
    pass "T-SMOKE-07 PATCH ephemeral=true 成功"
else
    fail "T-SMOKE-07 PATCH ephemeral=true" "$EPH_PATCH"
fi
wait_pending_idle "$DB" "$CONV_E" || fail "等待 PATCH ephemeral 入队超时"
run_verify "T-SMOKE-07 PATCH ephemeral=true 触发 conversation_idle 入队" idle-task "$DB" "$CONV_E" 30 90
EPH_PROC_BEFORE=$(sqlq "select process_at from delayed_tasks where task_type='conversation_idle' and status='pending' and task_meta like '%$CONV_E%' limit 1;")
CODE=$(chat "$CONV_E" "SMOKE-EPH 无痕消息" "$WORK/eph.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-07 无痕会话 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-07 无痕会话 chat HTTP 200"; fi
run_verify "T-SMOKE-07 无痕 SSE 正常" sse "$WORK/eph.sse" "$CONV_E"
python3 - "$DB" "$CONV_E" "$EPH_PROC_BEFORE" <<'PY'
import sqlite3, sys, time
db, conv, before = sys.argv[1], sys.argv[2], sys.argv[3].strip()
for _ in range(50):
    con = sqlite3.connect(db)
    con.execute("PRAGMA busy_timeout=5000")
    row = con.execute("select process_at from delayed_tasks where task_type='conversation_idle' and status='pending' and task_meta like ? order by created_at desc limit 1", ("%" + conv + "%",)).fetchone()
    con.close()
    if row and str(row[0]).strip() != before:
        sys.exit(0)
    time.sleep(0.2)
sys.exit(1)
PY
if [ $? -eq 0 ]; then pass "T-SMOKE-07 无痕 chat 触发 debounce 更新 process_at"; else fail "T-SMOKE-07 无痕 chat debounce 未更新 process_at"; fi
run_verify "T-SMOKE-07 无痕 chat 后仍 1 条 pending（debounce）" idle-task "$DB" "$CONV_E" 30 90

wait_pending_idle "$DB" "$CONV" || fail "等待第三次 chat 入队超时"
wait_pending_idle "$DB" "$CONV_E" || fail "等待无痕 chat 入队超时"
# 种子一条出处为该无痕会话的记忆，验证 Stage A/B 删除
cone "insert into user_memories (id,user_id,memory_key,content_hash,memory_value,topic,source,source_conv_id,created_at,updated_at) values ('mem-eph-smoke','$USER_ID','mem-eph-smoke','hash-eph-smoke','无痕记忆','eph','inline','$CONV_E',datetime('now'),datetime('now'));"

force_idle_due "$DB" "%$CONV%" || fail "force_idle_due 失败"
force_idle_due "$DB" "%$CONV_E%" || fail "force_idle_due E 失败"
wait_verify "T-SMOKE-05 第二轮空闲完成" 45 idle-done-with-states "$DB" "$CONV" "$USER_ID"
run_verify "T-SMOKE-05 profile 增量只包含新消息（不含旧消息）" profile-request "$MOCK_LOG" "SMOKE-THIRD|我是工程师" "SMOKE-FIRST|SMOKE-SECOND"
run_verify "T-SMOKE-05 新事实写入且旧事实证据不重复累加" fact "$DB" "$USER_ID" "职业阶段" "工程师" 1
run_verify "T-SMOKE-05 旧事实称呼 evidence_count 稳定为 1" fact "$DB" "$USER_ID" "称呼" "SMOKE用户" 1
run_verify "T-SMOKE-05 active 事实共 2 条" fact-count "$DB" "$USER_ID" 2
wait_verify "T-SMOKE-07 无痕会话完成 Stage A/B 物理销毁（消息/记忆/会话域水位清理，用户级水位保留）" 45 ephemeral-purged "$DB" "$CONV_E" "$USER_ID"
run_verify "T-SMOKE-07 无痕 chat 触发过 ephemeral_purge 任务" purge-task-exists "$DB" "$CONV_E"

echo "【4】T-SMOKE-06：停服重启幂等；重启后只处理新增消息且旧水位/事实稳定"
stop_server
start_server ctxsmoke || exit 1
run_verify "T-SMOKE-06 重启后迁移 marker 仍为 1 条" marker "$DB"
run_verify "T-SMOKE-06 重启不新建空闲任务" no-pending-tasks "$DB"
curl -sS --max-time 20 -o "$WORK/login.json" -X POST "$BASE_URL/api/auth/login" -H 'Content-Type: application/json' -d '{"username":"smokeuser","password":"smokepass123"}'
TOKEN=$(jq -r '.data.token // empty' "$WORK/login.json")
USER_ID=$(jq -r '.data.user_id // .data.user.id // empty' "$WORK/login.json")
[ -n "$TOKEN" ] || { red "重启后登录失败"; exit 1; }
CODE=$(chat "$CONV" "SMOKE-RESTART 重启后新增" "$WORK/restart.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-06 重启后 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-06 重启后 chat HTTP 200"; fi
run_verify "T-SMOKE-06 重启后新 user extra 无旧窗口字段" chat-extra "$DB" "$CONV" "SMOKE-RESTART"
wait_pending_idle "$DB" "$CONV" || fail "等待重启后 chat 入队超时"
force_idle_due "$DB" "%$CONV%" || fail "force_idle_due 失败"
wait_verify "T-SMOKE-06 重启后空闲处理完成" 70 idle-done-with-states "$DB" "$CONV" "$USER_ID"
run_verify "T-SMOKE-06 重启后只处理新增消息（不重放旧消息）" profile-request "$MOCK_LOG" "SMOKE-RESTART" "SMOKE-FIRST|SMOKE-SECOND|SMOKE-THIRD"
run_verify "T-SMOKE-06 重启后事实数仍 2 条且证据稳定" fact-count "$DB" "$USER_ID" 2
run_verify "T-SMOKE-06 重启后称呼 evidence_count 仍为 1" fact "$DB" "$USER_ID" "称呼" "SMOKE用户" 1
stop_server

echo "【5】T-SMOKE-08/09：升级迁移（旧任务/旧窗口/旧摘要/旧 compaction）+ 手动压缩链路与 /usage"
start_server ctxupgrade upgradeuser || exit 1
register_and_login upgradeuser upgradepass123
stop_server
UP_DB="$WORK/upgrade.db"
# 清空空库启动产生的 marker（模拟升级前库），种子旧数据
sqlq_db "$UP_DB" "delete from postprocess_states;"
python3 - "$UP_DB" "$USER_ID" <<'PY'
import json, sqlite3, sys
from datetime import datetime, timedelta, timezone
db, uid = sys.argv[1], sys.argv[2]
con = sqlite3.connect(db)
con.execute("PRAGMA busy_timeout=5000")
now = datetime.now(timezone.utc)
def f(dt):
    return dt.isoformat(sep=" ", timespec="microseconds")
base = now - timedelta(hours=3)

def conv(cid, extra="{}"):
    con.execute("insert into conversations (id,user_id,title,is_deleted,is_default,mode,extra,created_at,updated_at) values (?,?,?,?,?,?,?,?,?)",
                (cid, uid, cid, 0, 0, "work", extra, f(base), f(now)))

def msg(mid, cid, role, content, at, extra=None, status=1):
    con.execute("insert into messages (id,conversation_id,user_id,role,content,extra,status,is_internal,is_sub_agent,created_at) values (?,?,?,?,?,?,?,?,?,?)",
                (mid, cid, uid, role, content, extra, status, 0, 0, f(at)))

def task(tid, ttype, meta, status, at, retry=0):
    con.execute("insert into delayed_tasks (id,user_id,task_type,task_meta,status,retry_count,process_at,created_at) values (?,?,?,?,?,?,?,?)",
                (tid, uid, ttype, json.dumps(meta), status, retry, f(at), f(now)))

for cid, extra in [("old-normal", "{}"), ("old-eph", '{"ephemeral":true}'), ("old-failed-normal", "{}"),
                   ("old-failed-eph", '{"ephemeral":true}'), ("old-cmp", "{}"), ("smoke-cmp", "{}")]:
    conv(cid, extra)

# old-normal：两轮，待迁移 pending session_end（起点 u2 → profile 前一 user = u1）
msg("old-normal-u1", "old-normal", "user", "OLD-NORMAL-问题一", base)
msg("old-normal-a1", "old-normal", "assistant", "OLD-NORMAL-回答一", base + timedelta(seconds=1))
msg("old-normal-u2", "old-normal", "user", "OLD-NORMAL-问题二", base + timedelta(seconds=2), json.dumps({"window_size": 1, "session_start_msg_id": "old-normal-u2"}))
msg("old-normal-a2", "old-normal", "assistant", "OLD-NORMAL-回答二", base + timedelta(seconds=3))
con.execute("insert into conversation_summaries (id,conversation_id,user_id,summary_text,cover_from_msg_id,cover_to_msg_id,topics,status,created_at) values (?,?,?,?,?,?,?,?,?)",
            ("old-normal-sum", "old-normal", uid, "OLD-NORMAL-SHOULD-NOT-INJECT", "old-normal-u1", "old-normal-a2", "smoke", "active", f(base)))

# old-eph / failed 会话
msg("old-eph-u1", "old-eph", "user", "OLD-EPH-秘密", base, json.dumps({"window_size": 1, "session_start_msg_id": "old-eph-u1"}))
msg("old-failed-normal-u1", "old-failed-normal", "user", "OLD-FAILED-NORMAL", base, json.dumps({"window_size": 1, "session_start_msg_id": "old-failed-normal-u1"}))
msg("old-failed-eph-u1", "old-failed-eph", "user", "OLD-FAILED-EPH", base, json.dumps({"window_size": 1, "session_start_msg_id": "old-failed-eph-u1"}))

# old-cmp：合法旧 compaction
msg("old-cmp-u1", "old-cmp", "user", "OLD-CMP-旧问题一", base, json.dumps({"window_size": 1, "session_start_msg_id": "old-cmp-u1"}))
msg("old-cmp-a1", "old-cmp", "assistant", "OLD-CMP-旧回答一", base + timedelta(seconds=1))
msg("old-cmp-u2", "old-cmp", "user", "OLD-CMP-保留尾问题", base + timedelta(minutes=10), json.dumps({"window_size": 2, "session_start_msg_id": "old-cmp-u1"}))
msg("old-cmp-a2", "old-cmp", "assistant", "OLD-CMP-保留尾回答", base + timedelta(minutes=10, seconds=1))
con.execute("insert into conversation_compactions (id,conversation_id,summary,resource_extra,keep_from_msg_id,through_msg_id,trigger_mode,tokens_before,tokens_after,model,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("old-cmp-row", "old-cmp", "OLD-COMPACT-SUMMARY", None, "old-cmp-u2", "old-cmp-a2", "auto", 1000, 100, "mock-flash", f(base + timedelta(minutes=2))))

# smoke-cmp：手动压缩种子（长消息，确保 > keep_tokens 20）
long = "内容" * 400
msg("smoke-cmp-u1", "smoke-cmp", "user", "SMOKE-CMP 问题一 " + long, base + timedelta(minutes=20))
msg("smoke-cmp-a1", "smoke-cmp", "assistant", "SMOKE-CMP 回答一 " + long, base + timedelta(minutes=20, seconds=1))
msg("smoke-cmp-u2", "smoke-cmp", "user", "SMOKE-CMP 问题二 " + long, base + timedelta(minutes=22))
msg("smoke-cmp-a2", "smoke-cmp", "assistant", "SMOKE-CMP 回答二 " + long, base + timedelta(minutes=22, seconds=1))

# 旧任务
task("task-old-normal", "session_end", {"conv_id": "old-normal", "last_msg_id": "old-normal-u2"}, "pending", now + timedelta(hours=1))
task("task-old-eph", "session_end", {"conv_id": "old-eph", "last_msg_id": "old-eph-u1"}, "pending", now + timedelta(hours=2))
task("task-old-failed-normal", "session_end", {"conv_id": "old-failed-normal", "last_msg_id": "old-failed-normal-u1"}, "failed", base, 3)
task("task-old-failed-eph", "session_end", {"conv_id": "old-failed-eph", "last_msg_id": "old-failed-eph-u1"}, "failed", base, 3)

# 资源种子（T-SMOKE-09）：事件 + 记忆 + 活跃画像事实
con.execute("insert into events (id,user_id,name,summary,is_deleted,last_memory_at,created_at,updated_at) values (?,?,?,?,?,?,?,?)",
            ("evt-smoke", uid, "SMOKE事件", "SMOKE事件摘要", 0, f(now), f(now), f(now)))
con.execute("insert into user_memories (id,user_id,memory_key,content_hash,memory_value,topic,event_id,source,created_at,updated_at) values (?,?,?,?,?,?,?,?,?,?)",
            ("mem-smoke", uid, "mem-smoke", "hash-mem-smoke", "SMOKE事件记忆内容", "smoke", "evt-smoke", "inline", f(now), f(now)))
con.execute("insert into user_profile_facts (id,user_id,field,value,status,batch_id,evidence_count,source,created_at) values (?,?,?,?,?,?,?,?,?)",
            ("fact-smoke", uid, "称呼", "SMOKE称呼", "active", "batch-smoke", 1, "user", f(now)))

# 价格与窗口前成本（T-SMOKE-09 /usage）
for model in ("mock-flash", "mock-strong"):
    con.execute("insert into llm_model_prices (model,effective_date,price_hit,price_miss,price_output,price_hit_off,price_miss_off,price_output_off,peak_segments,weekend_all_off,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
                (model, "2020-01-01", 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, "", 0, f(now)))
con.execute("insert into llm_cost_details (date,user_id,category,sub_category,model,conv_id,prompt_tokens,prompt_cache_hit_tokens,prompt_cache_miss_tokens,completion_tokens,total_tokens,status,created_at) values (?,?,?,?,?,?,?,?,?,?,?,?,?)",
            ("2020-01-01", uid, "main_chat", "", "mock-flash", "smoke-cmp", 1000000, 1000000, 0, 0, 1000000, "ok", f(base + timedelta(minutes=15))))
con.commit()
PY
start_server ctxupgrade upgradeuser || exit 1
run_verify "T-SMOKE-08 升级迁移：旧任务转换/旧无痕不写水位/failed 规则/旧 compaction 保留/ marker 写入" old-migration "$UP_DB" "$USER_ID"

curl -sS --max-time 20 -o "$WORK/login.json" -X POST "$BASE_URL/api/auth/login" -H 'Content-Type: application/json' -d '{"username":"upgradeuser","password":"upgradepass123"}'
TOKEN=$(jq -r '.data.token // empty' "$WORK/login.json")
USER_ID=$(jq -r '.data.user_id // .data.user.id // empty' "$WORK/login.json")
[ -n "$TOKEN" ] || { red "升级库登录失败"; exit 1; }

CODE=$(chat "old-normal" "OLD-NORMAL-新问题" "$WORK/oldnormal.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-08 旧普通会话 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-08 旧普通会话 chat HTTP 200"; fi
run_verify "T-SMOKE-08 无 compaction 旧会话加载全部旧消息，不注入旧 summary/recent/window" last-stream-no-legacy "$MOCK_LOG" "OLD-NORMAL-问题一|OLD-NORMAL-问题二|OLD-NORMAL-新问题" "OLD-NORMAL-SHOULD-NOT-INJECT|<summaries|<recent"

CODE=$(chat "old-cmp" "OLD-CMP-新问题" "$WORK/oldcmp.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-08 旧 compaction 会话 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-08 旧 compaction 会话 chat HTTP 200"; fi
run_verify "T-SMOKE-08 旧 compaction 会话走 checkpoint（摘要+保留尾段），不重放 through 前旧消息" last-stream-no-legacy "$MOCK_LOG" "<conversation-checkpoint>|OLD-COMPACT-SUMMARY|OLD-CMP-保留尾问题|OLD-CMP-新问题" "OLD-CMP-旧问题一"

# T-SMOKE-09：手动压缩 smoke-cmp + 资源区 + 下一轮 system prompt + /usage
COMPACT_BODY="$WORK/compact.json"
CODE=$(curl -sS --max-time 40 -o "$COMPACT_BODY" -w '%{http_code}' -X POST "$BASE_URL/api/conversations/smoke-cmp/compact" \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{}')
if [ "$CODE" != "200" ]; then fail "T-SMOKE-09 手动压缩 HTTP 200" "code=$CODE body=$(cat "$COMPACT_BODY")"; else pass "T-SMOKE-09 手动压缩 HTTP 200"; fi
run_verify "T-SMOKE-09 手动压缩返回 ok 且 tokens_before/after>0" compact-ok "$COMPACT_BODY"
run_verify "T-SMOKE-09 compaction 行 resource_extra 非空且含资源条目" resource-extra "$UP_DB" "smoke-cmp" "SMOKE称呼"

CODE=$(chat "smoke-cmp" "SMOKE-CMP 压缩后新问题" "$WORK/cmpchat.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-09 压缩后 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-09 压缩后 chat HTTP 200"; fi
run_verify "T-SMOKE-09 下一轮请求含新 checkpoint 摘要" last-stream-no-legacy "$MOCK_LOG" "<conversation-checkpoint>|SMOKE-MOCK-COMPACT-SUMMARY|SMOKE-CMP 压缩后新问题" ""
python3 - "$MOCK_LOG" <<'PY'
import json, sys
recs = [json.loads(l) for l in open(sys.argv[1], encoding="utf-8") if l.strip()]
rec = [r for r in recs if r.get("stream") is True][-1]
sysmsg = ""
for m in rec["body"].get("messages", []):
    if m.get("role") == "system":
        c = m.get("content", "")
        if isinstance(c, list): c = json.dumps(c, ensure_ascii=False)
        sysmsg = c
        break
if "SMOKE称呼" not in sysmsg and "SMOKE事件" not in sysmsg:
    print("system prompt missing resource (SMOKE称呼/SMOKE事件): " + sysmsg[:800])
    sys.exit(1)
PY
if [ $? -eq 0 ]; then pass "T-SMOKE-09 下一轮 system prompt 含资源条目（画像/事件）"; else fail "T-SMOKE-09 下一轮 system prompt 含资源条目" "见上"; fi

USAGE_BODY="$WORK/usage.json"
CODE=$(curl -sS --max-time 20 -o "$USAGE_BODY" -w '%{http_code}' "$BASE_URL/api/conversations/smoke-cmp/usage" -H "Authorization: Bearer $TOKEN")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-09 /usage HTTP 200" "code=$CODE body=$(cat "$USAGE_BODY")"; else pass "T-SMOKE-09 /usage HTTP 200"; fi
run_verify "T-SMOKE-09 /usage 响应键不变，window_cost 按 through 时间计算（排除窗口前成本）" usage-window "$USAGE_BODY" 0

# 二次重启幂等（marker 已存在）
stop_server
start_server ctxupgrade upgradeuser || exit 1
run_verify "T-SMOKE-08 二次重启幂等：marker 仍 1 条，旧任务/水位不重复" old-migration "$UP_DB" "$USER_ID"
stop_server

echo "【6】T-SMOKE-10：disable_background_tasks 关闭守卫（chat/PATCH 不入队，启动迁移仍执行）"
start_server ctxsmokeoff offuser || exit 1
OFF_DB="$WORK/off.db"
run_verify "T-SMOKE-10 关闭后台任务时首次启动仍执行迁移并写 marker" marker "$OFF_DB"
register_and_login offuser offpass123
CONV_OFF=$(create_conv '{}')
[ -n "$CONV_OFF" ] || { red "创建关闭守卫会话失败"; exit 1; }
CODE=$(chat "$CONV_OFF" "SMOKE-OFF 关闭后台任务" "$WORK/off.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-10 关闭后台任务 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-10 关闭后台任务 chat HTTP 200"; fi
run_verify "T-SMOKE-10 chat 后不产生 delayed_tasks" no-tasks "$OFF_DB"
api PATCH "/api/conversations/$CONV_OFF/ephemeral" '{"ephemeral":true}' > "$WORK/offpatch.json"
run_verify "T-SMOKE-10 PATCH ephemeral 后仍不产生 delayed_tasks" no-tasks "$OFF_DB"
stop_server

echo "【7】T-SMOKE-11：旧 chat.session_gap_minutes: 45 回退 + 一次 deprecated 日志"
start_server ctxlegacy leguser || exit 1
LEG_DB="$WORK/legacy.db"
run_verify "T-SMOKE-11 旧键配置启动提示 deprecated 且只一次" legacy-log "$SERVER_LOG" 1
register_and_login leguser legpass123
CONV_LEG=$(create_conv '{}')
[ -n "$CONV_LEG" ] || { red "创建旧配置会话失败"; exit 1; }
CODE=$(chat "$CONV_LEG" "SMOKE-LEGACY 旧间隔配置" "$WORK/leg.sse")
if [ "$CODE" != "200" ]; then fail "T-SMOKE-11 旧配置 chat HTTP 200" "code=$CODE"; else pass "T-SMOKE-11 旧配置 chat HTTP 200"; fi
run_verify "T-SMOKE-11 旧键 45 分钟生效（process_at≈now+2700s，非 30 分钟）" idle-task "$LEG_DB" "$CONV_LEG" 2500 2900
run_verify "T-SMOKE-11 仍会写迁移 marker" marker "$LEG_DB"
stop_server

echo "【8】日志与收尾检查"
LOG_HITS=$(grep -nE 'panic:|fatal error|\[postprocess\] migrate.*failed' "$WORK"/server_*.log | head -5 || true)
if [ -n "$LOG_HITS" ]; then fail "服务日志无 panic/migration fatal" "$LOG_HITS"; else pass "服务日志无 panic/migration fatal"; fi

echo ""
echo "========== L3 context-compaction 结果：PASS=$PASS FAIL=$FAIL =========="
if [ "$FAIL" -ne 0 ]; then
    exit 1
fi
exit 0
