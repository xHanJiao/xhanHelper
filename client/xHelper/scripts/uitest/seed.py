#!/usr/bin/env python3
"""基线种子：给本轮独立测试用户写一笔固定账单。

为什么只种这一条：账单一有公开导入接口（CSV），文档/灵阅/事件没有创建 API，
图片虽有上传接口但测试不额外造图；它们的面板薄片改为「有数据就断言行，没有就
断言空态」；不直写测试库，避免 seeder 和 schema 绑死。
"""

from __future__ import annotations

import argparse
import json
import sys
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo

BILL_ITEM = "UITEST基线午餐"
BILL_AMOUNT = 35.0
BILL_CATEGORY1 = "餐饮"
BILL_CATEGORY2 = "外卖"
BILL_MARKER = "uitest-baseline"


def _request(request: urllib.request.Request) -> dict:
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.loads(response.read().decode())
    except urllib.error.HTTPError as exc:
        body = exc.read().decode(errors="replace")
        raise SystemExit(f"error: {request.full_url} HTTP {exc.code}: {body}") from exc
    except urllib.error.URLError as exc:
        raise SystemExit(f"error: {request.full_url} 连接失败：{exc.reason}") from exc


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--server", required=True)
    parser.add_argument("--auth", required=True, help="dev-auth.json")
    args = parser.parse_args()

    auth = json.loads(Path(args.auth).read_text())
    token = auth["token"]
    headers = {"Authorization": f"Bearer {token}"}
    base = args.server.rstrip("/")

    query = urllib.parse.urlencode({"keyword": BILL_ITEM, "limit": "1"})
    existing = _request(urllib.request.Request(f"{base}/api/bills?{query}", headers=headers))
    if (existing.get("data") or {}).get("total", 0) > 0:
        print(f"==> 基线种子已存在：{BILL_ITEM}")
        return 0

    day = datetime.now(ZoneInfo("Asia/Shanghai")).date().isoformat()
    csv = (
        "项目,实际消费,一级分类,二级分类,消费类别,日期,消费类型,人员,备注\n"
        f"{BILL_ITEM},{BILL_AMOUNT:.2f},{BILL_CATEGORY1},{BILL_CATEGORY2},一次性,{day},现金,uitest,{BILL_MARKER}\n"
    )
    request = urllib.request.Request(
        f"{base}/api/bills/import",
        data=csv.encode(),
        headers={**headers, "Content-Type": "text/csv"},
        method="POST",
    )
    payload = _request(request)
    if payload.get("status") == "error":
        raise SystemExit(f"error: 账单导入失败：{payload.get('errMsg') or payload.get('error')}")
    data = payload.get("data") or {}
    if data.get("imported") != 1 or data.get("skipped"):
        raise SystemExit(f"error: 账单导入不完整：{json.dumps(data, ensure_ascii=False)}")
    print(f"==> 基线种子：账单 1 条（{BILL_ITEM} ¥{BILL_AMOUNT:.0f}，{day}）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
