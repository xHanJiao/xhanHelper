package service

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mozillazg/go-pinyin"
)

// 人物身份消解信号（纯函数，仅生成疑似信号；是否同一人由 LLM 裁决，exact/prefix_nickname 除外）。
const (
	PersonIdentityExact          = "exact"
	PersonIdentityPrefixNickname = "prefix_nickname"
	PersonIdentityShortNickname  = "short_nickname"
	PersonIdentityEditSameLen    = "edit_same_len"
	PersonIdentityEditNear       = "edit_near"
	PersonIdentityPinyinSame     = "pinyin_same"
	PersonIdentityPinyinNear     = "pinyin_near"
	PersonIdentityPinyinInitials = "pinyin_initials"
)

var personIdentitySignalRank = map[string]int{
	PersonIdentityExact:          0,
	PersonIdentityPrefixNickname: 1,
	PersonIdentityEditSameLen:    2,
	PersonIdentityPinyinSame:     3,
	PersonIdentityShortNickname:  4,
	PersonIdentityEditNear:       5,
	PersonIdentityPinyinNear:     6,
	PersonIdentityPinyinInitials: 7,
}

// PersonIdentityTokens 规范化主名+别名并去重（保留首次出现顺序；空串跳过）。
func PersonIdentityTokens(name string, aliases []string) []string {
	out := make([]string, 0, 1+len(aliases))
	seen := map[string]bool{}
	add := func(s string) {
		nrm := NormalizePersonText(s)
		if nrm == "" || seen[nrm] {
			return
		}
		seen[nrm] = true
		out = append(out, nrm)
	}
	add(name)
	for _, a := range aliases {
		add(a)
	}
	return out
}

// PersonIdentitySignalRank 信号优先级（小=强；未知信号返回 99）。
func PersonIdentitySignalRank(signal string) int {
	if r, ok := personIdentitySignalRank[signal]; ok {
		return r
	}
	return 99
}

// IsPersonIdentityNicknameOf 方向性确定性昵称：nickname 是 base 的 小/老/阿/大 完整前缀昵称（小任幸→任幸）
// 或称呼后缀昵称（常勇哥→常勇）。short_nickname（阿勇→常勇、小伟→王伟）不在此列。
func IsPersonIdentityNicknameOf(nickname, base string) bool {
	n, b := NormalizePersonText(nickname), NormalizePersonText(base)
	if n == "" || b == "" || n == b {
		return false
	}
	if stripped, ok := stripPersonNicknamePrefix(n); ok {
		if utf8.RuneCountInString(stripped) >= 2 && stripped == b {
			return true
		}
	}
	return isPersonAddressSuffix(n, b)
}

// IsPersonIdentityNicknameSignal 昵称类信号（不算 ASR 变体；prefix_nickname 可确定性折叠，short_nickname 仅 hint/豁免）。
func IsPersonIdentityNicknameSignal(signal string) bool {
	return signal == PersonIdentityPrefixNickname || signal == PersonIdentityShortNickname
}

// IsPersonIdentityASRSignal 强 ASR 信号（编辑距离/拼音混同；不含 initials）。
func IsPersonIdentityASRSignal(signal string) bool {
	switch signal {
	case PersonIdentityEditSameLen, PersonIdentityEditNear, PersonIdentityPinyinSame, PersonIdentityPinyinNear:
		return true
	}
	return false
}

// IsPersonIdentityHardSignal 硬护栏信号（前缀昵称 + ASR；short_nickname/initials 只作 hint，不硬拦截）。
func IsPersonIdentityHardSignal(signal string) bool {
	return signal == PersonIdentityPrefixNickname || IsPersonIdentityASRSignal(signal)
}

// IsPersonIdentityASRVariant 含任一 ASR 信号且不含任何昵称信号时才算 ASR 变体。
func IsPersonIdentityASRVariant(signals []string) bool {
	asr := false
	for _, s := range signals {
		if IsPersonIdentityNicknameSignal(s) {
			return false
		}
		if IsPersonIdentityASRSignal(s) {
			asr = true
		}
	}
	return asr
}

// PersonIdentitySignals 计算两组 token 之间的信号并集（按优先级排序去重）。
func PersonIdentitySignals(aTokens, bTokens []string) []string {
	seen := map[string]bool{}
	for _, a := range aTokens {
		na := NormalizePersonText(a)
		if utf8.RuneCountInString(na) < 2 {
			continue
		}
		for _, b := range bTokens {
			nb := NormalizePersonText(b)
			if utf8.RuneCountInString(nb) < 2 {
				continue
			}
			for _, sig := range personTokenSignals(na, nb) {
				seen[sig] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for sig := range seen {
		out = append(out, sig)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := PersonIdentitySignalRank(out[i]), PersonIdentitySignalRank(out[j])
		if ri != rj {
			return ri < rj
		}
		return out[i] < out[j]
	})
	return out
}

// PersonIdentityStrongestSignal 返回信号列表中最强信号（空返回 ""）。
func PersonIdentityStrongestSignal(signals []string) string {
	best, bestRank := "", 99
	for _, s := range signals {
		if r := PersonIdentitySignalRank(s); r < bestRank {
			best, bestRank = s, r
		}
	}
	return best
}

func personTokenSignals(a, b string) []string {
	if a == b {
		return []string{PersonIdentityExact}
	}
	var out []string
	add := func(sig string) { out = append(out, sig) }

	ra, rb := []rune(a), []rune(b)
	// 昵称：小/老/阿/大 前缀（base>=2 且等于对方完整名 = 确定性；base 等于对方后缀且对方更长 = short_nickname），
	// 以及称呼后缀（对方 + 哥/姐/弟/妹 = 确定性）。
	if base, ok := stripPersonNicknamePrefix(a); ok && !isPersonGenericNicknameBase(base) {
		switch {
		case utf8.RuneCountInString(base) >= 2 && base == b:
			add(PersonIdentityPrefixNickname)
		case base != "" && base != b && utf8.RuneCountInString(base) == 1 && strings.HasSuffix(b, base):
			add(PersonIdentityShortNickname)
		}
	}
	if base, ok := stripPersonNicknamePrefix(b); ok && !isPersonGenericNicknameBase(base) {
		switch {
		case utf8.RuneCountInString(base) >= 2 && base == a:
			add(PersonIdentityPrefixNickname)
		case base != "" && base != a && utf8.RuneCountInString(base) == 1 && strings.HasSuffix(a, base):
			add(PersonIdentityShortNickname)
		}
	}
	if isPersonAddressSuffix(a, b) || isPersonAddressSuffix(b, a) {
		add(PersonIdentityPrefixNickname)
	}
	// 含称呼字的后缀昵称（勇哥/常勇哥）：仅昵称豁免/hint，不是确定性折叠。
	if isPersonSuffixTitleNickname(a, b) || isPersonSuffixTitleNickname(b, a) {
		add(PersonIdentityShortNickname)
	}

	// 编辑距离：仅纯汉字 token（ASCII/混合缩写如 CJ/CQ、CJ/CJX 不做 ASR 硬拦截，避免误挡不同人或更长缩写）。
	if isPersonPureHan(a) && isPersonPureHan(b) {
		if len(ra) == len(rb) && len(ra) >= 2 && personRunesOneSubstitution(ra, rb) {
			add(PersonIdentityEditSameLen)
		} else if absInt(len(ra)-len(rb)) == 1 && minInt(len(ra), len(rb)) >= 2 && personRunesOneInsertDelete(ra, rb) {
			add(PersonIdentityEditNear)
		}
	}

	// 拼音信号：仅双方均为纯汉字 token（len>=2）；多音字按所有读音组合比较（高召回，最终 LLM 裁决）。
	if isPersonPureHan(a) && isPersonPureHan(b) {
		kaList := personPinyinKeys(a)
		kbList := personPinyinKeys(b)
		same, near, initials := false, false, false
		for _, ka := range kaList {
			for _, kb := range kbList {
				if ka.full != "" && ka.full == kb.full {
					same = true
				} else if !same && len([]rune(ka.full)) >= 5 && len([]rune(kb.full)) >= 5 && personRuneEditDistance(ka.full, kb.full) <= 1 {
					near = true
				}
				if ka.initialKey != "" && ka.initialKey == kb.initialKey && utf8.RuneCountInString(ka.initialKey) >= 2 &&
					ka.firstSyllable != "" && ka.firstSyllable == kb.firstSyllable {
					initials = true
				}
			}
		}
		if same {
			add(PersonIdentityPinyinSame)
		} else if near {
			add(PersonIdentityPinyinNear)
		}
		if initials {
			add(PersonIdentityPinyinInitials)
		}
	}
	return out
}

// stripPersonNicknamePrefix 去掉小/老/阿/大 前缀（剩余 base>=1 字，token 长度>=2）。
func stripPersonNicknamePrefix(tok string) (string, bool) {
	r := []rune(NormalizePersonText(tok))
	if len(r) < 2 {
		return "", false
	}
	switch r[0] {
	case '小', '老', '阿', '大':
		base := NormalizePersonText(string(r[1:]))
		if base != "" {
			return base, true
		}
	}
	return "", false
}

var personGenericNicknameBases = map[string]bool{
	"哥": true, "姐": true, "弟": true, "妹": true, "叔": true, "姨": true, "伯": true, "舅": true,
	"总": true, "嫂": true, "爷": true, "奶": true, "爸": true, "妈": true,
}

func isPersonGenericNicknameBase(base string) bool { return personGenericNicknameBases[base] }

func isPersonAddressSuffix(longer, shorter string) bool {
	lr, sr := []rune(longer), []rune(shorter)
	if len(lr) != len(sr)+1 || len(sr) == 0 {
		return false
	}
	switch lr[len(lr)-1] {
	case '哥', '姐', '弟', '妹':
		return string(lr[:len(lr)-1]) == shorter
	}
	return false
}

func isPersonSuffixTitleNickname(longer, shorter string) bool {
	lr, sr := []rune(longer), []rune(shorter)
	if len(sr) < 2 || len(lr) <= len(sr) || !strings.HasSuffix(longer, shorter) {
		return false
	}
	switch lr[len(lr)-1] {
	case '哥', '姐', '弟', '妹':
		return true
	}
	return false
}

func isPersonPureHan(s string) bool {
	if utf8.RuneCountInString(s) < 2 {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Han, r) {
			return false
		}
	}
	return true
}

type personPinyinKeyInfo struct {
	full          string
	initialKey    string
	firstSyllable string
}

const personPinyinMaxVariants = 16

// personPinyinExtraReadings 常见姓名多音字补充读音（默认取 go-pinyin 首读音；不启用全量异读避免罕见读音噪声）。
var personPinyinExtraReadings = map[rune][]string{
	'长': {"chang", "zhang"},
	'曾': {"zeng", "ceng"},
	'单': {"dan", "shan", "chan"},
	'解': {"xie", "jie"},
	'仇': {"qiu", "chou"},
	'区': {"qu", "ou"},
	'查': {"cha", "zha"},
	'乐': {"le", "yue"},
	'沈': {"shen", "chen"},
	'重': {"zhong", "chong"},
	'行': {"xing", "hang"},
	'朝': {"chao", "zhao"},
}

// personPinyinKeys 返回 token 的拼音键变体（默认首读音 + 多音字补充表，封顶 personPinyinMaxVariants）。
func personPinyinKeys(tok string) []personPinyinKeyInfo {
	args := pinyin.NewArgs()
	args.Style = pinyin.Normal
	opts := make([][]string, 0, len([]rune(tok)))
	for _, r := range tok {
		seen := map[string]bool{}
		var choices []string
		addChoice := func(raw string) {
			syl := normalizePersonPinyinSyllable(raw)
			if syl == "" || seen[syl] {
				return
			}
			seen[syl] = true
			choices = append(choices, syl)
		}
		if extra, ok := personPinyinExtraReadings[r]; ok {
			for _, raw := range extra {
				addChoice(raw)
			}
		} else {
			for _, raw := range pinyin.SinglePinyin(r, args) {
				addChoice(raw)
			}
		}
		if len(choices) == 0 {
			return nil // 有字无读音时整词不生成拼音键，避免缩短键造成误判
		}
		opts = append(opts, choices)
	}
	if len(opts) == 0 {
		return nil
	}
	type acc struct {
		full, initials, first string
	}
	cur := []acc{{}}
	for _, choices := range opts {
		next := make([]acc, 0, len(cur)*len(choices))
		for _, a := range cur {
			for _, syl := range choices {
				if len(next) >= personPinyinMaxVariants {
					break
				}
				first := a.first
				if first == "" {
					first = syl
				}
				next = append(next, acc{full: a.full + syl, initials: a.initials + string(firstRune(syl)), first: first})
			}
			if len(next) >= personPinyinMaxVariants {
				break
			}
		}
		cur = next
	}
	out := make([]personPinyinKeyInfo, 0, len(cur))
	seen := map[string]bool{}
	for _, a := range cur {
		key := a.full + "\x00" + a.initials
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, personPinyinKeyInfo{full: a.full, initialKey: a.initials, firstSyllable: a.first})
	}
	return out
}

// normalizePersonPinyinSyllable ASR 常见声母/韵母混淆归一（仅用于生成键）。
func normalizePersonPinyinSyllable(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return -1
	}, s)
	switch {
	case strings.HasPrefix(s, "zh"):
		s = "z" + s[2:]
	case strings.HasPrefix(s, "ch"):
		s = "c" + s[2:]
	case strings.HasPrefix(s, "sh"):
		s = "s" + s[2:]
	case strings.HasPrefix(s, "n"):
		s = "l" + s[1:]
	}
	s = strings.ReplaceAll(s, "eng", "en")
	s = strings.ReplaceAll(s, "ing", "in")
	s = strings.ReplaceAll(s, "ang", "an")
	return s
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func personRunesOneSubstitution(a, b []rune) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	diff := 0
	for i := range a {
		if a[i] != b[i] {
			diff++
			if diff > 1 {
				return false
			}
		}
	}
	return diff == 1
}

// personRunesOneInsertDelete 长度差 1 时是否恰好删除/插入一个 rune 后相等。
func personRunesOneInsertDelete(a, b []rune) bool {
	if absInt(len(a)-len(b)) != 1 {
		return false
	}
	longer, shorter := a, b
	if len(b) > len(a) {
		longer, shorter = b, a
	}
	i, j := 0, 0
	skipped := false
	for i < len(longer) && j < len(shorter) {
		if longer[i] == shorter[j] {
			i++
			j++
			continue
		}
		if skipped {
			return false
		}
		skipped = true
		i++
	}
	return true
}

func personRuneEditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = minInt(minInt(cur[j-1]+1, prev[j]+1), prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// FilterPersonASRVariantAliases 过滤相对 targetTokens 为 ASR 变体的别名（保留昵称与无关别名）。
func FilterPersonASRVariantAliases(targetTokens, aliases []string) (kept, dropped []string) {
	for _, al := range aliases {
		signals := PersonIdentitySignals([]string{al}, targetTokens)
		if IsPersonIdentityASRVariant(signals) {
			dropped = append(dropped, al)
			continue
		}
		kept = append(kept, al)
	}
	return kept, dropped
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
