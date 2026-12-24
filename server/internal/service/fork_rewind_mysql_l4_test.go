package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/testutil"
)

func frL4Uniq() string {
	return fmt.Sprintf("frl4_%d", time.Now().UnixNano())
}

type frL4Cleanup struct {
	db      *gorm.DB
	convIDs []string
	msgIDs  []string
	costIDs []uint
	userIDs []string
}

func (c *frL4Cleanup) run(t *testing.T) {
	t.Helper()
	t.Logf("[l4 cleanup dry-run] convs=%d msgs=%d costs=%d users=%d", len(c.convIDs), len(c.msgIDs), len(c.costIDs), len(c.userIDs))
	allMsgSet := map[string]bool{}
	for _, id := range c.msgIDs {
		allMsgSet[id] = true
	}
	if len(c.convIDs) > 0 {
		var convMsgIDs []string
		if err := c.db.Model(&model.Message{}).Where("conversation_id IN ?", c.convIDs).Pluck("id", &convMsgIDs).Error; err != nil {
			t.Fatalf("cleanup load message ids: %v", err)
		}
		for _, id := range convMsgIDs {
			allMsgSet[id] = true
			c.msgIDs = append(c.msgIDs, id)
		}
	}
	allMsgIDs := make([]string, 0, len(allMsgSet))
	for id := range allMsgSet {
		allMsgIDs = append(allMsgIDs, id)
	}
	exec := func(label string, q *gorm.DB) {
		if err := q.Error; err != nil {
			t.Fatalf("cleanup %s: %v", label, err)
		}
	}
	if len(allMsgIDs) > 0 {
		var embIDs []string
		exec("pluck embeddings", c.db.Model(&model.Embedding{}).
			Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, allMsgIDs).Pluck("entity_id", &embIDs))
		t.Logf("[l4 cleanup dry-run] embeddings=%d", len(embIDs))
		exec("delete embeddings", c.db.Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, allMsgIDs).Delete(&model.Embedding{}))
	}
	if len(c.convIDs) > 0 {
		exec("delete messages", c.db.Where("conversation_id IN ?", c.convIDs).Delete(&model.Message{}))
		exec("delete compactions", c.db.Where("conversation_id IN ?", c.convIDs).Delete(&model.ConversationCompaction{}))
		exec("delete plans", c.db.Where("conversation_id IN ?", c.convIDs).Delete(&model.ConversationPlan{}))
		exec("delete conversation states", c.db.Where("scope_type = ? AND scope_id IN ?", "conversation", c.convIDs).Delete(&model.PostProcessState{}))
		exec("delete conversations", c.db.Where("id IN ?", c.convIDs).Delete(&model.Conversation{}))
	}
	if len(c.costIDs) > 0 {
		exec("delete costs", c.db.Where("id IN ?", c.costIDs).Delete(&model.LlmCostDetail{}))
	}
	if len(c.userIDs) > 0 {
		exec("delete user states", c.db.Where("scope_type = ? AND scope_id IN ?", "user", c.userIDs).Delete(&model.PostProcessState{}))
	}
	// 残留断言 0
	for name, q := range map[string]*gorm.DB{
		"messages":    c.db.Model(&model.Message{}).Where("conversation_id IN ?", c.convIDs),
		"compactions": c.db.Model(&model.ConversationCompaction{}).Where("conversation_id IN ?", c.convIDs),
		"plans":       c.db.Model(&model.ConversationPlan{}).Where("conversation_id IN ?", c.convIDs),
		"convs":       c.db.Model(&model.Conversation{}).Where("id IN ?", c.convIDs),
		"states":      c.db.Model(&model.PostProcessState{}).Where("scope_id IN ?", c.convIDs),
		"embeddings":  c.db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, allMsgIDs),
		"costs":       c.db.Model(&model.LlmCostDetail{}).Where("id IN ?", c.costIDs),
		"user_states": c.db.Model(&model.PostProcessState{}).Where("scope_type = ? AND scope_id IN ?", "user", c.userIDs),
	} {
		if len(c.convIDs) == 0 && len(c.costIDs) == 0 && len(c.userIDs) == 0 {
			continue
		}
		if len(c.convIDs) == 0 && name != "costs" && name != "user_states" {
			continue
		}
		var n int64
		if err := q.Count(&n).Error; err != nil {
			t.Fatalf("cleanup verify %s: %v", name, err)
		}
		if n != 0 {
			t.Fatalf("cleanup residual %s=%d", name, n)
		}
	}
}

func TestL4MySQL_ForkRewindCore(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationCompaction{}, &model.ConversationPlan{}, &model.PostProcessState{},
		&model.LlmCostDetail{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	uniq := frL4Uniq()
	userID := uniq + "_u"
	srcID := uniq + "_src"
	costConvID := uniq + "_cost"
	ctx := context.Background()
	rt := NewConversationRuntime()
	convRepo := NewConversationRepo(db, rt)
	msgRepo := NewMessageRepo(db, rt)
	compRepo := NewConversationCompactionRepo(db, rt)
	stateRepo := NewPostProcessStateRepo(db)
	costRepo := NewLlmCostRepo(db)
	fix := &frL4Cleanup{db: db, userIDs: []string{userID}}

	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	same := base.Add(time.Second)
	msgs := []model.Message{
		{ID: uniq + "_m1", ConversationID: srcID, UserID: userID, Role: "user", Content: "q1", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: uniq + "_m2", ConversationID: srcID, UserID: userID, Role: "assistant", Content: "a1", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Millisecond)},
		{ID: uniq + "_b3", ConversationID: srcID, UserID: userID, Role: "user", Content: "q2", Status: model.MsgStatusNormal, CreatedAt: same},
		{ID: uniq + "_c4", ConversationID: srcID, UserID: userID, Role: "assistant", Content: "a2", Status: model.MsgStatusNormal, CreatedAt: same},
		{ID: uniq + "_d5", ConversationID: srcID, UserID: userID, Role: "user", Content: "q3", Status: model.MsgStatusNormal, CreatedAt: same.Add(time.Second)},
	}
	for i := range msgs {
		fix.msgIDs = append(fix.msgIDs, msgs[i].ID)
	}
	fix.convIDs = append(fix.convIDs, srcID, costConvID)
	defer fix.run(t)

	if err := db.Create(&model.Conversation{ID: srcID, UserID: userID, Title: "源", Mode: "plan", Extra: `{"used_tool_ids":["calc"]}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Conversation{ID: costConvID, UserID: userID, Title: "费用", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	// 用批量 Create 保留显式 created_at（MySQL datetime(3) 同毫秒）。
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	vec1, vec2 := "[0.1,0.2]", "[0.3,0.4]"
	oldEmbs := []model.Embedding{
		{ID: uniq + "_m1", EntityType: model.EntityTypeMessage, EntityID: uniq + "_m1", UserID: userID, Model: "emb", Embedding: &vec1, CreatedAt: base},
		{ID: uniq + "_c4", EntityType: model.EntityTypeMessage, EntityID: uniq + "_c4", UserID: userID, Model: "emb", Embedding: &vec2, CreatedAt: same},
	}
	if err := db.Create(&oldEmbs).Error; err != nil {
		t.Fatal(err)
	}
	keep := uniq + "_m1"
	if err := db.Create(&model.ConversationCompaction{
		ID: uniq + "_cp1", ConversationID: srcID, Summary: "s", ResourceExtra: strPtrFR(`{"x":1}`),
		KeepFromMsgID: &keep, ThroughMsgID: uniq + "_b3", TriggerMode: model.CompactionTriggerAuto,
		TokensBefore: 100, TokensAfter: 10, Model: "m", CreatedAt: same,
	}).Error; err != nil {
		t.Fatal(err)
	}
	costRow := model.LlmCostDetail{Date: "2026-12-24", UserID: userID, Category: "main_chat", Model: "flash", ConvID: srcID,
		PromptCacheHitTokens: 1_000_000, TotalTokens: 1_000_000, Status: "ok", CreatedAt: base.Add(2 * time.Second)}
	if err := db.Create(&costRow).Error; err != nil {
		t.Fatal(err)
	}
	fix.costIDs = append(fix.costIDs, costRow.ID)
	if err := db.Create(&model.ConversationPlan{ID: uniq + "_plan", UserID: userID, ConversationID: srcID, Goal: "g"}).Error; err != nil {
		t.Fatal(err)
	}

	// fork 到同毫秒 assistant（边界 c4）：复制 m1,m2,b3,c4（按 created_at,id 全序），不复制 d5
	forkConv, err := convRepo.ForkConversation(ctx, ForkInput{UserID: userID, ConversationID: srcID, MessageID: uniq + "_c4"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	fix.convIDs = append(fix.convIDs, forkConv.ID)
	if forkConv.ForkedFromConvID == nil || *forkConv.ForkedFromConvID != srcID ||
		forkConv.ForkedFromMsgID == nil || *forkConv.ForkedFromMsgID != uniq+"_c4" || forkConv.Title != "源" || forkConv.Mode != model.ConvModePlan {
		t.Fatalf("fork conv fields wrong: %+v", forkConv)
	}
	var copied []model.Message
	if err := db.Where("conversation_id = ?", forkConv.ID).Order("created_at ASC, id ASC").Find(&copied).Error; err != nil {
		t.Fatal(err)
	}
	if len(copied) != 4 {
		t.Fatalf("copied = %d, want 4: %+v", len(copied), copied)
	}
	want := []string{"q1", "a1", "q2", "a2"}
	prevID := ""
	idMap := map[string]string{}
	oldIDs := []string{uniq + "_m1", uniq + "_m2", uniq + "_b3", uniq + "_c4"}
	for i, m := range copied {
		fix.msgIDs = append(fix.msgIDs, m.ID)
		if m.Content != want[i] {
			t.Fatalf("copied[%d]=%q want %q", i, m.Content, want[i])
		}
		if prevID != "" && m.ID <= prevID {
			t.Fatalf("copied new IDs must strictly increase: %s <= %s", m.ID, prevID)
		}
		prevID = m.ID
		idMap[oldIDs[i]] = m.ID
		if m.RequestJSON != nil || m.ResponseJSON != nil || m.Status != model.MsgStatusNormal {
			t.Fatalf("copied row flags wrong: %+v", m)
		}
	}
	// 同毫秒顺序在 MySQL datetime(3) 下保持
	if !copied[2].CreatedAt.Equal(copied[3].CreatedAt) || copied[2].Role != "user" || copied[3].Role != "assistant" {
		t.Fatalf("same-ms order not preserved: %+v / %+v", copied[2], copied[3])
	}
	// compaction 重映射
	var copiedComps []model.ConversationCompaction
	if err := db.Where("conversation_id = ?", forkConv.ID).Find(&copiedComps).Error; err != nil {
		t.Fatal(err)
	}
	if len(copiedComps) != 1 || copiedComps[0].ThroughMsgID != idMap[uniq+"_b3"] ||
		copiedComps[0].KeepFromMsgID == nil || *copiedComps[0].KeepFromMsgID != idMap[uniq+"_m1"] ||
		copiedComps[0].ResourceExtra == nil || *copiedComps[0].ResourceExtra != `{"x":1}` {
		t.Fatalf("copied compaction wrong: %+v", copiedComps)
	}
	// embedding 复制（新消息 ID 行，保留源 created_at）与按 conv 查归属
	var newEmbs []model.Embedding
	if err := db.Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, []string{idMap[uniq+"_m1"], idMap[uniq+"_c4"]}).Find(&newEmbs).Error; err != nil {
		t.Fatal(err)
	}
	if len(newEmbs) != 2 {
		t.Fatalf("copied embeddings = %d, want 2", len(newEmbs))
	}
	convByMsg, err := msgRepo.ConversationIDsByMessageIDs(ctx, []string{idMap[uniq+"_m1"], idMap[uniq+"_c4"]})
	if err != nil || convByMsg[idMap[uniq+"_m1"]] != forkConv.ID || convByMsg[idMap[uniq+"_c4"]] != forkConv.ID {
		t.Fatalf("ConversationIDsByMessageIDs wrong: %+v err=%v", convByMsg, err)
	}
	// profile_extract 初始游标 = 最后一条 user（b3）的新坐标
	st, err := stateRepo.Get(ctx, "profile_extract", "conversation", forkConv.ID)
	if err != nil || st == nil {
		t.Fatalf("fork profile state missing: %+v err=%v", st, err)
	}
	coord, err := DecodeMessageCursor(st.Cursor)
	if err != nil || coord.ID != idMap[uniq+"_b3"] || !coord.Time.Equal(same) || st.Revision != 0 {
		t.Fatalf("fork profile cursor wrong: %q coord=%+v rev=%d err=%v", st.Cursor, coord, st.Revision, err)
	}
	// fork 不复制费用行/计划行
	var count int64
	db.Model(&model.LlmCostDetail{}).Where("conv_id = ?", forkConv.ID).Count(&count)
	if count != 0 {
		t.Fatalf("fork copied cost rows: %d", count)
	}
	db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", forkConv.ID).Count(&count)
	if count != 0 {
		t.Fatalf("fork copied plan rows: %d", count)
	}

	// user 边界 exclusive：fork 到同毫秒 user（b3）只复制严格早于目标的 m1,m2（不含 b3/c4），
	// compaction through=b3 未被复制 → 跳过；profile 游标=已复制集合最后 user（m1 副本）；embedding 仅 m1。
	userFork, err := convRepo.ForkConversation(ctx, ForkInput{UserID: userID, ConversationID: srcID, MessageID: uniq + "_b3"})
	if err != nil {
		t.Fatalf("fork at user boundary: %v", err)
	}
	fix.convIDs = append(fix.convIDs, userFork.ID)
	if userFork.ForkedFromMsgID == nil || *userFork.ForkedFromMsgID != uniq+"_b3" {
		t.Fatalf("user fork must record target message id: %+v", userFork)
	}
	copiedUser := copyMsgsForTest(t, db, userFork.ID)
	if len(copiedUser) != 2 {
		t.Fatalf("user-boundary copied = %d, want 2 (strictly before b3): %+v", len(copiedUser), copiedUser)
	}
	for i := range copiedUser {
		fix.msgIDs = append(fix.msgIDs, copiedUser[i].ID)
	}
	if copiedUser[0].Content != "q1" || copiedUser[1].Content != "a1" {
		t.Fatalf("user-boundary copy contents wrong: %+v", copiedUser)
	}
	var userComps []model.ConversationCompaction
	if err := db.Where("conversation_id = ?", userFork.ID).Find(&userComps).Error; err != nil {
		t.Fatal(err)
	}
	if len(userComps) != 0 {
		t.Fatalf("compaction through excluded user target must be skipped: %+v", userComps)
	}
	var userEmbs []model.Embedding
	if err := db.Where("entity_type = ? AND entity_id = ?", model.EntityTypeMessage, copiedUser[0].ID).Find(&userEmbs).Error; err != nil {
		t.Fatal(err)
	}
	if len(userEmbs) != 1 {
		t.Fatalf("user-boundary copied embeddings = %d, want 1 (m1 copy only)", len(userEmbs))
	}
	userState, err := stateRepo.Get(ctx, "profile_extract", "conversation", userFork.ID)
	if err != nil || userState == nil {
		t.Fatalf("user fork profile state missing: %+v err=%v", userState, err)
	}
	userCoord, err := DecodeMessageCursor(userState.Cursor)
	if err != nil || userCoord.ID != copiedUser[0].ID || userState.Revision != 0 {
		t.Fatalf("user fork profile cursor wrong: %q coord=%+v rev=%d err=%v", userState.Cursor, userCoord, userState.Revision, err)
	}

	// 无痕守卫：源有 fork 子会话时拒绝切无痕
	if err := convRepo.UpdateEphemeral(ctx, srcID, true); !errors.Is(err, ErrHasForkChildren) {
		t.Fatalf("source with fork child ephemeral want ErrHasForkChildren, got %v", err)
	}
	// fork 子会话自身可切无痕
	if err := convRepo.UpdateEphemeral(ctx, forkConv.ID, true); err != nil {
		t.Fatalf("fork child ephemeral should succeed: %v", err)
	}

	// rewind 到 a1（m2）：隐藏 b3/c4/d5（含同毫秒同坐标严格比较），计划清空，费用保留
	if err := convRepo.RewindConversation(ctx, RewindInput{UserID: userID, ConversationID: srcID, MessageID: uniq + "_m2"}); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	var visible []model.Message
	db.Where("conversation_id = ? AND status = ?", srcID, model.MsgStatusNormal).Order("created_at ASC, id ASC").Find(&visible)
	if len(visible) != 2 {
		t.Fatalf("visible after rewind = %d: %+v", len(visible), visible)
	}
	var hidden model.Message
	if err := db.Where("id = ?", uniq+"_b3").First(&hidden).Error; err != nil || hidden.Status != model.MsgStatusDeleted {
		t.Fatalf("same-ms tail message should be hidden: %+v err=%v", hidden, err)
	}
	db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", srcID).Count(&count)
	if count != 0 {
		t.Fatalf("plans should be cleared on rewind: %d", count)
	}
	if comp, _ := compRepo.LatestByConversation(ctx, srcID); comp != nil {
		// through=b3 严格晚于目标 m2 → 删除
		t.Fatalf("out-of-bound compaction should be deleted: %+v", comp)
	}
	srcState, _ := stateRepo.Get(ctx, "profile_extract", "conversation", srcID)
	if srcState == nil || srcState.Revision != 1 {
		t.Fatalf("rewind state should be created revision=1: %+v", srcState)
	}
	targetCoord, _ := DecodeMessageCursor(srcState.Cursor)
	if targetCoord.ID != uniq+"_m1" {
		t.Fatalf("rewind cursor should point to last user <= target (m1): %+v", targetCoord)
	}
	// 费用行保留，usage 查询仍可取到（latestModel）
	db.Model(&model.LlmCostDetail{}).Where("conv_id = ?", srcID).Count(&count)
	if count != 1 {
		t.Fatalf("rewind must keep cost rows: %d", count)
	}
	_, _, latestModel, err := costRepo.ConversationCost(ctx, srcID, time.Time{}, nil)
	if err != nil || latestModel != "flash" {
		t.Fatalf("usage after rewind should still see cost row: model=%q err=%v", latestModel, err)
	}

	// fork 会话不受源 rewind 影响
	if got := len(copyMsgsForTest(t, db, forkConv.ID)); got != 4 {
		t.Fatalf("fork messages must not be affected by source rewind: %d", got)
	}

	// CreateIfConversationActive 新校验（真实 MySQL）：通过简单消息状态断言
	throughRow := copied[3] // a2（c4），status=1
	okInserted, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: forkConv.ID, Summary: "ok", ThroughMsgID: throughRow.ID,
		TriggerMode: model.CompactionTriggerAuto, Model: "m",
	})
	if err != nil || !okInserted {
		t.Fatalf("CreateIfConversationActive real through should succeed: ok=%v err=%v", okInserted, err)
	}
	if err := db.Model(&model.Message{}).Where("id = ?", throughRow.ID).Update("status", model.MsgStatusDeleted).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: forkConv.ID, Summary: "stale", ThroughMsgID: throughRow.ID,
		TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); !errors.Is(err, ErrCompactionBoundaryStale) {
		t.Fatalf("deleted through want ErrCompactionBoundaryStale, got %v", err)
	}
	if ok, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: uniq + "_missing", Summary: "x", ThroughMsgID: throughRow.ID,
		TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); err != nil || ok {
		t.Fatalf("missing conversation want (false,nil), got (%v,%v)", ok, err)
	}
	// keep_from 来自其他会话（不存在于 forkConv）→ stale
	otherThrough := uniq + "_b3" // 属于 srcID，但 forkConv 里不存在同 ID
	if _, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: forkConv.ID, Summary: "x", ThroughMsgID: copied[1].ID,
		KeepFromMsgID: &otherThrough, TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); !errors.Is(err, ErrCompactionBoundaryStale) {
		t.Fatalf("cross-conversation keep_from want stale, got %v", err)
	}
	// keep_from 软删但属于本会话且 <= through → 允许
	if err := db.Model(&model.Message{}).Where("id = ?", copied[0].ID).Update("status", model.MsgStatusDeleted).Error; err != nil {
		t.Fatal(err)
	}
	keepSoft := copied[0].ID
	if ok, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: forkConv.ID, Summary: "soft-keep", ThroughMsgID: copied[1].ID,
		KeepFromMsgID: &keepSoft, TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); err != nil || !ok {
		t.Fatalf("soft-deleted keep_from <= through should be allowed: ok=%v err=%v", ok, err)
	}
	// keep_from 晚于 through → stale
	lateKeep := copied[2].ID
	var lateMsg model.Message
	if err := db.Where("id = ?", lateKeep).First(&lateMsg).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Message{}).Where("id = ?", lateKeep).Update("status", model.MsgStatusNormal).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: forkConv.ID, Summary: "late-keep", ThroughMsgID: copied[1].ID,
		KeepFromMsgID: &lateKeep, TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); !errors.Is(err, ErrCompactionBoundaryStale) {
		t.Fatalf("keep_from > through want stale, got %v", err)
	}

	// user 目标 exclusive（MySQL datetime(3) 同毫秒）：目标本身隐藏，严格早于目标保留；
	// compaction through >= 目标删除、< 目标保留；profile 游标严格早于目标（含同毫秒 id 比较），等于目标的旧游标回退；重复 rewind 400。
	ruID := uniq + "_ru"
	fix.convIDs = append(fix.convIDs, ruID)
	ruBase := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	ruSame := ruBase.Add(time.Second)
	if err := db.Create(&model.Conversation{ID: ruID, UserID: userID, Title: "user-rewind", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	ruMsgs := []model.Message{
		{ID: ruID + "_m0", ConversationID: ruID, UserID: userID, Role: "user", Content: "ru0", Status: model.MsgStatusNormal, CreatedAt: ruBase},
		{ID: ruID + "_a", ConversationID: ruID, UserID: userID, Role: "user", Content: "ru-keep-same-ms", Status: model.MsgStatusNormal, CreatedAt: ruSame},
		{ID: ruID + "_m", ConversationID: ruID, UserID: userID, Role: "user", Content: "ru-target", Status: model.MsgStatusNormal, CreatedAt: ruSame},
		{ID: ruID + "_z", ConversationID: ruID, UserID: userID, Role: "assistant", Content: "ru-after", Status: model.MsgStatusNormal, CreatedAt: ruSame},
	}
	if err := db.Create(&ruMsgs).Error; err != nil {
		t.Fatal(err)
	}
	ruKeepThrough := ruID + "_m0"
	ruComps := []model.ConversationCompaction{
		{ID: ruID + "_c1", ConversationID: ruID, Summary: "keep-before", KeepFromMsgID: &ruKeepThrough, ThroughMsgID: ruKeepThrough, TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: ruSame},
		{ID: ruID + "_c2", ConversationID: ruID, Summary: "drop-target", ThroughMsgID: ruID + "_m", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: ruSame},
		{ID: ruID + "_c3", ConversationID: ruID, Summary: "drop-after", ThroughMsgID: ruID + "_z", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: ruSame},
	}
	if err := db.Create(&ruComps).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ConversationPlan{ID: ruID + "_plan", UserID: userID, ConversationID: ruID, Goal: "g"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: ruID,
		Cursor: EncodeMessageCursor(ruSame, ruID+"_m"), Revision: 3}).Error; err != nil {
		t.Fatal(err)
	}
	if err := convRepo.RewindConversation(ctx, RewindInput{UserID: userID, ConversationID: ruID, MessageID: ruID + "_m"}); err != nil {
		t.Fatalf("user rewind: %v", err)
	}
	var ruVisible []model.Message
	if err := db.Where("conversation_id = ? AND status = ?", ruID, model.MsgStatusNormal).Order("created_at ASC, id ASC").Find(&ruVisible).Error; err != nil {
		t.Fatal(err)
	}
	if len(ruVisible) != 2 || ruVisible[0].ID != ruID+"_m0" || ruVisible[1].ID != ruID+"_a" {
		t.Fatalf("user rewind visible = %+v, want m0 + same-ms strictly-before a", ruVisible)
	}
	for _, id := range []string{ruID + "_m", ruID + "_z"} {
		var m model.Message
		if err := db.Where("id = ?", id).First(&m).Error; err != nil || m.Status != model.MsgStatusDeleted {
			t.Fatalf("user rewind hidden %s wrong: %+v err=%v", id, m, err)
		}
	}
	var ruAfterComps []model.ConversationCompaction
	if err := db.Where("conversation_id = ?", ruID).Find(&ruAfterComps).Error; err != nil {
		t.Fatal(err)
	}
	if len(ruAfterComps) != 1 || ruAfterComps[0].ID != ruID+"_c1" {
		t.Fatalf("user rewind compactions = %+v, want only through < target kept", ruAfterComps)
	}
	var ruPlanCount int64
	db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", ruID).Count(&ruPlanCount)
	if ruPlanCount != 0 {
		t.Fatalf("user rewind plans not cleared: %d", ruPlanCount)
	}
	ruState, err := stateRepo.Get(ctx, "profile_extract", "conversation", ruID)
	if err != nil || ruState == nil {
		t.Fatalf("user rewind state missing: %+v err=%v", ruState, err)
	}
	ruCoord, err := DecodeMessageCursor(ruState.Cursor)
	if err != nil || ruState.Revision != 4 || ruCoord.ID != ruID+"_a" || !ruCoord.Time.Equal(ruSame) {
		t.Fatalf("user rewind cursor/rev wrong: state=%+v coord=%+v err=%v", ruState, ruCoord, err)
	}
	if err := convRepo.RewindConversation(ctx, RewindInput{UserID: userID, ConversationID: ruID, MessageID: ruID + "_m"}); !errors.Is(err, ErrMessageBoundary) {
		t.Fatalf("repeat user rewind want ErrMessageBoundary, got %v", err)
	}
	ruStateAfter, _ := stateRepo.Get(ctx, "profile_extract", "conversation", ruID)
	if ruStateAfter == nil || ruStateAfter.Revision != 4 || ruStateAfter.Cursor != ruState.Cursor {
		t.Fatalf("repeat user rewind mutated state: %+v", ruStateAfter)
	}
}

func copyMsgsForTest(t *testing.T, db *gorm.DB, convID string) []model.Message {
	t.Helper()
	var msgs []model.Message
	if err := db.Where("conversation_id = ?", convID).Find(&msgs).Error; err != nil {
		t.Fatalf("load fork msgs: %v", err)
	}
	return msgs
}

func TestL4MySQL_ForkRewindStateCASAndConcurrency(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}, &model.PostProcessState{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	uniq := frL4Uniq()
	userID := uniq + "_u"
	convID := uniq + "_c"
	ctx := context.Background()
	rt := NewConversationRuntime()
	convRepo := NewConversationRepo(db, rt)
	compRepo := NewConversationCompactionRepo(db, rt)
	stateRepo := NewPostProcessStateRepo(db)
	fix := &frL4Cleanup{db: db, convIDs: []string{convID}, userIDs: []string{userID}}
	defer fix.run(t)
	if err := db.Create(&model.Conversation{ID: convID, UserID: userID, Title: "c", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	msg := model.Message{ID: uniq + "_m1", ConversationID: convID, UserID: userID, Role: "user", Content: "q", Status: model.MsgStatusNormal, CreatedAt: time.Now().UTC()}
	if err := db.Create(&msg).Error; err != nil {
		t.Fatal(err)
	}
	fix.msgIDs = append(fix.msgIDs, msg.ID)

	// 首次 CAS 建行（不存在→INSERT revision=1）
	if ok, err := stateRepo.SaveSuccessIfRevision(ctx, "profile_extract", "conversation", convID,
		PostProcessStateSnapshot{Exists: false}, "cur-1", time.Now()); err != nil || !ok {
		t.Fatalf("first CAS insert: ok=%v err=%v", ok, err)
	}
	// 多连接并发 CAS 同一 revision=1 快照：仅 1 个成功
	const n = 6
	type res struct {
		ok  bool
		err error
	}
	ch := make(chan res, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			ok, err := stateRepo.SaveSuccessIfRevision(ctx, "profile_extract", "conversation", convID,
				PostProcessStateSnapshot{Exists: true, Revision: 1}, fmt.Sprintf("cur-cas-%d", i), time.Now())
			ch <- res{ok, err}
		}(i)
	}
	success := 0
	for i := 0; i < n; i++ {
		r := <-ch
		if r.err != nil {
			t.Fatalf("concurrent CAS error: %v", r.err)
		}
		if r.ok {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("concurrent CAS success = %d, want 1", success)
	}
	st, _ := stateRepo.Get(ctx, "profile_extract", "conversation", convID)
	if st == nil || st.Revision != 2 {
		t.Fatalf("post CAS state wrong: %+v", st)
	}

	// 并发 fork / UpdateEphemeral：源已有 fork 后 UpdateEphemeral(true) 始终失败
	forkConv, err := convRepo.ForkConversation(ctx, ForkInput{UserID: userID, ConversationID: convID, MessageID: msg.ID})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	fix.convIDs = append(fix.convIDs, forkConv.ID)
	for _, m := range copyMsgsForTest(t, db, forkConv.ID) {
		fix.msgIDs = append(fix.msgIDs, m.ID)
	}
	ephErr := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() { ephErr <- convRepo.UpdateEphemeral(ctx, convID, true) }()
	}
	for i := 0; i < n; i++ {
		if err := <-ephErr; !errors.Is(err, ErrHasForkChildren) {
			t.Fatalf("concurrent UpdateEphemeral(true) want ErrHasForkChildren, got %v", err)
		}
	}
	// CreateIfConversationActive 并发 with 行锁：两个都插入成功，行数为 2
	done := make(chan struct {
		ok  bool
		err error
	}, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			ok, err := compRepo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
				ConversationID: convID, Summary: fmt.Sprintf("s%d", i), ThroughMsgID: msg.ID,
				TriggerMode: model.CompactionTriggerAuto, Model: "m",
			})
			done <- struct {
				ok  bool
				err error
			}{ok, err}
		}(i)
	}
	insertedCount := 0
	for i := 0; i < 2; i++ {
		r := <-done
		if r.err != nil {
			t.Fatalf("concurrent CreateIfConversationActive: %v", r.err)
		}
		if r.ok {
			insertedCount++
		}
	}
	if insertedCount != 2 {
		t.Fatalf("concurrent CreateIfConversationActive inserted=%d, want 2", insertedCount)
	}
	var compCount int64
	if err := db.Model(&model.ConversationCompaction{}).Where("conversation_id = ?", convID).Count(&compCount).Error; err != nil {
		t.Fatal(err)
	}
	if compCount != 2 {
		t.Fatalf("concurrent CreateIfConversationActive rows=%d, want 2", compCount)
	}
}
