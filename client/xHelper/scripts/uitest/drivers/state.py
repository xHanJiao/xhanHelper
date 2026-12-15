"""L5 状态基线：快照归一化后的 diff / 政策分类 / 记录。

这里只放通用逻辑；哪些字段、怎么归一化由 target 注入（见 state_adapter）。
"""

from __future__ import annotations

import fnmatch
import hashlib
import json
from pathlib import Path


def load_policy(path: str | Path) -> dict:
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError(f"state policy 必须是对象：{path}")
    return {
        "ignore": [str(x) for x in data.get("ignore") or []],
        "must_restore": [str(x) for x in data.get("must_restore") or []],
        "allowed": [str(x) for x in data.get("allowed") or []],
        "derived": [str(x) for x in data.get("derived") or []],
        "unresettable": [str(x) for x in data.get("unresettable") or []],
    }


def _matches(path: str, patterns: list[str]) -> bool:
    return any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns)


def drop_ignored(value, patterns: list[str], prefix: str = ""):
    """按 policy.ignore 的路径模式递归删除字段；只影响报告/hash，不改原始快照。"""
    if isinstance(value, dict):
        out = {}
        for key, child in value.items():
            path = f"{prefix}.{key}" if prefix else str(key)
            if _matches(path, patterns):
                continue
            out[key] = drop_ignored(child, patterns, path)
        return out
    if isinstance(value, list):
        return [
            drop_ignored(child, patterns, f"{prefix}[{index}]")
            for index, child in enumerate(value)
        ]
    return value


def sha(snapshot) -> str:
    payload = json.dumps(
        snapshot, ensure_ascii=False, sort_keys=True, separators=(",", ":")
    )
    return "sha256:" + hashlib.sha256(payload.encode("utf-8")).hexdigest()


def diff(before, after, prefix: str = "", tolerance: float = 0.5) -> list[dict]:
    """返回 [{path, before, after}]；浮点按 tolerance 忽略噪声。"""
    changes: list[dict] = []

    if isinstance(before, dict) and isinstance(after, dict):
        for key in sorted(set(before) | set(after)):
            path = f"{prefix}.{key}" if prefix else str(key)
            if key not in before:
                changes.append({"path": path, "before": None, "after": after[key]})
            elif key not in after:
                changes.append({"path": path, "before": before[key], "after": None})
            else:
                changes.extend(diff(before[key], after[key], path, tolerance))
        return changes

    if isinstance(before, list) and isinstance(after, list):
        if before != after:
            changes.append({"path": prefix, "before": before, "after": after})
        return changes

    if isinstance(before, bool) or isinstance(after, bool):
        if before != after:
            changes.append({"path": prefix, "before": before, "after": after})
        return changes

    if isinstance(before, (int, float)) and isinstance(after, (int, float)):
        if abs(float(before) - float(after)) > tolerance:
            changes.append({"path": prefix, "before": before, "after": after})
        return changes

    if type(before) is not type(after) or before != after:
        changes.append({"path": prefix, "before": before, "after": after})
    return changes


def classify(path: str, policy: dict) -> str:
    """最长模式优先；同长度时 must_restore > allowed > ignore > unclassified。"""
    best = ("unclassified", -1)
    for category in ("must_restore", "allowed", "ignore"):
        for pattern in policy.get(category, []):
            if not fnmatch.fnmatchcase(path, pattern):
                continue
            score = len(pattern)
            if score > best[1] or (score == best[1] and category == "must_restore"):
                best = (category, score)
    return best[0]


def residual(changes: list[dict], policy: dict) -> list[dict]:
    """diff 里仍属 must_restore、且桥能还原的变化。

    派生字段（min_width）与「没有桥命令」的字段（appearance 等）不在这里卡：
    前者由归位后的一致性校验负责，后者只报告（Phase C 补命令后再收紧）。
    """
    skip = (policy.get("derived") or []) + (policy.get("unresettable") or [])
    out: list[dict] = []
    for change in changes:
        path = str(change.get("path") or "")
        if _matches(path, skip):
            continue
        if classify(path, policy) == "must_restore":
            out.append(change)
    return out


def unresettable(changes: list[dict], policy: dict) -> list[dict]:
    """桥没有命令、只能报告的 must_restore 变化。"""
    patterns = policy.get("unresettable") or []
    out: list[dict] = []
    for change in changes:
        path = str(change.get("path") or "")
        if _matches(path, patterns) and classify(path, policy) == "must_restore":
            out.append(change)
    return out


def write_record(path: str | Path, record: dict) -> None:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(record, ensure_ascii=False, sort_keys=True) + "\n")


def read_records(path: str | Path) -> list[dict]:
    path = Path(path)
    if not path.is_file():
        return []
    records: list[dict] = []
    for line in path.read_text(encoding="utf-8").splitlines():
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


def write_meta(path: str | Path, meta: dict) -> None:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        json.dumps(meta, ensure_ascii=False, sort_keys=True, indent=2) + "\n",
        encoding="utf-8",
    )
