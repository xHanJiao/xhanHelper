package service

import (
	"reflect"
	"testing"
)

func identitySignalSet(signals []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range signals {
		out[s] = true
	}
	return out
}

func TestPersonIdentityTokens(t *testing.T) {
	got := PersonIdentityTokens(" 小任幸 ", []string{"", "任幸", "XIAO REN XING", "小任幸"})
	want := []string{"小任幸", "任幸", "xiao ren xing"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokens = %v, want %v", got, want)
	}
	if got := PersonIdentityTokens("", nil); len(got) != 0 {
		t.Fatalf("empty tokens = %v", got)
	}
}

func TestPersonIdentitySignals(t *testing.T) {
	cases := []struct {
		a, b string
		want []string
		not  []string
	}{
		{"常珍", "长征", []string{PersonIdentityPinyinSame}, []string{PersonIdentityEditSameLen}},
		{"任幸", "任星", []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame}, nil},
		{"任恒飞", "任恒远", []string{PersonIdentityEditSameLen}, []string{PersonIdentityPinyinSame, PersonIdentityEditNear}},
		{"常勇", "常龙", []string{PersonIdentityEditSameLen, PersonIdentityPinyinNear}, nil},
		{"老cj", "CJ", []string{PersonIdentityPrefixNickname}, nil},
		{"小任幸", "任幸", []string{PersonIdentityPrefixNickname}, nil},
		{"阿勇", "常勇", []string{PersonIdentityEditSameLen, PersonIdentityShortNickname}, []string{PersonIdentityPrefixNickname}},
		{"小伟", "王伟", []string{PersonIdentityEditSameLen, PersonIdentityShortNickname}, []string{PersonIdentityPrefixNickname}},
		{"常勇哥", "常勇", []string{PersonIdentityPrefixNickname, PersonIdentityEditNear}, nil},
		{"勇哥", "常勇哥", []string{PersonIdentityShortNickname}, []string{PersonIdentityPrefixNickname}},
		{"张伟", "张玮", []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame}, nil},
		{"张伟", "王伟", []string{PersonIdentityEditSameLen, PersonIdentityPinyinNear}, []string{PersonIdentityPinyinSame}},
		{"张伟明", "张婉敏", []string{PersonIdentityPinyinInitials}, []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame, PersonIdentityPinyinNear}},
		{"李娜", "李纳", []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame}, nil},
		{"CJ", "cj", []string{PersonIdentityExact}, []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame}},
		{"CJ", "AJ", nil, []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame, PersonIdentityPinyinNear}},
		{"CJ", "CQ", nil, []string{PersonIdentityEditSameLen, PersonIdentityPinyinSame, PersonIdentityPinyinNear}},
		{"CJ", "CJX", nil, []string{PersonIdentityEditNear, PersonIdentityEditSameLen}},
		{"CJ妈妈", "CJ妈", nil, []string{PersonIdentityEditNear, PersonIdentityPinyinSame, PersonIdentityPinyinNear}},
		{"大哥", "恒飞哥", nil, []string{PersonIdentityShortNickname, PersonIdentityPrefixNickname, PersonIdentityPinyinNear}},
		{"小胡", "笑姐", nil, []string{PersonIdentityPinyinNear, PersonIdentityPinyinSame}},
		{"泽楷", "珍姐", nil, []string{PersonIdentityPinyinNear, PersonIdentityPinyinSame}},
		{"常勇明", "常勇", []string{PersonIdentityEditNear, PersonIdentityPrefixNickname}, nil}, // 称呼/后缀边界：无 哥 后缀但 edit_near 由昵称前缀逻辑不命中，见下方断言修正
		{"常勇", "常勇", []string{PersonIdentityExact}, nil},
		{"常", "常", nil, nil}, // <2 rune 不参与任何信号
	}
	for _, tc := range cases {
		got := PersonIdentitySignals([]string{tc.a}, []string{tc.b})
		set := identitySignalSet(got)
		if tc.a == "常勇明" {
			if set[PersonIdentityPrefixNickname] {
				t.Errorf("%s/%s must not be prefix_nickname: %v", tc.a, tc.b, got)
			}
			if !set[PersonIdentityEditNear] {
				t.Errorf("%s/%s want edit_near: %v", tc.a, tc.b, got)
			}
			continue
		}
		for _, w := range tc.want {
			if !set[w] {
				t.Errorf("%s/%s signals=%v missing %s", tc.a, tc.b, got, w)
			}
		}
		for _, n := range tc.not {
			if set[n] {
				t.Errorf("%s/%s signals=%v unexpected %s", tc.a, tc.b, got, n)
			}
		}
	}
}

func TestPersonIdentitySignalPriorityAndHelpers(t *testing.T) {
	// 排序优先级：edit_same_len > pinyin_same > short_nickname > edit_near > pinyin_near > initials。
	got := PersonIdentitySignals([]string{"阿勇"}, []string{"常勇"})
	if len(got) < 2 || got[0] != PersonIdentityEditSameLen || got[1] != PersonIdentityShortNickname {
		t.Fatalf("priority wrong: %v", got)
	}
	if PersonIdentityStrongestSignal(got) != PersonIdentityEditSameLen {
		t.Errorf("strongest = %s", PersonIdentityStrongestSignal(got))
	}
	if PersonIdentityStrongestSignal(nil) != "" {
		t.Error("empty strongest should be empty")
	}
	if PersonIdentitySignalRank("unknown") != 99 {
		t.Error("unknown signal rank should be 99")
	}

	// ASR 变体判定：昵称豁免优先，initials 不算 ASR。
	if !IsPersonIdentityASRVariant([]string{PersonIdentityPinyinSame}) {
		t.Error("pinyin_same alone must be ASR variant")
	}
	if IsPersonIdentityASRVariant([]string{PersonIdentityPinyinSame, PersonIdentityShortNickname}) {
		t.Error("nickname signal must exempt ASR variant")
	}
	if IsPersonIdentityASRVariant([]string{PersonIdentityPinyinInitials}) {
		t.Error("initials must not be ASR variant")
	}
	if IsPersonIdentityHardSignal(PersonIdentityShortNickname) || IsPersonIdentityHardSignal(PersonIdentityPinyinInitials) {
		t.Error("short_nickname/initials must not be hard guard signals")
	}
	if !IsPersonIdentityHardSignal(PersonIdentityPrefixNickname) || !IsPersonIdentityHardSignal(PersonIdentityEditNear) {
		t.Error("prefix/edit must be hard guard signals")
	}
	if !IsPersonIdentityNicknameSignal(PersonIdentityPrefixNickname) || !IsPersonIdentityNicknameSignal(PersonIdentityShortNickname) {
		t.Error("nickname signals wrong")
	}
}

func TestPersonIdentityFilterASRVariantAliases(t *testing.T) {
	// 卡 常勇：常龙(edit/pinyin ASR) 丢弃；常勇哥/阿勇/小勇/无关别名 保留。
	target := []string{"常勇", "老常"}
	kept, dropped := FilterPersonASRVariantAliases(target, []string{"常龙", "常勇哥", "阿勇", "小勇", "恒飞哥", "老常"})
	if !reflect.DeepEqual(dropped, []string{"常龙"}) {
		t.Fatalf("dropped = %v, want [常龙]", dropped)
	}
	keptSet := map[string]bool{}
	for _, k := range kept {
		keptSet[k] = true
	}
	for _, want := range []string{"常勇哥", "阿勇", "小勇", "恒飞哥", "老常"} {
		if !keptSet[want] {
			t.Errorf("kept=%v missing %q", kept, want)
		}
	}
	// 勇哥 vs 常勇哥：含称呼字后缀昵称豁免，不被 ASR 过滤。
	keptNick, droppedNick := FilterPersonASRVariantAliases([]string{"常勇哥"}, []string{"勇哥", "常勇"})
	if len(droppedNick) != 0 || len(keptNick) != 2 {
		t.Fatalf("suffix title nickname should be kept: kept=%v dropped=%v", keptNick, droppedNick)
	}
	// 卡 任幸 aliases=[小任幸]：新增 小任星 相对 小任幸 是 edit_same_len ASR，应被过滤。
	kept2, dropped2 := FilterPersonASRVariantAliases([]string{"任幸", "小任幸"}, []string{"小任星", "小任幸", "任幸宝宝"})
	if !reflect.DeepEqual(dropped2, []string{"小任星"}) {
		t.Fatalf("dropped2 = %v, want [小任星]", dropped2)
	}
	if len(kept2) != 2 {
		t.Errorf("kept2 = %v", kept2)
	}
}

func TestNormalizePersonPinyinSyllable(t *testing.T) {
	cases := map[string]string{
		"zhang": "zan",
		"chang": "can",
		"shang": "san",
		"zheng": "zen",
		"cheng": "cen",
		"sheng": "sen",
		"xing":  "xin",
		"jing":  "jin",
		"nan":   "lan",
		"nang":  "lan",
		"long":  "long",
		"yong":  "yong",
		"wei":   "wei",
		"":      "",
		"ZHANG": "zan",
	}
	for in, want := range cases {
		if got := normalizePersonPinyinSyllable(in); got != want {
			t.Errorf("normalize %q = %q, want %q", in, got, want)
		}
	}
}

func TestPersonIdentityShortNicknameRequiresSingleRuneBase(t *testing.T) {
	// 小任幸/张任幸：base 任幸 2 字但不是完整相等，不产生短昵称信号。
	sig := PersonIdentitySignals([]string{"小任幸"}, []string{"张任幸"})
	if identitySignalSet(sig)[PersonIdentityShortNickname] || identitySignalSet(sig)[PersonIdentityPrefixNickname] {
		t.Fatalf("multi-rune suffix base must not be nickname signal: %v", sig)
	}
	// 生僻无读音字不生成拼音键（避免键缩短误判 pinyin_same）。
	sig2 := PersonIdentitySignals([]string{"𠮷伟"}, []string{"吉伟"})
	if identitySignalSet(sig2)[PersonIdentityPinyinSame] || identitySignalSet(sig2)[PersonIdentityPinyinNear] {
		t.Fatalf("unknown pinyin rune must not yield pinyin signals: %v", sig2)
	}
}

func TestPersonIdentityShortNicknameNotDeterministic(t *testing.T) {
	// 小伟/王伟 只有 short_nickname（+edit），不是 prefix_nickname，因此可交 LLM 判不同人。
	sig := PersonIdentitySignals([]string{"小伟"}, []string{"王伟"})
	if identitySignalSet(sig)[PersonIdentityPrefixNickname] {
		t.Fatalf("小伟/王伟 must not be deterministic prefix_nickname: %v", sig)
	}
	// 小任幸/任幸 完整 base 才是确定性 prefix_nickname。
	sig2 := PersonIdentitySignals([]string{"小任幸"}, []string{"任幸"})
	if !identitySignalSet(sig2)[PersonIdentityPrefixNickname] {
		t.Fatalf("小任幸/任幸 want prefix_nickname: %v", sig2)
	}
}
