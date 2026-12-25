package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/util/htmlpatch"
)

// get — 按 view 返回页面内容：outline（默认）/ block / style / full。
//
// 读的是 `source_html`（图片仍是 `image:<id>`）：`HTML` 列是成品页
// （老页面内联成几 MB 的 data: URI，新页面保留引用），整页塞回模型上下文不现实。
// 定位规则见 docs/design/html-artifact/fine-grained-edit.md。
func (t *HTMLArtifactTool) get(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ArtifactID string `json:"artifact_id"`
		View       string `json:"view"`
		NID        string `json:"nid"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	id := strings.TrimSpace(req.ArtifactID)
	if id == "" {
		return &Result{Success: false, Error: "artifact_id 必填（先用 html.list 查）"}
	}
	view := strings.TrimSpace(req.View)
	if view == "" {
		view = "outline"
	}

	// 先取窄行（不带最大 8MB 的 html 列）；只有老页面整页读回时才去读正文
	a, err := t.repo.GetForRead(ec.Ctx, ec.UserID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &Result{Success: false, Error: fmt.Sprintf("读不到页面 %s（可能已被删除）；先用 html.list 看看还有哪些", id)}
		}
		logging.L().Error(fmt.Sprintf("[html] get id=%s user=%s", id, ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("读页面失败: %v", err)}
	}
	src := a.SourceHTML
	if src == "" {
		// 这次改动之前生成的页面没存原文：按块读写不可用，只有整页读回这一条路（带图基本都会超限）
		if view != "full" {
			return &Result{Success: false, Error: "这页是早期格式（没有原文），没法按块读写；只能 view=\"full\" 整页读回或重新生成"}
		}
		full, err := t.repo.GetByID(ec.Ctx, ec.UserID, id)
		if err != nil {
			logging.L().Warn(fmt.Sprintf("[html] get html fallback id=%s user=%s", id, ec.UserID), zap.Error(err))
			return &Result{Success: false, Error: fmt.Sprintf("读页面失败: %v", err)}
		}
		src = full.HTML
	}

	switch view {
	case "outline":
		return t.getOutline(src, a)
	case "tree":
		return t.getTree(src, a)
	case "block":
		return t.getBlock(src, strings.TrimSpace(req.NID))
	case "style":
		return t.getStyle(src)
	case "full":
		if len(src) > maxReadBytes {
			return &Result{Success: false, Error: fmt.Sprintf("这页太大（%d 字节，读回上限 %d），没法整页读回来；改用 view=\"outline\" 按块改，或直接问用户要改哪一块", len(src), maxReadBytes)}
		}
		return resultJSON(map[string]any{
			"artifact_id": a.ID,
			"title":       a.Title,
			"summary":     a.Summary,
			"tags":        a.Tags,
			"html":        src,
		})
	default:
		return &Result{Success: false, Error: fmt.Sprintf("未知 view: %s（可选 outline / tree / block / style / full）", view)}
	}
}

// getOutline — 块清单。每块给 nid/tag/hash + 首 60 字，改文字/换图先看它（1–3KB）。
func (t *HTMLArtifactTool) getOutline(src string, a *model.Artifact) *Result {
	blocks, err := htmlpatch.Scan(src)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] get outline id=%s", a.ID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("解析页面失败: %v", err)}
	}
	items := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		items = append(items, blockJSON(b, outlineTextChars))
	}
	styleBytes := 0
	if css, _, err := htmlpatch.Style(src); err == nil {
		styleBytes = len(css)
	} else {
		logging.L().Warn(fmt.Sprintf("[html] get outline style id=%s", a.ID), zap.Error(err))
	}
	return resultJSON(map[string]any{
		"artifact_id": a.ID,
		"title":       a.Title,
		"summary":     a.Summary,
		"tags":        a.Tags,
		"blocks":      items,
		"style_bytes": styleBytes,
		"page_bytes":  len(src),
		"tip":         "改文字/换图/加删块都用 html.patch（ops / insert / remove），不要重传整页；带格式的文字块（rich tN）先 get(view=\"block\") 拿 inner/outer 用 ops.html；整行/卡片/div 拼的表格等容器用 get(view=\"tree\") 的 eN，再 get(view=\"block\") 拿 inner/outer 用 ops.html / outer。插入新块时把相邻块的 class 照抄到片段上（每块都带 class），否则没有间距/配色。改样式先 get(view=\"style\") 再 patch(style=…)。只有重排版式才 view=\"full\" + create",
	})
}

// getTree — 容器清单（eN）：只给结构编辑用，比 outline 多一层「整行/卡片/表格行」的定位。
func (t *HTMLArtifactTool) getTree(src string, a *model.Artifact) *Result {
	nodes, err := htmlpatch.ScanTree(src)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[html] get tree id=%s", a.ID), zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("解析页面失败: %v", err)}
	}
	items := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		out := map[string]any{"nid": n.NID, "tag": n.Tag, "depth": n.Depth, "hash": n.Hash, "chars": n.CharCount}
		if n.Class != "" {
			out["class"] = truncateRunes(n.Class, maxOutlineClassRunes)
			if utf8.RuneCountInString(n.Class) > maxOutlineClassRunes {
				out["class_truncated"] = true
			}
		}
		if n.CharCount > treeTextChars {
			out["text"] = truncateRunes(n.Text, treeTextChars)
			out["truncated"] = true
		} else if n.Text != "" {
			out["text"] = n.Text
		}
		items = append(items, out)
	}
	return resultJSON(map[string]any{
		"artifact_id": a.ID,
		"title":       a.Title,
		"summary":     a.Summary,
		"tags":        a.Tags,
		"nodes":       items,
		"page_bytes":  len(src),
		"tip":         "改带块级子元素的整行/卡片/表格行/div 外壳：用这里的 eN，先 get(view=\"block\", nid=eN) 拿 inner/outer，再 patch(ops.html / ops.outer)。只含文字/内联的行不在这里（在 outline 的 tN），直接用它做 ops.html / insert 锚点。加表格行锚在最后一个 tr 上、加格子锚在最后一个 td 上；加卡片/横条锚在同类 eN 上，片段按落点容器解析。结构改完重新 get 拿新 nid。",
	})
}

// getBlock — 某一块的全文（outline 里文本被截断时用）；容器同时给 inner / outer。
func (t *HTMLArtifactTool) getBlock(src, nid string) *Result {
	if nid == "" {
		return &Result{Success: false, Error: "view=\"block\" 需要 nid（先用 view=\"outline\" 或 view=\"tree\" 看清单）"}
	}
	d, err := htmlpatch.Lookup(src, nid)
	if err != nil {
		if errors.Is(err, htmlpatch.ErrNoSuchBlock) {
			return &Result{Success: false, Error: fmt.Sprintf("没有这个块 %s；先用 html.get(view=\"outline\") 或 view=\"tree\" 看现有块", nid)}
		}
		logging.L().Error("[html] get block parse", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("解析页面失败: %v", err)}
	}
	out := blockJSON(d.Block, 0)
	// 容器里有 base64 直写的老图：inner/outer 会把几 MB 的 base64 带进上下文。
	if d.Block.Tag != "img" && d.LegacyImage {
		out["contains_legacy_image"] = true
		out["tip"] = "这个容器里有 base64 直写的老图，未返回 inner/outer；先用 remove 删掉老图，或用 ops.outer 换成 image:<id> 新图，再改容器"
		return resultJSON(out)
	}
	if size := len(d.Block.Text) + len(d.Inner) + len(d.Outer); size > maxBlockBytes {
		return &Result{Success: false, Error: fmt.Sprintf("这一块太大（%d 字节，上限 %d）：先用 view=\"tree\" 找更小的容器，或 view=\"full\" 整页读（上限 %d）", size, maxBlockBytes, maxReadBytes)}
	}
	// inner / outer 给 ops.html / ops.outer 直接用：模型不用自己从全文里抠。
	if d.Block.Tag != "img" {
		out["inner"] = d.Inner
	}
	// data: 直写的老图绝不能回传 base64（一张 3–5MB 的图会把上下文撑爆）。
	if !(d.Block.Tag == "img" && d.Block.Legacy) {
		out["outer"] = d.Outer
	}
	return resultJSON(out)
}

// blockJSON — 块 → 上下文里的形态。两类硬约束都在这儿：
//   - data: 图片只给字节数，绝不回传 base64（一张 3–5MB 的照片会把 outline 变成几 MB）；
//   - textLimit > 0 时截断文字（outline 用），0 表示给全文（view=block 用）。
func blockJSON(b htmlpatch.Block, textLimit int) map[string]any {
	out := map[string]any{"nid": b.NID, "tag": b.Tag, "hash": b.Hash}
	if b.Class != "" {
		// 插入新块时要照抄相邻块的 class（间距/配色都写在 class 上），给模型现成的
		out["class"] = truncateRunes(b.Class, maxOutlineClassRunes)
		if utf8.RuneCountInString(b.Class) > maxOutlineClassRunes {
			out["class_truncated"] = true // 截断了就别整个照抄，抄到半截类名对不上
		}
	}
	if b.Tag == "img" {
		if b.Legacy {
			out["legacy"] = true
			out["image_bytes"] = len(b.Image)
		} else {
			out["image"] = b.Image
			if b.Alt != "" {
				out["alt"] = b.Alt
			}
		}
		return out
	}
	out["chars"] = b.CharCount
	if b.Rich {
		out["rich"] = true
	}
	if textLimit > 0 && b.CharCount > textLimit {
		out["text"] = truncateRunes(b.Text, textLimit)
		out["truncated"] = true
	} else {
		out["text"] = b.Text
	}
	return out
}

// getStyle — <style> 里的 CSS 与 hash，改颜色/字体/间距用。
func (t *HTMLArtifactTool) getStyle(src string) *Result {
	css, hash, err := htmlpatch.Style(src)
	if err != nil {
		logging.L().Error("[html] get style", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("读取样式失败: %v", err)}
	}
	out := map[string]any{"style": css, "style_hash": hash, "bytes": len(css)}
	if hash == "" {
		out["tip"] = "这页没有 <style>：直接 patch(style=…, style_hash=\"\") 会新建一段"
	}
	return resultJSON(out)
}
