package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"xhan-helper/internal/model"
)

func seedNotes(t *testing.T, repo *NoteRepo, userID string) []model.Note {
	t.Helper()
	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rows := []model.Note{
		{ID: uuid.NewString(), UserID: userID, Topic: "Go", Content: "golang 泛型", Tags: "lang", Status: model.NoteStatusNormal, CreatedAt: base},
		{ID: uuid.NewString(), UserID: userID, Topic: "Go", Content: "goroutine 调度", Tags: "runtime", Status: model.NoteStatusNormal, CreatedAt: base.Add(time.Hour)},
		{ID: uuid.NewString(), UserID: userID, Topic: "Python", Content: "asyncio 事件循环", Tags: "lang", Status: model.NoteStatusNormal, CreatedAt: base.Add(2 * time.Hour)},
		{ID: uuid.NewString(), UserID: userID, Topic: "Python", Content: "已作废", Status: model.NoteStatusCancelled, CreatedAt: base.Add(3 * time.Hour)},
		{ID: uuid.NewString(), UserID: "other", Topic: "Go", Content: "别人的笔记", Status: model.NoteStatusNormal, CreatedAt: base.Add(4 * time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(context.Background(), &rows[i]); err != nil {
			t.Fatalf("seed note %d: %v", i, err)
		}
	}
	return rows
}

func TestNoteRepo_CRUD(t *testing.T) {
	db := newSvcTestDB(t, &model.Note{})
	repo := NewNoteRepo(db)
	ctx := context.Background()
	rows := seedNotes(t, repo, "u1")

	got, err := repo.GetByID(ctx, rows[0].ID, "u1")
	if err != nil || got.Content != rows[0].Content {
		t.Fatalf("GetByID = %+v, %v", got, err)
	}
	if _, err := repo.GetByID(ctx, rows[0].ID, "other"); err == nil {
		t.Fatal("跨用户读取应报错")
	}
	if _, err := repo.GetByID(ctx, rows[3].ID, "u1"); err == nil {
		t.Fatal("作废笔记不应可读")
	}

	byIDs, err := repo.GetByIDs(ctx, []string{rows[0].ID, rows[3].ID})
	if err != nil || len(byIDs) != 1 {
		t.Fatalf("GetByIDs = %d, %v (want 1)", len(byIDs), err)
	}
	byUser, err := repo.GetByIDsAndUser(ctx, []string{rows[0].ID, rows[4].ID}, "u1")
	if err != nil || len(byUser) != 1 || byUser[0].UserID != "u1" {
		t.Fatalf("GetByIDsAndUser = %+v, %v", byUser, err)
	}

	all, err := repo.ListAllPaginated(ctx, 0, 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("ListAllPaginated = %d, %v (want 4 normal)", len(all), err)
	}
	if err := repo.SoftDelete(ctx, rows[1].ID, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetByID(ctx, rows[1].ID, "u1"); err == nil {
		t.Fatal("软删后不应可读")
	}

	n, err := repo.DeleteByIDs(ctx, nil)
	if err != nil || n != 0 {
		t.Fatalf("DeleteByIDs(empty) = %d, %v", n, err)
	}
	n, err = repo.DeleteByIDs(ctx, []string{rows[0].ID, rows[3].ID})
	if err != nil || n != 2 {
		t.Fatalf("DeleteByIDs = %d, %v (want 2)", n, err)
	}
}

func TestNoteRepo_Update(t *testing.T) {
	db := newSvcTestDB(t, &model.Note{})
	repo := NewNoteRepo(db)
	ctx := context.Background()
	rows := seedNotes(t, repo, "u1")
	id := rows[2].ID

	if err := repo.Update(ctx, id, "u1", "", "", "", nil); err != nil {
		t.Fatalf("空更新应 no-op: %v", err)
	}
	got, _ := repo.GetByID(ctx, id, "u1")
	if got.Content != rows[2].Content {
		t.Fatalf("空更新改了内容: %q", got.Content)
	}

	vars := `{"k":"v"}`
	if err := repo.Update(ctx, id, "u1", "Rust", "所有权", "lang,rust", &vars); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetByID(ctx, id, "u1")
	if got.Topic != "Rust" || got.Content != "所有权" || got.Tags != "lang,rust" || got.Variables == nil || *got.Variables != vars {
		t.Fatalf("更新结果不对: %+v", got)
	}
}

func TestNoteRepo_ListAndTopics(t *testing.T) {
	db := newSvcTestDB(t, &model.Note{})
	repo := NewNoteRepo(db)
	ctx := context.Background()
	seedNotes(t, repo, "u1")

	list, total, err := repo.List(ctx, "u1", "", "", 0, 0)
	if err != nil || total != 3 || len(list) != 3 {
		t.Fatalf("List default = %d/%d, %v", len(list), total, err)
	}
	if list[0].CreatedAt.Before(list[len(list)-1].CreatedAt) {
		t.Fatal("List 应按 created_at DESC")
	}

	list, total, err = repo.List(ctx, "u1", "Python", "", 10, 0)
	if err != nil || total != 1 || list[0].Topic != "Python" {
		t.Fatalf("topic 过滤 = %d/%d, %v", len(list), total, err)
	}
	list, total, err = repo.List(ctx, "u1", "", "goroutine", 10, 0)
	if err != nil || total != 1 {
		t.Fatalf("keyword 过滤 = %d/%d, %v", len(list), total, err)
	}

	topics, err := repo.DistinctTopics(ctx, "u1")
	if err != nil || len(topics) != 2 {
		t.Fatalf("DistinctTopics = %v, %v", topics, err)
	}
	counts, err := repo.DistinctTopicsWithCount(ctx, "u1")
	if err != nil || len(counts) != 2 || counts[0].Count == 0 {
		t.Fatalf("DistinctTopicsWithCount = %+v, %v", counts, err)
	}
}

func TestNoteRepo_SearchAndCount(t *testing.T) {
	db := newSvcTestDB(t, &model.Note{})
	repo := NewNoteRepo(db)
	ctx := context.Background()
	rows := seedNotes(t, repo, "u1")

	got, more, err := repo.SearchNotesByCursor(ctx, "u1", nil, "", nil, nil, nil, 0)
	if err != nil || len(got) != 3 || more {
		t.Fatalf("搜索首页 = %d more=%v, %v", len(got), more, err)
	}
	got, more, err = repo.SearchNotesByCursor(ctx, "u1", nil, "", nil, nil, nil, 2)
	if err != nil || len(got) != 2 || !more {
		t.Fatalf("limit=2 应 hasMore: %d %v, %v", len(got), more, err)
	}

	got, _, err = repo.SearchNotesByCursor(ctx, "u1", []string{" ", "goroutine"}, "", nil, nil, nil, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("keyword（含空串）过滤 = %d, %v", len(got), err)
	}
	got, _, err = repo.SearchNotesByCursor(ctx, "u1", []string{"golang"}, "Go", nil, nil, nil, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("keyword+topic = %d, %v", len(got), err)
	}

	after := rows[0].CreatedAt
	got, _, err = repo.SearchNotesByCursor(ctx, "u1", nil, "", &after, nil, nil, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("after 过滤 = %d, %v", len(got), err)
	}
	before := rows[2].CreatedAt
	got, _, err = repo.SearchNotesByCursor(ctx, "u1", nil, "", nil, &before, nil, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("before 过滤 = %d, %v", len(got), err)
	}
	cursor := rows[2].CreatedAt
	got, _, err = repo.SearchNotesByCursor(ctx, "u1", nil, "", nil, nil, &cursor, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("cursor 过滤 = %d, %v", len(got), err)
	}

	n, err := repo.CountNotes(ctx, "u1", nil, "", nil, nil)
	if err != nil || n != 3 {
		t.Fatalf("CountNotes = %d, %v", n, err)
	}
	n, err = repo.CountNotes(ctx, "u1", []string{"asyncio"}, "Python", &after, nil)
	if err != nil || n != 1 {
		t.Fatalf("CountNotes 过滤 = %d, %v", n, err)
	}
	n, err = repo.CountNotes(ctx, "u1", nil, "", nil, &before)
	if err != nil || n != 2 {
		t.Fatalf("CountNotes before = %d, %v", n, err)
	}
}
