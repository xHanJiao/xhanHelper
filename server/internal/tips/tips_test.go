package tips

import (
	"strings"
	"testing"
)

func validCatalog() Catalog {
	return Catalog{
		Version: 1,
		Groups:  []Group{{ID: "voice", Title: "语音"}},
		Tips: []Tip{{
			ID:     "voice.both-command",
			Group:  "voice",
			Icon:   "waveform",
			Title:  "按住左右 Command 说话",
			Detail: "松手发送。",
			Keys:   []string{"⌘", "⌘"},
		}},
	}
}

func TestBundledCatalogIsValid(t *testing.T) {
	catalog := Bundled()
	if catalog.Version != 1 {
		t.Fatalf("version = %d, want 1", catalog.Version)
	}
	if len(catalog.Groups) != 3 {
		t.Fatalf("分组数 = %d, want 3", len(catalog.Groups))
	}
	if len(catalog.Tips) != 7 {
		t.Fatalf("小贴士数 = %d, want 7", len(catalog.Tips))
	}
	groups := map[string]bool{}
	for _, g := range catalog.Groups {
		groups[g.ID] = true
	}
	for _, tip := range catalog.Tips {
		if !groups[tip.Group] {
			t.Errorf("小贴士 %q 引用了不存在的分组 %q", tip.ID, tip.Group)
		}
	}
}

func TestValidateRejectsBadCatalogs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Catalog)
		want   string
	}{
		{"version 非正", func(c *Catalog) { c.Version = 0 }, "version"},
		{"没有分组", func(c *Catalog) { c.Groups = nil }, "至少一个分组"},
		{"没有小贴士", func(c *Catalog) { c.Tips = nil }, "至少一条小贴士"},
		{"分组 id 不合规范", func(c *Catalog) { c.Groups[0].ID = "Voice" }, "slug"},
		{"分组重复", func(c *Catalog) { c.Groups = append(c.Groups, c.Groups[0]) }, "重复"},
		{"分组标题为空", func(c *Catalog) { c.Groups[0].Title = "" }, "标题长度"},
		{"分组标题过长", func(c *Catalog) { c.Groups[0].Title = strings.Repeat("字", 13) }, "标题长度"},
		{"小贴士 id 不合规范", func(c *Catalog) { c.Tips[0].ID = "voice..bad" }, "slug"},
		{"小贴士重复", func(c *Catalog) { c.Tips = append(c.Tips, c.Tips[0]) }, "重复"},
		{"未知分组", func(c *Catalog) { c.Tips[0].Group = "nope" }, "不存在"},
		{"icon 为空", func(c *Catalog) { c.Tips[0].Icon = "" }, "icon"},
		{"标题为空", func(c *Catalog) { c.Tips[0].Title = "" }, "标题长度"},
		{"标题过长", func(c *Catalog) { c.Tips[0].Title = strings.Repeat("字", 31) }, "标题长度"},
		{"说明为空", func(c *Catalog) { c.Tips[0].Detail = "" }, "说明长度"},
		{"说明过长", func(c *Catalog) { c.Tips[0].Detail = strings.Repeat("字", 121) }, "说明长度"},
		{"键帽过多", func(c *Catalog) { c.Tips[0].Keys = []string{"a", "b", "c", "d", "e"} }, "键帽超过"},
		{"键帽为空", func(c *Catalog) { c.Tips[0].Keys = []string{""} }, "键帽"},
		{"键帽过长", func(c *Catalog) { c.Tips[0].Keys = []string{"1234567"} }, "键帽"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog := validCatalog()
			if err := catalog.Validate(); err != nil {
				t.Fatalf("基准目录应合法：%v", err)
			}
			tt.mutate(&catalog)
			err := catalog.Validate()
			if err == nil {
				t.Fatal("坏目录应报错")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误信息 %q 不含 %q", err, tt.want)
			}
		})
	}
}
