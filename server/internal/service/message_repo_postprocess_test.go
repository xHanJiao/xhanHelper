package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupPostProcessMessageRepo(t *testing.T) (*MessageRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "msg.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewMessageRepo(db, NewConversationRuntime()), db
}

func seedPostProcessMessage(t *testing.T, db *gorm.DB, m model.Message) {
	t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if err := db.Create(&m).Error; err != nil {
		t.Fatalf("seed msg %s: %v", m.ID, err)
	}
}

func TestMessageCursorCodec(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 2, 3, 123456000, time.FixedZone("CST", 8*3600))
	cur := EncodeMessageCursor(at, "m1")
	coord, err := DecodeMessageCursor(cur)
	if err != nil || coord.ID != "m1" || !coord.Time.Equal(at) || coord.Time.Location() == nil {
		t.Fatalf("roundtrip failed: coord=%+v err=%v cur=%s", coord, err, cur)
	}
	if EncodeMessageCursor(time.Time{}, "m1") != "" || EncodeMessageCursor(at, "") != "" {
		t.Fatal("empty coord should encode to empty string")
	}
	if c, err := DecodeMessageCursor(""); err != nil || !c.Time.IsZero() || c.ID != "" {
		t.Fatalf("empty decode: %+v %v", c, err)
	}
	if _, err := DecodeMessageCursor("not-json"); err == nil || !strings.Contains(err.Error(), "decode message cursor") {
		t.Fatalf("corrupt json should error: %v", err)
	}
	if _, err := DecodeMessageCursor(`{"t":"bad-time","id":"m1"}`); err == nil || !strings.Contains(err.Error(), "time") {
		t.Fatalf("bad time should error: %v", err)
	}
	if _, err := DecodeMessageCursor(`{"t":"2026-12-01T10:00:00Z"}`); err == nil {
		t.Fatal("missing id should error")
	}
}

func TestMessageRepo_ListUserMessagesAfterCoord(t *testing.T) {
	repo, db := setupPostProcessMessageRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedPostProcessMessage(t, db, model.Message{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q1", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "u1b", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q1b", CreatedAt: base}) // 同毫秒 id 更大
	seedPostProcessMessage(t, db, model.Message{ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "a", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "tool", ConversationID: "c1", UserID: "u1", Role: "tool", Content: "t", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "del", ConversationID: "c1", UserID: "u1", Role: "user", Content: "del", Status: model.MsgStatusDeleted, CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "int", ConversationID: "c1", UserID: "u1", Role: "user", Content: "int", IsInternal: true, CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "sub", ConversationID: "c1", UserID: "u1", Role: "user", Content: "sub", IsSubAgent: true, CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "other", ConversationID: "c1", UserID: "u1", Role: "user", Content: "other", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "u2", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q2", CreatedAt: base.Add(time.Second)})
	seedPostProcessMessage(t, db, model.Message{ID: "c2u1", ConversationID: "c2", UserID: "u1", Role: "user", Content: "c2q", CreatedAt: base})

	all, err := repo.ListUserMessagesAfterCoord(ctx, "c1", time.Time{}, "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range all {
		ids = append(ids, m.ID)
	}
	want := []string{"other", "u1", "u1b", "u2"}
	if len(ids) != len(want) {
		t.Fatalf("filter wrong: %v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("order/filter wrong: got %v want %v", ids, want)
		}
	}
	// 同毫秒严格大于边界（id tie-break）
	after, err := repo.ListUserMessagesAfterCoord(ctx, "c1", base, "u1")
	if err != nil {
		t.Fatal(err)
	}
	var afterIDs []string
	for _, m := range after {
		afterIDs = append(afterIDs, m.ID)
	}
	if strings.Join(afterIDs, ",") != "u1b,u2" {
		t.Fatalf("after coord wrong: %v", afterIDs)
	}
	// 错误路径
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.ListUserMessagesAfterCoord(ctx, "c1", time.Time{}, ""); err == nil || !strings.Contains(err.Error(), "list user messages after coord") {
		t.Fatalf("closed db error = %v", err)
	}
}

func TestMessageRepo_LatestAndPreviousCoords(t *testing.T) {
	repo, db := setupPostProcessMessageRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedPostProcessMessage(t, db, model.Message{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q1", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "u2", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q2", CreatedAt: base.Add(time.Second)})
	seedPostProcessMessage(t, db, model.Message{ID: "u2b", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q2b", CreatedAt: base.Add(time.Second)})
	seedPostProcessMessage(t, db, model.Message{ID: "a2", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "a2", CreatedAt: base.Add(2 * time.Second)})
	seedPostProcessMessage(t, db, model.Message{ID: "u3", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q3", CreatedAt: base.Add(3 * time.Second)})
	seedPostProcessMessage(t, db, model.Message{ID: "c2u1", ConversationID: "c2", UserID: "u1", Role: "user", Content: "c2q", CreatedAt: base})
	seedPostProcessMessage(t, db, model.Message{ID: "del", ConversationID: "c2", UserID: "u1", Role: "user", Content: "del", Status: model.MsgStatusDeleted, CreatedAt: base.Add(time.Second)})

	latest, err := repo.LatestUserMessageCoords(ctx, []string{"c1", "c2", "c3"})
	if err != nil {
		t.Fatal(err)
	}
	if c1, err := DecodeMessageCursor(latest["c1"]); err != nil || c1.ID != "u3" || !c1.Time.Equal(base.Add(3*time.Second)) {
		t.Fatalf("latest c1 wrong: %+v err=%v", c1, err)
	}
	if c2, err := DecodeMessageCursor(latest["c2"]); err != nil || c2.ID != "c2u1" {
		t.Fatalf("latest c2 wrong: %+v err=%v", c2, err)
	}
	if _, ok := latest["c3"]; ok {
		t.Fatal("c3 has no messages, should not appear")
	}

	prev, err := repo.PreviousUserMessageCoordsBefore(ctx, map[string]MessageCoord{
		"c1": {Time: base.Add(time.Second), ID: "u2"}, // 同毫秒严格 <：u1
		"c2": {Time: base, ID: "c2u1"},                // 起点即第一条 → 空串
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := DecodeMessageCursor(prev["c1"]); err != nil || c.ID != "u1" || !c.Time.Equal(base) {
		t.Fatalf("prev c1 wrong: %+v err=%v", c, err)
	}
	if prev["c2"] != "" {
		t.Fatalf("prev c2 should be empty, got %q", prev["c2"])
	}
	// 起点在第一轮 user 之后、assistant 之后 → 取更早的 user
	prev2, err := repo.PreviousUserMessageCoordsBefore(ctx, map[string]MessageCoord{
		"c1": {Time: base.Add(2 * time.Second), ID: "a2"},
	})
	if err != nil || prev2["c1"] == "" {
		t.Fatalf("prev2: %v err=%v", prev2, err)
	}
	if c, err := DecodeMessageCursor(prev2["c1"]); err != nil || c.ID != "u2b" {
		t.Fatalf("prev2 should pick tie-break latest id u2b: %+v err=%v", c, err)
	}
	// 空输入
	if out, err := repo.PreviousUserMessageCoordsBefore(ctx, nil); err != nil || len(out) != 0 {
		t.Fatalf("empty starts: %v err=%v", out, err)
	}
	// Tx 版本
	var txPrev map[string]string
	if err := db.Transaction(func(tx *gorm.DB) error {
		var terr error
		txPrev, terr = repo.PreviousUserMessageCoordsBeforeTx(tx, map[string]MessageCoord{
			"c1": {Time: base.Add(time.Second), ID: "u2b"},
		})
		return terr
	}); err != nil {
		t.Fatalf("tx version: %v", err)
	}
	if c, err := DecodeMessageCursor(txPrev["c1"]); err != nil || c.ID != "u2" {
		t.Fatalf("tx prev wrong: %+v err=%v", c, err)
	}
	// GetByIDsAnyStatusTx
	if err := db.Transaction(func(tx *gorm.DB) error {
		got, gerr := repo.GetByIDsAnyStatusTx(tx, []string{"u1", "del", "missing"})
		if gerr != nil {
			return gerr
		}
		if len(got) != 2 || got["del"] == nil || got["missing"] != nil {
			t.Fatalf("GetByIDsAnyStatusTx wrong: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 错误路径
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.LatestUserMessageCoords(ctx, []string{"c1"}); err == nil {
		t.Fatal("LatestUserMessageCoords closed db should error")
	}
	if _, err := repo.PreviousUserMessageCoordsBefore(ctx, map[string]MessageCoord{"c1": {Time: base, ID: "x"}}); err == nil {
		t.Fatal("PreviousUserMessageCoordsBefore closed db should error")
	}
}

func TestMessageRepo_GetByIDsAnyStatusTxEmptyAndError(t *testing.T) {
	repo, db := setupPostProcessMessageRepo(t)
	if err := db.Transaction(func(tx *gorm.DB) error {
		got, err := repo.GetByIDsAnyStatusTx(tx, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("empty ids should return empty map: %+v err=%v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		_, err := repo.GetByIDsAnyStatusTx(tx, []string{"m1"})
		if err == nil || !strings.Contains(err.Error(), "get messages by ids any status (tx)") {
			t.Fatalf("query error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
