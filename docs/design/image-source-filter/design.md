# 图片库来源筛选（全部 / AI 生成 / 上传）

日期：2026-12-08 · 分支：`feat/image-thumb-upload`

## 背景

图片库把「用户在对话里发的图」和「`image_gen` 生成的图」混在一条时间线里，
图一多就找不到某一类。需要按来源做三桶筛选：**全部 / AI 生成 / 上传**。

## 定稿方案

内容区一条筛选胶囊（方案 A），顶栏胶囊保持「刷新 / 多选 / 上传」三个动作不变。

理由：筛选是持续状态，不是动作。塞进顶栏会遇到三个问题——状态不可见、窄窗被
`autoOverflow` 收进 `⋯` 后状态消失、`TopBarButton` 不支持 Menu。

- 胶囊：`全部` / `AI 生成` / `上传`，单选；
- 选中态**实心**：`appAccent` 底 + `chatBackground` 反色文字，未选中为细描边；
- 筛选条常驻，空态也在；空态给「显示全部」按钮（`PageContainer` 新增可选空态动作）；
- 不显示数量：分桶计数需要额外查询，不为它加请求；
- 状态跟面板生命周期走（切换标签页保留，重启重置），不落 `@AppStorage`。

示意图：`mockup.html`（实心为默认，`?theme=dark`、`?filter=generated` 等预设可直接看）。

## 服务端

`GET /api/images` 增加 `source` 查询参数：

| 值 | 语义 |
|---|---|
| 空 | 不过滤（全部） |
| `generated` | `source = 'generated'` |
| `uploaded` | `source <> 'generated'`（聊天 / 文档 / 本地 / 网页 / 图片页上传） |
| 其它 | `400`，不静默当全部 |

分页与 `total` 跟着过滤条件走。实现：`ImageAssetRepo.ListByUser` 增加 `source` 入参，
控制器校验后透传；`tool/image.go` 的 `list_images` 传空串保持原行为。

**必须在服务端过滤**：列表分页 50，客户端只筛已加载页会漏掉未加载的图。

## 客户端

- `APIClient.listImages` 增加可选 `source`；
- `ImageViewModel` 增加 `filter: ImageSourceFilter`，`setFilter` 清空列表 / 暂存新图、
  退多选，再按新来源重拉第一页；
- `load / loadMore / refreshNewest` 都带当前 `source`；
- 加 `generation` 守卫：切换筛选后在途请求回包对不上就丢弃，避免旧来源的图混进新列表；
- `ImageListView` 在 `PageContainer` 上方放筛选条；空态文案按桶变化：
  - 全部：暂无图片。上传的图片，以及在对话中发送的图片，都会显示在这里。
  - AI 生成：没有 AI 生成的图片。
  - 上传：还没有上传的图片。
- `PageContainer` 增加可选的 `emptyActionTitle` / `onEmptyAction`（仅图片页传），
  空态显示「显示全部」。

## 不做

- 顶栏胶囊里放筛选（理由见上）；
- 分桶数量角标（需额外查询）；
- 跨启动记忆筛选状态（有需要再上 `@AppStorage`）。

## 验证

- 后端：`TestImageAssetRepo_Queries` 覆盖 generated / uploaded 分支；
  `TestImageList_SourceFilter` 覆盖默认 / generated / uploaded / 非法值 400；
- UI 门：`tests/test_images.py::test_images_source_filter` 上传两张图，把其中一张的
  `source` 改成 `generated`（测试 SQLite 例外，与补 `description` 同源），断言切换三桶后
  只剩对应来源的卡；删掉生成图后切「AI 生成」，断言空态文案 +「显示全部」回到全部。
  图片用例绿跑：`20261208-173327`（含空态）；
  完整 `--ship`：`20261208-170308`（图片用例全绿；3 条焦点/前台类用例失败——`deep_03`、
  `native_05`、`native_07`，单独重跑同样失败，与本次改动无关）。

## AGENTS.md 影响

无新增包 / 路由 / 配置 / 工具；API 参数变化归入图片模块，release 收口时无需改 AGENTS.md。
