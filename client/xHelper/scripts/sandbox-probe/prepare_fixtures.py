#!/usr/bin/env python3
"""校验 manifest sha256，并用服务端 htmlpolicy 生成探针用 canonical HTML。

产物（gitignored）：client/xHelper/scripts/sandbox-probe/.cache/
  canonical/<id>.html  canonical HTML（占位符保留，运行时替换）
  warnings/<id>.json   规范化 warnings/title/summary
  .prepared            完成标记
"""
import hashlib
import json
import pathlib
import subprocess
import sys

SCRIPT_DIR = pathlib.Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parents[3] if len(SCRIPT_DIR.parents) > 3 else SCRIPT_DIR
# path: .../repo/client/xHelper/scripts/sandbox-probe -> parents[4] == repo
for p in SCRIPT_DIR.parents:
    if (p / 'server' / 'go.mod').is_file():
        REPO_ROOT = p
        break

FIXTURES = SCRIPT_DIR / 'fixtures'
CACHE = SCRIPT_DIR / '.cache'


def main():
    manifest = json.loads((FIXTURES / 'manifest.json').read_text(encoding='utf-8'))
    canonical_dir = CACHE / 'canonical'
    warnings_dir = CACHE / 'warnings'
    canonical_dir.mkdir(parents=True, exist_ok=True)
    warnings_dir.mkdir(parents=True, exist_ok=True)
    errors = []
    for f in manifest['fixtures']:
        p = SCRIPT_DIR / f['file']
        data = p.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        if digest != f['sha256']:
            errors.append(f"{f['id']}: sha256 mismatch ({digest} != {f['sha256']})")
            continue
        if f['type'] != 'html':
            continue
        if f.get('kind') == 'control':
            continue
        out = canonical_dir / f"{f['id']}.html"
        cmd = ['go', 'run', './cmd/sandbox-normalize', '-in', str(p), '-out', str(out),
               '-fallback-title', f['title'], '-max-title', '80']
        r = subprocess.run(cmd, cwd=str(REPO_ROOT / 'server'), capture_output=True, text=True)
        if r.returncode != 0:
            errors.append(f"{f['id']}: normalize failed: {r.stderr.strip()}")
            continue
        try:
            info = json.loads(r.stdout.strip().splitlines()[-1])
        except Exception as e:
            errors.append(f"{f['id']}: bad normalize json: {e}: {r.stdout[:200]}")
            continue
        (warnings_dir / f"{f['id']}.json").write_text(json.dumps(info, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        codes = {w['code'] for w in info.get('warnings', [])}
        expect = f.get('expect', {})
        want = set(expect.get('warningsInclude', []))
        missing = sorted(want - codes)
        if missing:
            errors.append(f"{f['id']}: warnings missing expected codes {missing}; got {sorted(codes)}")
        if expect.get('warnings') == 'none' and info.get('warnings'):
            errors.append(f"{f['id']}: expected no warnings, got {info['warnings']}")
        print(f"[prep] {f['id']} canonical={out.stat().st_size}B title={info.get('title')!r} warnings={sorted(codes)}")
    for f in manifest.get('failureFixtures', []):
        p = SCRIPT_DIR / f['file']
        digest = hashlib.sha256(p.read_bytes()).hexdigest()
        if digest != f['sha256']:
            errors.append(f"{f['id']}: sha256 mismatch")
    (CACHE / '.prepared').write_text('ok\n', encoding='utf-8')
    if errors:
        print('\n'.join('[FAIL] ' + e for e in errors), file=sys.stderr)
        sys.exit(1)
    print(f"[prep] OK: {len(manifest['fixtures'])} fixtures verified; canonical ready at {canonical_dir}")


if __name__ == '__main__':
    main()
