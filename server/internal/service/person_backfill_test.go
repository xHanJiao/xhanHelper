package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func peSetupConvRepo(t *testing.T) (*ConversationRepo, *gorm.DB) {
	t.Helper()
	db := newSvcTestDB(t, &model.Conversation{})
	return NewConversationRepo(db, NewConversationRuntime()), db
}

func peColumnIsEphemeral(t *testing.T, db *gorm.DB, id string) bool {
	t.Helper()
	var c model.Conversation
	if err := db.Select("id, is_ephemeral").Where("id = ?", id).First(&c).Error; err != nil {
		t.Fatalf("load conversation %s: %v", id, err)
	}
	return c.IsEphemeral
}

func TestConversationExtraIsEphemeral(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    bool
		wantErr bool
	}{
		{"空串", "", false, false},
		{"空白", "   ", false, false},
		{"空对象", "{}", false, false},
		{"空对象带空白", " { } ", false, false},
		{"true", `{"ephemeral":true}`, true, false},
		{"false", `{"ephemeral":false}`, false, false},
		{"带其它字段", `{"used_tool_ids":["x"],"ephemeral":true}`, true, false},
		{"损坏 JSON", `{bad`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := conversationExtraIsEphemeral(tc.in)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "parse conversation extra") {
					t.Fatalf("conversationExtraIsEphemeral(%q) err = %v, want parse error", tc.in, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("conversationExtraIsEphemeral(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
			}
		})
	}
}

func TestEphemeralFromExtraHelpers(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    bool
		wantErr bool
	}{
		{"空串", "", false, false},
		{"空白", "  ", false, false},
		{"空对象", "{}", false, false},
		{"true", `{"ephemeral":true}`, true, false},
		{"false", `{"ephemeral":false}`, false, false},
		{"损坏 JSON", `{bad`, false, true},
	}
	for _, tc := range cases {
		got, err := ephemeralFromExtraJSON(tc.in)
		if tc.wantErr {
			if err == nil || !strings.Contains(err.Error(), "parse conversation extra") {
				t.Fatalf("%s: 期望包装错误，got %v", tc.name, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if got, err := ephemeralFromExtra(nil); err != nil || got {
		t.Fatalf("nil extra = %v, %v", got, err)
	}
	if got, err := ephemeralFromExtra(&model.ConversationExtra{Ephemeral: true}); err != nil || !got {
		t.Fatalf("extra true = %v, %v", got, err)
	}
	if got, err := ephemeralFromExtra(&model.ConversationExtra{}); err != nil || got {
		t.Fatalf("extra false = %v, %v", got, err)
	}
}

func TestBackfillIsEphemeral_AndAudit(t *testing.T) {
	db := newSvcTestDB(t, &model.Conversation{})
	ctx := context.Background()

	rows := []model.Conversation{
		{ID: "c1", UserID: "u1", Title: "t", Extra: `{"ephemeral":true}`, IsEphemeral: false},  // → true
		{ID: "c2", UserID: "u1", Title: "t", Extra: `{"used_tool_ids":[]}`, IsEphemeral: true}, // → false
		{ID: "c3", UserID: "u1", Title: "t", Extra: "{}", IsEphemeral: true},                   // → false
		{ID: "c4", UserID: "u1", Title: "t", Extra: `{"ephemeral":false}`, IsEphemeral: true},  // → false
		{ID: "c5", UserID: "u1", Title: "t", Extra: `{"ephemeral":false}`, IsEphemeral: false}, // 一致
		{ID: "c6", UserID: "u1", Title: "t", Extra: `{"ephemeral":false}`, IsEphemeral: false}, // 一致
		{ID: "c7", UserID: "u2", Title: "t", Extra: `{"ephemeral":true}`, IsEphemeral: true},   // 一致
		{ID: "c8", UserID: "u2", Title: "t", Extra: "", IsEphemeral: false},                    // 一致
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed conversations: %v", err)
	}

	// 只读统计不改库
	scanned, mismatched, err := BackfillIsEphemeralDry(ctx, db)
	if err != nil || scanned != 8 || mismatched != 4 {
		t.Fatalf("Dry = scanned %d mismatched %d err=%v, want 8/4", scanned, mismatched, err)
	}
	if n, err := CountEphemeralInconsistent(ctx, db); err != nil || n != 4 {
		t.Fatalf("CountEphemeralInconsistent = %d, %v, want 4", n, err)
	}
	if !peColumnIsEphemeral(t, db, "c2") {
		t.Fatal("Dry/Count 不应修改 is_ephemeral 列")
	}

	// 回填
	scanned, updated, err := BackfillIsEphemeral(ctx, db)
	if err != nil || scanned != 8 || updated != 4 {
		t.Fatalf("Backfill = scanned %d updated %d err=%v, want 8/4", scanned, updated, err)
	}
	want := map[string]bool{
		"c1": true, "c2": false, "c3": false, "c4": false,
		"c5": false, "c6": false, "c7": true, "c8": false,
	}
	for id, exp := range want {
		if got := peColumnIsEphemeral(t, db, id); got != exp {
			t.Errorf("%s is_ephemeral = %v, want %v", id, got, exp)
		}
	}

	// 幂等
	scanned, updated, err = BackfillIsEphemeral(ctx, db)
	if err != nil || scanned != 8 || updated != 0 {
		t.Fatalf("二次 Backfill = scanned %d updated %d err=%v, want 8/0", scanned, updated, err)
	}
	if n, err := CountEphemeralInconsistent(ctx, db); err != nil || n != 0 {
		t.Fatalf("回填后不一致数 = %d, %v", n, err)
	}
}

func TestBackfillIsEphemeral_PaginationOverPageSize(t *testing.T) {
	db := newSvcTestDB(t, &model.Conversation{})
	ctx := context.Background()

	const total = 505 // > 一页 500，覆盖翻页
	rows := make([]model.Conversation, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, model.Conversation{
			ID:          fmt.Sprintf("pg-%04d", i),
			UserID:      "u1",
			Title:       "t",
			Extra:       `{"ephemeral":true}`,
			IsEphemeral: false,
		})
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	scanned, mismatched, err := BackfillIsEphemeralDry(ctx, db)
	if err != nil || scanned != total || mismatched != total {
		t.Fatalf("Dry 分页 = %d/%d, %v", scanned, mismatched, err)
	}
	scanned, updated, err := BackfillIsEphemeral(ctx, db)
	if err != nil || scanned != total || updated != total {
		t.Fatalf("Backfill 分页 = %d/%d, %v", scanned, updated, err)
	}
	// 第二页末尾的也更新到
	if !peColumnIsEphemeral(t, db, "pg-0000") || !peColumnIsEphemeral(t, db, "pg-0504") {
		t.Fatal("分页回填未覆盖首尾行")
	}
}

func TestBackfillIsEphemeral_Errors(t *testing.T) {
	ctx := context.Background()

	// 扫描失败：关闭连接
	closedDB := newSvcTestDB(t, &model.Conversation{})
	peCloseDB(t, closedDB)
	if _, _, err := BackfillIsEphemeral(ctx, closedDB); err == nil || !strings.Contains(err.Error(), "backfill is_ephemeral scan") {
		t.Fatalf("Backfill 扫描错误包装: %v", err)
	}
	if _, _, err := BackfillIsEphemeralDry(ctx, closedDB); err == nil || !strings.Contains(err.Error(), "audit is_ephemeral scan") {
		t.Fatalf("Dry 扫描错误包装: %v", err)
	}
	if _, err := CountEphemeralInconsistent(ctx, closedDB); err == nil {
		t.Fatal("CountEphemeralInconsistent 应传播错误")
	}

	// 表缺失
	emptyDB := newSvcTestDB(t, &model.Conversation{})
	if err := emptyDB.Migrator().DropTable(&model.Conversation{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, _, err := BackfillIsEphemeral(ctx, emptyDB); err == nil {
		t.Fatal("表缺失应报错")
	}

	// 损坏 extra：backfill 与只读审计都必须报错，不能默认为非无痕。
	badDB := newSvcTestDB(t, &model.Conversation{})
	if err := badDB.Create(&model.Conversation{ID: "c-bad", UserID: "u1", Title: "t", Extra: `{bad`, IsEphemeral: false}).Error; err != nil {
		t.Fatalf("seed bad extra: %v", err)
	}
	if _, _, err := BackfillIsEphemeral(ctx, badDB); err == nil || !strings.Contains(err.Error(), "parse extra") {
		t.Fatalf("损坏 extra Backfill 应报错: %v", err)
	}
	if _, _, err := BackfillIsEphemeralDry(ctx, badDB); err == nil || !strings.Contains(err.Error(), "parse extra") {
		t.Fatalf("损坏 extra Dry 应报错: %v", err)
	}
	if _, err := CountEphemeralInconsistent(ctx, badDB); err == nil || !strings.Contains(err.Error(), "parse extra") {
		t.Fatalf("损坏 extra Count 应报错: %v", err)
	}

	// set true 更新失败
	trueDB := newSvcTestDB(t, &model.Conversation{})
	if err := trueDB.Create(&model.Conversation{ID: "c1", UserID: "u1", Title: "t", Extra: `{"ephemeral":true}`, IsEphemeral: false}).Error; err != nil {
		t.Fatalf("seed c1: %v", err)
	}
	if err := trueDB.Exec(`CREATE TRIGGER pe_bf_true_abort BEFORE UPDATE OF is_ephemeral ON conversations WHEN NEW.id = 'c1' AND NEW.is_ephemeral = 1 BEGIN SELECT RAISE(ABORT, 'true boom'); END`).Error; err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if _, _, err := BackfillIsEphemeral(ctx, trueDB); err == nil || !strings.Contains(err.Error(), "backfill is_ephemeral set true") {
		t.Fatalf("set true 错误包装: %v", err)
	}

	// set false 更新失败
	falseDB := newSvcTestDB(t, &model.Conversation{})
	if err := falseDB.Create(&model.Conversation{ID: "c2", UserID: "u1", Title: "t", Extra: "{}", IsEphemeral: true}).Error; err != nil {
		t.Fatalf("seed c2: %v", err)
	}
	if err := falseDB.Exec(`CREATE TRIGGER pe_bf_false_abort BEFORE UPDATE OF is_ephemeral ON conversations WHEN NEW.id = 'c2' AND NEW.is_ephemeral = 0 BEGIN SELECT RAISE(ABORT, 'false boom'); END`).Error; err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if _, _, err := BackfillIsEphemeral(ctx, falseDB); err == nil || !strings.Contains(err.Error(), "backfill is_ephemeral set false") {
		t.Fatalf("set false 错误包装: %v", err)
	}
}

func TestConversationRepo_EphemeralColumnDerivation(t *testing.T) {
	repo, db := peSetupConvRepo(t)
	ctx := context.Background()

	// Create：从 extra 派生 is_ephemeral
	conv := &model.Conversation{ID: "c1", UserID: "u1", Title: "无痕", Extra: `{"ephemeral":true}`}
	if err := repo.Create(ctx, conv); err != nil {
		t.Fatalf("Create ephemeral: %v", err)
	}
	if !conv.IsEphemeral || !peColumnIsEphemeral(t, db, "c1") {
		t.Fatalf("Create 应派生 is_ephemeral=true: conv=%v column=%v", conv.IsEphemeral, peColumnIsEphemeral(t, db, "c1"))
	}
	normal := &model.Conversation{ID: "c2", UserID: "u1", Title: "普通", Extra: "{}"}
	if err := repo.Create(ctx, normal); err != nil {
		t.Fatalf("Create normal: %v", err)
	}
	if normal.IsEphemeral || peColumnIsEphemeral(t, db, "c2") {
		t.Fatal("普通会话 is_ephemeral 应为 false")
	}
	emptyExtra := &model.Conversation{ID: "c2b", UserID: "u1", Title: "空 extra", Extra: "  "}
	if err := repo.Create(ctx, emptyExtra); err != nil || emptyExtra.IsEphemeral {
		t.Fatalf("空 extra Create: err=%v eph=%v", err, emptyExtra.IsEphemeral)
	}
	bad := &model.Conversation{ID: "cbad", UserID: "u1", Title: "坏", Extra: `{bad`}
	if err := repo.Create(ctx, bad); err == nil || !strings.Contains(err.Error(), "derive is_ephemeral") {
		t.Fatalf("Create 损坏 extra 应报错: %v", err)
	}
	if got, _ := repo.FindByID(ctx, "cbad"); got != nil {
		t.Fatal("Create 失败不应落库")
	}

	// Update：显式同步 is_ephemeral（true / false 都写）
	c1, _ := repo.FindByID(ctx, "c1")
	c1.Extra = `{"ephemeral":false}`
	c1.Title = "改名"
	if err := repo.Update(ctx, c1); err != nil {
		t.Fatalf("Update off: %v", err)
	}
	if peColumnIsEphemeral(t, db, "c1") {
		t.Fatal("Update 关闭无痕后列应为 false")
	}
	c2, _ := repo.FindByID(ctx, "c2")
	c2.Extra = `{"ephemeral":true}`
	if err := repo.Update(ctx, c2); err != nil {
		t.Fatalf("Update on: %v", err)
	}
	if !peColumnIsEphemeral(t, db, "c2") {
		t.Fatal("Update 开启无痕后列应为 true")
	}
	c2Bad, _ := repo.FindByID(ctx, "c2")
	c2Bad.Extra = `{bad`
	if err := repo.Update(ctx, c2Bad); err == nil || !strings.Contains(err.Error(), "derive is_ephemeral") {
		t.Fatalf("Update 损坏 extra 应报错: %v", err)
	}
	if !peColumnIsEphemeral(t, db, "c2") {
		t.Fatal("Update 失败不应改动已有 is_ephemeral")
	}

	// SaveExtra：true/false/nil 同步列
	if err := repo.SaveExtra(ctx, "c2b", &model.ConversationExtra{Ephemeral: true}); err != nil {
		t.Fatalf("SaveExtra true: %v", err)
	}
	if !peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("SaveExtra true 列应为 true")
	}
	if err := repo.SaveExtra(ctx, "c2b", &model.ConversationExtra{Ephemeral: false}); err != nil {
		t.Fatalf("SaveExtra false: %v", err)
	}
	if peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("SaveExtra false 列应显式写回 false")
	}
	if err := repo.SaveExtra(ctx, "c2b", &model.ConversationExtra{Ephemeral: true}); err != nil {
		t.Fatalf("SaveExtra true2: %v", err)
	}
	if err := repo.SaveExtra(ctx, "c2b", nil); err != nil {
		t.Fatalf("SaveExtra nil: %v", err)
	}
	if peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("SaveExtra nil 应清除无痕")
	}
	extra, err := repo.GetExtra(ctx, "c2b")
	if err != nil || extra == nil || extra.Ephemeral {
		t.Fatalf("SaveExtra nil 后 extra = %+v, %v", extra, err)
	}

	// UpdateExtraField：事务内同步列
	if err := repo.UpdateExtraField(ctx, "c2b", func(e *model.ConversationExtra) {
		e.Ephemeral = true
		e.UsedToolIDs = []string{"x"}
	}); err != nil {
		t.Fatalf("UpdateExtraField: %v", err)
	}
	if !peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("UpdateExtraField true 列应为 true")
	}
	extra, _ = repo.GetExtra(ctx, "c2b")
	if extra == nil || !extra.Ephemeral || len(extra.UsedToolIDs) != 1 || extra.UsedToolIDs[0] != "x" {
		t.Fatalf("UpdateExtraField extra: %+v", extra)
	}
	if err := repo.UpdateExtraField(ctx, "c2b", func(e *model.ConversationExtra) {
		e.Ephemeral = false
	}); err != nil {
		t.Fatalf("UpdateExtraField false: %v", err)
	}
	if peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("UpdateExtraField false 列应写回 false")
	}
	if err := repo.UpdateExtraField(ctx, "missing", func(e *model.ConversationExtra) {}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("UpdateExtraField 不存在会话应 ErrRecordNotFound，got %v", err)
	}
	if err := db.Model(&model.Conversation{}).Where("id = ?", "c2b").Update("extra", `{bad`).Error; err != nil {
		t.Fatalf("corrupt extra: %v", err)
	}
	if err := repo.UpdateExtraField(ctx, "c2b", func(e *model.ConversationExtra) {}); err == nil {
		t.Fatal("UpdateExtraField 损坏 extra 应报错")
	}
	if err := db.Model(&model.Conversation{}).Where("id = ?", "c2b").Update("extra", `{"ephemeral":false}`).Error; err != nil {
		t.Fatalf("restore extra: %v", err)
	}

	// UpdateEphemeral：列与 extra 同步
	if err := repo.UpdateEphemeral(ctx, "c2b", true); err != nil {
		t.Fatalf("UpdateEphemeral true: %v", err)
	}
	if !peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("UpdateEphemeral true 列应为 true")
	}
	if err := repo.UpdateEphemeral(ctx, "c2b", false); err != nil {
		t.Fatalf("UpdateEphemeral false: %v", err)
	}
	if peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("UpdateEphemeral false 列应为 false")
	}
	// 损坏 extra 时报错，不改列
	if err := db.Model(&model.Conversation{}).Where("id = ?", "c2b").UpdateColumn("extra", `{bad`).Error; err != nil {
		t.Fatalf("corrupt extra2: %v", err)
	}
	if err := repo.UpdateEphemeral(ctx, "c2b", true); err == nil {
		t.Fatal("UpdateEphemeral 损坏 extra 应报错")
	}
	if peColumnIsEphemeral(t, db, "c2b") {
		t.Fatal("UpdateEphemeral 失败不应改列")
	}

	// IsEphemeral 读列（不存在 false,nil）
	if eph, err := repo.IsEphemeral(ctx, "c1"); err != nil || eph {
		t.Fatalf("IsEphemeral c1 = %v, %v", eph, err)
	}
	if eph, err := repo.IsEphemeral(ctx, "missing"); err != nil || eph {
		t.Fatalf("IsEphemeral missing = %v, %v", eph, err)
	}
	// 列被直接改成 true 时，IsEphemeral 信列不信 extra
	if err := db.Model(&model.Conversation{}).Where("id = ?", "c1").UpdateColumn("is_ephemeral", true).Error; err != nil {
		t.Fatalf("flip column: %v", err)
	}
	if eph, err := repo.IsEphemeral(ctx, "c1"); err != nil || !eph {
		t.Fatalf("IsEphemeral 应读列: %v, %v", eph, err)
	}

	// 错误分支：关闭连接
	closedRepo, closedDB := func() (*ConversationRepo, *gorm.DB) {
		db2 := newSvcTestDB(t, &model.Conversation{})
		r := NewConversationRepo(db2, NewConversationRuntime())
		peCloseDB(t, db2)
		return r, db2
	}()
	if _, err := closedRepo.IsEphemeral(ctx, "c1"); err == nil {
		t.Fatal("IsEphemeral 关闭连接应报错")
	}
	if err := closedRepo.SaveExtra(ctx, "c1", nil); err == nil {
		t.Fatal("SaveExtra 关闭连接应报错")
	}
	if err := closedRepo.Update(ctx, &model.Conversation{ID: "c1", Extra: "{}"}); err == nil {
		t.Fatal("Update 关闭连接应报错")
	}
	if err := closedRepo.Create(ctx, &model.Conversation{ID: "cx", UserID: "u1", Extra: "{}"}); err == nil {
		t.Fatal("Create 关闭连接应报错")
	}
	if _, err := closedRepo.GetExtra(ctx, "c1"); err == nil {
		t.Fatal("GetExtra 关闭连接应报错")
	}
	_ = closedDB
}
