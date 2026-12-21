import test from 'node:test'
import assert from 'node:assert/strict'
import md, { isAllowedDocumentImageSrc } from './markdown.js'

test('F-05 文档 Markdown 外链/相对图片不渲染为 img，保留 alt 占位', () => {
  const html = md.render('![外链](https://evil.example/x.png)\n\n![相对](images/a.png)\n\n![协议相对](//evil/x.png)')
  assert.ok(!html.includes('<img'))
  assert.ok(!html.includes('evil.example'))
  assert.ok(html.includes('<span class="img-blocked">外链</span>'))
  assert.ok(html.includes('<span class="img-blocked">相对</span>'))
})

test('F-05 自有 /images/、私有 /api/images/ 与栅格 data:image 图片保留', () => {
  const ok = md.render('![自有](/images/abc-123.png)\n\n![私有](/api/images/123e4567-e89b-42d3-a456-426614174000/file?fit=1)\n\n![小图](data:image/png;base64,AAAA)')
  assert.ok(ok.includes('<img src="/images/abc-123.png"'))
  assert.ok(ok.includes('<img src="/api/images/123e4567-e89b-42d3-a456-426614174000/file?fit=1"'))
  assert.ok(ok.includes('<img src="data:image/png;base64,AAAA"'))
  const bad = md.render('![svg](data:image/svg+xml;base64,AAA)\n\n![非base64](data:image/png,AAAA)\n\n![越界](/images/../etc/passwd)')
  assert.ok(!bad.includes('<img'))
  assert.ok(bad.includes('img-blocked'))
  assert.equal(isAllowedDocumentImageSrc('javascript:alert(1)'), false)
  assert.equal(isAllowedDocumentImageSrc(null), false)
  assert.equal(isAllowedDocumentImageSrc('/images/ok.png'), true)
  assert.equal(isAllowedDocumentImageSrc('/images/../x'), false)
})

test('危险链接 scheme 仍由 markdown-it 拦截，外链带 noopener', () => {
  const html = md.render('[坏](javascript:alert(1)) [外](https://example.com)')
  assert.ok(!html.includes('href="javascript:'))
  assert.ok(!html.includes('<a href=""'))
  assert.ok(html.includes('target="_blank"'))
  assert.ok(html.includes('rel="noopener noreferrer"'))
})
