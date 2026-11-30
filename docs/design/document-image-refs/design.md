# 文档接入 image_refs（图片底座一期补课）

> 状态：设计定稿，待实现（2026-11-30）
> 前置：`docs/design/image-refs/design.md`（图片底座 + 灵阅接入，已提交于 `feat/image-refs`）
> 估算（开工）：8 面 / 2 缝（回收站→硬删时序、回填完整性）/ 1 次真机往返 / 2 个待拍决定 · ~4–7h
> 估算（定稿）：8 面 / 0 缝 / 1 次真机往返 / 0 个待拍决定 · ~3–5h

---

## 一、要解决什么

文档配图目前是 `source=doc` 永久豁免：`ImageAssetRepo.ListStaleReferenced` / `ListStaleOrphans`
两条清理查询都带着 `source <> 'doc'`。**删文档（含清空回收站）也不会回收图片**，磁盘只增不减。

上一轮给灵阅建了通用的「谁在用这张图」关系 `image_refs`（图片底座）。本轮把文档接进来：

- 文档保存后声明当前引用的图（`Sync`），正文删图后引用跟着消失；
- 硬删文档时解绑（回收站 7 天内保留，仍算「在用」）；
- 清理只认 `image_refs`，删掉 `source=doc` 豁免；
- 存量文档回填（含回收站里的）。

**行为变化只有一处**：文档图从「删了也永不回收」变成「硬删后按 15 天 TTL 回收」。
文档页、分享、PDF 的读路一律不变（图仍走 `/images/<file>` 公开 URL）。

---

## 二、拍板结论

| 决定 | 结论 | 理由 |
|---|---|---|
| 引用生命周期 | 软删（回收站）保留 pin，硬删解绑 | 回收站里的文档还能恢复，图不能被清 |
| `source=doc` 豁免 | 本轮删除 | 否则「删文档回收图」永远不生效 |
| 回填范围 | 全部文档，**含回收站** | 回收站文档仍可能恢复，图必须活着 |
| 发布顺序 | Release A（refs + 回填命令）→ 回填 → Release B（删豁免） | 反过来会出现「代码先删豁免、回填没跑，文档图被 TTL 清掉」的窗口 |
| 客户端/Web/分享/PDF | 一行不改 | 文档图从来就是公开 URL，不经过 `image:` 引用 |

---

## 三、改动面

### 3.1 常量与对账（`model/image_ref.go`、`service/image_ref_repo.go`）

```go
const ImageOwnerDocument = "document" // 文档（含回收站）
```

`ImageRefRepo.Prune` 目前只对 artifact owner 做「owner 没了」的对账（`image_ref_repo.go:103`）。
补一条文档子句，**故意不带 status 过滤**——回收站（`status=1`）的文档仍是 owner：

```go
res = r.db.WithContext(ctx).
    Where("owner_type = ? AND owner_id NOT IN (SELECT id FROM documents)", model.ImageOwnerDocument).
    Delete(&model.ImageRef{})
```

漏了这条，每一轮图片清理（默认 12h）都会把文档引用当幽灵引用删掉，图随即被 TTL 回收。

### 3.2 写入时 Sync（`tool/document_images.go`、`tool/document.go`）

现成解析器 `docImageRefRe` 已覆盖 `![](/images/<uuid>.<ext>)`。把它抽成可复用函数并返回 id：

```go
func DocumentImageIDs(content string) []string   // 去重、保序；只认图床路径
```

保存路径合并成一次 `syncDocumentImages(ctx, userID, docID, content)`：

1. 升级本人图片为 `public + source=doc + referenced`（分享/PDF 需要）。`PromoteToDoc` 改为
   **返回实际升级的 id**（`WHERE id IN ? AND user_id = ?` 先筛后更），登记引用只认这批图——
   避免正文里出现别人的图 id 时把对方图片 pin 死（对方删图会撞 409）。
2. `Sync(image_refs, owner=document, ownerID, ownedIDs)` 对齐集合；正文没图时传空集合清空。

调用点（只有 `document` 工具，REST 没有文档写入路径）：

- `createDocument`：`Create` 成功后调用；文档 id 刚生成；
- `updateDocument`：仅当 `updates["content"]` 存在（正文变了）时调用。

两件事都**不打断文档保存**：失败只 `log.Printf`。其中升级失败时**有意跳过 Sync**——
一次数据库抖动不该把已有 pin 清空，宁可这轮引用保持原样。文档正文已落库，图片这次没 pin 上
只会让图按 TTL 提前过期，不能反过来让用户丢文档。

构造函数增参：`NewDocumentTool(..., imageRepo, refs)`；同步改 `appinit/tools.go` 与
`tool/document_test.go` 的构造（测试额外 migrate `ImageRef`）。

### 3.3 硬删解绑（`service/document_repo.go`）

`purge` 已经 `Pluck("id")` 拿到整批 id，并在一个事务里删批注/分享/文档。
在同一个事务末尾加一句，保证「文档没了但引用还在」的窗口为零：

```go
if err := tx.Where("owner_type = ? AND owner_id IN ?", model.ImageOwnerDocument, ids).
    Delete(&model.ImageRef{}).Error; err != nil {
    return err
}
```

- `PurgeAll`（清空回收站）与 cron `PurgeExpired`（7 天过期）都走 `purge`，一处生效；
- `Delete`（软删）**不动**引用；`Restore` 无需处理（引用从未删）。

### 3.4 清理去掉豁免（`service/image_asset_repo.go`）

```diff
- Where("referenced = ? AND last_used_at < ? AND source <> ?", true, cutoff, model.ImageSourceDoc).
+ Where("referenced = ? AND last_used_at < ?", true, cutoff).
  Where("id NOT IN (SELECT image_id FROM image_refs)").
```

孤儿查询同理。`source=doc` 仍作为来源标记保留，只是不再参与豁免判断。
被文档 pin 住的图继续活着；硬删解绑后按 `last_used_at + 15 天` 回收。

### 3.5 存量回填（`cmd/document-image-refs/`）

照 `cmd/artifact-image-refs/main.go` 的形状：

- `DocumentRepo.ListContentAfter(ctx, afterID, limit)` —— 键集分页，`Select("id", "user_id", "content")`，
  **不过滤 status**（回收站也要），按 id 升序；
- 逐篇跑 `tool.DocumentImageIDs(content)` → `ImageAssetRepo.OwnedIDs(ids, userID)` 过滤掉
  别人的 / 不存在的图 → `ImageRefRepo.Sync(document, id, owned)`；与保存路径同一套所有权口径；
- `--dry-run` 默认、`--write` 才落库；写库前 `config.GuardProdWrite`；
- 扫描/含图篇数/引用数/跳过数四个计数，dry-run 与落库同一口径，便于先核对；
- 单篇失败 `log.Printf` 点名 + `skipped++` 继续，不中断整轮（对齐 `artifact-image-refs`）。

只写 `image_refs`，不碰正文、不升级图片（`source=doc` 在历史写入时已升级）。
解析失败的正文（历史脏数据）跳过并点名，不影响其它文档。

---

## 四、行为变化与不做

| 场景 | 现在 | 本轮之后 |
|---|---|---|
| 文档在回收站 | 图永久保留 | 图继续 pin（行为不变） |
| 清空回收站 / 7 天过期 | 图永久保留 | 解绑 → 15 天 TTL 后回收 |
| 正文删掉某张图 | 图永久保留 | `Sync` 解绑 → 15 天后回收 |
| 手动删被文档引用的图 | 400/409 拒绝 | 不变（`HasRef` 已生效） |
| 分享页 / PDF / 客户端显示 | 公开 URL | 完全不变 |

不做：客户端/Web 改动、灵阅老页面迁移（已定零迁移）、消息分享图片鉴权、服务端图表兜底。

---

## 五、验收

单测（sqlite，新增/更新）：

1. `document` 工具 create 带图 → `image_refs` 有 `(document, docID, imageID)`；
2. update 换图/删图 → 集合对齐（旧引用消失、新引用出现）；
3. 软删文档 → 引用仍在；`restore` 后仍对；
4. `PurgeAll` / `PurgeExpired` → 引用解绑；
5. `Prune`：文档不存在清、回收站文档保留；artifact 行为不回归；
6. 清理：`source=doc` 不再豁免，但被 refs pin 住的图能活；解绑后按 TTL 删；
7. `DocumentImageIDs`：去重保序、只认图床路径、外链忽略。

dev 端到端（`make dev-full` + dev MySQL）：

1. 建一篇带图文档 → 查 `image_refs` 有记录；
2. 软删 → 记录仍在；恢复 → 正文/图正常；
3. 再次软删 → `DELETE /api/documents/trash` → 记录消失；
4. 回填命令 dry-run 计数与 `--write` 后行数一致；
5. 真机打开文档页确认图仍显示（1 次往返）。

---

## 六、发布顺序（硬约束）

本分支提交时拆两笔，部署按 A → 回填 → B：

| 提交 | 内容 |
|---|---|
| Release A | `ImageOwnerDocument` + Prune 文档子句 + 保存时 Sync + `OwnedIDs` + 回填命令/分页（**不含** purge 解绑、**不含**删豁免） |
| 回填 | dev dry-run → `--write`；prod 写库需明确同意 |
| Release B | `DocumentRepo.purge` 解绑 + 清理去掉 `source=doc` 豁免 + 对应测试 |

回填与 Release B 之间隔多久都安全：豁免还在，不会误删；refs 已就位，Release B 一上就生效。

**如果只想部署一次**（少一次重启），按下面的顺序，不可反过来：

1. 用新构建里的回填命令对 prod 跑 dry-run → `--write`。此时线上仍是旧服务：旧 `Prune`
   只对账 artifact owner，不会删文档 refs；清理也还豁免 `source=doc`，回填无副作用。
2. 部署新服务（含 Release B）。
3. **再跑一次回填**，补上第 1 步到部署之间新建的文档（命令幂等）。

反过来（先部署、后回填）会出现窗口：新服务已不豁免，存量文档还没登记，首轮清理就可能把图删掉。

部署前顺手确认 `documents.id` 与 `image_refs.owner_id` 的 collation 一致（dev 已一致）。
不一致时 Prune 的文档子句会报 `Illegal mix of collations` 并只记日志——结果是多留引用、不会误删，
清理主链路（`image_assets` ↔ `image_refs` 已由 `alignImageRefsCollation` 对齐）不受影响。

---

## 后续变更

（暂无）
