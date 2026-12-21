package htmlpolicy

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/net/html"
)

// MaxPageImages — 单页最多引用的不同图片数（与 tool/html_artifact 的 maxPageImages 对齐）。
const MaxPageImages = 12

// TruncateTitle — 标题清理 + 截断（≤max 字符，超出保留 max-1 + "…"）。
func TruncateTitle(s string, max int) string {
	return truncateRunes(cleanMetaText(s), max)
}

// CollectImageRefs — 收集页面里 img[src=image:<uuid>] 的去重 id（按出现顺序）；供 API image_ids 白名单。
func CollectImageRefs(page string) []string {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	walkElements(doc, func(n *html.Node) {
		if n.Namespace != "" || !strings.EqualFold(n.Data, "img") {
			return
		}
		for _, a := range n.Attr {
			if !strings.EqualFold(a.Key, "src") {
				continue
			}
			v := strings.TrimSpace(a.Val)
			if len(v) <= len("image:") || !strings.EqualFold(v[:len("image:")], "image:") {
				continue
			}
			id := strings.ToLower(strings.TrimSpace(v[len("image:"):]))
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	})
	return out
}

// StripInvalidImageRefs — 服务层校验后剥离无权/失效的 image:<id> 引用（去掉 src 属性），返回新 canonical、
// 剩余 image_ids、被剥离的引用出现次数。输出仍通过 fixed point 校验。
func StripInvalidImageRefs(canonical CanonicalHTML, invalid map[string]bool) (CanonicalHTML, []string, int, error) {
	if len(invalid) == 0 {
		return canonical, CollectImageRefs(string(canonical)), 0, nil
	}
	doc, err := html.ParseWithOptions(strings.NewReader(string(canonical)), html.ParseOptionEnableScripting(true))
	if err != nil {
		return "", nil, 0, fmt.Errorf("HTML 解析失败：%w", err)
	}
	removed := 0
	walkElements(doc, func(n *html.Node) {
		if n.Namespace != "" || !strings.EqualFold(n.Data, "img") {
			return
		}
		keep := n.Attr[:0]
		for _, a := range n.Attr {
			if strings.EqualFold(a.Key, "src") {
				v := strings.TrimSpace(a.Val)
				if len(v) > len("image:") && strings.EqualFold(v[:len("image:")], "image:") {
					id := strings.ToLower(strings.TrimSpace(v[len("image:"):]))
					if invalid[id] {
						removed++
						continue
					}
				}
			}
			keep = append(keep, a)
		}
		n.Attr = keep
	})
	if removed == 0 {
		return canonical, CollectImageRefs(string(canonical)), 0, nil
	}
	out, err := renderDocHTML(doc)
	if err != nil {
		return "", nil, 0, err
	}
	canon := CanonicalHTML(out)
	if err := validateCanonical(out); err != nil {
		return "", nil, 0, wrapErr(ErrInvalidOutput, err.Error())
	}
	return canon, CollectImageRefs(out), removed, nil
}

// ValidateForPolicy — 分享前的按版本不变量校验（v1 走完整 canonical 校验；v0 只要求老静态页不变量）。
func ValidateForPolicy(page string, pv PolicyVersion) error {
	if pv >= PolicyV1 {
		return validateCanonical(page)
	}
	doc, err := html.ParseWithOptions(strings.NewReader(page), html.ParseOptionEnableScripting(true))
	if err != nil {
		return fmt.Errorf("HTML 解析失败：%w", err)
	}
	var bad error
	walkElements(doc, func(n *html.Node) {
		if bad != nil {
			return
		}
		tag := strings.ToLower(n.Data)
		if tag == "script" {
			bad = errors.New("v0 页面不能包含 script")
			return
		}
		if forbiddenDrop[tag] {
			bad = fmt.Errorf("v0 页面包含不允许的标签 <%s>", tag)
			return
		}
		if tag == "meta" {
			if strings.EqualFold(strings.TrimSpace(attrValue(n, "http-equiv")), "refresh") {
				bad = errors.New("v0 页面包含 meta refresh")
				return
			}
		}
		for _, a := range n.Attr {
			key := strings.ToLower(a.Key)
			if strings.HasPrefix(key, "on") && len(key) > 2 {
				bad = fmt.Errorf("v0 页面包含事件属性 %s", key)
				return
			}
		}
	})
	return bad
}
