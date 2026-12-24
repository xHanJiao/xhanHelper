package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

type frFixture struct {
	t         *testing.T
	db        *gorm.DB
	ctx       context.Context
	runtime   *ConversationRuntime
	convRepo  *ConversationRepo
	msgRepo   *MessageRepo
	compRepo  *ConversationCompactionRepo
	embRepo   *EmbeddingRepo
	stateRepo *PostProcessStateRepo
}

func setupFR(t *testing.T) *frFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationCompaction{}, &model.ConversationPlan{},
		&model.PostProcessState{}, &model.Artifact{}, &model.RawContent{},
		&model.ConversationSummary{}, &model.MessageShare{}, &model.Reminder{},
		&model.ContentVersion{}, &model.DelayedTask{}, &model.LlmCostDetail{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := NewConversationRuntime()
	return &frFixture{
		t:         t,
		db:        db,
		ctx:       context.Background(),
		runtime:   rt,
		convRepo:  NewConversationRepo(db, rt),
		msgRepo:   NewMessageRepo(db, rt),
		compRepo:  NewConversationCompactionRepo(db, rt),
		embRepo:   NewEmbeddingRepo(db),
		stateRepo: NewPostProcessStateRepo(db),
	}
}

func strPtrFR(s string) *string { return &s }

func (f *frFixture) seedConv(c model.Conversation) {
	f.t.Helper()
	if c.Extra == "" {
		c.Extra = "{}"
	}
	if err := f.db.Create(&c).Error; err != nil {
		f.t.Fatalf("seed conversation %s: %v", c.ID, err)
	}
}

func (f *frFixture) seedMsg(m model.Message) {
	f.t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if err := f.db.Create(&m).Error; err != nil {
		f.t.Fatalf("seed message %s: %v", m.ID, err)
	}
}

func (f *frFixture) messages(convID string) []model.Message {
	f.t.Helper()
	var msgs []model.Message
	if err := f.db.Where("conversation_id = ?", convID).Order("created_at ASC, id ASC").Find(&msgs).Error; err != nil {
		f.t.Fatalf("load messages: %v", err)
	}
	return msgs
}

func (f *frFixture) visibleMessages(convID string) []model.Message {
	f.t.Helper()
	var msgs []model.Message
	if err := f.db.Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).Order("created_at ASC, id ASC").Find(&msgs).Error; err != nil {
		f.t.Fatalf("load visible messages: %v", err)
	}
	return msgs
}

func extraMapFR(t *testing.T, raw *string) map[string]json.RawMessage {
	t.Helper()
	if raw == nil {
		t.Fatal("nil extra")
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*raw), &out); err != nil {
		t.Fatalf("parse extra %q: %v", *raw, err)
	}
	return out
}

func hasKeyFR(t *testing.T, raw *string, key string) bool {
	t.Helper()
	_, ok := extraMapFR(t, raw)[key]
	return ok
}

func TestIsSafeMessageBoundary(t *testing.T) {
	cases := []struct {
		name string
		msg  *model.Message
		want bool
	}{
		{"nil", nil, false},
		{"user", &model.Message{Role: "user"}, true},
		{"assistant no tool calls", &model.Message{Role: "assistant"}, true},
		{"assistant empty tool calls", &model.Message{Role: "assistant", ToolCallsJSON: strPtrFR("")}, true},
		{"assistant blank tool calls", &model.Message{Role: "assistant", ToolCallsJSON: strPtrFR("  ")}, true},
		{"assistant empty array", &model.Message{Role: "assistant", ToolCallsJSON: strPtrFR("[]")}, true},
		{"assistant with tool calls", &model.Message{Role: "assistant", ToolCallsJSON: strPtrFR(`[{"id":"c1"}]`)}, false},
		{"assistant invalid json treated safe", &model.Message{Role: "assistant", ToolCallsJSON: strPtrFR("{bad")}, true},
		{"tool role", &model.Message{Role: "tool"}, false},
		{"other role", &model.Message{Role: "system"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSafeMessageBoundary(tc.msg); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
	// null/JSON null for tool_calls_json 解析后为 nil slice len==0 → 安全
	if !IsSafeMessageBoundary(&model.Message{Role: "assistant", ToolCallsJSON: strPtrFR("null")}) {
		t.Fatal("null tool_calls_json should be safe")
	}
}

func TestGetForkLegacyReplay(t *testing.T) {
	cases := []struct {
		name string
		msg  *model.Message
		want bool
	}{
		{"nil", nil, false},
		{"nil extra", &model.Message{}, false},
		{"empty extra", &model.Message{Extra: strPtrFR("  ")}, false},
		{"invalid extra", &model.Message{Extra: strPtrFR("{bad")}, false},
		{"no flag", &model.Message{Extra: strPtrFR(`{"envelope_v":1}`)}, false},
		{"flag true", &model.Message{Extra: strPtrFR(`{"fork_legacy_replay":true}`)}, true},
		{"flag false", &model.Message{Extra: strPtrFR(`{"fork_legacy_replay":false}`)}, false},
		{"flag bad type", &model.Message{Extra: strPtrFR(`{"fork_legacy_replay":"yes"}`)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GetForkLegacyReplay(tc.msg); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestForkConversation_CopiesVisiblePrefixAndMatrix(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	used := []string{"calc"}
	agentID := "agent-1"
	f.seedConv(model.Conversation{
		ID: "src", UserID: "u1", Title: "原标题", Mode: "strict", AgentID: &agentID,
		Extra: `{"used_tool_ids":["calc"],"event_focus":{"enabled":["e1"]},"ephemeral":false,"worker_tools":["content"],"worker_role":"researcher","tool_exposure":{"session_start_msg_id":"m1","tools":["calc"]}}`,
	})

	orig1 := "原始1"
	allFields := func(id, role, content string, at time.Time) model.Message {
		return model.Message{
			ID: id, ConversationID: "src", UserID: "u1", Role: role, Content: content,
			OriginalContent:  strPtrFR(orig1),
			ReasoningContent: strPtrFR("思考"),
			EncryptedContent: strPtrFR("加密"),
			MemoryIDs:        strPtrFR(`["mem1"]`),
			ImageIDs:         strPtrFR(`["img1"]`),
			ArtifactsJSON:    strPtrFR(`[{"id":"a1","type":"html"}]`),
			ImageCardsJSON:   strPtrFR(`[{"id":"i1"}]`),
			Extra:            strPtrFR(`{"envelope_v":0,"keep":"1"}`),
			RequestJSON:      strPtrFR("{\"req\":1}"),
			ResponseJSON:     strPtrFR("{\"resp\":1}"),
			CreatedAt:        at,
		}
	}
	m1 := allFields("m1", "user", "问题1", base)
	m1.XMLContext = strPtrFR("<xml>legacy</xml>")
	m1.Extra = nil // NULL → 空对象 + marker
	m2 := allFields("m2", "assistant", "回答1", base.Add(time.Millisecond))
	m2.XMLContext = strPtrFR("<assistant-xml/>")
	m2.Extra = nil
	m3 := allFields("m3", "user", "问题2", base.Add(2*time.Millisecond))
	m3.XMLContext = strPtrFR("<frozen/>")
	m3.Extra = strPtrFR(`{"envelope_v":1}`)
	m4 := allFields("m4", "assistant", "调用工具", base.Add(2*time.Millisecond))
	m4.ToolCallsJSON = strPtrFR(`[{"id":"call1"}]`)
	m4.Extra = nil
	m4t := allFields("m4t", "tool", "工具结果", base.Add(2*time.Millisecond))
	m4t.ToolCallID = strPtrFR("call1")
	m4t.Extra = nil
	m5 := allFields("m5", "user", "计划提示", base.Add(3*time.Millisecond))
	m5.XMLContext = strPtrFR("<ctx>当前处于计划模式（只读讨论状态）</ctx>")
	m5.Extra = nil
	m6 := allFields("m6", "user", "问题3", base.Add(4*time.Millisecond))
	m6.XMLContext = strPtrFR("<legacy2/>")
	m6.Extra = strPtrFR("   ")
	m7 := allFields("m7", "user", "问题4", base.Add(5*time.Millisecond))
	m7.XMLContext = strPtrFR("<broken-extra/>")
	m7.Extra = strPtrFR("not-json")
	m8 := allFields("m8", "assistant", "回答4", base.Add(6*time.Millisecond))
	m8.XMLContext = strPtrFR("<assistant2/>")
	m8.Extra = nil
	m9 := allFields("m9", "user", "被删", base.Add(7*time.Millisecond))
	m9.Status = model.MsgStatusDeleted
	m10 := allFields("m10", "user", "旧隐藏", base.Add(8*time.Millisecond))
	m10.Status = model.MsgStatusHidden
	for _, m := range []model.Message{m1, m2, m3, m4, m4t, m5, m6, m7, m8, m9, m10} {
		f.seedMsg(m)
	}
	_ = used

	vec1 := "[0.1,0.2]"
	vec2 := "[0.3,0.4]"
	for _, e := range []model.Embedding{
		{ID: "m1", EntityType: model.EntityTypeMessage, EntityID: "m1", UserID: "u1", Model: "emb", Embedding: &vec1, CreatedAt: base},
		{ID: "m3", EntityType: model.EntityTypeMessage, EntityID: "m3", UserID: "u1", Model: "emb", Embedding: &vec2, CreatedAt: base.Add(2 * time.Millisecond)},
		{ID: "m9", EntityType: model.EntityTypeMessage, EntityID: "m9", UserID: "u1", Model: "emb", Embedding: &vec1, CreatedAt: base.Add(7 * time.Millisecond)},
	} {
		if err := f.db.Create(&e).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 源附带 raw_contents / 费用行：fork 不复制到子会话，也不改动源行。
	if err := f.db.Create(&model.RawContent{ID: "raw-src", UserID: "u1", MimeType: "text/plain", Content: "full", SizeBytes: 4,
		RefType: model.RawContentRefConversation, RefID: "src", CreatedAt: base.Add(time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.LlmCostDetail{Date: "2026-12-24", UserID: "u1", Category: "main_chat", SubCategory: "",
		Model: "m", ConvID: "src", PromptTokens: 10, TotalTokens: 10, Status: "ok", CreatedAt: base.Add(time.Second)}).Error; err != nil {
		t.Fatal(err)
	}

	// 源会话的附属行（plans/reminders/summaries/shares/artifacts/worker 子会话）不得被 fork 复制
	parentSrc := "src"
	if err := f.db.Create(&model.ConversationPlan{ID: "sp1", UserID: "u1", ConversationID: "src", Goal: "g"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.Reminder{ID: "sr1", UserID: "u1", ConversationID: "src", Content: "r", Deadline: base.Add(time.Hour), Status: "pending"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.ConversationSummary{ID: "ss1", ConversationID: "src", UserID: "u1", SummaryText: "s", Status: "active"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.MessageShare{ID: "ssh1", Token: "tok-fr", ConversationID: "src", MessageIDs: `["m1"]`, CreatedBy: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.Artifact{ID: "sa1", UserID: "u1", ConversationID: "src", Title: "t", Summary: "s", Tags: "a", HTML: "<p>x</p>"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.Conversation{ID: "src-worker", UserID: "u1", Title: "w", ParentID: &parentSrc, Extra: `{"subagent_type":"worker"}`}).Error; err != nil {
		t.Fatal(err)
	}

	idx := &recordingVectorIndexer{}
	f.convRepo.SetMessageVectorIndexer(idx)
	conv, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "m8"})
	if err != nil {
		t.Fatalf("fork failed: %v", err)
	}
	if conv.ID == "" || conv.ID == "src" || conv.Title != "原标题" {
		t.Fatalf("new conversation header wrong: %+v", conv)
	}
	if conv.Mode != model.ConvModePlan || conv.IsDefault || conv.ParentID != nil {
		t.Fatalf("new conversation mode/default/parent wrong: %+v", conv)
	}
	if conv.AgentID == nil || *conv.AgentID != agentID {
		t.Fatalf("agent id not copied: %+v", conv.AgentID)
	}
	if conv.ForkedFromConvID == nil || *conv.ForkedFromConvID != "src" ||
		conv.ForkedFromMsgID == nil || *conv.ForkedFromMsgID != "m8" {
		t.Fatalf("forked_from fields wrong: %+v", conv)
	}
	ce := extraMapFR(t, &conv.Extra)
	if _, ok := ce["ephemeral"]; ok {
		t.Fatalf("ephemeral must not be copied: %s", conv.Extra)
	}
	for _, forbidden := range []string{"worker_tools", "worker_role", "tool_exposure", "subagent_type"} {
		if _, ok := ce[forbidden]; ok {
			t.Fatalf("%s must not be copied: %s", forbidden, conv.Extra)
		}
	}
	if string(ce["used_tool_ids"]) != `["calc"]` || string(ce["event_focus"]) != `{"enabled":["e1"]}` {
		t.Fatalf("whitelisted extra fields wrong: %s", conv.Extra)
	}

	copied := f.messages(conv.ID)
	wantOrder := []string{"m1", "m2", "m3", "m4", "m4t", "m5", "m6", "m7", "m8"}
	if len(copied) != len(wantOrder) {
		t.Fatalf("copied message count = %d, want %d", len(copied), len(wantOrder))
	}
	oldToNew := make(map[string]string, len(copied))
	prevID := ""
	for i, cm := range copied {
		if cm.ID == "" || cm.ID == wantOrder[i] {
			t.Fatalf("new id must be regenerated: %+v", cm)
		}
		if prevID != "" && cm.ID <= prevID {
			t.Fatalf("new IDs must be strictly increasing in copy order: %s <= %s", cm.ID, prevID)
		}
		prevID = cm.ID
		if cm.ConversationID != conv.ID || cm.Status != model.MsgStatusNormal || cm.UserID != "u1" {
			t.Fatalf("copied header wrong: %+v", cm)
		}
		if cm.RequestJSON != nil || cm.ResponseJSON != nil {
			t.Fatalf("debug columns must be cleared: %+v", cm)
		}
		if cm.OriginalContent == nil || *cm.OriginalContent != orig1 || cm.ReasoningContent == nil || *cm.ReasoningContent != "思考" ||
			cm.EncryptedContent == nil || *cm.EncryptedContent != "加密" || cm.MemoryIDs == nil || cm.ImageIDs == nil ||
			cm.ArtifactsJSON == nil || cm.ImageCardsJSON == nil {
			t.Fatalf("slim content columns not copied: %+v", cm)
		}
		if !cm.CreatedAt.Equal([]time.Time{base, base.Add(time.Millisecond), base.Add(2 * time.Millisecond), base.Add(2 * time.Millisecond), base.Add(2 * time.Millisecond), base.Add(3 * time.Millisecond), base.Add(4 * time.Millisecond), base.Add(5 * time.Millisecond), base.Add(6 * time.Millisecond)}[i]) {
			t.Fatalf("created_at not preserved at %d: %v", i, cm.CreatedAt)
		}
		oldToNew[wantOrder[i]] = cm.ID
	}

	byOld := func(old string) model.Message {
		for _, cm := range copied {
			if cm.ID == oldToNew[old] {
				return cm
			}
		}
		t.Fatalf("copied message for %s missing", old)
		return model.Message{}
	}
	// m1: NULL extra → 空对象 + marker; legacy XML 清空
	c1 := byOld("m1")
	if c1.XMLContext != nil {
		t.Fatalf("legacy XML should be cleared: %q", *c1.XMLContext)
	}
	if !hasKeyFR(t, c1.Extra, forkLegacyReplayKey) {
		t.Fatalf("legacy marker missing: %+v", c1.Extra)
	}
	// m2: 非 user XML 清空, extra 不变
	c2 := byOld("m2")
	if c2.XMLContext != nil || c2.Extra != nil {
		t.Fatalf("assistant XML should be cleared and extra unchanged: xml=%v extra=%v", c2.XMLContext, c2.Extra)
	}
	// m3: envelope_v>=1 保留 XML 与 extra
	c3 := byOld("m3")
	if c3.XMLContext == nil || *c3.XMLContext != "<frozen/>" || hasKeyFR(t, c3.Extra, forkLegacyReplayKey) {
		t.Fatalf("frozen envelope must be preserved: xml=%v extra=%v", c3.XMLContext, c3.Extra)
	}
	// m4: tool_calls 保留
	c4 := byOld("m4")
	if c4.ToolCallsJSON == nil || *c4.ToolCallsJSON != `[{"id":"call1"}]` {
		t.Fatalf("tool_calls_json not copied: %+v", c4)
	}
	// m5: plan notice legacy XML 保留
	c5 := byOld("m5")
	if c5.XMLContext == nil || !strings.Contains(*c5.XMLContext, PlanNoticeMarker) {
		t.Fatalf("plan notice XML must be preserved: %+v", c5.XMLContext)
	}
	// m6: 空白 extra → 空对象 + marker, XML 清空
	c6 := byOld("m6")
	if c6.XMLContext != nil || !hasKeyFR(t, c6.Extra, forkLegacyReplayKey) {
		t.Fatalf("whitespace extra should clear XML and set marker: xml=%v extra=%v", c6.XMLContext, c6.Extra)
	}
	// m7: 非法 extra → 保留原 XML 且不写 marker, extra 原样
	c7 := byOld("m7")
	if c7.XMLContext == nil || *c7.XMLContext != "<broken-extra/>" {
		t.Fatalf("invalid extra must preserve XML: %+v", c7.XMLContext)
	}
	if c7.Extra == nil || *c7.Extra != "not-json" {
		t.Fatalf("invalid extra should be preserved: %v", c7.Extra)
	}
	// m8: 非 user XML 清空
	c8 := byOld("m8")
	if c8.XMLContext != nil {
		t.Fatalf("assistant XML should be cleared: %v", c8.XMLContext)
	}

	// profile_extract 初始游标：最后一个可见 user = m7（含端点，新 ID）。
	st, err := f.stateRepo.Get(f.ctx, "profile_extract", "conversation", conv.ID)
	if err != nil || st == nil {
		t.Fatalf("profile state missing: %+v err=%v", st, err)
	}
	coord, err := DecodeMessageCursor(st.Cursor)
	if err != nil || coord.ID != oldToNew["m7"] || !coord.Time.Equal(base.Add(5*time.Millisecond)) {
		t.Fatalf("profile initial cursor wrong: %q coord=%+v err=%v (want ID %s)", st.Cursor, coord, err, oldToNew["m7"])
	}
	if st.Revision != 0 {
		t.Fatalf("fork profile state revision should be 0, got %d", st.Revision)
	}

	// embedding 只复制边界内已存在行（m1、m3；m9 越界；无 embedding 的消息不报错）
	var newEmbs []model.Embedding
	if err := f.db.Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, []string{oldToNew["m1"], oldToNew["m3"], oldToNew["m9"]}).Order("entity_id ASC").Find(&newEmbs).Error; err != nil {
		t.Fatal(err)
	}
	if len(newEmbs) != 2 {
		t.Fatalf("copied embeddings = %d, want 2: %+v", len(newEmbs), newEmbs)
	}
	gotEmb := map[string]string{}
	for _, e := range newEmbs {
		gotEmb[e.EntityID] = *e.Embedding
		if e.ID != e.EntityID || e.UserID != "u1" || e.Model != "emb" {
			t.Fatalf("copied embedding header wrong: %+v", e)
		}
		wantAt := base.Add(2 * time.Millisecond)
		if e.EntityID == oldToNew["m1"] {
			wantAt = base
		}
		if !e.CreatedAt.Equal(wantAt) {
			t.Fatalf("copied embedding must preserve created_at: got %v want %v", e.CreatedAt, wantAt)
		}
	}
	if gotEmb[oldToNew["m1"]] != vec1 || gotEmb[oldToNew["m3"]] != vec2 {
		t.Fatalf("copied embedding vectors wrong: %+v", gotEmb)
	}
	if len(idx.calls) != 2 {
		t.Fatalf("hot vector indexer calls = %d, want 2: %+v", len(idx.calls), idx.calls)
	}
	for _, call := range idx.calls {
		if call.convID != conv.ID || call.userID != "u1" {
			t.Fatalf("hot vector metadata wrong: %+v", call)
		}
	}

	// fork 不复制会话域附属行/子会话，也不建 idle 延迟任务
	for name, dest := range map[string]any{
		"plan": &model.ConversationPlan{}, "reminder": &model.Reminder{}, "summary": &model.ConversationSummary{},
		"share": &model.MessageShare{}, "artifact": &model.Artifact{},
	} {
		var n int64
		if err := f.db.Model(dest).Where("conversation_id = ?", conv.ID).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("fork must not copy %s rows: %d", name, n)
		}
	}
	var childCount, taskCount int64
	f.db.Model(&model.Conversation{}).Where("parent_id = ? OR id = ?", conv.ID, "src-worker").Count(&childCount)
	if childCount != 1 {
		t.Fatalf("fork must not copy worker child conversations: count=%d", childCount)
	}
	f.db.Model(&model.DelayedTask{}).Count(&taskCount)
	if taskCount != 0 {
		t.Fatalf("fork must not create delayed tasks: %d", taskCount)
	}
	var childRaw, srcRaw, childCost, srcCost int64
	f.db.Model(&model.RawContent{}).Where("user_id = ? AND ref_type = ? AND ref_id = ?", "u1", model.RawContentRefConversation, conv.ID).Count(&childRaw)
	f.db.Model(&model.RawContent{}).Where("user_id = ? AND ref_type = ? AND ref_id = ?", "u1", model.RawContentRefConversation, "src").Count(&srcRaw)
	f.db.Model(&model.LlmCostDetail{}).Where("conv_id = ?", conv.ID).Count(&childCost)
	f.db.Model(&model.LlmCostDetail{}).Where("conv_id = ?", "src").Count(&srcCost)
	if childRaw != 0 || childCost != 0 || srcRaw != 1 || srcCost != 1 {
		t.Fatalf("fork raw_contents/cost isolation wrong: childRaw=%d childCost=%d srcRaw=%d srcCost=%d", childRaw, childCost, srcRaw, srcCost)
	}

	// 源会话与源消息不变
	srcMsgs := f.messages("src")
	if len(srcMsgs) != 11 {
		t.Fatalf("source messages mutated: %d", len(srcMsgs))
	}
	src1 := srcMsgs[0]
	if src1.XMLContext == nil || *src1.XMLContext != "<xml>legacy</xml>" || src1.RequestJSON == nil {
		t.Fatalf("source message mutated: %+v", src1)
	}
	srcConv, _ := f.convRepo.FindByID(f.ctx, "src")
	if srcConv == nil || srcConv.ForkedFromConvID != nil || srcConv.Extra == "" {
		t.Fatalf("source conversation mutated: %+v", srcConv)
	}
}

type hotVectorCall struct {
	msgID  string
	userID string
	convID string
	vec    []float64
}

type recordingVectorIndexer struct {
	calls []hotVectorCall
	err   error
}

func (r *recordingVectorIndexer) UpsertMessage(msgID, userID, convID string, vec []float64) error {
	r.calls = append(r.calls, hotVectorCall{msgID: msgID, userID: userID, convID: convID, vec: vec})
	return r.err
}

func TestForkConversation_TitleAndErrors(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "源标题", Mode: "work"})
	f.seedConv(model.Conversation{ID: "src-archived", UserID: "u1", Title: "归档", IsDeleted: true})
	parent := "parent-x"
	f.seedConv(model.Conversation{ID: "src-child", UserID: "u1", Title: "子会话", ParentID: &parent})
	f.seedConv(model.Conversation{ID: "src-eph", UserID: "u1", Title: "无痕", Extra: `{"ephemeral":true}`})
	f.seedConv(model.Conversation{ID: "src-other", UserID: "u1", Title: "其它"})
	f.seedConv(model.Conversation{ID: "src-run", UserID: "u1", Title: "运行中"})
	f.seedConv(model.Conversation{ID: "src-empty", UserID: "u1", Title: "空"})
	f.seedConv(model.Conversation{ID: "other-user", UserID: "u2", Title: "别人"})

	type seed struct {
		id, conv, role string
		at             time.Time
		extra          *string
		tc             *string
		internal       bool
		status         int
	}
	seeds := []seed{
		{id: "u1", conv: "src", role: "user", at: base},
		{id: "a1", conv: "src", role: "assistant", at: base.Add(time.Millisecond)},
		{id: "badA", conv: "src", role: "assistant", at: base.Add(2 * time.Millisecond), tc: strPtrFR(`[{"id":"c"}]`)},
		{id: "intU", conv: "src", role: "user", at: base.Add(3 * time.Millisecond), internal: true},
		{id: "delU", conv: "src", role: "user", at: base.Add(4 * time.Millisecond), status: model.MsgStatusDeleted},
		{id: "toolMsg", conv: "src", role: "tool", at: base.Add(5 * time.Millisecond)},
		{id: "aur", conv: "src-archived", role: "user", at: base},
		{id: "cur", conv: "src-child", role: "user", at: base},
		{id: "eur", conv: "src-eph", role: "user", at: base},
		{id: "om", conv: "src-other", role: "user", at: base},
		{id: "rur", conv: "src-run", role: "user", at: base},
		{id: "ou", conv: "other-user", role: "user", at: base},
	}
	for _, sd := range seeds {
		m := model.Message{ID: sd.id, ConversationID: sd.conv, UserID: "u1", Role: sd.role, Content: "x", CreatedAt: sd.at, Extra: sd.extra, ToolCallsJSON: sd.tc, IsInternal: sd.internal, Status: sd.status}
		if sd.conv == "other-user" {
			m.UserID = "u2"
		}
		f.seedMsg(m)
	}

	// title 合法、长度边界与沿用源标题
	c1, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "u1", Title: "  新标题  "})
	if err != nil || c1.Title != "新标题" {
		t.Fatalf("explicit title: %+v err=%v", c1, err)
	}
	c2, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "u1", Title: "   "})
	if err != nil || c2.Title != "源标题" {
		t.Fatalf("blank title should inherit source: %+v err=%v", c2, err)
	}
	title200 := strings.Repeat("中", 200)
	c3, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "u1", Title: "  " + title200 + "  "})
	if err != nil || c3.Title != title200 {
		t.Fatalf("200-rune title should pass after trim: err=%v len=%d", err, len([]rune(c3.Title)))
	}
	if _, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "a1", Title: strings.Repeat("中", 201)}); !errors.Is(err, ErrTitleTooLong) {
		t.Fatalf("201-rune title want ErrTitleTooLong, got %v", err)
	}
	// 安全 boundary：assistant 空 tool_calls 放行、非法 JSON 放行
	emptyTC := "[]"
	f.seedMsg(model.Message{ID: "aEmpty", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "x", ToolCallsJSON: &emptyTC, CreatedAt: base.Add(6 * time.Millisecond)})
	if _, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "aEmpty"}); err != nil {
		t.Fatalf("empty tool_calls assistant should be safe boundary: %v", err)
	}
	badJSON := "{bad"
	f.seedMsg(model.Message{ID: "aBadJSON", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "x", ToolCallsJSON: &badJSON, CreatedAt: base.Add(7 * time.Millisecond)})
	if _, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "aBadJSON"}); err != nil {
		t.Fatalf("invalid tool_calls_json should be safe boundary: %v", err)
	}

	runToken := f.runtime.Register("src-run")
	defer f.runtime.Unregister("src-run", runToken)

	cases := []struct {
		name string
		in   ForkInput
		want error
	}{
		{"empty conv id", ForkInput{UserID: "u1", MessageID: "u1"}, ErrConversationNotFound},
		{"empty user", ForkInput{ConversationID: "src", MessageID: "u1"}, ErrConversationNotFound},
		{"empty message id", ForkInput{UserID: "u1", ConversationID: "src", MessageID: " "}, ErrMessageBoundary},
		{"missing conversation", ForkInput{UserID: "u1", ConversationID: "nope", MessageID: "u1"}, ErrConversationNotFound},
		{"forbidden", ForkInput{UserID: "u1", ConversationID: "other-user", MessageID: "ou"}, ErrConversationForbidden},
		{"archived", ForkInput{UserID: "u1", ConversationID: "src-archived", MessageID: "aur"}, ErrConversationArchived},
		{"child", ForkInput{UserID: "u1", ConversationID: "src-child", MessageID: "cur"}, ErrConversationNotTopLevel},
		{"ephemeral", ForkInput{UserID: "u1", ConversationID: "src-eph", MessageID: "eur"}, ErrForkEphemeralForbidden},
		{"running", ForkInput{UserID: "u1", ConversationID: "src-run", MessageID: "rur"}, ErrConversationRunning},
		{"missing message", ForkInput{UserID: "u1", ConversationID: "src-empty", MessageID: "u1"}, ErrMessageNotFound},
		{"message other conversation", ForkInput{UserID: "u1", ConversationID: "src", MessageID: "om"}, ErrMessageNotFound},
		{"deleted message", ForkInput{UserID: "u1", ConversationID: "src", MessageID: "delU"}, ErrMessageBoundary},
		{"internal message", ForkInput{UserID: "u1", ConversationID: "src", MessageID: "intU"}, ErrMessageBoundary},
		{"tool role message", ForkInput{UserID: "u1", ConversationID: "src", MessageID: "toolMsg"}, ErrMessageBoundary},
		{"assistant with tool calls", ForkInput{UserID: "u1", ConversationID: "src", MessageID: "badA"}, ErrMessageBoundary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := f.convRepo.ForkConversation(f.ctx, tc.in)
			if !errors.Is(err, tc.want) || res != nil {
				t.Fatalf("got (%+v, %v), want error %v", res, err, tc.want)
			}
		})
	}

	// 非法 source extra JSON → fork 返回错误
	f.seedConv(model.Conversation{ID: "src-badextra", UserID: "u1", Title: "坏", Extra: "{bad"})
	f.seedMsg(model.Message{ID: "be", ConversationID: "src-badextra", UserID: "u1", Role: "user", Content: "x", CreatedAt: base})
	if _, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src-badextra", MessageID: "be"}); err == nil {
		t.Fatal("invalid source extra should fail")
	}
	// 非法 message extra JSON 的 user 消息：保留原 XML、不写 marker、fork 成功
	f.seedConv(model.Conversation{ID: "src-badmsgextra", UserID: "u1", Title: "坏消息", Extra: "{}"})
	f.seedMsg(model.Message{ID: "bme", ConversationID: "src-badmsgextra", UserID: "u1", Role: "user", Content: "x", CreatedAt: base,
		XMLContext: strPtrFR("<keep/>"), Extra: strPtrFR("{oops")})
	f.seedMsg(model.Message{ID: "bm-a", ConversationID: "src-badmsgextra", UserID: "u1", Role: "assistant", Content: "ok", CreatedAt: base.Add(time.Second)})
	c4, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src-badmsgextra", MessageID: "bm-a"})
	if err != nil {
		t.Fatalf("fork invalid message extra should succeed: %v", err)
	}
	cp := f.visibleMessages(c4.ID)
	if len(cp) != 2 || cp[0].XMLContext == nil || *cp[0].XMLContext != "<keep/>" || cp[0].Extra == nil || *cp[0].Extra != "{oops" {
		t.Fatalf("invalid message extra copy wrong: %+v", cp)
	}
}

func TestForkConversation_CompactionCopy(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "c1", UserID: "u1", Title: "c1", Extra: "{}"})
	msgs := []model.Message{
		{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "1", CreatedAt: base},
		{ID: "m2", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)},
		{ID: "m3", ConversationID: "c1", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)},
		{ID: "m4", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "4", CreatedAt: base.Add(3 * time.Second)},
		{ID: "m5", ConversationID: "c1", UserID: "u1", Role: "user", Content: "5", CreatedAt: base.Add(4 * time.Second)},
		{ID: "m6", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "6", CreatedAt: base.Add(5 * time.Second)},
	}
	for _, m := range msgs {
		f.seedMsg(m)
	}
	keep1 := "m1"
	keep3 := "m3"
	comps := []model.ConversationCompaction{
		{ID: "cp-latest", ConversationID: "c1", Summary: "最新", ResourceExtra: strPtrFR(`{"profile":"x"}`),
			KeepFromMsgID: &keep3, ThroughMsgID: "m4", TriggerMode: model.CompactionTriggerManual, TokensBefore: 100, TokensAfter: 20, Model: "m", CreatedAt: base.Add(3 * time.Second)},
		{ID: "cp-old", ConversationID: "c1", Summary: "旧", KeepFromMsgID: &keep1, ThroughMsgID: "m2",
			TriggerMode: model.CompactionTriggerAuto, TokensBefore: 90, TokensAfter: 10, Model: "m", CreatedAt: base.Add(time.Second)},
	}
	for _, c := range comps {
		if err := f.db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
	}
	conv, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c1", MessageID: "m6"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	copied := f.messages(conv.ID)
	if len(copied) != 6 {
		t.Fatalf("copied count = %d", len(copied))
	}
	idMap := map[string]string{}
	for i, old := range []string{"m1", "m2", "m3", "m4", "m5", "m6"} {
		idMap[old] = copied[i].ID
	}
	// user 边界严格早于目标：fork 到 m5 只复制 m1-m4（不含 m5），compaction 重映射仍有效。
	convUser, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c1", MessageID: "m5"})
	if err != nil {
		t.Fatalf("fork at user boundary: %v", err)
	}
	userCopied := f.messages(convUser.ID)
	if len(userCopied) != 4 {
		t.Fatalf("user-boundary fork copied count = %d, want 4", len(userCopied))
	}
	for i, old := range []string{"m1", "m2", "m3", "m4"} {
		if userCopied[i].Content != msgs[i].Content {
			t.Fatalf("user-boundary copy order wrong at %d: %+v", i, userCopied[i])
		}
		_ = old
	}
	var userComps []model.ConversationCompaction
	if err := f.db.Where("conversation_id = ?", convUser.ID).Find(&userComps).Error; err != nil {
		t.Fatal(err)
	}
	if len(userComps) != 1 || userComps[0].ThroughMsgID != userCopied[3].ID || userComps[0].KeepFromMsgID == nil || *userComps[0].KeepFromMsgID != userCopied[2].ID {
		t.Fatalf("user-boundary compaction remap wrong: %+v", userComps)
	}
	var newComps []model.ConversationCompaction
	if err := f.db.Where("conversation_id = ?", conv.ID).Find(&newComps).Error; err != nil {
		t.Fatal(err)
	}
	if len(newComps) != 1 {
		t.Fatalf("copied compactions = %d, want 1: %+v", len(newComps), newComps)
	}
	nc := newComps[0]
	if nc.ID == "cp-latest" || nc.Summary != "最新" || nc.ThroughMsgID != idMap["m4"] ||
		nc.KeepFromMsgID == nil || *nc.KeepFromMsgID != idMap["m3"] ||
		nc.ResourceExtra == nil || *nc.ResourceExtra != `{"profile":"x"}` ||
		nc.TriggerMode != model.CompactionTriggerManual || nc.TokensBefore != 100 || nc.TokensAfter != 20 ||
		nc.Model != "m" || !nc.CreatedAt.Equal(base.Add(3*time.Second)) {
		t.Fatalf("copied compaction wrong: %+v (map=%v)", nc, idMap)
	}

	// 最新 compaction through 物理不存在 → 跳过损坏行，回退到 5 条内的下一条合法行。
	f.seedConv(model.Conversation{ID: "c2", UserID: "u1", Title: "c2", Extra: "{}"})
	for _, m := range []model.Message{
		{ID: "c2m1", ConversationID: "c2", UserID: "u1", Role: "user", Content: "1", CreatedAt: base},
		{ID: "c2m2", ConversationID: "c2", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)},
		{ID: "c2m3", ConversationID: "c2", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)},
	} {
		f.seedMsg(m)
	}
	if err := f.db.Create(&model.ConversationCompaction{ID: "bad-latest", ConversationID: "c2", Summary: "坏", ThroughMsgID: "missing", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(10 * time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&model.ConversationCompaction{ID: "good", ConversationID: "c2", Summary: "好", ThroughMsgID: "c2m2", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	c2, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c2", MessageID: "c2m3"})
	if err != nil {
		t.Fatalf("fork c2: %v", err)
	}
	c2Msgs := f.messages(c2.ID)
	var c2Comps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", c2.ID).Find(&c2Comps)
	if len(c2Comps) != 1 || c2Comps[0].Summary != "好" || c2Comps[0].ThroughMsgID != c2Msgs[1].ID {
		t.Fatalf("should skip broken compaction and copy next legal one: %+v", c2Comps)
	}

	// 边界早于 through（不复制）；latest 合法行 through=status2 且坐标 ≤ 边界 → 映射缺失跳过（不复制）。
	// c3a：边界 c3m1 早于 through（c3-keep through c3m2、c3-del through c3del）→ 不复制。
	f.seedConv(model.Conversation{ID: "c3", UserID: "u1", Title: "c3", Extra: "{}"})
	f.seedMsg(model.Message{ID: "c3m1", ConversationID: "c3", UserID: "u1", Role: "user", Content: "1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "c3m2", ConversationID: "c3", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "c3m3", ConversationID: "c3", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)})
	f.seedMsg(model.Message{ID: "c3del", ConversationID: "c3", UserID: "u1", Role: "assistant", Content: "4", Status: model.MsgStatusDeleted, CreatedAt: base.Add(3 * time.Second)})
	f.db.Create(&model.ConversationCompaction{ID: "c3-keep", ConversationID: "c3", Summary: "m2", ThroughMsgID: "c3m2", TriggerMode: "auto", Model: "m", CreatedAt: base})
	f.db.Create(&model.ConversationCompaction{ID: "c3-del", ConversationID: "c3", Summary: "del", ThroughMsgID: "c3del", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(2 * time.Second)})
	c3, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c3", MessageID: "c3m1"})
	if err != nil {
		t.Fatalf("fork c3: %v", err)
	}
	var c3Comps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", c3.ID).Find(&c3Comps)
	if len(c3Comps) != 0 {
		t.Fatalf("compaction beyond boundary or through=deleted must not be copied: %+v", c3Comps)
	}

	// c3b：边界晚于 through，但最新合法 compaction 的 through=status2（≤ 边界、未复制）→ 映射缺失跳过。
	f.seedConv(model.Conversation{ID: "c3b", UserID: "u1", Title: "c3b", Extra: "{}"})
	f.seedMsg(model.Message{ID: "c3bm1", ConversationID: "c3b", UserID: "u1", Role: "user", Content: "1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "c3bm2", ConversationID: "c3b", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "c3bm3", ConversationID: "c3b", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)})
	f.seedMsg(model.Message{ID: "c3bdel", ConversationID: "c3b", UserID: "u1", Role: "assistant", Content: "4", Status: model.MsgStatusDeleted, CreatedAt: base.Add(2500 * time.Millisecond)})
	f.seedMsg(model.Message{ID: "c3bm4", ConversationID: "c3b", UserID: "u1", Role: "user", Content: "5", CreatedAt: base.Add(4 * time.Second)})
	f.db.Create(&model.ConversationCompaction{ID: "c3b-del", ConversationID: "c3b", Summary: "del", ThroughMsgID: "c3bdel", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(3 * time.Second)})
	f.db.Create(&model.ConversationCompaction{ID: "c3b-keep", ConversationID: "c3b", Summary: "m2", ThroughMsgID: "c3bm2", TriggerMode: "auto", Model: "m", CreatedAt: base})
	c3b, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c3b", MessageID: "c3bm4"})
	if err != nil {
		t.Fatalf("fork c3b: %v", err)
	}
	var c3bComps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", c3b.ID).Find(&c3bComps)
	if len(c3bComps) != 0 {
		t.Fatalf("latest valid compaction whose through is status=2 within boundary must skip copy: %+v", c3bComps)
	}

	// keep_from 未被复制（边界之外）→ 跳过该 compaction。
	f.seedConv(model.Conversation{ID: "c4", UserID: "u1", Title: "c4", Extra: "{}"})
	f.seedMsg(model.Message{ID: "c4m1", ConversationID: "c4", UserID: "u1", Role: "user", Content: "1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "c4m2", ConversationID: "c4", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "c4m3", ConversationID: "c4", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)})
	keepM3 := "c4m3"
	f.db.Create(&model.ConversationCompaction{ID: "c4-keep", ConversationID: "c4", Summary: "keepoutside", KeepFromMsgID: &keepM3, ThroughMsgID: "c4m2", TriggerMode: "auto", Model: "m", CreatedAt: base})
	c4, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "c4", MessageID: "c4m2"})
	if err != nil {
		t.Fatalf("fork c4: %v", err)
	}
	var c4Comps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", c4.ID).Find(&c4Comps)
	if len(c4Comps) != 0 {
		t.Fatalf("compaction with keep_from not copied must be skipped: %+v", c4Comps)
	}
}

func TestForkConversation_EphemeralGuard(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: `{"used_tool_ids":["x"]}`})
	f.seedMsg(model.Message{ID: "sm1", ConversationID: "src", UserID: "u1", Role: "user", Content: "q", CreatedAt: base})
	child, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "sm1"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if err := f.convRepo.UpdateEphemeral(f.ctx, "src", true); !errors.Is(err, ErrHasForkChildren) {
		t.Fatalf("source with fork child must reject ephemeral, got %v", err)
	}
	extra, _ := f.convRepo.GetExtra(f.ctx, "src")
	if extra != nil && extra.Ephemeral {
		t.Fatal("source extra must be unchanged after rejected ephemeral")
	}
	// 子会话本身可切无痕
	if err := f.convRepo.UpdateEphemeral(f.ctx, child.ID, true); err != nil {
		t.Fatalf("fork child should allow ephemeral: %v", err)
	}
	// 子会话归档后源仍被阻止
	if err := f.convRepo.SoftDelete(f.ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.convRepo.UpdateEphemeral(f.ctx, "src", true); !errors.Is(err, ErrHasForkChildren) {
		t.Fatalf("archived fork child must still block source ephemeral, got %v", err)
	}
	// 源归档后同样阻止（优先于 404）
	if err := f.convRepo.SoftDelete(f.ctx, "src"); err != nil {
		t.Fatal(err)
	}
	if err := f.convRepo.UpdateEphemeral(f.ctx, "src", true); !errors.Is(err, ErrHasForkChildren) {
		t.Fatalf("archived source with fork child must still be ErrHasForkChildren, got %v", err)
	}
	// 归档无 fork 的源仍 404
	f.seedConv(model.Conversation{ID: "plain-archived", UserID: "u1", Title: "x", IsDeleted: true})
	if err := f.convRepo.UpdateEphemeral(f.ctx, "plain-archived", true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("archived plain conv should 404, got %v", err)
	}
	// 子会话物理删除后源可切无痕
	if err := f.db.Where("id = ?", child.ID).Delete(&model.Conversation{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.convRepo.Restore(f.ctx, "src"); err != nil {
		t.Fatal(err)
	}
	if err := f.convRepo.UpdateEphemeral(f.ctx, "src", true); err != nil {
		t.Fatalf("source should allow ephemeral after fork child purged: %v", err)
	}
	// 关闭无痕仍可用
	if err := f.convRepo.UpdateEphemeral(f.ctx, "src", false); err != nil {
		t.Fatalf("disable ephemeral: %v", err)
	}
}

func TestRewindConversation_SoftDeletesTailCleansAndKeeps(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	targetTime := base.Add(4 * time.Second)
	f.seedConv(model.Conversation{ID: "c1", UserID: "u1", Title: "c1", Extra: "{}"})
	f.seedConv(model.Conversation{ID: "c2", UserID: "u1", Title: "c2", Extra: "{}"})
	seed := []model.Message{
		{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "1", CreatedAt: base},
		{ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)},
		{ID: "tool1", ConversationID: "c1", UserID: "u1", Role: "tool", Content: "3", CreatedAt: base.Add(2 * time.Second)},
		{ID: "a2", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "4", CreatedAt: base.Add(3 * time.Second)},
		{ID: "u2", ConversationID: "c1", UserID: "u1", Role: "user", Content: "5", CreatedAt: targetTime},
		{ID: "z-a3", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "6", CreatedAt: targetTime},
		{ID: "a-same", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "同毫秒早于目标", CreatedAt: targetTime},
		{ID: "old-del", ConversationID: "c1", UserID: "u1", Role: "user", Content: "旧删", Status: model.MsgStatusDeleted, CreatedAt: base.Add(2500 * time.Millisecond)},
		{ID: "c2m1", ConversationID: "c2", UserID: "u1", Role: "user", Content: "other", CreatedAt: base.Add(10 * time.Second)},
		{ID: "w1", ConversationID: "worker-child", UserID: "u1", Role: "user", Content: "worker", CreatedAt: base.Add(10 * time.Second)},
	}
	for _, m := range seed {
		f.seedMsg(m)
	}
	parentID := "c1"
	f.seedConv(model.Conversation{ID: "worker-child", UserID: "u1", Title: "w", ParentID: &parentID, Extra: `{"subagent_type":"worker"}`})

	comps := []model.ConversationCompaction{
		{ID: "keep1", ConversationID: "c1", Summary: "k1", ThroughMsgID: "u1", TriggerMode: "auto", Model: "m", CreatedAt: base},
		{ID: "keep2", ConversationID: "c1", Summary: "k2", ThroughMsgID: "u2", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(4 * time.Second)},
		{ID: "out1", ConversationID: "c1", Summary: "o1", ThroughMsgID: "z-a3", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(5 * time.Second)},
		{ID: "broken", ConversationID: "c1", Summary: "b", ThroughMsgID: "missing-msg", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(6 * time.Second)},
		{ID: "c2comp", ConversationID: "c2", Summary: "o", ThroughMsgID: "c2m1", TriggerMode: "auto", Model: "m", CreatedAt: base},
	}
	for _, c := range comps {
		if err := f.db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []model.ConversationPlan{
		{ID: "plan-c1", UserID: "u1", ConversationID: "c1", Goal: "g"},
		{ID: "plan-c2", UserID: "u1", ConversationID: "c2", Goal: "g"},
	} {
		if err := f.db.Create(&p).Error; err != nil {
			t.Fatal(err)
		}
	}
	keptArtifact := model.Artifact{ID: "art1", UserID: "u1", ConversationID: "c1", Title: "t", Summary: "s", Tags: "a", HTML: "<p>x</p>"}
	keptSummary := model.ConversationSummary{ID: "sum1", ConversationID: "c1", UserID: "u1", SummaryText: "sum", Status: "active"}
	keptShare := model.MessageShare{ID: "sh1", Token: "tok", ConversationID: "c1", MessageIDs: `["u1"]`, CreatedBy: "u1"}
	keptReminder := model.Reminder{ID: "rem1", UserID: "u1", ConversationID: "c1", Content: "提醒", Deadline: base.Add(time.Hour), Status: "pending"}
	keptVersion := model.ContentVersion{ID: "cv1", EntityType: "message", EntityID: "u1", Version: 1, Snapshot: "{}"}
	for _, row := range []any{&keptArtifact, &keptSummary, &keptShare, &keptReminder, &keptVersion} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
	st := model.PostProcessState{
		Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c1",
		Cursor: EncodeMessageCursor(targetTime, "z-a3"), Revision: 0,
	}
	if err := f.db.Create(&st).Error; err != nil {
		t.Fatal(err)
	}

	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c1", MessageID: "u2"}); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	vis := f.visibleMessages("c1")
	if len(vis) != 5 {
		t.Fatalf("visible after rewind = %d: %+v", len(vis), vis)
	}
	for i, want := range []string{"u1", "a1", "tool1", "a2", "a-same"} {
		if vis[i].ID != want {
			t.Fatalf("visible[%d]=%s want %s", i, vis[i].ID, want)
		}
	}
	for _, id := range []string{"u2", "z-a3"} {
		if m, _ := f.msgRepo.GetByIDAnyStatus(f.ctx, id); m == nil || m.Status != model.MsgStatusDeleted {
			t.Fatalf("target/tail message %s should be status=2: %+v", id, m)
		}
	}
	if m, _ := f.msgRepo.GetByIDAnyStatus(f.ctx, "old-del"); m == nil || m.Status != model.MsgStatusDeleted {
		t.Fatal("already deleted message status mutated")
	}
	if m, _ := f.msgRepo.GetByIDAnyStatus(f.ctx, "c2m1"); m == nil || m.Status != model.MsgStatusNormal {
		t.Fatal("other conversation message must not be touched")
	}
	var c1Comps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", "c1").Order("id ASC").Find(&c1Comps)
	if len(c1Comps) != 1 || c1Comps[0].ID != "keep1" {
		t.Fatalf("compactions after user rewind wrong (through >= target deleted): %+v", c1Comps)
	}
	if got, _ := f.compRepo.LatestByConversation(f.ctx, "c2"); got == nil || got.ID != "c2comp" {
		t.Fatal("other conversation compaction must remain")
	}
	var c1Plans, c2Plans int64
	f.db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", "c1").Count(&c1Plans)
	f.db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", "c2").Count(&c2Plans)
	if c1Plans != 0 || c2Plans != 1 {
		t.Fatalf("plans after rewind: c1=%d c2=%d", c1Plans, c2Plans)
	}
	var stAfter model.PostProcessState
	if err := f.db.Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", "c1").First(&stAfter).Error; err != nil {
		t.Fatal(err)
	}
	wantCursor := EncodeMessageCursor(base, "u1")
	if stAfter.Cursor != wantCursor || stAfter.Revision != 1 {
		t.Fatalf("rewind state wrong: cursor=%q want=%q rev=%d", stAfter.Cursor, wantCursor, stAfter.Revision)
	}
	for name, modelDest := range map[string]any{"artifact": &model.Artifact{}, "summary": &model.ConversationSummary{}, "share": &model.MessageShare{}, "reminder": &model.Reminder{}, "version": &model.ContentVersion{}} {
		var n int64
		f.db.Model(modelDest).Count(&n)
		if n != 1 {
			t.Fatalf("%s should be retained, count=%d", name, n)
		}
	}
	var worker model.Conversation
	if err := f.db.Where("id = ?", "worker-child").First(&worker).Error; err != nil {
		t.Fatalf("worker child conversation must be retained: %v", err)
	}
	if m, _ := f.msgRepo.GetByIDAnyStatus(f.ctx, "w1"); m == nil || m.Status != model.MsgStatusNormal {
		t.Fatal("worker child message must remain normal")
	}

	// user 目标重复 rewind：目标已不可见 → 400 边界错误，不再幂等成功/revision 递增。
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c1", MessageID: "u2"}); !errors.Is(err, ErrMessageBoundary) {
		t.Fatalf("repeat rewind hidden user target want ErrMessageBoundary, got %v", err)
	}
	if got := f.visibleMessages("c1"); len(got) != 5 {
		t.Fatalf("repeat rewind changed visible count: %d", len(got))
	}
	var c1Comps2 []model.ConversationCompaction
	f.db.Where("conversation_id = ?", "c1").Find(&c1Comps2)
	if len(c1Comps2) != 1 {
		t.Fatalf("repeat rewind changed compactions: %+v", c1Comps2)
	}
	var stAfter2 model.PostProcessState
	f.db.Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", "c1").First(&stAfter2)
	if stAfter2.Cursor != wantCursor || stAfter2.Revision != 1 {
		t.Fatalf("repeat rewind must not mutate state: cursor=%q rev=%d", stAfter2.Cursor, stAfter2.Revision)
	}
}

func TestRewindConversation_CursorRulesAndBoundaries(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	setupConv := func(convID string, convExtra string) {
		if convExtra == "" {
			convExtra = "{}"
		}
		f.seedConv(model.Conversation{ID: convID, UserID: "u1", Title: convID, Extra: convExtra})
		f.seedMsg(model.Message{ID: convID + "-u1", ConversationID: convID, UserID: "u1", Role: "user", Content: "q1", CreatedAt: base})
		f.seedMsg(model.Message{ID: convID + "-a1", ConversationID: convID, UserID: "u1", Role: "assistant", Content: "a1", CreatedAt: base.Add(time.Second)})
		f.seedMsg(model.Message{ID: convID + "-u2", ConversationID: convID, UserID: "u1", Role: "user", Content: "q2", CreatedAt: base.Add(2 * time.Second)})
		f.seedMsg(model.Message{ID: convID + "-u3", ConversationID: convID, UserID: "u1", Role: "user", Content: "q3", CreatedAt: base.Add(3 * time.Second)})
	}
	seedState := func(convID, cursor string, rev int64) {
		if err := f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: convID, Cursor: cursor, Revision: rev}).Error; err != nil {
			t.Fatal(err)
		}
	}
	loadState := func(convID string) model.PostProcessState {
		var st model.PostProcessState
		if err := f.db.Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", convID).First(&st).Error; err != nil {
			t.Fatalf("load state %s: %v", convID, err)
		}
		return st
	}

	// 1) 缺失建行 revision=1；目标为 assistant（仅 API 兼容）保持 inclusive：保留目标、隐藏其后；游标指向 ≤ 目标最后一条 user（u1）。
	setupConv("c-missing", "")
	for _, cp := range []model.ConversationCompaction{
		{ID: "c-missing-cp-keep", ConversationID: "c-missing", Summary: "before", ThroughMsgID: "c-missing-u1", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: base},
		{ID: "c-missing-cp-target", ConversationID: "c-missing", Summary: "target", ThroughMsgID: "c-missing-a1", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: base.Add(time.Second)},
		{ID: "c-missing-cp-after", ConversationID: "c-missing", Summary: "after", ThroughMsgID: "c-missing-u2", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: base.Add(2 * time.Second)},
	} {
		if err := f.db.Create(&cp).Error; err != nil {
			t.Fatal(err)
		}
	}
	wantA1 := EncodeMessageCursor(base, "c-missing-u1")
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-missing", MessageID: "c-missing-a1"}); err != nil {
		t.Fatalf("rewind missing state: %v", err)
	}
	if st := loadState("c-missing"); st.Cursor != wantA1 || st.Revision != 1 {
		t.Fatalf("missing state rewind wrong: %+v want cursor=%q", st, wantA1)
	}
	if vis := f.visibleMessages("c-missing"); len(vis) != 2 || vis[1].ID != "c-missing-a1" {
		t.Fatalf("rewind at assistant should keep target and hide later messages, visible=%+v", vis)
	}
	var assistantComps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", "c-missing").Order("id ASC").Find(&assistantComps)
	if len(assistantComps) != 2 || assistantComps[0].ID != "c-missing-cp-keep" || assistantComps[1].ID != "c-missing-cp-target" {
		t.Fatalf("assistant rewind compaction boundary wrong (through==target kept, >target deleted): %+v", assistantComps)
	}
	// 重复 rewind 同一 assistant 目标仍可成功（目标仍可见），revision 继续 bump。
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-missing", MessageID: "c-missing-a1"}); err != nil {
		t.Fatalf("repeat assistant rewind should succeed: %v", err)
	}
	if st := loadState("c-missing"); st.Cursor != wantA1 || st.Revision != 2 {
		t.Fatalf("repeat assistant rewind state wrong: %+v", st)
	}

	// 2) 损坏游标修复 + revision+1；user 目标 exclusive，游标严格早于目标（u1，不含目标 u2）。
	setupConv("c-corrupt", "")
	seedState("c-corrupt", "not-a-cursor", 7)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-corrupt", MessageID: "c-corrupt-u2"}); err != nil {
		t.Fatal(err)
	}
	wantBeforeU2 := EncodeMessageCursor(base, "c-corrupt-u1")
	if st := loadState("c-corrupt"); st.Cursor != wantBeforeU2 || st.Revision != 8 {
		t.Fatalf("corrupt cursor repair wrong: %+v", st)
	}
	if vis := f.visibleMessages("c-corrupt"); len(vis) != 2 || vis[0].ID != "c-corrupt-u1" || vis[1].ID != "c-corrupt-a1" {
		t.Fatalf("user rewind should hide target and tail: %+v", vis)
	}

	// 3) 游标 > 目标 → 回退到目标安全游标（user 目标严格早于目标），revision+1
	setupConv("c-after", "")
	seedState("c-after", EncodeMessageCursor(base.Add(3*time.Second), "c-after-u3"), 3)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-after", MessageID: "c-after-u2"}); err != nil {
		t.Fatal(err)
	}
	wantAfter := EncodeMessageCursor(base, "c-after-u1")
	if st := loadState("c-after"); st.Cursor != wantAfter || st.Revision != 4 {
		t.Fatalf("after-target cursor fallback wrong: %+v", st)
	}

	// 4) 游标严格早于 user 目标 → 保持原游标，仍 bump revision
	setupConv("c-before", "")
	keepCursor := EncodeMessageCursor(base, "c-before-u1")
	seedState("c-before", keepCursor, 5)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-before", MessageID: "c-before-u2"}); err != nil {
		t.Fatal(err)
	}
	if st := loadState("c-before"); st.Cursor != keepCursor || st.Revision != 6 {
		t.Fatalf("before-target cursor should stay and bump: %+v", st)
	}

	// 5) 空游标保持空，仍 bump revision
	setupConv("c-empty-cursor", "")
	seedState("c-empty-cursor", "", 9)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-empty-cursor", MessageID: "c-empty-cursor-u2"}); err != nil {
		t.Fatal(err)
	}
	if st := loadState("c-empty-cursor"); st.Cursor != "" || st.Revision != 10 {
		t.Fatalf("empty cursor should stay empty and bump: %+v", st)
	}

	// 6) 无痕会话允许 rewind；user 目标自身也隐藏
	setupConv("c-eph", `{"ephemeral":true}`)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-eph", MessageID: "c-eph-u2"}); err != nil {
		t.Fatalf("ephemeral rewind should be allowed: %v", err)
	}
	if vis := f.visibleMessages("c-eph"); len(vis) != 2 || vis[1].ID != "c-eph-a1" {
		t.Fatalf("ephemeral user rewind visible = %+v, want u1+a1", vis)
	}

	// 7) user 目标为最后一条可见消息：隐藏目标本身，保留更早历史；游标严格早于目标（u2）。
	setupConv("c-last", "")
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-last", MessageID: "c-last-u3"}); err != nil {
		t.Fatalf("last-message user rewind should succeed: %v", err)
	}
	if vis := f.visibleMessages("c-last"); len(vis) != 3 || vis[2].ID != "c-last-u2" {
		t.Fatalf("last-message user rewind visible wrong: %+v", vis)
	}
	if st := loadState("c-last"); st.Cursor != EncodeMessageCursor(base.Add(2*time.Second), "c-last-u2") || st.Revision != 1 {
		t.Fatalf("last-message user rewind state wrong: %+v", st)
	}

	// 8) 旧游标恰好等于 user 目标 → 指向已隐藏目标，必须回退到严格早于目标的 u1。
	setupConv("c-equal", "")
	seedState("c-equal", EncodeMessageCursor(base.Add(2*time.Second), "c-equal-u2"), 2)
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-equal", MessageID: "c-equal-u2"}); err != nil {
		t.Fatal(err)
	}
	if st := loadState("c-equal"); st.Cursor != EncodeMessageCursor(base, "c-equal-u1") || st.Revision != 3 {
		t.Fatalf("cursor equal user target should fall back before target: %+v", st)
	}

	// 9) 目标是首条 user 消息：隐藏后 0 条可见，profile 游标为空串。
	setupConv("c-first", "")
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "c-first", MessageID: "c-first-u1"}); err != nil {
		t.Fatal(err)
	}
	if vis := f.visibleMessages("c-first"); len(vis) != 0 {
		t.Fatalf("rewind to first user should leave 0 visible, got %+v", vis)
	}
	if st := loadState("c-first"); st.Cursor != "" || st.Revision != 1 {
		t.Fatalf("first-user rewind cursor should be empty: %+v", st)
	}
}

func TestRewindConversation_Errors(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "src", Extra: "{}"})
	f.seedConv(model.Conversation{ID: "src-archived", UserID: "u1", Title: "a", IsDeleted: true, Extra: "{}"})
	parent := "p"
	f.seedConv(model.Conversation{ID: "src-child", UserID: "u1", Title: "c", ParentID: &parent, Extra: "{}"})
	f.seedConv(model.Conversation{ID: "src-run", UserID: "u1", Title: "r", Extra: "{}"})
	f.seedConv(model.Conversation{ID: "src-other", UserID: "u1", Title: "o", Extra: "{}"})
	f.seedConv(model.Conversation{ID: "other-user", UserID: "u2", Title: "ou", Extra: "{}"})

	rows := []model.Message{
		{ID: "u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "1", CreatedAt: base},
		{ID: "a1", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)},
		{ID: "badA", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "3", ToolCallsJSON: strPtrFR(`[{"id":"c"}]`), CreatedAt: base.Add(2 * time.Second)},
		{ID: "delU", ConversationID: "src", UserID: "u1", Role: "user", Content: "4", Status: model.MsgStatusDeleted, CreatedAt: base.Add(3 * time.Second)},
		{ID: "intU", ConversationID: "src", UserID: "u1", Role: "user", Content: "5", IsInternal: true, CreatedAt: base.Add(4 * time.Second)},
		{ID: "toolM", ConversationID: "src", UserID: "u1", Role: "tool", Content: "6", CreatedAt: base.Add(5 * time.Second)},
		{ID: "badJSONA", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "7", ToolCallsJSON: strPtrFR("{bad"), CreatedAt: base.Add(6 * time.Second)},
		{ID: "arch", ConversationID: "src-archived", UserID: "u1", Role: "user", Content: "x", CreatedAt: base},
		{ID: "child", ConversationID: "src-child", UserID: "u1", Role: "user", Content: "x", CreatedAt: base},
		{ID: "run", ConversationID: "src-run", UserID: "u1", Role: "user", Content: "x", CreatedAt: base},
		{ID: "otherConv", ConversationID: "src-other", UserID: "u1", Role: "user", Content: "x", CreatedAt: base},
		{ID: "otherUserMsg", ConversationID: "other-user", UserID: "u2", Role: "user", Content: "x", CreatedAt: base},
	}
	for _, m := range rows {
		f.seedMsg(m)
	}
	// 非法 tool_calls JSON 的 assistant 允许通过（放行边界）
	if err := f.convRepo.RewindConversation(f.ctx, RewindInput{UserID: "u1", ConversationID: "src", MessageID: "badJSONA"}); err != nil {
		t.Fatalf("rewind invalid tool_calls assistant should be allowed: %v", err)
	}
	f.seedConv(model.Conversation{ID: "src-fresh", UserID: "u1", Title: "f", Extra: "{}"})
	f.seedMsg(model.Message{ID: "freshU", ConversationID: "src-fresh", UserID: "u1", Role: "user", Content: "x", CreatedAt: base})
	token := f.runtime.Register("src-run")
	defer f.runtime.Unregister("src-run", token)

	cases := []struct {
		name string
		in   RewindInput
		want error
	}{
		{"empty conv id", RewindInput{UserID: "u1", MessageID: "freshU"}, ErrConversationNotFound},
		{"empty user", RewindInput{ConversationID: "src-fresh", MessageID: "freshU"}, ErrConversationNotFound},
		{"empty msg id", RewindInput{UserID: "u1", ConversationID: "src-fresh", MessageID: "  "}, ErrMessageBoundary},
		{"missing conv", RewindInput{UserID: "u1", ConversationID: "nope", MessageID: "freshU"}, ErrConversationNotFound},
		{"forbidden", RewindInput{UserID: "u1", ConversationID: "other-user", MessageID: "otherUserMsg"}, ErrConversationForbidden},
		{"archived", RewindInput{UserID: "u1", ConversationID: "src-archived", MessageID: "arch"}, ErrConversationArchived},
		{"child", RewindInput{UserID: "u1", ConversationID: "src-child", MessageID: "child"}, ErrConversationNotTopLevel},
		{"running", RewindInput{UserID: "u1", ConversationID: "src-run", MessageID: "run"}, ErrConversationRunning},
		{"missing message", RewindInput{UserID: "u1", ConversationID: "src-fresh", MessageID: "otherConv"}, ErrMessageNotFound},
		{"message other conversation", RewindInput{UserID: "u1", ConversationID: "src-fresh", MessageID: "otherUserMsg"}, ErrMessageNotFound},
		{"deleted message", RewindInput{UserID: "u1", ConversationID: "src", MessageID: "delU"}, ErrMessageBoundary},
		{"internal message", RewindInput{UserID: "u1", ConversationID: "src", MessageID: "intU"}, ErrMessageBoundary},
		{"tool role", RewindInput{UserID: "u1", ConversationID: "src", MessageID: "toolM"}, ErrMessageBoundary},
		{"assistant with tool calls", RewindInput{UserID: "u1", ConversationID: "src", MessageID: "badA"}, ErrMessageBoundary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := f.convRepo.RewindConversation(f.ctx, tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}

func TestConversationRuntime_RuntimeAndTokens(t *testing.T) {
	rt := NewConversationRuntime()
	// 同一会话 opLock 串行
	unlock := rt.Lock("c1")
	acquired := make(chan struct{})
	go func() {
		u2 := rt.Lock("c1")
		close(acquired)
		u2()
	}()
	select {
	case <-acquired:
		t.Fatal("second Lock should block until first unlock")
	case <-time.After(20 * time.Millisecond):
	}
	unlock()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second Lock should proceed after unlock")
	}

	// LockIDs 去重、按序获取、全部释放后可再获取
	ids := []string{"b", "a", "b", "", "a"}
	rel := rt.LockIDs(ids)
	done := make(chan struct{})
	rel2 := make(chan struct{})
	go func() {
		r := rt.LockIDs([]string{"a", "b"})
		close(rel2)
		close(done)
		r()
	}()
	select {
	case <-done:
		t.Fatal("LockIDs should block on held locks")
	case <-time.After(20 * time.Millisecond):
	}
	rel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("LockIDs should proceed after release")
	}
	_ = rel2

	// 多 token chat 登记与 Stop
	if rt.IsRunning("c") || rt.Stop("c") {
		t.Fatal("empty runtime should not be running and Stop false")
	}
	ch1 := rt.Register("c")
	if !rt.IsRunning("c") {
		t.Fatal("IsRunning should be true after Register")
	}
	ch2 := rt.Register("c")
	select {
	case <-ch1:
	default:
		t.Fatal("Register should cancel previous token channel")
	}
	if !rt.IsRunning("c") {
		t.Fatal("IsRunning should stay true until all tokens unregister")
	}
	if !rt.Stop("c") {
		t.Fatal("Stop should return true when tokens exist")
	}
	select {
	case <-ch2:
	default:
		t.Fatal("Stop should close all token channels")
	}
	// 旧 token 仍登记直到 Unregister；重复 Stop 仍 true（集合非空）
	if !rt.Stop("c") || !rt.IsRunning("c") {
		t.Fatal("Stop repeated should return true while tokens registered")
	}
	rt.Unregister("c", ch1)
	if !rt.IsRunning("c") {
		t.Fatal("IsRunning should remain true while old token registered")
	}
	rt.Unregister("c", ch2)
	if rt.IsRunning("c") || rt.Stop("c") {
		t.Fatal("after all unregister: not running and Stop false")
	}
	rt.Unregister("c", ch2) // 重复 Unregister no-op
	rt.Unregister("missing", ch1)
	// 注册新 token 不受旧 token 影响
	ch3 := rt.Register("c")
	select {
	case <-ch3:
		t.Fatal("new channel must be open")
	default:
	}
	rt.Unregister("c", ch3)
}

func TestPostProcessStateRepo_RevisionCAS(t *testing.T) {
	f := setupFR(t)
	at := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)

	// 行不存在：SaveSuccessIfRevision 首次 INSERT revision=1
	ok, err := f.stateRepo.SaveSuccessIfRevision(f.ctx, "profile_extract", "conversation", "c1", PostProcessStateSnapshot{Exists: false}, "cur1", at)
	if err != nil || !ok {
		t.Fatalf("first success insert: ok=%v err=%v", ok, err)
	}
	st, _ := f.stateRepo.Get(f.ctx, "profile_extract", "conversation", "c1")
	if st == nil || st.Cursor != "cur1" || st.Revision != 1 || st.LastError != "" {
		t.Fatalf("first success row wrong: %+v", st)
	}
	// 快照说不存在但行已存在 → ON CONFLICT DO NOTHING false
	ok, err = f.stateRepo.SaveSuccessIfRevision(f.ctx, "profile_extract", "conversation", "c1", PostProcessStateSnapshot{Exists: false}, "cur-race", at)
	if err != nil || ok {
		t.Fatalf("duplicate insert should no-op: ok=%v err=%v", ok, err)
	}
	// CAS 正确 revision → 更新并 revision+1
	ok, err = f.stateRepo.SaveSuccessIfRevision(f.ctx, "profile_extract", "conversation", "c1", PostProcessStateSnapshot{Exists: true, Revision: 1}, "cur2", at)
	if err != nil || !ok {
		t.Fatalf("cas update: ok=%v err=%v", ok, err)
	}
	st, _ = f.stateRepo.Get(f.ctx, "profile_extract", "conversation", "c1")
	if st.Cursor != "cur2" || st.Revision != 2 {
		t.Fatalf("cas updated row wrong: %+v", st)
	}
	// stale revision → false，不改行
	ok, err = f.stateRepo.SaveSuccessIfRevision(f.ctx, "profile_extract", "conversation", "c1", PostProcessStateSnapshot{Exists: true, Revision: 1}, "cur-stale", at)
	if err != nil || ok {
		t.Fatalf("stale cas should be false: ok=%v err=%v", ok, err)
	}
	st, _ = f.stateRepo.Get(f.ctx, "profile_extract", "conversation", "c1")
	if st.Cursor != "cur2" || st.Revision != 2 {
		t.Fatalf("stale cas mutated row: %+v", st)
	}

	// SaveErrorIfRevision：行不存在首次建行 revision=1 且游标空、错误按 rune 截断
	longErr := strings.Repeat("错", PostProcessLastErrorMaxRunes+10)
	ok, err = f.stateRepo.SaveErrorIfRevision(f.ctx, "event_assemble", "user", "u1", PostProcessStateSnapshot{Exists: false}, longErr, at)
	if err != nil || !ok {
		t.Fatalf("first error insert: ok=%v err=%v", ok, err)
	}
	stE, _ := f.stateRepo.Get(f.ctx, "event_assemble", "user", "u1")
	if stE == nil || stE.Revision != 1 || stE.Cursor != "" || len([]rune(stE.LastError)) != PostProcessLastErrorMaxRunes {
		t.Fatalf("first error row wrong: rev=%d cursor=%q errLen=%d", stE.Revision, stE.Cursor, len([]rune(stE.LastError)))
	}
	// 行存在：写 last_error 不改 cursor，revision+1
	f.db.Model(&model.PostProcessState{}).Where("consumer = ? AND scope_type = ? AND scope_id = ?", "event_assemble", "user", "u1").Update("cursor", "keep-cursor")
	ok, err = f.stateRepo.SaveErrorIfRevision(f.ctx, "event_assemble", "user", "u1", PostProcessStateSnapshot{Exists: true, Revision: 1}, "boom", at)
	if err != nil || !ok {
		t.Fatalf("error cas update: ok=%v err=%v", ok, err)
	}
	stE, _ = f.stateRepo.Get(f.ctx, "event_assemble", "user", "u1")
	if stE.Cursor != "keep-cursor" || stE.LastError != "boom" || stE.Revision != 2 {
		t.Fatalf("error cas update row wrong: %+v", stE)
	}
	// stale revision → false
	ok, err = f.stateRepo.SaveErrorIfRevision(f.ctx, "event_assemble", "user", "u1", PostProcessStateSnapshot{Exists: true, Revision: 1}, "stale", at)
	if err != nil || ok {
		t.Fatalf("stale error cas should be false: ok=%v err=%v", ok, err)
	}
	// 再次失败后 SaveSuccess CAS 正确推进并清空 last_error
	ok, err = f.stateRepo.SaveSuccessIfRevision(f.ctx, "event_assemble", "user", "u1", PostProcessStateSnapshot{Exists: true, Revision: 2}, "next", at)
	if err != nil || !ok {
		t.Fatalf("success after error: ok=%v err=%v", ok, err)
	}
	stE, _ = f.stateRepo.Get(f.ctx, "event_assemble", "user", "u1")
	if stE.Cursor != "next" || stE.LastError != "" || stE.Revision != 3 {
		t.Fatalf("success-after-error row wrong: %+v", stE)
	}
}

func TestPostProcessStateRepo_SaveRewindProfileStateTx(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	at := base.Add(time.Hour)
	want := EncodeMessageCursor(base, "t")

	run := func(convID string) {
		t.Helper()
		tx := f.db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		if err := f.stateRepo.SaveRewindProfileStateTx(tx, convID, want, base, "t", at); err != nil {
			tx.Rollback()
			t.Fatalf("SaveRewindProfileStateTx %s: %v", convID, err)
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
	}
	get := func(convID string) model.PostProcessState {
		var st model.PostProcessState
		if err := f.db.Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", convID).First(&st).Error; err != nil {
			t.Fatalf("get state %s: %v", convID, err)
		}
		return st
	}

	// 行缺失 → 建行 revision=1
	run("c-missing")
	if st := get("c-missing"); st.Cursor != want || st.Revision != 1 {
		t.Fatalf("missing state wrong: %+v", st)
	}
	// 损坏游标 → 修复且 revision+1
	f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c-corrupt", Cursor: "bad", Revision: 5})
	run("c-corrupt")
	if st := get("c-corrupt"); st.Cursor != want || st.Revision != 6 {
		t.Fatalf("corrupt repair wrong: %+v", st)
	}
	// 游标 > 目标 → 回退且 revision+1
	f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c-after", Cursor: EncodeMessageCursor(base.Add(time.Second), "late"), Revision: 2})
	run("c-after")
	if st := get("c-after"); st.Cursor != want || st.Revision != 3 {
		t.Fatalf("after fallback wrong: %+v", st)
	}
	// 游标 <= 目标 → 保持且 revision+1
	early := EncodeMessageCursor(base.Add(-time.Hour), "early")
	f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c-before", Cursor: early, Revision: 4})
	run("c-before")
	if st := get("c-before"); st.Cursor != early || st.Revision != 5 {
		t.Fatalf("before keep wrong: %+v", st)
	}
	// 空游标保持空且 revision+1
	f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c-empty", Cursor: "", Revision: 1})
	run("c-empty")
	if st := get("c-empty"); st.Cursor != "" || st.Revision != 2 {
		t.Fatalf("empty keep wrong: %+v", st)
	}
	// 同一坐标但 ID 较小/较大：ID 决定严格比较（同毫秒）
	f.db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c-sameid", Cursor: EncodeMessageCursor(base, "s"), Revision: 1})
	run("c-sameid") // 目标 ID "t" > "s" → 游标 <= 目标，保持
	if st := get("c-sameid"); st.Cursor != EncodeMessageCursor(base, "s") || st.Revision != 2 {
		t.Fatalf("same-ms earlier cursor should stay: %+v", st)
	}
}

func TestForkConversation_LegacyEmptyXMLKeepsEmptyWithoutMarker(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 18, 30, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "src", Extra: "{}"})
	emptyXML := ""
	f.seedMsg(model.Message{ID: "u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "q", XMLContext: &emptyXML, Extra: strPtrFR("{}"), CreatedAt: base})
	f.seedMsg(model.Message{ID: "u2", ConversationID: "src", UserID: "u1", Role: "user", Content: "q2", XMLContext: nil, Extra: nil, CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "a3", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "ok", CreatedAt: base.Add(2 * time.Second)})
	conv, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "a3"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	cp := f.messages(conv.ID)
	if len(cp) != 3 {
		t.Fatalf("copied count = %d", len(cp))
	}
	// 原 XML 为空（空串或 NULL）：保持空、不写 marker、extra 原样
	if cp[0].XMLContext != nil && *cp[0].XMLContext != "" {
		t.Fatalf("empty XML should remain empty: %q", *cp[0].XMLContext)
	}
	if cp[0].Extra == nil || hasKeyFR(t, cp[0].Extra, forkLegacyReplayKey) {
		t.Fatalf("empty XML must not write marker: %v", cp[0].Extra)
	}
	if cp[1].XMLContext != nil || cp[1].Extra != nil {
		t.Fatalf("nil XML/extra should stay nil: xml=%v extra=%v", cp[1].XMLContext, cp[1].Extra)
	}
}

func TestForkConversation_UserBoundaryExclusive(t *testing.T) {
	f := setupFR(t)
	base := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)

	// 用例 1：user2 边界只复制严格早于 user2 的可见消息，不含 user2/assistant2。
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: "{}"})
	for _, m := range []model.Message{
		{ID: "u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "问1", CreatedAt: base},
		{ID: "a1", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "答1", CreatedAt: base.Add(time.Second)},
		{ID: "u2", ConversationID: "src", UserID: "u1", Role: "user", Content: "问2", CreatedAt: base.Add(2 * time.Second)},
		{ID: "a2", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "答2", CreatedAt: base.Add(3 * time.Second)},
	} {
		f.seedMsg(m)
	}
	conv, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "src", MessageID: "u2"})
	if err != nil {
		t.Fatalf("fork at user2: %v", err)
	}
	if conv.ForkedFromMsgID == nil || *conv.ForkedFromMsgID != "u2" {
		t.Fatalf("forked_from_message_id must record target: %+v", conv)
	}
	cp := f.messages(conv.ID)
	if len(cp) != 2 || cp[0].Content != "问1" || cp[1].Content != "答1" {
		t.Fatalf("user boundary copy wrong: %+v", cp)
	}
	for _, m := range cp {
		if m.ID == "u2" || m.ID == "a2" || m.Content == "问2" || m.Content == "答2" {
			t.Fatalf("target user message or later must not be copied: %+v", m)
		}
	}
	st, err := f.stateRepo.Get(f.ctx, "profile_extract", "conversation", conv.ID)
	if err != nil || st == nil {
		t.Fatalf("profile state missing: %+v err=%v", st, err)
	}
	coord, err := DecodeMessageCursor(st.Cursor)
	if err != nil || coord.ID != cp[0].ID || !coord.Time.Equal(base) {
		t.Fatalf("profile cursor should point to copied user1: %q coord=%+v err=%v", st.Cursor, coord, err)
	}

	// 用例 2：目标为源首条 user 且之前无任何消息 → 0 条消息空会话，profile 游标空串。
	f.seedConv(model.Conversation{ID: "first", UserID: "u1", Title: "首条", Extra: "{}"})
	f.seedMsg(model.Message{ID: "f-u1", ConversationID: "first", UserID: "u1", Role: "user", Content: "第一条", CreatedAt: base})
	f.seedMsg(model.Message{ID: "f-a1", ConversationID: "first", UserID: "u1", Role: "assistant", Content: "回答", CreatedAt: base.Add(time.Second)})
	empty, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "first", MessageID: "f-u1"})
	if err != nil {
		t.Fatalf("fork first user: %v", err)
	}
	if got := f.messages(empty.ID); len(got) != 0 {
		t.Fatalf("first user fork should have 0 messages, got %d: %+v", len(got), got)
	}
	st2, err := f.stateRepo.Get(f.ctx, "profile_extract", "conversation", empty.ID)
	if err != nil || st2 == nil || st2.Cursor != "" || st2.Revision != 0 {
		t.Fatalf("empty fork profile state wrong: %+v err=%v", st2, err)
	}

	// 用例 3：目标 user 之前有 system/internal 等前置可见行 → 仍复制这些行（0 条仅在之前无任何可见消息时成立）。
	f.seedConv(model.Conversation{ID: "pre", UserID: "u1", Title: "前置", Extra: "{}"})
	f.seedMsg(model.Message{ID: "p-sys", ConversationID: "pre", UserID: "u1", Role: "system", Content: "sys", CreatedAt: base})
	f.seedMsg(model.Message{ID: "p-int", ConversationID: "pre", UserID: "u1", Role: "assistant", Content: "int", IsInternal: true, CreatedAt: base.Add(time.Millisecond)})
	f.seedMsg(model.Message{ID: "p-u1", ConversationID: "pre", UserID: "u1", Role: "user", Content: "问", CreatedAt: base.Add(2 * time.Millisecond)})
	pre, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "pre", MessageID: "p-u1"})
	if err != nil {
		t.Fatalf("fork with prefix rows: %v", err)
	}
	preCP := f.messages(pre.ID)
	if len(preCP) != 2 || preCP[0].Content != "sys" || preCP[1].Content != "int" {
		t.Fatalf("prefix rows before target user must be copied: %+v", preCP)
	}
	st3, err := f.stateRepo.Get(f.ctx, "profile_extract", "conversation", pre.ID)
	if err != nil || st3 == nil || st3.Cursor != "" {
		t.Fatalf("no copied user → empty profile cursor, got %+v err=%v", st3, err)
	}

	// 用例 4：user 边界下 compaction through 指向目标 user → 跳过复制。
	f.seedConv(model.Conversation{ID: "cp", UserID: "u1", Title: "压缩", Extra: "{}"})
	f.seedMsg(model.Message{ID: "cp-1", ConversationID: "cp", UserID: "u1", Role: "user", Content: "1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "cp-2", ConversationID: "cp", UserID: "u1", Role: "assistant", Content: "2", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "cp-3", ConversationID: "cp", UserID: "u1", Role: "user", Content: "3", CreatedAt: base.Add(2 * time.Second)})
	if err := f.db.Create(&model.ConversationCompaction{ID: "cp-c", ConversationID: "cp", Summary: "s", ThroughMsgID: "cp-3", TriggerMode: "manual", Model: "m", CreatedAt: base.Add(3 * time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	cpConv, err := f.convRepo.ForkConversation(f.ctx, ForkInput{UserID: "u1", ConversationID: "cp", MessageID: "cp-3"})
	if err != nil {
		t.Fatalf("fork cp: %v", err)
	}
	var cpComps []model.ConversationCompaction
	f.db.Where("conversation_id = ?", cpConv.ID).Find(&cpComps)
	if len(cpComps) != 0 {
		t.Fatalf("compaction through target user must be skipped: %+v", cpComps)
	}
}
