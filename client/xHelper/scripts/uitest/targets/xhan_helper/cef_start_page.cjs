#!/usr/bin/env node
/*
 * 新标签页（起始页）探针：Playwright connectOverCDP。
 *
 * 用法：node cef_start_page.cjs <slug> inspect
 *       node cef_start_page.cjs <slug> click <host>
 * 前置：实例带 --test-bridge --test-cdp，且已由（桥或顶栏）开出一张新标签页。
 *
 * 新标签页是 loadHTMLString 的 data: 文档；只认现存页面，不 new_page。
 */
const fs = require('fs');
const http = require('http');
const os = require('os');
const path = require('path');
const { execSync } = require('child_process');

const slug = process.argv[2] || 'uitest-probe';
const action = process.argv[3] || 'inspect';
const host = process.argv[4];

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

const sleep = ms => new Promise(r => setTimeout(r, ms));

async function findStartPage(browser, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  let seen = [];
  while (Date.now() < deadline) {
    const pages = browser.contexts().flatMap(context => context.pages());
    seen = pages.map(p => p.url());
    for (const p of pages) {
      try {
        // 无痕起始页也是 data:text/html，只按标题 + 新版起始页标题节点认，避免误选别的 data 页
        if ((await p.title()) !== '新标签页') continue;
        await p.waitForSelector('[data-testid="newtab.title"]', { timeout: 1500 });
        return p;
      } catch (e) { /* 页面正在导航/关闭/未就绪，下一轮再看 */ }
    }
    await sleep(200);
  }
  fail(`找不到新标签页（现存页面：${JSON.stringify(seen)}）`);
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
    const page = await findStartPage(browser);

    if (action === 'inspect') {
      // 标题在 <head> 里，可能比 body 的 tile 先就绪；等 DOM 到齐再读，避免半棵树。
      await page.waitForSelector('[data-testid="newtab.title"]', { timeout: 15000 });
      const data = await page.evaluate(() => ({
        title: document.title,
        heading: (document.querySelector('[data-testid="newtab.title"]') || {}).textContent || '',
        tiles: Array.from(document.querySelectorAll('[data-testid^="newtab.tile."]')).map(a => ({
          id: a.getAttribute('data-testid'),
          href: a.getAttribute('href'),
          label: (a.querySelector('.label') || {}).textContent || '',
        })),
      }));
      console.log(JSON.stringify(data));
      return;
    }

    if (action === 'click') {
      if (!host) fail('用法：node cef_start_page.cjs <slug> click <host>');
      const selector = `[data-testid="newtab.tile.${host}"]`;
      await page.waitForSelector(selector, { timeout: 15000 });
      const result = await page.evaluate(sel => {
        const a = document.querySelector(sel);
        if (!a) return null;
        const href = a.getAttribute('href');
        const id = a.getAttribute('data-testid');
        a.click();
        return { id, href };
      }, selector);
      if (!result) fail(`新标签页里没有快捷站 ${host}`);
      console.log(JSON.stringify(result));
      return;
    }

    fail(`未知动作：${action}（只支持 inspect / click）`);
  } finally {
    await browser.close();
  }
}

main().then(() => process.exit(0)).catch(err => fail(err.stack || err.message));
