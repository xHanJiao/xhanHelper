#!/usr/bin/env python3
"""AGENTS.md 结构对账：源码/配置变了但 AGENTS.md 没跟上就报错。

只校验可确定的结构事实：目录树 / Shared 目录 / 配置 key / 环境变量 /
Tool 表 / make 目标 / 引用的 docs 路径。行为与语义描述仍由 release 时人工对账。

用法：
    python3 scripts/check-agents-md.py
    python3 scripts/check-agents-md.py --selftest
"""

from __future__ import annotations

import argparse
import glob
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
AGENTS = ROOT / "AGENTS.md"
CONF_DIR = ROOT / "server" / "conf"
INTERNAL_DIR = ROOT / "server" / "internal"
TOOL_DIR = INTERNAL_DIR / "tool"
SHARED_DIR = ROOT / "client" / "xHelper" / "xHelper" / "Shared"
MAKEFILES = (ROOT / "server" / "Makefile", ROOT / "Makefile")

# 系统展开变量不算项目敏感变量；「已知过时/废弃」专门提不存在的东西，跳过路径检查。
IGNORED_ENV = {"HOME", "VAR"}
IGNORED_PATH_SECTIONS = ("已知过时/废弃",)
TOOL_NAME_RE = re.compile(r'func \([^)]*\) Name\(\) string\s*\{\s*return "([a-z_]+)"\s*\}')


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def section(text: str, title: str) -> str:
    m = re.search(rf"^## {re.escape(title)}[^\n]*\n(.*?)(?=^## |\Z)", text, re.M | re.S)
    return m.group(1) if m else ""


def fenced(text: str) -> str:
    return "\n".join(re.findall(r"```[^\n]*\n(.*?)```", text, re.S))


def internal_tree_names(text: str) -> set[str]:
    """目录树里 server/internal/ 的直接子目录（缩进 7 空格的那层）。"""
    names = set()
    for line in fenced(section(text, "目录结构")).splitlines():
        m = re.match(r"^│ {7}[├└]── (.+)$", line)
        if not m:
            continue
        entry = m.group(1).split("#", 1)[0].strip()
        names.update(re.findall(r"([A-Za-z0-9_.-]+)/", entry))
    return names


def shared_tree_names(text: str) -> set[str]:
    m = re.search(r"Shared/\{([^}]+)\}", fenced(section(text, "目录结构")))
    if not m:
        return set()
    return {x.strip().rstrip("/") for x in m.group(1).split(",") if x.strip()}


def dirs(path: Path) -> set[str]:
    return {p.name for p in path.iterdir() if p.is_dir() and not p.name.startswith(".")}


def config_top_keys() -> set[str]:
    keys = set()
    for path in sorted(CONF_DIR.glob("config*.yaml")):
        for line in read(path).splitlines():
            m = re.match(r"^([a-z][a-z0-9_]*):", line)
            if m:
                keys.add(m.group(1))
    return keys


def config_env_vars() -> set[str]:
    out = set()
    for path in sorted(CONF_DIR.glob("config*.yaml")):
        for line in read(path).splitlines():
            if line.lstrip().startswith("#"):
                continue
            out.update(re.findall(r"\$\{([A-Z0-9_]+)\}", line))
    return out - IGNORED_ENV


def source_tool_names() -> set[str]:
    names = set()
    for path in sorted(TOOL_DIR.glob("*.go")):
        if path.name.endswith("_test.go"):
            continue
        names.update(TOOL_NAME_RE.findall(read(path)))
    return names


def agents_tool_names(text: str) -> set[str]:
    names = set()
    for line in section(text, "Tool 系统").splitlines():
        if not line.startswith("|"):
            continue
        cells = line.split("|")
        if len(cells) < 3:
            continue
        names.update(re.findall(r"`([a-z_]+)`", cells[1]))
    return names


def make_targets() -> set[str]:
    targets = set()
    for path in MAKEFILES:
        for line in read(path).splitlines():
            m = re.match(r"^([A-Za-z0-9_-]+):", line)
            if m and not m.group(1).startswith("$"):
                targets.add(m.group(1))
    return targets


def agents_make_targets(text: str) -> set[str]:
    return set(re.findall(r"\bmake ([a-z][a-z0-9-]*)", fenced(section(text, "常用命令"))))


def agents_doc_paths(text: str) -> list[str]:
    cleaned = text
    for title in IGNORED_PATH_SECTIONS:
        cleaned = cleaned.replace(section(text, title), "")
    paths = set()
    for m in re.finditer(r"`(docs/[^`]+)`", cleaned):
        path = m.group(1).strip()
        if any(ch in path for ch in "<>*$…"):
            continue
        paths.add(path)
    return sorted(paths)


def path_exists(rel: str) -> bool:
    path = ROOT / rel
    if path.exists():
        return True
    # `docs/bugs/030` 这类只写编号的引用，允许按前缀匹配完整文件名。
    return bool(glob.glob(str(path) + "-*"))


def check() -> int:
    text = read(AGENTS)
    problems: list[tuple[str, str]] = []

    actual_internal = dirs(INTERNAL_DIR)
    listed_internal = internal_tree_names(text)
    for name in sorted(actual_internal - listed_internal):
        problems.append(("MISSING", f"目录结构缺 server/internal/{name}/"))
    for name in sorted(listed_internal - actual_internal):
        problems.append(("STALE", f"目录结构写了 server/internal/{name}/，源码不存在"))

    actual_shared = dirs(SHARED_DIR)
    listed_shared = shared_tree_names(text)
    for name in sorted(actual_shared - listed_shared):
        problems.append(("MISSING", f"目录结构缺 Shared/{name}/"))
    for name in sorted(listed_shared - actual_shared):
        problems.append(("STALE", f"目录结构写了 Shared/{name}/，源码不存在"))

    config_section = section(text, "配置")
    for key in sorted(config_top_keys()):
        if f"`{key}`" not in config_section:
            problems.append(("MISSING", f"配置段缺顶层 key `{key}`"))

    for var in sorted(config_env_vars()):
        if f"`{var}`" not in text:
            problems.append(("MISSING", f"敏感变量缺 `{var}`"))

    actual_tools = source_tool_names()
    listed_tools = agents_tool_names(text)
    for name in sorted(actual_tools - listed_tools):
        problems.append(("MISSING", f"Tool 表缺 `{name}`"))
    for name in sorted(listed_tools - actual_tools):
        problems.append(("STALE", f"Tool 表写了 `{name}`，源码没有该工具"))

    targets = make_targets()
    for target in sorted(agents_make_targets(text)):
        if target not in targets:
            problems.append(("STALE", f"常用命令提到 make {target}，Makefile 没有该目标"))

    for path in agents_doc_paths(text):
        if not path_exists(path):
            problems.append(("STALE", f"引用的路径不存在：{path}"))

    if not problems:
        print("✅ AGENTS.md 结构对账通过")
        return 0

    print("❌ AGENTS.md 结构对账未通过（MISSING=源码有文档没有；STALE=文档有源码没有）：")
    for kind, msg in problems:
        print(f"  [{kind}] {msg}")
    print(f"共 {len(problems)} 项。改完 AGENTS.md 后重跑本脚本。")
    return 1


def selftest() -> int:
    sample = """## 目录结构

```
xhanHelper/
├── server/
│   └── internal/
│       ├── config/      # YAML 加载
│       ├── llm/         # deepseek/ark/doubao
│       ├── async/ idgen/ util/ view/
│       └── agent/
│           └── pipeline/
├── client/xHelper/
│   └── Shared/{Views,Services,Models}/
```

## Tool 系统

| 工具 | 说明 |
|------|------|
| `datetime` / `calculator` | x |
| `image_gen` | y |

## 常用命令

```bash
make dev
make deploy[-backend|-frontend]
```

## 配置

- 顶层 key：`server`、`db`
"""
    got_internal = internal_tree_names(sample)
    assert got_internal == {"config", "llm", "async", "idgen", "util", "view", "agent"}, got_internal
    assert "ark" not in got_internal, "注释里的 deepseek/ark 不该被当目录"
    assert shared_tree_names(sample) == {"Views", "Services", "Models"}
    assert agents_tool_names(sample) == {"datetime", "calculator", "image_gen"}
    assert agents_make_targets(sample) == {"dev", "deploy"}, agents_make_targets(sample)

    paths = agents_doc_paths("见 `docs/design/a/design.md` 与 `docs/bugs/NNN-<slug>.md`，还有 `docs/bugs/030`。")
    assert paths == ["docs/bugs/030", "docs/design/a/design.md"], paths
    assert agents_doc_paths("## 已知过时/废弃（不要照着做）\n- `docs/adr/` 不存在\n") == []
    # Name() 的字面量允许 { 前有多余空格（DatetimeTool 就是这种写法）。
    assert TOOL_NAME_RE.findall(
        'func (t *DatetimeTool) Name() string        { return "datetime" }') == ["datetime"]
    assert path_exists("docs/bugs/030") and not path_exists("docs/bugs/does-not-exist")
    print("selftest ok")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--selftest", action="store_true")
    args = parser.parse_args()
    if args.selftest:
        return selftest()
    return check()


if __name__ == "__main__":
    sys.exit(main())
