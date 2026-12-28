package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func discoverQuoteJSON(memoryID, quote string) string {
	b, _ := json.Marshal(map[string]string{"memory_id": memoryID, "quote": quote})
	return string(b)
}

func TestPersonBuildDiscover_EndToEnd(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{Name: "CJ", Aliases: `["常姣"]`})
	env.seedPerson(model.Person{Name: "常勇", Aliases: `["阿勇"]`})

	conv1, conv2 := "c1", "c2"
	day1 := env.now.Add(-72 * time.Hour)
	m1 := env.seedMemory(model.UserMemory{
		MemoryKey: "k1", ContentHash: "h1", Topic: "家人", SourceConvID: &conv1, CreatedAt: day1,
		MemoryValue: "常珍（珍姐）是CJ的姐姐，住城东雁鸣湖；她曾在家做羊排招待用户。",
	})
	m2 := env.seedMemory(model.UserMemory{
		MemoryKey: "k2", ContentHash: "h2", Topic: "家人", SourceConvID: &conv2, CreatedAt: day1.Add(24 * time.Hour),
		MemoryValue: "恒飞哥（任恒飞）一早顺路把常珍和女儿任幸带到用户家，常勇也在。",
	})
	m3 := env.seedMemory(model.UserMemory{
		MemoryKey: "k3", ContentHash: "h3", Topic: "家人", SourceConvID: &conv1, CreatedAt: day1.Add(48 * time.Hour),
		MemoryValue: "用户妻子CJ的姐姐本名叫常珍（语音识别常误作长征），丈夫任恒飞。",
	})
	m4 := env.seedMemory(model.UserMemory{
		MemoryKey: "k4", ContentHash: "h4", Topic: "家人", CreatedAt: day1.Add(50 * time.Hour),
		MemoryValue: "任幸是CJ与任恒飞的女儿，管CJ叫小姨。",
	})
	m5 := env.seedMemory(model.UserMemory{
		MemoryKey: "k5", ContentHash: "h5", Topic: "家人", CreatedAt: day1.Add(51 * time.Hour),
		MemoryValue: "任星是CJ姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女。",
	})
	m6 := env.seedMemory(model.UserMemory{
		MemoryKey: "k6", ContentHash: "h6", Topic: "同事", CreatedAt: day1.Add(52 * time.Hour),
		MemoryValue: "一位同事和邻居一起吃饭，用户提到同事和常勇。",
	})
	m7 := env.seedMemory(model.UserMemory{
		MemoryKey: "k7", ContentHash: "h7", Topic: "杂项", CreatedAt: day1.Add(53 * time.Hour),
		MemoryValue: "楼下一位路人甲和用户闲聊；一位医生建议多休息。",
	})

	script := `{"candidates":[
		{"name":"常珍","aliases":["珍姐","珍姐","大姐"],"relation":"CJ的姐姐","quotes":[
			{"memory_id":"` + m3.ID + `","quote":"用户妻子CJ的姐姐本名叫常珍"},
			{"memory_id":"` + m1.ID + `","quote":"常珍（珍姐）是CJ的姐姐"},
			{"memory_id":"` + m2.ID + `","quote":"恒飞哥（任恒飞）一早顺路把常珍和女儿任幸带到用户家"}
		]},
		{"name":"任恒飞","aliases":["恒飞哥"],"relation":"CJ的姐夫","quotes":[
			{"memory_id":"` + m2.ID + `","quote":"恒飞哥（任恒飞）一早顺路把常珍和女儿任幸带到用户家"},
			{"memory_id":"` + m3.ID + `","quote":"丈夫任恒飞"}
		]},
		{"name":"任幸","relation":"用户的外甥女","quotes":[
			{"memory_id":"` + m2.ID + `","quote":"女儿任幸带到用户家"},
			{"memory_id":"` + m4.ID + `","quote":"任幸是CJ与任恒飞的女儿"}
		]},
		{"name":"任星","relation":"CJ姐姐的女儿","quotes":[
			{"memory_id":"` + m5.ID + `","quote":"任星是CJ姐姐常珍与姐夫任恒飞的女儿"}
		]},
		{"name":"常勇","aliases":["阿勇"],"relation":"CJ的弟弟","quotes":[
			{"memory_id":"` + m2.ID + `","quote":"常勇也在"}
		]},
		{"name":"同事","quotes":[
			{"memory_id":"` + m6.ID + `","quote":"一位同事和邻居一起吃饭"}
		]},
		{"name":"医生","quotes":[
			{"memory_id":"` + m7.ID + `","quote":"一位医生建议多休息"}
		]},
		{"name":"路人甲","quotes":[
			{"memory_id":"` + m1.ID + `","quote":"这句引文不在原文里"}
		]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: "```json\n" + script + "\n```"},
		{Content: `{"same":false,"canonical":"","reason":"常珍与常姣是不同人"}`},
		{Content: `{"same":false,"canonical":"","reason":"常珍与常勇是不同人"}`},
		{Content: `{"same":true,"canonical":"任幸","reason":"同一人错字"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if res.MemoriesScanned != 7 || res.ExistingCards != 2 {
		t.Errorf("scanned/existing wrong: %+v", res)
	}
	if res.ExistingSkipped != 1 || res.Rejected != 3 || res.InvalidQuotes != 1 {
		t.Errorf("counts wrong: existing_skipped=%d rejected=%d invalid_quotes=%d", res.ExistingSkipped, res.Rejected, res.InvalidQuotes)
	}
	if fake.calls != 4 {
		t.Fatalf("LLM calls = %d, want 4 (discover + 2 existing not-same + candidate same)", fake.calls)
	}
	if !strings.Contains(fake.reqs[0].SystemPrompt, "只报原文中逐字出现的具体人名") ||
		!strings.Contains(fake.reqs[0].Messages[0].Content, "<existing>CJ、常姣、常勇、阿勇</existing>") ||
		!strings.Contains(fake.reqs[0].Messages[0].Content, `<m id="`+m1.ID+`"`) {
		t.Errorf("discover prompt/input wrong: sys=%s input=%s", fake.reqs[0].SystemPrompt, fake.reqs[0].Messages[0].Content)
	}
	if !strings.Contains(fake.reqs[1].SystemPrompt, "同一个真实人物") ||
		(!strings.Contains(fake.reqs[1].Messages[0].Content, "candidate_a") || !strings.Contains(fake.reqs[1].Messages[0].Content, "candidate_b")) {
		t.Errorf("adjudicate prompt/input wrong: %s / %s", fake.reqs[1].SystemPrompt, fake.reqs[1].Messages[0].Content)
	}
	if !strings.Contains(fake.reqs[1].SystemPrompt, "不是唯一证据") ||
		!strings.Contains(fake.reqs[3].Messages[0].Content, "identity_signals:") ||
		!strings.Contains(fake.reqs[1].Messages[0].Content, "identity_signals: edit_same_len") {
		t.Errorf("adjudicate signals/evidence guard missing: sys=%s req1=%s req3=%s", fake.reqs[1].SystemPrompt, fake.reqs[1].Messages[0].Content, fake.reqs[3].Messages[0].Content)
	}
	if sc, ok := llmcost.ScenarioFromContext(fake.ctxs[0]); !ok || sc.SubCategory != llmcost.SubPersonBuild || sc.RefID != "discover" {
		t.Errorf("discover scenario wrong: %+v ok=%v", sc, ok)
	}

	byName := map[string]DiscoverCandidate{}
	for _, c := range res.Candidates {
		byName[c.Name] = c
	}
	if _, ok := byName["常勇"]; ok {
		t.Errorf("existing card must be skipped: %+v", res.Candidates)
	}
	if len(res.Candidates) != 3 {
		t.Fatalf("candidate count = %d, want 3: %+v", len(res.Candidates), res.Candidates)
	}
	chang := byName["常珍"]
	if chang.Class != "strong" || chang.MentionRows != 3 || chang.DistinctConv != 2 || chang.DistinctDays != 3 {
		t.Errorf("常珍 metadata wrong: %+v", chang)
	}
	if chang.Relation != "CJ的姐姐" || len(chang.Aliases) != 2 || chang.Aliases[0] != "珍姐" || chang.Aliases[1] != "大姐" {
		t.Errorf("常珍 aliases/relation wrong: %+v", chang)
	}
	if len(chang.Evidence) != 3 || chang.Evidence[0].Date != day1.Format("2006-01-02") || chang.Evidence[0].MemoryID != m1.ID {
		t.Errorf("evidence not sorted/deduped: %+v", chang.Evidence)
	}
	if hf := byName["任恒飞"]; hf.Class != "strong" || hf.MentionRows != 2 || len(hf.Aliases) != 1 || hf.Aliases[0] != "恒飞哥" {
		t.Errorf("任恒飞 wrong: %+v", hf)
	}
	xing, ok := byName["任幸"]
	if !ok {
		t.Fatalf("adjudicated canonical 任幸 missing: %+v", res.Candidates)
	}
	if xing.Class != "strong" || xing.MentionRows != 3 || len(xing.Conflicts) != 0 {
		t.Errorf("merged 任幸 wrong: %+v", xing)
	}
	if _, exists := byName["任星"]; exists {
		t.Errorf("adjudicated same candidate 任星 must fold into 任幸")
	}
	for _, a := range xing.Aliases {
		if a == "任星" {
			t.Errorf("typo variant must not become alias: %+v", xing.Aliases)
		}
	}
	if len(res.FoldedCandidates) != 1 || res.FoldedCandidates[0].From != "任星" || res.FoldedCandidates[0].To != "任幸" ||
		res.FoldedCandidates[0].Rule != "identity_llm" || res.FoldedCandidates[0].MentionRows != 1 ||
		!hasIdentitySignal(res.FoldedCandidates[0].Signals, service.PersonIdentityPinyinSame) || len(res.FoldedCandidates[0].Evidence) == 0 {
		t.Errorf("folded candidates wrong: %+v", res.FoldedCandidates)
	}
	if len(res.FoldedExisting) != 1 || res.FoldedExisting[0].From != "常勇" || res.FoldedExisting[0].To != "常勇" || res.FoldedExisting[0].Rule != "exact" {
		t.Errorf("folded existing wrong: %+v", res.FoldedExisting)
	}
	if res.StrongCount != 3 || res.ConflictCount != 0 || res.WeakCount != 0 {
		t.Errorf("class counts wrong: %+v", res)
	}
	// Report-only：不写任何人物表。
	var nPeople, nFacts int64
	env.db.Model(&model.Person{}).Count(&nPeople)
	env.db.Model(&model.PersonFact{}).Count(&nFacts)
	if nPeople != 2 || nFacts != 0 {
		t.Errorf("discover must not write: people=%d facts=%d", nPeople, nFacts)
	}
}

func TestPersonBuildDiscover_CrossChunkAliasMergeAndPagination(t *testing.T) {
	env := newPersonTestEnv(t)
	conv := "c1"
	d := env.now.Add(-time.Hour)
	var allIDs []string
	for i := 0; i < discoverChunkSize+2; i++ {
		m := env.seedMemory(model.UserMemory{
			MemoryKey: fmt.Sprintf("k%d", i), ContentHash: fmt.Sprintf("h%d", i), Topic: "杂项",
			SourceConvID: &conv, CreatedAt: d.Add(time.Duration(i) * time.Minute),
			MemoryValue: fmt.Sprintf("第%d条记忆，用户和恒飞哥、任恒飞吃饭。", i),
		})
		allIDs = append(allIDs, m.ID)
	}
	secondChunk := `{"candidates":[
		{"name":"任恒飞","aliases":["恒飞哥"],"relation":"CJ的姐夫","quotes":[{"memory_id":"` + allIDs[0] + `","quote":"恒飞哥、任恒飞吃饭"}]},
		{"name":"恒飞哥","aliases":["任恒飞"],"relation":"","quotes":[{"memory_id":"` + allIDs[1] + `","quote":"恒飞哥、任恒飞吃饭"}]}
	]}`
	// ListByUser 按 created_at DESC：chunk1 为索引最大的 40 条（41..2），chunk2 为索引 1、0。
	firstChunk := `{"candidates":[
		{"name":"任恒飞","aliases":["恒飞哥"],"relation":"CJ的姐夫","quotes":[{"memory_id":"` + allIDs[len(allIDs)-1] + `","quote":"恒飞哥、任恒飞吃饭"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: firstChunk},
		{Content: secondChunk},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 2 {
		t.Fatalf("chunk calls = %d, want 2", fake.calls)
	}
	if res.MemoriesScanned != discoverChunkSize+2 || len(res.Candidates) != 1 {
		t.Fatalf("cross-chunk merge wrong: scanned=%d candidates=%+v", res.MemoriesScanned, res.Candidates)
	}
	c := res.Candidates[0]
	if len(c.Evidence) != 3 || c.MentionRows != 3 || c.Class != "strong" {
		t.Errorf("merged evidence wrong: %+v", c)
	}
	if len(c.Aliases) != 1 || c.Aliases[0] != "恒飞哥" {
		t.Errorf("merged aliases wrong: %+v", c.Aliases)
	}
}

func TestPersonBuildDiscover_RetryAndErrors(t *testing.T) {
	env := newPersonTestEnv(t)
	m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "常珍是CJ的姐姐。", CreatedAt: env.now})
	valid := `{"candidates":[{"name":"常珍","relation":"CJ的姐姐","quotes":[{"memory_id":"` + m.ID + `","quote":"常珍是CJ的姐姐"}]}]}`

	// 首试解析失败 -> 重试 1 次成功。
	fake := &personTestFakeLLM{script: []llm.Message{{Content: "not json"}, {Content: valid}}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil || len(res.Candidates) != 1 || res.Candidates[0].Class != "weak" {
		t.Fatalf("retry success wrong: res=%+v err=%v", res, err)
	}
	if fake.calls != 2 || !strings.Contains(fake.reqs[1].Messages[0].Content, "上次输出无法解析") {
		t.Errorf("retry request wrong: calls=%d input=%s", fake.calls, fake.reqs[1].Messages[0].Content)
	}

	// 两次都失败 -> 返回错误。
	fakeFail := &personTestFakeLLM{script: []llm.Message{{Content: "bad1"}, {Content: "bad2"}}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeFail).Discover(context.Background(), "u1"); err == nil || !strings.Contains(err.Error(), "discover chunk") {
		t.Fatalf("double failure must error: %v", err)
	}

	// 预算耗尽不重试、原样传播 sentinel。
	fakeBudget := &personTestFakeLLM{errs: map[int]error{0: ErrBudgetExhausted}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeBudget).Discover(context.Background(), "u1"); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("budget err = %v, want ErrBudgetExhausted", err)
	}
	if fakeBudget.calls != 1 {
		t.Errorf("budget failure must not retry: calls=%d", fakeBudget.calls)
	}

	// 重试请求再次失败时保留带 chunk 大小的错误（预算耗尽仍原样传播）。
	fakeRetryFail := &personTestFakeLLM{script: []llm.Message{{Content: "bad1"}}, errs: map[int]error{1: errors.New("llm retry down")}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeRetryFail).Discover(context.Background(), "u1"); err == nil || !strings.Contains(err.Error(), "discover chunk") || !strings.Contains(err.Error(), "llm retry down") {
		t.Fatalf("retry failure must wrap chunk error: %v", err)
	}

	// 空记忆不调用 LLM。
	emptyEnv := newPersonTestEnv(t)
	emptyFake := &personTestFakeLLM{}
	emptyRes, err := emptyEnv.newBuilder(config.DefaultPersonConfig(), emptyFake).Discover(context.Background(), "u1")
	if err != nil || emptyFake.calls != 0 || len(emptyRes.Candidates) != 0 || emptyRes.MemoriesScanned != 0 {
		t.Fatalf("empty memories wrong: res=%+v err=%v calls=%d", emptyRes, err, emptyFake.calls)
	}

	// 记忆加载失败传播。
	envDB := newPersonTestEnv(t)
	envDB.db.Migrator().DropTable(&model.UserMemory{})
	if _, err := envDB.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).Discover(context.Background(), "u1"); err == nil {
		t.Fatal("memory db error must propagate")
	}
}

func TestDiscoverValidationAndConflictHelpers(t *testing.T) {
	mem := model.UserMemory{ID: "mem1", Topic: "t", MemoryValue: "常珍是CJ的姐姐。", CreatedAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}
	chunk := map[string]model.UserMemory{"mem1": mem}

	// 用户本人称呼（含 profile 称呼与 CLI 传入账号）：跳过不报。
	memSelf := model.UserMemory{ID: "memS", MemoryValue: "韩潇和 xhan 是同一个人。", CreatedAt: mem.CreatedAt}
	selfRes := &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "韩潇", Quotes: []discoverRawQuote{{MemoryID: "memS", Quote: "韩潇和 xhan"}},
	}, map[string]model.UserMemory{"memS": memSelf}, map[string]bool{"韩潇": true}, selfRes); ok || selfRes.SelfSkipped != 1 {
		t.Errorf("self name must be skipped: ok=%v self_skipped=%d", ok, selfRes.SelfSkipped)
	}

	// 合法候选：别名过滤（停用词/同主名/重复）、relation 截断、quote 截断。
	longRel := strings.Repeat("关", discoverRelationMaxRunes+5)
	res := &DiscoverResult{}
	parsed, ok := validateDiscoverRaw(discoverRawCandidate{
		Name:     "常珍",
		Aliases:  []string{"珍姐", "珍姐", "常珍", "朋友", "阿", strings.Repeat("别", 40)},
		Relation: longRel,
		Quotes:   []discoverRawQuote{{MemoryID: "mem1", Quote: "常珍是CJ的姐姐"}},
	}, chunk, nil, res)
	if !ok {
		t.Fatal("valid candidate rejected")
	}
	if len(parsed.aliases) != 1 || parsed.aliases[0] != "珍姐" {
		t.Errorf("aliases filter wrong: %v", parsed.aliases)
	}
	if utf8.RuneCountInString(parsed.relation) != discoverRelationMaxRunes {
		t.Errorf("relation truncate wrong: %d", utf8.RuneCountInString(parsed.relation))
	}

	// 长度上限：alias 最多 discoverAliasMax 个。
	manyAliases := []string{}
	for i := 0; i < discoverAliasMax+3; i++ {
		manyAliases = append(manyAliases, fmt.Sprintf("别名%02d", i))
	}
	parsed, ok = validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍", Aliases: manyAliases,
		Quotes: []discoverRawQuote{{MemoryID: "mem1", Quote: "常珍是CJ的姐姐"}},
	}, chunk, nil, &DiscoverResult{})
	if !ok || len(parsed.aliases) != discoverAliasMax {
		t.Errorf("alias cap wrong: ok=%v len=%d", ok, len(parsed.aliases))
	}

	// alias-only 证据里 name 从未出现：拒。
	memAliasOnly := model.UserMemory{ID: "mem2", MemoryValue: "珍姐来家里吃饭。", CreatedAt: mem.CreatedAt}
	res = &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍", Aliases: []string{"珍姐"},
		Quotes: []discoverRawQuote{{MemoryID: "mem2", Quote: "珍姐来家里吃饭"}},
	}, map[string]model.UserMemory{"mem2": memAliasOnly}, nil, res); ok {
		t.Error("alias-only evidence must reject (name never appears)")
	}
	if res.Rejected != 1 {
		t.Errorf("rejected count = %d, want 1", res.Rejected)
	}

	// 泛称主名 / 单字主名 / 停用词主名：拒。
	for _, name := range []string{"同事", "珍", "大家"} {
		res = &DiscoverResult{}
		if _, ok := validateDiscoverRaw(discoverRawCandidate{
			Name: name, Quotes: []discoverRawQuote{{MemoryID: "mem1", Quote: "常珍是CJ的姐姐"}},
		}, chunk, nil, res); ok || res.Rejected != 1 {
			t.Errorf("name %q should be rejected: ok=%v rejected=%d", name, ok, res.Rejected)
		}
	}

	// quote 超过上限截断后仍含 name 才有效；截断后丢失 name 的被拒。
	longMem := model.UserMemory{ID: "mem3", MemoryValue: "开头" + strings.Repeat("填充", 120) + "常珍在末尾。", CreatedAt: mem.CreatedAt}
	res = &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍", Quotes: []discoverRawQuote{{MemoryID: "mem3", Quote: longMem.MemoryValue}},
	}, map[string]model.UserMemory{"mem3": longMem}, nil, res); ok || res.Rejected != 1 || res.InvalidQuotes != 1 {
		t.Errorf("oversized quote losing name must be rejected: ok=%v rejected=%d invalid=%d", ok, res.Rejected, res.InvalidQuotes)
	}

	// chunk id 不属于本块（跨块引用）按无效 quote 处理。
	res = &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍", Quotes: []discoverRawQuote{{MemoryID: "other", Quote: "常珍是CJ的姐姐"}},
	}, chunk, nil, res); ok || res.InvalidQuotes != 1 || res.Rejected != 1 {
		t.Errorf("foreign chunk memory id must be invalid: ok=%v invalid=%d rejected=%d", ok, res.InvalidQuotes, res.Rejected)
	}

	// 证据超过 discoverEvidenceMax 时截断并记 note（在 Discover 聚合层验证计数，这里验证单块去重）。
	res = &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍", Relation: "CJ的姐姐",
		Quotes: []discoverRawQuote{{MemoryID: "mem1", Quote: "常珍是CJ的姐姐"}},
	}, chunk, nil, res); !ok {
		t.Error("basic candidate should pass")
	}

	// 同一 memory 多条 quote 只保留一条 evidence。
	res = &DiscoverResult{}
	parsed, ok = validateDiscoverRaw(discoverRawCandidate{
		Name: "常珍",
		Quotes: []discoverRawQuote{
			{MemoryID: "mem1", Quote: "常珍是CJ的姐姐"},
			{MemoryID: "mem1", Quote: "CJ的姐姐"},
		},
	}, chunk, nil, res)
	if !ok || len(parsed.evidence) != 1 {
		t.Errorf("per-memory evidence dedupe wrong: ok=%v ev=%d", ok, len(parsed.evidence))
	}

	// 共享身份层信号 + 已有卡索引（确定性仅唯一卡 ID；其余走 similar）。
	if sig := service.PersonIdentitySignals([]string{"任幸"}, []string{"任星"}); !hasIdentitySignal(sig, service.PersonIdentityEditSameLen) || !hasIdentitySignal(sig, service.PersonIdentityPinyinSame) {
		t.Errorf("任幸/任星 signals wrong: %v", sig)
	}
	if sig := service.PersonIdentitySignals([]string{"常珍"}, []string{"长征"}); !hasIdentitySignal(sig, service.PersonIdentityPinyinSame) {
		t.Errorf("常珍/长征 pinyin_same missing: %v", sig)
	}
	// 已有卡匹配：老cj -> CJ（确定性前缀）；常勇哥 -> 常勇（确定性称呼后缀）；常龙/常珍/任恒飞走 LLM 疑似入口。
	ix := newDiscoverExistingIndex(map[string][]discoverExistingCard{
		"cj": {{id: "pCJ", name: "CJ"}}, "常姣": {{id: "pCJ", name: "CJ"}},
		"常勇": {{id: "pCY", name: "常勇"}}, "常勇老弟": {{id: "pCY", name: "常勇"}},
		"任恒远": {{id: "pRH", name: "任恒远"}},
		"小明":  {{id: "pA", name: "小明"}, {id: "pB", name: "小明"}},
	})
	ega := &discoverGroup{name: "老cj", nrm: "老cj", aliasNrm: map[string]bool{}}
	if m := ix.deterministicMatch(ega); m.ambiguous || len(m.cards) != 1 || m.cards[0].name != "CJ" || m.rule != service.PersonIdentityPrefixNickname {
		t.Errorf("老cj deterministic match = %+v", m)
	}
	egNick := &discoverGroup{name: "常勇哥", nrm: "常勇哥", aliasNrm: map[string]bool{}}
	if m := ix.deterministicMatch(egNick); m.ambiguous || len(m.cards) != 1 || m.cards[0].id != "pCY" || m.rule != service.PersonIdentityPrefixNickname {
		t.Errorf("常勇哥 deterministic match = %+v", m)
	}
	egb := &discoverGroup{name: "常龙", nrm: "常龙", aliases: []string{"常龙老弟"}, aliasNrm: map[string]bool{"常龙老弟": true}}
	if m := ix.deterministicMatch(egb); len(m.cards) != 0 || m.ambiguous {
		t.Errorf("常龙 must not deterministic fold: %+v", m)
	}
	simB := ix.similarMatches(egb)
	foundChangYong := false
	for _, sm := range simB {
		if sm.card.id == "pCY" && hasIdentitySignal(sm.signals, service.PersonIdentityEditSameLen) {
			foundChangYong = true
		}
	}
	if !foundChangYong {
		t.Errorf("常龙 similar matches = %+v, want pCY(常勇)", simB)
	}
	egc := &discoverGroup{name: "常珍", nrm: "常珍", aliases: []string{"珍姐"}, aliasNrm: map[string]bool{"珍姐": true}}
	// 2 字名单字差现在也进入 LLM 疑似卡（常珍 vs 常勇），不再被机械排除。
	if simC := ix.similarMatches(egc); len(simC) != 2 || simC[0].card.id != "pCJ" || simC[1].card.id != "pCY" {
		t.Errorf("常珍 similar matches = %+v, want pCJ(常姣) + pCY(常勇)", simC)
	}
	egd := &discoverGroup{name: "任恒飞", nrm: "任恒飞", aliasNrm: map[string]bool{}}
	if simD := ix.similarMatches(egd); len(simD) == 0 || simD[0].card.id != "pRH" || !hasIdentitySignal(simD[0].signals, service.PersonIdentityEditSameLen) {
		t.Errorf("任恒飞 similar matches = %+v", simD)
	}
	// 多张卡共享同一 token 时歧义，不自动折叠。
	egAmb := &discoverGroup{name: "小明", nrm: "小明", aliasNrm: map[string]bool{}}
	if m := ix.deterministicMatch(egAmb); !m.ambiguous || len(m.cards) != 2 {
		t.Errorf("ambiguous existing token must mark ambiguous: %+v", m)
	}
	// 小伟/王伟 是 short_nickname：非确定性（不自动折），走 LLM 疑似。
	ixNick := newDiscoverExistingIndex(map[string][]discoverExistingCard{"王伟": {{id: "pWW", name: "王伟"}}})
	egShort := &discoverGroup{name: "小伟", nrm: "小伟", aliasNrm: map[string]bool{}}
	if m := ixNick.deterministicMatch(egShort); len(m.cards) != 0 || m.ambiguous {
		t.Errorf("小伟 must not deterministic fold to 王伟: %+v", m)
	}
	if simShort := ixNick.similarMatches(egShort); len(simShort) != 1 || !hasIdentitySignal(simShort[0].signals, service.PersonIdentityShortNickname) {
		t.Errorf("小伟 similar matches = %+v", simShort)
	}
	// conflicts 清理：自身名字/别名或已折叠名字删掉，保留仍在最终候选中的其他组名。
	gA := &discoverGroup{name: "任幸", nrm: "任幸", aliases: []string{"任幸宝宝"}, aliasNrm: map[string]bool{"任幸宝宝": true},
		conflicts: []string{"任星", "任幸宝宝", "志菲"}}
	gB := &discoverGroup{name: "志菲", nrm: "志菲", aliasNrm: map[string]bool{}}
	cleanupDiscoverConflicts([]*discoverGroup{gA, gB})
	if len(gA.conflicts) != 1 || gA.conflicts[0] != "志菲" {
		t.Errorf("conflicts cleanup wrong: %v", gA.conflicts)
	}
	// 候选间前缀昵称合并：小任幸 -> 任幸（别名与证据并入，记录 folded）。
	gBase := &discoverGroup{name: "任幸", nrm: "任幸", aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{"m1": {MemoryID: "m1"}}}
	gNick := &discoverGroup{name: "小任幸", nrm: "小任幸", aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{"m2": {MemoryID: "m2"}}}
	nickOut, folded := mergeDiscoverNicknameGroups([]*discoverGroup{gNick, gBase})
	if len(nickOut) != 1 || nickOut[0].name != "任幸" || len(nickOut[0].evidence) != 2 || !nickOut[0].aliasNrm["小任幸"] {
		t.Errorf("nickname merge wrong: %+v", nickOut)
	}
	if len(folded) != 1 || folded[0].From != "小任幸" || folded[0].To != "任幸" || folded[0].Rule != "prefix_nickname" {
		t.Errorf("nickname folded wrong: %+v", folded)
	}
	// coalesce：别名/主名重叠的组兜底合并（证据多者为主名）。
	ga := &discoverGroup{name: "赵培栋", nrm: "赵培栋", aliases: []string{"大哥"}, aliasNrm: map[string]bool{"大哥": true},
		evidence: map[string]DiscoverEvidence{"1": {MemoryID: "1"}, "2": {MemoryID: "2"}}}
	gb := &discoverGroup{name: "大哥", nrm: "大哥", aliases: []string{}, aliasNrm: map[string]bool{},
		evidence: map[string]DiscoverEvidence{"3": {MemoryID: "3"}}}
	merged := coalesceDiscoverGroups([]*discoverGroup{gb, ga})
	if len(merged) != 1 || merged[0].name != "赵培栋" || len(merged[0].evidence) != 3 {
		t.Errorf("coalesce wrong: %+v", merged)
	}
	// 证据更多的一方保留主名。
	gc := &discoverGroup{name: "小任幸", nrm: "小任幸", aliases: []string{}, aliasNrm: map[string]bool{},
		evidence: map[string]DiscoverEvidence{"1": {MemoryID: "1"}, "2": {MemoryID: "2"}}}
	gd := &discoverGroup{name: "任幸", nrm: "任幸", aliases: []string{"小任幸"}, aliasNrm: map[string]bool{"小任幸": true},
		evidence: map[string]DiscoverEvidence{"3": {MemoryID: "3"}}}
	merged = coalesceDiscoverGroups([]*discoverGroup{gd, gc})
	if len(merged) != 1 || merged[0].name != "小任幸" || len(merged[0].evidence) != 3 || !merged[0].aliasNrm["任幸"] {
		t.Errorf("coalesce keeper/alias wrong: %+v", merged[0])
	}
}

func TestPersonBuildDiscover_SelfNamesFiltered(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedProfileFact(model.UserProfileFact{Field: "称呼", Value: "韩潇", Status: model.FactStatusActive})
	// outdated 旧称呼不能进 self 集，否则误杀同名真实候选。
	env.seedProfileFact(model.UserProfileFact{Field: "称呼", Value: "常珍", Status: model.FactStatusOutdated})
	m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "韩潇和 xhan 是同一个人，hx 也是他。", CreatedAt: env.now})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", MemoryValue: "常珍是CJ的姐姐。", CreatedAt: env.now})
	script := `{"candidates":[
		{"name":"韩潇","quotes":[{"memory_id":"` + m.ID + `","quote":"韩潇和 xhan 是同一个人"}]},
		{"name":"xhan","quotes":[{"memory_id":"` + m.ID + `","quote":"韩潇和 xhan 是同一个人"}]},
		{"name":"常珍","quotes":[{"memory_id":"` + m2.ID + `","quote":"常珍是CJ的姐姐"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{{Content: script}}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1", "xhan")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if res.SelfSkipped != 2 || len(res.Candidates) != 1 || res.Candidates[0].Name != "常珍" {
		t.Fatalf("self/outdated handling wrong: %+v", res)
	}
	if !strings.Contains(fake.reqs[0].Messages[0].Content, "<self>韩潇、xhan</self>") {
		t.Errorf("self tag missing: %s", fake.reqs[0].Messages[0].Content)
	}
	input0 := fake.reqs[0].Messages[0].Content
	start, end := strings.Index(input0, "<self>"), strings.Index(input0, "</self>")
	if start < 0 || end <= start {
		t.Fatalf("self tag missing/malformed: %s", input0)
	}
	if strings.Contains(input0[start:end], "常珍") {
		t.Errorf("outdated profile 称呼 leaked into self tag: %s", input0[start:end])
	}
	if !strings.Contains(fake.reqs[0].SystemPrompt, "记账归属人里的本人简称") {
		t.Errorf("self prompt rule missing")
	}
}

func TestDiscoverMergeAndCoalesceEdgeCases(t *testing.T) {
	// P1：候选 p 因别名等于组主名命中合并时，p.name 必须补进组别名，否则后续 chunk 出现 p.name 会另起一组。
	g := &discoverGroup{name: "任恒飞", nrm: "任恒飞", aliases: []string{}, aliasNrm: map[string]bool{},
		evidence: map[string]DiscoverEvidence{"m1": {MemoryID: "m1"}}}
	p := discoverParsed{name: "恒飞哥", nrm: "恒飞哥", aliases: []string{"任恒飞"}, aliasNrm: map[string]bool{"任恒飞": true},
		evidence: map[string]DiscoverEvidence{"m2": {MemoryID: "m2"}}}
	if !g.matches(p) {
		t.Fatal("alias match should hit group")
	}
	g.merge(p)
	if !g.aliasNrm["恒飞哥"] || len(g.aliases) != 1 || g.aliases[0] != "恒飞哥" || len(g.evidence) != 2 {
		t.Fatalf("merge must keep p.name as alias: aliases=%v aliasNrm=%v ev=%d", g.aliases, g.aliasNrm, len(g.evidence))
	}

	// coalesce 链式重叠：A↔B、B↔C 循环并尽，证据多者为主名；不因索引失效 panic。
	mkg := func(name string, aliases []string, evIDs ...string) *discoverGroup {
		x := &discoverGroup{name: name, nrm: service.NormalizePersonText(name), aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{}}
		for _, a := range aliases {
			x.aliases = append(x.aliases, a)
			x.aliasNrm[service.NormalizePersonText(a)] = true
		}
		for _, id := range evIDs {
			x.evidence[id] = DiscoverEvidence{MemoryID: id}
		}
		return x
	}
	ga := mkg("甲", []string{"乙"}, "1")
	gb := mkg("乙", []string{"丙"}, "2", "3", "4")
	gc := mkg("丙", nil, "5", "6")
	merged := coalesceDiscoverGroups([]*discoverGroup{ga, gb, gc})
	if len(merged) != 1 {
		t.Fatalf("chained overlap should merge to 1: %d", len(merged))
	}
	if merged[0].name != "乙" || len(merged[0].evidence) != 6 || !merged[0].aliasNrm["甲"] || !merged[0].aliasNrm["丙"] {
		t.Errorf("coalesce result wrong: %+v", merged[0])
	}

	// 别名上限不静默丢名：记 note。
	gd := &discoverGroup{name: "主名", nrm: "主名", aliases: make([]string, discoverAliasMax), aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{"1": {}}}
	for i := range gd.aliases {
		gd.aliases[i] = fmt.Sprintf("别名%d", i)
		gd.aliasNrm[service.NormalizePersonText(gd.aliases[i])] = true
	}
	gd.merge(discoverParsed{name: "额外名", nrm: "额外名", evidence: map[string]DiscoverEvidence{"2": {}}})
	if len(gd.notes) == 0 || gd.aliasNrm["额外名"] {
		t.Errorf("alias cap must note and not add: notes=%v aliasNrm=%v", gd.notes, gd.aliasNrm)
	}
}

func TestPersonBuildDiscover_EvidenceCapConflictAndExistingAlias(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{Name: "张三", Aliases: `["三哥"]`})
	d := env.now.Add(-100 * time.Hour)
	var aliasQuotes []string
	var lastID string
	for i := 0; i < discoverEvidenceMax+1; i++ {
		m := env.seedMemory(model.UserMemory{
			MemoryKey: fmt.Sprintf("k%d", i), ContentHash: fmt.Sprintf("h%d", i),
			CreatedAt:   d.Add(time.Duration(i) * time.Hour),
			MemoryValue: fmt.Sprintf("珍姐第%d次来吃饭。", i),
		})
		aliasQuotes = append(aliasQuotes, fmt.Sprintf(`{"memory_id":"%s","quote":"珍姐第%d次来吃饭"}`, m.ID, i))
	}
	lastMem := env.seedMemory(model.UserMemory{
		MemoryKey: "kLast", ContentHash: "hLast", CreatedAt: d.Add(200 * time.Hour),
		MemoryValue: "常珍最后一条独立证据。",
	})
	lastID = lastMem.ID
	_ = lastID
	aliasOnlyMem := env.seedMemory(model.UserMemory{
		MemoryKey: "kAliasOnly", ContentHash: "hAliasOnly", CreatedAt: d.Add(201 * time.Hour),
		MemoryValue: "阿三（三哥）来了。",
	})
	conf1 := env.seedMemory(model.UserMemory{
		MemoryKey: "kC1", ContentHash: "hC1", CreatedAt: d.Add(202 * time.Hour),
		MemoryValue: "任幸是外甥女。",
	})
	conf2 := env.seedMemory(model.UserMemory{
		MemoryKey: "kC2", ContentHash: "hC2", CreatedAt: d.Add(203 * time.Hour),
		MemoryValue: "任星是外甥女。",
	})
	quotes := strings.Join(aliasQuotes, ",")
	script := `{"candidates":[
		{"name":"常珍","aliases":["珍姐"],"relation":"CJ的姐姐","quotes":[` + quotes + `,{"memory_id":"` + lastMem.ID + `","quote":"常珍最后一条独立证据"}]},
		{"name":"阿三","aliases":["三哥"],"quotes":[{"memory_id":"` + aliasOnlyMem.ID + `","quote":"阿三（三哥）来了"}]},
		{"name":"任幸","relation":"外甥女","quotes":[{"memory_id":"` + conf1.ID + `","quote":"任幸是外甥女"}]},
		{"name":"任星","relation":"外甥女","quotes":[{"memory_id":"` + conf2.ID + `","quote":"任星是外甥女"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":false,"canonical":"","reason":"两人是不同人"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 2 {
		t.Errorf("LLM calls = %d, want 2", fake.calls)
	}
	if res.ExistingSkipped != 1 {
		t.Errorf("candidate matching existing alias must be skipped: existing_skipped=%d", res.ExistingSkipped)
	}
	byName := map[string]DiscoverCandidate{}
	for _, c := range res.Candidates {
		byName[c.Name] = c
	}
	if _, ok := byName["阿三"]; ok {
		t.Errorf("阿三 must be skipped via existing alias 三哥")
	}
	chang := byName["常珍"]
	if chang.MentionRows != discoverEvidenceMax+2 || len(chang.Evidence) != discoverEvidenceMax {
		t.Fatalf("evidence cap wrong: rows=%d shown=%d", chang.MentionRows, len(chang.Evidence))
	}
	hasNameEv := false
	for _, ev := range chang.Evidence {
		if strings.Contains(ev.Quote, "常珍") {
			hasNameEv = true
		}
	}
	if !hasNameEv {
		t.Errorf("name-containing evidence must survive cap: %+v", chang.Evidence)
	}
	foundCapNote := false
	for _, n := range chang.Notes {
		if strings.Contains(n, "证据仅展示 12 条（共 14 条）") {
			foundCapNote = true
		}
	}
	if !foundCapNote {
		t.Errorf("missing cap note: %v", chang.Notes)
	}
	xing, star := byName["任幸"], byName["任星"]
	if xing.Class != "weak" || star.Class != "weak" || len(xing.Conflicts) != 0 || len(star.Conflicts) != 0 {
		t.Errorf("LLM not-same similar names should be retained without conflicts: %+v / %+v", xing, star)
	}
	if res.ConflictCount != 0 || res.StrongCount != 1 || res.WeakCount != 2 {
		t.Errorf("counts wrong: strong=%d conflict=%d weak=%d", res.StrongCount, res.ConflictCount, res.WeakCount)
	}
}

func TestDiscoverEphemeralExcludedAndCaseInsensitiveQuote(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("cEph", true)
	env.seedConversation("cReg", false)
	ephID, regID := "cEph", "cReg"
	ephMem := env.seedMemory(model.UserMemory{
		MemoryKey: "kE", ContentHash: "hE", SourceConvID: &ephID, CreatedAt: env.now,
		MemoryValue: "无痕里提到秘密人物甲。",
	})
	regMem := env.seedMemory(model.UserMemory{
		MemoryKey: "kR", ContentHash: "hR", SourceConvID: &regID, CreatedAt: env.now,
		MemoryValue: "and CJ 一起吃饭。",
	})
	script := `{"candidates":[
		{"name":"秘密人物甲","quotes":[{"memory_id":"` + ephMem.ID + `","quote":"无痕里提到秘密人物甲"}]},
		{"name":"cj","quotes":[{"memory_id":"` + regMem.ID + `","quote":"CJ 一起吃饭"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{{Content: script}}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if res.MemoriesScanned != 1 {
		t.Fatalf("ephemeral memory must be excluded: scanned=%d", res.MemoriesScanned)
	}
	if strings.Contains(fake.reqs[0].Messages[0].Content, "无痕里提到秘密人物甲") {
		t.Errorf("ephemeral memory leaked into prompt")
	}
	if len(res.Candidates) != 1 || res.Candidates[0].Name != "cj" {
		t.Fatalf("expected cj candidate using case-insensitive name check, got %+v", res.Candidates)
	}
	if res.InvalidQuotes != 1 {
		t.Errorf("expected only ephemeral candidate quote rejected: invalid=%d", res.InvalidQuotes)
	}
	// 短 ASCII 名字不应匹配长单词内部（an in and）。
	chunk := map[string]model.UserMemory{"m": {ID: "m", MemoryValue: "and then"}}
	r := &DiscoverResult{}
	if _, ok := validateDiscoverRaw(discoverRawCandidate{
		Name: "an", Quotes: []discoverRawQuote{{MemoryID: "m", Quote: "and then"}},
	}, chunk, nil, r); ok {
		t.Errorf("short ASCII name must not match inside longer word")
	}
}

func TestPersonBuildDiscover_FoldsExistingAndNickname(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{Name: "CJ", Aliases: `["常姣"]`})
	env.seedPerson(model.Person{Name: "常勇", Aliases: `["常勇老弟"]`, Summary: "常勇是常珍的弟弟，常来用户家帮忙。"})
	d := env.now.Add(-3 * time.Hour)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", CreatedAt: d, MemoryValue: "老cj 找用户帮忙做图。"})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", CreatedAt: d.Add(time.Hour), MemoryValue: "常珍和女儿任星、常龙老弟一起到用户家。"})
	m3 := env.seedMemory(model.UserMemory{MemoryKey: "k3", ContentHash: "h3", CreatedAt: d.Add(2 * time.Hour), MemoryValue: "珍姐（常珍）是CJ的姐姐。"})
	m4 := env.seedMemory(model.UserMemory{MemoryKey: "k4", ContentHash: "h4", CreatedAt: d.Add(3 * time.Hour), MemoryValue: "任幸是CJ姐姐的女儿。"})
	m5 := env.seedMemory(model.UserMemory{MemoryKey: "k5", ContentHash: "h5", CreatedAt: d.Add(4 * time.Hour), MemoryValue: "四岁的外甥女小任幸。"})
	script := `{"candidates":[
		{"name":"老cj","relation":"同事","quotes":[{"memory_id":"` + m1.ID + `","quote":"老cj 找用户帮忙做图"}]},
		{"name":"常龙","aliases":["常龙老弟"],"quotes":[{"memory_id":"` + m2.ID + `","quote":"常龙老弟一起到用户家"}]},
		{"name":"常珍","aliases":["珍姐"],"relation":"CJ的姐姐","quotes":[
			{"memory_id":"` + m2.ID + `","quote":"常珍和女儿任星"},
			{"memory_id":"` + m3.ID + `","quote":"珍姐（常珍）是CJ的姐姐"}
		]},
		{"name":"任幸","relation":"外甥女","quotes":[{"memory_id":"` + m4.ID + `","quote":"任幸是CJ姐姐的女儿"}]},
		{"name":"小任幸","relation":"外甥女","quotes":[{"memory_id":"` + m5.ID + `","quote":"四岁的外甥女小任幸"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":false,"canonical":"","reason":"常珍与常姣不同人"}`},
		{Content: `{"same":false,"canonical":"","reason":"常珍与常勇不同人"}`},
		{Content: `{"same":false,"canonical":"","reason":"常龙与常姣不同人"}`},
		{Content: `{"same":true,"canonical":"常勇","reason":"常勇老弟的同音错字"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 5 {
		t.Fatalf("expected discover + 4 existing adjudications: calls=%d", fake.calls)
	}
	adjPrompt := fake.reqs[4].Messages[0].Content
	if !strings.Contains(adjPrompt, "summary: 常勇是常珍的弟弟") || !strings.Contains(adjPrompt, "常龙老弟") ||
		!strings.Contains(adjPrompt, "identity_signals:") {
		t.Errorf("existing adjudication input missing summary/evidence/signals: %s", adjPrompt)
	}
	foundChangzhenNote := false
	for _, c := range res.Candidates {
		if c.Name == "常珍" {
			for _, n := range c.Notes {
				if strings.Contains(n, "LLM 判定不同人") {
					foundChangzhenNote = true
				}
			}
		}
	}
	if !foundChangzhenNote {
		t.Errorf("常珍 should keep not-same notes for similar existing cards: %+v", res.Candidates)
	}
	if res.ExistingSkipped != 2 || len(res.FoldedExisting) != 2 {
		t.Fatalf("folded existing wrong: skipped=%d folded=%+v", res.ExistingSkipped, res.FoldedExisting)
	}
	foldByFrom := map[string]DiscoverFolded{}
	for _, f := range res.FoldedExisting {
		foldByFrom[f.From] = f
	}
	if f := foldByFrom["老cj"]; f.To != "CJ" || f.Rule != "prefix_nickname" || len(f.Signals) != 1 || f.Signals[0] != service.PersonIdentityPrefixNickname || len(f.Evidence) == 0 {
		t.Errorf("老cj fold wrong: %+v", f)
	}
	if f := foldByFrom["常龙"]; f.To != "常勇" || f.Rule != "identity_llm" || f.Reason == "" || len(f.Evidence) == 0 ||
		!hasIdentitySignal(f.Signals, service.PersonIdentityEditSameLen) {
		t.Errorf("常龙 fold wrong: %+v", f)
	}
	if len(res.FoldedCandidates) != 1 || res.FoldedCandidates[0].From != "小任幸" || res.FoldedCandidates[0].To != "任幸" ||
		res.FoldedCandidates[0].Rule != "prefix_nickname" {
		t.Errorf("nickname fold wrong: %+v", res.FoldedCandidates)
	}
	byName := map[string]DiscoverCandidate{}
	for _, c := range res.Candidates {
		byName[c.Name] = c
	}
	if len(byName) != 2 {
		t.Fatalf("candidates = %+v, want 常珍 + 任幸", res.Candidates)
	}
	if c := byName["任幸"]; c.Class != "strong" || c.MentionRows != 2 || len(c.Aliases) != 1 || c.Aliases[0] != "小任幸" {
		t.Errorf("任幸 merged wrong: %+v", c)
	}
	if c := byName["常珍"]; c.Class != "strong" || c.MentionRows != 2 {
		t.Errorf("常珍 wrong: %+v", c)
	}
	if res.StrongCount != 2 || res.ConflictCount != 0 || res.WeakCount != 0 {
		t.Errorf("counts wrong: %+v", res)
	}
}

func TestDiscoverAdjudicationRetryAndBudget(t *testing.T) {
	env := newPersonTestEnv(t)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "任幸是外甥女。", CreatedAt: env.now})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", MemoryValue: "任星是外甥女。", CreatedAt: env.now})
	discoverResp := `{"candidates":[
		{"name":"任幸","quotes":[{"memory_id":"` + m1.ID + `","quote":"任幸是外甥女"}]},
		{"name":"任星","quotes":[{"memory_id":"` + m2.ID + `","quote":"任星是外甥女"}]}
	]}`
	// 裁决首试解析失败 -> 重试 1 次成功。
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: discoverResp},
		{Content: "not json"},
		{Content: `{"same":true,"canonical":"任星","reason":"同一人"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil || fake.calls != 3 || len(res.Candidates) != 1 || res.Candidates[0].Name != "任星" {
		t.Fatalf("adjudication retry/canonical B wrong: res=%+v err=%v calls=%d", res, err, fake.calls)
	}
	if !strings.Contains(fake.reqs[2].Messages[0].Content, "上次输出无法解析") {
		t.Errorf("adjudication retry hint missing")
	}
	if len(res.FoldedCandidates) != 1 || res.FoldedCandidates[0].From != "任幸" || res.FoldedCandidates[0].To != "任星" {
		t.Errorf("folded candidates wrong: %+v", res.FoldedCandidates)
	}

	// 裁决调用预算耗尽：不重试、传播 sentinel。
	fakeBudget := &personTestFakeLLM{script: []llm.Message{{Content: discoverResp}}, errs: map[int]error{1: ErrBudgetExhausted}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeBudget).Discover(context.Background(), "u1"); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("adjudication budget err = %v, want ErrBudgetExhausted", err)
	}
	if fakeBudget.calls != 2 {
		t.Errorf("adjudication budget call count = %d, want 2", fakeBudget.calls)
	}

	// 裁决两次失败：返回带上下文错误。
	fakeFail := &personTestFakeLLM{script: []llm.Message{{Content: discoverResp}, {Content: "bad1"}, {Content: "bad2"}}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeFail).Discover(context.Background(), "u1"); err == nil || !strings.Contains(err.Error(), "discover adjudicate") {
		t.Fatalf("adjudication double failure must error: %v", err)
	}
}

func TestPersonBuildDiscover_SimilarExistingNotSameRetainsCandidate(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{Name: "任恒远", Aliases: `["远哥"]`, Relation: "同学", Summary: "任恒远是用户大学同学。"})
	m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "任恒飞今天来家里吃饭。", CreatedAt: env.now})
	script := `{"candidates":[{"name":"任恒飞","relation":"同事","quotes":[{"memory_id":"` + m.ID + `","quote":"任恒飞今天来家里吃饭"}]}]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":false,"reason":"任恒飞是同事，任恒远是同学，不是同一人"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 2 {
		t.Fatalf("expected discover + existing adjudication: calls=%d", fake.calls)
	}
	if len(res.FoldedExisting) != 0 || res.ExistingSkipped != 0 {
		t.Fatalf("different person must not fold: folded=%+v skipped=%d", res.FoldedExisting, res.ExistingSkipped)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].Name != "任恒飞" {
		t.Fatalf("candidate must be retained: %+v", res.Candidates)
	}
	foundNote := false
	for _, n := range res.Candidates[0].Notes {
		if strings.Contains(n, "与已有卡「任恒远」名字相近，LLM 判定不同人") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Errorf("missing not-same note: %v", res.Candidates[0].Notes)
	}
}

func TestPersonBuildDiscover_PinyinExistingFoldAndSameSoundDifferent(t *testing.T) {
	t.Run("pinyin same folds existing", func(t *testing.T) {
		env := newPersonTestEnv(t)
		env.seedPerson(model.Person{ID: "pCZ", Name: "长征", Relation: "同事"})
		m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "常珍今天来家里吃饭。", CreatedAt: env.now})
		script := `{"candidates":[{"name":"常珍","relation":"同事","quotes":[{"memory_id":"` + m.ID + `","quote":"常珍今天来家里吃饭"}]}]}`
		fake := &personTestFakeLLM{script: []llm.Message{
			{Content: script},
			{Content: `{"same":true,"canonical":"长征","reason":"常珍是长征的同音错字"}`},
		}}
		res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if fake.calls != 2 || len(res.Candidates) != 0 || res.ExistingSkipped != 1 || len(res.FoldedExisting) != 1 {
			t.Fatalf("pinyin existing fold wrong: calls=%d res=%+v", fake.calls, res)
		}
		f := res.FoldedExisting[0]
		if f.From != "常珍" || f.To != "长征" || f.Rule != "identity_llm" ||
			!hasIdentitySignal(f.Signals, service.PersonIdentityPinyinSame) || len(f.Evidence) == 0 || f.Reason == "" {
			t.Errorf("folded existing wrong: %+v", f)
		}
		if !strings.Contains(fake.reqs[1].Messages[0].Content, "identity_signals: pinyin_same") {
			t.Errorf("adjudication input missing pinyin_same: %s", fake.reqs[1].Messages[0].Content)
		}
	})

	t.Run("same pinyin different person retained with note", func(t *testing.T) {
		env := newPersonTestEnv(t)
		env.seedPerson(model.Person{ID: "pZW2", Name: "张玮", Relation: "同事"})
		m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "张伟今天来家里吃饭。", CreatedAt: env.now})
		script := `{"candidates":[{"name":"张伟","relation":"同学","quotes":[{"memory_id":"` + m.ID + `","quote":"张伟今天来家里吃饭"}]}]}`
		fake := &personTestFakeLLM{script: []llm.Message{
			{Content: script},
			{Content: `{"same":false,"canonical":"","reason":"张伟是同学，张玮是同事，不是同一人"}`},
		}}
		res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if fake.calls != 2 || len(res.FoldedExisting) != 0 || res.ExistingSkipped != 0 || len(res.Candidates) != 1 {
			t.Fatalf("same pinyin different must retain candidate: calls=%d res=%+v", fake.calls, res)
		}
		notes := strings.Join(res.Candidates[0].Notes, "|")
		if !strings.Contains(notes, "与已有卡「张玮」名字相近，LLM 判定不同人") {
			t.Errorf("missing not-same note: %v", res.Candidates[0].Notes)
		}
		if !strings.Contains(fake.reqs[1].Messages[0].Content, "pinyin_same") {
			t.Errorf("adjudication input missing pinyin signals: %s", fake.reqs[1].Messages[0].Content)
		}
	})
}

func TestPersonBuildDiscover_MultiCardAmbiguousNoFold(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "pRenA", Name: "任幸", Relation: "同事"})
	env.seedPerson(model.Person{ID: "pRenB", Name: "任幸", Relation: "同学"})
	m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "小任幸今天来家里吃饭。", CreatedAt: env.now})
	script := `{"candidates":[{"name":"小任幸","relation":"外甥女","quotes":[{"memory_id":"` + m.ID + `","quote":"小任幸今天来家里吃饭"}]}]}`
	fake := &personTestFakeLLM{script: []llm.Message{{Content: script}}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("ambiguous multi-card must not call adjudication LLM: calls=%d", fake.calls)
	}
	if len(res.FoldedExisting) != 0 || res.ExistingSkipped != 0 || len(res.Candidates) != 1 || res.Candidates[0].Name != "小任幸" {
		t.Fatalf("ambiguous multi-card must keep candidate unfurled: %+v", res)
	}
	if notes := strings.Join(res.Candidates[0].Notes, "|"); !strings.Contains(notes, "与多张已有卡名字相同或昵称相近，未自动折叠") {
		t.Errorf("missing ambiguous note: %v", res.Candidates[0].Notes)
	}
}

func TestPersonBuildDiscover_FoldedAliasesDropASR(t *testing.T) {
	env := newPersonTestEnv(t)
	d := env.now.Add(-time.Hour)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", CreatedAt: d, MemoryValue: "任幸是外甥女。"})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", CreatedAt: d.Add(time.Hour), MemoryValue: "任星也是外甥女。"})
	m3 := env.seedMemory(model.UserMemory{MemoryKey: "k3", ContentHash: "h3", CreatedAt: d.Add(2 * time.Hour), MemoryValue: "小任星是任星的昵称。"})
	script := `{"candidates":[
		{"name":"任幸","relation":"外甥女","quotes":[{"memory_id":"` + m1.ID + `","quote":"任幸是外甥女"}]},
		{"name":"任星","aliases":["小任星"],"relation":"外甥女","quotes":[
			{"memory_id":"` + m2.ID + `","quote":"任星也是外甥女"},
			{"memory_id":"` + m3.ID + `","quote":"小任星是任星的昵称"}
		]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":true,"canonical":"任幸","reason":"同一人错字"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].Name != "任幸" {
		t.Fatalf("folded candidate missing: %+v", res.Candidates)
	}
	aliases := res.Candidates[0].Aliases
	for _, al := range aliases {
		if al == "任星" || al == "小任星" {
			t.Errorf("ASR variant/derived alias leaked into merged aliases: %v", aliases)
		}
	}
	if len(res.FoldedCandidates) != 1 || res.FoldedCandidates[0].From != "任星" || res.FoldedCandidates[0].To != "任幸" ||
		res.FoldedCandidates[0].Rule != "identity_llm" || len(res.FoldedCandidates[0].Signals) == 0 || res.FoldedCandidates[0].Evidence == nil {
		t.Errorf("folded candidate wrong: %+v", res.FoldedCandidates)
	}
}

func TestPersonBuildDiscover_ShortNicknameNotDeterministic(t *testing.T) {
	env := newPersonTestEnv(t)
	d := env.now.Add(-time.Hour)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", CreatedAt: d, MemoryValue: "小伟今天来玩。"})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", CreatedAt: d.Add(time.Hour), MemoryValue: "王伟今天来玩。"})
	script := `{"candidates":[
		{"name":"小伟","quotes":[{"memory_id":"` + m1.ID + `","quote":"小伟今天来玩"}]},
		{"name":"王伟","quotes":[{"memory_id":"` + m2.ID + `","quote":"王伟今天来玩"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":false,"canonical":"","reason":"小伟和王伟是不同人"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != 2 {
		t.Fatalf("short nickname must go LLM adjudication (not deterministic): calls=%d", fake.calls)
	}
	if len(res.Candidates) != 2 || res.FoldedCandidates != nil {
		t.Fatalf("short nickname different must keep both: %+v", res)
	}
	if !strings.Contains(fake.reqs[1].Messages[0].Content, "short_nickname") {
		t.Errorf("adjudication input missing short_nickname: %s", fake.reqs[1].Messages[0].Content)
	}
	if res.ConflictCount != 0 {
		t.Errorf("not-same pair should not mark conflicts: %+v", res)
	}
}

func TestPersonBuildDiscover_AdjudicationCapPrioritizesStrongSignals(t *testing.T) {
	env := newPersonTestEnv(t)
	wChars := []string{"伟", "文", "婉", "武", "旺", "维", "微", "卫", "蔚", "雯"}
	mChars := []string{"明", "敏", "民", "梅", "梦", "苗", "美", "满", "曼", "蒙", "墨"}
	seeded := 0
	for _, w := range wChars {
		for _, m := range mChars {
			name := "张" + w + m
			if name == "张伟明" || name == "张薇敏" {
				continue
			}
			env.seedPerson(model.Person{Name: name})
			seeded++
		}
	}
	// 额外保证至少一个强 pinyin_same 既有卡（张薇敏 vs 张伟明）。
	env.seedPerson(model.Person{ID: "pStrong", Name: "张薇敏", Relation: "同学"})
	seeded++
	if seeded <= discoverIdentityMaxPairs {
		t.Fatalf("test setup needs > cap pairs, got %d", seeded)
	}
	m := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "张伟明今天来家里吃饭。", CreatedAt: env.now})
	script := `{"candidates":[{"name":"张伟明","relation":"同事","quotes":[{"memory_id":"` + m.ID + `","quote":"张伟明今天来家里吃饭"}]}]}`
	resp := make([]llm.Message, 0, discoverIdentityMaxPairs+1)
	resp = append(resp, llm.Message{Content: script})
	for i := 0; i < discoverIdentityMaxPairs; i++ {
		resp = append(resp, llm.Message{Content: `{"same":false,"canonical":"","reason":"不同人"}`})
	}
	fake := &personTestFakeLLM{script: resp}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if fake.calls != discoverIdentityMaxPairs+1 {
		t.Fatalf("cap calls = %d, want %d", fake.calls, discoverIdentityMaxPairs+1)
	}
	if res.AdjudicationSkipped != seeded-discoverIdentityMaxPairs {
		t.Errorf("AdjudicationSkipped = %d, want %d", res.AdjudicationSkipped, seeded-discoverIdentityMaxPairs)
	}
	if len(res.Candidates) != 1 {
		t.Fatalf("candidate missing: %+v", res.Candidates)
	}
	if notes := strings.Join(res.Candidates[0].Notes, "|"); !strings.Contains(notes, "疑似同人裁决达到上限，仍有近似名字未比较") {
		t.Errorf("missing cap note: %v", res.Candidates[0].Notes)
	}
	strongSeen := false
	for _, req := range fake.reqs[1:] {
		if strings.Contains(req.Messages[0].Content, "张薇敏") {
			strongSeen = true
			if !strings.Contains(req.Messages[0].Content, "pinyin_same") {
				t.Errorf("strong pair request missing pinyin_same: %s", req.Messages[0].Content)
			}
		}
	}
	if !strongSeen {
		t.Fatal("strong pinyin_same pair was squeezed out by cap (weak signals must not precede strong)")
	}
}

func TestPersonBuildDiscover_ChainFoldRewritesFoldedCandidateTo(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "pC", Name: "张威民", Relation: "同学"})
	d := env.now.Add(-time.Hour)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", CreatedAt: d, MemoryValue: "张伟明今天来吃饭。"})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", CreatedAt: d.Add(time.Hour), MemoryValue: "张伟敏也是同学。"})
	script := `{"candidates":[
		{"name":"张伟明","relation":"同学","quotes":[{"memory_id":"` + m1.ID + `","quote":"张伟明今天来吃饭"}]},
		{"name":"张伟敏","relation":"同学","quotes":[{"memory_id":"` + m2.ID + `","quote":"张伟敏也是同学"}]}
	]}`
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: script},
		{Content: `{"same":true,"canonical":"张伟明","reason":"同一人误记"}`},
		{Content: `{"same":true,"canonical":"张威民","reason":"同一人误记"}`},
	}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(res.FoldedCandidates) != 1 || res.FoldedCandidates[0].From != "张伟敏" || res.FoldedCandidates[0].To != "张威民" {
		t.Fatalf("chain folded candidate To must rewrite to existing card name: %+v", res.FoldedCandidates)
	}
	if len(res.FoldedExisting) != 1 || res.FoldedExisting[0].From != "张伟明" || res.FoldedExisting[0].To != "张威民" {
		t.Fatalf("folded existing wrong: %+v", res.FoldedExisting)
	}
	if len(res.Candidates) != 0 {
		t.Fatalf("chain fully folded should leave no candidates: %+v", res.Candidates)
	}
}

func TestPersonBuildDiscover_IsCoreParsedAndMerged(t *testing.T) {
	env := newPersonTestEnv(t)
	m1 := env.seedMemory(model.UserMemory{
		MemoryKey: "k1", ContentHash: "h1", CreatedAt: env.now,
		MemoryValue: "常珍是CJ的姐姐，和用户是一家人。",
	})
	script := `{"candidates":[{"name":"常珍","aliases":["珍姐"],"relation":"CJ的姐姐","is_core":true,"quotes":[{"memory_id":"` + m1.ID + `","quote":"常珍是CJ的姐姐"}]}]}`
	fake := &personTestFakeLLM{script: []llm.Message{{Content: script}}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).Discover(context.Background(), "u1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(res.Candidates) != 1 || !res.Candidates[0].IsCore {
		t.Fatalf("is_core not parsed into candidate: %+v", res.Candidates)
	}
	if !strings.Contains(fake.reqs[0].SystemPrompt, "is_core") || !strings.Contains(fake.reqs[0].SystemPrompt, "配偶/恋人/父母/子女/兄弟姐妹") {
		t.Errorf("discover prompt missing is_core rule: %s", fake.reqs[0].SystemPrompt)
	}

	// 合并时 is_core 取 OR。
	dst := &discoverGroup{name: "甲", nrm: "甲", aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{}, isCore: false}
	src := &discoverGroup{name: "甲", nrm: "甲", aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{}, isCore: true}
	mergeDiscoverGroup(dst, src)
	if !dst.isCore {
		t.Error("mergeDiscoverGroup must OR is_core")
	}
	dst2 := &discoverGroup{name: "乙", nrm: "乙", aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{}}
	dst2.merge(discoverParsed{name: "乙", nrm: "乙", isCore: true})
	if !dst2.isCore {
		t.Error("discoverGroup.merge must OR is_core")
	}
}
