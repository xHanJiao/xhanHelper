#!/usr/bin/env node
/*
 * 无痕页探针：Playwright connectOverCDP。
 *
 * 用法：
 *   node cef_incognito.cjs <slug> inspect-newtab
 *   node cef_incognito.cjs <slug> goto-newtab <url>
 *   node cef_incognito.cjs <slug> eval <urlPart> <jsExpression>
 *   node cef_incognito.cjs <slug> goto <urlPart> <url>
 * 前置：实例带 --test-bridge --test-cdp。
 * 约束：只认现存页面，不 new_page()（会在默认上下文新建，丢掉无痕上下文）。
 */
const fs = require('fs');
const http = require('http');
const os = require('os');
const path = require('path');
const { execSync } = require('child_process');

const slug = process.argv[2] || 'uitest-probe';
const action = process.argv[3] || '';
const arg1 = process.argv[4];
const arg2 = process.argv[5];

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

function allPages(browser) {
  return browser.contexts().flatMap(context => context.pages());
}

async function findByTitle(browser, title, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  let seen = [];
  while (Date.now() < deadline) {
    seen = allPages(browser).map(p => p.url());
    for (const page of allPages(browser)) {
      try {
        if ((await page.title()) === title) return page;
      } catch (e) { /* 页面正在导航/关闭，下一轮再看 */ }
    }
    await sleep(200);
  }
  fail(`找不到标题为 ${title} 的页面（现存页面：${JSON.stringify(seen)}）`);
  return null;
}

async function findByURL(browser, part, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  let seen = [];
  while (Date.now() < deadline) {
    seen = allPages(browser).map(p => p.url());
    for (const page of allPages(browser)) {
      try {
        if (page.url().includes(part)) return page;
      } catch (e) { /* 页面正在导航/关闭，下一轮再看 */ }
    }
    await sleep(200);
  }
  fail(`找不到 URL 含 ${part} 的页面（现存页面：${JSON.stringify(seen)}）`);
  return null;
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
    if (action === 'inspect-newtab') {
      const page = await findByTitle(browser, '无痕模式');
      await page.waitForSelector('h1', { timeout: 15000 });
      const data = await page.evaluate(() => ({
        title: document.title,
        heading: (document.querySelector('h1') || {}).textContent || '',
        items: Array.from(document.querySelectorAll('li')).map(li => li.textContent || ''),
        foot: (document.querySelector('.foot') || {}).textContent || '',
      }));
      console.log(JSON.stringify(data));
      return;
    }

    if (action === 'goto-newtab') {
      if (!arg1) fail('用法：goto-newtab <url>');
      const page = await findByTitle(browser, '无痕模式');
      await page.goto(arg1, { waitUntil: 'domcontentloaded', timeout: 15000 });
      console.log(JSON.stringify({ url: page.url(), title: await page.title() }));
      return;
    }

    if (action === 'eval') {
      if (!arg1 || !arg2) fail('用法：eval <urlPart> <jsExpression>');
      const page = await findByURL(browser, arg1);
      const value = await page.evaluate(arg2);
      console.log(JSON.stringify(value === undefined ? null : value));
      return;
    }

    if (action === 'goto') {
      if (!arg1 || !arg2) fail('用法：goto <urlPart> <url>');
      const page = await findByURL(browser, arg1);
      await page.goto(arg2, { waitUntil: 'domcontentloaded', timeout: 15000 });
      console.log(JSON.stringify({ url: page.url(), title: await page.title() }));
      return;
    }

    fail(`未知动作：${action}`);
  } finally {
    await browser.close();
  }
}

main().then(() => process.exit(0)).catch(err => fail(err.stack || err.message));
