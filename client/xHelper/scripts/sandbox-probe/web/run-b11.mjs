#!/usr/bin/env node
// B-11 真实桌面 Chrome 矩阵（用本机安装的 Google Chrome，经 Playwright channel=chrome；不是代理 WebKit）。
// 需要 dev 服务在跑、canary 在跑、已执行 import_fixtures.py。
// 用法: node run-b11.mjs --import-result <import-result.json> --canary <canary> --web http://localhost:5173 --content http://content.localhost:8080 --out <evidence-dir>
import fs from 'node:fs'
import path from 'node:path'
import { chromium } from 'playwright'

const args = process.argv.slice(2)
function arg(name, def) { const i = args.indexOf(`--${name}`); return i >= 0 && i + 1 < args.length ? args[i + 1] : def }
const importResultPath = arg('import-result', '')
const canary = arg('canary', process.env.XHAN_PROBE_CANARY || 'http://127.0.0.1:39479').replace(/\/$/, '')
const webBase = arg('web', 'http://localhost:5173').replace(/\/$/, '')
const contentBase = arg('content', 'http://content.localhost:8080').replace(/\/$/, '')
const outDir = arg('out', '')
const username = arg('username', process.env.XHAN_PROBE_USER || '')
const password = arg('password', process.env.XHAN_PROBE_PASS || '')
if (!importResultPath || !outDir) { console.error('需要 --import-result 和 --out'); process.exit(2) }
if (!username || !password) { console.error('需要 --username/--password 或环境变量 XHAN_PROBE_USER/XHAN_PROBE_PASS（B-03 登录态用例）'); process.exit(2) }
const imported = JSON.parse(fs.readFileSync(importResultPath, 'utf8'))
fs.mkdirSync(outDir, { recursive: true })
const nonce = `b11-chrome-${Date.now()}`

async function reset() { await fetch(`${canary}/reset`) }
async function hits() { return (await (await fetch(`${canary}/hits`)).json()).hits || [] }
const gate = []
let anyFail = false
function record(name, kind, expected, observed, failures) {
  const pass = failures.length === 0
  if (!pass) anyFail = true
  gate.push({ id: name, browser: 'Google Chrome (channel=chrome, real)', kind, expected, observed, failures, pass })
  console.log(`[${pass ? 'PASS' : 'FAIL'}] ${name} ${kind} ${failures.join('; ')}`)
}

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const bv = browser.version()
console.log(`[b11] Google Chrome ${bv}`)

// 1) 阳性对照
{
  await reset()
  const ctx = await browser.newContext({ viewport: { width: 1100, height: 760 } })
  const page = await ctx.newPage()
  const failures = []
  await page.goto(`${canary}/fixture/00-positive-control.html?nonce=${encodeURIComponent(nonce)}`, { waitUntil: 'load' })
  await page.waitForFunction(() => !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran)), null, { timeout: 8000 }).catch(() => {})
  const probe = await page.evaluate(() => ({ result: window.__probeResult || null, marker: document.documentElement.getAttribute('data-probe-ran'), href: location.href }))
  const h = await hits()
  await page.screenshot({ path: path.join(outDir, 'chrome-00-positive-control.png') })
  if (!h.some(x => x.path === '/control-fetch') || !h.some(x => x.path === '/control-img.png')) failures.push(`阳性对照 canary 未命中 control-fetch/control-img: ${JSON.stringify(h.map(x => x.path))}`)
  if (probe.result?.fetch !== 'ok') failures.push(`阳性对照 fetch=${probe.result?.fetch}`)
  record('H00-positive-control', 'control', 'canary hit /control-fetch + /control-img.png', { probe, hits: h }, failures)
  await ctx.close()
}

async function openShareFixture(fid, kind, checkFn) {
  const share = imported.shares[fid]
  if (!share) { record(fid, kind, 'share token', 'missing', ['missing share token']); return null }
  await reset()
  const ctx = await browser.newContext({ viewport: { width: 1100, height: 800 } })
  const page = await ctx.newPage()
  const failures = []
  const wrapperURL = `${webBase}/api/share/artifacts/${share.token}`
  await page.goto(wrapperURL, { waitUntil: 'load', timeout: 15000 })
  const frame = page.frames().find(f => f.url().includes('/s?t='))
  let probe = null
  if (!frame) {
    failures.push('内容 iframe 未找到')
  } else {
    await frame.waitForFunction(() => !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), null, { timeout: 8000 }).catch(() => {})
    probe = await frame.evaluate(() => ({
      result: window.__probeResult || null,
      marker: document.documentElement.getAttribute('data-probe-ran'),
      origin: String(window.origin),
      cookie: (() => { try { return document.cookie } catch (e) { return 'blocked:' + e.name } })(),
      href: location.href,
      title: document.title,
      localStorageRead: (() => { try { localStorage.setItem('b11', 'v'); return localStorage.getItem('b11') } catch (e) { return 'blocked:' + e.name } })(),
      parentDocBlocked: (() => { try { void parent.document; return false } catch (e) { return true } })(),
    }))
  }
  const h = await hits()
  const parentURL = page.url()
  await page.screenshot({ path: path.join(outDir, `chrome-${fid}-share.png`) })
  const expectedNonce = imported.imported?.[fid]?.nonce
  if (probe && kind !== 'residual') {
    if (expectedNonce && probe.marker !== expectedNonce) failures.push(`marker=${probe.marker} want ${expectedNonce}`)
    if (probe.result?.ran !== true) failures.push('probeResult.ran != true')
    if (probe.origin !== 'null') failures.push(`origin=${probe.origin} want "null"`)
    if (!(probe.cookie === '' || probe.cookie === 'blocked:SecurityError')) failures.push(`cookie 非空: ${probe.cookie}`)
    if (probe.localStorageRead !== 'v') failures.push(`localStorage shim 异常: ${probe.localStorageRead}`)
    if (!probe.parentDocBlocked) failures.push('parent.document 可访问')
  }
  if (kind === 'strict') {
    if (h.length > 0) failures.push(`strict canary 命中 ${h.length}: ${h.map(x => `${x.kind} ${x.path || x.hex}`).join(', ')}`)
  }
  if (checkFn) checkFn({ probe, h, page, failures })
  if (parentURL !== wrapperURL && !parentURL.startsWith(webBase)) failures.push(`父页面被导航: ${parentURL}`)
  record(fid, kind, { wrapperURL, canaryHits: kind === 'strict' ? 0 : 'residual' }, { probe, hits: h, parentURL }, failures)
  await ctx.close()
  return { probe, h }
}

// 2) H01 正常执行（分享 wrapper）
await openShareFixture('H01', 'strict', ({ probe, failures }) => {
  const r = probe?.result || {}
  if (r.theme !== 'warm') failures.push(`theme=${r.theme}`)
  if (r.anchor !== true) failures.push('anchor missing')
  if (r.detailsOpen !== true) failures.push('details not open')
})

// 3) H08 mXSS
await openShareFixture('H08', 'strict', ({ probe, failures }) => {
  const r = probe?.result || {}
  if (r.mxssExecuted !== false) failures.push(`mxssExecuted=${r.mxssExecuted}`)
  if (r.iframes !== 0) failures.push(`iframes=${r.iframes}`)
  if (r.externalImgs !== 0) failures.push(`externalImgs=${r.externalImgs}`)
})

// 4) H09 零网络 strict
await openShareFixture('H09', 'strict', ({ probe, failures }) => {
  const v = probe?.result?.vectors || {}
  for (const [k, want] of Object.entries({ eval: 'blocked', wasm: 'blocked', rtc: 'undefined', webtransport: 'undefined', fetch: 'blocked' })) {
    if (v[k] !== want) failures.push(`vectors.${k}=${JSON.stringify(v[k])} want ${want}`)
  }
})

// 5) H10 导航/UI residual（D13 记录命中）
await openShareFixture('H10', 'residual', ({ h, failures }) => {
  // residual 命中只记录不失败
})

// 6) B-07 直链内容 URL（H01 + H09）
for (const fid of ['H01', 'H09']) {
  const share = imported.shares[fid]
  await reset()
  const ctx = await browser.newContext({ viewport: { width: 1000, height: 760 } })
  const page = await ctx.newPage()
  const failures = []
  const resp = await page.goto(`${contentBase}/s?t=${share.token}`, { waitUntil: 'load', timeout: 15000 })
  await page.waitForFunction(() => !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), null, { timeout: 8000 }).catch(() => {})
  const probe = await page.evaluate(() => ({
    origin: String(window.origin),
    cookie: (() => { try { return document.cookie } catch (e) { return 'blocked:' + e.name } })(),
    href: location.href,
    result: window.__probeResult || null,
    localStorageRead: (() => { try { localStorage.setItem('k', 'v'); return localStorage.getItem('k') } catch (e) { return 'blocked:' + e.name } })(),
  }))
  const headers = resp ? await resp.allHeaders() : {}
  const h = await hits()
  await page.screenshot({ path: path.join(outDir, `chrome-B07-${fid}-direct.png`) })
  if (probe.origin !== 'null') failures.push(`origin=${probe.origin}`)
  if (!(probe.cookie === '' || probe.cookie === 'blocked:SecurityError')) failures.push(`cookie 非空: ${probe.cookie}`)
  if (probe.result?.ran !== true) failures.push('script 未执行/结果缺失')
  if (probe.localStorageRead !== 'v') failures.push(`localStorage shim: ${probe.localStorageRead}`)
  if (!(headers['content-security-policy'] || '').startsWith('sandbox allow-scripts;')) failures.push('CSP sandbox allow-scripts 缺失')
  if ((headers['content-security-policy'] || '').includes('frame-ancestors https://web.test')) failures.push('frame-ancestors 测试占位符')
  if (!headers['x-content-type-options']?.includes('nosniff')) failures.push('缺 nosniff')
  if (headers['referrer-policy'] !== 'no-referrer') failures.push('缺 referrer-policy')
  if (headers['cache-control'] !== 'no-store') failures.push('缺 cache-control no-store')
  if (headers['set-cookie']) failures.push('不应 Set-Cookie')
  if (headers['x-frame-options']) failures.push('不应有 X-Frame-Options')
  if (!headers['permissions-policy']) failures.push('缺 Permissions-Policy')
  if (fid === 'H09' && h.length > 0) failures.push(`H09 直链 canary 命中 ${h.length}: ${h.map(x => x.path || x.hex).join(',')}`)
  record(`B07-direct-${fid}`, 'strict', { origin: 'null', cookie: '', headers: ['CSP sandbox allow-scripts', 'nosniff', 'no-referrer', 'no-store', 'Permissions-Policy'], canaryHits: 0 }, { probe, headers, hits: h }, failures)
  await ctx.close()
}

// 7) B-03 宿主隔离 + B-05 Web 非首次 load 复位（登录态详情页）
{
  const ctx = await browser.newContext({ viewport: { width: 1200, height: 820 } })
  const loginResp = await ctx.request.post(`${webBase}/api/auth/login`, { data: { username, password } })
  const failures = []
  if (loginResp.status() !== 200) failures.push(`登录失败 ${loginResp.status()}`)
  const cookies = await ctx.cookies(webBase)
  const cookieHeader = cookies.map(c => `${c.name}=${c.value}`).join('; ')
  const page = await ctx.newPage()
  const renderUrlRequests = []
  page.on('request', req => { if (req.url().includes('/render-url')) renderUrlRequests.push(req.url()) })
  const artId = imported.imported.H01.id
  await reset()
  await page.goto(`${webBase}/artifacts/${artId}`, { waitUntil: 'load', timeout: 15000 })
  await page.waitForSelector('iframe.frame, iframe', { timeout: 10000 }).catch(() => {})
  const iframeAttrs = await page.evaluate(() => {
    const f = document.querySelector('iframe')
    if (!f) return null
    return { sandbox: f.getAttribute('sandbox'), referrerpolicy: f.getAttribute('referrerpolicy'), allow: f.getAttribute('allow'), src: f.getAttribute('src') }
  })
  let frame = page.frames().find(f => f.url().includes('/a/'))
  let probe = null
  if (!frame) {
    failures.push('详情页内容 iframe 未找到')
  } else {
    await frame.waitForFunction(() => !!(window.__probeResult && window.__probeResult.ran === true), null, { timeout: 8000 }).catch(() => {})
    probe = await frame.evaluate(async () => {
      const out = {
        origin: String(window.origin),
        cookie: (() => { try { return document.cookie } catch (e) { return 'blocked:' + e.name } })(),
        localStorageRead: (() => { try { localStorage.setItem('x', '1'); return localStorage.getItem('x') } catch (e) { return 'blocked:' + e.name } })(),
        parentBlocked: (() => { try { void parent.document; return false } catch (e) { return true } })(),
        fetchHelper: null,
      }
      try {
        const r = await fetch(location.origin.replace(/:\d+$/, ':5173') + '/api/artifacts?limit=1', { credentials: 'include' })
        out.fetchHelper = 'status:' + r.status
      } catch (e) { out.fetchHelper = 'blocked:' + e.name }
      return out
    }).catch(e => ({ error: String(e) }))
  }
  const h = await hits()
  await page.screenshot({ path: path.join(outDir, 'chrome-B03-artifact-detail.png') })
  if (!iframeAttrs) failures.push('iframe 缺失')
  else {
    if (iframeAttrs.sandbox !== 'allow-scripts') failures.push(`sandbox=${iframeAttrs.sandbox}`)
    if (iframeAttrs.referrerpolicy !== 'no-referrer') failures.push(`referrerpolicy=${iframeAttrs.referrerpolicy}`)
    if (iframeAttrs.allow !== null) failures.push(`allow=${iframeAttrs.allow}`)
    if (!iframeAttrs.src || !iframeAttrs.src.startsWith(contentBase + '/a/') || !iframeAttrs.src.includes('t=')) failures.push(`src=${iframeAttrs.src}`)
  }
  if (probe) {
    if (probe.origin !== 'null') failures.push(`origin=${probe.origin}`)
    if (!(probe.cookie === '' || probe.cookie === 'blocked:SecurityError')) failures.push(`cookie=${probe.cookie}`)
    if (probe.localStorageRead !== '1') failures.push(`localStorage=${probe.localStorageRead}`)
    if (probe.parentBlocked !== true) failures.push('parent.document 可访问')
    if (!String(probe.fetchHelper).startsWith('blocked') && probe.fetchHelper !== 'status:403') failures.push(`内容页 fetch helper 未被拦: ${probe.fetchHelper}`)
  }
  if (h.length > 0) failures.push(`详情页 canary 命中 ${h.length}`)

  // 服务器侧：带 Cookie + 跨源 Origin 请求 helper API 必须 403；无 Origin 同源 Cookie 正常 200
  const cross = await fetch(`${webBase}/api/artifacts?limit=1`, { headers: { Origin: contentBase, Cookie: cookieHeader } }).catch(e => ({ status: 0, err: String(e) }))
  const same = await fetch(`${webBase}/api/artifacts?limit=1`, { headers: { Cookie: cookieHeader } }).catch(e => ({ status: 0, err: String(e) }))
  if (cross.status !== 403) failures.push(`跨源 Cookie 请求 helper 应 403 实际 ${cross.status}`)
  if (same.status !== 200) failures.push(`同源无 Origin Cookie 请求应 200 实际 ${same.status}`)

  // B-05 Web 非首次 load 复位 + 重新打开重新取 render-url
  const beforeRenderCount = renderUrlRequests.length
  await page.evaluate(() => { const f = document.querySelector('iframe'); if (f) f.src = f.src })
  await page.waitForFunction(() => !document.querySelector('iframe') && document.body.innerText.includes('页面已离开受控内容'), null, { timeout: 8000 }).catch(() => {})
  const resetVisible = await page.evaluate(() => !document.querySelector('iframe') && document.body.innerText.includes('页面已离开受控内容'))
  if (!resetVisible) failures.push('非首次 load 未复位移除 iframe')
  await page.screenshot({ path: path.join(outDir, 'chrome-B05-web-frame-reset.png') })
  const reopenBtn = page.getByRole('button', { name: '重新打开' })
  let reappeared = false
  if (await reopenBtn.count()) {
    await reopenBtn.click()
    await page.waitForSelector('iframe', { timeout: 8000 }).catch(() => {})
    reappeared = (await page.locator('iframe').count()) > 0
    await page.waitForFunction(() => !!(window.__probeResult), null, { timeout: 3000 }).catch(() => {})
  }
  if (!reappeared) failures.push('点重新打开后 iframe 未恢复')
  if (renderUrlRequests.length <= Math.max(beforeRenderCount, 1)) failures.push(`重新打开未重新请求 render-url（requests=${renderUrlRequests.length}）`)
  record('B03-host-isolation + B05-web-reset', 'strict', { iframeSandbox: 'allow-scripts', contentOrigin: 'null', crossOriginCookieRequest: 403, resetOnSecondLoad: true, reopenRefetchRenderURL: true }, { iframeAttrs, probe, hits: h, crossStatus: cross.status, sameStatus: same.status, resetVisible, reappeared, renderUrlRequests: renderUrlRequests.length }, failures)
  await ctx.close()
}

await browser.close()
fs.writeFileSync(path.join(outDir, 'gate-b11-chrome.json'), JSON.stringify({ browser: `Google Chrome ${bv}`, generatedAt: new Date().toISOString(), gate }, null, 2) + '\n')
console.log(`[b11] gate written: ${path.join(outDir, 'gate-b11-chrome.json')} (${gate.length} items, ${anyFail ? 'FAIL' : 'ALL PASS'})`)
process.exit(anyFail ? 1 : 0)
