#!/bin/bash
# Fork & Rewind L3 冒烟（独立临时 SQLite + 脚本化 mock LLM/Embedding + 真实二进制）
#
# 覆盖：fork 复制/裁列/XML 矩阵/compaction 重映射/embedding 复制/profile 初始游标/费用隔离、
# fork/rewind 错误码与文案、源 rewind 不影响已 fork 子会话、链式 fork、无痕/归档/运行中、
# 手动压缩 stale 409 与成功、rewind 后 /usage 仍含截断尾部费用、idle 到期空跑。
# 不碰 prod/local 真实库、不读 server/.env、不依赖外网；trap 清理临时目录与进程。
# 用法: cd server && bash scripts/api-test-fork-rewind.sh
set -euo pipefail
cd "$(dirname "$0")/.." || exit 1

PORT=18087
MOCK_PORT=18802
BASE_URL="http://127.0.0.1:$PORT"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/xhan-fork-rewind-l3.XXXXXX")" || exit 1
CONF_DIR="$WORK/conf"
DB="$WORK/main.db"
BIN="$WORK/xhan-helper"
MOCK_LOG="$WORK/mock_requests.jsonl"
MOCK_SCRIPT="$WORK/mock_llm.py"
TEST_SCRIPT="$WORK/l3_test.py"
SERVER_LOG="$WORK/server.log"
SERVER_PID=""
MOCK_PID=""

stop_pid() {
    local pid="$1"
    [ -n "$pid" ] || return 0
    kill -0 "$pid" 2>/dev/null || return 0
    kill "$pid" 2>/dev/null || true
    local i=0
    while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 30 ]; do
        sleep 0.1
        i=$((i + 1))
    done
    if kill -0 "$pid" 2>/dev/null; then
        kill -9 "$pid" 2>/dev/null || true
    fi
    wait "$pid" 2>/dev/null || true
}

cleanup() {
    stop_pid "$SERVER_PID"
    stop_pid "$MOCK_PID"
    rm -rf "$WORK"
    echo ""
    echo "清理：临时配置 / 二进制 / SQLite / mock 进程 / 请求日志已删除"
}
trap cleanup EXIT

for p in "$PORT" "$MOCK_PORT"; do
    if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
        echo "端口 $p 已被占用，先清理再跑：" >&2
        lsof -nP -iTCP:"$p" -sTCP:LISTEN >&2
        exit 1
    fi
done

mkdir -p "$CONF_DIR" "$WORK/images"
cp conf/config.yaml "$CONF_DIR/config.yaml"
cat > "$CONF_DIR/config.l3.yaml" <<EOF
server:
  port: $PORT
  registration_enabled: true
  disable_background_tasks: false
db:
  driver: sqlite
  database: $DB
chat:
  idle_postprocess_minutes: 1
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

cat > "$MOCK_SCRIPT" <<'PY'
import json
import os
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = int(sys.argv[1])
LOG_PATH = sys.argv[2]
WORK = sys.argv[3]
LOCK = threading.Lock()

SUMMARY = "\n".join([
    "## Objective", "L3-MOCK-COMPACT-SUMMARY",
    "## Requirements", "保留需求",
    "## Decisions", "保留决策",
    "## Work State", "完成/进行中/阻塞",
    "## Next Move", "下一步",
    "## Relevant Files", "相关文件",
    "## Important Context", "重要上下文",
])


def wait_release(start_name, release_name, timeout=20):
    open(os.path.join(WORK, start_name), "w").close()
    deadline = time.time() + timeout
    target = os.path.join(WORK, release_name)
    while time.time() < deadline:
        if os.path.exists(target):
            return
        time.sleep(0.05)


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
                    f.write(json.dumps({"path": self.path, "body": {"_embedding": True}}) + "\n")
            data = json.dumps({"data": {"embedding": [0.001] * 1024}}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        if not self.path.endswith("/chat/completions"):
            self.send_response(404)
            self.end_headers()
            return
        with LOCK:
            with open(LOG_PATH, "a", encoding="utf-8") as f:
                f.write(json.dumps({"path": self.path, "stream": bool(body.get("stream")), "body": body}, ensure_ascii=False) + "\n")
        if body.get("stream"):
            all_text = ""
            for m in body.get("messages", []):
                c = m.get("content", "")
                if isinstance(c, list):
                    c = json.dumps(c, ensure_ascii=False)
                all_text += c + "\n"
            if "SLOW-CHAT" in all_text:
                wait_release("chat_started", "chat_release")
            chunks = [
                'data: {"id":"mock","choices":[{"index":0,"delta":{"content":"L3-MOCK-REPLY"},"finish_reason":null}]}\n\n',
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
        all_text = []
        last_user = ""
        sys_prompt = ""
        for m in msgs:
            c = m.get("content", "")
            if isinstance(c, list):
                c = json.dumps(c, ensure_ascii=False)
            all_text.append(c)
            if m.get("role") == "system" and not sys_prompt:
                sys_prompt = c
            if m.get("role") == "user":
                last_user = c
        joined = "\n".join(all_text)
        if "结构化摘要" in last_user or "七个二级标题" in last_user:
            if "SLOW-COMPACT" in joined:
                wait_release("compact_started", "compact_release")
            content = SUMMARY
        elif "用户画像提取助手" in sys_prompt or "<profile_extraction" in joined:
            content = "{}"
        elif "事件拼装" in sys_prompt:
            content = '{"assignments":[],"new_events":[],"event_updates":[],"merge":[]}'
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


ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
PY

python3 "$MOCK_SCRIPT" "$MOCK_PORT" "$MOCK_LOG" "$WORK" > "$WORK/mock.log" 2>&1 &
MOCK_PID=$!
sleep 0.3
if ! kill -0 "$MOCK_PID" 2>/dev/null; then
    echo "mock LLM 启动失败：" >&2
    cat "$WORK/mock.log" >&2 || true
    exit 1
fi
export LLM_API_KEY=placeholder-llm-key
export EMBEDDING_API_KEY=placeholder-embedding-key
export ALLOWED_USER=l3user
export XHAN_LLM_BASE_URL="http://127.0.0.1:$MOCK_PORT"
export XHAN_EMBEDDING_BASE_URL="http://127.0.0.1:$MOCK_PORT"

go build -o "$BIN" ./cmd/xhan-helper/ || { echo "编译失败"; exit 1; }
APP_ENV=l3 XHAN_CONF_DIR="$CONF_DIR" "$BIN" >> "$SERVER_LOG" 2>&1 &
SERVER_PID=$!
for i in $(seq 1 80); do
    sleep 0.5
    if curl -sf --max-time 2 "$BASE_URL/api/health" >/dev/null 2>&1; then
        break
    fi
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
        echo "服务启动失败：" >&2
        tail -60 "$SERVER_LOG" >&2
        exit 1
    fi
    if [ "$i" -eq 80 ]; then
        echo "服务启动超时：" >&2
        tail -60 "$SERVER_LOG" >&2
        exit 1
    fi
done

cat > "$TEST_SCRIPT" <<'PY'
import json
import os
import sqlite3
import sys
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone

BASE = "http://127.0.0.1:18087"
DB = sys.argv[1]
WORK = sys.argv[2]
PASS = 0
FAIL = 0


def check(name, cond, detail=""):
    global PASS, FAIL
    if cond:
        PASS += 1
        print(f"  ✅ {name}")
    else:
        FAIL += 1
        print(f"  ❌ {name}" + (f" :: {detail}" if detail else ""))


def api(method, path, body=None, token=None):
    data = None
    headers = {"X-API-Version": "1"}
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read().decode()
            return resp.status, (json.loads(raw) if raw.strip() else None)
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            payload = json.loads(raw) if raw.strip() else None
        except Exception:
            payload = {"raw": raw}
        return e.code, payload


def chat_stream(conv_id, message, token, out):
    data = json.dumps({"conversation_id": conv_id, "message": message}).encode()
    req = urllib.request.Request(BASE + "/api/chat", data=data, method="POST",
                                 headers={"X-API-Version": "1", "Content-Type": "application/json",
                                          "Authorization": f"Bearer {token}"})
    try:
        with urllib.request.urlopen(req, timeout=40) as resp:
            out["status"] = resp.status
            out["body"] = resp.read().decode()
    except urllib.error.HTTPError as e:
        out["status"] = e.code
        out["body"] = e.read().decode()
    except Exception as e:
        out["error"] = str(e)


def db():
    con = sqlite3.connect(DB, timeout=10)
    con.row_factory = sqlite3.Row
    con.execute("PRAGMA busy_timeout=5000")
    return con


def f(dt):
    # 与 Go sqlite 驱动（mattn/go-sqlite3）写库格式一致：UTC + 时分秒 + 去尾零小数 + +00:00，
    # 否则同秒边界 SQL 文本比较会因固定 6 位小数 vs 去尾零格式错判。
    base_s = dt.astimezone(timezone.utc).strftime("%Y-%m-%d %H:%M:%S")
    if dt.microsecond:
        base_s += "." + f"{dt.microsecond:06d}".rstrip("0")
    return base_s + "+00:00"


now = datetime.now(timezone.utc)
base = now - timedelta(hours=2)

print("【0】注册/登录并种子 fixture")
st, reg = api("POST", "/api/auth/register", {"username": "l3user", "password": "l3pass1234"})
check("注册 200 且返回 user_id/token", st == 200 and reg and reg.get("data", {}).get("user_id") and reg.get("data", {}).get("token"), f"{st} {reg}")
st, login = api("POST", "/api/auth/login", {"username": "l3user", "password": "l3pass1234"})
token = (login or {}).get("data", {}).get("token")
uid = (login or {}).get("data", {}).get("user_id")
check("登录 200 且 token/user_id 可用", st == 200 and token and uid, f"{st} {login}")

con = db()


def seed_conv(cid, title, extra="{}", deleted=0, default=0, mode="work", user=None, parent=None):
    con.execute(
        "insert into conversations (id,user_id,title,is_deleted,is_default,parent_id,mode,extra,created_at,updated_at) values (?,?,?,?,?,?,?,?,?,?)",
        (cid, user or uid, title, deleted, default, parent, mode, extra, f(base), f(now)),
    )


def seed_msg(mid, cid, role, content, at, extra=None, status=1, xml=None, tc=None, internal=0, subagent=0,
             req=None, resp=None, user=None, orig=None):
    con.execute(
        "insert into messages (id,conversation_id,user_id,role,content,original_content,xml_context,tool_calls_json,extra,request_json,response_json,status,is_internal,is_sub_agent,created_at) "
        "values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
        (mid, cid, user or uid, role, content, orig, xml, tc, extra, req, resp, status, internal, subagent, f(at)),
    )


# A：主 fixture（含 legacy/frozen XML、tool 轮、计划/compaction/摘要/分享/提醒/产物/费用）
seed_conv("A", "L3-A 源标题", extra='{"used_tool_ids":["calc"],"worker_tools":["content"]}')
seed_msg("A-u1", "A", "user", "L3A-Q1", base, extra="{}", xml="<legacy-q1/>", req='{"req":1}', resp='{"resp":1}')
seed_msg("A-a1", "A", "assistant", "L3A-A1", base + timedelta(seconds=1), extra='{"usage":{"prompt_tokens":777,"completion_tokens":11,"total_tokens":788}}', xml="<assistant-xml/>")
seed_msg("A-xf", "A", "user", "L3A-QX", base + timedelta(milliseconds=1500), extra='{"envelope_v":1}', xml="<frozen-qx/>")
seed_msg("A-u2", "A", "user", "L3A-Q2", base + timedelta(seconds=2), extra='{"envelope_v":1}', xml="<frozen-q2/>")
seed_msg("A-a2", "A", "assistant", "L3A-A2", base + timedelta(seconds=3), tc='[{"id":"call1"}]')
seed_msg("A-t1", "A", "tool", "tool-result", base + timedelta(seconds=4))
seed_msg("A-u3", "A", "user", "L3A-Q3", base + timedelta(seconds=5), extra='{"envelope_v":1}', xml="<frozen-q3/>")
seed_msg("A-a3", "A", "assistant", "L3A-A3", base + timedelta(seconds=6))
seed_msg("A-u4", "A", "user", "L3A-Q4", base + timedelta(seconds=7))
con.execute("insert into conversation_compactions (id,conversation_id,summary,resource_extra,keep_from_msg_id,through_msg_id,trigger_mode,tokens_before,tokens_after,model,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("A-cp-keep", "A", "L3A-KEEP", None, "A-u1", "A-u1", "auto", 100, 10, "mock-flash", f(base + timedelta(seconds=21))))
con.execute("insert into conversation_compactions (id,conversation_id,summary,resource_extra,keep_from_msg_id,through_msg_id,trigger_mode,tokens_before,tokens_after,model,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("A-cp-out", "A", "L3A-OUT", None, "A-u3", "A-u3", "auto", 100, 10, "mock-flash", f(base + timedelta(seconds=20))))
con.execute("insert into conversation_plans (id,user_id,conversation_id,goal,steps_json,updated_at) values (?,?,?,?,?,?)",
            ("A-plan", uid, "A", "g", "[]", f(now)))
con.execute("insert into conversation_summaries (id,conversation_id,user_id,summary_text,cover_from_msg_id,cover_to_msg_id,topics,status,created_at) values (?,?,?,?,?,?,?,?,?)",
            ("A-sum", "A", uid, "old-summary", "A-u1", "A-a1", "t", "active", f(base)))
con.execute("insert into message_shares (id,token,conversation_id,message_ids,created_by,visit_count,created_at) values (?,?,?,?,?,?,?)",
            ("A-share", "l3-share-token", "A", '["A-u1"]', uid, 0, f(base)))
con.execute("insert into artifacts (id,user_id,conversation_id,title,summary,tags,policy_version,html,created_at) values (?,?,?,?,?,?,?,?,?)",
            ("A-art", uid, "A", "t", "s", "a", 1, "<p>x</p>", f(base)))
con.execute("insert into reminders (id,user_id,conversation_id,content,deadline,recurrence_rule,status,notification_title,notification_body,trigger_message,trigger_message_msg_id,acknowledged_at,mentioned_at,created_at,updated_at) values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
            ("A-rem", uid, "A", "rem", f(now), "", "pending", "", "", "", "", f(now), f(now), f(now), f(now)))
con.execute("insert into embeddings (id,entity_type,entity_id,user_id,model,embedding,created_at,updated_at) values (?,?,?,?,?,?,?,?)",
            ("A-u1", "message", "A-u1", uid, "mock-embedding", "[0.1,0.2]", f(base), f(base)))
con.execute("insert into embeddings (id,entity_type,entity_id,user_id,model,embedding,created_at,updated_at) values (?,?,?,?,?,?,?,?)",
            ("A-u2", "message", "A-u2", uid, "mock-embedding", "[0.3,0.4]", f(base + timedelta(seconds=2)), f(base + timedelta(seconds=2))))
con.execute("insert into llm_model_prices (model,effective_date,price_hit,price_miss,price_output,price_hit_off,price_miss_off,price_output_off,peak_segments,weekend_all_off,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("mock-flash", "2020-01-01", 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, "", 0, f(now)))
con.execute("insert into llm_cost_details (date,user_id,category,sub_category,model,conv_id,prompt_tokens,prompt_cache_hit_tokens,prompt_cache_miss_tokens,completion_tokens,total_tokens,status,created_at) values (?,?,?,?,?,?,?,?,?,?,?,?,?)",
            ("2026-12-24", uid, "main_chat", "", "mock-flash", "A", 1000000, 1000000, 0, 0, 1000000, "ok", f(base + timedelta(seconds=7))))

# 其它会话
seed_conv("B", "L3-B 其它会话")
seed_msg("B-u1", "B", "user", "L3B-Q1", base)
seed_conv("A-archived", "L3-A 归档", deleted=1)
seed_msg("A-arch-u1", "A-archived", "user", "归档问题", base)
seed_conv("A-eph", "L3-A 无痕", extra='{"ephemeral":true}')
seed_msg("A-eph-u1", "A-eph", "user", "无痕问题1", base)
seed_msg("A-eph-a1", "A-eph", "assistant", "无痕回答1", base + timedelta(seconds=1))
seed_msg("A-eph-u2", "A-eph", "user", "无痕问题2", base + timedelta(seconds=2))
seed_conv("A-worker", "L3-A worker 子会话", parent="A", extra='{"subagent_type":"worker"}')
seed_msg("A-worker-u1", "A-worker", "user", "worker 问题", base)
seed_conv("OtherConv", "别人的会话", user="other-user-id")
seed_msg("OtherConv-u1", "OtherConv", "user", "别人问题", base, user="other-user-id")

# 手动压缩：C-cmp（慢摘要）+ C-cmp2（成功）+ C-usage（rewind 后 /usage 费用）
long = "L3内容" * 300
for cid, prefix in [("C-cmp", "SLOW-COMPACT"), ("C-cmp2", "NORMAL-COMPACT")]:
    seed_conv(cid, cid + " 标题")
    seed_msg(cid + "-u1", cid, "user", f"{prefix} 问题一 " + long, base + timedelta(minutes=10))
    seed_msg(cid + "-a1", cid, "assistant", f"{prefix} 回答一 " + long, base + timedelta(minutes=10, seconds=1))
    seed_msg(cid + "-u2", cid, "user", f"{prefix} 问题二 " + long, base + timedelta(minutes=10, seconds=2))
    seed_msg(cid + "-a2", cid, "assistant", f"{prefix} 回答二 " + long, base + timedelta(minutes=10, seconds=3))
seed_conv("C-usage", "C-usage")
seed_msg("C-usage-u1", "C-usage", "user", "usage 问题1", base + timedelta(minutes=20))
seed_msg("C-usage-a1", "C-usage", "assistant", "usage 回答1", base + timedelta(minutes=20, seconds=1))
seed_msg("C-usage-u2", "C-usage", "user", "usage 问题2", base + timedelta(minutes=20, seconds=2))
con.execute("insert into llm_cost_details (date,user_id,category,sub_category,model,conv_id,prompt_tokens,prompt_cache_hit_tokens,prompt_cache_miss_tokens,completion_tokens,total_tokens,status,created_at) values (?,?,?,?,?,?,?,?,?,?,?,?,?)",
            ("2026-12-24", uid, "main_chat", "", "mock-flash", "C-usage", 2000000, 2000000, 0, 0, 2000000, "ok", f(base + timedelta(minutes=20, seconds=2))))

# 运行中 chat 用会话 + idle 空跑会话
seed_conv("C-run", "C-run")
seed_conv("C-idle", "C-idle")
seed_msg("C-idle-u1", "C-idle", "user", "idle 问题1", base + timedelta(minutes=30))
seed_msg("C-idle-a1", "C-idle", "assistant", "idle 回答1", base + timedelta(minutes=30, seconds=1))
idle_cursor = json.dumps({"t": (base + timedelta(minutes=30)).strftime("%Y-%m-%dT%H:%M:%SZ"), "id": "C-idle-u1"}, separators=(",", ":"))
con.execute("insert into postprocess_states (consumer,scope_type,scope_id,cursor,revision,updated_at) values (?,?,?,?,?,?)",
            ("profile_extract", "conversation", "C-idle", idle_cursor, 3, f(now)))
con.execute("insert into delayed_tasks (id,user_id,task_type,task_meta,status,retry_count,process_at,created_at) values (?,?,?,?,?,?,?,?)",
            ("idle-task-1", uid, "conversation_idle", json.dumps({"conv_id": "C-idle"}), "pending", 0, f(now - timedelta(seconds=5)), f(now)))
# assistant 目标（仅 API 兼容，inclusive）：保留目标、只隐藏其后；through==目标 compaction 保留
seed_conv("C-asst", "C-asst")
seed_msg("C-asst-u1", "C-asst", "user", "asst 问题1", base + timedelta(minutes=35))
seed_msg("C-asst-a1", "C-asst", "assistant", "asst 回答1", base + timedelta(minutes=35, seconds=1))
seed_msg("C-asst-u2", "C-asst", "user", "asst 问题2", base + timedelta(minutes=35, seconds=2))
seed_msg("C-asst-a2", "C-asst", "assistant", "asst 回答2", base + timedelta(minutes=35, seconds=3))
con.execute("insert into conversation_compactions (id,conversation_id,summary,resource_extra,keep_from_msg_id,through_msg_id,trigger_mode,tokens_before,tokens_after,model,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("C-asst-cp-keep", "C-asst", "KEEP", None, None, "C-asst-a1", "auto", 100, 10, "mock-flash", f(base + timedelta(minutes=35, seconds=5))))
con.execute("insert into conversation_compactions (id,conversation_id,summary,resource_extra,keep_from_msg_id,through_msg_id,trigger_mode,tokens_before,tokens_after,model,created_at) values (?,?,?,?,?,?,?,?,?,?,?)",
            ("C-asst-cp-out", "C-asst", "OUT", None, None, "C-asst-u2", "auto", 100, 10, "mock-flash", f(base + timedelta(minutes=35, seconds=6))))
con.commit()
con.close()

st_idle0, res_idle0 = api("POST", "/api/conversations/C-idle/rewind", {"message_id": "C-idle-u1"}, token)
check("C-idle 先 rewind 到 u1（隐藏尾部，供 idle 到期空跑）", st_idle0 == 200, f"{st_idle0} {res_idle0}")

print("【1】Fork 主链路与复制语义（B1）")
st_src0, usage_src0 = api("GET", "/api/conversations/A/usage", token=token)
src_usage_before = (usage_src0 or {}).get("data") or {}
check("源会话 /usage 可读（fork 前）", st_src0 == 200 and src_usage_before.get("conversation_cost", 0) > 0 and src_usage_before.get("context_tokens") == 777, f"{st_src0} {usage_src0}")
st, res = api("POST", "/api/conversations/A/fork", {"message_id": "A-u2"}, token)
data = (res or {}).get("data") or {}
F1 = data.get("id")
check("fork user2 200 且返回新会话/来源字段", st == 200 and F1 and data.get("title") == "L3-A 源标题" and data.get("mode") == "work" and data.get("ephemeral") is False and data.get("forked_from_conversation_id") == "A" and data.get("forked_from_message_id") == "A-u2", f"{st} {res}")
if F1:
    con = db()
    rows = con.execute("select * from messages where conversation_id=? order by created_at asc, id asc", (F1,)).fetchall()
    check("F1 只复制严格早于 user2 目标的 3 条可见消息（不含目标）且顺序正确", [r["content"] for r in rows] == ["L3A-Q1", "L3A-A1", "L3A-QX"], str([(r["id"], r["content"]) for r in rows]))
    m = {r["content"]: r for r in rows}
    check("复制行裁掉 request_json/response_json/status=1 且新 ID 单调", all(r["request_json"] is None and r["response_json"] is None and r["status"] == 1 for r in rows) and rows[0]["id"] < rows[1]["id"] < rows[2]["id"], str([(r["id"], r["request_json"], r["response_json"], r["status"]) for r in rows]))
    q1 = m.get("L3A-Q1")
    qx = m.get("L3A-QX")
    ex1 = json.loads(q1["extra"] or "{}") if q1 else {}
    check("legacy XML 清空并写 fork_legacy_replay", q1 and q1["xml_context"] is None and ex1.get("fork_legacy_replay") is True, f"{q1['xml_context'] if q1 else None} {q1['extra'] if q1 else None}")
    check("envelope_v>=1 保留 frozen XML", qx and qx["xml_context"] == "<frozen-qx/>" and "fork_legacy_replay" not in json.loads(qx["extra"] or "{}"), f"{qx['xml_context'] if qx else None} {qx['extra'] if qx else None}")
    check("目标 user2 未被复制且后续消息不在集合", "L3A-Q2" not in m and "L3A-A2" not in m, str(list(m.keys())))
    a1 = m.get("L3A-A1")
    check("非 user XML 置空", a1 and a1["xml_context"] is None, str(a1["xml_context"] if a1 else None))
    fextra = con.execute("select extra from conversations where id=?", (F1,)).fetchone()
    fex = json.loads(fextra["extra"] or "{}") if fextra else {}
    check("会话 extra 白名单复制（无 worker_tools/ephemeral）", fex.get("used_tool_ids") == ["calc"] and "worker_tools" not in fex and "ephemeral" not in fex, str(fextra["extra"] if fextra else None))
    comps = con.execute("select * from conversation_compactions where conversation_id=?", (F1,)).fetchall()
    check("compaction 复制且 through/keep_from 重映射到新 ID", len(comps) == 1 and comps[0]["summary"] == "L3A-KEEP" and comps[0]["through_msg_id"] == q1["id"] and comps[0]["keep_from_msg_id"] == q1["id"], str([dict(c) for c in comps]))
    map_xf = qx["id"]
    map_a1 = a1["id"]
    stt = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id=?", (F1,)).fetchone()
    try:
        cur = json.loads(stt["cursor"]) if stt else {}
    except Exception:
        cur = {}
    check("profile_extract 初始游标指向已复制集合最后一条 user 副本（不含目标）", stt and cur.get("id") == map_xf and stt["revision"] == 0, str(dict(stt) if stt else None))
    embs = con.execute("select * from embeddings where entity_type='message' and entity_id=?", (q1["id"],)).fetchone()
    check("embedding 复制到新消息 ID 且保留向量", embs and embs["embedding"] == "[0.1,0.2]" and embs["user_id"] == uid, str(dict(embs) if embs else None))
    for table in ("conversation_plans", "conversation_summaries", "message_shares", "artifacts", "reminders"):
        cnt = con.execute(f"select count(*) from {table} where conversation_id=?", (F1,)).fetchone()[0]
        check(f"F1 不复制 {table}", cnt == 0, f"count={cnt}")
    cnt = con.execute("select count(*) from llm_cost_details where conv_id=?", (F1,)).fetchone()[0]
    check("F1 不复制 llm_cost_details", cnt == 0, f"count={cnt}")
    st_a, usage_f1 = api("GET", f"/api/conversations/{F1}/usage", token=token)
    d = (usage_f1 or {}).get("data") or {}
    a1extra = json.loads(m.get("L3A-A1")["extra"] or "{}") if m.get("L3A-A1") else {}
    check("F1 /usage conversation_cost=0 且 context_tokens 取复制历史最新 assistant usage", st_a == 200 and d.get("conversation_cost") == 0 and d.get("window_cost") == 0 and d.get("context_tokens") == 777, f"{st_a} {usage_f1}")
    check("F1 复制消息 extra.usage 原样保留", (a1extra.get("usage") or {}).get("prompt_tokens") == 777, str(a1extra))
    con.execute("insert into llm_cost_details (date,user_id,category,sub_category,model,conv_id,prompt_tokens,prompt_cache_hit_tokens,prompt_cache_miss_tokens,completion_tokens,total_tokens,status,created_at) values (?,?,?,?,?,?,?,?,?,?,?,?,?)",
                ("2026-12-24", uid, "main_chat", "", "mock-flash", F1, 10000, 10000, 0, 0, 10000, "ok", f(now)))
    con.commit()
    st_a2, usage_f1b = api("GET", f"/api/conversations/{F1}/usage", token=token)
    db1 = (usage_f1b or {}).get("data") or {}
    check("F1 /usage 只计 A1 自身费用（window_cost == conversation_cost）", st_a2 == 200 and db1.get("conversation_cost", 0) > 0 and abs(float(db1.get("window_cost", 0)) - float(db1.get("conversation_cost", 0))) < 1e-9, f"{st_a2} {usage_f1b}")
    st_src1, usage_src1 = api("GET", "/api/conversations/A/usage", token=token)
    src_usage_after = (usage_src1 or {}).get("data") or {}
    check("fork 后源会话 /usage 不受影响", st_src1 == 200 and src_usage_after == src_usage_before, f"{st_src1} before={src_usage_before} after={src_usage_after}")
    # 源会话未变
    src_cnt = con.execute("select count(*) from messages where conversation_id='A'").fetchone()[0]
    check("源会话消息不变（9 条）", src_cnt == 9, f"count={src_cnt}")
    # 列表包含 forked_from_*
    st_l, lst = api("GET", "/api/conversations?limit=50", token=token)
    convs = (lst or {}).get("data", {}).get("conversations") or []
    f1row = next((c for c in convs if c.get("id") == F1), None)
    check("列表返回 F1 且含 forked_from_* 字段", st_l == 200 and f1row and f1row.get("forked_from_conversation_id") == "A" and f1row.get("forked_from_message_id") == "A-u2", str(f1row))
    con.close()

print("【2】Fork 标题与错误映射（B5/B6）")
st, res = api("POST", "/api/conversations/A/fork", {"message_id": "A-u1", "title": "  自定义标题  "}, token)
check("显式 title trim 后生效", st == 200 and res["data"]["title"] == "自定义标题", f"{st} {res}")
st, res = api("POST", "/api/conversations/A/fork", {"message_id": "A-u1", "title": "   "}, token)
check("空白 title 沿用源标题", st == 200 and res["data"]["title"] == "L3-A 源标题", f"{st} {res}")
F_A1 = res["data"]["id"] if st == 200 else None
err_cases = [
    ("缺失 message_id 400", "A", {"message_id": " "}, 400, ""),
    ("title 超 200 rune 400", "A", {"message_id": "A-u1", "title": "中" * 201}, 400, ""),
    ("带 tool_calls assistant 400", "A", {"message_id": "A-a2"}, 400, "该消息不能作为分叉边界"),
    ("tool 角色 400", "A", {"message_id": "A-t1"}, 400, "该消息不能作为分叉边界"),
    ("不存在消息 404", "A", {"message_id": "nope"}, 404, "message not found"),
    ("跨会话消息 404", "A", {"message_id": "B-u1"}, 404, "message not found"),
    ("归档源 409", "A-archived", {"message_id": "A-arch-u1"}, 409, "归档会话需先恢复"),
    ("无痕源 409", "A-eph", {"message_id": "A-eph-u1"}, 409, "无痕会话不支持分叉"),
    ("worker 子会话 409", "A-worker", {"message_id": "A-worker-u1"}, 409, "子会话不支持该操作"),
    ("非属主 403", "OtherConv", {"message_id": "OtherConv-u1"}, 403, "access denied"),
    ("不存在会话 404", "nope", {"message_id": "x"}, 404, "conversation not found"),
]
for name, cid, body, want, frag in err_cases:
    st, res = api("POST", f"/api/conversations/{cid}/fork", body, token)
    ok = st == want and (not frag or frag in json.dumps(res, ensure_ascii=False))
    check(name, ok, f"{st} {res}")

print("【3】Fork 子会话再 fork + 源 rewind 互不影响（B2/B3/B4）")
st, res = api("POST", f"/api/conversations/{F1}/fork", {"message_id": map_xf}, token)
F2 = ((res or {}).get("data") or {}).get("id")
con = db()
f2_cnt = con.execute("select count(*) from messages where conversation_id=?", (F2,)).fetchone()[0] if F2 else -1
check("F1 再 fork 到 user 副本成功（严格早于目标 2 条历史）", st == 200 and F2 and f2_cnt == 2, f"{st} {res} cnt={f2_cnt}")
st, res = api("POST", "/api/conversations/A/rewind", {"message_id": "A-u2"}, token)
d = (res or {}).get("data") or {}
check("源 A rewind 到 user2 200 且响应字段正确", st == 200 and d.get("status") == "rewound" and d.get("conversation_id") == "A" and d.get("message_id") == "A-u2", f"{st} {res}")
if st == 200:
    vis = con.execute("select id from messages where conversation_id='A' and status=1 order by created_at asc, id asc").fetchall()
    check("user 目标 exclusive：A 仅剩严格早于 u2 的 u1/a1/xf，目标 u2 及其后全部 status=2", [r["id"] for r in vis] == ["A-u1", "A-a1", "A-xf"] and con.execute("select count(*) from messages where conversation_id='A' and status=2").fetchone()[0] == 6 and con.execute("select status from messages where id='A-u2'").fetchone()[0] == 2, str([r["id"] for r in vis]))
    check("A 计划清空", con.execute("select count(*) from conversation_plans where conversation_id='A'").fetchone()[0] == 0)
    comps = [r["id"] for r in con.execute("select id from conversation_compactions where conversation_id='A' order by id").fetchall()]
    check("越界 compaction 删除/边界内（through u1 < u2）保留", comps == ["A-cp-keep"], str(comps))
    for table, idcol, wid in (("conversation_summaries", "id", "A-sum"), ("message_shares", "id", "A-share"), ("reminders", "id", "A-rem"), ("artifacts", "id", "A-art")):
        cnt = con.execute(f"select count(*) from {table} where {idcol}=?", (wid,)).fetchone()[0]
        check(f"rewind 保留 {table}", cnt == 1, f"count={cnt}")
    check("rewind 保留 A 费用行", con.execute("select count(*) from llm_cost_details where conv_id='A'").fetchone()[0] == 1)
    stt = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='A'").fetchone()
    try:
        cur_mid = json.loads(stt["cursor"]) if stt and stt["cursor"] else {}
    except Exception:
        cur_mid = {}
    check("rewind 后 profile_extract 游标严格早于 u2（指向 xf）且 revision=1", stt and stt["revision"] == 1 and cur_mid.get("id") == "A-xf", str(dict(stt) if stt else None))
    f1_rows = con.execute("select content from messages where conversation_id=? order by created_at asc, id asc", (F1,)).fetchall()
    f2_rows = con.execute("select content from messages where conversation_id=? order by created_at asc, id asc", (F2,)).fetchall() if F2 else []
    check("A rewind 不影响 F1/F2 内容与顺序", [r["content"] for r in f1_rows] == ["L3A-Q1", "L3A-A1", "L3A-QX"] and [r["content"] for r in f2_rows] == ["L3A-Q1", "L3A-A1"], f"F1={[r['content'] for r in f1_rows]} F2={[r['content'] for r in f2_rows]}")
    # 重复 rewind 同一 user 目标：目标已不可见 → 400 边界错误，不改消息/游标/revision
    st2, res2 = api("POST", "/api/conversations/A/rewind", {"message_id": "A-u2"}, token)
    stt2 = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='A'").fetchone()
    check("重复 user rewind 400 边界错误且状态不变", st2 == 400 and "该消息不能作为回退目标" in json.dumps(res2, ensure_ascii=False) and stt2["revision"] == 1 and stt2["cursor"] == stt["cursor"] and con.execute("select count(*) from messages where conversation_id='A' and status=1").fetchone()[0] == 3, f"{st2} {res2} {dict(stt2)}")
    # 再 rewind 到更早的 user1：隐藏 u1/a1/xf（0 条可见），through==目标 u1 的 compaction 一并删除，游标空串
    st3, res3 = api("POST", "/api/conversations/A/rewind", {"message_id": "A-u1"}, token)
    stt3 = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='A'").fetchone()
    comps3 = [r["id"] for r in con.execute("select id from conversation_compactions where conversation_id='A' order by id").fetchall()]
    check("再 rewind 到 user1：0 条可见、compaction through 目标删除、游标空串、revision=2", st3 == 200 and con.execute("select count(*) from messages where conversation_id='A' and status=1").fetchone()[0] == 0 and comps3 == [] and stt3["revision"] == 2 and (stt3["cursor"] or "") == "", f"{st3} {res3} {dict(stt3)} comps={comps3}")
    st4, res4 = api("POST", "/api/conversations/A/rewind", {"message_id": "A-u1"}, token)
    check("重复 rewind user1 仍 400 且状态不变", st4 == 400 and "该消息不能作为回退目标" in json.dumps(res4, ensure_ascii=False), f"{st4} {res4}")

print("【3b】assistant 目标 inclusive 兼容（仅 API）")
st_as, res_as = api("POST", "/api/conversations/C-asst/rewind", {"message_id": "C-asst-a1"}, token)
vis_as = [r["id"] for r in con.execute("select id from messages where conversation_id='C-asst' and status=1 order by created_at asc, id asc").fetchall()]
comps_as = [r["id"] for r in con.execute("select id from conversation_compactions where conversation_id='C-asst' order by id").fetchall()]
stt_as = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='C-asst'").fetchone()
try:
    as_cur = json.loads(stt_as["cursor"]) if stt_as and stt_as["cursor"] else {}
except Exception:
    as_cur = {}
check("assistant 目标保留自身且只隐藏其后消息", st_as == 200 and vis_as == ["C-asst-u1", "C-asst-a1"] and con.execute("select count(*) from messages where conversation_id='C-asst' and status=2").fetchone()[0] == 2, f"{st_as} {res_as} vis={vis_as}")
check("assistant 目标 through==目标 compaction 保留、through>目标删除", comps_as == ["C-asst-cp-keep"], str(comps_as))
check("assistant 目标 profile 游标含端点（u1）且 revision=1", stt_as and stt_as["revision"] == 1 and as_cur.get("id") == "C-asst-u1", str(dict(stt_as) if stt_as else None))
st_as2, res_as2 = api("POST", "/api/conversations/C-asst/rewind", {"message_id": "C-asst-a1"}, token)
stt_as2 = con.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='C-asst'").fetchone()
check("重复 rewind 同一 assistant 目标仍 200 且 revision+1、可见不变", st_as2 == 200 and stt_as2["revision"] == 2 and stt_as2["cursor"] == stt_as["cursor"] and [r["id"] for r in con.execute("select id from messages where conversation_id='C-asst' and status=1 order by created_at asc, id asc").fetchall()] == ["C-asst-u1", "C-asst-a1"], f"{st_as2} {res_as2} {dict(stt_as2)}")

print("【4】Rewind 错误映射与无痕 rewind（B5/B6）")
st, res = api("POST", "/api/conversations/A-eph/rewind", {"message_id": "A-eph-u1"}, token)
check("无痕会话 rewind 允许 200 且 user 目标自身隐藏（0 条可见）", st == 200 and con.execute("select count(*) from messages where conversation_id='A-eph' and status=1").fetchone()[0] == 0, f"{st} {res}")
err_cases = [
    ("缺失 message_id 400", "A", {"message_id": ""}, 400, ""),
    ("归档会话 rewind 409", "A-archived", {"message_id": "A-arch-u1"}, 409, "归档会话需先恢复"),
    ("worker 子会话 rewind 409", "A-worker", {"message_id": "A-worker-u1"}, 409, "子会话不支持该操作"),
    ("不存在会话 404", "nope", {"message_id": "x"}, 404, "conversation not found"),
    ("不存在消息 404", "B", {"message_id": "nope"}, 404, "message not found"),
    ("跨会话消息 404", "B", {"message_id": "C-idle-u1"}, 404, "message not found"),
    ("非属主 403", "OtherConv", {"message_id": "OtherConv-u1"}, 403, "access denied"),
]
for name, cid, body, want, frag in err_cases:
    st, res = api("POST", f"/api/conversations/{cid}/rewind", body, token)
    ok = st == want and (not frag or frag in json.dumps(res, ensure_ascii=False))
    check(name, ok, f"{st} {res}")
# 不安全/已删消息边界（临时会话）
seed_conv("R-err", "R-err")
seed_msg("R-err-u1", "R-err", "user", "q", base)
seed_msg("R-err-tc", "R-err", "assistant", "tc", base + timedelta(seconds=1), tc='[{"id":"c"}]')
seed_msg("R-err-del", "R-err", "user", "del", base + timedelta(seconds=2), status=2)
seed_msg("R-err-int", "R-err", "user", "int", base + timedelta(seconds=3), internal=1)
con.commit()
for name, mid in (("带 tool_calls assistant 400", "R-err-tc"), ("已删消息 400", "R-err-del"), ("内部消息 400", "R-err-int")):
    st, res = api("POST", "/api/conversations/R-err/rewind", {"message_id": mid}, token)
    check(name, st == 400 and "该消息不能作为回退目标" in json.dumps(res, ensure_ascii=False), f"{st} {res}")

print("【5】无痕守卫与归档列表（B6）")
st, res = api("PATCH", "/api/conversations/A/ephemeral", {"ephemeral": True}, token)
check("被 fork 的源切无痕 409 中文", st == 409 and "该会话已有分叉，不能切换为无痕" in json.dumps(res, ensure_ascii=False), f"{st} {res}")
leaf = F2 or F_A1
st, res = api("PATCH", f"/api/conversations/{leaf}/ephemeral", {"ephemeral": True}, token)
check("无 fork 后代的子会话自身可切无痕 200", st == 200, f"leaf={leaf} {st} {res}")
st, res = api("PATCH", "/api/conversations/A-archived/ephemeral", {"ephemeral": True}, token)
check("非 fork 归档会话切无痕 404", st == 404, f"{st} {res}")
# 源归档后仍 409（A 此刻活跃；归档 F1 后 A 已有 fork 子会话，再归档 A 测试）
st, del_res = api("DELETE", f"/api/conversations/{F1}", token=token)
check("归档 fork 子会话 F1 200", st == 200, f"{st} {del_res}")
st_arch_guard, res_arch_guard = api("PATCH", "/api/conversations/A/ephemeral", {"ephemeral": True}, token)
check("归档 fork 子会话后源仍 409", st_arch_guard == 409 and "该会话已有分叉" in json.dumps(res_arch_guard, ensure_ascii=False), f"del={st} {st_arch_guard} {res_arch_guard}")
st, lst = api("GET", "/api/conversations?archived=true&limit=50", token=token)
arch = (lst or {}).get("data", {}).get("conversations") or []
f1arch = next((c for c in arch if c.get("id") == F1), None)
check("归档列表含 F1 及 forked_from_* 字段", st == 200 and f1arch and f1arch.get("forked_from_conversation_id") == "A" and f1arch.get("forked_from_message_id") == "A-u2", str(f1arch))

print("【6】手动压缩 stale 409 / 成功 / rewind 后 /usage（B10）")
res_box = {}


def slow_compact():
    st_, r_ = api("POST", "/api/conversations/C-cmp/compact", {}, token)
    res_box["st"] = st_
    res_box["res"] = r_


th = threading.Thread(target=slow_compact)
th.start()
for _ in range(100):
    if os.path.exists(os.path.join(WORK, "compact_started")):
        break
    time.sleep(0.1)
check("慢压缩请求已到达 mock", os.path.exists(os.path.join(WORK, "compact_started")))
st_rw, res_rw = api("POST", "/api/conversations/C-cmp/rewind", {"message_id": "C-cmp-a1"}, token)
check("压缩进行中 rewind 不被阻塞（200）", st_rw == 200, f"{st_rw} {res_rw}")
open(os.path.join(WORK, "compact_release"), "w").close()
th.join(timeout=30)
check("压缩完成后边界 stale 返回 409 中文", res_box.get("st") == 409 and "会话内容已变化，请重新压缩" in json.dumps(res_box.get("res"), ensure_ascii=False), f"{res_box}")

st, res = api("POST", "/api/conversations/C-cmp2/compact", {}, token)
d = (res or {}).get("data") or {}
check("正常手动压缩 200 且返回 compaction", st == 200 and d.get("status") == "ok" and (d.get("compaction") or {}).get("id") and d["compaction"].get("tokens_before", 0) > 0, f"{st} {res}")
st, res = api("POST", "/api/conversations/C-usage/rewind", {"message_id": "C-usage-u1"}, token)
check("C-usage rewind 200", st == 200, f"{st} {res}")
st, usage = api("GET", "/api/conversations/C-usage/usage", token=token)
d = (usage or {}).get("data") or {}
check("rewind 后 /usage 仍计入被截断尾部费用（conversation_cost>0）", st == 200 and d.get("conversation_cost", 0) > 0, f"{st} {usage}")

print("【7】流式中并发 fork/rewind 409 + stop 200（B6）")
chat_res = {}
t_chat = threading.Thread(target=chat_stream, args=("C-run", "SLOW-CHAT 流式测试", token, chat_res))
t_chat.start()
for _ in range(100):
    if os.path.exists(os.path.join(WORK, "chat_started")):
        break
    time.sleep(0.1)
check("慢 chat 已到达 mock", os.path.exists(os.path.join(WORK, "chat_started")))
st_fk, res_fk = api("POST", "/api/conversations/C-run/fork", {"message_id": "whatever"}, token)
st_rw2, res_rw2 = api("POST", "/api/conversations/C-run/rewind", {"message_id": "whatever"}, token)
check("流式中 fork 409 正在生成", st_fk == 409 and "正在生成，请先停止" in json.dumps(res_fk, ensure_ascii=False), f"{st_fk} {res_fk}")
check("流式中 rewind 409 正在生成", st_rw2 == 409 and "正在生成，请先停止" in json.dumps(res_rw2, ensure_ascii=False), f"{st_rw2} {res_rw2}")
st_stop, res_stop = api("POST", "/api/chat/stop", {"conversation_id": "C-run"}, token)
check("chat/stop 返回 stopped=true", st_stop == 200 and (res_stop or {}).get("data", {}).get("stopped") is True, f"{st_stop} {res_stop}")
open(os.path.join(WORK, "chat_release"), "w").close()
t_chat.join(timeout=30)
check("慢 chat 线程结束且 HTTP 200", chat_res.get("status") == 200, str(chat_res))
# 结束后 token 注销：同参数 fork 应走到消息校验 404（非 409）
for _ in range(50):
    st_after, res_after = api("POST", "/api/conversations/C-run/fork", {"message_id": "whatever"}, token)
    if st_after != 409:
        break
    time.sleep(0.1)
check("chat 结束后 fork 不再 409（消息不存在 404）", st_after == 404, f"{st_after} {res_after}")

print("【8】rewind 后 idle 到期空跑（等待 cron 30s tick）")
done = False
deadline = time.time() + 45
while time.time() < deadline:
    c2 = db()
    row = c2.execute("select status from delayed_tasks where id='idle-task-1'").fetchone()
    st_row = c2.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='C-idle'").fetchone()
    c2.close()
    if row and row["status"] == "done":
        done = True
        break
    time.sleep(1)
check("到期 conversation_idle 任务完成（done）", done)
c2 = db()
st_row = c2.execute("select cursor, revision from postprocess_states where consumer='profile_extract' and scope_type='conversation' and scope_id='C-idle'").fetchone()
hidden_u1 = c2.execute("select status from messages where id='C-idle-u1'").fetchone()
hidden_a1 = c2.execute("select status from messages where id='C-idle-a1'").fetchone()
c2.close()
# 初始 revision=3 → rewind（旧游标=目标 u1 → 严格早于目标无 user → 空串）+1=4 → idle runner CAS 成功 +1=5；
# 目标 u1 与其后 a1 全部隐藏，空游标+无可见消息不兜底重抽旧消息
check("idle 空跑不兜底重抽旧消息（游标为空、revision 严格 +1、目标与尾部均 status=2）", st_row and (st_row["cursor"] or "") == "" and st_row["revision"] == 5 and hidden_u1 and hidden_u1["status"] == 2 and hidden_a1 and hidden_a1["status"] == 2, f"{dict(st_row) if st_row else None} hidden_u1={dict(hidden_u1) if hidden_u1 else None} hidden={dict(hidden_a1) if hidden_a1 else None}")
con.close()

print("")
print(f"RESULT PASS={PASS} FAIL={FAIL}")
sys.exit(1 if FAIL else 0)
PY

RC=0
python3 "$TEST_SCRIPT" "$DB" "$WORK" || RC=$?
if [ "$RC" -ne 0 ]; then
    echo "服务端日志尾部："
    tail -80 "$SERVER_LOG"
fi
exit "$RC"
