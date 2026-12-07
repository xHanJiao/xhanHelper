#!/usr/bin/env node
/*
 * CEF 页面全屏触发器（Playwright connectOverCDP）。
 *
 * 用法：node cef_fullscreen.cjs <slug> <url>
 * 前置：页面已由 bridge 打开并加载；实例带 --test-bridge --test-cdp。
 *
 * 只做两件事：确认这个 URL 只有一个 page（088），用 CDP 点击给 user gesture 触发
 * requestFullscreen。退出全屏必须由 pytest 发真实 Esc —— 键盘由 CEF 的 OnPreKeyEvent
 * 消费，CDP 合成键进不到那一层。
 */
const fs = require('fs');
const http = require('http');
const os = require('os');
const path = require('path');
const { execSync } = require('child_process');

const slug = process.argv[2] || 'uitest-probe';
const url = process.argv[3];
if (!url) fail('用法：node cef_fullscreen.cjs <slug> <url>');

const infoPath = path.join(os.homedir(), 'Library/Application Support',
  `xhanHelper-dev-${slug}`, 'test-bridge.json');

function fail(message) {
  console.error(`FAIL: ${message}`);
  process.exit(1);
}

function readInfo() {
  if (!fs.existsSync(infoPath)) fail(`测试桥清单不存在：${infoPath}`);
  return JSON.parse(fs.readFileSync(infoPath, 'utf8'));
}

function bridgeCall(info, command, args = {}) {
  return new Promise((resolve, reject) => {
    const body = JSON.stringify({ command, args });
    const req = http.request({
      host: '127.0.0.1', port: info.port, path: '/command', method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Content-Length': Buffer.byteLength(body),
        'Authorization': `Bearer ${info.token}`,
      },
    }, res => {
      let data = '';
      res.on('data', chunk => { data += chunk; });
      res.on('end', () => {
        let parsed;
        try { parsed = JSON.parse(data); } catch (e) { return reject(new Error(data)); }
        if (!parsed.ok) return reject(new Error(parsed.error || command));
        resolve(parsed.result);
      });
    });
    req.on('error', reject);
    req.setTimeout(15000, () => req.destroy(new Error('bridge timeout')));
    req.end(body);
  });
}

async function main() {
  const info = readInfo();
  const state = await bridgeCall(info, 'state');
  if (!state.cdp_enabled || !state.cdp_port) fail('实例没开 CEF CDP（启动时漏了 --test-cdp？）');

  let chromium;
  const globalRoot = process.env.PLAYWRIGHT_ROOT || execSync('npm root -g').toString().trim();
  ({ chromium } = require(path.join(globalRoot, 'playwright')));

  const browser = await chromium.connectOverCDP(`http://127.0.0.1:${state.cdp_port}`);
  try {
    const contexts = browser.contexts();
    if (contexts.length < 1) fail('CDP 没有 default context');
    const all = contexts[0].pages();
    const matches = all.filter(p => p.url() === url);
    if (matches.length !== 1) {
      fail(`同 URL 应恰好 1 个 page，实际 ${matches.length} 个：${all.map(p => p.url())}`);
    }

    const page = matches[0];
    const size = await page.evaluate(() => ({ width: innerWidth, height: innerHeight }));
    await page.mouse.click(Math.floor(size.width / 2), Math.floor(size.height / 2));
    await page.waitForFunction(() => !!document.fullscreenElement, null, { timeout: 10000 });
    console.log(JSON.stringify({ fs: true, title: await page.title() }));
  } finally {
    await browser.close();
  }
}

main().then(() => process.exit(0)).catch(err => fail(err.stack || err.message));
