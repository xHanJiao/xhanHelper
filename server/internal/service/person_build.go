package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"xhan-helper/internal/model"
)

// BuildSeed — person-build Phase A 从 profile 种子拆出的人物。
type BuildSeed struct {
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"`
	Relation      string   `json:"relation,omitempty"`
	Circle        string   `json:"circle,omitempty"`
	IsCore        bool     `json:"is_core"`
	FieldOrigin   string   `json:"field_origin,omitempty"` // 重要关系 / 家庭结构（跨字段时优先重要关系）
	SourceFactIDs []string `json:"source_fact_ids"`
}

// BuildSeedIssue — 覆盖校验问题（coverage_missing / unresolved）。
type BuildSeedIssue struct {
	Kind   string `json:"kind"` // coverage_missing | unresolved
	FactID string `json:"fact_id,omitempty"`
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason"`
}

// 拆名/称谓词表（Phase A 机械校验；基于校准，常量 + 单测钉住）。
var buildKinWords = []string{
	"妻子", "丈夫", "老公", "老婆", "伴侣", "爱人", "媳妇", "男朋友", "女朋友", "男友", "女友",
	"爸爸", "妈妈", "父母", "父亲", "母亲", "老爸", "老妈", "爹", "娘",
	"哥哥", "弟弟", "姐姐", "妹妹", "哥", "弟", "姐", "妹", "兄弟", "姐妹",
	"儿子", "女儿", "孩子", "小孩", "子女", "闺女",
	"外婆", "外公", "爷爷", "奶奶", "姥姥", "姥爷", "祖父", "祖母", "外祖父", "外祖母",
	"叔叔", "阿姨", "舅舅", "舅妈", "姑姑", "姑父", "伯伯", "伯父", "婶婶", "姨夫", "姨父",
	"表哥", "表姐", "表弟", "表妹", "堂哥", "堂姐", "堂弟", "堂妹",
	"女婿", "儿媳", "孙子", "孙女", "外孙", "外孙女", "侄子", "侄女", "外甥", "外甥女",
	"朋友", "同事", "同学", "老板", "领导", "老师", "师傅", "邻居", "室友", "闺蜜", "客户",
}

// 非人名停用词（候选 token 命中即丢弃，防误拦纯无名骨架）。
var buildNameStopWords = map[string]bool{}

// 功能/动词/代词字（候选含此类字直接丢弃，防把「在西安东郊」「同住」等当人名）。
var buildFunctionChars = map[rune]bool{}

func init() {
	for _, w := range []string{
		"同住", "在家", "家里", "一起", "他们", "她们", "我们", "你们", "自己", "身体", "那边", "这边",
		"现在", "工作", "学习", "生活", "重心", "家庭", "亲人", "老家", "地方", "城市", "情况", "事情",
		"我", "你", "他", "她", "它", "其", "大家", "父母", "兄弟", "姐妹", "孩子", "长辈", "亲戚",
		"结婚", "去世", "退休", "上班", "上学", "长大", "住", "住在", "来自", "有", "没有",
		"西安", "北京", "上海", "东郊", "西郊", "南郊", "北郊", "附近", "小区", "老家",
	} {
		buildNameStopWords[w] = true
	}
	for _, r := range []rune{
		'在', '的', '了', '和', '来', '去', '住', '有', '是', '等', '到', '与', '跟', '其', '重', '心',
		'家', '那', '边', '这', '一', '起', '着', '也', '都', '就', '还', '才', '把', '被', '让', '给',
		'对', '从', '向', '很', '太', '更', '最', '再', '又', '已', '经', '曾', '会', '能', '可', '要',
		'想', '过', '个', '只', '每', '我', '你', '他', '她', '它', '们',
		// 关系前缀/连接词（如「前同事」「朋友兼同事」「字节时期前同事」不把相邻片段当人名）。
		'前', '兼',
	} {
		buildFunctionChars[r] = true
	}
}

type buildToken struct {
	Text   string
	Source string // structured / paren / kin
}

// buildPredicatePrefixes — 称谓前后机械扫描的否定/谓语片段开头（如「完全不认识」「没联系」「关系好」），不是人名。
// 只用于 kin token，避免把「不」放进全局功能字误伤「阿不都」等音译名。
var buildPredicatePrefixes = []string{
	"不", "没", "未", "完", "关系", "相处", "感情", "性格", "脾气", "工作", "生活", "身体", "双方", "互相",
	"基本", "几乎", "平时", "偶尔", "通常", "一般", "大多", "多半", "总是",
}

// 常见谓语词出现在 token 内部（如「常联系」「常见面」）也不是人名。
var buildPredicateContains = []string{"联系", "认识", "见面"}

func isBuildPredicateToken(tok string) bool {
	for _, p := range buildPredicatePrefixes {
		if strings.HasPrefix(tok, p) {
			return true
		}
	}
	for _, w := range buildPredicateContains {
		if strings.Contains(tok, w) {
			return true
		}
	}
	return false
}

func splitParenthesized(s string) (base string, aliases []string) {
	var b strings.Builder
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '(' || r == '（' {
			close := '）'
			if r == '(' {
				close = ')'
			}
			j := i + 1
			for j < len(runes) && runes[j] != close && runes[j] != ')' && runes[j] != '）' {
				j++
			}
			if j < len(runes) {
				content := strings.TrimSpace(string(runes[i+1 : j]))
				if content != "" {
					aliases = append(aliases, content)
				}
				i = j
				continue
			}
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String()), aliases
}

// extractStructuredTokens — 正常格式（含 ：/:）取冒号前前缀按 、/，/, 拆姓名 token 与括号别名。
func extractStructuredTokens(value string) (tokens []buildToken, hasColon bool) {
	idx := strings.IndexAny(value, ":：")
	if idx < 0 {
		return nil, false
	}
	prefix := strings.TrimSpace(value[:idx])
	parts := strings.FieldsFunc(prefix, func(r rune) bool {
		switch r {
		case '、', ',', '，':
			return true
		}
		return false
	})
	for _, part := range parts {
		base, aliases := splitParenthesized(part)
		if base != "" {
			tokens = append(tokens, buildToken{Text: base, Source: "structured"})
		}
		for _, a := range aliases {
			tokens = append(tokens, buildToken{Text: a, Source: "structured_alias"})
		}
	}
	return tokens, true
}

func containsKinWordAt(runes []rune, i int) (string, int) {
	for _, w := range buildKinWords {
		wr := []rune(w)
		if i+len(wr) <= len(runes) && string(runes[i:i+len(wr)]) == w {
			return w, len(wr)
		}
	}
	return "", 0
}

func isCJKOrAlnum(r rune) bool {
	return unicode.Is(unicode.Han, r) || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func validBuildNameToken(tok string) bool {
	tok = strings.TrimSpace(tok)
	if tok == "" || utf8.RuneCountInString(tok) < PersonNameMinRunes {
		return false
	}
	if buildNameStopWords[tok] || IsPersonAliasStopWord(tok) {
		return false
	}
	for _, r := range tok {
		if buildFunctionChars[r] {
			return false
		}
	}
	return true
}

func collectBackwardToken(runes []rune, endIdx int) string {
	// endIdx 是称谓词起始下标；跳过紧邻的「的」。
	j := endIdx - 1
	if j >= 0 && runes[j] == '的' {
		j--
	}
	end := j + 1
	for j >= 0 && end-j <= 4 && isCJKOrAlnum(runes[j]) {
		j--
	}
	return string(runes[j+1 : end])
}

func collectForwardToken(runes []rune, startIdx int) string {
	i := startIdx
	if i < len(runes) && runes[i] == '的' {
		i++
	}
	start := i
	for i < len(runes) && i-start < 4 && isCJKOrAlnum(runes[i]) {
		i++
	}
	return string(runes[start:i])
}

// scanKinTokens — 家庭结构/重要关系机械称谓扫描（称谓词前/后姓名 token + 括号别名）。
func scanKinTokens(value string) []buildToken {
	var out []buildToken
	seen := map[string]bool{}
	add := func(tok, src string) {
		tok = strings.TrimSpace(tok)
		if (src == "kin_before" || src == "kin_after") && isBuildPredicateToken(tok) {
			return
		}
		if !validBuildNameToken(tok) {
			return
		}
		if seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, buildToken{Text: tok, Source: src})
	}
	// 括号别名
	runes := []rune(value)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '(' || r == '（' {
			close := '）'
			if r == '(' {
				close = ')'
			}
			j := i + 1
			for j < len(runes) && runes[j] != close && runes[j] != ')' && runes[j] != '）' {
				j++
			}
			if j < len(runes) {
				add(string(runes[i+1:j]), "paren")
				i = j
			}
		}
	}
	// 按标点切分句
	segments := strings.FieldsFunc(value, func(r rune) bool {
		switch r {
		case '，', ',', '。', '；', ';', '、', '！', '!', '？', '?', '\n', '\r', ' ', '\t':
			return true
		}
		return false
	})
	for _, seg := range segments {
		sr := []rune(seg)
		for i := 0; i < len(sr); {
			_, wl := containsKinWordAt(sr, i)
			if wl == 0 {
				i++
				continue
			}
			add(collectBackwardToken(sr, i), "kin_before")
			add(collectForwardToken(sr, i+wl), "kin_after")
			i += wl
		}
	}
	return out
}

func hasColonValue(v string) bool { return strings.ContainsAny(v, ":：") }

func hasParenValue(v string) bool { return strings.ContainsAny(v, "()（）") }

// seedMatchers — 规范化种子名/别名 -> seed 下标列表。
func seedMatchers(seeds []BuildSeed) map[string][]int {
	out := make(map[string][]int)
	add := func(key string, idx int) {
		key = NormalizePersonText(key)
		if key == "" {
			return
		}
		for _, e := range out[key] {
			if e == idx {
				return
			}
		}
		out[key] = append(out[key], idx)
	}
	for i := range seeds {
		add(seeds[i].Name, i)
		for _, a := range seeds[i].Aliases {
			add(a, i)
		}
	}
	return out
}

func seedContainsAnyText(seed *BuildSeed, text string) bool {
	for _, tok := range append([]string{seed.Name}, seed.Aliases...) {
		if tok != "" && strings.Contains(NormalizePersonText(text), NormalizePersonText(tok)) {
			return true
		}
	}
	return false
}

// seedFieldOrigin — 从源行推导 seed 字段来源（重要关系优先）。
func seedFieldOrigin(seed *BuildSeed, rows map[string]model.UserProfileFact) string {
	origin := ""
	for _, id := range seed.SourceFactIDs {
		if r, ok := rows[id]; ok {
			if r.Field == "重要关系" {
				return "重要关系"
			}
			if r.Field == "家庭结构" {
				origin = "家庭结构"
			}
		}
	}
	return origin
}

// ValidateAndNormalizeBuildSeeds — Phase A 机械覆盖校验：种子规范化/合并 + 覆盖率检查。
// 返回规范化 seeds 与问题列表（任一 issue 即阻断该用户 --write）。
func ValidateAndNormalizeBuildSeeds(rows []model.UserProfileFact, raw []BuildSeed) ([]BuildSeed, []BuildSeedIssue) {
	rowByID := make(map[string]model.UserProfileFact, len(rows))
	for i := range rows {
		rowByID[rows[i].ID] = rows[i]
	}
	var issues []BuildSeedIssue
	// 合并同名/同别名种子（outdated 重复折叠 + 跨字段同一人）。
	var seeds []BuildSeed
	idxByName := map[string]int{}
	for _, s := range raw {
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			continue
		}
		nrm := NormalizePersonText(s.Name)
		if i, ok := idxByName[nrm]; ok {
			dst := &seeds[i]
			dst.SourceFactIDs = mergeStringSet(dst.SourceFactIDs, s.SourceFactIDs)
			dst.Aliases = mergeAliasList(dst.Aliases, s.Aliases)
			if dst.Relation == "" {
				dst.Relation = strings.TrimSpace(s.Relation)
			}
			if dst.Circle == "" {
				dst.Circle = strings.TrimSpace(s.Circle)
			}
			dst.IsCore = dst.IsCore || s.IsCore
			continue
		}
		s.Relation = strings.TrimSpace(s.Relation)
		s.Circle = strings.TrimSpace(s.Circle)
		idxByName[nrm] = len(seeds)
		seeds = append(seeds, s)
	}
	// 基本字段校验 + 来源子串校验 + is_core 口径。
	for i := range seeds {
		s := &seeds[i]
		if err := ValidatePersonName(s.Name); err != nil {
			issues = append(issues, BuildSeedIssue{Kind: "unresolved", Reason: fmt.Sprintf("seed 主名非法 %q: %v", s.Name, err)})
		}
		if len(s.SourceFactIDs) == 0 {
			issues = append(issues, BuildSeedIssue{Kind: "unresolved", Reason: fmt.Sprintf("seed %q 缺少 source_fact_ids", s.Name)})
		}
		var validAliases []string
		for _, a := range s.Aliases {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if err := ValidatePersonAlias(a); err != nil {
				issues = append(issues, BuildSeedIssue{Kind: "unresolved", Reason: fmt.Sprintf("seed %q 别名非法 %q: %v", s.Name, a, err)})
				continue
			}
			if NormalizePersonText(a) == NormalizePersonText(s.Name) {
				continue
			}
			validAliases = append(validAliases, a)
		}
		s.Aliases = mergeAliasList(nil, validAliases)
		if err := ValidatePersonRelation(s.Relation); err != nil {
			issues = append(issues, BuildSeedIssue{Kind: "unresolved", Reason: fmt.Sprintf("seed %q 关系超长: %v", s.Name, err)})
		}
		if err := ValidatePersonCircle(s.Circle); err != nil {
			s.Circle = ""
		}
		// 每个 source_fact_id 必须存在。
		existsAll := true
		var srcValues []string
		for _, id := range s.SourceFactIDs {
			r, ok := rowByID[id]
			if !ok {
				issues = append(issues, BuildSeedIssue{Kind: "unresolved", FactID: id, Reason: fmt.Sprintf("seed %q source_fact_id %s 不存在", s.Name, id)})
				existsAll = false
				continue
			}
			srcValues = append(srcValues, r.Value)
		}
		if existsAll {
			found := false
			for _, v := range srcValues {
				if seedContainsAnyText(s, v) {
					found = true
					break
				}
			}
			if !found {
				issues = append(issues, BuildSeedIssue{Kind: "unresolved", Reason: fmt.Sprintf("seed %q 主名/别名不在来源原文中", s.Name)})
			}
		}
		// is_core：两类来源统一按关系语义判定（seed LLM 输出；不再按字段强制）；FieldOrigin 仍按来源推导，预设非空且无法推导时保留。
		if origin := seedFieldOrigin(s, rowByID); origin == "重要关系" {
			s.FieldOrigin = origin
		} else if s.FieldOrigin == "" {
			s.FieldOrigin = origin
		}
	}
	matchers := seedMatchers(seeds)
	matchUnique := func(tok string) ([]int, bool) {
		nrm := NormalizePersonText(tok)
		idxs := matchers[nrm]
		return idxs, len(idxs) == 1
	}
	// 机械扫描每一行。
	for i := range rows {
		row := rows[i]
		if row.Field != "重要关系" && row.Field != "家庭结构" {
			continue
		}
		if strings.TrimSpace(row.Value) == "" {
			continue
		}
		if row.Field == "重要关系" && !hasColonValue(row.Value) {
			issues = append(issues, BuildSeedIssue{Kind: "unresolved", FactID: row.ID, Field: row.Field, Reason: "重要关系 无冒号/异常前缀，无法机械拆分"})
			continue
		}
		var tokens []buildToken
		if st, has := extractStructuredTokens(row.Value); has {
			tokens = append(tokens, st...)
		}
		tokens = append(tokens, scanKinTokens(row.Value)...)
		rowHasMatchedToken := false
		for _, tok := range tokens {
			if idxs, _ := matchUnique(tok.Text); len(idxs) > 0 {
				rowHasMatchedToken = true
				break
			}
		}
		for _, tok := range tokens {
			idxs, unique := matchUnique(tok.Text)
			if len(idxs) == 0 {
				// 括号别名只是可选补充（可能是 ASR 错字）：仅当同一行已有姓名/别名命中 seed 时忽略；
				// 整行无任何匹配（名字只写在括号里）仍按漏人报 coverage_missing。
				if rowHasMatchedToken && (tok.Source == "structured_alias" || tok.Source == "paren") {
					continue
				}
				issues = append(issues, BuildSeedIssue{Kind: "coverage_missing", FactID: row.ID, Field: row.Field,
					Reason: fmt.Sprintf("token %q（%s）未匹配任何 seed", tok.Text, tok.Source)})
				continue
			}
			if !unique {
				issues = append(issues, BuildSeedIssue{Kind: "coverage_missing", FactID: row.ID, Field: row.Field,
					Reason: fmt.Sprintf("token %q（%s）匹配多个 seed", tok.Text, tok.Source)})
			}
		}
		// left_in_profile 放行条件：不含冒号、不含括号别名、不含机械 token、不含任何 seed 名/别名（家庭结构里只含重要关系来源 seed 的纯骨架行放行）。
		if row.Field == "家庭结构" && !hasColonValue(row.Value) && !hasParenValue(row.Value) {
			// 检查是否含家庭结构来源 seed（需迁移）或未匹配 token（已在上面报 coverage_missing）。
			hasFamilySeed := false
			for j := range seeds {
				if seeds[j].FieldOrigin != "家庭结构" {
					continue
				}
				if seedContainsAnyText(&seeds[j], row.Value) {
					hasFamilySeed = true
					break
				}
			}
			if !hasFamilySeed {
				continue // pure unnamed skeleton（含只出现重要关系来源 seed 如 CJ 的样例）留 profile
			}
		}
	}
	return seeds, issues
}

func mergeStringSet(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range append(append([]string{}, a...), b...) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func mergeAliasList(base, add []string) []string {
	all := append(append([]string{}, base...), add...)
	return SortAliases(all)
}

// ==================== canonicalRowHash（回滚一致性检查） ====================

const canonicalTimeLayout = "2006-01-02T15:04:05.000Z"

func canonicalTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(canonicalTimeLayout)
}

func canonicalTimePtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(canonicalTimeLayout)
}

func canonicalNullableString(s *string) any {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	return *s
}

func canonicalAliasesJSON(raw string) any {
	aliases, err := DecodePersonAliases(raw)
	if err != nil {
		return raw
	}
	sort.SliceStable(aliases, func(i, j int) bool { return NormalizePersonText(aliases[i]) < NormalizePersonText(aliases[j]) })
	if aliases == nil {
		aliases = []string{}
	}
	return aliases
}

// CanonicalRowHash 计算行快照的 canonical sha256（字段清单顺序固定；时间 UTC 毫秒；nullable/空串归一 null；aliases 解析归一）。
func CanonicalRowHash(table string, row any) (string, error) {
	var m map[string]any
	switch table {
	case "people":
		p, ok := row.(model.Person)
		if !ok {
			if pp, ok2 := row.(*model.Person); ok2 && pp != nil {
				p = *pp
			} else {
				return "", fmt.Errorf("canonical people: bad type %T", row)
			}
		}
		m = map[string]any{
			"id": p.ID, "user_id": p.UserID, "name": p.Name, "aliases": canonicalAliasesJSON(p.Aliases),
			"circle": p.Circle, "relation": p.Relation, "is_core": p.IsCore, "summary": p.Summary,
			"status": p.Status, "merged_into": canonicalNullableString(p.MergedInto),
			"last_mentioned_at": canonicalTimePtr(p.LastMentionedAt),
			"created_at":        canonicalTime(p.CreatedAt), "updated_at": canonicalTime(p.UpdatedAt),
		}
	case "person_facts":
		f, ok := row.(model.PersonFact)
		if !ok {
			if fp, ok2 := row.(*model.PersonFact); ok2 && fp != nil {
				f = *fp
			} else {
				return "", fmt.Errorf("canonical person_facts: bad type %T", row)
			}
		}
		m = map[string]any{
			"id": f.ID, "user_id": f.UserID, "person_id": f.PersonID, "quote": f.Quote, "quote_hash": f.QuoteHash,
			"topic": f.Topic, "said_at": canonicalTime(f.SaidAt), "source_type": f.SourceType,
			"source_id": f.SourceID, "source_conv_id": canonicalNullableString(f.SourceConvID),
			"event_id": canonicalNullableString(f.EventID), "memory_id": canonicalNullableString(f.MemoryID),
			"status": f.Status, "created_at": canonicalTime(f.CreatedAt), "updated_at": canonicalTime(f.UpdatedAt),
		}
	case "person_topics":
		t, ok := row.(model.PersonTopic)
		if !ok {
			if tp, ok2 := row.(*model.PersonTopic); ok2 && tp != nil {
				t = *tp
			} else {
				return "", fmt.Errorf("canonical person_topics: bad type %T", row)
			}
		}
		m = map[string]any{
			"id": t.ID, "user_id": t.UserID, "name": t.Name, "embedding": t.Embedding,
			"is_seed": t.IsSeed, "created_at": canonicalTime(t.CreatedAt),
		}
	case "user_profile_facts":
		f, ok := row.(model.UserProfileFact)
		if !ok {
			if fp, ok2 := row.(*model.UserProfileFact); ok2 && fp != nil {
				f = *fp
			} else {
				return "", fmt.Errorf("canonical user_profile_facts: bad type %T", row)
			}
		}
		m = map[string]any{
			"id": f.ID, "user_id": f.UserID, "field": f.Field, "value": f.Value, "status": f.Status,
			"batch_id": f.BatchID, "observed_at": canonicalTimePtr(f.ObservedAt),
			"last_seen_at": canonicalTimePtr(f.LastSeenAt), "evidence_count": f.EvidenceCount,
			"source_msg_id": f.SourceMsgID, "source": f.Source, "invalidated_at": canonicalTimePtr(f.InvalidatedAt),
			"created_at": canonicalTime(f.CreatedAt),
		}
	default:
		return "", fmt.Errorf("canonical: unknown table %q", table)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
