#!/usr/bin/env node
/*
 * P0b：CEF 网页层自检（Playwright connectOverCDP）。
 *
 * 用法：node cef_check.cjs [slug]
 * 前置：build_instance.sh <slug> --launch --bridge
 *
 * 约束：必须用 browser.contexts()[0].pages() 里的现存页面，不能 new_page()——
 * new_page 会新建一个没有登录态/profile 的上下文。
 */
const fs = require('fs');
const http = require('http');
const os = require('os');
const path = require('path');
const { execSync } = require('child_process');

const slug = process.argv[2] || 'uitest-probe';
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
    // 面板/弹窗把主线程阻塞时，桥会一直不回；别让脚本挂 15 分钟。
    req.setTimeout(15000, () => req.destroy(new Error('bridge timeout')));
    req.end(body);
  });
}

const sleep = ms => new Promise(r => setTimeout(r, ms));

async function waitFor(fn, timeoutMs, label) {
  const deadline = Date.now() + timeoutMs;
  let last;
  while (Date.now() < deadline) {
    last = await fn();
    if (last) return last;
    await sleep(300);
  }
  fail(`等待超时：${label}（最后：${JSON.stringify(last)}）`);
}

function startServer() {
  const pages = {
    '/index.html': '<!doctype html><html><head><meta charset="utf-8"><title>UI Test Home</title></head>' +
      '<body><h1 id="h">hello bridge</h1><input id="q"><button id="go" ' +
      'onclick="document.getElementById(\'out\').textContent=document.getElementById(\'q\').value">Set</button>' +
      '<p id="out"></p><a id="next" href="/page2.html">next</a></body></html>',
    '/page2.html': '<!doctype html><html><head><meta charset="utf-8"><title>UI Test Page 2</title></head>' +
      '<body><h1 id="h">page two</h1></body></html>',
    '/cookie.html': '<!doctype html><html><head><meta charset="utf-8"><title>Cookie</title></head>' +
      '<body><h1 id="h">cookie</h1><script>document.cookie="uitest=1; path=/"</script></body></html>',
  };
  const server = http.createServer((req, res) => {
    const body = pages[req.url.split('?')[0]];
    if (!body) { res.writeHead(404); return res.end('not found'); }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    res.end(body);
  });
  return new Promise(resolve => {
    server.listen(0, '127.0.0.1', () => resolve({
      server, base: `http://127.0.0.1:${server.address().port}`,
    }));
  });
}

async function main() {
  const info = readInfo();
  const state = await bridgeCall(info, 'state');
  const cdpPort = state.cdp_port;
  if (!state.cdp_enabled || !cdpPort) fail('实例没开 CEF CDP（启动时漏了 --test-cdp？）');

  const { server, base } = await startServer();
  const url = `${base}/index.html?case=cdp`;
  try {
    // 显式走 CEF：前面的原生用例可能把 127.0.0.1 的站点偏好改成 compat。
    await bridgeCall(info, 'open_url', { url, engine: 'cef' });
    await waitFor(async () => {
      const next = await bridgeCall(info, 'state');
      const tab = next.browser.tabs.find(t => t.url === url);
      return tab && !tab.loading ? tab : null;
    }, 30000, 'CEF tab 加载');

    let chromium;
    const globalRoot = process.env.PLAYWRIGHT_ROOT || execSync('npm root -g').toString().trim();
    ({ chromium } = require(path.join(globalRoot, 'playwright')));

    const browser = await chromium.connectOverCDP(`http://127.0.0.1:${cdpPort}`);
    const contexts = browser.contexts();
    if (contexts.length < 1) fail('CDP 没有 default context');

    // 关键：只用现存页面，不 new_page（会丢 profile/登录态）。
    const context = contexts[0];
    const page = context.pages().find(p => p.url() === url);
    if (!page) fail(`context.pages() 里找不到目标页：${context.pages().map(p => p.url())}`);

    if (await page.title() !== 'UI Test Home') fail(`title 不对：${await page.title()}`);
    if (await page.textContent('#h') !== 'hello bridge') fail('#h 文本不对');

    await page.fill('#q', 'cdp-ok');
    await page.click('#go');
    if (await page.textContent('#out') !== 'cdp-ok') fail('页内点击/输入没有生效');

    await page.click('#next');
    await page.waitForURL(/\/(page2\.html)?$/, { timeout: 15000 });
    if (await page.title() !== 'UI Test Page 2') fail('点击链接后没有导航到 page2');

    // 桥状态应看到同一 URL（原生层与网页层是同一个 page）
    await waitFor(async () => {
      const next = await bridgeCall(info, 'state');
      return next.browser.tabs.some(t => t.url === `${base}/page2.html`);
    }, 15000, 'bridge 看到 page2');

    // Cookie：CEF 设置 → clear_data 清掉
    await page.goto(`${base}/cookie.html`);
    const cookies = await context.cookies();
    if (!cookies.some(c => c.name === 'uitest')) fail('页面没有设置 cookie');
    await bridgeCall(info, 'clear_data');
    await waitFor(async () => {
      const left = await context.cookies();
      return left.some(c => c.name === 'uitest') ? null : true;
    }, 15000, 'clear_data 清 cookie');

    await browser.close();
    console.log('PASS cef_check: attach/title/click/navigate/bridge/cookie');
  } finally {
    // keep-alive 连接会让 server.close() 一直等；测试脚本不再需要它们。
    if (server.closeAllConnections) server.closeAllConnections();
    server.close();
  }
}

main().then(() => process.exit(0)).catch(err => fail(err.stack || err.message));
