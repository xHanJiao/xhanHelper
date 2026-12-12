#!/usr/bin/env python3
"""把 pytest JUnit + cef_check 输出汇总成离线 HTML（P0b 报告）。"""

from __future__ import annotations

import argparse
import html
import json
import re
import time
import xml.etree.ElementTree as ET
from pathlib import Path

from .catalog import collect

# pytest-timeout 2.4.0 的固定失败消息（pytest.fail 会加 `Failed: ` 前缀；
# setup/teardown 超时会被 pytest 包成 `failed on setup with "Failed: Timeout ..."`）。
# 升级插件时由 test_coordinator 的契约测试先红。
TIMEOUT_RE = re.compile(
    r'(?:^|with ")(?:Failed: )?Timeout \(>[\d.]+s\) from pytest-timeout\.'
)


def parse_junit(path: Path):
    if not path.is_file():
        return []
    root = ET.parse(path).getroot()
    cases = []
    for case in root.iter("testcase"):
        failure = case.find("failure")
        error = case.find("error")
        skipped = case.find("skipped")
        status = "passed"
        detail = ""
        timeout = False
        if failure is not None or error is not None:
            node = failure if failure is not None else error
            status = "failed"
            message = node.get("message") or ""
            text = node.text or ""
            # 我们自己写的 JUnit 会同时带 message 与正文；正文已含首行时不要重复拼接。
            detail = text if message and text.startswith(message) else message + "\n" + text
            first_line = (message or text).strip().split("\n", 1)[0]
            timeout = bool(TIMEOUT_RE.search(first_line))
        elif skipped is not None:
            status = "skipped"
            detail = skipped.get("message") or ""
        retry_status = case.get("retry_status", "")
        retry_detail = ""
        retry_time = 0.0
        if retry_status:
            system_out = case.findtext("system-out")
            try:
                payload = json.loads(system_out) if system_out else None
            except json.JSONDecodeError:
                payload = None
            if isinstance(payload, dict) and payload.get("status") in ("passed", "failed", "skipped"):
                retry_status = str(payload.get("status") or retry_status)
                retry_detail = str(payload.get("detail") or "")
                try:
                    retry_time = float(payload.get("time") or 0)
                except (TypeError, ValueError):
                    retry_time = 0.0
        cases.append({
            "name": case.get("name", ""),
            "classname": case.get("classname", ""),
            "time": float(case.get("time") or 0),
            "status": status,
            "detail": detail.strip(),
            "timeout": timeout,
            "flaky": case.get("flaky") == "1",
            "retry_status": retry_status,
            "retry_detail": retry_detail,
            "retry_time": retry_time,
        })
    return cases


def parse_gates(path: Path):
    if not path.is_file():
        return []
    try:
        data = json.loads(path.read_text())
    except Exception:
        return []
    return data if isinstance(data, list) else []


def parse_artifacts(root: Path):
    if not root.is_dir():
        return []
    items = []
    for entry in sorted(root.iterdir()):
        if not entry.is_dir():
            continue
        files = sorted(p.name for p in entry.iterdir() if p.is_file())
        items.append({"name": entry.name, "files": files})
    return items


def parse_state_records(root: Path):
    """读 run / job 目录下的 state/leaks.jsonl；单行坏了跳过，不拖垮报告。"""
    if not root.is_dir():
        return []
    records = []
    for path in sorted(root.rglob("state/leaks.jsonl")):
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except OSError:
            continue
        for line in lines:
            line = line.strip()
            if not line:
                continue
            try:
                record = json.loads(line)
            except json.JSONDecodeError:
                continue
            if isinstance(record, dict):
                records.append(record)
    return records


def parse_state_meta(root: Path):
    if not root.is_dir():
        return []
    metas = []
    for path in sorted(root.rglob("state/meta.json")):
        try:
            meta = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            continue
        if isinstance(meta, dict):
            metas.append(meta)
    return metas


def _state_value(value) -> str:
    text = value if isinstance(value, str) else json.dumps(value, ensure_ascii=False)
    return text if len(text) <= 160 else text[:157] + "…"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--slug", default="uitest-probe")
    parser.add_argument("--junit", required=True)
    parser.add_argument("--cef-log", required=True)
    parser.add_argument("--instance", required=True)
    parser.add_argument("--gate-json", default="")
    parser.add_argument("--artifacts", default="")
    parser.add_argument("--tests-dir", default="")
    parser.add_argument("--title", default="UI 测试报告")
    parser.add_argument("--out", required=True)
    args = parser.parse_args()

    cases = parse_junit(Path(args.junit))
    titles: dict[str, str] = {}
    if args.tests_dir:
        titles = {case.name: case.title for case in collect(Path(args.tests_dir))}
    cef_log = Path(args.cef_log).read_text() if Path(args.cef_log).is_file() else "(没有运行)"
    cef_lines = [line for line in cef_log.splitlines() if "cef_check" in line]
    cef_pass = bool(cef_lines) and "PASS cef_check" in cef_lines[-1]
    instance = json.loads(Path(args.instance).read_text())
    gates = parse_gates(Path(args.gate_json)) if args.gate_json else []
    artifacts = parse_artifacts(Path(args.artifacts)) if args.artifacts else []
    state_root = Path(args.out).resolve().parent
    state_records = parse_state_records(state_root)
    state_metas = parse_state_meta(state_root)
    state_changes = [
        (str(record.get("test") or ""), change)
        for record in state_records
        for change in (record.get("changes") or [])
        if isinstance(change, dict)
    ]
    state_restored_tests = {
        str(record.get("test") or "")
        for record in state_records
        if (record.get("restore") or {}).get("steps")
    }
    state_residual_tests = {
        str(record.get("test") or "")
        for record in state_records
        if record.get("residual")
        or record.get("gate")
        or (record.get("restore") or {}).get("ok") is False
    }
    state_fields = {str(change.get("path") or "") for _, change in state_changes}
    state_errors = sum(1 for record in state_records if record.get("probe_error"))
    state_unresettable = sum(
        len(record.get("unresettable") or []) for record in state_records
    )
    state_restore_seconds = sum(
        float((record.get("restore") or {}).get("seconds") or 0)
        for record in state_records
    )
    state_probed = sum(int(meta.get("probed") or 0) for meta in state_metas)
    state_policy_counts = {
        key: sum(1 for _, change in state_changes if change.get("policy") == key)
        for key in ("must_restore", "allowed", "unclassified")
    }
    passed = sum(1 for c in cases if c["status"] == "passed")
    failed = sum(1 for c in cases if c["status"] == "failed")
    flaky = sum(1 for c in cases if c.get("flaky"))
    timeouts = sum(1 for c in cases if c.get("timeout"))
    total_time = sum(c["time"] for c in cases)
    gate_failed = sum(1 for g in gates if int(g.get("rc") or 0) != 0)
    gate_ok = bool(gates) and gate_failed == 0

    rows = []
    for case in cases:
        is_flaky = bool(case.get("flaky"))
        is_timeout = bool(case.get("timeout"))
        mark = "⏱" if is_timeout else "!" if is_flaky else {
            "passed": "✓", "failed": "✕", "skipped": "–"}[case["status"]]
        title = titles.get(case["name"].split("[", 1)[0])
        label = (
            f"<div>{html.escape(title)}</div><code>{html.escape(case['name'])}</code>"
            if title else html.escape(case["name"])
        )
        retry_status = case.get("retry_status", "")
        retry_label = {
            "passed": "重跑通过（仍算失败）",
            "failed": "重跑仍失败",
            "skipped": "重跑跳过",
        }.get(retry_status, f"重跑 {retry_status}" if retry_status else "")
        tags = ""
        if is_timeout:
            tags = "<span class='tag bad'>超时（未跑完，算失败）</span>"
        elif is_flaky:
            tags = f"<span class='tag flaky'>{html.escape(retry_label)}</span>"
        elif retry_status:
            tags = f"<span class='tag bad'>{html.escape(retry_label)}</span>"
        first_line = case["detail"].split("\n", 1)[0] if case["detail"] else ""
        first = (
            f"<div class='first-line'>{html.escape(first_line)}</div>"
            if first_line else ""
        )
        detail = ""
        if case["detail"]:
            first_label = ("超时详情" if is_timeout
                           else "第一次失败（主判据）" if retry_status else "失败详情")
            detail += (
                f"<details><summary>{first_label}</summary>"
                f"<pre>{html.escape(case['detail'])}</pre></details>"
            )
        if retry_status:
            retry_detail = case.get("retry_detail", "")
            if not retry_detail and retry_status == "passed":
                retry_detail = "（重跑通过，无失败详情）"
            elif not retry_detail:
                retry_detail = "（无详情）"
            detail += (
                f"<details><summary>{html.escape(retry_label)}</summary>"
                f"<pre>{html.escape(retry_detail)}</pre></details>"
            )
        rows.append(
            f"<tr class='{case['status']}{' flaky' if is_flaky else ''}"
            f"{' timeout' if is_timeout else ''}'>"
            f"<td class='mark'>{mark}</td>"
            f"<td>{label}{first}{tags}</td>"
            f"<td class='num'>{case['time']:.2f}s</td><td>{detail}</td></tr>"
        )

    generated = time.strftime("%Y-%m-%d %H:%M:%S")
    home = str(Path.home())

    def pretty(value):
        return str(value).replace(home, "~")

    instance_rows = "".join(
        f"<tr><th>{html.escape(k)}</th><td><code>{html.escape(pretty(v))}</code></td></tr>"
        for k, v in [
            ("slug", args.slug),
            ("commit", instance.get("commit", "")),
            ("app", instance.get("app", "")),
            ("bundle id", instance.get("bundle_id", "")),
            ("模式", "远程（make dev）" if instance.get("remote_server") else "本地隔离"),
            ("backend port", instance.get("port", "")),
            ("CDP port", instance.get("cdp_port", "")),
            ("bridge port", instance.get("bridge_port", "")),
            ("data root", instance.get("data_root", "")),
        ]
    )

    gate_rows = []
    for gate in gates:
        ok = int(gate.get("rc") or 0) == 0
        log = str(gate.get("log") or "")
        link = f"<a href='{html.escape(log)}'><code>{html.escape(log)}</code></a>" if log else ""
        label = str(gate.get("label") or gate.get("key") or "")
        if int(gate.get("partial") or 0) and gate.get("key") == "ui":
            label += "（非完整门）"
        gate_rows.append(
            f"<tr class='{'passed' if ok else 'failed'}'><td class='mark'>{'✓' if ok else '✕'}</td>"
            f"<td>{html.escape(label)}</td>"
            f"<td class='num'>{int(gate.get('seconds') or 0)}s</td><td>{link}</td></tr>"
        )

    artifact_rows = []
    for item in artifacts:
        name = item["name"]
        links = " ".join(
            f"<a href='artifacts/{html.escape(name)}/{html.escape(f)}'>{html.escape(f)}</a>"
            for f in item["files"]
        )
        shot = Path(args.artifacts) / name / "window-1.png"
        img = (
            f"<div><img src='artifacts/{html.escape(name)}/window-1.png' "
            f"style='max-width:640px;border-radius:10px;border:1px solid var(--line)'></div>"
            if shot.is_file() else ""
        )
        artifact_rows.append(
            f"<tr><td><code>{html.escape(name)}</code></td><td>{links}{img}</td></tr>"
        )

    flaky_card = (
        f'<div class="card"><div class="n bad">{flaky}</div>'
        f'<div class="l">flaky（重跑通过，算失败）</div></div>'
        if flaky else ""
    )
    timeout_card = (
        f'<div class="card"><div class="n bad">{timeouts}</div>'
        f'<div class="l">timeout（未跑完，算失败）</div></div>'
        if timeouts else ""
    )
    failed_extras = [name for name, count in (("flaky", flaky), ("timeout", timeouts)) if count]
    failed_label = "pytest 失败" + (f"（含 {' / '.join(failed_extras)}）" if failed_extras else "")

    if not state_probed:
        state_probed = len(state_records)
    state_card = ""
    state_section = ""
    if state_records or state_metas:
        state_card = (
            f'<div class="card"><div class="n {"warn" if state_residual_tests else "ok"}">'
            f'{len(state_residual_tests)}</div>'
            f'<div class="l">状态残留用例（归位后，按失败算）</div></div>'
        )
        state_rows = []
        for test, change in state_changes[:60]:
            path = str(change.get("path") or "")
            before = _state_value(change.get("before"))
            after = _state_value(change.get("after"))
            if before == "":
                before = "(空)"
            if after == "":
                after = "(空)"
            policy = str(change.get("policy") or "unclassified")
            policy_class = {"must_restore": "bad", "allowed": "warn"}.get(policy, "muted")
            state_rows.append(
                f"<tr><td><code>{html.escape(test)}</code></td>"
                f"<td><code>{html.escape(path)}</code></td>"
                f"<td><code>{html.escape(before)}</code></td>"
                f"<td><code>{html.escape(after)}</code></td>"
                f"<td><span class='tag {policy_class}'>{html.escape(policy)}</span></td></tr>"
            )
        for record in state_records:
            error = record.get("probe_error")
            if not error:
                continue
            state_rows.append(
                f"<tr><td><code>{html.escape(str(record.get('test') or ''))}</code></td>"
                f"<td><code>probe_error</code></td>"
                f"<td colspan='3'><code>{html.escape(str(error))}</code></td></tr>"
            )
        remaining = max(0, len(state_changes) - 60)
        more = (
            f"<p class='sub'>还有 {remaining} 个字段变化未展开，见 <code>state/leaks.jsonl</code>。</p>"
            if remaining else ""
        )
        summary = (
            f"探针 {state_probed} 次 · 自动归位 {len(state_restored_tests)} 条用例 / "
            f"残留 {len(state_residual_tests)} 条 · "
            f"{len(state_changes)} 个字段变化（{len(state_fields)} 个字段）"
        )
        if state_policy_counts["must_restore"]:
            summary += f" · must_restore {state_policy_counts['must_restore']}"
        if state_policy_counts["allowed"]:
            summary += f" · allowed {state_policy_counts['allowed']}"
        if state_policy_counts["unclassified"]:
            summary += f" · 未分类 {state_policy_counts['unclassified']}"
        if state_errors:
            summary += f" · probe_error {state_errors}"
        if state_unresettable:
            summary += f" · 不可归位 {state_unresettable} 个字段（只报告）"
        if state_restore_seconds:
            summary += f" · 归位耗时 {state_restore_seconds:.1f}s"
        empty = (
            "<p class='ok'>没有检测到状态泄漏。</p>"
            if not state_changes and not state_errors
            else ""
        )
        state_section = f"""<section><h2>状态基线（Phase B：归位 + 残留）</h2>
          <p class="sub">{html.escape(summary)}</p>
          {empty}
          {f'''<table><thead><tr><th>用例</th><th>字段</th><th>前值</th><th>后值</th><th>政策</th></tr></thead>
          <tbody>{''.join(state_rows)}</tbody></table>''' if state_rows else ''}
          {more}
          <p class="sub">Phase B：teardown 按会话基线自动归位；残留按失败算。
          关闸：<code>XHAN_UITEST_STATE_GATE=0</code>；整体关闭：<code>XHAN_UITEST_STATE_PROBE=0</code>。</p>
        </section>"""

    page = f"""<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{html.escape(args.title)} · {html.escape(args.slug)}</title>
<style>
:root {{
  --bg:#F7EEDD; --bg-deep:#EFE2C8; --text:#3B2E1F; --accent:#2F7D63;
  --ok:#2F7D63; --bad:#B4453A; --warn:#A66A1F;
  --line:color-mix(in srgb, #3B2E1F 16%, transparent);
  --card:#FFFDF8; --muted:color-mix(in srgb, #3B2E1F 55%, transparent);
}}
html.dark {{
  --bg:#1C1C1E; --bg-deep:#141416; --text:#FFFFFF; --accent:#92C8B4;
  --ok:#92C8B4; --bad:#FF8A80; --warn:#E0B36A;
  --line:color-mix(in srgb, #FFFFFF 18%, transparent);
  --card:#232325; --muted:color-mix(in srgb, #FFFFFF 55%, transparent);
}}
* {{ box-sizing:border-box; }}
body {{ margin:0; background:var(--bg); color:var(--text);
  font-family:-apple-system,"PingFang SC",sans-serif; font-size:var(--fs,15px); }}
.wrap {{ max-width:980px; margin:0 auto; padding:48px 28px 90px; }}
h1 {{ font-size:1.7em; margin:0 0 6px; }}
.sub {{ color:var(--muted); margin-bottom:28px; }}
.cards {{ display:flex; gap:14px; flex-wrap:wrap; margin-bottom:26px; }}
.card {{ background:var(--card); border:1px solid var(--line); border-radius:14px;
  padding:16px 20px; min-width:150px; }}
.card .n {{ font-size:1.7em; font-weight:700; }}
.card .l {{ color:var(--muted); font-size:.85em; margin-top:4px; }}
.ok {{ color:var(--ok); }} .bad {{ color:var(--bad); }} .warn {{ color:var(--warn); }}
.muted {{ color:var(--muted); }}
section {{ background:var(--card); border:1px solid var(--line); border-radius:16px;
  padding:18px 20px; margin-bottom:20px; }}
h2 {{ font-size:1.05em; margin:0 0 12px; }}
table {{ width:100%; border-collapse:collapse; }}
td, th {{ text-align:left; padding:8px 10px; border-bottom:1px solid var(--line); vertical-align:top; }}
tr:last-child td, tr:last-child th {{ border-bottom:0; }}
th {{ color:var(--muted); font-weight:500; width:170px; }}
.mark {{ width:26px; font-weight:700; }}
tr.passed .mark {{ color:var(--ok); }} tr.failed .mark {{ color:var(--bad); }}
tr.flaky .mark {{ color:var(--bad); }}
.tag {{ display:inline-block; margin-top:6px; margin-right:6px; padding:1px 7px;
  border:1px solid currentColor; border-radius:999px; font-size:.78em; font-weight:600; }}
.tag.flaky, .tag.bad {{ color:var(--bad); }}
.tag.warn {{ color:var(--warn); }}
.tag.muted {{ color:var(--muted); }}
.first-line {{ margin-top:6px; color:var(--bad); font-size:.9em; }}
.num {{ width:64px; color:var(--muted); }}
code, pre {{ font-family:ui-monospace,SFMono-Regular,Menlo,monospace; font-size:.86em; }}
pre {{ white-space:pre-wrap; background:var(--bg-deep); padding:12px; border-radius:10px; }}
details summary {{ cursor:pointer; color:var(--bad); }}
.ui {{ position:fixed; left:0; right:0; bottom:0; display:flex; gap:10px; align-items:center;
  padding:10px 18px; background:var(--bg-deep); border-top:1px solid var(--line); }}
.ui button {{ border:1px solid var(--line); background:var(--card); color:var(--text);
  border-radius:8px; padding:4px 10px; cursor:pointer; }}
</style></head><body>
<div class="wrap">
  <h1>{html.escape(args.title)} · Debug 测试实例</h1>
  <div class="sub">生成于 {generated} · 实例 <code>{html.escape(args.slug)}</code></div>
  <div class="cards">
    <div class="card"><div class="n ok">{passed}</div><div class="l">pytest 通过</div></div>
    <div class="card"><div class="n {'bad' if failed else ''}">{failed}</div><div class="l">{failed_label}</div></div>
    {flaky_card}
    {timeout_card}
    {state_card}
    <div class="card"><div class="n {'ok' if cef_pass else 'bad'}">{'PASS' if cef_pass else 'FAIL'}</div><div class="l">CEF / Playwright</div></div>
    {f'<div class="card"><div class="n {"ok" if gate_ok else "bad"}">{"PASS" if gate_ok else "FAIL"}</div><div class="l">验收门（{len(gates)} 项）</div></div>' if gates else ''}
    <div class="card"><div class="n">{total_time:.2f}s</div><div class="l">pytest 用时</div></div>
  </div>

  {f'''<section><h2>验收门</h2>
    <table><thead><tr><th></th><th>阶段</th><th>用时</th><th>日志</th></tr></thead>
    <tbody>{''.join(gate_rows)}</tbody></table>
  </section>''' if gates else ''}

  <section><h2>实例</h2><table>{instance_rows}</table></section>

  {state_section}

  <section><h2>pytest（bridge / 原生 / 旅程）</h2>
    <table><thead><tr><th></th><th>用例</th><th>用时</th><th>备注</th></tr></thead>
    <tbody>{''.join(rows) or '<tr><td colspan="4">没有结果</td></tr>'}</tbody></table>
  </section>

  {f'''<section><h2>失败现场</h2>
    <table><thead><tr><th>用例</th><th>文件</th></tr></thead>
    <tbody>{''.join(artifact_rows)}</tbody></table>
  </section>''' if artifacts else ''}

  <section><h2>CEF / Playwright（CDP）</h2>
    <p class="{'ok' if cef_pass else 'bad'}"><b>{'PASS' if cef_pass else 'FAIL'}</b> ·
    附着 contexts()[0].pages() / 标题 / 点击 / 导航 / bridge 同页 / 清 cookie</p>
    <pre>{html.escape(cef_log.strip()[-4000:])}</pre>
  </section>

  <section><h2>未覆盖 / 手工项</h2>
    <ul>
      <li>真实旅程只覆盖聊天（SSE + 落库）与文档（document 工具 → MySQL → 列表 → 阅读器）；
        批注、记忆/检索、语音、图片不在这轮门里。</li>
      <li>普通 <code>run_uitest.sh</code>（本地隔离 + 假 key）会跳过真实旅程，报告里显示 skipped，
        不算验收；验收看 <code>--ship</code>。</li>
      <li>菜单 / 确认框 / 文件面板：P0c 已纳入（native_03/04/05）；focus 用例会短暂抢前台，
        headed 点击会动鼠标，后台用例仍严格断言前台/鼠标不变。</li>
      <li>WK 的 <code>file:</code> 链接拦截：WK 未来会移除，本轮不做 DOM 自动化。</li>
      <li>3–4 实例的 8GB 压测：仍以 <code>max_parallel=2</code> 为经验上限。</li>
    </ul>
  </section>
</div>
<div class="ui">
  <button onclick="document.documentElement.classList.toggle('dark');localStorage.uiTheme=document.documentElement.classList.contains('dark')?'dark':'light'">深浅色</button>
  <button onclick="var fs=Math.max(13,parseFloat(getComputedStyle(document.body).getPropertyValue('--fs')||'15')-1);document.body.style.setProperty('--fs',fs+'px');localStorage.uiFs=fs">A−</button>
  <button onclick="var fs=Math.min(22,parseFloat(getComputedStyle(document.body).getPropertyValue('--fs')||'15')+1);document.body.style.setProperty('--fs',fs+'px');localStorage.uiFs=fs">A+</button>
</div>
<script>
if (localStorage.uiTheme === 'dark') document.documentElement.classList.add('dark');
if (localStorage.uiFs) document.body.style.setProperty('--fs', localStorage.uiFs + 'px');
</script>
</body></html>"""

    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(page)
    print(out)


if __name__ == "__main__":
    main()
