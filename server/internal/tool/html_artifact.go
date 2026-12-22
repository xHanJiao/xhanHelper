package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"xhan-helper/internal/service"
)

const (
	// maxArtifactsPerTurn — 单轮最多生成几张。防模型循环/重试刷屏，同时覆盖"给我三种风格"。
	maxArtifactsPerTurn = 3
	maxArtifactTitleLen = 80
	maxArtifactSumLen   = 200
	// maxArtifactTags / maxArtifactTagsLen — 标签必填且最多 5 个（防标签泛滥把词云冲垮）。
	maxArtifactTags    = 5
	maxArtifactTagsLen = 100
	// maxPageImages — 单页最多几张不同图片（同一张重复引用只算一张）。
	// 不再按字节卡：写入只存引用，字节上限挪到导出/分享内联时（DataURI 已把单图压到 1600）。
	maxPageImages = 12
	// turnCounterTTL — 计数表清理阈值（同一 turn 的实际生命周期是秒级）。
	turnCounterTTL = 10 * time.Minute
	// maxReadBytes — `get` 一次能返回的 HTML 上限。再大模型也读不动（还挤掉对话窗口），
	// 让整页读回变成"读不回来"，比塞进去一坨用不上的上下文好。
	// 注意它比默认投影阈值（tool_projection.default_max_chars = 10000 字符）大：同轮内不受影响，
	// 跨轮必须重新 get（见 get 的描述）。
	maxReadBytes = 128 << 10
	// outlineTextChars — get(outline) 每块给多少字（够认出是哪一段；全文走 view=block）。
	outlineTextChars = 60
	// treeTextChars — get(tree) 每个容器的文本预览长度（结构编辑用，越短越好）。
	treeTextChars = 40
	// maxOutlineClassRunes — outline 里 class 的截断长度（工具类框架可能很长，但插入时照抄开头通常够）。
	maxOutlineClassRunes = 80
	// maxPatchOps / maxStyleBytes / maxBlockBytes — patch 单次上限 / get(block) 单次上限。
	maxPatchOps   = 50
	maxStyleBytes = 64 << 10
	// maxBlockBytes — get(block) 的 inner+outer+text 上限：再大就不是「一块」，
	// 会把整页导进上下文（inner+outer 约 2× 页面），也会绕开 view=full 的 128KB 闸。
	maxBlockBytes = 64 << 10
)

// HTMLArtifactTool — 让 LLM 生成「更好看更好读」的独立页面（手账/对比表/时间线/一页纸总结…）。
//
// 正文落 artifacts 表，工具只回 {artifact_id, title, summary}；聊天里显示一张引用卡，
// 点开在右栏渲染（见 docs/design/html-artifact/design.md）。
type HTMLArtifactTool struct {
	repo   *service.ArtifactRepo
	images *service.ImageStore
	refs   *service.ImageRefRepo

	mu        sync.Mutex
	turnCount map[string]turnCounter
	writeMu   keyedLock
}

type turnCounter struct {
	n  int
	at time.Time
}

// keyedLock — 按页面 id 串行化「写正文 + 同步引用」，避免两个请求交错后 refs 停在旧正文。
// shortcut: 只在进程内有效；多实例部署要换成 DB 行锁。map 每个编辑过的页面留一个 mutex，个人规模可忽略。
type keyedLock struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (k *keyedLock) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*sync.Mutex)
	}
	l, ok := k.locks[key]
	if !ok {
		l = &sync.Mutex{}
		k.locks[key] = l
	}
	k.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func NewHTMLArtifactTool(repo *service.ArtifactRepo, images *service.ImageStore, refs *service.ImageRefRepo) *HTMLArtifactTool {
	if repo == nil {
		panic("html_artifact: nil repo (wiring bug)")
	}
	if images == nil {
		panic("html_artifact: nil image store (wiring bug)")
	}
	if refs == nil {
		panic("html_artifact: nil image ref repo (wiring bug)")
	}
	return &HTMLArtifactTool{repo: repo, images: images, refs: refs, turnCount: make(map[string]turnCounter)}
}

func (t *HTMLArtifactTool) Name() string { return "html" }

func (t *HTMLArtifactTool) Description() string {
	return "生成、修改、读取、删除可在右栏（灵阅）打开的 HTML 页面。用户说的「灵阅」就是这个工具（也指手账页/那张页/右栏那个页面），不是 document、note 或文件。用来做排版本身承载信息的内容（对比表、时间线、一页纸总结、图文混排、仪表盘式汇总）。每页必须带 1–5 个标签，用于灵阅的词云与筛选。"
}

func (t *HTMLArtifactTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{ShortDesc: "灵阅：生成/改/读/删右栏可打开的 HTML 页面（对比/时间线/总结），每页带 1–5 个标签；产出 artifact_id，不是本地 .html 文件", Funcs: []string{"create", "list", "get", "patch"}, Others: "删除页面、标签（list_tags）", Groups: []string{WorkerGroupContent}}, true
}

// ReadOnlyFuncs — `list` / `get` / `list_tags` / `push_card` 只读，plan 模式也能用；`create` / `patch` / `delete` 写库。
func (t *HTMLArtifactTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{"list": true, "get": true, "list_tags": true, "push_card": true}
}

func (t *HTMLArtifactTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:    "create",
		Display: "生成页面",
		Description: strings.Join([]string{
			"生成一页 HTML（即「灵阅」页面）并存入会话，聊天里会显示一张可点开的卡片。",
			"只在「排版本身承载信息」时用：多列对比、时间线、一页纸总结、图文混排、仪表盘式汇总。",
			"不要用：纯文字、代码、短列表、单张表、需要用户复制走的内容——这些直接用 markdown。内容少于 200 字不要用。",
			"拿不准就不要用。一次只生成一张，需要多张先问用户。",
			"调用之后，正文只写结论/推荐/下一步，不要再用 markdown 复述页面里的内容。",
			"用户说「再改改 / 换版式 / 调一下样式」时，**不要新建**。改版按改动大小选动作：① 改纯文字/数字/换图 → html.get(view=\"outline\") 找 nid → html.patch(ops.text / image)；② 改带格式的纯文字行、KPI → html.get(view=\"outline\") 的 rich tN；改整行、卡片、表格行等容器 → html.get(view=\"tree\") 的 eN；两者都先 get(view=\"block\") 拿 inner/outer，再 html.patch(ops.html / outer)；③ 加/删段落、图片、表格行或格子 → html.patch(insert / remove)；④ 改颜色/字体/间距 → html.get(view=\"style\") → html.patch(style=…)；⑤ 只有重排版式、整页换结构才 html.get(view=\"full\") 后带 artifact_id 调 create 整页覆盖。**不要为改一句话重传整页。**不知道是哪一页就先 html.list 找 id（换了窗口、上下文里没有都算）。只有在没有旧页、确实要做新的一页时才不传 artifact_id。",
			"get 读回的 HTML 里图片是 `image:<id>` 引用，改完原样留着即可，服务端会保留引用、打开时再取图。",
			"**改版时不要顺手传 title / summary**：它们描述的是「这一页是什么」，不是「这次改了什么」。不传会自动沿用旧页的标题和摘要。只想改标题或摘要？用 html.patch(title=… / summary=…)，不用整页重传。只有整页主题真的变了（比如三页变四页）才在 create 里传，传了也必须是一句话的整页摘要，别写「本次修改/其余沿用上一版」这类修改记录。",
			"页面要求：按 760px 宽设计、不要横向滚动。body 只放底色，内容放进自己的容器（如 .page{width:100%;max-width:760px;margin:0 auto;padding:...}）；不要给 body 写 width/max-width/margin——渲染器会在外层保留桌面底色，并把容器限制在 760px 内。可以内联 <style> 与内联 <script>（在沙箱里运行：不能联网/eval/WASM/访问父页面或文件选择）；不要写 iframe/object，也不要用外链图片/字体/脚本/样式（会被移除）；<form> 会被解包（控件保留），input[type=file] 会被移除。",
			fmt.Sprintf("放用户图片：先用 image.list_images 拿 id（scope=turn 看用户本轮发的图），或 image.search_images 按描述搜，再在 HTML 里写 <img src=\"image:<id>\" alt=\"...\">。服务端只保留引用，打开页面时再按端取图（会压到适合屏幕的尺寸，最长边 %d），别自己写 base64、也不用担心原图多大。图片只能放 <img> 里，不能做 CSS 背景图（url(image:...) 会被拒绝）。单页最多 %d 张不同图片（同一张重复引用只算一张）。", service.InlineMaxEdge, maxPageImages),
			"观感参考（手账只是其中一种，别套模板、别固定风格）：手账风＝米色纸底 + 胶带/时间轴 + 手写感标题；对比页＝两栏并排 + 色块区分优劣；时间线＝左侧时间列 + 竖向连线；一页纸总结＝大标题 + 三块要点。留白充足、统一配色，别做满屏边框。",
			"summary 必须一句话说清这页讲了什么（用户据此决定点不点），不要写「以下是对比」「详见下图」，也不要在里面记修改历史。",
			"每页必须带 1–5 个标签（tags，半角逗号分隔）。打之前先 html.list_tags 看已有哪些标签能复用，别造同义词（手账/手帐）；灵阅标签独立于文档标签，别拿 document.list_tags 的结果套用。改版不传 tags＝沿用旧页；旧页还没有标签时，这次必须补上。",
		}, "\n"),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"title":   map[string]interface{}{"type": "string", "description": fmt.Sprintf("页面标题，≤%d 字，会显示在卡片和右栏标签上。新建必填；改版不传＝沿用旧页", maxArtifactTitleLen)},
				"summary": map[string]interface{}{"type": "string", "description": fmt.Sprintf("一句话摘要，≤%d 字，说清这页讲了什么。新建必填；改版不传＝沿用旧页（别在这里写本次改了什么）", maxArtifactSumLen)},
				"tags":    map[string]interface{}{"type": "string", "description": fmt.Sprintf("标签，半角逗号分隔，必填 1–%d 个（如 手账,旅行）。新建必传；改版不传＝沿用旧页，旧页没有标签时必须补上", maxArtifactTags)},
				"html":    map[string]interface{}{"type": "string", "description": "完整的 HTML 文档（含 <html>…</html>，样式内联在 <style> 里）"},
				"artifact_id": map[string]interface{}{
					"type":        "string",
					"description": "要改已有页面时传它的 id（上一次结果的 artifact_id，或 html.list 里的 artifact_id），会原地覆盖那一页；做新的一页就不要传。",
				},
			},
			// 改版只需要 html：title/summary 不传就沿用旧页（见下方 create 的校验）
			"required": []string{"html"},
		},
	}, {
		Name:    "list",
		Display: "查看页面",
		Description: strings.Join([]string{
			"列出最近生成的页面（就是用户说的「灵阅」/手账/那张页），按时间倒序，带 artifact_id 和标签。",
			"用途：用户要改/删某一页但没给 id、或换了窗口不记得 id 时，先调它认出是哪一页，再用 html.get + html.patch 改（只有重排版式才 create 整页覆盖）。",
			"用户按关键词找页时传 keyword（搜标题和摘要）；按标签找页时传 tag；要往后翻用 offset。别靠一页页读标题猜。",
			"结果里的 untagged 是还没有标签的老页数量（必填规则上线前生成的）：下次改到它们时记得补 tags。",
			"只读：不会新建、不会修改。",
		}, "\n"),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "返回几条，默认 10，最多 30",
				},
				"offset": map[string]interface{}{
					"type":        "integer",
					"description": "跳过前几条，默认 0（翻页用）",
				},
				"keyword": map[string]interface{}{
					"type":        "string",
					"description": "按标题/摘要搜关键词（可选）",
				},
				"tag": map[string]interface{}{
					"type":        "string",
					"description": "只看带这个标签的页（可选，完整标签名）",
				},
			},
		},
	}, {
		Name:    "get",
		Display: "读取页面",
		Description: strings.Join([]string{
			"读取一页，按 view 返回不同粒度。改版先读最小的那层，别默认读整页。",
			"view=\"outline\"（默认）：块清单（nid / 标签 / 首 60 字 / hash / 是否含内联格式）。改文字、改数字、换图先看它（div 里的纯文字也在里面）。",
			"view=\"tree\"：容器清单（eN / 标签 / class / 深度 / 文本预览 / hash）。改含块级子元素的整行、卡片、表格行、div 拼的表格，或加行/加格子时先看它；只含文字/内联的行不在这里，用 outline 的 tN（rich 也能走 ops.html）。",
			"view=\"block\" + nid：该块/容器的全文；容器和富文本块同时给 inner（内层 HTML）与 outer（整个元素），改富文本用 ops.html、换整块用 ops.outer。",
			"view=\"style\"：<style> 里的 CSS 与 hash，改颜色/字体/间距用。",
			"view=\"full\"：整页原文（含 <style>）。只有重排版式、整页换结构才用；超过 128KB 读不回来。",
			"图片是 `image:<id>` 引用（不是几 MB 的 base64），原样保留即可。",
			"hash 是页面的版本凭证：传给 html.patch，页面被别处改过时会拒绝，防止改错段。",
			"读回的内容只在当前这一轮算数（历史回放会截断超长工具结果）：下一轮要再改，重新 get。",
		}, "\n"),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"artifact_id": map[string]interface{}{
					"type":        "string",
					"description": "要读的页面 id（html.list 里的 artifact_id）",
				},
				"view": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"outline", "tree", "block", "style", "full"},
					"description": "默认 outline；改纯文字/换图用 outline，改带块级子元素的整行/卡片/表格行用 tree，改样式用 style，只有重排版式才 full",
				},
				"nid": map[string]interface{}{
					"type":        "string",
					"description": "view=block 时必填：outline / tree 里给的块编号（如 t3 / img1 / e5）",
				},
			},
			"required": []string{"artifact_id"},
		},
	}, {
		Name:    "patch",
		Display: "局部修改页面",
		Description: strings.Join([]string{
			"按块、样式或元数据做局部修改，不重传整页。改文字、数字、换图、改 CSS、改标题/摘要都必须用它。",
			"流程：html.get(view=\"outline\") 拿 nid + hash → patch。改样式：get(view=\"style\") 拿 css + hash → patch(style=…)；这页还没有 <style> 时 hash 为空，style_hash 留空即可新建。",
			"改标题/摘要：直接传 title / summary（不传＝沿用旧页，传空串会被拒绝）；不用读整页。可以和 ops / style / tags 放在同一次调用里。",
			"ops 每项：{nid, hash, text} 改纯文字；{nid, hash, image, alt} 换图；{nid, hash, html} 换内层 HTML（保留外层 class/样式，适合富文本行、KPI、卡片内容）；{nid, hash, outer} 换整个元素（适合整行、整格、带 class 的卡片）。四选一，hash 必须原样带上。",
			"加一段 / 加一张图 / 加表格行或格子：insert [{after, hash, html}]，片段按锚点所在的父容器解析——锚在 tr 上可插 <tr>，锚在 td 上可插 <td>，锚在 .night 这类容器上可插同类 div；其它位置插块级片段（图片写 <img src=\"image:<id>\">，并复用相邻块的 class）。给列表加项不走 insert（落点会抬到列表之后），用 ops.html 换整个 ul/ol；顶层 li/dt/dd 不能插。",
			"删一段 / 删一张图 / 删一整行或卡片：remove [{nid, hash}]。删完会顺手收掉因此变空的容器（figure / div 相框、空表格骨架），不用自己再删壳；反过来，删掉某格/某卡里唯一的内容，那一格/那张卡也会一起消失。",
			"ops / insert / remove / style / title / summary / tags 至少给一个；单次最多 50 op / 10 段插入 / 20 块删除。",
			"报「页面已变」说明另一处改过（或你拿的是旧 hash）：重新 get 拿新 nid/hash，别拿旧值硬试。",
			"rich=true 的块含高亮/链接等内联格式，text 会压平格式，服务端会拒绝；改用 ops.html 传完整内联 HTML。",
			"可定位的块：outline 的 tN（标题/段落/列表项/单元格/图注/div 叶子文字，rich 也在里面）和 imgN；带块级子元素的整行/卡片/表格/div 外壳用 get(view=\"tree\") 的 eN。不存在的 nid 别反复试。",
			"锚点位置：插块落在锚点之后——锚在图注/列表项上会落到整个 figure/列表之后（锚在照片上仍留在 figure 里）；要加在页面末尾就锚在页脚之前那块（锚在页脚内部的块上会插进页脚里）。表格结构现在可以当锚点：加行锚在最后一个 tr 上，加格锚在最后一个 td 上；表格本身也有 eN，可以在表格后加块。",
			"同一批里不要同时替换/删除外层元素和改它里面的块：服务端会拒绝（内层会落到已脱离文档的节点上），拆成两次 patch。",
			"换图必须是 image:<id> 引用（先用 image.list_images / image.search_images 拿 id）。",
			"改标签：tags=\"新,标签\"（整套替换，1–5 个）。传空串会被拒绝——每页至少一个标签；不传 tags 且这页还没有标签时，结果会提示你补上。",
		}, "\n"),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"artifact_id": map[string]interface{}{
					"type":        "string",
					"description": "要改的页面 id（html.list 里的 artifact_id）",
				},
				"ops": map[string]interface{}{
					"type":     "array",
					"maxItems": 50,
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"nid":   map[string]interface{}{"type": "string", "description": "块编号，如 t3 / img1 / e5（eN 从 get(view=\"tree\") 拿）"},
							"hash":  map[string]interface{}{"type": "string", "description": "get 结果里该块的 hash，原样带上"},
							"text":  map[string]interface{}{"type": "string", "description": "新的纯文字（可含换行；空字符串＝清空）。rich 块用 html，不要用 text"},
							"image": map[string]interface{}{"type": "string", "description": "新的图片引用，如 image:<id>"},
							"html":  map[string]interface{}{"type": "string", "description": "新的内层 HTML（保留外层标签与 class）：富文本行、KPI、卡片内容用。tr 里只能放 td/th，p 里只能放内联内容"},
							"outer": map[string]interface{}{"type": "string", "description": "替换整个元素（必须正好一个元素，且符合父容器的子节点规则）：整行、整格、带 class 的卡片用"},
							"alt":   map[string]interface{}{"type": "string", "description": "图片说明"},
						},
						"required": []string{"nid", "hash"},
					},
					"description": "要替换的块；改纯文字给 text，换图给 image（/alt），改内层 HTML 给 html，换整个元素给 outer",
				},
				"insert": map[string]interface{}{
					"type":     "array",
					"maxItems": 10,
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"after": map[string]interface{}{"type": "string", "description": "插到哪个块之后（outline 的 tN/imgN，或 tree 的 eN）"},
							"hash":  map[string]interface{}{"type": "string", "description": "锚点块的 hash，原样带上"},
							"html":  map[string]interface{}{"type": "string", "description": "按锚点父容器解析的片段（锚在 tr 上给 <tr>，锚在 td 上给 <td>，其它给块级片段）；图片写 <img src=\"image:<id>\">，并复用相邻块的 class"},
						},
						"required": []string{"after", "hash", "html"},
					},
					"description": "要插入的片段（加图、加段落、加表格行/格子）",
				},
				"remove": map[string]interface{}{
					"type":     "array",
					"maxItems": 20,
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"nid":  map[string]interface{}{"type": "string", "description": "要删的块编号"},
							"hash": map[string]interface{}{"type": "string", "description": "该块的 hash，原样带上"},
						},
						"required": []string{"nid", "hash"},
					},
					"description": "要删除的块/容器（变空的容器会被一并收掉）",
				},
				"style": map[string]interface{}{
					"type":        "string",
					"description": "新的整段 CSS（替换 <style> 内容）。改颜色/字体/间距用",
				},
				"style_hash": map[string]interface{}{
					"type":        "string",
					"description": "get(view=\"style\") 返回的 hash，原样带上；页面还没有 <style> 时留空（会新建一段）",
				},
				"title": map[string]interface{}{
					"type":        "string",
					"description": fmt.Sprintf("新的页面标题，≤%d 字。不传＝沿用旧标题；传空串会被拒绝", maxArtifactTitleLen),
				},
				"summary": map[string]interface{}{
					"type":        "string",
					"description": fmt.Sprintf("新的一句话摘要，≤%d 字。不传＝沿用旧摘要；传空串会被拒绝。别写「本次改了什么」", maxArtifactSumLen),
				},
				"tags": map[string]interface{}{
					"type":        "string",
					"description": fmt.Sprintf("整套替换标签，半角逗号分隔，1–%d 个。传空串会被拒绝（每页至少一个标签）；不传＝不动标签", maxArtifactTags),
				},
			},
			"required": []string{"artifact_id"},
		},
	}, {
		Name:    "list_tags",
		Display: "查看标签",
		Description: strings.Join([]string{
			"列出灵阅里用过的所有标签（按使用次数降序）。",
			"新建页或换标签前先看它：能复用已有标签就别造同义词（手账/手帐）。",
			"注意：灵阅标签独立于文档标签，不要拿 document 的 list_tags 结果套用。",
			"只读：不会新建、不会修改。",
		}, "\n"),
	}, {
		Name:    "delete",
		Display: "删除页面",
		Description: strings.Join([]string{
			"删除灵阅里的页面（可一次删多条）。",
			"只在用户明确说「删掉/去掉/不要这张」时调用；不要因为改版就删旧页——改版是 create 带 artifact_id 原地覆盖。",
			"删除是软删、灵阅没有回收站，删了不能恢复（与文档的 7 天回收站不同）。",
			"删完后聊天里那张旧卡片点开会提示「该页面已被删除」，这是预期，不要为此重建页面。",
			"不知道 id 先 html.list（可按 keyword / tag 找）；越权或已删的 id 会被静默跳过并在 missing 里返回。",
		}, "\n"),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"artifact_ids": map[string]interface{}{
					"type":        "array",
					"maxItems":    100,
					"items":       map[string]interface{}{"type": "string"},
					"description": "要删的页面 id 列表（html.list 或上次 create 返回的 artifact_id），1–100 个",
				},
			},
			"required": []string{"artifact_ids"},
		},
	}, {
		Name:        "push_card",
		Display:     "推送卡片",
		Description: pushCardDesc,
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"artifact_id": map[string]interface{}{"type": "string", "description": "页面 ID（先用 html.list 查到）"},
			},
			"required": []string{"artifact_id"},
		},
	}}
}

func (t *HTMLArtifactTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "create":
		return t.create(ec, args)
	case "list":
		return t.list(ec, args)
	case "get":
		return t.get(ec, args)
	case "patch":
		return t.patch(ec, args)
	case "list_tags":
		return t.listTags(ec, args)
	case "delete":
		return t.delete(ec, args)
	case "push_card":
		return t.pushHTMLCard(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("未知函数: %s", funcName)}
	}
}

// 保证实现了 Tool 接口（编译期）。
var _ Tool = (*HTMLArtifactTool)(nil)
