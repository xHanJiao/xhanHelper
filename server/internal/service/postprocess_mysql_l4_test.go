package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
)

// L4 MySQL 兼容验证（docs/design/context-compaction-only/test-plan.md §7）。
// 通过 XHAN_MYSQL_TEST_DSN 在 dev MySQL 测试库运行，未设置时跳过；所有测试行用唯一前缀创建并清理。
func setupL4MySQLDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("XHAN_MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("XHAN_MYSQL_TEST_DSN 未设置，跳过 L4 MySQL 验证")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("mysql sql.DB: %v", err)
	}
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping mysql: %v", err)
	}
	sqlDB.SetMaxOpenConns(10)
	var name string
	if err := db.Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatalf("select database(): %v", err)
	}
	lower := strings.ToLower(name)
	if name == "" || strings.Contains(lower, "prod") || name == "xhan_helper" {
		t.Fatalf("refuse non-dev MySQL database %q（L4 只允许 dev 测试库）", name)
	}
	return db
}

func l4Uniq() string { return fmt.Sprintf("l4pp%d", time.Now().UnixNano()) }

func TestL4MySQL_PostProcessStateStrictWriteAndTruncate(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	if err := db.AutoMigrate(&model.PostProcessState{}); err != nil {
		t.Fatalf("automigrate postprocess_states: %v", err)
	}
	uniq := l4Uniq()
	consumer := uniq + "_cons"
	scopeID := uniq + "_scope"
	t.Cleanup(func() {
		if err := db.Where("consumer = ? AND scope_id = ?", consumer, scopeID).Delete(&model.PostProcessState{}).Error; err != nil {
			t.Errorf("cleanup postprocess_states: %v", err)
		}
	})

	// 验证 MySQL 实际建表类型：主键三列、LastError varchar(512)、时间列 datetime(3)。
	var cols []struct {
		ColumnName   string
		DataType     string
		CharMaxLen   int
		DatetimePrec int
	}
	if err := db.Raw(`SELECT COLUMN_NAME AS column_name, DATA_TYPE AS data_type,
		COALESCE(CHARACTER_MAXIMUM_LENGTH, 0) AS char_max_len,
		COALESCE(DATETIME_PRECISION, 0) AS datetime_prec
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'postprocess_states'
		AND COLUMN_NAME IN ('last_error','last_run_at','updated_at')`).Scan(&cols).Error; err != nil {
		t.Fatalf("inspect columns: %v", err)
	}
	gotCols := map[string][2]string{}
	for _, c := range cols {
		gotCols[c.ColumnName] = [2]string{c.DataType, fmt.Sprintf("%d/%d", c.CharMaxLen, c.DatetimePrec)}
	}
	if gotCols["last_error"] != [2]string{"varchar", "512/0"} {
		t.Fatalf("last_error column = %+v, want varchar(512)", gotCols["last_error"])
	}
	if g := gotCols["last_run_at"]; g[0] != "datetime" || !strings.HasSuffix(g[1], "/3") {
		t.Fatalf("last_run_at column = %+v, want datetime with precision 3", g)
	}

	repo := NewPostProcessStateRepo(db)
	at := time.Now().Truncate(time.Millisecond)
	// MySQL STRICT_TRANS_TABLES 下不截断会 1406；600 个中文字符超 512 列宽。
	longErr := strings.Repeat("错", 600) + "END"
	if err := repo.SaveError(ctx, consumer, "conversation", scopeID, longErr, at); err != nil {
		t.Fatalf("SaveError long message should truncate and write in strict mode: %v", err)
	}
	st, err := repo.Get(ctx, consumer, "conversation", scopeID)
	if err != nil || st == nil {
		t.Fatalf("get after SaveError: %+v err=%v", st, err)
	}
	if st.LastError != string([]rune(longErr)[:PostProcessLastErrorMaxRunes]) {
		t.Fatalf("LastError should be truncated to %d runes, got %d", PostProcessLastErrorMaxRunes, utf8.RuneCountInString(st.LastError))
	}
	if st.Cursor != "" || st.LastRunAt == nil || !st.LastRunAt.Equal(at) {
		t.Fatalf("first error row wrong: %+v (want at=%v)", st, at)
	}

	// 成功推进 cursor + 清 error；随后失败保留 cursor 不动。
	if err := repo.SaveError(ctx, consumer, "conversation", scopeID, "first", at); err != nil {
		t.Fatalf("SaveError first: %v", err)
	}
	at2 := at.Add(time.Second)
	if err := repo.SaveSuccess(ctx, consumer, "conversation", scopeID, `{"t":"2026-01-02T03:04:05.123Z"}`, at2); err != nil {
		t.Fatalf("SaveSuccess: %v", err)
	}
	st, _ = repo.Get(ctx, consumer, "conversation", scopeID)
	if st == nil || st.Cursor != `{"t":"2026-01-02T03:04:05.123Z"}` || st.LastError != "" || st.LastRunAt == nil || !st.LastRunAt.Equal(at2) {
		t.Fatalf("after SaveSuccess wrong: %+v", st)
	}
	at3 := at2.Add(time.Second)
	if err := repo.SaveError(ctx, consumer, "conversation", scopeID, "boom", at3); err != nil {
		t.Fatalf("SaveError after success: %v", err)
	}
	st, _ = repo.Get(ctx, consumer, "conversation", scopeID)
	if st == nil || st.Cursor != `{"t":"2026-01-02T03:04:05.123Z"}` || st.LastError != "boom" || st.LastRunAt == nil || !st.LastRunAt.Equal(at3) {
		t.Fatalf("SaveError should keep cursor: %+v", st)
	}
}

func TestL4MySQL_UserMemoryCursorDatetime3AndRank(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	repo := NewUserMemoryRepo(db)
	uniq := l4Uniq()
	uid := uniq + "_u"
	t.Cleanup(func() {
		if err := db.Where("user_id = ?", uid).Delete(&model.UserMemory{}).Error; err != nil {
			t.Errorf("cleanup user_memories: %v", err)
		}
	})
	insert := func(id, value, at string) {
		t.Helper()
		err := db.Exec(`INSERT INTO user_memories
			(id, user_id, memory_key, content_hash, memory_value, source, rating, confirm_count, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'inline', 0, 0, ?, ?)`,
			id, uid, id, "h_"+id, value, at, at).Error
		if err != nil {
			t.Fatalf("insert memory %s: %v", id, err)
		}
	}
	alpha := uniq + "_a"
	beta := uniq + "_b"
	gamma := uniq + "_g"
	delta := uniq + "_d"
	eps := uniq + "_e"
	insert(alpha, "alpha", "2026-01-02 03:04:05.123")
	insert(beta, "beta", "2026-01-02 03:04:05.123")
	insert(delta, "delta-older", "2026-01-02 03:04:05.122")

	// MySQL datetime(3)：LatestMemoryUpdatesByUsers 用 RANK() 取 MAX(updated_at) + 同刻全部 ID。
	updates, err := repo.LatestMemoryUpdatesByUsers(ctx, []string{uid})
	if err != nil {
		t.Fatalf("LatestMemoryUpdatesByUsers: %v", err)
	}
	u, ok := updates[uid]
	if !ok || len(u.IDs) != 2 || u.IDs[0] != alpha || u.IDs[1] != beta {
		t.Fatalf("latest same-ms ids wrong: %+v", u)
	}
	if u.UpdatedAt.Nanosecond()%int(time.Millisecond) != 0 {
		t.Fatalf("updated_at should be datetime(3), got ns=%d", u.UpdatedAt.Nanosecond())
	}

	// ids 非空走 NOT IN：同毫秒已处理 ID 排除，迟到的同毫秒新 ID（gamma）不丢；更晚的 eps 也返回。
	got, err := repo.ListChangedAfter(ctx, uid, u.UpdatedAt, u.IDs, 10)
	if err != nil {
		t.Fatalf("ListChangedAfter same-ms no new: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("same-ms processed ids should be excluded, got %+v", got)
	}
	insert(gamma, "gamma", "2026-01-02 03:04:05.123")
	got, err = repo.ListChangedAfter(ctx, uid, u.UpdatedAt, u.IDs, 10)
	if err != nil {
		t.Fatalf("ListChangedAfter late same-ms: %v", err)
	}
	if len(got) != 1 || got[0].ID != gamma {
		t.Fatalf("late same-ms id should be returned, got %+v", got)
	}
	insert(eps, "eps", "2026-01-02 03:04:05.124")
	got, err = repo.ListChangedAfter(ctx, uid, u.UpdatedAt, u.IDs, 10)
	if err != nil {
		t.Fatalf("ListChangedAfter later row: %v", err)
	}
	if len(got) != 2 || got[0].ID != gamma || got[1].ID != eps {
		t.Fatalf("ordered changed rows wrong: %+v", got)
	}

	// ids 为空走 updated_at >= t：同毫秒全量返回（含已处理 ID），旧行 delta 不返回。
	got, err = repo.ListChangedAfter(ctx, uid, u.UpdatedAt, nil, 10)
	if err != nil {
		t.Fatalf("ListChangedAfter >= t: %v", err)
	}
	if len(got) != 4 || got[0].ID != alpha || got[1].ID != beta || got[2].ID != gamma || got[3].ID != eps {
		t.Fatalf(">= t should return same-ms and later rows (older excluded): %+v", got)
	}
}

func TestL4MySQL_DelayedTaskConditionalUpdatesConcurrent(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	repo := NewDelayedTaskRepo(db)
	uniq := l4Uniq()
	mkTask := func(suffix string) string {
		id := uniq + "_" + suffix
		task := &model.DelayedTask{
			ID:        id,
			UserID:    uniq + "_u",
			TaskType:  model.DelayedTaskTypeConversationIdle,
			TaskMeta:  `{"conv_id":"` + uniq + `_c"}`,
			Status:    "pending",
			ProcessAt: time.Now().Add(time.Hour).Truncate(time.Millisecond),
		}
		if err := repo.Create(ctx, task); err != nil {
			t.Fatalf("create task %s: %v", suffix, err)
		}
		t.Cleanup(func() {
			if err := db.Where("id = ?", id).Delete(&model.DelayedTask{}).Error; err != nil {
				t.Errorf("cleanup delayed task: %v", err)
			}
		})
		return id
	}

	// 多连接并发条件重试：仅一个连接能命中旧 process_at，另一个 RowsAffected=0。
	id := mkTask("race")
	stored, err := repo.FindByID(ctx, id)
	if err != nil || stored == nil {
		t.Fatalf("FindByID: %+v err=%v", stored, err)
	}
	var wg sync.WaitGroup
	affected := make([]int64, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			affected[i], errs[i] = repo.ScheduleRetryIfUnchanged(ctx, id, 0, stored.ProcessAt, 2*time.Minute)
		}(i)
	}
	wg.Wait()
	var total int64
	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("ScheduleRetryIfUnchanged goroutine %d: %v", i, errs[i])
		}
		total += affected[i]
	}
	if total != 1 {
		t.Fatalf("exactly one conditional retry should win, got affected=%v", affected)
	}
	if n, err := repo.MarkDoneIfUnchanged(ctx, id, stored.ProcessAt); err != nil || n != 0 {
		t.Fatalf("stale MarkDoneIfUnchanged should be 0 affected: n=%d err=%v", n, err)
	}
	cur, _ := repo.FindByID(ctx, id)
	if cur == nil || cur.Status != "pending" || cur.RetryCount != 1 {
		t.Fatalf("task after conditional retry wrong: %+v", cur)
	}
	if n, err := repo.MarkDoneIfUnchanged(ctx, id, cur.ProcessAt); err != nil || n != 1 {
		t.Fatalf("current MarkDoneIfUnchanged should affect 1: n=%d err=%v", n, err)
	}

	// debounce 后：旧 process_at 的条件重试/失败不得覆写新的 process_at，也不改 status。
	id2 := mkTask("debounce")
	stored2, _ := repo.FindByID(ctx, id2)
	newAt := stored2.ProcessAt.Add(30 * time.Minute).Truncate(time.Millisecond)
	if err := repo.UpdateProcessAtAndMeta(ctx, id2, newAt, `{"conv_id":"`+uniq+`_c"}`); err != nil {
		t.Fatalf("debounce UpdateProcessAtAndMeta: %v", err)
	}
	if n, err := repo.ScheduleRetryIfUnchanged(ctx, id2, 0, stored2.ProcessAt, 2*time.Minute); err != nil || n != 0 {
		t.Fatalf("debounced ScheduleRetryIfUnchanged should be 0: n=%d err=%v", n, err)
	}
	if n, err := repo.MarkFailedIfUnchanged(ctx, id2, 2, stored2.ProcessAt); err != nil || n != 0 {
		t.Fatalf("debounced MarkFailedIfUnchanged should be 0: n=%d err=%v", n, err)
	}
	cur2, _ := repo.FindByID(ctx, id2)
	if cur2 == nil || cur2.Status != "pending" || cur2.RetryCount != 0 || !cur2.ProcessAt.Equal(newAt) {
		t.Fatalf("debounced task should keep new process_at/pending: %+v (want %v)", cur2, newAt)
	}
	if n, err := repo.MarkFailedIfUnchanged(ctx, id2, 2, newAt); err != nil || n != 1 {
		t.Fatalf("current MarkFailedIfUnchanged should affect 1: n=%d err=%v", n, err)
	}
	cur2, _ = repo.FindByID(ctx, id2)
	if cur2 == nil || cur2.Status != "failed" || cur2.RetryCount != 3 {
		t.Fatalf("failed task state wrong: %+v", cur2)
	}
}

func TestL4MySQL_ConversationBeginPurgeAndPatchSerial(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	uniq := l4Uniq()
	stateRepo := NewPostProcessStateRepo(db)
	consumer := uniq + "_cons"

	seed := func(suffix string) (convID, msgID string) {
		convID = uniq + "_c" + suffix
		msgID = uniq + "_m" + suffix
		if err := db.Exec(`INSERT INTO conversations
			(id, user_id, title, is_deleted, is_default, mode, extra, created_at, updated_at)
			VALUES (?, ?, 'l4', 0, 0, 'work', '{"ephemeral":true}', NOW(3), NOW(3))`,
			convID, uniq+"_u").Error; err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
		if err := db.Exec(`INSERT INTO messages
			(id, conversation_id, user_id, role, content, is_internal, is_sub_agent, status, created_at)
			VALUES (?, ?, ?, 'user', 'hello', 0, 0, ?, NOW(3))`,
			msgID, convID, uniq+"_u", model.MsgStatusNormal).Error; err != nil {
			t.Fatalf("insert message: %v", err)
		}
		if err := stateRepo.SaveSuccess(ctx, consumer, "conversation", convID, "cursor", time.Now()); err != nil {
			t.Fatalf("save state: %v", err)
		}
		t.Cleanup(func() {
			if err := db.Exec("DELETE FROM messages WHERE conversation_id = ?", convID).Error; err != nil {
				t.Errorf("cleanup messages: %v", err)
			}
			if err := db.Where("scope_type = ? AND scope_id = ?", "conversation", convID).Delete(&model.PostProcessState{}).Error; err != nil {
				t.Errorf("cleanup states: %v", err)
			}
			if err := db.Exec("DELETE FROM conversations WHERE id = ?", convID).Error; err != nil {
				t.Errorf("cleanup conversation: %v", err)
			}
		})
		return convID, msgID
	}

	// 串行：BeginPurge 隐藏会话 + 删消息域水位；PATCH false 在已隐藏后返回 not found；FinishPurge 硬删会话行且幂等。
	convID, msgID := seed("1")
	repo := NewConversationRepo(db)
	scope, found, err := repo.BeginPurge(ctx, convID)
	if err != nil || !found || len(scope) != 1 || scope[0] != convID {
		t.Fatalf("BeginPurge: scope=%v found=%v err=%v", scope, found, err)
	}
	if err := repo.UpdateEphemeral(ctx, convID, false); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("PATCH after BeginPurge should be ErrRecordNotFound, got %v", err)
	}
	var conv model.Conversation
	if err := db.Where("id = ?", convID).First(&conv).Error; err != nil || !conv.IsDeleted {
		t.Fatalf("conversation should be soft-hidden: %+v err=%v", conv, err)
	}
	var msg model.Message
	if err := db.Where("id = ?", msgID).First(&msg).Error; err != nil || msg.Status != model.MsgStatusDeleted {
		t.Fatalf("message should be marked deleted: %+v err=%v", msg, err)
	}
	if st, err := stateRepo.Get(ctx, consumer, "conversation", convID); err != nil || st != nil {
		t.Fatalf("conversation-scoped state should be purged: %+v err=%v", st, err)
	}
	// MySQL messages 有 FK 指向 conversations：Stage B 必须先 PurgeMessageBatch 再 FinishPurge。
	if n, err := repo.PurgeMessageBatch(ctx, scope, 100); err != nil || n != 1 {
		t.Fatalf("PurgeMessageBatch should delete 1 message: n=%d err=%v", n, err)
	}
	if err := repo.FinishPurge(ctx, scope); err != nil {
		t.Fatalf("FinishPurge: %v", err)
	}
	if err := repo.FinishPurge(ctx, scope); err != nil {
		t.Fatalf("FinishPurge idempotent: %v", err)
	}
	var cnt int64
	if err := db.Model(&model.Conversation{}).Where("id = ?", convID).Count(&cnt).Error; err != nil || cnt != 0 {
		t.Fatalf("conversation should be hard-deleted, count=%d err=%v", cnt, err)
	}

	// 并发：BeginPurge 与 PATCH false 用两个 repo 实例（独立 extraLock）竞争，靠 DB 行锁/事务复查保一致。
	convID2, msgID2 := seed("2")
	repoA, repoB := NewConversationRepo(db), NewConversationRepo(db)
	var wg sync.WaitGroup
	var scope2 []string
	var found2 bool
	var purgeErr, patchErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		scope2, found2, purgeErr = repoA.BeginPurge(ctx, convID2)
	}()
	go func() {
		defer wg.Done()
		patchErr = repoB.UpdateEphemeral(ctx, convID2, false)
	}()
	wg.Wait()
	if purgeErr != nil {
		t.Fatalf("concurrent BeginPurge: %v", purgeErr)
	}
	var conv2 model.Conversation
	if err := db.Where("id = ?", convID2).First(&conv2).Error; err != nil {
		t.Fatalf("reload conv2: %v", err)
	}
	var msg2 model.Message
	if err := db.Where("id = ?", msgID2).First(&msg2).Error; err != nil {
		t.Fatalf("reload msg2: %v", err)
	}
	st2, err := stateRepo.Get(ctx, consumer, "conversation", convID2)
	if err != nil {
		t.Fatalf("reload state2: %v", err)
	}
	if found2 {
		if len(scope2) != 1 || scope2[0] != convID2 || !conv2.IsDeleted || msg2.Status != model.MsgStatusDeleted || st2 != nil {
			t.Fatalf("purge-won race inconsistent: scope=%v conv=%+v msg=%+v state=%+v", scope2, conv2, msg2, st2)
		}
		if !errors.Is(patchErr, gorm.ErrRecordNotFound) {
			t.Fatalf("purge-won PATCH should be ErrRecordNotFound, got %v", patchErr)
		}
		if n, err := repoA.PurgeMessageBatch(ctx, scope2, 100); err != nil || n != 1 {
			t.Fatalf("PurgeMessageBatch race: n=%d err=%v", n, err)
		}
		if err := repoA.FinishPurge(ctx, scope2); err != nil {
			t.Fatalf("FinishPurge race: %v", err)
		}
	} else {
		if patchErr != nil {
			t.Fatalf("patch-won PATCH err=%v", patchErr)
		}
		if conv2.IsDeleted || msg2.Status != model.MsgStatusNormal || st2 == nil {
			t.Fatalf("patch-won race inconsistent: conv=%+v msg=%+v state=%+v", conv2, msg2, st2)
		}
	}
}

func TestL4MySQL_GetByIDsAnyStatusAndWindowQueries(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	uniq := l4Uniq()
	convID := uniq + "_c"
	uid := uniq + "_u"
	t.Cleanup(func() {
		if err := db.Exec("DELETE FROM messages WHERE conversation_id = ?", convID).Error; err != nil {
			t.Errorf("cleanup messages: %v", err)
		}
		if err := db.Exec("DELETE FROM conversations WHERE id = ?", convID).Error; err != nil {
			t.Errorf("cleanup conversation: %v", err)
		}
	})
	if err := db.Exec(`INSERT INTO conversations
		(id, user_id, title, is_deleted, is_default, mode, extra, created_at, updated_at)
		VALUES (?, ?, 'l4', 0, 0, 'work', '{}', NOW(3), NOW(3))`, convID, uid).Error; err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	insertMsg := func(id, role string, status int, at string) {
		t.Helper()
		err := db.Exec(`INSERT INTO messages
			(id, conversation_id, user_id, role, content, is_internal, is_sub_agent, status, created_at)
			VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?)`, id, convID, uid, role, "content-"+id, status, at).Error
		if err != nil {
			t.Fatalf("insert message %s: %v", id, err)
		}
	}
	deletedID := uniq + "_del"
	insertMsg(deletedID, "user", model.MsgStatusDeleted, "2026-01-02 03:04:05.123")

	msgRepo := NewMessageRepo(db)
	if err := db.Transaction(func(tx *gorm.DB) error {
		got, err := msgRepo.GetByIDsAnyStatusTx(tx, []string{deletedID})
		if err != nil {
			return err
		}
		m := got[deletedID]
		if m == nil || m.Status != model.MsgStatusDeleted || m.Content != "content-"+deletedID {
			t.Fatalf("GetByIDsAnyStatusTx should return soft-deleted message: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("tx GetByIDsAnyStatusTx: %v", err)
	}

	// 同毫秒两条 user 消息：LatestUserMessageCoords 用 ROW_NUMBER() 按 id DESC 取 b；PreviousUserMessageCoordsBefore 取严格更早的 a。
	aID := uniq + "_a"
	bID := uniq + "_b"
	insertMsg(aID, "user", model.MsgStatusNormal, "2026-01-02 03:04:05.123")
	insertMsg(bID, "user", model.MsgStatusNormal, "2026-01-02 03:04:05.123")
	coords, err := msgRepo.LatestUserMessageCoords(ctx, []string{convID})
	if err != nil {
		t.Fatalf("LatestUserMessageCoords: %v", err)
	}
	wantCursor := EncodeMessageCursor(time.Date(2026, 1, 2, 3, 4, 5, 123000000, time.Local), bID)
	// 游标里时间按 DB 回读时区编码；解出坐标再比 ID 与毫秒时间，避免本地时区差异。
	mc, err := DecodeMessageCursor(coords[convID])
	if err != nil || mc.ID != bID || mc.Time.Nanosecond() != 123000000 {
		t.Fatalf("latest user coord wrong: cursor=%q (want suffix %s) decoded=(%v,%s) err=%v", coords[convID], wantCursor, mc.Time, mc.ID, err)
	}
	prev, err := msgRepo.PreviousUserMessageCoordsBefore(ctx, map[string]MessageCoord{
		convID: {Time: mc.Time, ID: bID},
	})
	if err != nil {
		t.Fatalf("PreviousUserMessageCoordsBefore: %v", err)
	}
	pc, err := DecodeMessageCursor(prev[convID])
	if err != nil || pc.ID != aID || !pc.Time.Equal(mc.Time) {
		t.Fatalf("previous user coord wrong: %q -> (%v,%s) err=%v", prev[convID], pc.Time, pc.ID, err)
	}
}

func TestL4MySQL_PaginationQueryCountAndBatchUpsert(t *testing.T) {
	db := setupL4MySQLDB(t)
	ctx := context.Background()
	uniq := l4Uniq()
	repo := NewDelayedTaskRepo(db)
	taskType := "l4pt_" + uniq
	var ids []string
	for i := 1; i <= 3; i++ {
		id := uniq + "_t" + fmt.Sprint(i)
		ids = append(ids, id)
		if err := repo.Create(ctx, &model.DelayedTask{
			ID: id, UserID: uniq + "_u", TaskType: taskType, TaskMeta: `{"conv_id":"` + uniq + `_c"}`,
			Status: "pending", ProcessAt: time.Now().Add(time.Hour).Truncate(time.Millisecond),
		}); err != nil {
			t.Fatalf("create task: %v", err)
		}
	}
	t.Cleanup(func() {
		if err := db.Where("task_type = ?", taskType).Delete(&model.DelayedTask{}).Error; err != nil {
			t.Errorf("cleanup tasks: %v", err)
		}
	})

	var queries int64
	cbName := "l4_mysql_count_" + uniq
	cbRowName := "l4_mysql_count_row_" + uniq
	if err := db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		atomic.AddInt64(&queries, 1)
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	if err := db.Callback().Row().After("gorm:row").Register(cbRowName, func(tx *gorm.DB) {
		atomic.AddInt64(&queries, 1)
	}); err != nil {
		t.Fatalf("register row counter: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Query().Remove(cbName)
		_ = db.Callback().Row().Remove(cbRowName)
	})

	// ListByTypeAfter 游标分页：limit=1 翻 3 页，每页 1 条查询、ID 递增无重复。
	var gotIDs []string
	after := ""
	pages := 0
	for {
		atomic.StoreInt64(&queries, 0)
		page, err := repo.ListByTypeAfter(ctx, taskType, []string{"pending"}, after, 1)
		if err != nil {
			t.Fatalf("ListByTypeAfter: %v", err)
		}
		if q := atomic.LoadInt64(&queries); q != 1 {
			t.Fatalf("ListByTypeAfter page should run 1 query, got %d", q)
		}
		if len(page) == 0 {
			break
		}
		pages++
		for _, it := range page {
			gotIDs = append(gotIDs, it.ID)
			after = it.ID
		}
		if pages > 5 {
			t.Fatalf("pagination did not terminate")
		}
	}
	if pages != 3 || len(gotIDs) != 3 || gotIDs[0] != ids[0] || gotIDs[1] != ids[1] || gotIDs[2] != ids[2] {
		t.Fatalf("ListByTypeAfter pagination wrong: pages=%d ids=%v", pages, gotIDs)
	}

	// ListScopeRefsAfter 批量扫描：limit=5 应单页 1 条查询，结果 ID 严格递增且不含无痕。
	atomic.StoreInt64(&queries, 0)
	refs, err := NewConversationRepo(db).ListScopeRefsAfter(ctx, "", 5)
	if err != nil {
		t.Fatalf("ListScopeRefsAfter: %v", err)
	}
	if q := atomic.LoadInt64(&queries); q != 1 {
		t.Fatalf("ListScopeRefsAfter limit=5 should run 1 query, got %d", q)
	}
	if len(refs) != 5 {
		t.Fatalf("ListScopeRefsAfter len=%d, want 5", len(refs))
	}
	for i := range refs {
		if conversationExtraIsEphemeral(refs[i].Extra) {
			t.Fatalf("ListScopeRefsAfter leaked ephemeral ref: %+v", refs[i])
		}
		if i > 0 && refs[i].ID <= refs[i-1].ID {
			t.Fatalf("ListScopeRefsAfter not id-ascending: %v then %v", refs[i-1].ID, refs[i].ID)
		}
	}

	// 迁移 Phase B 同款批量 upsert：二次运行幂等覆盖 cursor；事务回滚不留行。
	stateRepo := NewPostProcessStateRepo(db)
	consumer := uniq + "_cons"
	scopes := []string{uniq + "_s1", uniq + "_s2"}
	t.Cleanup(func() {
		if err := db.Where("consumer = ? AND scope_id IN ?", consumer, scopes).Delete(&model.PostProcessState{}).Error; err != nil {
			t.Errorf("cleanup states: %v", err)
		}
	})
	at := time.Now().Truncate(time.Millisecond)
	writes := []PostProcessSuccessWrite{
		{Consumer: consumer, ScopeType: "conversation", ScopeID: scopes[0], Cursor: "c1"},
		{Consumer: consumer, ScopeType: "conversation", ScopeID: scopes[1], Cursor: "c1"},
	}
	if err := stateRepo.SaveSuccessBatch(ctx, writes, at); err != nil {
		t.Fatalf("SaveSuccessBatch: %v", err)
	}
	writes[0].Cursor = "c2"
	writes[1].Cursor = "c2"
	if err := stateRepo.SaveSuccessBatch(ctx, writes, at.Add(time.Second)); err != nil {
		t.Fatalf("SaveSuccessBatch rerun: %v", err)
	}
	list, err := stateRepo.ListByConsumer(ctx, consumer)
	if err != nil || len(list) != 2 || list[0].Cursor != "c2" || list[1].Cursor != "c2" {
		t.Fatalf("batch upsert idempotent wrong: %+v err=%v", list, err)
	}
	rollbackScope := uniq + "_rb"
	t.Cleanup(func() {
		if err := db.Where("consumer = ? AND scope_id = ?", consumer, rollbackScope).Delete(&model.PostProcessState{}).Error; err != nil {
			t.Errorf("cleanup rollback state: %v", err)
		}
	})
	rollbackErr := errors.New("force rollback")
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := stateRepo.SaveSuccessTx(tx, consumer, "conversation", rollbackScope, "should-rollback", at); err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("rollback tx should return sentinel, got %v", err)
	}
	if st, err := stateRepo.Get(ctx, consumer, "conversation", rollbackScope); err != nil || st != nil {
		t.Fatalf("rolled-back state should not exist: %+v err=%v", st, err)
	}
}
