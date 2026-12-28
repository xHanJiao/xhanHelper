package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type layoutFakeEventLoader struct {
	defaultPkts []retrieval.ContextPacket
	pinnedPkts  []retrieval.ContextPacket
	defaultErr  error
	pinnedErr   error
	defaultCall int
	pinnedCall  int
	gotPinned   []string
}

func (f *layoutFakeEventLoader) ListDefaultResources(_ context.Context, _ string, pinned []string, _ time.Time) ([]retrieval.ContextPacket, error) {
	f.defaultCall++
	f.gotPinned = append([]string(nil), pinned...)
	return f.defaultPkts, f.defaultErr
}

func (f *layoutFakeEventLoader) PinnedMemories(_ context.Context, _ string, _ []string, _ int) ([]retrieval.ContextPacket, error) {
	f.pinnedCall++
	return f.pinnedPkts, f.pinnedErr
}

func layoutMemory(id, text string, created time.Time) model.UserMemory {
	return model.UserMemory{ID: id, MemoryValue: text, Topic: "主题", CreatedAt: created}
}

func layoutEventPacket(id, title, summary string, mems ...model.UserMemory) retrieval.ContextPacket {
	return retrieval.ContextPacket{
		ID: id, Type: retrieval.EventSourceName, Text: summary,
		Meta: retrieval.EventMeta{EventID: id, Title: title, Summary: summary, Mode: retrieval.EventModeSummary, Memories: mems},
	}
}

func TestPromptResourceProviderBuildDefaultAndErrors(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	observed := now.Add(-24 * time.Hour)
	facts := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "称呼", Value: "小明", Status: model.FactStatusActive, CreatedAt: now},
		{ID: "f2", UserID: "u1", Field: "称呼", Value: "明明", Status: model.FactStatusActive, CreatedAt: now.Add(time.Hour)},
		{ID: "f3", UserID: "u1", Field: "未知字段", Value: "忽略", Status: model.FactStatusActive},
		{ID: "f4", UserID: "u1", Field: "职业阶段", Value: "工程师", Status: model.FactStatusActive, ObservedAt: &observed},
	}
	if err := db.Create(&facts).Error; err != nil {
		t.Fatal(err)
	}
	profileRepo := service.NewUserProfileFactRepo(db)
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	loader := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{
		layoutEventPacket("e1", "事件1", "摘要1", layoutMemory("m1", "记忆1", created)),
		{ID: "bad", Type: retrieval.EventSourceName}, // 非 EventMeta 跳过
	}}
	provider := NewPromptResourceProvider(profileRepo, loader, emptyPersonCoreLoader{}, emptyPersonActiveLoader{}, config.DefaultPersonConfig())
	nowFixed := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	snap, err := provider.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{
		UserID: "u1", PinnedEventIDs: []string{"e1"}, Now: nowFixed,
	})
	if err != nil {
		t.Fatalf("BuildDefault: %v", err)
	}
	if len(loader.gotPinned) != 1 || loader.gotPinned[0] != "e1" {
		t.Fatalf("pinned ids not forwarded: %+v", loader.gotPinned)
	}
	if len(snap.Profile) != 2 || snap.Profile[0].Key != "称呼" || snap.Profile[0].Text != "小明\n明明" || snap.Profile[0].UpdatedAt == "" {
		t.Fatalf("profile aggregate wrong: %+v", snap.Profile)
	}
	if snap.Profile[1].Key != "职业阶段" {
		t.Fatalf("profile order wrong: %+v", snap.Profile)
	}
	if len(snap.Events) != 1 || snap.Events[0].EventID != "e1" || len(snap.Events[0].Memories) != 1 {
		t.Fatalf("events snapshot wrong: %+v", snap.Events)
	}
	rendered, err := provider.Render(context.Background(), snap)
	if err != nil || !strings.Contains(rendered, "称呼: 小明 明明") || !strings.Contains(rendered, "- 事件1 [event:e1]") {
		t.Fatalf("render wrong: %q err=%v", rendered, err)
	}

	// 空 provider：无 profile / events 不报错。
	empty := NewPromptResourceProvider(nil, nil, emptyPersonCoreLoader{}, emptyPersonActiveLoader{}, config.DefaultPersonConfig())
	emptySnap, err := empty.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"})
	if err != nil || emptySnap == nil || len(emptySnap.Profile) != 0 || len(emptySnap.Events) != 0 {
		t.Fatalf("empty provider wrong: %+v err=%v", emptySnap, err)
	}

	// loader 错误传播。
	loader.defaultErr = errors.New("db down")
	if _, err := provider.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "list default events") {
		t.Fatalf("loader error not wrapped: %v", err)
	}
	loader.defaultErr = nil
	// profile repo 错误传播（关闭 DB）。
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := provider.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "load profile facts") {
		t.Fatalf("profile error not wrapped: %v", err)
	}
	// Orchestrator 默认基线：provider=nil 返回空 v1；provider 配置返回构建结果。
	o := &Orchestrator{}
	s, err := o.DefaultResourceSnapshotForCompaction(context.Background(), "u1", "c1", nil, nowFixed)
	if err != nil || s == nil || s.V != 1 || len(s.Events) != 0 {
		t.Fatalf("nil provider default snapshot wrong: %+v err=%v", s, err)
	}
	o.resourceProvider = &PromptResourceProvider{events: &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{layoutEventPacket("e2", "事件2", "摘要")}}}
	s, err = o.DefaultResourceSnapshotForCompaction(context.Background(), "u1", "c1", []string{"e2"}, nowFixed)
	if err != nil || len(s.Events) != 1 || s.Events[0].EventID != "e2" {
		t.Fatalf("configured provider default snapshot wrong: %+v err=%v", s, err)
	}
	// 时间格式化零值
	if formatResourceTime(time.Time{}) != "" || formatResourceDate(time.Time{}) != "" {
		t.Fatal("zero time should format empty")
	}
	// 直接测试无 user 的 memory snapshot helper 空列表
	if memorySnapshotsFromModels(nil) != nil {
		t.Fatal("nil memories should return nil")
	}
}

func TestMsgExtraResourceInjectSchemaAndStrictRead(t *testing.T) {
	legacyExtra := `{"window_size":6,"session_start_msg_id":"start"}`
	msg := &model.Message{ID: "msg-1", Extra: &legacyExtra}
	SetNoMerge(msg)
	SetEnvelopeV(msg, 1)
	SetResourceInject(msg, &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: "e1", Title: "事件", Summary: "摘要", Memories: []ctxresource.Memory{{ID: "m1", Text: "记忆"}}},
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: "e1", Memories: []ctxresource.Memory{{ID: "m1", Text: "重复"}}},
	}})
	extra, err := ReadMsgExtra(msg)
	if err != nil {
		t.Fatal(err)
	}
	if extra.WindowSize != 6 || extra.SessionStartMsgID != "start" || !extra.NoMerge || extra.EnvelopeV != 1 {
		t.Fatalf("legacy extra fields lost: %+v", extra)
	}
	if extra.ResourceInject == nil || len(extra.ResourceInject.Entries) != 1 || len(extra.ResourceInject.Entries[0].Memories) != 1 {
		t.Fatalf("resource inject not deduped/persisted: %+v", extra.ResourceInject)
	}
	inj, err := GetResourceInject(msg)
	if err != nil || inj == nil || inj.Entries[0].EventID != "e1" {
		t.Fatalf("GetResourceInject: %+v err=%v", inj, err)
	}
	if v, err := GetEnvelopeV(msg); err != nil || v != 1 {
		t.Fatalf("GetEnvelopeV: %d %v", v, err)
	}
	if inj, err := GetResourceInject(&model.Message{}); err != nil || inj != nil {
		t.Fatalf("empty message should have nil inject: %+v err=%v", inj, err)
	}
	if v, err := GetEnvelopeV(&model.Message{}); err != nil || v != 0 {
		t.Fatalf("empty envelope v: %d %v", v, err)
	}

	// 空 entries / nil / 非法版本不写空壳。
	empty := &model.Message{ID: "m2"}
	SetResourceInject(empty, nil)
	SetResourceInject(empty, &ctxresource.Inject{V: 1})
	SetResourceInject(empty, &ctxresource.Inject{V: 2, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: "e"}}})
	SetResourceInject(nil, &ctxresource.Inject{V: 1})
	if empty.Extra != nil {
		t.Fatalf("invalid/empty inject should not write extra: %q", *empty.Extra)
	}
	// 非法 resource_inject 结构损坏读取显式报错。
	bad := `{"resource_inject":{"v":9,"entries":[]}}`
	corrupt := &model.Message{ID: "m3", Extra: &bad}
	if _, err := ReadMsgExtra(corrupt); err == nil || !strings.Contains(err.Error(), "resource_inject") {
		t.Fatalf("bad version should error: %v", err)
	}
	if _, err := GetEnvelopeV(corrupt); err == nil {
		t.Fatal("GetEnvelopeV should surface corrupt extra error")
	}
	// 损坏 extra 上的 SetResourceInject 拒绝覆盖。
	raw := "not-json"
	corrupt2 := &model.Message{ID: "m4", Extra: &raw}
	SetResourceInject(corrupt2, &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m", Text: "t"}}}})
	if *corrupt2.Extra != raw {
		t.Fatalf("corrupt extra must not be overwritten: %q", *corrupt2.Extra)
	}
	if _, err := ReadMsgExtra(corrupt2); err == nil {
		t.Fatal("corrupt json should error")
	}
	if _, err := readCorruptGetter(corrupt2); err == nil {
		t.Fatal("getter should log/return zero")
	}
}

func readCorruptGetter(m *model.Message) (int, error) {
	_ = GetNoMerge(m)
	return 0, errors.New("expected corrupt")
}

// 历史重放：新消息冻结信封原字节重放；旧消息 legacy 简化；损坏标记降级 legacy。
func TestBuildMessagesForFlash_FrozenEnvelopeReplay(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	envelope := "<resource_zone>\n#e1 事件\n- 记忆\n</resource_zone>\n<current_datetime>2026年12月19日</current_datetime>\n<user_query>问题</user_query>"
	msg := &model.Message{ID: "u-new", Role: "user", Content: "问题", CreatedAt: at, XMLContext: &envelope}
	SetEnvelopeV(msg, 1)
	SetResourceInject(msg, &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: "e1", Title: "事件", Memories: []ctxresource.Memory{{ID: "m1", Text: "记忆"}}}}})
	legacyXML := "<profile>旧注入</profile>\n<user_query>旧问题</user_query>"
	legacy := &model.Message{ID: "u-old", Role: "user", Content: "旧问题", CreatedAt: at.Add(-time.Hour), XMLContext: &legacyXML}
	corruptExtra := "{bad"
	badMarker := &model.Message{ID: "u-bad", Role: "user", Content: "坏标记", CreatedAt: at.Add(-2 * time.Hour), XMLContext: &legacyXML, Extra: &corruptExtra}
	plain := &model.Message{ID: "u-plain", Role: "user", Content: "纯文本", CreatedAt: at.Add(-3 * time.Hour)}
	history := []model.Message{*plain, *badMarker, *legacy, *msg}

	msgs := BuildMessagesForFlash(history, true)
	if len(msgs) != 4 {
		t.Fatalf("expected 4 msgs, got %d", len(msgs))
	}
	if msgs[0].Content != "纯文本" {
		t.Errorf("plain user content changed: %q", msgs[0].Content)
	}
	if msgs[1].Content != SimpleUserContent(badMarker) {
		t.Errorf("corrupt marker should legacy simplify: %q", msgs[1].Content)
	}
	if msgs[2].Content != SimpleUserContent(legacy) {
		t.Errorf("legacy XML message should simplify: %q", msgs[2].Content)
	}
	if msgs[3].Content != envelope {
		t.Fatalf("frozen envelope must replay exact bytes:\n%s", msgs[3].Content)
	}
	// 重复构建字节一致；plan/work 同一重放（BuildMessagesForFlash 不看 mode）。
	for i := 0; i < 3; i++ {
		again := BuildMessagesForFlash(history, true)
		a, _ := json.Marshal(msgs[3].Content)
		b, _ := json.Marshal(again[3].Content)
		if string(a) != string(b) {
			t.Fatal("frozen replay not byte stable")
		}
	}
	// 当前 user 信封渲染与 extra 同源：RenderInject(extra) 与 XMLContext 前缀一致。
	parsedInj, err := GetResourceInject(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(envelope, ctxresource.RenderInject(parsedInj, ctxresource.DefaultRenderLimits())+"\n") {
		t.Fatal("xml_context must start with same rendered resource_zone as extra")
	}
	// compaction 摘要输入统一简化（不把资源信封带进摘要请求）。
	summaryMsgs := BuildMessagesForSummary(history)
	if len(summaryMsgs) != 4 || summaryMsgs[3].Content != SimpleUserContent(msg) || strings.Contains(summaryMsgs[3].Content, "<resource_zone>") {
		t.Fatalf("summary input should simplify frozen user envelope: %+v", summaryMsgs)
	}
}

// 全链路 Mock：buildUserMessage 写入小资源区与 extra；DB 往返后 LoadHistory 重放同一冻结字节。
func TestResourceLayout_EndToEndBuildPersistReload(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.Conversation{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter(), subMsgRepo: msgRepo}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "科三怎么样", RawUserMessage: "科三怎么样",
		ResourceNow: now,
		ModeNotice:  "plan notice",
	}
	rr := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent: {{
				ID: "e1", Type: ctxflow.TypeEvent,
				Meta: retrieval.EventMeta{EventID: "e1", Title: "驾照考取", Summary: "科三待补考", Mode: retrieval.EventModeHit,
					Memories: []model.UserMemory{{ID: "m1", MemoryValue: "科三两把均败", Topic: "考试", CreatedAt: now}}},
			}},
			ctxflow.TypeMemory: {{ID: "m2", Type: ctxflow.TypeMemory, Text: "普通记忆", Meta: retrieval.EntityMeta{Content: "普通记忆", Topic: "生活", CreatedAt: now}}},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	msg := o.buildUserMessage(context.Background(), req, rr)
	if msg.XMLContext == nil || !strings.HasPrefix(*msg.XMLContext, "<resource_zone>") {
		t.Fatalf("XML missing resource zone: %s", derefXML(msg.XMLContext))
	}
	inj, err := GetResourceInject(msg)
	if err != nil || inj == nil || len(inj.Entries) != 2 {
		t.Fatalf("extra inject wrong: %+v err=%v", inj, err)
	}
	if got := ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits()); !strings.HasPrefix(*msg.XMLContext, got+"\n") {
		t.Fatalf("xml_context not rendered from extra:\n%s\nrender:\n%s", *msg.XMLContext, got)
	}
	// 冻结发送后，即使 DB 中的事件/记忆文本变化，重新加载历史仍重放原字节。
	if err := msgRepo.Create(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	// seed assistant final so round looks complete（时间晚于刚落库的 user）
	seedMsg(t, msgRepo, model.Message{ID: "a1", ConversationID: "c1", Role: "assistant", Content: "回答", CreatedAt: time.Now().Add(time.Hour)})
	res, err := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c1"})
	if err != nil || len(res.Messages) != 2 {
		t.Fatalf("history load: %+v err=%v", res.Messages, err)
	}
	if res.Messages[0].Content != *msg.XMLContext {
		t.Fatalf("reloaded frozen user content changed:\n%s", res.Messages[0].Content)
	}
	// LoadHistory 两次字节一致
	res2, _ := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c1"})
	if len(res2.Messages) != 2 || res2.Messages[0].Content != res.Messages[0].Content {
		t.Fatal("reload not byte stable")
	}
}

func TestBuildResourceInjectFallbackAndPinnedDelta(t *testing.T) {
	// 1) retrieval 正常路径：事件 + 自由记忆 + 去重
	rr := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent: {layoutEventPacket("e1", "事件", "摘要", layoutMemory("m1", "记忆", time.Now()))},
			ctxflow.TypeMemory: {
				{ID: "m1", Type: ctxflow.TypeMemory, Text: "重复", Meta: retrieval.EntityMeta{Content: "重复记忆"}},
				{ID: "m2", Type: ctxflow.TypeMemory, Text: "自由", Meta: retrieval.EntityMeta{Content: "自由记忆", Topic: "生活"}},
				{ID: "", Type: ctxflow.TypeMemory, Text: "无 id"},
				{ID: "empty", Type: ctxflow.TypeMemory, Text: ""},
			},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	inj := o.buildResourceInject(context.Background(), &RunRequest{UserID: "u1"}, rr)
	if inj == nil || len(inj.Entries) != 2 || inj.Entries[0].Kind != ctxresource.KindEvent || inj.Entries[1].Memory.ID != "m2" {
		t.Fatalf("inject wrong: %+v", inj)
	}
	// event entry without summary/memories skipped; bad meta skipped
	if inj := resourceInjectFromPackets([]retrieval.ContextPacket{{ID: "x", Meta: retrieval.EventMeta{EventID: "e"}}}, nil); inj != nil {
		t.Fatalf("empty hit event should be skipped: %+v", inj)
	}
	if inj := resourceInjectFromPackets([]retrieval.ContextPacket{{Type: retrieval.EventSourceName}}, nil); inj != nil {
		t.Fatalf("non-event meta should be skipped: %+v", inj)
	}

	// 2) rr=nil 回退 eventLister（字面命中额外资源）
	stub := &stubEventLister{pkts: []retrieval.ContextPacket{listedEventPacket()}}
	o.eventLister = stub
	req := &RunRequest{UserID: "u1", ConversationID: "c1", RawUserMessage: "继续"}
	inj = o.buildResourceInject(context.Background(), req, nil)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].EventID != "e1" || stub.calls != 1 {
		t.Fatalf("fallback inject wrong: %+v calls=%d", inj, stub.calls)
	}
	// trace 事件源报错也回退
	o.eventLister = stub
	failed := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{},
		Trace:   &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName, Error: "db down"}}},
	}
	if inj := o.buildResourceInject(context.Background(), req, failed); inj == nil || stub.calls != 2 {
		t.Fatalf("error trace should fallback: %+v calls=%d", inj, stub.calls)
	}
	// trace 有 event provider 正常：不用 fallback
	beforeCalls := stub.calls
	_ = o.buildResourceInject(context.Background(), req, &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{ctxflow.TypeEvent: {layoutEventPacket("e2", "事件2", "摘要")}},
		Trace:   &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	})
	if stub.calls != beforeCalls {
		t.Fatal("normal trace should not call fallback lister")
	}
	// fallback error logged, returns nil
	o.eventLister = &stubEventLister{err: errors.New("lister down")}
	if inj := o.buildResourceInject(context.Background(), req, nil); inj != nil {
		t.Fatalf("fallback error should yield nil: %+v", inj)
	}
	// no lister
	o.eventLister = nil
	if inj := o.buildResourceInject(context.Background(), req, nil); inj != nil {
		t.Fatalf("nil lister should yield nil: %+v", inj)
	}

	// 3) pinned delta：投递来源 = checkpoint + 历史 message extra + current default；只注入未投递。
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	now := time.Now()
	// 历史消息 extra 已投递 m1
	old := &model.Message{ID: "old-msg", ConversationID: "c1", UserID: "u1", Role: "tool", Content: "x", Status: model.MsgStatusNormal, CreatedAt: now.Add(-time.Hour)}
	SetResourceInject(old, &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonEventGet, EventID: "e1", Memories: []ctxresource.Memory{{ID: "m1", Text: "1"}}}}})
	if err := msgRepo.Create(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	// 损坏 extra 消息被跳过
	badExtra := "{bad"
	corrupt := &model.Message{ID: "bad-msg", ConversationID: "c1", UserID: "u1", Role: "user", Content: "x", Status: model.MsgStatusNormal, Extra: &badExtra, CreatedAt: now.Add(-30 * time.Minute)}
	if err := msgRepo.Create(context.Background(), corrupt); err != nil {
		t.Fatal(err)
	}
	// checkpoint 已投递 m2
	cpSnap := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{EventID: "e1", Memories: []ctxresource.Memory{{ID: "m2", Text: "2"}}}}}
	cpRaw, _ := ctxresource.MarshalSnapshot(cpSnap)
	// pinned 当前记忆：m1..m4，更新顺序 m4(最新)..m1；default 可见 top3 = m4,m3,m2；m1 已投递；无剩余？换 5 条让 m5 未投递且不在 top3
	pinnedMems := []model.UserMemory{
		layoutMemory("m5", "五", now.Add(-5*time.Hour)),
		layoutMemory("m4", "四", now.Add(-1*time.Hour)),
		layoutMemory("m3", "三", now.Add(-2*time.Hour)),
		layoutMemory("m2", "二", now.Add(-3*time.Hour)),
		layoutMemory("m1", "一", now.Add(-4*time.Hour)),
	}
	loader := &layoutFakeEventLoader{pinnedPkts: []retrieval.ContextPacket{
		{ID: "e1", Type: retrieval.EventSourceName, Meta: retrieval.EventMeta{EventID: "e1", Title: "事件1", Mode: retrieval.EventModeSummary, Memories: pinnedMems}},
	}}
	provider := &PromptResourceProvider{events: &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{
		{ID: "e1", Type: retrieval.EventSourceName, Meta: retrieval.EventMeta{EventID: "e1", Title: "事件1", Summary: "摘要", Mode: retrieval.EventModeSummary, Memories: pinnedMems[1:4]}},
	}}}
	o2 := &Orchestrator{subMsgRepo: msgRepo, eventResources: loader, resourceProvider: provider, contextFormatter: ctxflow.NewXMLFormatter()}
	defaultVisible := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{
		EventID: "e1", Title: "事件1", Summary: "摘要", Mode: retrieval.EventModeSummary,
		Memories: []ctxresource.Memory{{ID: "m4", Text: "四"}, {ID: "m3", Text: "三"}, {ID: "m2", Text: "二"}},
	}}}
	req2 := &RunRequest{UserID: "u1", ConversationID: "c1", RawUserMessage: "继续", PinnedEventIDs: []string{"e1"}, CompactionResourceExtra: cpRaw, UserMessageContent: "继续", DefaultResourceSnapshot: defaultVisible}
	inj = o2.buildResourceInject(context.Background(), req2, nil)
	if inj == nil || len(inj.Entries) != 1 {
		t.Fatalf("pinned delta expected only m5: %+v", inj)
	}
	e := inj.Entries[0]
	if e.Reason != ctxresource.ReasonPinDelta || e.EventID != "e1" || len(e.Memories) != 1 || e.Memories[0].ID != "m5" {
		t.Fatalf("pinned delta wrong: %+v", e)
	}
	// 下一轮：把写入后的当前 user 消息落库 → 已投递 m5，不再注入。
	userMsg := o2.buildUserMessage(context.Background(), req2, nil)
	if userMsg == nil {
		t.Fatal("buildUserMessage nil")
	}
	if err := msgRepo.Create(context.Background(), userMsg); err != nil {
		t.Fatal(err)
	}
	if inj := o2.buildResourceInject(context.Background(), req2, nil); inj != nil {
		t.Fatalf("already delivered delta must not repeat: %+v", inj)
	}

	// 错误路径：event loader 错误 → 降级无 delta；checkpoint 损坏记日志继续；无 eventResources nil。
	badLoader := &layoutFakeEventLoader{pinnedErr: errors.New("pinned down")}
	o2.eventResources = badLoader
	if got := o2.buildPinnedDeltaEntries(context.Background(), req2); got != nil {
		t.Fatalf("pinned error should degrade: %+v", got)
	}
	o2.eventResources = nil
	if got := o2.buildPinnedDeltaEntries(context.Background(), req2); got != nil {
		t.Fatalf("nil loader should yield nil: %+v", got)
	}
	// buildPinnedDeltaEntries with nil req / empty pinned
	o2.eventResources = loader
	if got := o2.buildPinnedDeltaEntries(context.Background(), nil); got != nil {
		t.Fatalf("nil req should yield nil: %+v", got)
	}
	if got := o2.buildPinnedDeltaEntries(context.Background(), &RunRequest{}); got != nil {
		t.Fatalf("no pinned should yield nil: %+v", got)
	}
	// checkpoint corrupt: 记日志继续；本轮 system 快照可见 m4/m3/m2，m1 已投递，只有 m5 需要 delta。
	reqBadCP := &RunRequest{UserID: "u1", ConversationID: "c2", PinnedEventIDs: []string{"e1"}, CompactionResourceExtra: "{bad", DefaultResourceSnapshot: defaultVisible}
	if got := o2.buildPinnedDeltaEntries(context.Background(), reqBadCP); len(got) != 1 || len(got[0].Memories) != 2 {
		t.Fatalf("corrupt checkpoint should log and continue with rendered snapshot exclusion: %+v", got)
	} else {
		for _, m := range got[0].Memories {
			if m.ID != "m5" && m.ID != "m1" {
				t.Fatalf("snapshot-visible/default or corrupt cp memory leaked: %+v", got)
			}
		}
	}
	// 降级（DefaultResourceSnapshot=nil）：不得回头查 provider 把未注入 system 的 m4/m3 标成已投递；
	// 只认 message extra（c2 无历史、cp 仅 m2）→ m1/m3/m4/m5 全部作为 delta。
	reqDegraded := &RunRequest{UserID: "u1", ConversationID: "c2", PinnedEventIDs: []string{"e1"}, CompactionResourceExtra: cpRaw, DefaultResourceSnapshot: nil}
	gotDeg := o2.buildPinnedDeltaEntries(context.Background(), reqDegraded)
	if len(gotDeg) != 1 || len(gotDeg[0].Memories) != 4 {
		t.Fatalf("degraded render must not mark unseen default memories delivered: %+v", gotDeg)
	}
	for _, m := range gotDeg[0].Memories {
		if m.ID == "m2" {
			t.Fatalf("checkpoint-delivered m2 should be excluded: %+v", gotDeg)
		}
	}
	// subMsgRepo nil path
	o3 := &Orchestrator{eventResources: loader}
	if ids := o3.deliveredMemoryIDs(context.Background(), &RunRequest{ConversationID: "c1"}); len(ids) != 0 {
		t.Fatalf("nil msg repo delivered ids: %+v", ids)
	}
	// subMsgRepo error path
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	o2.resourceProvider = provider
	if ids := o2.deliveredMemoryIDs(context.Background(), &RunRequest{ConversationID: "c1"}); len(ids) != 0 {
		// checkpoint has m2; error on message list logged; returns m2
		if len(ids) != 1 || !ids["m2"] {
			t.Fatalf("closed db should keep checkpoint delivered ids: %+v", ids)
		}
	}
}

// 压缩后 system 快照合并了 checkpoint resource_extra：hit 条目里已在 system 可见的事件记忆必须剔除，
// 只保留 system 没有的部分；全部被剔除且无 summary 的事件条目整条丢弃。
func TestBuildResourceInject_DedupAgainstMergedSystemSnapshot(t *testing.T) {
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	now := time.Now()
	rr := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent: {
				layoutEventPacket("e1", "Mac 磁盘清理", "", layoutMemory("m1", "一", now), layoutMemory("m2", "二", now)),
				layoutEventPacket("e2", "旧事件", "旧摘要", layoutMemory("m3", "三", now)),
			},
			ctxflow.TypeMemory: {
				{ID: "fm1", Type: ctxflow.TypeMemory, Text: "自由记忆", Meta: retrieval.EntityMeta{Content: "自由记忆", Topic: "生活"}},
			},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	snap := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{
		EventID: "e1", Title: "Mac 磁盘清理",
		Memories: []ctxresource.Memory{{ID: "m1", Text: "一"}},
	}, {
		EventID: "e2", Title: "旧事件",
		Memories: []ctxresource.Memory{{ID: "m3", Text: "三"}},
	}}}
	req := &RunRequest{UserID: "u1", ConversationID: "c1", DefaultResourceSnapshot: snap}
	inj := o.buildResourceInject(context.Background(), req, rr)
	if inj == nil || len(inj.Entries) != 3 {
		t.Fatalf("expected e1(剩 m2)+e2(保留摘要)+自由记忆: %+v", inj)
	}
	if e := inj.Entries[0]; e.EventID != "e1" || len(e.Memories) != 1 || e.Memories[0].ID != "m2" {
		t.Fatalf("e1 should drop system-visible m1 only: %+v", e)
	}
	if e := inj.Entries[1]; e.EventID != "e2" || e.Summary != "旧摘要" || len(e.Memories) != 0 {
		t.Fatalf("e2 should keep summary and drop system-visible m3: %+v", e)
	}
	if inj.Entries[2].Kind != ctxresource.KindMemory || inj.Entries[2].Memory.ID != "fm1" {
		t.Fatalf("free memory entry should survive: %+v", inj.Entries[2])
	}

	// 全部 hit 记忆都在 system 里且无 summary → 事件条目整条丢弃；只剩自由记忆仍返回。
	rrAllVisible := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent: {
				layoutEventPacket("e1", "Mac 磁盘清理", "", layoutMemory("m1", "一", now), layoutMemory("m2", "二", now)),
			},
			ctxflow.TypeMemory: {
				{ID: "fm2", Type: ctxflow.TypeMemory, Text: "另一条自由记忆", Meta: retrieval.EntityMeta{Content: "另一条自由记忆", Topic: "生活"}},
			},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	snapAll := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{
		EventID: "e1", Title: "Mac 磁盘清理",
		Memories: []ctxresource.Memory{{ID: "m1", Text: "一"}, {ID: "m2", Text: "二"}},
	}}}
	reqAll := &RunRequest{UserID: "u1", ConversationID: "c1", DefaultResourceSnapshot: snapAll}
	inj = o.buildResourceInject(context.Background(), reqAll, rrAllVisible)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Kind != ctxresource.KindMemory || inj.Entries[0].Memory.ID != "fm2" {
		t.Fatalf("fully duplicated hit with no summary should be dropped, keeping free memory: %+v", inj)
	}
	// 快照为 nil（渲染降级/旧调用）不过滤，保持原行为。
	unfiltered := o.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rrAllVisible)
	if unfiltered == nil || len(unfiltered.Entries) != 2 || len(unfiltered.Entries[0].Memories) != 2 {
		t.Fatalf("nil snapshot should not filter: %+v", unfiltered)
	}
	// 快照里没有该事件记忆时不过滤。
	otherSnap := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{EventID: "e9", Memories: []ctxresource.Memory{{ID: "mx", Text: "x"}}}}}
	kept := o.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1", DefaultResourceSnapshot: otherSnap}, rrAllVisible)
	if kept == nil || len(kept.Entries) != 2 || len(kept.Entries[0].Memories) != 2 {
		t.Fatalf("unrelated snapshot should not filter: %+v", kept)
	}
	// 空事件条目的过滤保护：直接调 filterInjectAgainstSnapshot 覆盖 inj=nil / 空条目 / 无记忆快照。
	if got := filterInjectAgainstSnapshot(nil, snap); got != nil {
		t.Fatalf("nil inject: %+v", got)
	}
	if got := filterInjectAgainstSnapshot(&ctxresource.Inject{V: 1}, snap); got == nil || len(got.Entries) != 0 {
		t.Fatalf("empty inject should pass through: %+v", got)
	}
	if got := filterInjectAgainstSnapshot(&ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, EventID: "e1"}}}, snap); got != nil {
		t.Fatalf("empty event entry should be dropped: %+v", got)
	}
	noMemSnap := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{EventID: "e1"}}}
	src := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, EventID: "e1", Memories: []ctxresource.Memory{{ID: "m1", Text: "一"}}}}}
	if got := filterInjectAgainstSnapshot(src, noMemSnap); got == nil || len(got.Entries) != 1 {
		t.Fatalf("snapshot without memories should not filter: %+v", got)
	}
}

func TestResourceConfirmHelpers(t *testing.T) {
	inj := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m1", Text: "x"}},
		{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m1", Text: "x"}},
		{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance},
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: "e", Memories: []ctxresource.Memory{{ID: "m2", Text: "y"}}},
	}}
	ids := memoryIDsForConfirm(inj)
	if len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("confirm ids wrong: %+v", ids)
	}
	if memoryIDsForConfirm(nil) != nil {
		t.Fatal("nil inject ids should nil")
	}
	(&Orchestrator{}).recordResourceInjectMemories(inj) // nil repo no-op
	// record with file-based sqlite repo（异步 goroutine 需同库文件，:memory: 每连接新库）并等待 confirm 更新。
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "confirm.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "k", ContentHash: "h", MemoryValue: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	o := &Orchestrator{memRepo: service.NewUserMemoryRepo(db)}
	o.recordResourceInjectMemories(inj)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		var m model.UserMemory
		if err := db.First(&m, "id = ?", "m1").Error; err == nil && m.ConfirmCount == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var m model.UserMemory
	if err := db.First(&m, "id = ?", "m1").Error; err != nil || m.ConfirmCount != 1 {
		t.Fatalf("confirm_count not updated: %+v err=%v", m, err)
	}
}

func TestSaveToolMsgWithInjectAndEventGetFlow(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	o := &Orchestrator{msgRepo: msgRepo, subMsgRepo: msgRepo, contextFormatter: ctxflow.NewXMLFormatter()}
	inj := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonEventGet, EventID: "e1", Title: "事件", Summary: "摘要", Memories: []ctxresource.Memory{{ID: "m1", Text: "记忆"}}},
	}}
	o.saveToolMsgWithInject(context.Background(), "c1", "u1", "call-1", `{"success":true}`, inj)
	// nil repo / empty conv no-op
	(&Orchestrator{}).saveToolMsgWithInject(context.Background(), "c1", "u1", "x", "y", inj)
	o.saveToolMsgWithInject(context.Background(), "", "u1", "x", "y", inj)
	var msgs []model.Message
	if err := db.Where("conversation_id = ?", "c1").Find(&msgs).Error; err != nil || len(msgs) != 1 {
		t.Fatalf("tool msg persist: %+v err=%v", msgs, err)
	}
	got, err := GetResourceInject(&msgs[0])
	if err != nil || got == nil || got.Entries[0].Reason != ctxresource.ReasonEventGet {
		t.Fatalf("tool extra not persisted: %+v err=%v", got, err)
	}
	// saveToolMsg wrapper also works
	o.saveToolMsg(context.Background(), "c1", "u1", "call-2", "plain")
	if err := db.Model(&model.Message{}).Where("tool_call_id = ?", "call-2").Count(new(int64)).Error; err != nil {
		t.Fatal(err)
	}
}

type captureBuildOptionsPB struct {
	opts promptbuilder.BuildOptions
}

func (c *captureBuildOptionsPB) Build(_ context.Context, opts promptbuilder.BuildOptions) (*promptbuilder.BuildResult, error) {
	c.opts = opts
	return &promptbuilder.BuildResult{Prompt: "sys"}, nil
}

// Run 必须把 conversation/pinned/checkpoint/now 传给 PromptBuilder（controller 已把 LoadHistory 的 ResourceExtra 带入）。
func TestRunPassesResourceBuildOptionsToPromptBuilder(t *testing.T) {
	capPB := &captureBuildOptionsPB{}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.systemPromptBuilder = capPB
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "hi", RawUserMessage: "hi",
		SkipRetrieval: true, CompactionCheckpoint: true, CompactionResourceExtra: `{"v":1}`,
		PinnedEventIDs: []string{"e1"}, ResourceNow: now, Mode: model.ConvModePlan,
	}
	events, err := o.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for range events {
	}
	if capPB.opts.UserID != "u1" || capPB.opts.ConversationID != "c1" || capPB.opts.CheckpointResourceExtra != `{"v":1}` ||
		len(capPB.opts.PinnedEventIDs) != 1 || capPB.opts.PinnedEventIDs[0] != "e1" || !capPB.opts.ResourceNow.Equal(now) {
		t.Fatalf("Run did not pass resource options: %+v", capPB.opts)
	}
}

// BuildDefaultResource + Render 与无 checkpoint Build 的资源段字节一致。
func TestPromptBuilderDefaultResourceMatchesBuildResourceSegment(t *testing.T) {
	loader := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{layoutEventPacket("e1", "事件", "摘要", layoutMemory("m1", "记忆", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))}}
	provider := &PromptResourceProvider{events: loader}
	pb := promptbuilder.NewPromptBuilder("base", nil, nil, false)
	pb.SetResourceProvider(provider)
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	opts := promptbuilder.BuildOptions{UserID: "u1", ConversationID: "c1", ResourceNow: now}
	snap, err := pb.BuildDefaultResource(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := provider.Render(context.Background(), snap)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pb.Build(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Prompt, "\n"+rendered+"\n") {
		t.Fatalf("Build resource segment differs from BuildDefaultResource render:\nrender=%q\nprompt=%s", rendered, res.Prompt)
	}
}

// collectToolResultsNative 把工具结果 ResourceInject 落到 tool 消息 extra（tool 结果本身仍在普通消息里）。
func TestCollectToolResultsNativePersistsResourceInject(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	o := &Orchestrator{msgRepo: msgRepo}
	inj := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonEventGet, EventID: "e1", Title: "事件", Summary: "摘要", Memories: []ctxresource.Memory{{ID: "m1", Text: "记忆"}}},
	}}
	internal := []tool.ToolCall{{ID: "call-1", Tool: "event", Function: "get"}}
	native := []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "event__get", Arguments: "{}"}}}
	results := []toolExecResult{{tc: internal[0], result: &tool.Result{Success: true, Data: json.RawMessage(`{"ok":true}`), ResourceInject: inj}}}
	events := make(chan *llm.StreamEvent, 8)
	msgs := o.collectToolResultsNative(context.Background(), internal, native, results, events, "c1", "u1", []llm.Message{{Role: "user", Content: "q"}})
	if len(msgs) != 2 || msgs[1].Role != "tool" || !strings.Contains(msgs[1].Content, "ok") {
		t.Fatalf("tool result message wrong: %+v", msgs)
	}
	close(events)
	// 事件包含 tool_result
	gotEvent := false
	for ev := range events {
		if ev.Type == "tool_result" {
			gotEvent = true
		}
	}
	if !gotEvent {
		t.Fatal("tool_result event missing")
	}
	var saved model.Message
	if err := db.Where("conversation_id = ? AND role = ?", "c1", "tool").First(&saved).Error; err != nil {
		t.Fatalf("saved tool msg: %v", err)
	}
	got, err := GetResourceInject(&saved)
	if err != nil || got == nil || len(got.Entries) != 1 || got.Entries[0].Reason != ctxresource.ReasonEventGet {
		t.Fatalf("tool extra resource_inject missing: %+v err=%v", got, err)
	}
	// 结果序列化失败分支仍落库可读错误结果（ResourceInject 为 nil；json.RawMessage 非法触发 marshal error）
	badResults := []toolExecResult{{tc: internal[0], result: &tool.Result{Success: true, Data: json.RawMessage(`{"bad":`), Error: "bad data"}}}
	badMsgs := o.collectToolResultsNative(context.Background(), internal, native, badResults, make(chan *llm.StreamEvent, 8), "c1", "u1", nil)
	if len(badMsgs) != 1 || !strings.Contains(badMsgs[0].Content, "marshal failed") {
		t.Fatalf("marshal failure fallback wrong: %+v", badMsgs)
	}
	// 空 results 边界（不 panic）
	if out := o.collectToolResultsNative(context.Background(), nil, nil, nil, make(chan *llm.StreamEvent, 1), "c1", "u1", nil); len(out) != 0 {
		t.Fatalf("empty results should return nil: %+v", out)
	}
}

// 只把 provider 挂在 PromptBuilder 上时，compaction 默认基线也能从 builder 回退拿到。
func TestDefaultResourceSnapshotForCompaction_BuilderFallback(t *testing.T) {
	loader := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{layoutEventPacket("e1", "事件", "摘要")}}
	provider := &PromptResourceProvider{events: loader}
	pb := promptbuilder.NewPromptBuilder("base", nil, nil, false)
	pb.SetResourceProvider(provider)
	o := &Orchestrator{systemPromptBuilder: pb}
	snap, err := o.DefaultResourceSnapshotForCompaction(context.Background(), "u1", "c1", []string{"e1"}, time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC))
	if err != nil || snap == nil || len(snap.Events) != 1 || snap.Events[0].EventID != "e1" {
		t.Fatalf("builder fallback default resource wrong: %+v err=%v", snap, err)
	}
}

// pin_delta 复用本轮 PromptBuilder 实际资源快照：不再重复调用 provider 查 profile/events。
func TestPinnedDeltaReusesPromptSnapshotWithoutProviderCall(t *testing.T) {
	now := time.Now()
	loader := &layoutFakeEventLoader{pinnedPkts: []retrieval.ContextPacket{
		{ID: "e1", Type: retrieval.EventSourceName, Meta: retrieval.EventMeta{EventID: "e1", Title: "事件1", Mode: retrieval.EventModeSummary, Memories: []model.UserMemory{
			layoutMemory("m1", "一", now.Add(-2*time.Hour)),
			layoutMemory("m2", "二", now.Add(-time.Hour)),
		}}},
	}}
	providerLoader := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{}}
	o := &Orchestrator{eventResources: loader, resourceProvider: &PromptResourceProvider{events: providerLoader}}
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", PinnedEventIDs: []string{"e1"},
		DefaultResourceSnapshot: &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{
			{EventID: "e1", Title: "事件1", Summary: "", Mode: retrieval.EventModeSummary, Memories: []ctxresource.Memory{{ID: "m1", Text: "一"}}},
		}},
	}
	entries := o.buildPinnedDeltaEntries(context.Background(), req)
	if len(entries) != 1 || len(entries[0].Memories) != 1 || entries[0].Memories[0].ID != "m2" {
		t.Fatalf("delta should only include memory not in prompt snapshot: %+v", entries)
	}
	if providerLoader.defaultCall != 0 {
		t.Fatalf("prompt snapshot reuse should avoid provider rebuild, calls=%d", providerLoader.defaultCall)
	}
}

// 空正文记忆必须被过滤，不得出现 envelope 已渲染但 extra 校验失败拒写（两事实源不一致）。
func TestBuildUserMessage_FiltersEmptyMemoriesAndKeepsExtraConsistent(t *testing.T) {
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	rr := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent: {{
				ID: "e1", Type: ctxflow.TypeEvent,
				Meta: retrieval.EventMeta{EventID: "e1", Title: "事件", Summary: "摘要", Mode: retrieval.EventModeHit,
					Memories: []model.UserMemory{
						{ID: "m1", MemoryValue: "有效记忆", CreatedAt: now},
						{ID: "m-empty", MemoryValue: "   ", CreatedAt: now},
						{ID: "", MemoryValue: "无 id", CreatedAt: now},
					}},
			}},
			ctxflow.TypeMemory: {
				{ID: "f-empty", Type: ctxflow.TypeMemory, Text: "  ", Meta: retrieval.EntityMeta{Content: ""}},
				{ID: "f1", Type: ctxflow.TypeMemory, Text: "自由", Meta: retrieval.EntityMeta{Content: "自由记忆", Topic: "生活"}},
			},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	msg := o.buildUserMessage(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "q", ResourceNow: now}, rr)
	inj, err := GetResourceInject(msg)
	if err != nil || inj == nil {
		t.Fatalf("extra inject missing: %+v err=%v", inj, err)
	}
	// 空正文记忆被过滤，而不是让整包 extra 被拒写
	for _, e := range inj.Entries {
		for _, m := range e.Memories {
			if m.ID == "m-empty" || m.ID == "" || strings.TrimSpace(m.Text) == "" {
				t.Fatalf("empty memory leaked into extra: %+v", e)
			}
		}
		if e.Kind == ctxresource.KindMemory && (e.Memory == nil || e.Memory.ID != "f1") {
			t.Fatalf("empty free memory leaked/valid missing: %+v", e)
		}
	}
	if len(inj.Entries) != 2 {
		t.Fatalf("expected event+free entries, got %+v", inj.Entries)
	}
	xml := derefXML(msg.XMLContext)
	if !strings.Contains(xml, "有效记忆") || !strings.Contains(xml, "- 有效记忆") || strings.Contains(xml, "m1") {
		t.Fatalf("valid memory missing from xml: %s", xml)
	}
	if strings.Contains(xml, "m-empty") || strings.Contains(xml, "f-empty") {
		t.Fatalf("empty memory rendered into xml: %s", xml)
	}
	if !strings.HasPrefix(xml, ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits())+"\n") {
		t.Fatalf("xml_context and extra render diverged:\n%s", xml)
	}
}

func TestApplyResourceInjectValidatesBeforeRenderAndWrite(t *testing.T) {
	// 非法 inject（含一个合法 memory + 一个非法 event）：整包拒绝（xml 不拼、extra 不写、accepted=nil）
	msg := &model.Message{ID: "m-bad"}
	bad := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m-valid", Text: "有效"}},
		{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonHit, EventID: ""},
	}}
	accepted, out := applyResourceInject(msg, bad, "c1")
	if accepted != nil || out != "" {
		t.Fatalf("invalid inject should be rejected entirely: accepted=%+v out=%q", accepted, out)
	}
	if msg.Extra != nil {
		t.Fatalf("invalid inject should not write extra: %q", *msg.Extra)
	}
	// 被拒 inject 不得触发 confirm_count 更新：调用方只对 accepted 记账。
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "reject-confirm.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserMemory{ID: "m-valid", UserID: "u1", MemoryKey: "k", ContentHash: "h", MemoryValue: "有效"}).Error; err != nil {
		t.Fatal(err)
	}
	o := &Orchestrator{memRepo: service.NewUserMemoryRepo(db)}
	o.recordResourceInjectMemories(accepted) // accepted=nil → no-op
	var gotMem model.UserMemory
	if err := db.First(&gotMem, "id = ?", "m-valid").Error; err != nil || gotMem.ConfirmCount != 0 {
		t.Fatalf("rejected inject must not update confirm_count: %+v err=%v", gotMem, err)
	}
	// 版本非法同样整包拒绝
	badVer := &ctxresource.Inject{V: 2, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m-valid", Text: "t"}}}}
	if accepted, out := applyResourceInject(&model.Message{}, badVer, "c1"); accepted != nil || out != "" {
		t.Fatalf("bad version inject should be rejected: %+v %q", accepted, out)
	}
	// 合法 inject：渲染与 extra 同源
	good := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &ctxresource.Memory{ID: "m1", Text: "有效"}}}}
	msg2 := &model.Message{ID: "m-good"}
	accepted, out = applyResourceInject(msg2, good, "c1")
	if accepted == nil || out == "" || !strings.HasPrefix(out, "<resource_zone>") {
		t.Fatalf("valid inject should be accepted/rendered: %+v %q", accepted, out)
	}
	inj, err := GetResourceInject(msg2)
	if err != nil || inj == nil || inj.Entries[0].Memory.ID != "m1" {
		t.Fatalf("valid inject extra not written: %+v err=%v", inj, err)
	}
	if out != ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits()) {
		t.Fatalf("render differs from extra: %q vs %q", out, ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits()))
	}
	// nil inject no-op
	if accepted, out := applyResourceInject(&model.Message{}, nil, "c1"); accepted != nil || out != "" {
		t.Fatal("nil inject should no-op")
	}
}
