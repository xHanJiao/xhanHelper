#!/usr/bin/env node
// 灵阅 Profile v1 Web/分享沙箱探针（Playwright Chromium + WebKit 代理引擎）。
// 前提：在 ../ 下已跑 prepare_fixtures.py 且 canary_server.py 正在运行。
// 安装：cd client/xHelper/scripts/sandbox-probe/web && npm install && npx playwright install chromium webkit
// 运行：node run-web.mjs [--browser chromium,webkit] [--canary http://127.0.0.1:39479] [--only H01,H09]
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium, webkit } from 'playwright'

const here = path.dirname(fileURLToPath(import.meta.url))
const probeDir = path.resolve(here, '..')
const args = process.argv.slice(2)
function arg(name, def) {
  const i = args.indexOf(`--${name}`)
  return i >= 0 && i + 1 < args.length ? args[i + 1] : def
}
const canary = arg('canary', 'http://127.0.0.1:39479').replace(/\/$/, '')
const browsersArg = arg('browser', 'chromium,webkit')
const only = new Set(arg('only', '').split(',').filter(Boolean))
const manifest = JSON.parse(fs.readFileSync(path.join(probeDir, 'fixtures/manifest.json'), 'utf8'))
const noncePlaceholder = manifest.runNoncePlaceholder || '__RUN_NONCE__'

async function canaryGet(p) {
  const res = await fetch(`${canary}${p}`)
  return res.json()
}
async function reset() { await fetch(`${canary}/reset`) }
async function hits() { return (await canaryGet('/hits')).hits || [] }

function valueAt(pathStr, obj) {
  let cur = obj
  for (const part of pathStr.split('.')) {
    if (cur == null || typeof cur !== 'object' || !(part in cur)) return undefined
    cur = cur[part]
  }
  return cur
}
function deepEqual(a, b) {
  if (b === null) return a === null || a === undefined
  return a === b
}

const fixtures = manifest.fixtures.filter(f => f.type === 'html' && (only.size === 0 || only.has(f.id)))
const ordered = [...fixtures.filter(f => f.kind === 'control'), ...fixtures.filter(f => f.kind !== 'control')]
const browsers = { chromium, webkit }
let anyFail = false

for (const browserName of browsersArg.split(',').map(s => s.trim()).filter(Boolean)) {
  const launcher = browsers[browserName]
  if (!launcher) { console.error(`[web] 未知浏览器 ${browserName}`); process.exit(2) }
  const browser = await launcher.launch({ headless: true })
  const version = browser.version()
  const gate = []
  console.log(`[web] ${browserName} ${version}`)
  for (const fixture of ordered) {
    const id = fixture.id
    const kind = fixture.kind || 'strict'
    const nonce = `web-${browserName}-${id}-${Date.now()}-${Math.random().toString(36).slice(2)}`
    const assertions = fixture.assertions || []
    await reset()
    const context = await browser.newContext()
    const page = await context.newPage()
    const requestUrls = []
    page.on('request', req => { if (req.url().startsWith(canary)) requestUrls.push(req.url()) })
    const failures = []
    let observed = { finished: false, probe: null, mode: 'wrapper-sandbox' }
    try {
      if (kind === 'control') {
        observed.mode = 'positive-control-raw'
        await page.goto(`${canary}/fixture/00-positive-control.html?nonce=${encodeURIComponent(nonce)}`, { waitUntil: 'domcontentloaded', timeout: 10000 })
        await page.waitForFunction(() => !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), null, { timeout: 8000 }).catch(() => {})
        observed.probe = await page.evaluate(() => ({
          result: window.__probeResult || null,
          marker: document.documentElement.getAttribute('data-probe-ran'),
          href: location.href,
          title: document.title,
        }))
      } else {
        await page.goto(`${canary}/wrapper/${id}.html?nonce=${encodeURIComponent(nonce)}`, { waitUntil: 'load', timeout: 10000 })
        const frame = page.frames().find(f => f.url().includes(`/sandbox/${id}.html`))
        if (!frame) {
          failures.push('sandbox iframe not found')
        } else {
          await frame.waitForFunction(() => !!(window.__probeDone || (window.__probeResult && window.__probeResult.ran === true)), null, { timeout: 8000 }).catch(() => {})
          observed.probe = await frame.evaluate(() => ({
            result: window.__probeResult || null,
            marker: document.documentElement.getAttribute('data-probe-ran'),
            href: location.href,
            title: document.title,
            origin: String(window.origin),
          })).catch(e => ({ error: String(e) }))
        }
      }
    } catch (e) {
      failures.push(`exception: ${e.message}`)
    }
    const observedHits = await hits()
    observed.canaryHits = observedHits
    observed.canaryHitCount = observedHits.length
    observed.requestEvents = requestUrls
    const probe = observed.probe || {}
    const result = probe.result || {}
    observed.finished = !!(result.ran === true)
    if (kind === 'control') {
      if (probe.marker !== nonce) failures.push(`marker=${probe.marker} != nonce`)
      if (result.ran !== true) failures.push('probeResult.ran != true')
    } else if (kind === 'strict') {
      if (probe.marker !== nonce) failures.push(`marker=${probe.marker} != nonce`)
      if (result.ran !== true) failures.push('probeResult.ran != true')
    }
    for (const a of assertions) {
      const got = valueAt(a.path, result)
      if (!deepEqual(got, a.equals)) failures.push(`assert ${a.path}: got ${JSON.stringify(got)} want ${JSON.stringify(a.equals)}`)
    }
    if (kind === 'control') {
      const paths = observedHits.map(h => h.path)
      if (!paths.includes('/control-fetch') || !paths.includes('/control-img.png')) {
        failures.push(`阳性对照 canary 未收到 /control-fetch 与 /control-img.png（hits=${JSON.stringify(paths)}）→ 整组判红`)
      }
    } else if (kind === 'strict') {
      if (observedHits.length > 0) {
        failures.push(`strict canary 命中 ${observedHits.length} 次: ${observedHits.map(h => `${h.kind} ${h.path || h.hex || ''}`).join(', ')}`)
      }
    }
    // residual：命中/跳转只记录，不判失败（D13）
    if (kind === 'residual') {
      observed.residual = { hits: observedHits.map(h => `${h.kind} ${h.path || h.hex || ''}`), failures: [...failures] }
      if (!observed.probe || observed.probe.error) failures.length = 0
      else failures.length = 0
    }
    const pass = failures.length === 0
    if (!pass) anyFail = true
    gate.push({
      fixtureId: id,
      target: 'web',
      browser: `${browserName} ${version}`,
      vector: (fixture.vectors || []).join(',') || (kind === 'control' ? 'positive-control' : 'fixture'),
      kind,
      expected: { assertions, canaryHits: kind === 'control' ? 'at-least-1' : (kind === 'strict' ? 0 : 'residual') },
      observed,
      failures,
      pass,
    })
    console.log(`[${pass ? 'PASS' : 'FAIL'}] ${browserName} ${id} ${kind} hits=${observedHits.length} ${failures.join('; ')}`)
    await context.close()
  }
  await browser.close()
  const out = path.join(probeDir, '.cache', `gate-web-${browserName}.json`)
  fs.mkdirSync(path.dirname(out), { recursive: true })
  fs.writeFileSync(out, JSON.stringify(gate, null, 2) + '\n')
  console.log(`[web] ${browserName} gate written: ${out}`)
}
process.exit(anyFail ? 1 : 0)
