# 图片生成（Seedream 5.0 Flash）

估算（开工）：6 面 / 4 缝（2 条需先建探针）/ 1 次真机往返 / 1 个待拍决定 · ~4–8h
估算（定稿）：6 面 / 4 缝（2 需探针）/ 1 次真机往返 / 0 个待拍决定 · ~3–5h
估算（图生图增补）：5 面 / 3 缝（1 条需探针）/ 1 次本地真机往返 / 1 个待拍决定 · ~4–6h

> 本文是方案定稿。交互稿：`docs/design/image-generation/mockup.html`（单张 / 三张、折叠 / 展开、生成中 / 成功 / 失败、灯箱）。
> 方案速览：`.opencode/html/image-generation/summary.html`（不进 git）。

## 一、要解决什么

用户描述一个画面，Agent 把描述整理成生图 prompt 并调用方舟 Seedream 5.0 Flash 生成 JPEG，以现有聊天产物卡片展示，用户可以点开看大图、下载。

**信息够就直接生成**，不设强制确认闸门。只在关键参数缺失时补问一句，最关键的是**画面宽高比**；用户明确说「随便 / 你定 / 直接生成」就用默认 `4:3`。图内文字不主动问，只有用户主动要求图里带文字时才请他给准确文案。

用途是广告示意图 / 草图，不追求高精度；约 20 张/月。

## 二、不做什么

- 不做 4K（Seedream 5.0 Flash 最高 2K）、局部编辑 / 图层拆分 / 透明背景 / 坐标框选；图生图只做「整图参考 + prompt」。
- 不做异步任务系统：阻塞式工具调用 + 超时；SSE 心跳维持长连接。
- 不做图片分享（生成图保持 `private`）。
- 不做图片成本记账（按张计费，现有 `LlmCostDetail` 只按 token）；用每日张数上限兜底。
- 不做「换一版」按钮：失败卡只显示原因，用户直接再说一句即可。
- 不改只读的 `image` 工具（它继续只管用户上传的图片）。
- v1 只实现方舟一个 provider；保留最薄的 Go 接口隔离，不做 provider 选择 UI、capabilities 矩阵、客户端生图通道或本地模型方案。以后真接别的模型再加 case。

## 三、结论先行

| 项 | 决定 |
|---|---|
| Provider | 火山方舟 `doubao-seedream-5-0-flash-260915` |
| 接口 | `POST /api/v3/images/generations`，同步 |
| 单张成本 | ¥0.12 / 张（1K）；2K 单价更高，以方舟价目表为准，代码不硬编码 |
| 工具 | 独立 `image_gen`，两个函数：`generate_image`（文生图）/ `edit_image`（图生图）；仅配置开启时注册；plan 模式拦截 |
| 图生图 | 1–10 张用户已有图片 + prompt；参考图只传 id（先调 `image` 工具拿），服务端读本地文件转 base64 data URI |
| 比例 | 文生图必填：`1:1` / `4:3` / `3:4` / `16:9` / `9:16`（官方 5 种）；图生图可选，不传保持参考图比例 |
| 分辨率 | 可选 `1K`（默认）/ `2K`；只有用户明确说高清、打印、大图时才用 2K |
| 尺寸 | 文生图 ratio × resolution 映射到显式像素；图生图不传 ratio 时传档位 `1K`/`2K`（见 6.2） |
| 输出 | JPEG，`response_format=url`，服务端立即下载后落图床 |
| 落库 | `ImageAsset`，`source=generated`、`visibility=private`、15 天 TTL |
| 展示 | 复用聊天产物卡：Web `220×96`（不动）、Swift 固定 `240×96`（单张/多张一致），左栏 `sidebar_images` 插画；多张走现有 `＋N` 卡片条 |
| 数据 | assistant 消息新增 `image_cards_json`，读取时批量展开成 `image_cards` |
| 实时 | `tool_call` 占位 → `image_card` 逐张更新 → `tool_result` 确认 → `done` 权威收尾 |

## 四、用户流程与确认策略

1. 用户说「帮我画一张夏天冷萃咖啡的广告示意图」。
2. Agent 判断意图明确 → 按合理默认（1K、4:3、无水印）直接调 `image_gen.generate_image`，不再为了确认而停下。
3. 信息不足时**只补最关键的一项：宽高比**。例如「横图 4:3 还是方图 1:1？」；用户说「随便 / 你定 / 直接生成」就用 4:3。风格、配色、光线由 Agent 自己定，不追问。
4. **图内文字不主动问**。只有用户主动要求图里带文字时，才请他给准确文案，并尽量少字。
5. 用户说「大图 / 高清」但没给档位 → 确认一次「2K？」；否则默认 1K，不问。
6. 客户端先出现一张骨架卡：`正在生成图片… / 模型正在出图… / 1K · 4:3 / 停止`。
7. 生成成功后卡片标题翻到生成时的提示词（如「雪夜山谷里的小木屋，暖黄灯光」；老图没有 prompt 时退回 `图片已生成`），正文 `1K · 4:3 · 1152×864`，底部 `JPEG` + 下载；卡内不预览实际图，点卡看大图。
8. 用户点卡开灯箱；点下载保存原图。想重画一张就说，Agent 直接按新描述再调 `generate_image`；想基于这张改（换风格 / 换背景 / 加删元素）就调 `edit_image`，默认沿用原图比例。
9. 用户发一张图说「改成水墨风」→ Agent 先调 `image.list_images(scope=turn)` 拿本轮附件 id，再调 `image_gen.edit_image`；多张图按 id 顺序对应 prompt 里的图1/图2。改刚生成的图同理，id 从上一轮工具结果的 `image_cards` 里取。

**确认不是必经步骤**：工具描述写成「信息够就直接出图，不要为了确认而确认；信息不够才问一句」，但不做成服务端两次调用的机械闸门。编辑已有图时沿用原比例，除非用户要求改。

## 五、配置

新增顶层 `image_gen`：

```yaml
image_gen:
  enabled: false                         # 默认关；local/dev 打开，prod 显式打开才生效
  provider: ark                          # v1 只有 ark
  api_key: ${IMAGE_GEN_API_KEY}          # 空则回退 embedding.api_key（同一个 Ark 账号）
  base_url: https://ark.cn-beijing.volces.com/api/v3
  model: doubao-seedream-5-0-flash-260915
  default_resolution: "1K"
  timeout_seconds: 180                   # 单次生成 + 下载的总超时
  daily_limit: 20                        # 每日张数上限，<0 不限制；防失控，不做月度账
  watermark: false                       # 内部示意图默认不加；对外发布自行确认 AI 生成标识要求
```

- `enabled=true` 但 key 为空：**跳过注册并打日志**，不让本地 app 起不来。
- 配置叠加沿用现有 `config.yaml → config.<APP_ENV>.yaml`；base 保持 `enabled: false`，`local/dev` 打开；prod 由用户在 `config.prod.yaml` 显式打开（2026-12-05 已开，避免 base 误开）。
- `.env` 里已有 `EMBEDDING_API_KEY` 时可直接回退，不需要再加一份 key。

## 六、服务端

### 6.1 薄 Provider 层

新增 `server/internal/imagegen/`，只放最小接口和 Ark 实现：

```go
package imagegen

type Request struct {
    Prompt     string
    Ratio      string   // "4:3"；图生图传空 = 保持参考图比例（size 用分辨率档位）
    Resolution string   // "1K" | "2K"
    Images     []string // 参考图 base64 data URI / 公网 URL；空 = 文生图
}

type Output struct {
    Data          []byte
    Mime          string
    Width, Height int
}

type Provider interface {
    Name() string
    Generate(ctx context.Context, req Request) (Output, error)
}
```

- `ark.go` 关住方舟的一切：HTTP、尺寸映射、URL 下载、错误翻译。工具层和卡片层不知道厂商。
- 错误用哨兵值区分：`ErrAuth` / `ErrRateLimit` / `ErrBlocked` / `ErrBadImage` / `ErrTimeout` / `ErrDownload`；工具翻译成人话。
- 参考图上限常量放在 provider 层（方舟契约）：`MaxReferenceImages=10`、`MaxReferenceBytes=30MB`；工具层负责更严格的总量兜底。
- 测试用假 Provider；`factory.go` 目前只有 `provider: ark` 一个 case，未知 provider 启动时报错或跳过注册。

### 6.2 `image_gen` 工具

新增 `server/internal/tool/image_gen.go`：

```go
type ImageGenTool struct {
    provider imagegen.Provider
    store    *service.ImageStore
    quota    ImageQuota // 与 web 工具同款最小依赖：service.SearchUsageRepo
    daily    int
    timeout  time.Duration
    defaultResolution string
}
```

函数：`generate_image`（文生图）与 `edit_image`（图生图）。两者参数完全独立：`generate_image` 没有 `image_ids`，`edit_image` 的 `image_ids` 必填；底层共用 Provider、额度、图床和卡片。

**generate_image**

| 参数 | 类型 | 说明 |
|---|---|---|
| `prompt` | string, required | 完整生图 prompt，≤1200 字；缺失细节由模型补合理默认 |
| `ratio` | enum, required | `1:1` / `4:3` / `3:4` / `16:9` / `9:16` |
| `resolution` | enum, optional | `1K`（默认）/ `2K`；只有用户明确要高分辨率才用 2K |

**edit_image**

| 参数 | 类型 | 说明 |
|---|---|---|
| `prompt` | string, required | 改图指令，≤1200 字；写清「改什么 / 保留什么」（如「只把衣服换成红色，保留姿势和背景」） |
| `image_ids` | string[], required | 1–10 张参考图 id（来自 `image` 工具的 `id` 字段）；顺序对应 prompt 里的图1/图2 |
| `ratio` | enum, optional | 不传保持参考图比例；只有用户要求换画幅（如改成 16:9）才传 |
| `resolution` | enum, optional | 同 `generate_image` |

**参考图加载（`edit_image`）**

1. 一次 `GetByIDsAndUser` 批量取记录（owner 校验；缺失/删掉的图直接报「参考图不存在或已被清理」）。
2. 逐张 `ImageStore.FitBytesForAsset`：最长边 1600 / q85、PNG 透明保留、EXIF 方向烘焙；GIF/WebP 原样返回。**记录已在循环外取好，循环里不查 DB。**
3. 单张 ≤30MB、总计 ≤30MB（压缩后）；超限/读取失败在扣额度之前返回人话。
4. 拼成 `data:<mime>;base64,...`，按 `image_ids` 顺序传给 Provider；私有图不暴露公网 URL。

比例 × 分辨率映射（文生图必用；图生图显式传 ratio 时也用；均在方舟总像素区间内）：

| ratio | 1K | 2K |
|---|---|---|
| 1:1 | 1024×1024 | 2048×2048 |
| 4:3 | 1152×864 | 2368×1776 |
| 3:4 | 864×1152 | 1776×2368 |
| 16:9 | 1424×800 | 2816×1584 |
| 9:16 | 800×1424 | 1584×2816 |

执行顺序（两个函数共用 `run`）：

1. 各自的参数校验：`generate_image` 的 ratio 必填；`edit_image` 的 image_ids 必填、ratio 可选；`edit_image` 先完成参考图加载。非法值不静默兜底。
2. `quota.TryUse(ctx, "image_gen", daily, 明日零点, 0)`；失败返回「今日生图额度已用完」。
3. `context.WithTimeout(ec.Ctx, timeout)` → provider 生成 + 下载。`size` 规则：有 ratio 用像素表；`edit_image` 不传 ratio 用 `1K` / `2K` 档位（方舟官方图生图写法）。
4. 校验 MIME / 大小，`ImageStore.Upload(ctx, userID, generated, private, data)`。
5. 用返回的宽高；`repo.MarkReferenced([id], userID)`（否则孤儿图 3 天就被清）。
6. 组装 `ImageCard`（ratio 为空时不显示比例，只显示分辨率 + 像素尺寸），通过 `ec.Events` 非阻塞发一条 `image_card` 事件（逐张进度）。
7. 返回 `{"image_cards":[card]}`。

工具描述要点：

- 用户明确要「画出来」时直接调用 `generate_image`；意图明确就不要为了确认而停下。
- 关键信息不足时**只问宽高比**；用户说「随便 / 你定」就用 4:3；横图默认 4:3，宽屏/电影感才 16:9。风格自己定，不追问。
- 不主动问图内文字；只有用户主动要求图里带文字时才请他给准确文案。
- 默认 1K；只有用户明确说高清、打印、大图时才用 2K，并在调用前提醒一句。
- 用户主动要求先看 prompt 时，先展示再调用。
- 只用于「画出来 / 改图」的请求，不用于解释 / 搜索 / 找已有图片。
- 一张图一次调用；要多张就并发多次。
- 修改 / 重生成直接按新描述再调用，不需要二次确认。
- `edit_image` 只在用户明确要求改图 / 参考 / 融合时调用；先调 `image` 工具拿 id（本轮附件用 `list_images scope=turn`），只传 id，不传 markdown/URL。
- 多张参考图按 `image_ids` 顺序对应 prompt 里的图1/图2；不传 ratio 保持参考图比例。

`ReadOnlyFuncs` 返回 nil（全部可写）→ plan 模式自动拦截。`Catalog()` 提供短描述与 `generate_image` / `edit_image` 两个函数。仅在 `image_gen.enabled` 且 key 可用时注册。

### 6.3 图床与保留

- 新增 `model.ImageSourceGenerated = "generated"`。
- `ImageStore.Upload` 复用现有去重 / 魔数校验 / 落盘；生成的图同样支持 SHA 去重。
- 生成图不走识图：`describeAsync` 对 `source=generated` 直接跳过，改由 `UploadGenerated` 把 prompt 写进 `Description`（按 500 字截断）并建向量索引；图片库摘要与 `image` 工具的 `description` 都取这条。去重命中非生成图时保留原描述。
- 15 天 TTL 沿用 `storage.image_ttl_days`；工具成功后立即 `MarkReferenced`，走「被引用」保留期。
- 下载是唯一长期保留方式；卡片在 15 天后显示「图片已清理」占位。
- 参考图不复制、不改 visibility：`edit_image` 用 `FitBytesForAsset` 读压缩副本（1600/q85），转 base64 放进请求体。私有图不会因为图生图变成公网可访问。
- `FitBytesForAsset` 跳过 owner 查询，**调用方必须先做 owner 校验**（工具用一次批量 `GetByIDsAndUser`）；这样 10 张参考图不会在循环里查 10 次库。

### 6.4 消息字段与读取

新增 `server/internal/model/image_card.go`：

```go
type ImageCardRef struct {
    ID         string `json:"id"`
    Width      int    `json:"width,omitempty"`
    Height     int    `json:"height,omitempty"`
    Ratio      string `json:"ratio,omitempty"`
    Resolution string `json:"resolution,omitempty"`
}

type ImageCard struct {
    ID         string `json:"id"`
    URL        string `json:"url"`       // /api/images/<id>/file
    Mime       string `json:"mime"`
    Bytes      int64  `json:"bytes"`
    Width      int    `json:"width,omitempty"`
    Height     int    `json:"height,omitempty"`
    Ratio      string `json:"ratio,omitempty"`
    Resolution string `json:"resolution,omitempty"`
    Available  bool   `json:"available"` // false = 记录/文件已被清理
}
```

`model.Message` 新增：

```go
ImageCardsJSON *string     `gorm:"type:mediumtext;column:image_cards_json" json:"image_cards_json,omitempty"`
ImageCards     []ImageCard `gorm:"-" json:"image_cards,omitempty"`
```

- 只存 `ImageCardRef`（id + 宽高 + 比例 + 分辨率）；URL / MIME / 大小读时展开。
- `MessageRepo.SetImageCardsJSON` 与 `SetArtifactsJSON` 同款，只写 assistant 消息。
- `conversations.go` 新增 `attachImageCards`：解析 JSON → 一次 `GetByIDsAndUser` → 按 ref 顺序组装；缺失的记录回 `available=false`，前端显示「图片已清理」。
- 所有消息列表出口（`getMessages`、`getMessagesCursor` = `messages-v2`）在 `attachArtifacts` 旁边调用。
- `cleanMessages` 的「content 为空就丢 assistant」要放行 `image_cards_json` 非空的消息，否则纯工具轮会把卡片丢掉。

### 6.5 SSE 时序

| 时机 | 事件 | 载荷 |
|---|---|---|
| 工具开始前（现有） | `tool_call` | 含 `id` / `tool` / `function` / `args` |
| 每张图落盘后 | **`image_card`**（新增） | `{"tool_call_id":"...","image_card":{...}}` |
| 整批工具结束后（现有） | `tool_result` | `data.image_cards: [ImageCard]` |
| 本轮结束（现有） | `done` | `image_cards: [ImageCard]` |

- `image_card` 由工具在 `Execute` 返回前通过 `ec.Events` 非阻塞发送；controller 的转发白名单加 `"image_card"`。它只用于展示，不进 LLM 上下文、不落库。
- 一批多张图时，每张落盘就更新自己的卡，不必等最慢的那张。
- `tool_result` 照常落 tool 消息；`done` 里的 `image_cards` 是权威列表（只含成功图）。
- 客户端失败 / 停止时本地把占位卡标成失败；重载后失败卡不保留（assistant 正文会说明原因）。

### 6.6 本轮收集与落库

- `reactState` 新增 `imageCards []model.ImageCard`。
- `imageCardsFromResults` 只认 `image_gen` 的 `generate_image` / `edit_image` 且 `Success`，从 `data.image_cards` 解析；按 id 合并、保持首次出现顺序。
- 每轮工具结果返回后合并进 state（与 `artifactRefs` 同位置）。
- `Run` 结束时用 `context.WithoutCancel(ctx)` 把 compact refs 写进 `state.lastAssistantMsgID` 的 `image_cards_json`；用户点停止 / 断线不丢卡。
- `emitDone` 增加 `image_cards` 参数，正常结束与 max iterations 收尾都传 `state.imageCards`。

## 七、Web 前端

### 7.1 卡片

- 把 `ArtifactCards.vue` 里的「收起只露第一张 + ＋N + 展开横滑 + 8 秒自动收起」抽成通用 `ChatCardStrip.vue`（items + 卡片插槽），`ArtifactCards` 与新的 `ImageCards` 共用，避免复制折叠逻辑。
- 卡片规格与 mockup 一致：`220×96`，圆角 11，左侧 `64×64` 缩略图（`AuthImage`，走 `/api/images/<id>/file`），右侧标题 / 副标题 / 页脚。
- 状态：
  - `generating`：骨架 + spinner，标题「正在生成图片…」，副标题「模型正在出图…」，页脚 `1K · 4:3`（图生图未传 ratio 时只有 `1K`，空值要过滤，不留 `1K · ` 尾巴）+ 停止。
  - `ready`：缩略图，标题「图片已生成」，副标题 `1K · 4:3 · 1152×864`（ratio 为空时省掉比例），页脚 `JPEG` + 下载；整卡点击开灯箱。
  - `error`：`!`，标题「这次没有生成成功」，副标题为原因，页脚「请求已结束」。
  - `unavailable`：缩略图占位 + 「图片已清理」。
- 多张：沿用 `＋N`；展开后横滑，8 秒自动收起。
- 灯箱复用 `ImageLightbox`，sources 为 ready 卡片的 URL 数组，点哪张从哪张开始。
- 下载：`api.blob('/api/images/<id>/file')` 取原图，`<a download="generated-<id>.jpg">` 保存；失败提示一句。
- 停止：卡片发事件到 `ChatView`，调用现有 `/api/chat/stop` 流程；生成中的占位卡标失败。

### 7.2 SSE 接入

- `chat.streamingMessage` 初始化增加 `imageCards: []`。
- `tool_call`：若 `tool=image_gen && function=generate_image|edit_image`，按 `args.ratio` 插一张占位卡（id `pending:<tool_call_id>`，`resolution` 取 `args.resolution || '1K'`；`ratio` 允许为空）。
- `image_card`：按 `tool_call_id` 找到占位卡并原地替换；没有占位就追加。按图片 id 去重。
- `tool_result`：把该 `tool_call_id` 的占位卡替换成 `data.image_cards`；失败则标 error（`tr.error`）。
- `done`：用 `d.image_cards` 覆盖 ready 卡；保留本地 error 卡（否则失败卡一闪就没）。
- `error` / 停止 / 断流：把仍在 generating 的卡标成失败。
- 历史消息：`MessageBubble` 读 `message.image_cards`（同时兼容 `imageCards`），渲染在 `ArtifactCards` 旁边。

## 八、Swift 客户端

### 8.1 模型与渲染

- 新增 `ImageCard`（Shared/Models）：字段与后端一致；`Message` 加 `var imageCards: [ImageCard]?`，CodingKeys `image_cards`。必须 Optional，服务端 `omitempty` 会省掉空数组。
- 展示态另包一层（`status: generating/ready/error/unavailable`），不把 UI 状态写进服务端模型。
- `ChatCard` 枚举加 `.image(ImageCard)`，去重键 `img:<id>`；`lastCardOwner` / `displayRows` 收集 `msg.imageCards`，沿用「同一张只留最新」。
- 卡片：`ImageRefCard` 拆成「下载/分享壳 + 纯展示 `ImageRefCardView`」。纯展示层与文档/灵阅卡共用 `ChatRefCard` 分栏外壳：左栏 `sidebar_images` 插画（80 宽，淡染带渐隐、无分隔线），**不铺实际缩略图**；右栏标题 ready 时用生成时的提示词（2 行截断，老图无 prompt 退回「图片已生成」，生成中 / 失败 / 已清理显示状态）13 + 正文（尺寸比例）11 + 底部格式/下载。固定 240×96（单张与多张同尺寸，2026-12-09 起）。点卡开灯箱看大图。
- 单张与多张都进 `cardSlotRow`：单张直接渲染 `ImageRefCard`；多张走 `ArtifactCardStrip`（已有折叠 / 8 秒自动收起）。
- 点卡复用 `LightboxCenter` + `ImageGalleryPreviewView(source: .remote(ids, baseURL, token))`。
- 下载：`APIClient.fetchImageData(id:)` 取原图；macOS 用 `NSSavePanel`，iOS 用 `UIActivityViewController`（沿用 Mermaid 保存的写法）。

### 8.2 SSE 接入

- `SSEEventType` 增加 `imageCard` 分支 + 解析函数。
- `toolCall`：`image_gen.generate_image` / `image_gen.edit_image` 追加占位卡到 `__streaming__` 消息。
- `imageCard`：按 `tool_call_id` 原地替换 / 追加；按图片 id 去重。
- `toolResult`：用 `data.image_cards` 替换占位；失败标 error。
- `done`：用 `done.image_cards` 覆盖 ready 卡，保留本地 error 卡。
- `finishStreaming`（停止 / error）：把 generating 卡标失败。
- 历史加载：`Message` 解码 `image_cards`，走同一套 `ChatCard` 归组。

## 九、多图与并发

- Seedream 5.0 Flash 单次一张；「三张」= 模型发起 3 个 `generate_image` 调用，编排层并发执行。
- 图生图同理：一次只出一张，参考图 1–10 张；多张参考图仍只算一次调用 / 一张额度。
- 每张图各自 `tool_call` → 占位卡；各自 `image_card` → 原地替换；`tool_result` 整批返回后再确认一次；`done` 最终收口。
- 卡片顺序按 tool call 顺序；第一张慢时它继续显示骨架，已完成的图在自己的位置出现（折叠态仍只露第一张，这是现有卡片条行为；展开即可看到全部）。
- 去重键：图片 id。占位卡 id 用 `pending:<tool_call_id>`，结果到达即消失。

## 十、错误、超时与停止

| 情况 | 表现 |
|---|---|
| 模型未开通 / key 错 | 卡失败：「生图服务鉴权失败或模型未开通」 |
| prompt 被拦截 | 卡失败：「可能被平台拦截，换个描述再试」 |
| 参考图不合格（400） | 卡失败：「参考图不符合要求（格式/尺寸/大小），换一张再试」 |
| 参考图丢失 / 不是自己的 | 卡失败：「参考图不存在或已被清理」/「参考图读取失败，请重新发送图片」 |
| 180s 超时 | 卡失败：「生成超时」 |
| 下载失败 | 卡失败：「结果下载失败」 |
| 额度用完 | 卡失败：「今日生图额度已用完」 |
| 用户点停止 | 取消 runCtx → Ark 请求中止；卡标「已停止」；本轮 done 后清掉占位 |
| 客户端断线 | 服务端继续跑；重连用 `image_card` / `tool_result` / `done` 补齐 |

所有错误在服务端 `log.Printf` 一次；工具返回给模型的 `Error` 用人话，不把上游 JSON 直接塞给用户。

## 十一、测试清单

### 后端

- `make ci` 全绿（build / vet / 覆盖率）。
- 单测：
  - 比例/分辨率映射（5×2 → 像素尺寸；非法值报错）。
  - 成功路径：假 provider + 临时 ImageStore → 落库、source/visibility 正确、MarkReferenced、返回 card。
  - 图生图成功：单张 / 多张参考图 → data URI 前缀与顺序、ratio 空保持原比例、卡片 ratio 为空。
  - 参数隔离：`generate_image` 传 `image_ids` 被 unknown field 拒；`edit_image` 缺 `image_ids` 报错。
  - 参考图校验：他人图 / 不存在 / 文件丢失 / 超 10 张 / 非法 ratio → provider 不调用、额度不消耗。
  - Ark payload：`image` 单张字符串 / 多张数组、不传 ratio 时 `size` 用档位、带参考图的 400 映射 `ErrBadImage`。
  - Ark 错误映射（401/403/429/超时/下载失败）。
  - 额度失败不调用 provider。
  - `imageCardsFromResults` 只认成功结果、按 id 去重、保持顺序。
  - `emitDone` 输出含 `image_cards`。
  - `attachImageCards`：正常展开、缺记录回 unavailable、顺序不变。
  - `cleanMessages`：content 为空但有 image_cards 的 assistant 不被丢。
- 真机探针（各 1 次，约 ¥0.12/张，默认跳过）：文生图 1K 4:3 确认模型开通/尺寸/耗时/下载；图生图 512×384 参考图 + 1K 档位确认单图参考可用、比例是否保持。探针图可保留或删除，不动 prod 库。

### Web

- `vite build` 通过。
- headless 截图：生成中 / 成功 / 失败 / 三张折叠 / 三张展开 / 暗色 / 灯箱。
- 真机：
  - 用户明确要图时直接生成；若 Agent 先问了比例，用户说「随便」也能按 4:3 生成。
  - 刷新 / 切会话再回来，卡片还在（`image_cards` 展开）。
  - 生成中点停止，卡片标失败，不残留 spinner。
  - 同轮三张：骨架各自更新，折叠 / 展开 / 8 秒自动收起正常。
  - 失败一次：卡片显示原因，不出现空卡。

### Swift

- `swift test`（纯逻辑：ImageCard 解码、占位/结果合并、去重）。
- macOS / iOS `swiftc -typecheck` 0 error（带项目真实设置）。
- 用户在 Xcode 构建后真机：
  - 流式生成中骨架卡；成功后缩略图；点开灯箱左右切。
  - 下载保存原图（macOS 面板 / iOS 分享）。
  - 重载历史卡片还在；15 天后过期显示「图片已清理」。
  - 三张卡片条折叠 / 展开 / 自动收起。

### macOS UI 回归

- 原 `run_uitest.sh --ship` 的 `test_journey_04_image_edit_card`（同一轮 `generate_image` → `edit_image`，断言两张卡落库、`tool_calls_json` 含两个函数、edit 的 `image_ids` 是第一张卡 id、假方舟日志第二次请求带 `image`）已删除（2026-12-22 Tier B 精简）；`edit_image` 的工具契约/参考图请求由 `server/internal/tool/image_gen_test.go` 覆盖，UI 剩余生图卡片旅程为 `test_journey_03_image_gen_card`（零成本，不调真实 Ark）。

## 十二、涉及文件

服务端（新增）：

- `server/internal/imagegen/provider.go`（接口 + 哨兵错误）
- `server/internal/imagegen/ark.go` + 测试
- `server/internal/imagegen/factory.go`（v1 只有 ark case）
- `server/internal/tool/image_gen.go` + 测试
- `server/internal/model/image_card.go`

服务端（修改）：

- `server/internal/config/config.go`（`ImageGenConfig` + 默认值 + 叠加）
- `server/conf/config.yaml` / `config.dev.yaml` / `config.local.yaml` / `config.prod.yaml`
- `server/internal/model/image_asset.go`（`ImageSourceGenerated`）
- `server/internal/model/message.go`（`image_cards_json` / `image_cards`）
- `server/internal/service/image_store.go`（生成图用 prompt 当描述；`FitBytesForAsset` 支持批量参考图不查 N+1）
- `server/internal/tool/image.go`（描述补「改图把 id 传给 edit_image」）
- `server/internal/service/message_repo.go`（`SetImageCardsJSON`）
- `server/internal/agent/orchestrator.go`（收集 / 落库 / done）
- `server/internal/controller/chat.go`（`image_card` 转发白名单）
- `server/internal/controller/conversations.go`（`attachImageCards` + 所有消息出口）
- `server/internal/controller/router.go`（给消息接口传 ImageAssetRepo）
- `server/internal/appinit/tools.go`（按配置构造 provider 并注册）

Web（新增 / 修改）：

- `front-end/src/components/chat/ChatCardStrip.vue`（抽出的通用条）
- `front-end/src/components/chat/ImageCards.vue`（图片卡；生成中脚注过滤空 ratio）
- `front-end/src/components/chat/ArtifactCards.vue`（改用通用条）
- `front-end/src/components/MessageBubble.vue`
- `front-end/src/composables/useChatSSE.js`（占位卡条件含 `edit_image`）
- `front-end/src/views/ChatView.vue`（停止事件）

Swift（新增 / 修改）：

- `client/xHelper/xHelper/Shared/Models/ImageCard.swift`
- `client/xHelper/xHelper/Shared/Models/Message.swift`
- `client/xHelper/xHelper/Shared/Views/ImageRefCard.swift`
- `client/xHelper/xHelper/Shared/Views/MessageListView.swift`
- `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift`（占位卡条件含 `edit_image`）
- `client/xHelper/xHelper/Shared/Models/StreamEvent.swift`
- `client/xHelper/Package.swift` + `Tests/`（纯逻辑）
- 下载复用 `APIClient.fetchImageData`、`LightboxCenter`、`ImageGalleryPreviewView`

回归基线（修改）：

- `client/xHelper/scripts/uitest/fake_ark.py`（请求形状日志，不落 prompt/base64）
- `client/xHelper/scripts/uitest/run_uitest.sh`（假方舟 `--log-file`、env 在 source `.env` 之后注入）
- `client/xHelper/scripts/uitest/tests/test_journeys.py`（`journey_04`）
- `client/xHelper/scripts/uitest/baseline/{suite.json,coverage.md}` + `README.md`
- `docs/design/mac-apps/browser-uitest-harness/design.md`（后续变更）

## 十三、风险

- **确认靠工具描述约束**：信息够就直接出图、缺比例才问，由模型按语境判断；不做服务端机械闸门。若实际经常漏问或反复追问，再收紧描述。
- **模型未开通 / 额度**：首次真机探针必须先过；403 时给用户明确文案，不显示英文 JSON。
- **2K 成本与耗时**：单价高于 1K、生成更慢；默认 1K，只有用户明确要高分辨率才用，Agent 调用前提醒。
- **URL 24 小时**：生成后立即下载，失败就没有第二次机会（只能重新生成，再花一次钱）。
- **15 天 TTL**：生成图不下载就会过期；卡片保留「已清理」占位，不让历史看起来像丢了消息。
- **成本不进军成本中心**：只能靠 `daily_limit`；月度总量需要用户自己看方舟账单。
- **水印合规**：默认 `watermark: false` 只为内部示意图；对外发布要自行确认 AI 生成内容标识要求。
- **Swift 真机**：卡片 240×96 下中文字宽 / 截断、灯箱、下载面板只能 Xcode 真机看；`swiftc -typecheck` 覆盖不了材质与交互。
- **空 assistant 消息**：`cleanMessages` 原本会丢 content 为空的 assistant；本次放行有 `image_cards` 的消息，回归时重点验一次纯工具轮。
- **多图首张慢**：折叠态只露第一张，第一张没完成时看起来像「全都没好」；展开能看到已完成的。保持现有卡片条行为，不为图片特例改排序。
- **图生图档位比例**：不传 ratio 时用 `size: "1K"` / `"2K"` 档位，方舟是否严格保持参考图比例需真机探针确认；不保持就退到「按参考图尺寸推导显式像素」的兜底（不改工具参数）。
- **参考图清晰度**：统一压到 1600px / q85，改海报小字、精细纹理可能不够；v1 接受，真遇到再把小图改为原图直传。
- **隐私边界**：用户私图只在明确要求改图/参考时，以 base64 发给方舟；不产生公网 URL、不改变可见性，但仍属于第三方处理，工具描述禁止模型主动拿图做参考。
- **模型拿 id 的链路**：依赖模型先调 `image` 工具（本轮附件 `scope=turn`）；描述和错误提示已引导，真机验收要覆盖「发图直接说改风格」这条。

## 十四、后续变更

- 2026-12-05：prod 按用户要求显式打开 `image_gen`（base `config.yaml` 仍 `enabled: false`，`config.prod.yaml` 显式 `true`；key 回退 `embedding.api_key`）。
- 2026-12-05：比例收口为方舟官方 5 种（`1:1` / `4:3` / `3:4` / `16:9` / `9:16`），移除不在官方推荐表里的 `4:5`；默认从 `4:5` 改为 `4:3`（横图）。依据方舟《图片生成 API》推荐尺寸表；`3:2` / `2:3` / `21:9` 本期不暴露。影响 `server/internal/imagegen/{provider,ark}.go`、`server/internal/tool/image_gen.go`、对应测试、本设计与 mockup。
- 2026-12-05：UI 回归基线补 `test_journey_03_image_gen_card`（`--ship` 默认跑）。测试后端用本地假方舟（`client/xHelper/scripts/uitest/fake_ark.py`）按请求尺寸返回 PNG，不产生真实费用；断言 Swift 卡片、消息 `image_cards`、私有原图 200/401。影响 `ImageRefCard.swift`、`server/internal/config/config.go` + 测试、uitest harness、本设计。
- 2026-12-05（图生图）：`image_gen` 新增 `edit_image` 函数，参数与 `generate_image` 完全独立（image_ids 必填、ratio 可选）；底层 `imagegen.Request.Images`、方舟 `image` 字段、不传 ratio 用 `1K`/`2K` 档位。参考图用 `ImageStore.FitBytesForAsset`（1600/q85）转 base64，私有图不产生公网 URL。只有用户明确要求改图/参考/融合时才调用。UI 回归补 `test_journey_04_image_edit_card`（假方舟请求日志证明第二次带 `image`），`--ship` 53 条 / `--regress` 62 条。影响 `server/internal/imagegen/{provider,ark}.go`、`server/internal/service/image_store.go`、`server/internal/tool/{image_gen,image}.go`、`front-end/src/composables/useChatSSE.js`、`front-end/src/components/chat/ImageCards.vue`、`client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift`、uitest harness、本设计。
- 2026-12-06：生成图摘要改用 prompt。新增 `ImageStore.UploadGenerated`，把 prompt（截 500 字）写进 `ImageAsset.Description` 并建向量索引；识图仍跳过，图片库与 `image` 工具不再对生成图显示空描述。去重命中非生成图时保留原描述；存量生成图没有 prompt 可回填，保持为空。影响 `server/internal/{model/image_asset.go,service/image_store.go,tool/image_gen.go,agent/image_describer.go}` 与对应测试。
- 2026-12-06：聊天图片卡统一成左右分栏（与文档/灵阅卡同构）：左栏固定用 `sidebar_images` 插画，卡内不再铺实际缩略图；单张 360×180（左栏 116）、条内 240×120（左栏 80），接缝用淡染带渐隐、无分隔线；右栏保留状态 / 尺寸比例 / `JPEG` / 下载，点卡看大图。`ImageRefCard` 拆成下载壳与纯展示 `ImageRefCardView`，快照靶可直接渲染。方案见 `docs/design/chat-card-split/`；影响 `client/xHelper/xHelper/Shared/Views/{ChatRefCard,ImageRefCardView,ImageRefCard,ArtifactCardStrip}.swift`、`scripts/snapshot-cardstrip.{swift,sh}`、本设计。
- 2026-12-06（卡片标题改用提示词）：左栏恢复纯插画（「铺实际缩略图」试过满铺与缩进画框，两次都因破坏插画语言被否）；但同批多张卡只看「图片已生成 + 尺寸比例」分不清，改成 ready 时标题＝生成时的提示词（2 行截断），老图无 prompt 退回「图片已生成」。服务端 `model.ImageCard` 加 `prompt`（生成时 `req.Prompt` 截 500 字；回载兜底 `ImageAsset.Description`），客户端新增 `ImageCard.cardTitle` 统一标题口径。条内高度同步 240×96。UI 回归的 ready 判定改为等下载按钮 `chat.image-card.download`。影响 `server/internal/{model/image_card.go,tool/image_gen.go,controller/conversations.go}` 及测试、`Shared/Models/ImageCard.swift`、`Shared/Views/ImageRefCardView.swift`、`scripts/uitest/tests/test_journeys.py`、`docs/design/chat-card-split/`、`mockup.html`。
- 2026-12-09：聊天图片卡与其他卡片统一尺寸，固定 240×96（单张不再 360×180，左栏 80 / r16 / 13·11 字号）。`ImageRefCard` / `ImageRefCardView` 删掉 `width`/`height` 与 `compact` 分支，改由 `ChatRefCard` 钉死。UI 约束 `test_journey_06_card_size_uniform` 用账单卡验证单张与多张 AX bounds 一致。影响 `client/xHelper/xHelper/Shared/Views/{ChatRefCard,ImageRefCard,ImageRefCardView,ArtifactCardStrip,MessageListView}.swift`、`scripts/snapshot-cardstrip.swift`、`scripts/uitest/{native.py,tests/test_journeys.py,baseline/*}`、本文件。
