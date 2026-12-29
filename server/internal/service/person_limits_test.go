package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

func TestPersonLimits_NormalizePersonText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"空串", "", ""},
		{"首尾空白", "  阿舟  ", "阿舟"},
		{"大小写折叠", "  Alice  Smith ", "alice smith"},
		{"全角转半角", "ＡＢＣ　　ｄｅ", "abc de"},
		{"多空白折叠", "a\t\n  b", "a b"},
		{"全角空格分隔", "ＸＹ　小Ｘ", "xy 小x"},
		{"不用简繁映射", "陳大文", "陳大文"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizePersonText(tc.in); got != tc.want {
				t.Fatalf("NormalizePersonText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	if got := normalizeForMatch("  Bob  "); got != "bob" {
		t.Fatalf("normalizeForMatch = %q", got)
	}
}

func TestPersonLimits_QuoteHash(t *testing.T) {
	// 固定向量：sha256("hello") 的公开已知值，防止算法口径漂移。
	const wantHello = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := PersonQuoteHash("hello"); got != wantHello {
		t.Fatalf("PersonQuoteHash(hello) = %s, want %s", got, wantHello)
	}
	sum := sha256.Sum256([]byte("用户原话"))
	if got := PersonQuoteHash("用户原话"); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("PersonQuoteHash 与 sha256 不一致")
	}
	if PersonQuoteHash("a") == PersonQuoteHash("b") {
		t.Fatal("不同原文 hash 不应相同")
	}
}

func TestPersonLimits_AliasesJSON(t *testing.T) {
	if got, err := EncodePersonAliases(nil); err != nil || got != "[]" {
		t.Fatalf("EncodePersonAliases(nil) = %q, %v", got, err)
	}
	if got, err := EncodePersonAliases([]string{"阿舟", "XY"}); err != nil || got != `["阿舟","XY"]` {
		t.Fatalf("EncodePersonAliases = %q, %v", got, err)
	}
	if got, err := DecodePersonAliases(""); err != nil || got != nil {
		t.Fatalf("DecodePersonAliases(empty) = %v, %v", got, err)
	}
	if got, err := DecodePersonAliases("   "); err != nil || got != nil {
		t.Fatalf("DecodePersonAliases(blank) = %v, %v", got, err)
	}
	got, err := DecodePersonAliases(`["阿舟","XY"]`)
	if err != nil || len(got) != 2 || got[0] != "阿舟" || got[1] != "XY" {
		t.Fatalf("DecodePersonAliases = %v, %v", got, err)
	}
	if _, err := DecodePersonAliases("{bad"); err == nil {
		t.Fatal("损坏 JSON 应返回错误")
	}
}

func TestPersonLimits_ValidatePersonName(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"空串", "", true},
		{"纯空白", "   ", true},
		{"单字", "李", true},
		{"两字", "李四", false},
		{"两字带空白", "  李四  ", false},
		{"英文两字", "Al", false},
		{"64 字边界", strings.Repeat("字", 64), false},
		{"65 字超限", strings.Repeat("字", 65), true},
		{"组合字符规范化后不足两字", "a\u0301", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePersonName(tc.in)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidatePersonName(%q) 期望报错", tc.in)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidatePersonName(%q) 意外报错: %v", tc.in, err)
			}
		})
	}
}

func TestPersonLimits_IsPersonAliasStopWord(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"爸爸", true},
		{" 老妈 ", true},
		{"THE", true},
		{"the", true},
		{"the cat", false},
		{"父 母", true}, // 去空格二次命中中文停用表
		{"阿舟", false},
		{"Alice", false},
		{"今天", true},
	}
	for _, tc := range cases {
		if got := IsPersonAliasStopWord(tc.in); got != tc.want {
			t.Errorf("IsPersonAliasStopWord(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestPersonLimits_ValidatePersonAlias(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"空串", "", true},
		{"纯空白", "  ", true},
		{"单字", "李", true},
		{"中文两字", "阿舟", false},
		{"带空白两字", "  阿舟  ", false},
		{"32 字边界", strings.Repeat("名", 32), false},
		{"33 字超限", strings.Repeat("名", 33), true},
		{"泛称爸爸", "爸爸", true},
		{"英文停用词", "the", true},
		{"两字母英文停用词", "is", true},
		{"两字母姓氏拼音停用", "He", true},
		{"两字母冠词停用", "an", true},
		{"两字母英文", "Al", false},
		{"两字母大写英文", "CJ", false},
		{"单字母数字", "a1", true},
		{"纯数字两字", "12", false}, // 无字母不触发英文最短 2 字母规则
		{"三字母英文", "Bob", false},
		{"带空格英文", "ab cd", false},
		{"带标点英文不按纯 ASCII 处理", "Bo.", false},
		{"英文加中文不按纯 ASCII 处理", "XY小", false},
		{"组合字符规范化后不足两字", "a\u0301", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePersonAlias(tc.in)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidatePersonAlias(%q) 期望报错", tc.in)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidatePersonAlias(%q) 意外报错: %v", tc.in, err)
			}
		})
	}
}

func TestPersonLimits_ValidatePersonAliases(t *testing.T) {
	if got, err := ValidatePersonAliases(nil); err != nil || got != nil {
		t.Fatalf("nil -> %v, %v", got, err)
	}
	if got, err := ValidatePersonAliases([]string{}); err != nil || got != nil {
		t.Fatalf("empty -> %v, %v", got, err)
	}
	got, err := ValidatePersonAliases([]string{" 阿舟 ", "CAT", "阿舟", "cat", "兰兰"})
	if err != nil {
		t.Fatalf("valid aliases err: %v", err)
	}
	want := []string{"阿舟", "CAT", "兰兰"} // 规范化去重，保留首次出现的 trim 形式
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if _, err := ValidatePersonAliases([]string{"阿舟", "爸爸"}); err == nil {
		t.Fatal("含非法别名应报错")
	}
	over := make([]string, 21)
	for i := range over {
		over[i] = "别名" + strings.Repeat("字", i+1)
	}
	if _, err := ValidatePersonAliases(over); err == nil {
		t.Fatal("超过 20 个别名应报错")
	}
	exact := make([]string, 20)
	for i := range exact {
		exact[i] = "别名" + strings.Repeat("字", i+1)
	}
	if out, err := ValidatePersonAliases(exact); err != nil || len(out) != 20 {
		t.Fatalf("20 个别名应通过: len=%d err=%v", len(out), err)
	}
}

func TestPersonLimits_RelationCircleQuoteTopic(t *testing.T) {
	if err := ValidatePersonRelation(strings.Repeat("关", 128)); err != nil {
		t.Fatalf("128 字 relation 应通过: %v", err)
	}
	if err := ValidatePersonRelation("  " + strings.Repeat("关", 128) + "  "); err != nil {
		t.Fatalf("trim 后 128 字应通过: %v", err)
	}
	if err := ValidatePersonRelation(strings.Repeat("关", 129)); err == nil {
		t.Fatal("129 字 relation 应报错")
	}

	for _, v := range model.PersonCircleValues() {
		if err := ValidatePersonCircle(v); err != nil {
			t.Errorf("circle %q 应通过: %v", v, err)
		}
	}
	if err := ValidatePersonCircle(""); err != nil {
		t.Fatalf("空 circle 应通过: %v", err)
	}
	if err := ValidatePersonCircle("  家人  "); err != nil {
		t.Fatalf("trim 后合法 circle 应通过: %v", err)
	}
	if err := ValidatePersonCircle("陌生"); err == nil {
		t.Fatal("非法枚举应报错")
	}
	if err := ValidatePersonCircle(strings.Repeat("家", 17)); err == nil {
		t.Fatal("超 16 字 circle 应报错")
	}

	if err := ValidatePersonQuote("   "); err == nil {
		t.Fatal("空白 quote 应报错")
	}
	if err := ValidatePersonQuote(strings.Repeat("话", 2000)); err != nil {
		t.Fatalf("2000 字 quote 应通过: %v", err)
	}
	if err := ValidatePersonQuote(strings.Repeat("话", 2001)); err == nil {
		t.Fatal("2001 字 quote 应报错")
	}

	if got := NormalizePersonTopic("  "); got != "其它" {
		t.Fatalf("空 topic -> %q", got)
	}
	if got := NormalizePersonTopic("  健康  "); got != "健康" {
		t.Fatalf("trim topic -> %q", got)
	}
	long := strings.Repeat("题", 40)
	if got := NormalizePersonTopic(long); len([]rune(got)) != PersonTopicMaxRunes {
		t.Fatalf("超长 topic 应截断到 %d，得到 %d", PersonTopicMaxRunes, len([]rune(got)))
	}

	seeds := PersonTopicSeeds()
	if len(seeds) != 12 {
		t.Fatalf("种子 topic 数量 = %d, want 12", len(seeds))
	}
	seedSet := peIDSet(seeds)
	for _, want := range []string{"家庭", "社交", "工作", "住址", "兴趣", "饮食", "健康", "金钱", "习惯", "偏好", "经历", "其它"} {
		if !seedSet[want] {
			t.Errorf("缺少种子 topic %q", want)
		}
	}
}

func TestPersonLimits_ContainsAliasTokenAndASCII(t *testing.T) {
	cases := []struct {
		text  string
		token string
		want  bool
	}{
		{"", "XY", false},
		{"找 XY", "", false},
		{"XY", "XY", true},
		{"找 xy 聊聊", "XY", true},
		{"阿舟的弟弟", "阿舟", true},
		{"category", "cat", false},
		{"concat", "cat", false},
		{"cat2", "cat", false},
		{"the cat!", "cat", true},
		{"cat", "category", false},
		{"alice", "al", false},
		{"  a l  ", "al", false},
		{"  al ", "al", true},
		{"ＡＬＩＣＥ", "alice", true},
		{"有  个 人", "个人", false},
		{"有个人", "个人", true},
	}
	for _, tc := range cases {
		if got := ContainsAliasToken(tc.text, tc.token); got != tc.want {
			t.Errorf("ContainsAliasToken(%q, %q) = %v, want %v", tc.text, tc.token, got, tc.want)
		}
	}

	if !IsASCIIWord("abc 123") || !IsASCIIWord("ABC") || !IsASCIIWord("") {
		t.Fatal("纯 ASCII 字母数字空格应判 true")
	}
	if IsASCIIWord("中文") || IsASCIIWord("a-b") || IsASCIIWord("abc_def") {
		t.Fatal("含非 ASCII 字母数字空格应判 false")
	}
	if isASCIILatinAlias("") || isASCIILatinAlias("１２") || !isASCIILatinAlias("bob 2") {
		t.Fatal("isASCIILatinAlias 判断错误")
	}
}

func TestPersonLimits_SortAliases(t *testing.T) {
	got := SortAliases([]string{" 阿舟 ", "xy", "XY", "", "  ", "Bob", "阿舟"})
	want := []string{"Bob", "xy", "阿舟"} // 规范化去重保留首次出现的写法
	if len(got) != len(want) {
		t.Fatalf("SortAliases = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortAliases = %v, want %v", got, want)
		}
	}
	if out := SortAliases(nil); len(out) != 0 {
		t.Fatalf("nil aliases -> %v", out)
	}
}
