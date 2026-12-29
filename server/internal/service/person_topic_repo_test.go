package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
)

func peSetupTopicRepo(t *testing.T) (*PersonTopicRepo, *gorm.DB) {
	t.Helper()
	peInitIDGen(t)
	db := newSvcTestDB(t, &model.PersonTopic{})
	return NewPersonTopicRepo(db), db
}

func peEnsureSeedsNoEmbed(t *testing.T, repo *PersonTopicRepo, userID string) {
	t.Helper()
	if err := repo.EnsureSeeds(context.Background(), userID, nil); err != nil {
		t.Fatalf("EnsureSeeds(%s): %v", userID, err)
	}
}

func TestPersonTopicRepo_ListByUser(t *testing.T) {
	repo, db := peSetupTopicRepo(t)
	ctx := context.Background()
	peInitIDGen(t)
	rows := []model.PersonTopic{
		{ID: "t1", UserID: "u1", Name: "工作", Embedding: "", IsSeed: false},
		{ID: "t2", UserID: "u1", Name: "家庭", Embedding: "", IsSeed: true},
		{ID: "t3", UserID: "u2", Name: "其它", Embedding: "", IsSeed: true},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed topics: %v", err)
	}
	list, err := repo.ListByUser(ctx, "u1")
	if err != nil || len(list) != 2 || list[0].Name != "家庭" || list[1].Name != "工作" {
		t.Fatalf("ListByUser 按 name 升序 = %+v, err=%v", list, err)
	}
	if repo.DB() != db {
		t.Fatal("DB() 应返回注入连接")
	}

	closedDB := newSvcTestDB(t, &model.PersonTopic{})
	closedRepo := NewPersonTopicRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.ListByUser(ctx, "u1"); err == nil {
		t.Fatal("关闭连接后 ListByUser 应报错")
	}
}

func TestPersonTopicRepo_EnsureSeeds(t *testing.T) {
	repo, db := peSetupTopicRepo(t)
	ctx := context.Background()

	// 首次写：全部 12 个种子落库并带 embedding
	var calls []string
	embed := func(_ context.Context, text string) ([]float64, error) {
		calls = append(calls, text)
		return []float64{0.5, 0.25}, nil
	}
	if err := repo.EnsureSeeds(ctx, "u1", embed); err != nil {
		t.Fatalf("EnsureSeeds u1: %v", err)
	}
	if len(calls) != len(PersonTopicSeeds()) {
		t.Fatalf("embed 调用次数 = %d, want %d", len(calls), len(PersonTopicSeeds()))
	}
	list, err := repo.ListByUser(ctx, "u1")
	if err != nil || len(list) != 12 {
		t.Fatalf("u1 种子数 = %d, err=%v", len(list), err)
	}
	for _, tp := range list {
		if !tp.IsSeed {
			t.Errorf("种子 %q IsSeed 应为 true", tp.Name)
		}
		var vec []float64
		if err := json.Unmarshal([]byte(tp.Embedding), &vec); err != nil || len(vec) != 2 || vec[0] != 0.5 {
			t.Errorf("种子 %q embedding = %q, err=%v", tp.Name, tp.Embedding, err)
		}
	}

	// 幂等：二次调用不再 embed、不重复插
	panicEmbed := func(context.Context, string) ([]float64, error) {
		t.Fatal("种子已齐时不应再调用 embed")
		return nil, nil
	}
	if err := repo.EnsureSeeds(ctx, "u1", panicEmbed); err != nil {
		t.Fatalf("EnsureSeeds 二次: %v", err)
	}
	if list, _ := repo.ListByUser(ctx, "u1"); len(list) != 12 {
		t.Fatalf("二次后种子数 = %d, want 12", len(list))
	}

	// 补齐缺失种子：已有种子的 embedding 不被覆盖，自定义 topic 保留
	if err := db.Create(&model.PersonTopic{ID: "seed-home", UserID: "u2", Name: "家庭", Embedding: "old", IsSeed: true}).Error; err != nil {
		t.Fatalf("seed 家庭: %v", err)
	}
	if err := db.Create(&model.PersonTopic{ID: "custom", UserID: "u2", Name: "自定义", Embedding: "", IsSeed: false}).Error; err != nil {
		t.Fatalf("seed 自定义: %v", err)
	}
	missingCalls := 0
	if err := repo.EnsureSeeds(ctx, "u2", func(context.Context, string) ([]float64, error) {
		missingCalls++
		return []float64{1}, nil
	}); err != nil {
		t.Fatalf("EnsureSeeds u2: %v", err)
	}
	if missingCalls != 11 {
		t.Fatalf("缺失种子 embed 次数 = %d, want 11", missingCalls)
	}
	home, err := repo.FindByName(ctx, "u2", "家庭")
	if err != nil || home == nil || home.Embedding != "old" {
		t.Fatalf("已有种子不应被覆盖: %+v err=%v", home, err)
	}
	custom, err := repo.FindByName(ctx, "u2", "自定义")
	if err != nil || custom == nil || custom.IsSeed {
		t.Fatalf("自定义 topic 应保留: %+v err=%v", custom, err)
	}
	if list, _ := repo.ListByUser(ctx, "u2"); len(list) != 13 {
		t.Fatalf("u2 topic 总数 = %d, want 13", len(list))
	}

	// embed 失败：保留空 embedding 并 Warn，不阻断
	buf := logtest.Capture(t)
	if err := repo.EnsureSeeds(ctx, "u3", func(context.Context, string) ([]float64, error) {
		return nil, errors.New("embed down")
	}); err != nil {
		t.Fatalf("EnsureSeeds u3 不应因 embed 失败而中断: %v", err)
	}
	listU3, _ := repo.ListByUser(ctx, "u3")
	if len(listU3) != 12 {
		t.Fatalf("u3 种子数 = %d, want 12", len(listU3))
	}
	for _, tp := range listU3 {
		if tp.Embedding != "" {
			t.Errorf("embed 失败时 %q embedding 应为空，got %q", tp.Name, tp.Embedding)
		}
	}
	if !strings.Contains(buf.String(), "embed seed topic failed") {
		t.Fatalf("应记录 embed 失败 Warn，日志: %s", buf.String())
	}

	// embed 返回 NaN：json.Marshal 失败，保留空 embedding 并 Warn
	buf.Reset()
	if err := repo.EnsureSeeds(ctx, "u4", func(context.Context, string) ([]float64, error) {
		return []float64{math.NaN()}, nil
	}); err != nil {
		t.Fatalf("EnsureSeeds u4: %v", err)
	}
	if !strings.Contains(buf.String(), "marshal seed topic embedding failed") {
		t.Fatalf("应记录 marshal 失败 Warn，日志: %s", buf.String())
	}
	if tps, _ := repo.ListByUser(ctx, "u4"); len(tps) != 12 {
		t.Fatalf("u4 种子数 = %d", len(tps))
	} else {
		for _, tp := range tps {
			if tp.Embedding != "" {
				t.Errorf("NaN embedding 应落空串，got %q", tp.Embedding)
			}
		}
	}

	// 同名非种子 topic 占住 seed 名：ON CONFLICT DO NOTHING 不报错、不覆盖、不重复
	if err := db.Create(&model.PersonTopic{ID: "occupy", UserID: "u5", Name: "家庭", Embedding: "mine", IsSeed: false}).Error; err != nil {
		t.Fatalf("seed occupy: %v", err)
	}
	if err := repo.EnsureSeeds(ctx, "u5", nil); err != nil {
		t.Fatalf("EnsureSeeds u5 conflict: %v", err)
	}
	home5, err := repo.FindByName(ctx, "u5", "家庭")
	if err != nil || home5 == nil || home5.ID != "occupy" || home5.IsSeed || home5.Embedding != "mine" {
		t.Fatalf("冲突时保留原非种子行: %+v err=%v", home5, err)
	}
	if list5, _ := repo.ListByUser(ctx, "u5"); len(list5) != 12 {
		t.Fatalf("u5 总数应 12（11 种子 + 1 占用行），got %d", len(list5))
	}

	// 插入失败分支
	if err := db.Exec(`CREATE TRIGGER pe_topic_seed_abort BEFORE INSERT ON person_topics WHEN NEW.user_id = 'u6' BEGIN SELECT RAISE(ABORT, 'seed boom'); END`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := repo.EnsureSeeds(ctx, "u6", nil); err == nil || !strings.Contains(err.Error(), "insert seed topics") {
		t.Fatalf("插入种子失败应包装错误，got %v", err)
	}

	// 列表查询失败分支
	closedDB := newSvcTestDB(t, &model.PersonTopic{})
	closedRepo := NewPersonTopicRepo(closedDB)
	peCloseDB(t, closedDB)
	if err := closedRepo.EnsureSeeds(ctx, "u1", nil); err == nil || !strings.Contains(err.Error(), "list seed topics") {
		t.Fatalf("关闭连接后 EnsureSeeds 应报错，got %v", err)
	}
}

func TestPersonTopicRepo_NormalizeAndStore(t *testing.T) {
	repo, db := peSetupTopicRepo(t)
	ctx := context.Background()

	// 空 topic / 精确匹配
	peEnsureSeedsNoEmbed(t, repo, "u1")
	for _, in := range []string{"", "   "} {
		got, err := repo.NormalizeAndStore(ctx, "u1", in, 0.85, nil)
		if err != nil || got != "其它" {
			t.Fatalf("空 topic %q -> %q, %v", in, got, err)
		}
	}
	if got, err := repo.NormalizeAndStore(ctx, "u1", "  家庭  ", 0.85, nil); err != nil || got != "家庭" {
		t.Fatalf("精确匹配种子 = %q, %v", got, err)
	}
	if list, _ := repo.ListByUser(ctx, "u1"); len(list) != 12 {
		t.Fatalf("精确匹配不应新增 topic，got %d", len(list))
	}

	// 大小写折叠精确复用已有自定义 topic
	if err := db.Create(&model.PersonTopic{ID: "w", UserID: "u2", Name: "Work", IsSeed: false}).Error; err != nil {
		t.Fatalf("seed Work: %v", err)
	}
	peEnsureSeedsNoEmbed(t, repo, "u2")
	if got, err := repo.NormalizeAndStore(ctx, "u2", "work", 0.85, nil); err != nil || got != "Work" {
		t.Fatalf("大小写折叠精确匹配 = %q, %v", got, err)
	}

	// 超长截断后创建新 topic
	peEnsureSeedsNoEmbed(t, repo, "u3")
	longRaw := "  " + strings.Repeat("题", 40) + "  "
	got, err := repo.NormalizeAndStore(ctx, "u3", longRaw, 0.85, nil)
	wantLong := strings.Repeat("题", PersonTopicMaxRunes)
	if err != nil || got != wantLong {
		t.Fatalf("超长 topic 截断 = %q (len %d), %v", got, len([]rune(got)), err)
	}
	saved, err := repo.FindByName(ctx, "u3", wantLong)
	if err != nil || saved == nil || saved.IsSeed || saved.Embedding != "" {
		t.Fatalf("新 topic 落库不符: %+v err=%v", saved, err)
	}

	// 余弦归并：跳过损坏/空/零向量/维度不符，选相似度最高且 ≥ 阈值
	peEnsureSeedsNoEmbed(t, repo, "u4")
	vecs := map[string]string{
		"健康": "[1,0]",
		"工作": "[0.6,0.8]",
		"社交": "{bad-json",
		"兴趣": "",
		"饮食": "[0,0]",
		"住址": "[1,0,0]",
	}
	for name, emb := range vecs {
		if err := db.Model(&model.PersonTopic{}).Where("user_id = ? AND name = ?", "u4", name).
			UpdateColumn("embedding", emb).Error; err != nil {
			t.Fatalf("set embedding %s: %v", name, err)
		}
	}
	embedCalls := 0
	got, err = repo.NormalizeAndStore(ctx, "u4", "新词", 0.85, func(context.Context, string) ([]float64, error) {
		embedCalls++
		return []float64{1, 0}, nil
	})
	if err != nil || got != "健康" {
		t.Fatalf("余弦归并应命中最高相似（健康），got %q err=%v", got, err)
	}
	if embedCalls != 1 {
		t.Fatalf("种子齐全时应仅对 raw embed 一次，got %d", embedCalls)
	}

	// 阈值边界：sim=1.0 等值归并；sim>cos 时新建
	got, err = repo.NormalizeAndStore(ctx, "u4", "边界归并", 1.0, func(context.Context, string) ([]float64, error) {
		return []float64{1, 0}, nil
	})
	if err != nil || got != "健康" {
		t.Fatalf("sim=1.0 应归并到健康，got %q err=%v", got, err)
	}
	got, err = repo.NormalizeAndStore(ctx, "u4", "边界新建", 1.0001, func(context.Context, string) ([]float64, error) {
		return []float64{1, 0}, nil
	})
	if err != nil || got != "边界新建" {
		t.Fatalf("sim>cos 应新建 topic，got %q err=%v", got, err)
	}
	created, err := repo.FindByName(ctx, "u4", "边界新建")
	if err != nil || created == nil || created.IsSeed {
		t.Fatalf("新建 topic 未落库: %+v err=%v", created, err)
	}
	var storedVec []float64
	if err := json.Unmarshal([]byte(created.Embedding), &storedVec); err != nil || len(storedVec) != 2 || storedVec[0] != 1 {
		t.Fatalf("新建 topic 应存 embedding，got %q err=%v", created.Embedding, err)
	}

	// 相似度低于阈值：新建并保存 embedding
	got, err = repo.NormalizeAndStore(ctx, "u4", "低相关", 0.85, func(context.Context, string) ([]float64, error) {
		return []float64{0, 1}, nil // 与 工作[0.6,0.8] 余弦 0.8 < 0.85
	})
	if err != nil || got != "低相关" {
		t.Fatalf("低相似应新建，got %q err=%v", got, err)
	}
	low, err := repo.FindByName(ctx, "u4", "低相关")
	if err != nil || low == nil || low.Embedding == "" {
		t.Fatalf("低相关 topic 应带 embedding 落库: %+v err=%v", low, err)
	}

	// embed 失败：保留截断后的原词 + Warn，不落库
	peEnsureSeedsNoEmbed(t, repo, "u5")
	buf := logtest.Capture(t)
	got, err = repo.NormalizeAndStore(ctx, "u5", "  "+strings.Repeat("词", 40)+"  ", 0.85, func(context.Context, string) ([]float64, error) {
		return nil, errors.New("embed boom")
	})
	if err != nil {
		t.Fatalf("embed 失败不应阻断: %v", err)
	}
	if len([]rune(got)) != PersonTopicMaxRunes {
		t.Fatalf("embed 失败应返回截断原词，got len %d", len([]rune(got)))
	}
	if saved, _ := repo.FindByName(ctx, "u5", got); saved != nil {
		t.Fatalf("embed 失败不应新建 topic: %+v", saved)
	}
	if !strings.Contains(buf.String(), "embed topic failed, keep raw word") {
		t.Fatalf("应记录 embed 失败 Warn，日志: %s", buf.String())
	}

	// embed 返回 nil 向量：不参与余弦比较，直接新建空 embedding
	peEnsureSeedsNoEmbed(t, repo, "u6")
	got, err = repo.NormalizeAndStore(ctx, "u6", "空向量词", 0.85, func(context.Context, string) ([]float64, error) {
		return nil, nil
	})
	if err != nil || got != "空向量词" {
		t.Fatalf("nil 向量应新建: %q %v", got, err)
	}
	if saved, _ := repo.FindByName(ctx, "u6", "空向量词"); saved == nil || saved.Embedding != "" {
		t.Fatalf("nil 向量新 topic embedding 应为空: %+v", saved)
	}

	// embed 返回 NaN：marshal 失败记录 Warn，仍创建（空 embedding）
	peEnsureSeedsNoEmbed(t, repo, "u7")
	buf.Reset()
	got, err = repo.NormalizeAndStore(ctx, "u7", "NaN词", 0.85, func(context.Context, string) ([]float64, error) {
		return []float64{math.NaN()}, nil
	})
	if err != nil || got != "NaN词" {
		t.Fatalf("NaN 向量路径: %q %v", got, err)
	}
	if saved, _ := repo.FindByName(ctx, "u7", "NaN词"); saved == nil || saved.Embedding != "" {
		t.Fatalf("NaN embedding 应落空串: %+v", saved)
	}
	if !strings.Contains(buf.String(), "marshal topic embedding failed") {
		t.Fatalf("应记录 marshal 失败 Warn，日志: %s", buf.String())
	}

	// 新建冲突 / 出错分支
	peEnsureSeedsNoEmbed(t, repo, "u8")
	if err := db.Exec(`CREATE TRIGGER pe_topic_create_abort BEFORE INSERT ON person_topics WHEN NEW.user_id = 'u8' AND NEW.name = '坏词' BEGIN SELECT RAISE(ABORT, 'topic boom'); END`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, err := repo.NormalizeAndStore(ctx, "u8", "坏词", 0.85, nil); err == nil || !strings.Contains(err.Error(), "create person topic") {
		t.Fatalf("创建 topic 失败应包装错误，got %v", err)
	}

	// ListByUser 在 EnsureSeeds 之后失败（第 2 次查询注入错误）
	peEnsureSeedsNoEmbed(t, repo, "u9")
	queryCount := 0
	if err := db.Callback().Query().Before("gorm:query").Register("pe_topic_fail_second_list", func(tx *gorm.DB) {
		queryCount++
		if queryCount == 2 {
			tx.AddError(errors.New("list topics boom"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	if _, err := repo.NormalizeAndStore(ctx, "u9", "新词", 0.85, nil); err == nil || !strings.Contains(err.Error(), "list topics boom") {
		t.Fatalf("ListByUser 失败应返回错误: %v", err)
	}
	// 注销，避免污染后续（本测试末尾不再查 topic；仍显式移除）
	if err := db.Callback().Query().Remove("pe_topic_fail_second_list"); err != nil {
		t.Fatalf("remove callback: %v", err)
	}

	// EnsureSeeds 失败向上传播
	closedDB := newSvcTestDB(t, &model.PersonTopic{})
	closedRepo := NewPersonTopicRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.NormalizeAndStore(ctx, "u1", "x", 0.85, nil); err == nil {
		t.Fatal("关闭连接后 NormalizeAndStore 应报错")
	}
}

func TestPersonTopicRepo_CosineSimilarity(t *testing.T) {
	cases := []struct {
		name   string
		a, b   []float64
		wantOK bool
		want   float64
	}{
		{"空向量", nil, []float64{1}, false, 0},
		{"长度不等", []float64{1, 0}, []float64{1}, false, 0},
		{"零向量 a", []float64{0, 0}, []float64{1, 0}, false, 0},
		{"零向量 b", []float64{1, 0}, []float64{0, 0}, false, 0},
		{"同向", []float64{1, 0}, []float64{2, 0}, true, 1},
		{"反向", []float64{1, 0}, []float64{-1, 0}, true, -1},
		{"正交", []float64{1, 0}, []float64{0, 1}, true, 0},
		{"3-4-5", []float64{3, 4}, []float64{3, 4}, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cosineSimilarity(tc.a, tc.b)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("sim = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPersonTopicRepo_CreateTopicTxAndFindByName(t *testing.T) {
	repo, db := peSetupTopicRepo(t)
	ctx := context.Background()
	peInitIDGen(t)

	err := db.Transaction(func(tx *gorm.DB) error {
		ok, err := repo.CreateTopicTx(tx, &model.PersonTopic{ID: "t1", UserID: "u1", Name: "自定义"})
		if err != nil || !ok {
			t.Errorf("CreateTopicTx 首次 = %v, %v", ok, err)
		}
		ok, err = repo.CreateTopicTx(tx, &model.PersonTopic{ID: "t2", UserID: "u1", Name: "自定义"})
		if err != nil || ok {
			t.Errorf("CreateTopicTx 冲突应 false: %v, %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}

	got, err := repo.FindByName(ctx, "u1", "自定义")
	if err != nil || got == nil || got.ID != "t1" {
		t.Fatalf("FindByName = %+v, err=%v", got, err)
	}
	if got, err := repo.FindByName(ctx, "u2", "自定义"); err != nil || got != nil {
		t.Fatalf("跨 user FindByName 应 nil: %+v %v", got, err)
	}
	if got, err := repo.FindByName(ctx, "u1", "不存在"); err != nil || got != nil {
		t.Fatalf("不存在 FindByName 应 nil: %+v %v", got, err)
	}

	closedDB := newSvcTestDB(t, &model.PersonTopic{})
	closedRepo := NewPersonTopicRepo(closedDB)
	peCloseDB(t, closedDB)
	if _, err := closedRepo.FindByName(ctx, "u1", "x"); err == nil {
		t.Fatal("关闭连接后 FindByName 应报错")
	}
	if _, err := closedRepo.CreateTopicTx(closedDB, &model.PersonTopic{ID: "tx", UserID: "u1", Name: "y"}); err == nil {
		t.Fatal("关闭连接后 CreateTopicTx 应报错")
	}
}

func TestPersonTopicRepo_CreateResolvedTopicAndCorruptEmbedding(t *testing.T) {
	repo, db := peSetupTopicRepo(t)
	ctx := context.Background()
	peInitIDGen(t)
	// 已存在同名 topic：CreateResolvedTopicTx 返回已有名且 created=false。
	if err := db.Create(&model.PersonTopic{ID: "t-existing", UserID: "u1", Name: "宠物"}).Error; err != nil {
		t.Fatalf("seed existing topic: %v", err)
	}
	var finalName string
	var created bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		finalName, created, err = repo.CreateResolvedTopicTx(tx, &model.PersonTopic{ID: "t-dup", UserID: "u1", Name: "宠物"})
		return err
	})
	if err != nil || finalName != "宠物" || created {
		t.Fatalf("CreateResolvedTopicTx duplicate = %q created=%v err=%v", finalName, created, err)
	}
	// nil topic is a no-op.
	if n, c, err := repo.CreateResolvedTopicTx(db, nil); err != nil || n != "" || c {
		t.Fatalf("nil topic should no-op: %q %v %v", n, c, err)
	}
	// 损坏 embedding 的已有 topic 被跳过并 Warn；新词返回 pending 而非误并。
	var seedTopics []model.PersonTopic
	for i, seedName := range PersonTopicSeeds() {
		seedTopics = append(seedTopics, model.PersonTopic{ID: fmt.Sprintf("seed-%02d", i), UserID: "u1", Name: seedName, IsSeed: true})
	}
	if err := db.Create(&seedTopics).Error; err != nil {
		t.Fatalf("seed topics: %v", err)
	}
	if err := db.Model(&model.PersonTopic{}).Where("id = ?", "t-existing").Update("embedding", "{bad").Error; err != nil {
		t.Fatalf("corrupt embedding: %v", err)
	}
	name, pending, err := repo.ResolveTopicForWrite(ctx, "u1", "新词", 1.0, func(context.Context, string) ([]float64, error) {
		return []float64{1, 0}, nil
	})
	if err != nil || name != "新词" || pending == nil || pending.Name != "新词" {
		t.Fatalf("corrupt embedding resolve = %q pending=%+v err=%v", name, pending, err)
	}
}
