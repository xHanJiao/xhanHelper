# 图片引用（image_refs）· 灵阅先行的图片寿命与读路

> 状态：**已实现，待验收**（2026-11-29）
> 范围：灵阅（HTML 产物）+ 图床清理/删图；文档接入已由 `../document-image-refs/design.md` 补齐（2026-11-30）。
> 关联：`../html-artifact/design.md`（正文/分享/导出契约）、`../multimodal-images.md`（图床与图片寿命）、
> `../document-images.md`、`../document-user-images/design.md`（以后接 `image_refs` 的落点）。
>
> 估算（开工）：8 面 / 2 缝（2 需先建探针）/ 2 次真机往返 / 0 个待拍决定 · ~9–13h
> 估算（定稿）：8 面 / 2 缝（2 已探针验证）/ 2 次真机往返 / 0 个待拍决定 · ~9–13h

---

## 一、为什么做

灵阅正文 `source_html` 本来就用 `<img src="image:<id>">` 记引用；真正的问题是 `html` 列在写入时把
每张图压成 data: URI 内联，导致一页几 MB，首次打开要等整页下载完才出字。

同时，图片寿命只有两档 TTL（被引用 15 天 / 孤儿 3 天）+ `source=doc` 永久豁免，没有「哪张图正被作品使用」
的通用关系。漏了它，一旦停止内联，源图就可能被 TTL 清掉，页面变裂图。

`image_refs` 同时解决这两件事：**作品声明引用 → 图片被 pin → 读路按端取图**。

## 二、决策

| # | 决策 | 说明 |
|---|------|------|
| D1 | **灵阅先行**，文档整块出本轮 | 文档由 agent 写、agent 读；用户主要在灵阅。`source=doc` 豁免保留，零行为变化 |
| D2 | `image_refs(image_id, owner_type, owner_id)` + `ImageRefRepo` | 取代 artifacts 专属的 `image_ids` 列；owner 通用，文档以后可直接接 |
| D3 | 写入时**保留** `image:<id>`，不再生成 data URI | `html` 列只放「清洗后的引用页」；老页面不动（仍是内联字节副本） |
| D4 | 读路四出口 | App 自定义 scheme、Web blob、分享 token URL、导出/下载现算内联 |
| D5 | 分享图用 token URL，不做公开图床 | `/api/share/artifacts/<token>/images/<id>`，只认该页面自己的引用；撤销 token 即失效 |
| D6 | 引用存在即豁免 TTL；owner 删除即解绑 | 解绑后回到 15 天 TTL（`MarkReferenced` 已刷新过 `last_used_at`） |
| D7 | 老页面零迁移 | 没有 `source_html` 的页面继续用内联副本；有 `source_html` 的跑一次 refs 回填（默认 dry-run） |

## 三、数据模型

```go
// model/image_ref.go
const ImageOwnerArtifact = "artifact"

type ImageRef struct {
    ImageID   string    // image_assets.id
    OwnerType string    // 目前只有 artifact
    OwnerID   string    // artifacts.id
    CreatedAt time.Time
}
```

- 复合主键 `(image_id, owner_type, owner_id)`：天然去重；另建 `(owner_type, owner_id)` 索引。
- **一张图可被多个作品引用**；一个作品可有多张图。任一行存在即视为 pinned。
- 聊天图片不写 refs（仍走 `referenced` + 15 天 TTL）；refs 只表达「作品还在用」。
- 表由 `AutoMigrate` 创建，不写手工迁移。

## 四、写入与删除合同

### 4.1 灵阅写入（`tool/html_artifact.go`）

1. `htmlsanitize.ProcessKeepingImageRefs(raw)`：清洗 + 注入 CSP，保留 `image:<id>`，返回去重后的 id。
2. 批量校验 id：存在、属于当前用户、磁盘文件在；任一张失败 → **整页失败**（不静默少图）。
3. 张数上限仍为 12（`maxPageImages`）；字节上限从写入时移到导出时（写入不再读图）。
4. `ImageRefRepo.Sync(owner=artifact, id, ids)`：先删后插；`MarkReferenced` 继续刷新 `last_used_at`。
   同一页面的「写正文 + Sync」用进程内 keyed lock 串行化（`shortcut:` 单实例；多实例要换 DB 行锁）。
5. `Sync` 失败：页面已入库，记日志降级（15 天 TTL 兜底），不把成功的页面回滚。

### 4.2 删除

灵阅无回收站（软删即终态），所以删除时直接 `Unpin(owner=artifact, ids)`；分享 token 同行失效。
`Unpin` 失败只记日志：引用会在下一轮图片清理的 `Prune` 里清掉（默认 12h 内），这期间图删不掉
（多留不丢），最长窗口 12h。

### 4.3 回填

`cmd/artifact-image-refs`：分页扫 `artifacts where source_html <> ''`，从原文提取 id 并 `Sync`。
默认 dry-run；`--write` 落库；prod 走 `config.GuardProdWrite`。

## 五、清理与删图

- **清理**：`ListStaleReferenced/Orphans` 加 `id NOT IN (SELECT image_id FROM image_refs)`。
  pinned 图不进候选，不会被 TTL 删除；`source=doc` 豁免照旧。
- **手动删图**：`DELETE /api/images/:id` 先查 `HasRef`，有引用返回 **409**，文案指向「先删页面」。
- **对账**：`CronRunner.cleanupImages` 先跑 `ImageRefRepo.Prune`：
  - 删掉图片已不存在的 ref；
  - 删掉 owner 已删除/不存在的 ref（artifacts 软删也算不存在）。
  只会多留图，不会丢图。
- **已知窗口**：手动删图是「先查 `HasRef` 再删记录」两步，与页面写入之间有一个毫秒级竞态；
  单用户个人使用接受，不做 DB 级锁。真要堵死需要让 pin 写入和删图共用一把行锁。
- **MySQL collation（2026-11-30 实测踩到）**：AutoMigrate 新建的 `image_refs` 可能和历史表不是同一
  collation（dev：`image_refs=utf8mb4_unicode_ci`，`image_assets/artifacts=0900_ai_ci`），
  `id NOT IN (SELECT image_id ...)` 与 Prune 的 owner 子查询会直接报 `Illegal mix of collations`，
  pinned 排除与引用对账全部失效。`app.InitDB` 启动时以 `image_assets` 为准把 `image_refs` CONVERT
  到同一 collation（SQLite 跳过）；dev 重启日志出现 `image_refs collation aligned`，修复后
  stale 查询 1→0。生产首次启动同样会跑这条迁移。

## 六、读路（四个出口）

| 出口 | 谁 | 怎么取图 | CSP / 缓存 |
|------|----|----------|-----------|
| App 右栏 | `HTMLArtifactView` | WKWebView 自定义 scheme `image:` → 带 Bearer 拉 `/api/images/:id/file?fit=1`（1600/q85 压缩副本），字节+MIME LRU | 页面 meta CSP `img-src ... image:`；正文 ETag 缓存不变 |
| Web 灵阅 | `ArtifactDetailView.vue` | 把 `src="image:<id>"`（属性名大小写/引号不敏感）批量换 objectURL（拉 `?fit=1`），再塞 blob iframe | 页面 meta CSP `img-src ... blob:` |
| 分享页 | `GET /api/share/artifacts/:token` | 服务端把 refs 换成 `/api/share/artifacts/<token>/images/<id>`；图走 `FitBytes`（1600/q85） | 响应头 + meta CSP 都放行该 origin |
| 下载 / PDF | `ArtifactOpenCoordinator` | `GET /api/artifacts/:id?inline=1`，服务端用 `DataURI`（同一份 1600/q85 缓存）现算 | 输出自包含，离线可开 |

- 老页面没有 `image:` 引用 → 四条读路都是无操作，照旧显示内联副本。
- App 的 `AttachmentImageLoader` 存的是解码后的 `PlatformImage`，**不复用**；scheme 用独立字节缓存。
- 分享页的 CSP 用请求 Host（优先 `X-Forwarded-Host`）：nginx 必须传 `proxy_set_header Host $host;`
  （或转发 X-Forwarded-Host），否则 CSP 里没有真实 origin，图片会被拦。

## 七、发布顺序

**先发客户端 / 前端，再发服务端。** 服务端一旦只回引用，旧 App 没有 scheme handler、旧 Web
不会换 objectURL，新页面会裂图。老页面不受影响（仍是内联副本）。

1. 上 `image_refs` + 灵阅写入停内联 + 四个读路 + 清理/删图保护（App / 前端 / 服务端同一批）。
2. 跑 `cmd/artifact-image-refs` dry-run → 确认条数 → `--write` 回填有原文的老页面。
3. 观察一轮清理日志：`Prune` 不应持续删大量 ref；`cleanupImages` 不应删到页面正在用的图。

回滚：代码回退即可。已回填的 refs 只是多留图，不影响旧代码；新写入的页面正文是引用（旧代码会把
`image:` 当非法 URL 丢掉），所以**回滚前先把这些页面重新生成或接受图片不显示**——这是本次唯一的不可逆点。

## 八、验收

1. 新页面的 `html` 列无 `data:image/`，正文含 `image:<id>`；`image_refs` 有对应行。
2. App 首次打开文字先出、图并行补；Web 先并行拉图再渲染（blob 文档限制），总耗时优于整页 base64。
3. 匿名窗口打开分享链接有图；撤销分享后 404。
4. 下载 HTML / 导出 PDF 有图（离线打开也有），且中文不乱码（2026-11-30 补 charset，见 `../html-artifact/design.md` 后续变更）。
5. 被页面引用的图手动删除 → 409；删页面后再删 → 成功。
6. 老页面照旧能开（慢，但内容与图都在）。

## 九、测试

- `service/image_ref_repo_test.go`：Sync 增删/清空、Unpin、HasRef/HasOwnerRef、Prune（缺图/已删页）。
- `util/htmlsanitize/sanitize_test.go`：保留引用、CSP `image:`/`blob:`、渲染替换 + origin、采集。
- `tool/html_artifact_test.go`：写入不再产 base64、refs 落库、patch 换图同步、删除解绑（含删光图后 refs 清零）、缺图整页失败。
- `service/image_store_test.go`：pinned 图不被 TTL 清理。
- `controller/artifact_test.go`：`?inline=1`、分享 token 图鉴权（只认本页引用）、分享页重写、单条删除解绑。
- `controller/image_test.go`：删被引用图 409。

## 十、非目标

- ~~文档接入 `image_refs`、文档回填、删除 `source=doc` 豁免~~ → 2026-11-30 已补，见 `../document-image-refs/design.md`。
- 消息分享里的图片鉴权（既有缺口）。
- 公开图片链接 / 图片反向引用 UI。
- 灵阅 JS 相关改动。

## 十一、风险

| 风险 | 探针 / 兜底 |
|------|------------|
| WKWebView `loadHTMLString` 下自定义 scheme 子资源 | **已验**（2026-11-29，真 WKWebView：handler 命中、`naturalWidth=1`；CSP `img-src image:` 不拦） |
| `sandbox` 页面的 CSP 是否放行显式 origin 图 | **已验**（2026-11-29，真 WKWebView 加载带响应头 + meta 的分享页，图片请求到达服务端） |
| Web 的 blob iframe 里 `blob:` 图 | `blob:` 是标准 img-src 源；前端构建通过，真浏览器验收时确认 |
| 回填把错误 id 写进 refs | 只从 `source_html` 提取；`Prune` 会删掉图片不存在的 ref |
| 回滚后新页面图片不显示 | 发布前记录受影响页面数；必要时重新生成 |

---

## 后续变更

- **2026-11-30**：文档接入 `image_refs`（`ImageOwnerDocument`），文档保存时 `Sync`、硬删事务内解绑、`Prune` 补文档 owner 子句（回收站不算 owner 缺失）；删除清理里的 `source=doc` 豁免；新增 `cmd/document-image-refs` 回填（含回收站）。发布顺序 A → 回填 → B 见 `../document-image-refs/design.md`。影响文件：`server/internal/model/image_ref.go`、`server/internal/tool/document*.go`、`server/internal/service/{document,image_asset,image_ref}_repo.go`、`server/cmd/document-image-refs/main.go`。
- **2026-12-02**：`FitBytes` 加单飞（同一张图并发只解码一次）与全局解码并发上限 2；上传成功后异步预热 fit 缓存（`StartFitWarm`：1 worker + 有界队列，幂等、失败只记日志），打开灵阅/分享时直接命中。客户端（Mac/Web）上传前压缩长边 2048 → 1600，与服务端 `InlineMaxEdge` 对齐。影响文件：`server/internal/service/image_store.go`、`server/internal/app/init_infra.go`、`client/xHelper/xHelper/Shared/Services/ImageCompressor.swift`、`front-end/src/utils/image.js`。
