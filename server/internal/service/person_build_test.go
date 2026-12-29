package service

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func peIssueReasons(issues []BuildSeedIssue) []string {
	out := make([]string, 0, len(issues))
	for _, is := range issues {
		out = append(out, is.Kind+"|"+is.FactID+"|"+is.Field+"|"+is.Reason)
	}
	return out
}

func peHasIssue(issues []BuildSeedIssue, kind, substr string) bool {
	for _, is := range issues {
		if is.Kind == kind && strings.Contains(is.Reason, substr) {
			return true
		}
	}
	return false
}

func peCountIssue(issues []BuildSeedIssue, kind, substr string) int {
	n := 0
	for _, is := range issues {
		if is.Kind == kind && strings.Contains(is.Reason, substr) {
			n++
		}
	}
	return n
}

func TestBuildHelpers_SplitAndExtractTokens(t *testing.T) {
	splitCases := []struct {
		name        string
		in          string
		wantBase    string
		wantAliases []string
	}{
		{"圆括号", "林兰(兰兰)", "林兰", []string{"兰兰"}},
		{"全角括号", "林兰（兰兰）", "林兰", []string{"兰兰"}},
		{"多个括号", "林兰（兰兰）(小兰)", "林兰", []string{"兰兰", "小兰"}},
		{"空括号忽略", "林兰( )", "林兰", nil},
		{"未闭合保留原文", "林兰(未闭合", "林兰(未闭合", nil},
		{"无括号", " 林兰 ", "林兰", nil},
		{"前置括号", "(兰兰)林兰", "林兰", []string{"兰兰"}},
		{"混用括号闭合", "林兰(兰兰）", "林兰", []string{"兰兰"}},
	}
	for _, tc := range splitCases {
		t.Run(tc.name, func(t *testing.T) {
			base, aliases := splitParenthesized(tc.in)
			if base != tc.wantBase || !reflect.DeepEqual(aliases, tc.wantAliases) {
				t.Fatalf("splitParenthesized(%q) = %q, %v; want %q, %v", tc.in, base, aliases, tc.wantBase, tc.wantAliases)
			}
		})
	}

	tokens, has := extractStructuredTokens("A、B(C)、D（E）: 关系")
	if !has || len(tokens) != 5 {
		t.Fatalf("extractStructuredTokens = %+v, has=%v", tokens, has)
	}
	want := []buildToken{
		{Text: "A", Source: "structured"},
		{Text: "B", Source: "structured"},
		{Text: "C", Source: "structured_alias"},
		{Text: "D", Source: "structured"},
		{Text: "E", Source: "structured_alias"},
	}
	if !reflect.DeepEqual(tokens, want) {
		t.Fatalf("tokens = %+v, want %+v", tokens, want)
	}
	if toks, has := extractStructuredTokens("没有冒号"); has || toks != nil {
		t.Fatalf("无冒号应 (nil,false)，got %+v, %v", toks, has)
	}
	if toks, has := extractStructuredTokens("：只有冒号"); !has || len(toks) != 0 {
		t.Fatalf("空前缀应 (empty,true)，got %+v, %v", toks, has)
	}
	// 半角逗号/分号不拆分，只按 、 , ， 拆
	toks, _ := extractStructuredTokens("A,B，D: x")
	if len(toks) != 3 || toks[0].Text != "A" || toks[1].Text != "B" || toks[2].Text != "D" {
		t.Fatalf("逗号拆分 tokens = %+v", toks)
	}
}

func TestBuildHelpers_ScanKinAndValidToken(t *testing.T) {
	// 括号别名 + 称谓前姓名 + 称谓后姓名
	toks := scanKinTokens("阿舟的姐姐林兰（兰兰），还有爸妈")
	got := map[string]string{}
	for _, tk := range toks {
		got[tk.Text] = tk.Source
	}
	if len(toks) != 3 || got["兰兰"] != "paren" || got["阿舟"] != "kin_before" || got["林兰"] != "kin_after" {
		t.Fatalf("scanKinTokens = %+v", toks)
	}

	// 纯骨架（有妻子）不应产 token
	if toks := scanKinTokens("有妻子"); len(toks) != 0 {
		t.Fatalf("纯骨架应无 token: %+v", toks)
	}
	// 停用词/功能字拒绝
	if toks := scanKinTokens("同住的哥哥"); len(toks) != 0 {
		// "同住" forward 被停用词拦截；"哥哥" backward 取到「同住」同样被拦
		t.Fatalf("停用词不应作为 token: %+v", toks)
	}
	// 去重：同一姓名被前后都扫到只留一次
	dup := scanKinTokens("林兰的姐姐林兰")
	if len(dup) != 1 || dup[0].Text != "林兰" || dup[0].Source != "kin_before" {
		t.Fatalf("去重失败: %+v", dup)
	}
	// 括号别名过长（>4? paren 不限长，只校验合法性）；未闭合括号忽略
	if toks := scanKinTokens("林兰（芳"); len(toks) != 0 {
		// 未闭合括号：segments 不拆括号，"林兰" 无称谓 → 无 token
		t.Fatalf("未闭合括号不应产 token: %+v", toks)
	}
	// 前向最多 4 字
	fw := scanKinTokens("姐姐林兰兰兰芳")
	if len(fw) != 1 || fw[0].Text != "林兰兰兰" {
		t.Fatalf("forward token 最多 4 字: %+v", fw)
	}
	// 称谓后紧跟「的」应跳过再取姓名
	fwDe := scanKinTokens("姐姐的林兰")
	if len(fwDe) != 1 || fwDe[0].Text != "林兰" || fwDe[0].Source != "kin_after" {
		t.Fatalf("forward 跳过的: %+v", fwDe)
	}
	// 称谓后的否定/谓语片段不应被截成伪人名 token；真实音译名保留
	for _, s := range []string{"和丈夫完全不认识", "和丈夫没联系", "和丈夫关系好", "和丈夫相处不错",
		"和丈夫基本不认识", "和丈夫几乎不认识", "和丈夫常联系", "和丈夫平时不联系"} {
		if toks := scanKinTokens(s); len(toks) != 0 {
			t.Fatalf("%q 谓语片段不应产 token: %+v", s, toks)
		}
	}
	if toks := scanKinTokens("姐姐阿不汗"); len(toks) != 1 || toks[0].Text != "阿不汗" {
		t.Fatalf("音译名不应被误过滤: %+v", toks)
	}

	validCases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"  ", false},
		{"女", false}, // 单字候选（如「（女）」）拒绝
		{"奥", false}, // 单字称谓前缀（如「奥姐」）拒绝
		{"同住", false},
		{"爸爸", false},
		{"前", false}, // 关系前缀字拒绝
		{"兼", false}, // 关系连接词拒绝
		{"林兰", true},
		{"李在", false},
		{"李前", false},
		{"李兼", false},
		{"阿不汗", true}, // 含「不」的真实音译名不能被全局功能字误伤
		{"Al", true},
	}
	for _, tc := range validCases {
		if got := validBuildNameToken(tc.in); got != tc.want {
			t.Errorf("validBuildNameToken(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if hasColonValue("a:b") != true || hasColonValue("a：b") != true || hasColonValue("ab") != false {
		t.Fatal("hasColonValue 判断错误")
	}
	if hasParenValue("a(b)") != true || hasParenValue("a（b") != true || hasParenValue("ab") != false {
		t.Fatal("hasParenValue 判断错误")
	}
}

func TestBuildHelpers_NoFalseTokensRegression(t *testing.T) {
	// 1. 全名含关系前缀「张甲：某时期前同事（女）」：不产生 女 / 前同事 / 某时期前 假 token
	toks1 := scanKinTokens("张甲：某时期前同事（女）")
	for _, tk := range toks1 {
		switch tk.Text {
		case "女", "前同事", "某时期前":
			t.Fatalf("不应产生假 token %q: %+v", tk.Text, toks1)
		}
	}
	if len(toks1) != 0 {
		t.Fatalf("关系前缀文本不应产生 kin/paren token: %+v", toks1)
	}

	// 2. 关系描述「张甲朋友兼前同事」：不产生 兼前同事 / 朋友兼前 假 token
	toks2 := scanKinTokens("张甲朋友兼前同事")
	for _, tk := range toks2 {
		if strings.Contains(tk.Text, "兼") || strings.Contains(tk.Text, "前") {
			t.Fatalf("不应产生含 兼/前 的假 token: %+v", toks2)
		}
	}
	if len(toks2) != 1 || toks2[0].Text != "张甲" || toks2[0].Source != "kin_before" {
		t.Fatalf("只应保留真实姓名 张甲，got %+v", toks2)
	}

	// 3. 称谓词前的单字「奥」不产出 token
	if toks := scanKinTokens("奥姐"); len(toks) != 0 {
		t.Fatalf("奥姐 不应产出单字 token: %+v", toks)
	}

	// 端到端：前同事（女）行不漏报、不误报
	rows := []model.UserProfileFact{
		{ID: "r1", Field: "重要关系", Value: "张甲：某时期前同事（女）"},
		{ID: "r2", Field: "重要关系", Value: "李乙：朋友兼前同事"},
	}
	raw := []BuildSeed{
		{Name: "张甲", SourceFactIDs: []string{"r1"}},
		{Name: "李乙", SourceFactIDs: []string{"r2"}},
	}
	_, issues := ValidateAndNormalizeBuildSeeds(rows, raw)
	if len(issues) != 0 {
		t.Fatalf("前同事（女）/朋友兼前同事 不应产生 coverage issue: %v", peIssueReasons(issues))
	}

	// 4. 别名含称谓词时，单字前缀不误报 coverage_missing；真实漏抽仍被抓
	rows2 := []model.UserProfileFact{
		{ID: "i1", Field: "重要关系", Value: "阿明：哥哥"},
		{ID: "f1", Field: "家庭结构", Value: "奥姐同住"},
		{ID: "f2", Field: "家庭结构", Value: "阿明父母在西安东郊，家中重心在其弟弟阿强"},
	}
	// 先单独验证：仅有 阿明 时，无法匹配的 阿强 被抓，单字 奥 不报
	seedsOnlyMing := []BuildSeed{{Name: "阿明", SourceFactIDs: []string{"i1"}}}
	_, issues2 := ValidateAndNormalizeBuildSeeds(rows2, seedsOnlyMing)
	if !peHasIssue(issues2, "coverage_missing", "阿强") {
		t.Fatalf("漏抽 阿强 应被抓 coverage_missing: %v", peIssueReasons(issues2))
	}
	if peHasIssue(issues2, "coverage_missing", "奥") {
		t.Fatalf("单字 奥 不应误报 coverage_missing: %v", peIssueReasons(issues2))
	}
	if peHasIssue(issues2, "coverage_missing", "阿明") {
		t.Fatalf("已提供 阿明 不应报 coverage_missing: %v", peIssueReasons(issues2))
	}
	// 别名 奥莉 的卡：奥姐同住 仍不因单字 奥/姐 报覆盖缺失（用奥莉来源无关行避免别名子串校验干扰）
	rows3 := []model.UserProfileFact{
		{ID: "o1", Field: "职业阶段", Value: "曾用名奥莉"},
		{ID: "f1", Field: "家庭结构", Value: "奥姐同住"},
	}
	raw3 := []BuildSeed{{Name: "王丙", Aliases: []string{"奥莉"}, SourceFactIDs: []string{"o1"}}}
	_, issues3 := ValidateAndNormalizeBuildSeeds(rows3, raw3)
	for _, is := range issues3 {
		if is.Kind == "coverage_missing" {
			t.Fatalf("奥姐同住 不应报 coverage_missing（含单字 奥）: %v", peIssueReasons(issues3))
		}
	}

	// 括号别名未收录（例如按 ASR 错字规则被丢弃）不阻断覆盖校验；主名缺失仍报。
	aliasDropRows := []model.UserProfileFact{{ID: "r1", Field: "重要关系", Value: "阿明（明哥）: 朋友"}}
	aliasDropSeeds, aliasDropIssues := ValidateAndNormalizeBuildSeeds(aliasDropRows, []BuildSeed{{Name: "阿明", SourceFactIDs: []string{"r1"}}})
	if len(aliasDropSeeds) != 1 || len(aliasDropIssues) != 0 {
		t.Fatalf("unmatched bracket alias should be ignored: seeds=%d issues=%v", len(aliasDropSeeds), peIssueReasons(aliasDropIssues))
	}
	// 名字只在括号里且未抽 seed（整行无任何匹配 token）仍必须报 coverage_missing。
	for _, tc := range []struct {
		name  string
		field string
		value string
	}{
		{"important_only_paren", "重要关系", "（常勇）: 弟弟"},
		{"family_only_paren", "家庭结构", "有个弟弟（常勇）同住"},
	} {
		rowsParen := []model.UserProfileFact{{ID: "rp", Field: tc.field, Value: tc.value}}
		_, issuesParen := ValidateAndNormalizeBuildSeeds(rowsParen, []BuildSeed{})
		if !peHasIssue(issuesParen, "coverage_missing", "常勇") {
			t.Fatalf("%s: 名字只在括号内且无 seed 应报 coverage_missing: %v", tc.name, peIssueReasons(issuesParen))
		}
	}

	// 5. 三条纯无名骨架样例放行
	rows4 := []model.UserProfileFact{
		{ID: "s1", Field: "家庭结构", Value: "有妻子"},
		{ID: "s2", Field: "家庭结构", Value: "父母在西安"},
		{ID: "s3", Field: "家庭结构", Value: "外婆同住"},
		{ID: "imp", Field: "重要关系", Value: "阿明：哥哥"},
	}
	seeds4, issues4 := ValidateAndNormalizeBuildSeeds(rows4, []BuildSeed{{Name: "阿明", SourceFactIDs: []string{"imp"}}})
	if len(seeds4) != 1 || len(issues4) != 0 {
		t.Fatalf("三条纯无名骨架应放行: seeds=%d issues=%v", len(seeds4), peIssueReasons(issues4))
	}
}

func TestValidateAndNormalizeBuildSeeds_ValidAndMerge(t *testing.T) {
	// 同一人跨两条种子合并：来源并集、别名去重排序、首个非空 relation/circle 保留、is_core OR
	rows := []model.UserProfileFact{
		{ID: "r1", UserID: "u1", Field: "重要关系", Value: "XY: 伴侣"},
		{ID: "r2", UserID: "u1", Field: "重要关系", Value: "XY: 朋友"},
	}
	raw := []BuildSeed{
		{Name: " XY ", Aliases: []string{" 小X "}, SourceFactIDs: []string{"r1"}, Relation: "  ", Circle: "", IsCore: false},
		{Name: "XY", Aliases: []string{"小X", "阿舟"}, SourceFactIDs: []string{"r1", "r2"}, Relation: "男朋友", Circle: "伴侣", IsCore: true},
	}
	seeds, issues := ValidateAndNormalizeBuildSeeds(rows, raw)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", peIssueReasons(issues))
	}
	if len(seeds) != 1 {
		t.Fatalf("同名种子应合并为 1 个，got %d: %+v", len(seeds), seeds)
	}
	s := seeds[0]
	if s.Name != "XY" || s.Relation != "男朋友" || s.Circle != "伴侣" || !s.IsCore || s.FieldOrigin != "重要关系" {
		t.Fatalf("合并后字段不符: %+v", s)
	}
	if !reflect.DeepEqual(s.SourceFactIDs, []string{"r1", "r2"}) {
		t.Fatalf("合并 SourceFactIDs = %v", s.SourceFactIDs)
	}
	if !reflect.DeepEqual(s.Aliases, []string{"小X", "阿舟"}) {
		t.Fatalf("合并别名去重排序 = %v", s.Aliases)
	}

	// 家庭结构来源 seed 保留 is_core 语义；括号别名与结构化 token 均命中
	rows2 := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "家庭结构", Value: "林兰（兰兰）: 姐姐"},
		{ID: "f2", UserID: "u1", Field: "家庭结构", Value: "陈芳同住"},
	}
	raw2 := []BuildSeed{
		{Name: "林兰", Aliases: []string{"兰兰", "林兰", "  "}, SourceFactIDs: []string{"f1"}, IsCore: true},
		{Name: "陈芳", SourceFactIDs: []string{"f2"}, IsCore: false},
	}
	seeds2, issues2 := ValidateAndNormalizeBuildSeeds(rows2, raw2)
	if len(issues2) != 0 {
		t.Fatalf("家庭结构 seeds 不应有 issue: %v", peIssueReasons(issues2))
	}
	byName := map[string]BuildSeed{}
	for _, sd := range seeds2 {
		byName[sd.Name] = sd
	}
	if li, ok := byName["林兰"]; !ok || !li.IsCore || li.FieldOrigin != "家庭结构" || !reflect.DeepEqual(li.Aliases, []string{"兰兰"}) {
		t.Fatalf("林兰 seed 不符: %+v", li)
	}
	if chen, ok := byName["陈芳"]; !ok || chen.IsCore || chen.FieldOrigin != "家庭结构" {
		t.Fatalf("陈芳 seed 不符: %+v", chen)
	}

	// 空名种子被忽略（无任何 seed 时也不应针对空种子报 unresolved）
	if seeds3, issues3 := ValidateAndNormalizeBuildSeeds(nil, []BuildSeed{{Name: "   ", SourceFactIDs: []string{"r1"}}}); len(seeds3) != 0 || len(issues3) != 0 {
		t.Fatalf("空名 seed 应跳过: %+v %v", seeds3, issues3)
	}
}

func TestValidateAndNormalizeBuildSeeds_Issues(t *testing.T) {
	rows := []model.UserProfileFact{
		{ID: "r_valid", Field: "重要关系", Value: "张三: 朋友"},
		{ID: "r_no_colon", Field: "重要关系", Value: "李四是我同事"},
		{ID: "r_unmatched", Field: "重要关系", Value: "王五: 伙伴"},
		{ID: "r_fam_unmatched", Field: "家庭结构", Value: "妹妹: 小美"},
		{ID: "r_fam_skeleton", Field: "家庭结构", Value: "有妻子"},
		{ID: "r_fam_imp_only", Field: "家庭结构", Value: "张三同住"},
		{ID: "r_empty", Field: "家庭结构", Value: "   "},
		{ID: "r_other", Field: "职业阶段", Value: "自由职业"},
		{ID: "r_fam_seed", Field: "家庭结构", Value: "陈芳同住"},
		{ID: "r_multi", Field: "重要关系", Value: "李雷(小李): 朋友"},
	}
	raw := []BuildSeed{
		{Name: "张三", Aliases: []string{"小三"}, SourceFactIDs: []string{"r_valid"}},
		{Name: "李", SourceFactIDs: []string{"r_no_colon"}}, // 主名非法
		{Name: "赵六"}, // 缺 source_fact_ids + 不在原文
		{Name: "钱七", SourceFactIDs: []string{"nope"}},                                                        // source_fact_id 不存在
		{Name: "孙八", SourceFactIDs: []string{"r_unmatched"}},                                                 // 不在来源原文
		{Name: "周九", SourceFactIDs: []string{"r_valid"}, Aliases: []string{"王", "爸爸", "A", " ", "周九", "小九"}}, // 别名非法 + 不在原文
		{Name: "吴十", Relation: strings.Repeat("关", 129), Circle: "非法圈", SourceFactIDs: []string{"r_valid"}},  // 关系超长 + circle 清空
		{Name: "陈芳", SourceFactIDs: []string{"r_fam_seed"}},
		{Name: "李雷", Aliases: []string{"小李"}, SourceFactIDs: []string{"r_multi"}},
		{Name: "韩梅", Aliases: []string{"小李"}, SourceFactIDs: []string{"r_multi"}}, // 别名与李雷冲突 → 匹配多个
	}
	seeds, issues := ValidateAndNormalizeBuildSeeds(rows, raw)

	// 种子保留（校验失败只报 issue，不静默丢）
	byName := map[string]BuildSeed{}
	for _, s := range seeds {
		byName[s.Name] = s
	}
	if len(seeds) != 10 {
		t.Fatalf("seeds 数 = %d, want 10", len(seeds))
	}
	if byName["李"].IsCore {
		t.Fatal("李 来自重要关系且未标 is_core，不应被强制 true")
	}
	if byName["吴十"].Circle != "" {
		t.Fatalf("非法 circle 应清空: %+v", byName["吴十"])
	}
	if byName["吴十"].FieldOrigin != "重要关系" || byName["吴十"].IsCore {
		t.Fatalf("吴十 重要关系来源应仅保留 FieldOrigin、不强制 is_core: %+v", byName["吴十"])
	}
	if byName["周九"].Aliases == nil || len(byName["周九"].Aliases) != 1 || byName["周九"].Aliases[0] != "小九" {
		t.Fatalf("周九 别名应只保留小九: %+v", byName["周九"].Aliases)
	}
	if byName["陈芳"].FieldOrigin != "家庭结构" || byName["陈芳"].IsCore {
		t.Fatalf("陈芳 FieldOrigin/IsCore: %+v", byName["陈芳"])
	}

	// 逐类断言
	for _, tc := range []struct {
		kind string
		sub  string
	}{
		{"unresolved", "seed 主名非法"},
		{"unresolved", "缺少 source_fact_ids"},
		{"unresolved", "source_fact_id nope 不存在"},
		{"unresolved", "主名/别名不在来源原文中"},
		{"unresolved", "别名非法"},
		{"unresolved", "关系超长"},
		{"unresolved", "无冒号/异常前缀"},
		{"coverage_missing", "未匹配任何 seed"},
		{"coverage_missing", "匹配多个 seed"},
	} {
		if !peHasIssue(issues, tc.kind, tc.sub) {
			t.Errorf("缺少 issue %s %q；实际: %v", tc.kind, tc.sub, peIssueReasons(issues))
		}
	}
	// 行本身的问题
	if !peHasIssue(issues, "unresolved", "无冒号/异常前缀") {
		t.Fatal("重要关系 无冒号 应报警")
	}
	// 别名非法问题至少 3 条（王/爸爸/A + 其它）
	if n := peCountIssue(issues, "unresolved", "别名非法"); n < 3 {
		t.Fatalf("非法别名 issue 数 = %d，期望 ≥3（王/爸爸/A）", n)
	}
	// 纯无名骨架 / 只含重要关系来源 seed 的家庭结构行不应报 issue
	for _, is := range issues {
		if is.FactID == "r_fam_skeleton" || is.FactID == "r_fam_imp_only" || is.FactID == "r_empty" || is.FactID == "r_other" {
			t.Errorf("骨架/无关行不应报 issue: %+v", is)
		}
	}
	// 家庭结构未匹配行：structured token 未匹配
	if !peHasIssue(issues, "coverage_missing", "妹妹") {
		t.Errorf("家庭结构未匹配 token 应报 coverage_missing: %v", peIssueReasons(issues))
	}
	// 重要关系 token 未匹配
	if !peHasIssue(issues, "coverage_missing", "王五") {
		t.Errorf("重要关系 王五 未匹配应报 coverage_missing: %v", peIssueReasons(issues))
	}
}

func TestValidateAndNormalizeBuildSeeds_SourceSubstringAndFieldOrigin(t *testing.T) {
	// 主名不在原文但别名在原文也算通过
	rows := []model.UserProfileFact{
		{ID: "r1", Field: "重要关系", Value: "小明: 弟弟"},
		{ID: "r_other", Field: "职业阶段", Value: "张三的资料"},
	}
	raw := []BuildSeed{{Name: "张小明", Aliases: []string{"小明"}, SourceFactIDs: []string{"r1"}}}
	_, issues := ValidateAndNormalizeBuildSeeds(rows, raw)
	if len(issues) != 0 {
		// 但行内 token 小明应命中别名 → 无 issue
		t.Fatalf("别名在原文中应通过: %v", peIssueReasons(issues))
	}

	// 多个 source_fact_id 其中一个不存在：仍报存在性 issue，且不进行子串校验
	raw2 := []BuildSeed{{Name: "张三", Aliases: []string{"三哥"}, SourceFactIDs: []string{"r1", "missing"}}}
	_, issues2 := ValidateAndNormalizeBuildSeeds(rows, raw2)
	if !peHasIssue(issues2, "unresolved", "missing 不存在") {
		t.Fatalf("应报 missing 不存在: %v", peIssueReasons(issues2))
	}
	if peHasIssue(issues2, "unresolved", "不在来源原文中") {
		t.Fatalf("存在性失败时不应再做子串校验: %v", peIssueReasons(issues2))
	}

	// FieldOrigin 预设非空且来源无法推导（非重要关系/家庭结构）时保留预设值
	raw3 := []BuildSeed{{Name: "张三", Aliases: []string{"三哥"}, SourceFactIDs: []string{"r_other"}, FieldOrigin: "预设来源"}}
	seeds3, issues3 := ValidateAndNormalizeBuildSeeds(rows, raw3)
	if len(seeds3) != 1 || seeds3[0].FieldOrigin != "预设来源" || seeds3[0].IsCore {
		t.Fatalf("预设 FieldOrigin 应保留: %+v %v", seeds3, peIssueReasons(issues3))
	}
	for _, is := range issues3 {
		if is.Reason != "" && strings.Contains(is.Reason, "张三") {
			t.Fatalf("张三 seed 本身不应有 issue: %v", peIssueReasons(issues3))
		}
	}

	// 空 rows 但 seed 带 source id → 不存在
	_, issues4 := ValidateAndNormalizeBuildSeeds(nil, []BuildSeed{{Name: "张三", Aliases: []string{"三哥"}, SourceFactIDs: []string{"r1"}}})
	if !peHasIssue(issues4, "unresolved", "r1 不存在") {
		t.Fatalf("空 rows 应报 source 不存在: %v", peIssueReasons(issues4))
	}
}

func TestBuildHelpers_SeedMatchersAndOrigin(t *testing.T) {
	seeds := []BuildSeed{
		{Name: "林兰", Aliases: []string{"兰兰", " 兰兰 ", ""}, SourceFactIDs: []string{"r1", "r2"}},
		{Name: "", SourceFactIDs: []string{"r3"}},
		{Name: "王芳", Aliases: []string{"兰兰"}, SourceFactIDs: []string{"r2"}},
	}
	m := seedMatchers(seeds)
	if !reflect.DeepEqual(m["林兰"], []int{0}) {
		t.Fatalf("林兰 matcher = %v", m["林兰"])
	}
	if !reflect.DeepEqual(m["兰兰"], []int{0, 2}) {
		t.Fatalf("兰兰 matcher 应含 seed 0 与 2 且不重复: %v", m["兰兰"])
	}
	rows := map[string]model.UserProfileFact{
		"r1": {ID: "r1", Field: "家庭结构"},
		"r2": {ID: "r2", Field: "重要关系"},
	}
	s := BuildSeed{SourceFactIDs: []string{"r1", "r2"}}
	if got := seedFieldOrigin(&s, rows); got != "重要关系" {
		t.Fatalf("重要关系应优先于家庭结构: %q", got)
	}
	s2 := BuildSeed{SourceFactIDs: []string{"r1"}}
	if got := seedFieldOrigin(&s2, rows); got != "家庭结构" {
		t.Fatalf("只含家庭结构来源: %q", got)
	}
	s3 := BuildSeed{SourceFactIDs: []string{"none"}}
	if got := seedFieldOrigin(&s3, rows); got != "" {
		t.Fatalf("未知来源应返回空: %q", got)
	}
	if !seedContainsAnyText(&BuildSeed{Name: "林兰", Aliases: []string{"兰兰"}}, "找 兰兰 玩") {
		t.Fatal("别名子串命中应 true")
	}
	if seedContainsAnyText(&BuildSeed{Name: "林兰"}, "王五") {
		t.Fatal("未命中应 false")
	}
	if strings.Join(mergeStringSet([]string{"a", "b", "a", ""}, []string{"c", "b"}), ",") != "a,b,c" {
		t.Fatal("mergeStringSet 去重保序错误")
	}
	if got := mergeAliasList([]string{"B"}, []string{"a"}); !reflect.DeepEqual(got, []string{"a", "B"}) {
		t.Fatalf("mergeAliasList 应排序去重: %v", got)
	}
}

func TestCanonicalRowHash_People(t *testing.T) {
	tm := time.Date(2026, 12, 27, 10, 0, 0, 123000000, time.UTC)
	if canonicalTime(time.Time{}) != nil {
		t.Fatal("零时间 canonicalTime 应为 nil")
	}
	if canonicalTime(tm) != "2026-12-27T10:00:00.123Z" {
		t.Fatalf("canonicalTime = %v", canonicalTime(tm))
	}
	merged := "keep"
	base := model.Person{
		ID: "p1", UserID: "u1", Name: "阿舟", Aliases: `["B","A"]`, Circle: "家人", Relation: "弟弟",
		IsCore: true, Summary: "摘要", Status: model.PersonStatusMerged, MergedInto: &merged,
		LastMentionedAt: &tm, CreatedAt: tm.Add(-time.Hour), UpdatedAt: tm,
	}
	h, err := CanonicalRowHash("people", base)
	if err != nil || len(h) != 64 {
		t.Fatalf("CanonicalRowHash = %q, %v", h, err)
	}
	h2, _ := CanonicalRowHash("people", &base)
	if h != h2 {
		t.Fatal("值与指针 hash 应一致")
	}
	h3, _ := CanonicalRowHash("people", base)
	if h != h3 {
		t.Fatal("幂等：重复计算应一致")
	}

	// 别名顺序/JSON 空值/nil 归一
	a1 := base
	a1.Aliases = `["A","B"]`
	if hh, _ := CanonicalRowHash("people", a1); hh != h {
		t.Fatal("别名顺序不应影响 hash")
	}
	a2 := base
	a2.Aliases = ""
	a3 := base
	a3.Aliases = "[]"
	ha2, _ := CanonicalRowHash("people", a2)
	ha3, _ := CanonicalRowHash("people", a3)
	if ha2 != ha3 {
		t.Fatal("空 aliases 与 [] 应归一")
	}
	// 损坏别名 JSON 退回原串，稳定且与合法 JSON 不同
	bad1 := base
	bad1.Aliases = "{bad"
	bad2 := base
	bad2.Aliases = "{bad"
	hb1, _ := CanonicalRowHash("people", bad1)
	hb2, _ := CanonicalRowHash("people", bad2)
	if hb1 != hb2 || hb1 == h {
		t.Fatal("损坏别名 JSON 应稳定且不同于合法值")
	}
	// nil/空串/空白 nullable 归一
	n1 := base
	n1.MergedInto = nil
	n2 := base
	n2.MergedInto = peStrPtr("")
	n3 := base
	n3.MergedInto = peStrPtr("   ")
	hn1, _ := CanonicalRowHash("people", n1)
	hn2, _ := CanonicalRowHash("people", n2)
	hn3, _ := CanonicalRowHash("people", n3)
	if hn1 != hn2 || hn1 != hn3 {
		t.Fatal("nullable string nil/空/空白应归一")
	}
	// 零时间与 nil 归一
	nilTime := base
	nilTime.LastMentionedAt = nil
	zeroTime := base
	zeroTime.LastMentionedAt = peTimePtr(time.Time{})
	hnt, _ := CanonicalRowHash("people", nilTime)
	hzt, _ := CanonicalRowHash("people", zeroTime)
	if hnt != hzt {
		t.Fatal("零时间应等同 nil")
	}
	// 不同时区同一时刻应一致
	sameInstant := base
	sameInstant.LastMentionedAt = peTimePtr(tm.In(time.FixedZone("CST", 8*3600)))
	if hs, _ := CanonicalRowHash("people", sameInstant); hs != h {
		t.Fatal("同一时刻不同时区应一致")
	}

	// 字段敏感性
	muts := []struct {
		name   string
		mutate func(*model.Person)
	}{
		{"id", func(p *model.Person) { p.ID = "p2" }},
		{"user_id", func(p *model.Person) { p.UserID = "u2" }},
		{"name", func(p *model.Person) { p.Name = "林兰" }},
		{"aliases", func(p *model.Person) { p.Aliases = `["A","C"]` }},
		{"circle", func(p *model.Person) { p.Circle = "朋友" }},
		{"relation", func(p *model.Person) { p.Relation = "表哥" }},
		{"is_core", func(p *model.Person) { p.IsCore = false }},
		{"summary", func(p *model.Person) { p.Summary = "新摘要" }},
		{"status", func(p *model.Person) { p.Status = model.PersonStatusActive }},
		{"merged_into", func(p *model.Person) { p.MergedInto = peStrPtr("other") }},
		{"last_mentioned_at", func(p *model.Person) { p.LastMentionedAt = peTimePtr(tm.Add(time.Second)) }},
		{"created_at", func(p *model.Person) { p.CreatedAt = p.CreatedAt.Add(time.Second) }},
		{"updated_at", func(p *model.Person) { p.UpdatedAt = p.UpdatedAt.Add(time.Second) }},
	}
	for _, m := range muts {
		t.Run("people_"+m.name, func(t *testing.T) {
			cp := base
			m.mutate(&cp)
			hh, err := CanonicalRowHash("people", cp)
			if err != nil {
				t.Fatalf("hash: %v", err)
			}
			if hh == h {
				t.Fatalf("修改 %s 后 hash 未变化", m.name)
			}
		})
	}

	// 类型错误 / 未知表
	if _, err := CanonicalRowHash("people", model.PersonFact{}); err == nil {
		t.Fatal("people 传错类型应报错")
	}
	if _, err := CanonicalRowHash("people", (*model.Person)(nil)); err == nil {
		t.Fatal("people nil 指针应报错")
	}
	if _, err := CanonicalRowHash("people", nil); err == nil {
		t.Fatal("people nil 应报错")
	}
	if _, err := CanonicalRowHash("unknown", base); err == nil {
		t.Fatal("未知表应报错")
	}
}

func TestCanonicalRowHash_OtherTables(t *testing.T) {
	tm := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// person_facts
	fbase := model.PersonFact{
		ID: "f1", UserID: "u1", PersonID: "p1", Quote: "原话", QuoteHash: PersonQuoteHash("原话"),
		Topic: "家庭", SaidAt: tm, SourceType: model.PersonSourceMessage, SourceID: "m1",
		SourceConvID: peStrPtr("c1"), EventID: peStrPtr("e1"), MemoryID: peStrPtr("mem1"),
		Status: model.PersonFactStatusActive, CreatedAt: tm, UpdatedAt: tm,
	}
	hf, err := CanonicalRowHash("person_facts", fbase)
	if err != nil {
		t.Fatalf("person_facts hash: %v", err)
	}
	if hp, _ := CanonicalRowHash("person_facts", &fbase); hp != hf {
		t.Fatal("person_facts 值与指针应一致")
	}
	// nullable 空串/空白归一为 null
	fNil := fbase
	fNil.SourceConvID, fNil.EventID, fNil.MemoryID = nil, nil, nil
	fEmpty := fbase
	fEmpty.SourceConvID, fEmpty.EventID, fEmpty.MemoryID = peStrPtr(""), peStrPtr("  "), peStrPtr("")
	hNil, _ := CanonicalRowHash("person_facts", fNil)
	if hEmpty, _ := CanonicalRowHash("person_facts", fEmpty); hEmpty != hNil {
		t.Fatal("person_facts nullable 空串/空白应与 nil 归一")
	}
	if hNil == hf {
		t.Fatal("非空 nullable 字段不应被归一成 null")
	}
	fMuts := []struct {
		name   string
		mutate func(*model.PersonFact)
	}{
		{"id", func(f *model.PersonFact) { f.ID = "f2" }},
		{"user_id", func(f *model.PersonFact) { f.UserID = "u2" }},
		{"person_id", func(f *model.PersonFact) { f.PersonID = "p2" }},
		{"quote", func(f *model.PersonFact) { f.Quote = "新原话" }},
		{"quote_hash", func(f *model.PersonFact) { f.QuoteHash = "deadbeef" }},
		{"topic", func(f *model.PersonFact) { f.Topic = "工作" }},
		{"said_at", func(f *model.PersonFact) { f.SaidAt = tm.Add(time.Second) }},
		{"source_type", func(f *model.PersonFact) { f.SourceType = model.PersonSourceMemory }},
		{"source_id", func(f *model.PersonFact) { f.SourceID = "m2" }},
		{"source_conv_id", func(f *model.PersonFact) { f.SourceConvID = peStrPtr("c2") }},
		{"event_id", func(f *model.PersonFact) { f.EventID = peStrPtr("e2") }},
		{"memory_id", func(f *model.PersonFact) { f.MemoryID = peStrPtr("mem2") }},
		{"status", func(f *model.PersonFact) { f.Status = model.PersonFactStatusRemoved }},
		{"created_at", func(f *model.PersonFact) { f.CreatedAt = tm.Add(time.Second) }},
		{"updated_at", func(f *model.PersonFact) { f.UpdatedAt = tm.Add(time.Second) }},
	}
	for _, m := range fMuts {
		cp := fbase
		m.mutate(&cp)
		if hh, err := CanonicalRowHash("person_facts", cp); err != nil || hh == hf {
			t.Errorf("修改 person_facts.%s 后 hash 应变化 (err=%v)", m.name, err)
		}
	}
	if _, err := CanonicalRowHash("person_facts", model.Person{}); err == nil {
		t.Fatal("person_facts 传错类型应报错")
	}
	if _, err := CanonicalRowHash("person_facts", (*model.PersonFact)(nil)); err == nil {
		t.Fatal("person_facts nil 指针应报错")
	}

	// person_topics
	tbase := model.PersonTopic{ID: "t1", UserID: "u1", Name: "家庭", Embedding: "[1,0]", IsSeed: true, CreatedAt: tm}
	ht, err := CanonicalRowHash("person_topics", tbase)
	if err != nil {
		t.Fatalf("person_topics hash: %v", err)
	}
	if hp, _ := CanonicalRowHash("person_topics", &tbase); hp != ht {
		t.Fatal("person_topics 值与指针应一致")
	}
	tMuts := []struct {
		name   string
		mutate func(*model.PersonTopic)
	}{
		{"id", func(x *model.PersonTopic) { x.ID = "t2" }},
		{"user_id", func(x *model.PersonTopic) { x.UserID = "u2" }},
		{"name", func(x *model.PersonTopic) { x.Name = "工作" }},
		{"embedding", func(x *model.PersonTopic) { x.Embedding = "[0,1]" }},
		{"is_seed", func(x *model.PersonTopic) { x.IsSeed = false }},
		{"created_at", func(x *model.PersonTopic) { x.CreatedAt = tm.Add(time.Second) }},
	}
	for _, m := range tMuts {
		cp := tbase
		m.mutate(&cp)
		if hh, err := CanonicalRowHash("person_topics", cp); err != nil || hh == ht {
			t.Errorf("修改 person_topics.%s 后 hash 应变化 (err=%v)", m.name, err)
		}
	}
	if _, err := CanonicalRowHash("person_topics", model.Person{}); err == nil {
		t.Fatal("person_topics 传错类型应报错")
	}
	if _, err := CanonicalRowHash("person_topics", (*model.PersonTopic)(nil)); err == nil {
		t.Fatal("person_topics nil 指针应报错")
	}

	// user_profile_facts
	ob, ls, inv := tm.Add(-2*time.Hour), tm.Add(-time.Hour), tm
	ufbase := model.UserProfileFact{
		ID: "uf1", UserID: "u1", Field: "重要关系", Value: "XY: 伴侣", Status: model.FactStatusActive,
		BatchID: "b1", ObservedAt: &ob, LastSeenAt: &ls, EvidenceCount: 2, SourceMsgID: "msg1",
		Source: model.FactSourceUser, InvalidatedAt: &inv, CreatedAt: tm,
	}
	hu, err := CanonicalRowHash("user_profile_facts", ufbase)
	if err != nil {
		t.Fatalf("user_profile_facts hash: %v", err)
	}
	if hp, _ := CanonicalRowHash("user_profile_facts", &ufbase); hp != hu {
		t.Fatal("user_profile_facts 值与指针应一致")
	}
	uMuts := []struct {
		name   string
		mutate func(*model.UserProfileFact)
	}{
		{"id", func(x *model.UserProfileFact) { x.ID = "uf2" }},
		{"user_id", func(x *model.UserProfileFact) { x.UserID = "u2" }},
		{"field", func(x *model.UserProfileFact) { x.Field = "家庭结构" }},
		{"value", func(x *model.UserProfileFact) { x.Value = "新值" }},
		{"status", func(x *model.UserProfileFact) { x.Status = model.FactStatusOutdated }},
		{"batch_id", func(x *model.UserProfileFact) { x.BatchID = "b2" }},
		{"observed_at", func(x *model.UserProfileFact) { x.ObservedAt = peTimePtr(tm) }},
		{"last_seen_at", func(x *model.UserProfileFact) { x.LastSeenAt = peTimePtr(tm) }},
		{"evidence_count", func(x *model.UserProfileFact) { x.EvidenceCount = 3 }},
		{"source_msg_id", func(x *model.UserProfileFact) { x.SourceMsgID = "msg2" }},
		{"source", func(x *model.UserProfileFact) { x.Source = model.FactSourceUserStated }},
		{"invalidated_at", func(x *model.UserProfileFact) { x.InvalidatedAt = peTimePtr(tm.Add(time.Second)) }},
		{"created_at", func(x *model.UserProfileFact) { x.CreatedAt = tm.Add(time.Second) }},
	}
	for _, m := range uMuts {
		cp := ufbase
		m.mutate(&cp)
		if hh, err := CanonicalRowHash("user_profile_facts", cp); err != nil || hh == hu {
			t.Errorf("修改 user_profile_facts.%s 后 hash 应变化 (err=%v)", m.name, err)
		}
	}
	if _, err := CanonicalRowHash("user_profile_facts", model.Person{}); err == nil {
		t.Fatal("user_profile_facts 传错类型应报错")
	}
	if _, err := CanonicalRowHash("user_profile_facts", (*model.UserProfileFact)(nil)); err == nil {
		t.Fatal("user_profile_facts nil 指针应报错")
	}
}

func TestValidateAndNormalizeBuildSeeds_CJTwoLetterAliasAndNegationPredicate(t *testing.T) {
	rows := []model.UserProfileFact{
		{ID: "r_wife", Field: "家庭结构", Value: "妻子CJ（常姣），西安本地人"},
		{ID: "r_grandma", Field: "家庭结构", Value: "CJ的外婆同住"},
		{ID: "r_parents", Field: "家庭结构", Value: "CJ父母在西安东郊，家中重心在其弟弟常勇"},
		{ID: "r_friend", Field: "重要关系", Value: "于若洋：CJ的朋友；与CJ工作交集很多，和CJ丈夫完全不认识"},
	}
	raw := []BuildSeed{
		{Name: "常姣", Aliases: []string{"CJ"}, SourceFactIDs: []string{"r_wife"}},
		{Name: "常勇", SourceFactIDs: []string{"r_parents"}},
		{Name: "于若洋", SourceFactIDs: []string{"r_friend"}},
	}
	seeds, issues := ValidateAndNormalizeBuildSeeds(rows, raw)
	if len(issues) != 0 {
		t.Fatalf("2 字母 ASCII 别名 + 否定谓语不应阻断: %v", peIssueReasons(issues))
	}
	if len(seeds) != 3 {
		t.Fatalf("seeds = %d, want 3: %+v", len(seeds), seeds)
	}
	for _, s := range seeds {
		if s.Name == "常姣" && (len(s.Aliases) != 1 || s.Aliases[0] != "CJ") {
			t.Fatalf("常姣 别名为 %v，want [CJ]", s.Aliases)
		}
	}
}
