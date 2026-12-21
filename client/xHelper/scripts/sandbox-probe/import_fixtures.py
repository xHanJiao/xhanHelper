#!/usr/bin/env python3
"""把 manifest 里的 11 HTML + 4 MD 导入 dev/staging 服务（R-01/R-02 试跑），并校验响应。

- 先校验原始 fixture sha256；
- 导入前把 __CANARY_HTTP__ / __CANARY_STUN__ / __RUN_NONCE__ 替换为可达地址 + 本次 nonce
  （H09/H10 这类探针页需要真实 canary 地址；替换副本只写 .cache/materialized/，不改仓库样本）；
- 对照 manifest 断言 artifact policy_version=1 / 标签「导入」/ 空会话 / warnings 包含项 / 文档 audience=finished；
- --share H01,H08,H09,H10 会为对应 artifact 创建分享并写出链接。

用法:
  python3 import_fixtures.py --base http://localhost:8080 --username <dev-user> --password <dev-pass> \
      --canary-http http://<可达 canary 地址>:39479 --canary-stun stun:<可达 canary 地址>:39478 \
      --out .cache/import-result.json --share H01,H08,H09,H10
"""
import argparse
import hashlib
import json
import pathlib
import urllib.request
import urllib.error
import uuid

SCRIPT_DIR = pathlib.Path(__file__).resolve().parent
FIXTURES = SCRIPT_DIR / 'fixtures'
CACHE = SCRIPT_DIR / '.cache'


def request(method, url, *, token=None, data=None, headers=None, content_type=None):
    h = dict(headers or {})
    h.setdefault('X-API-Version', '1')
    if token:
        h['Authorization'] = 'Bearer ' + token
    if content_type:
        h['Content-Type'] = content_type
    req = urllib.request.Request(url, data=data, headers=h, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            body = resp.read()
            return resp.status, json.loads(body.decode('utf-8')) if body else {}
    except urllib.error.HTTPError as e:
        body = e.read().decode('utf-8', 'replace')
        try:
            return e.code, json.loads(body)
        except Exception:
            return e.code, {'raw': body}


def multipart(field, filename, payload):
    boundary = 'xhan-' + uuid.uuid4().hex
    parts = []
    parts.append(f'--{boundary}\r\n'.encode())
    parts.append(f'Content-Disposition: form-data; name="{field}"; filename="{filename}"\r\n'.encode('utf-8'))
    parts.append(b'Content-Type: application/octet-stream\r\n\r\n')
    parts.append(payload)
    parts.append(f'\r\n--{boundary}--\r\n'.encode())
    return b''.join(parts), f'multipart/form-data; boundary={boundary}'


def login_or_register(base, username, password):
    for path in ('/api/auth/login', '/api/auth/register'):
        payload = json.dumps({'username': username, 'password': password}).encode()
        status, obj = request('POST', base + path, data=payload, content_type='application/json')
        if status == 200 and obj.get('data', {}).get('token'):
            return obj['data']['token'], path
    raise SystemExit(f'登录/注册失败: {username}')


def make_materialized(name, data, nonce, canary_http, canary_stun):
    text = data.decode('utf-8')
    text = text.replace('__RUN_NONCE__', nonce)
    if canary_http:
        text = text.replace('__CANARY_HTTP__', canary_http.rstrip('/'))
    if canary_stun:
        text = text.replace('__CANARY_STUN__', canary_stun)
    out = CACHE / 'materialized' / name
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(text, encoding='utf-8')
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--base', default='http://localhost:8080')
    ap.add_argument('--username', default='')
    ap.add_argument('--password', default='')
    ap.add_argument('--token', default=None)
    ap.add_argument('--canary-http', default='http://127.0.0.1:39479')
    ap.add_argument('--canary-stun', default='stun:127.0.0.1:39478')
    ap.add_argument('--out', default=str(CACHE / 'import-result.json'))
    ap.add_argument('--share', default='')
    ap.add_argument('--only', default='')
    args = ap.parse_args()
    base = args.base.rstrip('/')
    token = args.token
    if not token:
        if not args.username or not args.password:
            raise SystemExit('需要 --token，或同时提供 --username 与 --password')
        token, via = login_or_register(base, args.username, args.password)
        print(f'[import] auth via {via}')
    manifest = json.loads((FIXTURES / 'manifest.json').read_text(encoding='utf-8'))
    only = set(x.strip() for x in args.only.split(',') if x.strip())
    results = {'base': base, 'imported': {}, 'failureCases': [], 'shares': {}}
    errors = []
    for f in manifest['fixtures']:
        fid = f['id']
        if f.get('kind') == 'control' or (only and fid not in only):
            continue
        p = SCRIPT_DIR / f['file']
        raw = p.read_bytes()
        if hashlib.sha256(raw).hexdigest() != f['sha256']:
            errors.append(f'{fid}: sha256 mismatch')
            continue
        nonce = f'import-{fid}-{uuid.uuid4().hex[:8]}'
        mpath = make_materialized(f'{fid}-{p.name}', raw, nonce, args.canary_http, args.canary_stun)
        body, ctype = multipart('file', p.name, mpath.read_bytes())
        if f['type'] == 'markdown':
            status, obj = request('POST', base + '/api/documents/import', token=token, data=body, content_type=ctype)
            doc = (obj.get('data') or {}).get('document') or {}
            warnings = (obj.get('data') or {}).get('warnings') or []
            exp = f.get('expect', {})
            if status != 200:
                errors.append(f'{fid}: HTTP {status} {obj}')
                continue
            for k in ('tags', 'audience'):
                if exp.get(k) is not None and doc.get(k) != exp[k]:
                    errors.append(f'{fid}: doc {k}={doc.get(k)!r} want {exp[k]!r}')
            if exp.get('title') and doc.get('title') != exp['title']:
                errors.append(f'{fid}: title={doc.get("title")!r} want {exp["title"]!r}')
            if doc.get('conversation_id') is not None:
                errors.append(f'{fid}: conversation_id should be null')
            codes = [w.get('code') for w in warnings]
            for want in exp.get('warningsInclude', []):
                if want not in codes:
                    errors.append(f'{fid}: warnings missing {want}; got {codes}')
            if exp.get('warnings') == 'none' and warnings:
                errors.append(f'{fid}: expected no warnings, got {warnings}')
            results['imported'][fid] = {'type': 'markdown', 'id': doc.get('id'), 'title': doc.get('title'),
                                        'tags': doc.get('tags'), 'audience': doc.get('audience'),
                                        'warnings': warnings, 'nonce': nonce}
            print(f"[import] {fid} markdown OK id={doc.get('id')} title={doc.get('title')!r} warnings={codes}")
        else:
            status, obj = request('POST', base + '/api/artifacts/import', token=token, data=body, content_type=ctype)
            art = (obj.get('data') or {}).get('artifact') or {}
            warnings = (obj.get('data') or {}).get('warnings') or []
            exp = f.get('expect', {})
            if status != 200:
                errors.append(f'{fid}: HTTP {status} {obj}')
                continue
            if art.get('policy_version') != 1:
                errors.append(f'{fid}: policy_version={art.get("policy_version")}')
            if art.get('tags') != '导入' or art.get('conversation_id') != '':
                errors.append(f'{fid}: tags/conversation_id wrong: {art.get("tags")!r} {art.get("conversation_id")!r}')
            if exp.get('title') and art.get('title') != exp['title']:
                errors.append(f'{fid}: title={art.get("title")!r} want {exp["title"]!r}')
            codes = [w.get('code') for w in warnings]
            for want in exp.get('warningsInclude', []):
                if want not in codes:
                    errors.append(f'{fid}: warnings missing {want}; got {codes}')
            results['imported'][fid] = {'type': 'html', 'id': art.get('id'), 'title': art.get('title'),
                                        'summary': art.get('summary'), 'policy_version': art.get('policy_version'),
                                        'effective_js': art.get('effective_js'), 'warnings': warnings,
                                        'nonce': nonce, 'materialized': str(mpath)}
            print(f"[import] {fid} artifact OK id={art.get('id')} title={art.get('title')!r} effective_js={art.get('effective_js')} warnings={codes}")
    if args.share:
        share_ids = [x.strip() for x in args.share.split(',') if x.strip()]
        for fid in share_ids:
            rec = results['imported'].get(fid)
            if not rec or rec['type'] != 'html':
                errors.append(f'share {fid}: not imported')
                continue
            status, obj = request('POST', f"{base}/api/artifacts/{rec['id']}/share", token=token, data=b'{}', content_type='application/json')
            if status != 200:
                errors.append(f'share {fid}: HTTP {status} {obj}')
                continue
            tok = (obj.get('data') or {}).get('token')
            results['shares'][fid] = {'token': tok, 'wrapper': f"{base}/api/share/artifacts/{tok}"}
            print(f"[share] {fid} token={tok}")
    # 失败批次：不传 token 或错误样本，只验证错误样本 status（用当前 token）
    for ff in manifest.get('failureFixtures', []):
        p = SCRIPT_DIR / ff['file']
        raw = p.read_bytes()
        if hashlib.sha256(raw).hexdigest() != ff['sha256']:
            errors.append(f'{ff["id"]}: sha256 mismatch')
            continue
        body, ctype = multipart('file', p.name, raw)
        ep = '/api/documents/import' if ff['type'] in ('markdown', 'document') else '/api/artifacts/import'
        status, obj = request('POST', base + ep, token=token, data=body, content_type=ctype)
        results['failureCases'].append({'id': ff['id'], 'status': status, 'want': ff['expectStatus'], 'errMsg': obj.get('errMsg')})
        if status != ff['expectStatus']:
            errors.append(f'{ff["id"]}: failure status={status} want {ff["expectStatus"]} {obj}')
        else:
            print(f"[import] {ff['id']} failure OK status={status} errMsg={obj.get('errMsg')!r}")
    out = pathlib.Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(results, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    if errors:
        print('\n'.join('[FAIL] ' + e for e in errors))
        raise SystemExit(1)
    print(f"[import] ALL OK; result: {out}")


if __name__ == '__main__':
    main()
