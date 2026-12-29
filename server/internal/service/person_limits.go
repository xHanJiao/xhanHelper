package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"xhan-helper/internal/model"
)

// 人物字段长度/数量边界（代码常量，不随配置变化）。
const (
	PersonNameMinRunes     = 2
	PersonNameMaxRunes     = 64
	PersonAliasMinRunes    = 2
	PersonAliasMaxRunes    = 32
	PersonMaxAliases       = 20
	PersonRelationMaxRunes = 128
	PersonQuoteMaxRunes    = 2000
	PersonTopicMaxRunes    = 32
	PersonCircleMaxRunes   = 16

	// schema 硬上限（与 config.PersonSchema* 同值，单测钉住）。
	PersonSchemaSummaryMaxRunes   = 4000
	PersonSchemaFactQuoteMaxRunes = 2000
	PersonSchemaFactsPageSizeMax  = 50
)

// NormalizePersonText 规范化人物名字/别名：NFKC、英文小写、连续空白折叠为单空格、trim。
// v1 不做简繁/异体字映射。
func NormalizePersonText(s string) string {
	s = norm.NFKC.String(s)
	s = strings.ToLower(s)
	return strings.Join(strings.Fields(s), " ")
}

// PersonQuoteHash 计算 quote 的 sha256 hex（幂等去重键）。
func PersonQuoteHash(quote string) string {
	h := sha256.Sum256([]byte(quote))
	return hex.EncodeToString(h[:])
}

// EncodePersonAliases / DecodePersonAliases 读写 people.aliases JSON 列。
func EncodePersonAliases(aliases []string) (string, error) {
	if aliases == nil {
		aliases = []string{}
	}
	b, err := json.Marshal(aliases)
	if err != nil {
		return "", fmt.Errorf("encode person aliases: %w", err)
	}
	return string(b), nil
}

// DecodePersonAliases 容错解析 aliases JSON（空/损坏按空列表，调用方决定是否报错）。
func DecodePersonAliases(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("decode person aliases: %w", err)
	}
	return out, nil
}

// 泛称/亲属称谓/通用角色/高频功能词（规范化后整词命中即拒写为别名）。
var personAliasStopWords = map[string]bool{}

// ASCII 停用词（小写）。
var personAliasASCIIStopWords = map[string]bool{}

func init() {
	for _, w := range []string{
		"爸", "妈", "爸爸", "妈妈", "老爸", "老妈", "父亲", "母亲", "父母", "双亲", "爹", "娘",
		"哥", "姐", "弟", "妹", "哥哥", "姐姐", "弟弟", "妹妹", "兄弟", "姐妹", "兄长", "弟妹",
		"爷爷", "奶奶", "外公", "外婆", "姥姥", "姥爷", "祖父", "祖母", "外祖父", "外祖母",
		"儿子", "女儿", "孩子", "小孩", "宝宝", "子女", "闺女", "小子",
		"老公", "老婆", "丈夫", "妻子", "媳妇", "对象", "爱人", "伴侣", "男朋友", "女朋友", "男友", "女友",
		"叔叔", "阿姨", "舅舅", "舅妈", "姑姑", "姑父", "伯伯", "伯父", "婶婶", "姨夫", "姨父",
		"表哥", "表姐", "表弟", "表妹", "堂哥", "堂姐", "堂弟", "堂妹", "表兄", "表嫂",
		"女婿", "儿媳", "儿媳", "孙子", "孙女", "外孙", "外孙女", "侄子", "侄女", "外甥", "外甥女",
		"老板", "领导", "领导们", "上司", "下属", "同事", "同事", "朋友", "好友", "同学", "老师", "师傅",
		"邻居", "室友", "闺蜜", "哥们", "兄弟", "客户", "甲方", "乙方", "经理", "主管", "总监", "同事", "同事",
		"家人", "亲戚", "亲属", "家里人", "家里", "大家", "别人", "人家", "自己", "我们", "他们", "她们", "咱们", "你们",
		"今天", "昨天", "明天", "后天", "前天", "现在", "刚才", "刚刚", "目前", "之前", "以后", "最近", "今年", "去年", "明年",
		"什么", "怎么", "这个", "那个", "这些", "那些", "这里", "那里", "哪儿", "哪里", "为什么", "怎么样", "多少", "时候",
		"一下", "一些", "一个", "一直", "一起", "一样", "可以", "可能", "应该", "需要", "知道", "觉得", "因为", "所以", "但是",
		"如果", "虽然", "然后", "而且", "或者", "还有", "就是", "不是", "没有", "已经", "正在", "还是", "只是", "比较", "非常",
		"特别", "真的", "其实", "当然", "确实", "应该", "必须", "一定", "可能", "也许", "大概", "差不多",
	} {
		personAliasStopWords[NormalizePersonText(w)] = true
	}
	for _, w := range []string{
		"the", "and", "for", "not", "but", "are", "was", "were", "will", "would", "could", "should",
		"this", "that", "these", "those", "with", "from", "into", "about", "have", "has", "had",
		"you", "your", "they", "them", "their", "she", "her", "his", "him", "its", "our", "who", "what",
		"when", "where", "why", "how", "yes", "no", "ok", "hello", "hi", "hey", "thanks", "thank",
		"mom", "dad", "mother", "father", "brother", "sister", "son", "daughter", "wife", "husband",
		"friend", "boss", "teacher", "colleague", "family", "people", "person", "man", "woman", "girl", "boy",
		"is", "to", "it", "in", "on", "at", "of", "or", "as", "by", "be", "do", "go", "me", "my", "we",
		"he", "us", "so", "am", "an", "if", "up",
	} {
		personAliasASCIIStopWords[w] = true
	}
}

// ValidatePersonName 校验主名：2–64 rune，非空，规范化后 ≥2，不是停用泛称。
func ValidatePersonName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("name 不能为空")
	}
	n := utf8.RuneCountInString(trimmed)
	if n < PersonNameMinRunes || n > PersonNameMaxRunes {
		return fmt.Errorf("name 需为 %d–%d 字（当前 %d 字）", PersonNameMinRunes, PersonNameMaxRunes, n)
	}
	nrm := NormalizePersonText(trimmed)
	if utf8.RuneCountInString(nrm) < PersonNameMinRunes {
		return fmt.Errorf("name 规范化后需至少 %d 字", PersonNameMinRunes)
	}
	return nil
}

// IsPersonAliasStopWord 别名是否命中泛称/称谓/功能词停用表（规范化后）。
func IsPersonAliasStopWord(alias string) bool {
	nrm := NormalizePersonText(alias)
	if nrm == "" {
		return false
	}
	if personAliasStopWords[nrm] || personAliasASCIIStopWords[nrm] {
		return true
	}
	// 停用表为整词匹配；去掉空格后的形式再查一次（例如 "the cat" 不拦，但 "the" 拦）
	if personAliasStopWords[strings.ReplaceAll(nrm, " ", "")] {
		return true
	}
	return false
}

// isASCIILatinAlias 判断规范化别名是否全部由 ASCII 字母/数字/空格构成。
func isASCIILatinAlias(nrm string) bool {
	if nrm == "" {
		return false
	}
	hasLetter := false
	for _, r := range nrm {
		switch {
		case r >= 'a' && r <= 'z':
			hasLetter = true
		case r >= '0' && r <= '9':
		case r == ' ':
		default:
			return false
		}
	}
	return hasLetter
}

// ValidatePersonAlias 校验单条别名：2–32 rune、规范化后 ≥2、非泛称/停用词、纯 ASCII 拉丁别名最短 2 字母。
func ValidatePersonAlias(alias string) error {
	trimmed := strings.TrimSpace(alias)
	if trimmed == "" {
		return errors.New("alias 不能为空")
	}
	n := utf8.RuneCountInString(trimmed)
	if n < PersonAliasMinRunes || n > PersonAliasMaxRunes {
		return fmt.Errorf("alias 需为 %d–%d 字（当前 %d 字）：%q", PersonAliasMinRunes, PersonAliasMaxRunes, n, trimmed)
	}
	nrm := NormalizePersonText(trimmed)
	if utf8.RuneCountInString(nrm) < PersonAliasMinRunes {
		return fmt.Errorf("alias 规范化后需至少 %d 字：%q", PersonAliasMinRunes, trimmed)
	}
	if IsPersonAliasStopWord(trimmed) {
		return fmt.Errorf("alias 是泛称/停用词，不能作为别名：%q", trimmed)
	}
	if isASCIILatinAlias(nrm) {
		letters := 0
		for _, r := range nrm {
			if r >= 'a' && r <= 'z' {
				letters++
			}
		}
		if letters < 2 {
			return fmt.Errorf("英文别名最短 2 个字母：%q", trimmed)
		}
	}
	return nil
}

// ValidatePersonAliases 校验别名列表长度上限与逐项合法性；返回规范化后的去重列表。
func ValidatePersonAliases(aliases []string) ([]string, error) {
	if len(aliases) == 0 {
		return nil, nil
	}
	if len(aliases) > PersonMaxAliases {
		return nil, fmt.Errorf("aliases 最多 %d 个（当前 %d 个）", PersonMaxAliases, len(aliases))
	}
	seen := make(map[string]bool, len(aliases))
	out := make([]string, 0, len(aliases))
	for _, a := range aliases {
		if err := ValidatePersonAlias(a); err != nil {
			return nil, err
		}
		nrm := NormalizePersonText(a)
		if seen[nrm] {
			continue
		}
		seen[nrm] = true
		out = append(out, strings.TrimSpace(a))
	}
	return out, nil
}

// ValidatePersonRelation 校验关系：≤128 rune。
func ValidatePersonRelation(rel string) error {
	if utf8.RuneCountInString(strings.TrimSpace(rel)) > PersonRelationMaxRunes {
		return fmt.Errorf("relation 不超过 %d 字", PersonRelationMaxRunes)
	}
	return nil
}

// ValidatePersonCircle 校验分组：空或枚举内。
func ValidatePersonCircle(circle string) error {
	circle = strings.TrimSpace(circle)
	if circle == "" {
		return nil
	}
	if utf8.RuneCountInString(circle) > PersonCircleMaxRunes {
		return fmt.Errorf("circle 不超过 %d 字", PersonCircleMaxRunes)
	}
	for _, v := range model.PersonCircleValues() {
		if circle == v {
			return nil
		}
	}
	return fmt.Errorf("circle 非法：%q（可选：%s）", circle, strings.Join(model.PersonCircleValues(), "/"))
}

// ValidatePersonQuote 校验 fact 原文：非空且 ≤2000 rune。
func ValidatePersonQuote(quote string) error {
	if strings.TrimSpace(quote) == "" {
		return errors.New("quote 不能为空")
	}
	if utf8.RuneCountInString(quote) > PersonQuoteMaxRunes {
		return fmt.Errorf("quote 不超过 %d 字", PersonQuoteMaxRunes)
	}
	return nil
}

// NormalizePersonTopic 规范化 topic 原始词（trim、限长 32、空则「其它」）。
func NormalizePersonTopic(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "其它"
	}
	if utf8.RuneCountInString(raw) > PersonTopicMaxRunes {
		raw = string([]rune(raw)[:PersonTopicMaxRunes])
	}
	return raw
}

// PersonTopicSeeds — 初始 topic 枚举。
func PersonTopicSeeds() []string {
	return []string{"家庭", "社交", "工作", "住址", "兴趣", "饮食", "健康", "金钱", "习惯", "偏好", "经历", "其它"}
}

// normalizeForMatch 用于子串匹配/相等判定的规范化：保留大小写折叠与空白折叠。
func normalizeForMatch(s string) string { return NormalizePersonText(s) }

// ContainsAliasToken 判断 token（规范化后）是否作为连续片段出现在 text（规范化后）。
func ContainsAliasToken(text, token string) bool {
	t := NormalizePersonText(text)
	k := NormalizePersonText(token)
	if t == "" || k == "" {
		return false
	}
	if k == t {
		return true
	}
	for i := 0; i+len(k) <= len(t); i++ {
		if t[i:i+len(k)] == k {
			if i > 0 && isASCIIWordByte(t[i-1]) && isASCIIWordByte(k[0]) {
				continue
			}
			end := i + len(k)
			if end < len(t) && isASCIIWordByte(t[end]) && isASCIIWordByte(k[len(k)-1]) {
				continue
			}
			return true
		}
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// IsASCIIWord 判断字符串是否只含 ASCII 字母/数字/空格（供匹配边界判断复用）。
func IsASCIIWord(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || unicode.IsSpace(r)) {
			return false
		}
	}
	return true
}

// SortAliases 规范化去重并稳定排序（用于 canonical 比较/存储）。
func SortAliases(aliases []string) []string {
	seen := make(map[string]bool, len(aliases))
	out := make([]string, 0, len(aliases))
	for _, a := range aliases {
		n := NormalizePersonText(a)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, strings.TrimSpace(a))
	}
	sort.SliceStable(out, func(i, j int) bool { return NormalizePersonText(out[i]) < NormalizePersonText(out[j]) })
	return out
}
