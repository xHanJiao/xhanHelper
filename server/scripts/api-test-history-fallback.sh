#!/bin/bash
# Compaction 历史优先 + 无压缩回落旧 session 窗口（含存量旧摘要兜底）API 冒烟（L3）
#
# 独立临时配置 + 临时文件 SQLite + 本地脚本化 mock LLM/Embedding，真实二进制走真实路由/认证/SSE。
# 不碰 prod 本地 SQLite，不读 server/.env，不依赖外网 key；trap 清理全部临时文件与进程。
#
# 用法: cd server && bash scripts/api-test-history-fallback.sh
set -u

cd "$(dirname "$0")/.." || exit 1

PORT=18083
MOCK_PORT=18085
BASE_URL="http://127.0.0.1:$PORT"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/xhan-history-smoke.XXXXXX")" || exit 1
CONF_DIR="$WORK/conf"
DB="$WORK/xhan_helper.db"
BIN="$WORK/xhan-helper"
SERVER_LOG="$WORK/server.log"
MOCK_LOG="$WORK/mock_requests.jsonl"
MOCK_SCRIPT="$WORK/mock_llm.py"
VERIFY_SCRIPT="$WORK/verify.py"
PASS=0
FAIL=0
SERVER_PID=""
MOCK_PID=""

green() { echo -e "\033[32m$*\033[0m"; }
red()   { echo -e "\033[31m$*\033[0m"; }

pass() { green "  ✅ $1"; PASS=$((PASS + 1)); }
fail() { red "  ❌ $1"; [ -n "${2:-}" ] && red "     $2"; FAIL=$((FAIL + 1)); }

assert_eq() {
    if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "期望 [$2] 实际 [$3]"; fi
}
assert_contains() {
    if printf '%s' "$3" | grep -qF -- "$2"; then pass "$1"; else fail "$1" "未找到 [$2] 实际: $(printf '%s' "$3" | head -c 300)"; fi
}
assert_not_contains() {
    if printf '%s' "$3" | grep -qF -- "$2"; then fail "$1" "不应出现 [$2]"; else pass "$1"; fi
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

run_verify() {
    local desc="$1"; shift
    if python3 "$VERIFY_SCRIPT" "$@" > "$WORK/verify.out" 2>&1; then
        pass "$desc"
    else
        fail "$desc" "$(cat "$WORK/verify.out" | head -c 1200)"
    fi
}

# 端口占用预检
for p in "$PORT" "$MOCK_PORT"; do
    if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
        red "端口 $p 已被占用（疑似上次残留），先清掉再跑："
        lsof -nP -iTCP:"$p" -sTCP:LISTEN
        exit 1
    fi
done

echo "【0】准备独立临时配置、mock LLM、编译二进制"
mkdir -p "$CONF_DIR" "$WORK/images"
cp conf/config.yaml "$CONF_DIR/config.yaml"
cat > "$CONF_DIR/config.historysmoke.yaml" <<EOF
server:
  port: $PORT
  registration_enabled: true
  disable_background_tasks: true
db:
  driver: sqlite
  database: $DB
compaction:
  keep_tokens: 20
  max_output_tokens: 2048
storage:
  image_dir: $WORK/images
EOF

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
    "内容",
    "## Decisions",
    "内容",
    "## Work State",
    "Completed/Active/Blocked",
    "## Next Move",
    "内容",
    "## Relevant Files",
    "内容",
    "## Important Context",
    "内容",
])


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

        if self.path == "/api/v3/embeddings/multimodal":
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
                    'data: {"id":"mock","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}\n\n',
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
            data = json.dumps({
                "id": "mock",
                "choices": [{"index": 0, "message": {"role": "assistant", "content": SUMMARY}, "finish_reason": "stop"}],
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
import re
import sqlite3
import sys


def fail(msg):
    print(msg)
    sys.exit(1)


def load_chat_records(path):
    recs = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                recs.append(json.loads(line))
    streams = [r for r in recs if r.get("stream") is True]
    syncs = [r for r in recs if r.get("stream") is False]
    return streams, syncs


def messages_of(rec):
    return rec["body"].get("messages", [])


def user_contents(rec):
    return [m.get("content", "") for m in messages_of(rec) if m.get("role") == "user"]


def parse_sse(raw):
    raw = raw.replace("\r\n", "\n")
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


def cmd_sse(path, conv_id, expected_reply):
    frames = parse_sse(open(path, encoding="utf-8").read())
    names = [f[0] for f in frames]
    if "meta" not in names or "done" not in names:
        fail(f"SSE missing meta/done: {names}")
    if "error" in names:
        fail(f"SSE has error frame: {frames}")
    meta = json.loads([f[1] for f in frames if f[0] == "meta"][0])
    if not meta.get("turn_id") or meta.get("conversation_id") != conv_id:
        fail(f"meta payload wrong: {meta}")
    deltas = []
    for ev, data in frames:
        if ev == "message":
            deltas.append(json.loads(data).get("delta", ""))
    reply = "".join(deltas)
    if reply != expected_reply:
        fail(f"SSE reply={reply!r} want={expected_reply!r}")
    done = json.loads([f[1] for f in frames if f[0] == "done"][0])
    if done.get("conversation_id") != conv_id or not done.get("message_id") or not done.get("user_message_id"):
        fail(f"done payload wrong: {done}")


def cmd_a_first(log_path):
    streams, _ = load_chat_records(log_path)
    if not streams:
        fail("no stream chat request")
    rec = streams[-1]
    users = user_contents(rec)
    if len(users) != 1:
        fail(f"no-compaction gap must only send current user (not old history), user count={len(users)}")
    content = users[0]
    for want in ["<summaries", "SMOKE-A 存量导航摘要", "<recent", "SMOKE-A-旧问题2", "SMOKE-A-旧回答2",
                 "<current_datetime>", "<user_query>SMOKE-A 断档新问题</user_query>"]:
        if want not in content:
            fail(f"current user missing {want!r}:\n{content[:1200]}")
    if "本会话更早对话的存量导航级摘要" not in content:
        fail("fallback summary description missing")
    idx = [content.find(x) for x in ["<summaries", "<recent", "<current_datetime>", "<user_query>"]]
    if idx != sorted(idx) or any(i < 0 for i in idx):
        fail(f"block order wrong: {idx}")


def cmd_a_second(log_path, db_path):
    streams, _ = load_chat_records(log_path)
    if len(streams) < 2:
        fail(f"expected >=2 stream requests, got {len(streams)}")
    rec = streams[-1]
    users = user_contents(rec)
    if not users:
        fail("no user messages in second request")
    current = users[-1]
    for forbidden in ["<summaries", "<recent"]:
        if forbidden in current:
            fail(f"second continuous current user must not fresh inject {forbidden}:\n{current[:1000]}")
    if "<user_query>SMOKE-A 连续追问</user_query>" not in current:
        fail(f"second current query missing: {current[:500]}")

    con = sqlite3.connect(db_path)
    con.row_factory = sqlite3.Row
    first = con.execute(
        "select id, extra, xml_context from messages where conversation_id='smoke-a' and content='SMOKE-A 断档新问题' order by created_at desc limit 1"
    ).fetchone()
    second = con.execute(
        "select id, extra, xml_context from messages where conversation_id='smoke-a' and content='SMOKE-A 连续追问' order by created_at desc limit 1"
    ).fetchone()
    if first is None or second is None:
        fail("new user messages not persisted for smoke-a")
    first_extra = json.loads(first["extra"] or "{}")
    second_extra = json.loads(second["extra"] or "{}")
    if first_extra.get("window_size") != 1 or first_extra.get("session_start_msg_id") != first["id"] or first_extra.get("envelope_v") != 1:
        fail(f"first user extras wrong: {first_extra}")
    if "resource_inject" in first_extra and first_extra["resource_inject"]:
        fail(f"first user resource_inject should be empty: {first_extra}")
    if second_extra.get("window_size") != 2 or second_extra.get("session_start_msg_id") != first["id"] or second_extra.get("envelope_v") != 1:
        fail(f"second user extras wrong: {second_extra}")
    frozen = first["xml_context"] or ""
    if "<summaries" not in frozen or "<recent" not in frozen:
        fail("first user xml_context missing frozen summary/recent")
    if frozen not in users[:-1]:
        fail("second request history must replay first user XMLContext frozen bytes")
    summary_count = con.execute("select count(*) from conversation_summaries where conversation_id='smoke-a'").fetchone()[0]
    if summary_count != 1:
        fail(f"conversation_summaries must stay read-only for smoke-a, count={summary_count}")
    if con.execute("select count(*) from conversation_compactions where conversation_id='smoke-a'").fetchone()[0] != 0:
        fail("smoke-a must have no compaction row")


def cmd_b_request(log_path, db_path):
    streams, _ = load_chat_records(log_path)
    if not streams:
        fail("no stream request for B")
    users = user_contents(streams[-1])
    checkpoint = [u for u in users if "<conversation-checkpoint>" in u]
    if len(checkpoint) != 1:
        fail(f"expected one checkpoint user message in B history, got {len(checkpoint)}")
    cp = checkpoint[0]
    for want in ["SMOKE-B 合法压缩摘要", "SMOKE-B-旧问题2", "SMOKE-B-旧回答2"]:
        if want not in cp:
            fail(f"checkpoint missing {want!r}: {cp[:1200]}")
    for forbidden in ["SMOKE-B 不应注入的旧摘要", "SMOKE-B-旧问题1"]:
        if forbidden in cp:
            fail(f"checkpoint must not contain {forbidden!r}: {cp[:1200]}")
    all_user_text = "\n".join(users)
    if "SMOKE-B-旧问题3" not in all_user_text:
        fail("through-after message SMOKE-B-旧问题3 missing from history")
    current = users[-1]
    for forbidden in ["<summaries", "<recent"]:
        if forbidden in current:
            fail(f"B current user must not include {forbidden}")
    con = sqlite3.connect(db_path)
    con.row_factory = sqlite3.Row
    row = con.execute(
        "select id, extra from messages where conversation_id='smoke-b' and content='SMOKE-B 断档新问题' order by created_at desc limit 1"
    ).fetchone()
    if row is None:
        fail("smoke-b new user not persisted")
    extra = json.loads(row["extra"] or "{}")
    if extra.get("window_size") != 1 or extra.get("session_start_msg_id") != row["id"] or extra.get("envelope_v") != 1:
        fail(f"smoke-b extras wrong: {extra}")
    if con.execute("select count(*) from conversation_compactions where conversation_id='smoke-b'").fetchone()[0] != 1:
        fail("smoke-b compaction count changed")
    if con.execute("select count(*) from conversation_summaries where conversation_id='smoke-b'").fetchone()[0] != 1:
        fail("smoke-b summary count changed")


def cmd_c_sync(log_path):
    _, syncs = load_chat_records(log_path)
    if not syncs:
        fail("manual compaction must call non-stream ChatSync")
    rec = syncs[-1]
    msgs = messages_of(rec)
    instruction = msgs[-1].get("content", "") if msgs else ""
    if "七个二级标题" not in instruction and "结构化摘要" not in instruction:
        fail(f"sync request last message is not summary instruction: {instruction[:300]}")
    joined = "\n".join(m.get("content", "") for m in msgs)
    if "SMOKE-C-旧问题1" not in joined:
        fail("manual compaction summary input missing seeded old history")
    if rec["body"].get("stream") is not False:
        fail(f"sync request stream flag wrong: {rec['body'].get('stream')}")


def cmd_c_chat(log_path, db_path):
    streams, _ = load_chat_records(log_path)
    if not streams:
        fail("no stream chat for C")
    users = user_contents(streams[-1])
    checkpoints = [u for u in users if "<conversation-checkpoint>" in u]
    if len(checkpoints) != 1 or "SMOKE-MOCK-COMPACT-SUMMARY" not in checkpoints[0]:
        fail(f"post-manual-compact history missing new checkpoint summary: {users}")
    current = users[-1]
    for forbidden in ["<summaries", "<recent"]:
        if forbidden in current:
            fail(f"C current user must not include {forbidden}")
    if "<user_query>SMOKE-C 压缩后新问题</user_query>" not in current:
        fail("C current user query missing")
    con = sqlite3.connect(db_path)
    con.row_factory = sqlite3.Row
    row = con.execute(
        "select id, extra from messages where conversation_id='smoke-c' and content='SMOKE-C 压缩后新问题' order by created_at desc limit 1"
    ).fetchone()
    if row is None:
        fail("smoke-c new user not persisted")
    extra = json.loads(row["extra"] or "{}")
    if extra.get("window_size") != 1 or extra.get("session_start_msg_id") != row["id"]:
        fail(f"smoke-c extras wrong: {extra}")
    comp = con.execute(
        "select summary, trigger_mode, through_msg_id from conversation_compactions where conversation_id='smoke-c'"
    ).fetchall()
    if len(comp) != 1:
        fail(f"smoke-c compaction count = {len(comp)}, want 1")
    if "SMOKE-MOCK-COMPACT-SUMMARY" not in comp[0]["summary"] or comp[0]["trigger_mode"] != "manual":
        fail(f"smoke-c compaction row wrong: {dict(comp[0])}")
    if con.execute("select count(*) from conversation_summaries where conversation_id='smoke-c'").fetchone()[0] != 0:
        fail("smoke-c must not create summaries")


def main():
    cmd = sys.argv[1]
    args = sys.argv[2:]
    if cmd == "sse":
        cmd_sse(*args)
    elif cmd == "a-first":
        cmd_a_first(*args)
    elif cmd == "a-second":
        cmd_a_second(*args)
    elif cmd == "b-request":
        cmd_b_request(*args)
    elif cmd == "c-sync":
        cmd_c_sync(*args)
    elif cmd == "c-chat":
        cmd_c_chat(*args)
    else:
        fail(f"unknown command {cmd}")


if __name__ == "__main__":
    main()
PY

# 启动本地 mock（显式占位环境变量，绝不 source .env / 使用真实 key）
python3 "$MOCK_SCRIPT" "$MOCK_PORT" "$MOCK_LOG" > "$WORK/mock.log" 2>&1 &
MOCK_PID=$!
export ALLOWED_USER=histuser
export LLM_API_KEY=placeholder-llm-key
export EMBEDDING_API_KEY=placeholder-embedding-key
export XHAN_LLM_BASE_URL="http://127.0.0.1:$MOCK_PORT"
export XHAN_LLM_MODEL=mock-deepseek-flash
export XHAN_EMBEDDING_BASE_URL="http://127.0.0.1:$MOCK_PORT"
export XHAN_EMBEDDING_MODEL=mock-embedding
export XHAN_EMBEDDING_API_KEY=placeholder-embedding-key

go build -o "$BIN" ./cmd/xhan-helper/ || { red "编译失败"; exit 1; }
pass "临时二进制编译成功"

start_server() {
    APP_ENV=historysmoke XHAN_CONF_DIR="$CONF_DIR" "$BIN" >> "$SERVER_LOG" 2>&1 &
    SERVER_PID=$!
    for _ in $(seq 1 60); do
        sleep 0.5
        if curl -sf --max-time 2 "$BASE_URL/api/health" >/dev/null 2>&1; then
            return 0
        fi
        if ! kill -0 "$SERVER_PID" 2>/dev/null; then
            red "服务启动失败，日志尾部："
            tail -40 "$SERVER_LOG"
            return 1
        fi
    done
    red "服务启动超时，日志尾部："
    tail -40 "$SERVER_LOG"
    return 1
}

echo "【1】首次启动（自动迁移）→ 真实注册/登录"
start_server || exit 1
pass "服务首次启动就绪（APP_ENV=historysmoke）"
assert_contains "SQLite 表已创建" "conversation_compactions" "$(sqlite3 "$DB" '.tables')"

REG=$(curl -sS -X POST "$BASE_URL/api/auth/register" -H 'Content-Type: application/json' \
    -d '{"username":"histuser","password":"historypass123"}')
USER_ID=$(printf '%s' "$REG" | jq -r '.data.user_id // empty')
TOKEN=$(printf '%s' "$REG" | jq -r '.data.token // empty')
[ -z "$USER_ID" ] && { red "注册失败: $REG"; exit 1; }
LOGIN=$(curl -sS -X POST "$BASE_URL/api/auth/login" -H 'Content-Type: application/json' \
    -d '{"username":"histuser","password":"historypass123"}')
TOKEN=$(printf '%s' "$LOGIN" | jq -r '.data.token // empty')
assert_eq "真实注册/登录拿到 Bearer token" "1" "$([ -n "$TOKEN" ] && echo 1 || echo 0)"

echo "【2】停服 → 种子三条老会话（A 无压缩+存量摘要 / B 有合法压缩+存量摘要 / C 无压缩待手动压缩）"
stop_server
eval "$(python3 - <<'PY'
from datetime import datetime, timedelta
import shlex
now = datetime.now().astimezone()
def f(d):
    return d.isoformat(sep=" ", timespec="microseconds")
vals = {
    "TS_OLD": now - timedelta(hours=2),
    "TS_OLD_A1": now - timedelta(hours=2) + timedelta(seconds=10),
    "TS_OLD2": now - timedelta(hours=2) + timedelta(minutes=1),
    "TS_OLD2_A2": now - timedelta(hours=2) + timedelta(minutes=1, seconds=10),
    "TS_OLD3": now - timedelta(hours=2) + timedelta(minutes=2),
    "TS_OLD3_A3": now - timedelta(hours=2) + timedelta(minutes=2, seconds=10),
    "TS_CMP": now - timedelta(minutes=90),
    "TS_NOW": now,
}
for k, v in vals.items():
    print(f"{k}={shlex.quote(f(v))}")
PY
)"
LONG_C="$(python3 -c 'print("长内容" * 40)')"
sqlite3 "$DB" <<SQL
INSERT INTO conversations (id, user_id, title, is_deleted, is_default, mode, extra, created_at, updated_at)
VALUES
 ('smoke-a', '$USER_ID', 'Smoke A', 0, 0, 'work', '{}', '$TS_OLD', '$TS_NOW'),
 ('smoke-b', '$USER_ID', 'Smoke B', 0, 0, 'work', '{}', '$TS_OLD', '$TS_NOW'),
 ('smoke-c', '$USER_ID', 'Smoke C', 0, 0, 'work', '{}', '$TS_OLD', '$TS_NOW');

INSERT INTO conversation_summaries (id, conversation_id, user_id, summary_text, cover_from_msg_id, cover_to_msg_id, parent_summary_id, topics, status, created_at)
VALUES
 ('smoke-a-sum', 'smoke-a', '$USER_ID', 'SMOKE-A 存量导航摘要（话题方向）', 'smoke-a-u1', 'smoke-a-a2', NULL, 'smoke', 'active', '$TS_CMP'),
 ('smoke-b-sum', 'smoke-b', '$USER_ID', 'SMOKE-B 不应注入的旧摘要', 'smoke-b-u1', 'smoke-b-a1', NULL, 'smoke', 'active', '$TS_CMP');

INSERT INTO messages (id, conversation_id, user_id, role, content, xml_context, extra, status, is_internal, is_sub_agent, created_at)
VALUES
 ('smoke-a-u1', 'smoke-a', '$USER_ID', 'user', 'SMOKE-A-旧问题1', NULL, '{"window_size":1,"session_start_msg_id":"smoke-a-u1"}', 1, 0, 0, '$TS_OLD'),
 ('smoke-a-a1', 'smoke-a', '$USER_ID', 'assistant', 'SMOKE-A-旧回答1', NULL, NULL, 1, 0, 0, '$TS_OLD_A1'),
 ('smoke-a-u2', 'smoke-a', '$USER_ID', 'user', 'SMOKE-A-旧问题2', NULL, '{"window_size":2,"session_start_msg_id":"smoke-a-u1"}', 1, 0, 0, '$TS_OLD2'),
 ('smoke-a-a2', 'smoke-a', '$USER_ID', 'assistant', 'SMOKE-A-旧回答2', NULL, NULL, 1, 0, 0, '$TS_OLD2_A2'),

 ('smoke-b-u1', 'smoke-b', '$USER_ID', 'user', 'SMOKE-B-旧问题1', NULL, '{"window_size":1,"session_start_msg_id":"smoke-b-u1"}', 1, 0, 0, '$TS_OLD'),
 ('smoke-b-a1', 'smoke-b', '$USER_ID', 'assistant', 'SMOKE-B-旧回答1', NULL, NULL, 1, 0, 0, '$TS_OLD_A1'),
 ('smoke-b-u2', 'smoke-b', '$USER_ID', 'user', 'SMOKE-B-旧问题2', NULL, '{"window_size":2,"session_start_msg_id":"smoke-b-u1"}', 1, 0, 0, '$TS_OLD2'),
 ('smoke-b-a2', 'smoke-b', '$USER_ID', 'assistant', 'SMOKE-B-旧回答2', NULL, NULL, 1, 0, 0, '$TS_OLD2_A2'),
 ('smoke-b-u3', 'smoke-b', '$USER_ID', 'user', 'SMOKE-B-旧问题3', NULL, '{"window_size":3,"session_start_msg_id":"smoke-b-u1"}', 1, 0, 0, '$TS_OLD3'),
 ('smoke-b-a3', 'smoke-b', '$USER_ID', 'assistant', 'SMOKE-B-旧回答3', NULL, NULL, 1, 0, 0, '$TS_OLD3_A3'),

 ('smoke-c-u1', 'smoke-c', '$USER_ID', 'user', 'SMOKE-C-旧问题1 $LONG_C', NULL, '{"window_size":1,"session_start_msg_id":"smoke-c-u1"}', 1, 0, 0, '$TS_OLD'),
 ('smoke-c-a1', 'smoke-c', '$USER_ID', 'assistant', 'SMOKE-C-旧回答1 $LONG_C', NULL, NULL, 1, 0, 0, '$TS_OLD_A1'),
 ('smoke-c-u2', 'smoke-c', '$USER_ID', 'user', 'SMOKE-C-旧问题2 $LONG_C', NULL, '{"window_size":2,"session_start_msg_id":"smoke-c-u1"}', 1, 0, 0, '$TS_OLD2'),
 ('smoke-c-a2', 'smoke-c', '$USER_ID', 'assistant', 'SMOKE-C-旧回答2 $LONG_C', NULL, NULL, 1, 0, 0, '$TS_OLD2_A2');

INSERT INTO conversation_compactions (id, conversation_id, summary, resource_extra, keep_from_msg_id, through_msg_id, trigger_mode, tokens_before, tokens_after, model, created_at)
VALUES ('smoke-b-cmp', 'smoke-b', 'SMOKE-B 合法压缩摘要', NULL, 'smoke-b-u2', 'smoke-b-a2', 'auto', 1000, 100, 'mock-model', '$TS_CMP');
SQL
assert_eq "三条种子会话已入库" "3" "$(sqlite3 "$DB" "select count(*) from conversations where id in ('smoke-a','smoke-b','smoke-c');")"
assert_eq "存量摘要只读种子 2 条" "2" "$(sqlite3 "$DB" 'select count(*) from conversation_summaries;')"
assert_eq "B 合法 compaction 种子已入库" "1" "$(sqlite3 "$DB" 'select count(*) from conversation_compactions;')"

echo "【3】重启并验证用例 1：无 compaction 断档 → 存量摘要 + recent + 连续重放"
start_server || exit 1
SSE_A1="$WORK/a1.sse"
CODE=$(curl -sS -N --max-time 30 -o "$SSE_A1" -w '%{http_code}' \
    -X POST "$BASE_URL/api/chat" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"conversation_id":"smoke-a","message":"SMOKE-A 断档新问题"}')
assert_eq "A 断档 chat HTTP 200" "200" "$CODE"
run_verify "A 断档 SSE meta/message/done 且无 error" sse "$SSE_A1" smoke-a SMOKE-MOCK-REPLY
run_verify "A 断档 mock 请求：<summaries> → <recent>，无旧 session 历史" a-first "$MOCK_LOG"

SSE_A2="$WORK/a2.sse"
CODE=$(curl -sS -N --max-time 30 -o "$SSE_A2" -w '%{http_code}' \
    -X POST "$BASE_URL/api/chat" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"conversation_id":"smoke-a","message":"SMOKE-A 连续追问"}')
assert_eq "A 连续追问 chat HTTP 200" "200" "$CODE"
run_verify "A 连续追问 SSE 成功" sse "$SSE_A2" smoke-a SMOKE-MOCK-REPLY
run_verify "A 连续追问重放冻结 XML / 不重复注入 / window_size=2" a-second "$MOCK_LOG" "$DB"

echo "【4】用例 2：有合法 compaction 断档 → checkpoint + tail + after，不注入旧摘要/recent"
SSE_B="$WORK/b.sse"
CODE=$(curl -sS -N --max-time 30 -o "$SSE_B" -w '%{http_code}' \
    -X POST "$BASE_URL/api/chat" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"conversation_id":"smoke-b","message":"SMOKE-B 断档新问题"}')
assert_eq "B 断档 chat HTTP 200" "200" "$CODE"
run_verify "B 断档 SSE 成功" sse "$SSE_B" smoke-b SMOKE-MOCK-REPLY
run_verify "B 断档 mock 请求走 checkpoint 且不注入摘要/recent" b-request "$MOCK_LOG" "$DB"

echo "【5】用例 3：手动压缩（非流式 ChatSync 7 段摘要）→ 下一轮断档立即走新 checkpoint"
COMPACT_BODY="$WORK/compact.json"
CODE=$(curl -sS --max-time 30 -o "$COMPACT_BODY" -w '%{http_code}' \
    -X POST "$BASE_URL/api/conversations/smoke-c/compact" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{}')
assert_eq "C 手动压缩 HTTP 200" "200" "$CODE"
BODY="$(cat "$COMPACT_BODY")"
assert_eq "C 手动压缩返回 status=ok 且非 nothing_to_compact" "1" "$(printf '%s' "$BODY" | jq -r 'if .data.status == "ok" and .data.compaction.id and .data.compaction.tokens_before > 0 and .data.compaction.tokens_after > 0 then "1" else "0" end' 2>/dev/null || echo 0)"
assert_eq "C 手动压缩写入 1 条 compaction 行" "1" "$(sqlite3 "$DB" "select count(*) from conversation_compactions where conversation_id='smoke-c';")"
run_verify "C 手动压缩走非流式 ChatSync 并带旧历史" c-sync "$MOCK_LOG"

SSE_C="$WORK/c.sse"
CODE=$(curl -sS -N --max-time 30 -o "$SSE_C" -w '%{http_code}' \
    -X POST "$BASE_URL/api/chat" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"conversation_id":"smoke-c","message":"SMOKE-C 压缩后新问题"}')
assert_eq "C 压缩后断档 chat HTTP 200" "200" "$CODE"
run_verify "C 压缩后 SSE 成功" sse "$SSE_C" smoke-c SMOKE-MOCK-REPLY
run_verify "C 压缩后 mock 请求走新 checkpoint 且无 recent/summary" c-chat "$MOCK_LOG" "$DB"

echo "【6】日志与收尾检查"
LOG_HITS=$(grep -nE 'panic:|fatal error|\[compaction\].*(failed|overflow failed)|\[post_chat_group\].*error' "$SERVER_LOG" | head -5 || true)
if [ -n "$LOG_HITS" ]; then fail "服务日志无 panic/compaction 失败" "$LOG_HITS"; else pass "服务日志无 panic/compaction 失败"; fi

echo ""
echo "========== L3 结果：PASS=$PASS FAIL=$FAIL =========="
if [ "$FAIL" -ne 0 ]; then
    exit 1
fi
exit 0
