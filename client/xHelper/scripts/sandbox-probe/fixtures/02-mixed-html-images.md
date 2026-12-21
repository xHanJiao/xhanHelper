# 混合 Markdown：HTML 白名单、图片与链接

## 原始 HTML

<details>
<summary>展开查看细节</summary>
<p>白名单内的 details/summary 应保留标签（属性剥离）。</p>
</details>

<details open class="should-strip"><summary>带属性的 details</summary>内容</details>

行内 <br> <sub>下标</sub> <sup>上标</sup> <kbd>Ctrl</kbd> <mark>高亮</mark>

<script>alert("原始 script 应被转义为文本")</script>

<img src="https://evil.example/raw.png" onerror="alert(1)">

<style>body { background: url(https://evil.example/style.png) }</style>

<iframe src="https://evil.example/iframe"></iframe>

<b>粗体原始标签不在白名单</b>

## 图片

![外链图](https://evil.example/ext.png)

![相对图](images/local.png)

![反斜杠](..\\up.png)

![自有图](/images/abc-123.png)

![内联小图](data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==)

![SVG 图](data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=)

引用式外链图 ![引用式外链][ext-ref]

[ext-ref]: https://evil.example/ref.png

## 链接

[外链链接](https://example.com/doc) · [危险链接](javascript:alert(1)) · [数据链接](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==) · [锚点](#部分) · [相对链接](/documents/1)

## 文献引用

正常的 Markdown 段落与 **加粗**、*斜体*、`行内代码` 保持原样。
