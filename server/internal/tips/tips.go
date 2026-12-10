// Package tips 提供客户端小贴士目录：随二进制内嵌，不落库、不做管理页。
// 文案改动 = 改 tips.json + 重新编译部署。结构与校验见 docs/design/tips-remote/design.md。
package tips

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"unicode/utf8"
)

//go:embed tips.json
var bundledJSON []byte

// Group — 小贴士分组，顺序即展示顺序。
type Group struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Tip — 单条小贴士。ID 是稳定 slug，客户端按它记「已展示」，永不复用。
type Tip struct {
	ID     string   `json:"id"`
	Group  string   `json:"group"`
	Icon   string   `json:"icon"`
	Title  string   `json:"title"`
	Detail string   `json:"detail"`
	Keys   []string `json:"keys"`
}

// Catalog — 下发给客户端的完整目录。
type Catalog struct {
	Version int     `json:"version"`
	Groups  []Group `json:"groups"`
	Tips    []Tip   `json:"tips"`
}

var bundled = mustLoad()

// Bundled 返回启动时解析并校验过的目录；调用方不应修改返回值。
func Bundled() *Catalog { return bundled }

func mustLoad() *Catalog {
	var catalog Catalog
	if err := json.Unmarshal(bundledJSON, &catalog); err != nil {
		panic(fmt.Sprintf("tips: 解析 tips.json 失败: %v", err))
	}
	if err := catalog.Validate(); err != nil {
		panic("tips: " + err.Error())
	}
	return &catalog
}

var idPattern = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9-]+)*$`)

// Validate 校验目录：坏数据宁可启动就炸，不要下发半截列表。
func (c *Catalog) Validate() error {
	if c.Version <= 0 {
		return fmt.Errorf("version 必须 > 0")
	}
	if len(c.Groups) == 0 {
		return fmt.Errorf("至少一个分组")
	}
	if len(c.Tips) == 0 {
		return fmt.Errorf("至少一条小贴士")
	}

	groups := make(map[string]bool, len(c.Groups))
	for _, g := range c.Groups {
		if !idPattern.MatchString(g.ID) {
			return fmt.Errorf("分组 id %q 不合 slug 规范", g.ID)
		}
		if groups[g.ID] {
			return fmt.Errorf("分组 id %q 重复", g.ID)
		}
		if n := utf8.RuneCountInString(g.Title); n == 0 || n > 12 {
			return fmt.Errorf("分组 %q 标题长度 %d 不在 1..12", g.ID, n)
		}
		groups[g.ID] = true
	}

	seen := make(map[string]bool, len(c.Tips))
	for _, t := range c.Tips {
		if !idPattern.MatchString(t.ID) {
			return fmt.Errorf("小贴士 id %q 不合 slug 规范", t.ID)
		}
		if seen[t.ID] {
			return fmt.Errorf("小贴士 id %q 重复", t.ID)
		}
		seen[t.ID] = true
		if !groups[t.Group] {
			return fmt.Errorf("小贴士 %q 的分组 %q 不存在", t.ID, t.Group)
		}
		if t.Icon == "" || utf8.RuneCountInString(t.Icon) > 60 {
			return fmt.Errorf("小贴士 %q 的 icon 为空或过长", t.ID)
		}
		if n := utf8.RuneCountInString(t.Title); n == 0 || n > 30 {
			return fmt.Errorf("小贴士 %q 标题长度 %d 不在 1..30", t.ID, n)
		}
		if n := utf8.RuneCountInString(t.Detail); n == 0 || n > 120 {
			return fmt.Errorf("小贴士 %q 说明长度 %d 不在 1..120", t.ID, n)
		}
		if len(t.Keys) > 4 {
			return fmt.Errorf("小贴士 %q 键帽超过 4 个", t.ID)
		}
		for _, key := range t.Keys {
			if n := utf8.RuneCountInString(key); n == 0 || n > 6 {
				return fmt.Errorf("小贴士 %q 键帽 %q 长度不在 1..6", t.ID, key)
			}
		}
	}
	return nil
}
