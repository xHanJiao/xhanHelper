package promptbuilder

import (
	"context"
	"strings"
	"testing"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestPersonRuleProvider(t *testing.T) {
	p := &personRuleProvider{}
	if p.Name() != "person_rule" {
		t.Fatalf("Name()=%q want person_rule", p.Name())
	}
	if p.SectionTitle() != "人物信息" {
		t.Fatalf("SectionTitle()=%q want 人物信息", p.SectionTitle())
	}
	if got := p.Render(context.Background()); got != personRule {
		t.Fatalf("Render 应返回 personRule 常量原样")
	}
	if strings.TrimSpace(personRule) == "" {
		t.Fatal("personRule 不能为空")
	}
}

func TestPersonRule_KeyConstraints(t *testing.T) {
	required := []string{
		// 先查再答 + 不得直接断言没记过
		"回答前",
		"先用 person 工具查",
		"search/get/facts",
		"event.search(keyword=...)",
		"查不到再说不知道",
		"没检索过不得断言",
		"「没记过」「不认识」「不是你记的」",
		// 歧义处理
		"ambiguous_via=",
		"结合当前消息限定词（如「公司的」「我弟」）与最近对话上下文判断是谁",
		"判不了就反问或调 person.get 查详情",
		"不要硬选",
		// record_person / record_memory 触发边界
		"第三人称的稳定人物信息（关系/别名/称谓/稳定属性）→ 调 record_person",
		"用户自己的长期信息 → record_memory",
		"只是路过提到的人名不记",
		"用户明确说「这个别记/别写进记忆/忘掉某人」时，不要调用 record_person / record_memory",
		`record_person(name=..., note="用户要求忘掉")`,
		// 来源口径：core_relations / people / resource_zone
		"<core_relations>",
		"常驻核心关系行",
		"要细节用 person.get(id)，不用额外按关系词搜索",
		"<people>",
		"此前压缩保留的旧快照（不带 facts）",
		"<resource_zone>",
		"`- p:`",
		"摘要 + 最近 facts",
		"冲突或需要细节以当轮行 / person.get 为准",
	}
	for _, want := range required {
		if !strings.Contains(personRule, want) {
			t.Errorf("personRule 缺少关键约束 %q", want)
		}
	}

	// 不含「按关系词自动 person.search」规则（关系常驻行只用于直接 person.get）。
	bannedRelationWords := []string{"老婆", "老公", "爸妈", "父母", "妻子", "丈夫", "父亲", "母亲", "儿子", "女儿", "家人"}
	for _, bad := range bannedRelationWords {
		if strings.Contains(personRule, bad) {
			t.Errorf("personRule 不应包含按关系词触发的规则/示例 %q", bad)
		}
	}
	if strings.Contains(personRule, "person.search") {
		t.Error("personRule 不应写按关系词 person.search 的规则（细节直接 person.get）")
	}
}

func TestPersonRule_NotInCorePrinciplesAndOldWordingRemoved(t *testing.T) {
	if strings.Contains(corePrinciples, personRule) {
		t.Fatal("personRule 不得写进 corePrinciples（人格准则）")
	}
	coreBanned := []string{
		"ambiguous_via",
		"没检索过不得断言",
		"person.search",
		"person.get",
		"<core_relations>",
		"<people>",
		"- p:",
		"record_person(name=...",
		"不用额外按关系词搜索",
	}
	for _, bad := range coreBanned {
		if strings.Contains(corePrinciples, bad) {
			t.Errorf("corePrinciples 混入了工具规则片段 %q", bad)
		}
	}

	// 准则 4 / MemoryDefinition 仍保留指向 record_person 的边界，但旧「人物关系/重要关系」文案已移除。
	for name, text := range map[string]string{
		"corePrinciples":   corePrinciples,
		"MemoryDefinition": MemoryDefinition,
	} {
		for _, old := range []string{"人物关系", "重要关系"} {
			if strings.Contains(text, old) {
				t.Errorf("%s 仍含旧文案 %q", name, old)
			}
		}
		if !strings.Contains(text, "record_person") {
			t.Errorf("%s 应指引他人人物信息走 record_person", name)
		}
	}
	if !strings.Contains(corePrinciples, "关于他人的人物信息（关系/别名/称谓/稳定属性）走 record_person") {
		t.Error("corePrinciples 准则 4 应保留他人人物信息 → record_person 的触发边界")
	}
	if !strings.Contains(MemoryDefinition, "走 record_person 记人物卡") {
		t.Error("MemoryDefinition 应说明他人人物信息不写记忆、走 record_person")
	}
}

func TestPersonRule_BuildInjectionOrderAndBytes(t *testing.T) {
	ctx := context.Background()
	reg := tool.NewRegistry()
	b := NewPromptBuilder("base-role", reg, nil, true)

	var names []string
	for _, sp := range b.toolRules {
		names = append(names, sp.Name())
	}
	if got := strings.Join(names, ","); got != "subagent_priority,event_overview,person_rule,user_context_trigger" {
		t.Fatalf("toolRules 注入点/顺序不对: %s", got)
	}

	work, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(work.Prompt, "## 人物信息") || !strings.Contains(work.Prompt, personRule) {
		t.Fatalf("system prompt 缺少 personRule 章节:\n%s", work.Prompt)
	}
	toolIdx := strings.Index(work.Prompt, "## 工具使用")
	eventIdx := strings.Index(work.Prompt, "## 事件全貌")
	personIdx := strings.Index(work.Prompt, "## 人物信息")
	userCtxIdx := strings.Index(work.Prompt, "## 用户信息深挖")
	if toolIdx < 0 || eventIdx < 0 || personIdx < 0 || userCtxIdx < 0 {
		t.Fatalf("章节缺失: tool=%d event=%d person=%d userctx=%d", toolIdx, eventIdx, personIdx, userCtxIdx)
	}
	if personIdx < toolIdx || personIdx < eventIdx || personIdx > userCtxIdx {
		t.Fatalf("personRule 应紧跟工具目录/事件全貌之后、用户信息深挖之前: tool=%d event=%d person=%d userctx=%d",
			toolIdx, eventIdx, personIdx, userCtxIdx)
	}

	// 行为准则段内不得出现人物工具规则。
	principlesStart := strings.Index(work.Prompt, "## 行为准则")
	roleStart := strings.Index(work.Prompt, "## 角色定义")
	if principlesStart < 0 || roleStart <= principlesStart {
		t.Fatalf("行为准则/角色定义章节顺序异常: %d %d", principlesStart, roleStart)
	}
	principlesSection := work.Prompt[principlesStart:roleStart]
	for _, bad := range []string{"ambiguous_via", "## 人物信息", "person.get"} {
		if strings.Contains(principlesSection, bad) {
			t.Errorf("行为准则段不应包含 %q", bad)
		}
	}

	// plan/work 共用同一份字节（含 personRule）。
	plan, err := b.Build(ctx, BuildOptions{Mode: model.ConvModePlan})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Prompt != work.Prompt {
		t.Fatalf("plan/work system prompt 不一致（含 personRule 注入点）: len %d vs %d", len(plan.Prompt), len(work.Prompt))
	}

	// 同输入重复构建字节稳定。
	again, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if again.Prompt != work.Prompt {
		t.Fatal("同输入重复 Build 字节不稳定")
	}

	// 关闭 user_context 开关时 personRule 仍在、仅去掉该触发规则。
	off := NewPromptBuilder("base-role", reg, nil, false)
	offWork, err := off.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(offWork.Prompt, "## 人物信息") || !strings.Contains(offWork.Prompt, personRule) {
		t.Fatal("关闭 user_context 开关后 personRule 仍应注入")
	}
	if strings.Contains(offWork.Prompt, "## 用户信息深挖") {
		t.Fatal("关闭 user_context 开关后不应注入用户信息深挖")
	}
	offPlan, err := off.Build(ctx, BuildOptions{Mode: model.ConvModePlan})
	if err != nil {
		t.Fatal(err)
	}
	if offPlan.Prompt != offWork.Prompt {
		t.Fatal("off plan/work 字节应一致")
	}

	// AgentPrompt 覆盖角色定义、BriefAnswer 追加长度约束时，personRule 仍在且 plan/work 仍一致。
	custom, err := b.Build(ctx, BuildOptions{Mode: model.ConvModePlan, AgentPrompt: "custom-agent-role", BriefAnswer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(custom.Prompt, "> custom-agent-role") {
		t.Fatal("AgentPrompt 未覆盖角色定义")
	}
	if !strings.Contains(custom.Prompt, "## 回答长度") {
		t.Fatal("BriefAnswer 未注入长度约束")
	}
	if !strings.Contains(custom.Prompt, "## 人物信息") || !strings.Contains(custom.Prompt, personRule) {
		t.Fatal("自定义角色/精简回答轮仍应包含 personRule")
	}
	customWork, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork, AgentPrompt: "custom-agent-role", BriefAnswer: true})
	if err != nil {
		t.Fatal(err)
	}
	if customWork.Prompt != custom.Prompt {
		t.Fatal("角色覆盖/brief_answer 轮 plan/work 仍须字节一致")
	}
}

func TestPersonRule_CoreRelationsResourceAndNoCoreBytes(t *testing.T) {
	ctx := context.Background()

	// 无核心关系：RenderSystemResources 输出与旧版逐字节一致，不含 <core_relations>。
	snapNoCore := &ctxresource.Snapshot{
		V:       ctxresource.SchemaVersion,
		Profile: []ctxresource.ProfileEntry{{Key: "称呼", Text: "小明"}},
	}
	const oldRendering = "<profile>\n称呼: 小明\n</profile>"
	if got := ctxresource.RenderSystemResources(snapNoCore); got != oldRendering {
		t.Fatalf("无核心关系渲染应保持旧格式:\n got: %q\nwant: %q", got, oldRendering)
	}

	staticBuilder := NewPromptBuilder("base-role", tool.NewRegistry(), nil, false)
	staticRes, err := staticBuilder.Build(ctx, BuildOptions{UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	noCoreBuilder := NewPromptBuilder("base-role", tool.NewRegistry(), nil, false)
	noCoreBuilder.SetResourceProvider(&fakeResourceProvider{defaultSnap: snapNoCore})
	noCoreRes, err := noCoreBuilder.Build(ctx, BuildOptions{UserID: "u1", ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(noCoreRes.Prompt, "<core_relations>\n") || strings.Contains(noCoreRes.Prompt, "p:p_cj") {
		t.Fatalf("无核心关系时 system prompt 不应渲染核心关系块:\n%s", noCoreRes.Prompt)
	}
	// 资源前缀只追加旧格式的 <profile> 块，不多插空字节。
	wantNoCore := staticRes.Prompt + "\n" + oldRendering + "\n"
	if noCoreRes.Prompt != wantNoCore {
		t.Fatalf("无核心关系资源前缀字节不一致:\n--- got ---\n%q\n--- want ---\n%q", noCoreRes.Prompt, wantNoCore)
	}

	// 有核心关系：在 </profile> 后、<events> 前渲染常驻行，不带 summary/facts。
	snapCore := &ctxresource.Snapshot{
		V:       ctxresource.SchemaVersion,
		Profile: []ctxresource.ProfileEntry{{Key: "称呼", Text: "小明"}},
		CoreRelations: []ctxresource.CoreRelation{
			{ID: "p_cj", Name: "CJ", Circle: "伴侣", Relation: "用户的妻子"},
		},
		Events: []ctxresource.Event{
			{EventID: "e1", Title: "生活", Summary: "现状", Mode: "summary"},
		},
	}
	coreBuilder := NewPromptBuilder("base-role", tool.NewRegistry(), nil, false)
	coreBuilder.SetResourceProvider(&fakeResourceProvider{defaultSnap: snapCore})
	coreRes, err := coreBuilder.Build(ctx, BuildOptions{UserID: "u1", ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	const coreBlock = "<core_relations>\np:p_cj CJ[伴侣] 用户的妻子\n</core_relations>"
	profileEnd := strings.Index(coreRes.Prompt, "</profile>")
	eventsIdx := strings.Index(coreRes.Prompt, "<events>")
	if profileEnd < 0 || eventsIdx < 0 {
		t.Fatalf("资源块缺失: profileEnd=%d events=%d", profileEnd, eventsIdx)
	}
	coreIdxRel := strings.Index(coreRes.Prompt[profileEnd:], coreBlock)
	if coreIdxRel < 0 {
		t.Fatalf("system prompt 缺少核心关系常驻块 %q:\n%s", coreBlock, coreRes.Prompt)
	}
	coreIdx := profileEnd + coreIdxRel
	if !(profileEnd < coreIdx && coreIdx < eventsIdx) {
		t.Fatalf("核心关系块位置应在 </profile> 后、<events> 前: profile=%d core=%d events=%d", profileEnd, coreIdx, eventsIdx)
	}
	coreSection := coreRes.Prompt[coreIdx : coreIdx+len(coreBlock)]
	if coreSection != coreBlock {
		t.Fatalf("核心关系块内容不对:\n got: %q\nwant: %q", coreSection, coreBlock)
	}
	// 资源快照里核心关系不进入 checkpoint 资源字段渲染以外的常量正文；personRule 的来源说明仍与渲染格式一致。
	if !strings.Contains(coreRes.Prompt, "常驻核心关系行") ||
		!strings.Contains(coreRes.Prompt, "p:<id> 名字[分组] 关系") {
		t.Fatal("personRule 来源口径应说明 <core_relations> 常驻行格式")
	}

	// 核心关系快照随输入不同而变（fresh 优先语义由 ctxresource 负责，这里钉 promptbuilder 原样渲染）。
	rendered := ctxresource.RenderSystemResources(snapCore)
	if !strings.Contains(rendered, "</profile>\n<core_relations>") ||
		!strings.Contains(rendered, "</core_relations>\n<events>") {
		t.Fatalf("核心关系块相邻顺序不对:\n%s", rendered)
	}
}
