package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// setupDocumentToolWithDB 与 setupDocumentTool 同构，额外暴露 db 供错误注入。
func setupDocumentToolWithDB(t *testing.T) (*DocumentTool, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.ContentVersion{}, &model.DocumentAnnotation{},
		&model.DocumentAnnotationReply{}, &model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return NewDocumentTool(service.NewDocumentRepo(db), service.NewDocumentAnnotationRepo(db),
		service.NewDocumentAnnotationReplyRepo(db), service.NewImageAssetRepo(db),
		service.NewImageRefRepo(db)), db
}

func docTestCtx() *ExecuteContext {
	return &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}
}

func TestDocumentFieldsAndOutlineEdges(t *testing.T) {
	// 空段跳过、逗号两侧空格归一化
	sel, explicit, err := parseFields(" id ,, tags ", docListFields)
	if err != nil || !explicit || len(sel) != 2 || !sel["id"] || !sel["tags"] {
		t.Fatalf("parseFields 归一化失败: sel=%v explicit=%v err=%v", sel, explicit, err)
	}
	// 字段名里带 JSON 标点 → 形态提示，而不是「未知字段」
	if _, _, err := parseFields(`id,[bad`, docListFields); err == nil || !strings.Contains(err.Error(), "fields 需为") {
		t.Fatalf("fields 形态错误应给形态提示, got %v", err)
	}
	// 字符串里嵌坏 JSON 数组字面量
	if _, _, err := parseFieldsString("[bad", docListFields); err == nil || !strings.Contains(err.Error(), "fields 需为") {
		t.Fatalf("坏数组字面量应报错, got %v", err)
	}
	if _, _, err := parseFieldsRaw(json.RawMessage(`123`), docListFields); err == nil || !strings.Contains(err.Error(), "fields 需为") {
		t.Fatalf("数字形态 fields 应报错, got %v", err)
	}
	// 7 个 # 或无空格的不算标题；合法标题保留原行与 rune 偏移
	if got := docOutline("####### x\n#nospace\n# ok"); got != "19: # ok" {
		t.Fatalf("outline 边界错误, got %q", got)
	}
}

func TestDocumentCRUDValidationBranches(t *testing.T) {
	tl, db := setupDocumentToolWithDB(t)
	ec := docTestCtx()
	for _, fn := range []string{"get_document", "update_document", "delete_document"} {
		if res := tl.Execute(ec, fn, json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "id required") {
			t.Fatalf("%s 缺 id 应报错, got %+v", fn, res)
		}
	}
	if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
		Audience: model.DocumentAudienceFinished}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	res := tl.Execute(ec, "update_document", mustMarshal(t, map[string]any{"id": "d1"}))
	if !res.Success {
		t.Fatalf("空更新应成功, got %+v", res)
	}
	if !strings.Contains(string(res.Data), "nothing to update") {
		t.Fatalf("空更新应返回 nothing to update, got %s", res.Data)
	}
}

func TestDocumentCreateGetDBBranches(t *testing.T) {
	t.Run("create error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		res := tl.Execute(docTestCtx(), "create_document", mustMarshal(t, map[string]any{
			"title": "t", "content": "body", "audience": model.DocumentAudienceFinished,
		}))
		if res.Success || !strings.Contains(res.Error, "create document:") {
			t.Fatalf("create 落库失败应报错, got %+v", res)
		}
	})
	t.Run("get carries conversation_id", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		conv := "c9"
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished, ConversationID: &conv}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		res := tl.Execute(docTestCtx(), "get_document", mustMarshal(t, map[string]any{"id": "d1"}))
		if !res.Success {
			t.Fatalf("get: %s", res.Error)
		}
		var out map[string]any
		if err := json.Unmarshal(res.Data, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out["conversation_id"] != "c9" {
			t.Fatalf("应回带 conversation_id, got %+v", out)
		}
	})
	t.Run("get error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		res := tl.Execute(docTestCtx(), "get_document", mustMarshal(t, map[string]any{"id": "d1"}))
		if res.Success || !strings.Contains(res.Error, "document not found:") {
			t.Fatalf("get 读库失败应报错, got %+v", res)
		}
	})
}

func TestDocumentUpdateErrorBranches(t *testing.T) {
	t.Run("update error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		db.Callback().Update().Before("gorm:update").Register("cov:fail_update", func(tx *gorm.DB) {
			tx.AddError(errors.New("forced update failure"))
		})
		res := tl.Execute(docTestCtx(), "update_document", mustMarshal(t, map[string]any{"id": "d1", "title": "新"}))
		if res.Success || !strings.Contains(res.Error, "update document:") {
			t.Fatalf("update 落库失败应报错, got %+v", res)
		}
	})
	t.Run("relocate error degrades", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		fired := false
		db.Callback().Query().Before("gorm:query").Register("cov:fail_relocate", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotations" {
				fired = true
				tx.AddError(errors.New("forced relocate failure"))
			}
		})
		var buf bytes.Buffer
		oldOut := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(oldOut)

		res := tl.Execute(docTestCtx(), "update_document", mustMarshal(t, map[string]any{"id": "d1", "content": "new body"}))
		if !res.Success {
			t.Fatalf("RelocateAll 失败不应影响更新结果, got %+v", res)
		}
		if !fired {
			t.Fatal("失败注入未命中 RelocateAll 查询")
		}
		if !strings.Contains(buf.String(), "[document] RelocateAll") {
			t.Fatalf("RelocateAll 失败应记日志, got:\n%s", buf.String())
		}
	})
}

func TestDocumentAnnotationListBranches(t *testing.T) {
	t.Run("validation", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		ec := docTestCtx()
		if res := tl.Execute(ec, "list_annotations", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "document_id required") {
			t.Fatalf("缺 document_id 应报错, got %+v", res)
		}
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		if res := tl.Execute(ec, "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1", "limit": -1})); res.Success || !strings.Contains(res.Error, "limit 不能为负数") {
			t.Fatalf("负 limit 应报错, got %+v", res)
		}
		if res := tl.Execute(ec, "list_annotations", mustMarshal(t, map[string]any{"document_id": "missing"})); res.Success || !strings.Contains(res.Error, "document not found") {
			t.Fatalf("文档不存在应报错, got %+v", res)
		}
	})
	t.Run("list error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_anno_list", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotations" {
				tx.AddError(errors.New("forced list failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1"}))
		if res.Success || !strings.Contains(res.Error, "list annotations:") {
			t.Fatalf("批注查询失败应报错, got %+v", res)
		}
	})
	t.Run("counts error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := db.Create(&model.DocumentAnnotation{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "q"}).Error; err != nil {
			t.Fatalf("seed anno: %v", err)
		}
		// Scan 聚合走 gorm:row 回调（不是 gorm:query），按表名命中。
		db.Callback().Row().Before("gorm:row").Register("cov:fail_counts", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotation_replies" && tx.Statement.SQL.String() == "" {
				tx.AddError(errors.New("forced counts failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1"}))
		if res.Success || !strings.Contains(res.Error, "list annotation replies:") {
			t.Fatalf("回复计数失败应报错, got %+v", res)
		}
	})
	t.Run("recent replies error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := db.Create(&model.DocumentAnnotation{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "q"}).Error; err != nil {
			t.Fatalf("seed anno: %v", err)
		}
		db.Callback().Row().Before("gorm:row").Register("cov:fail_recent", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "ROW_NUMBER") {
				tx.AddError(errors.New("forced recent failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1"}))
		if res.Success || !strings.Contains(res.Error, "list annotation replies:") {
			t.Fatalf("最近回复查询失败应报错, got %+v", res)
		}
	})
}

func TestDocumentPendingAnnotationBranches(t *testing.T) {
	t.Run("limit zero", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := db.Create(&model.DocumentAnnotation{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "q", Note: "待答"}).Error; err != nil {
			t.Fatalf("seed anno: %v", err)
		}
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{
			"document_id": "d1", "pending": true, "limit": 0,
		}))
		if !res.Success {
			t.Fatalf("limit=0 应成功, got %+v", res)
		}
		var out struct {
			Annotations []any `json:"annotations"`
			Total       int   `json:"total"`
		}
		if err := json.Unmarshal(res.Data, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out.Total != 1 || len(out.Annotations) != 0 {
			t.Fatalf("limit=0 应只回总数, got total=%d len=%d", out.Total, len(out.Annotations))
		}
	})
	t.Run("scan limit logs", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		rows := make([]model.DocumentAnnotation, 0, annotationScanLimit+1)
		for i := 0; i <= annotationScanLimit; i++ {
			rows = append(rows, model.DocumentAnnotation{
				ID: "a" + padDocNum(i), UserID: "u1", DocumentID: "d1", Quote: "q", Note: "待答",
			})
		}
		if err := db.Create(&rows).Error; err != nil {
			t.Fatalf("seed annos: %v", err)
		}
		var buf bytes.Buffer
		oldOut := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(oldOut)
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1", "pending": true}))
		if !res.Success {
			t.Fatalf("扫描达上限应降级成功, got %+v", res)
		}
		if !strings.Contains(buf.String(), "扫描达上限") {
			t.Fatalf("扫描达上限必须留痕, got:\n%s", buf.String())
		}
	})
	t.Run("latest error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := db.Create(&model.DocumentAnnotation{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "q", Note: "待答"}).Error; err != nil {
			t.Fatalf("seed anno: %v", err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_latest", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotation_replies" && len(tx.Statement.Selects) == 0 &&
				!strings.Contains(tx.Statement.SQL.String(), "ROW_NUMBER") {
				tx.AddError(errors.New("forced latest failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1", "pending": true}))
		if res.Success || !strings.Contains(res.Error, "list annotations:") {
			t.Fatalf("最新回复查询失败应报错, got %+v", res)
		}
	})
}

func TestDocumentReplyAnnotationBranches(t *testing.T) {
	seedAnno := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(&model.DocumentAnnotation{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "q", Note: "n"}).Error; err != nil {
			t.Fatalf("seed anno: %v", err)
		}
	}
	t.Run("decode error", func(t *testing.T) {
		tl, _ := setupDocumentToolWithDB(t)
		if res := tl.Execute(docTestCtx(), "reply_annotation", json.RawMessage(`{"nope":1}`)); res.Success || !strings.Contains(res.Error, "invalid args") {
			t.Fatalf("坏参数应报错, got %+v", res)
		}
	})
	t.Run("too long", func(t *testing.T) {
		tl, _ := setupDocumentToolWithDB(t)
		res := tl.Execute(docTestCtx(), "reply_annotation", mustMarshal(t, map[string]any{
			"annotation_id": "a1", "content": strings.Repeat("字", maxAnnotationReplyLen+1),
		}))
		if res.Success || !strings.Contains(res.Error, "回复超长") {
			t.Fatalf("超长回复应报错, got %+v", res)
		}
	})
	t.Run("annotation not found", func(t *testing.T) {
		tl, _ := setupDocumentToolWithDB(t)
		res := tl.Execute(docTestCtx(), "reply_annotation", mustMarshal(t, map[string]any{
			"annotation_id": "missing", "content": "答",
		}))
		if res.Success || !strings.Contains(res.Error, "annotation not found") {
			t.Fatalf("批注不存在应报错, got %+v", res)
		}
	})
	t.Run("count error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedAnno(t, db)
		db.Callback().Query().Before("gorm:query").Register("cov:fail_reply_count", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotation_replies" {
				tx.AddError(errors.New("forced count failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "reply_annotation", mustMarshal(t, map[string]any{"annotation_id": "a1", "content": "答"}))
		if res.Success || !strings.Contains(res.Error, "count replies:") {
			t.Fatalf("回复计数失败应报错, got %+v", res)
		}
	})
	t.Run("quota reached", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedAnno(t, db)
		replies := make([]model.DocumentAnnotationReply, 0, maxRepliesPerAnnotation)
		for i := 0; i < maxRepliesPerAnnotation; i++ {
			replies = append(replies, model.DocumentAnnotationReply{
				ID: "r" + padDocNum(i), AnnotationID: "a1", DocumentID: "d1", UserID: "u1",
				Role: "assistant", Content: "答", Source: "chat",
			})
		}
		if err := db.Create(&replies).Error; err != nil {
			t.Fatalf("seed replies: %v", err)
		}
		res := tl.Execute(docTestCtx(), "reply_annotation", mustMarshal(t, map[string]any{"annotation_id": "a1", "content": "答"}))
		if res.Success || !strings.Contains(res.Error, "回复数量已达上限") {
			t.Fatalf("达到回复上限应拒绝, got %+v", res)
		}
	})
	t.Run("create error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedAnno(t, db)
		db.Callback().Create().Before("gorm:create").Register("cov:fail_reply_create", func(tx *gorm.DB) {
			if tx.Statement.Table == "document_annotation_replies" {
				tx.AddError(errors.New("forced create failure"))
			}
		})
		res := tl.Execute(docTestCtx(), "reply_annotation", mustMarshal(t, map[string]any{"annotation_id": "a1", "content": "答"}))
		if res.Success || !strings.Contains(res.Error, "save reply:") {
			t.Fatalf("回复落库失败应报错, got %+v", res)
		}
	})
}

func TestDocumentQueryListDeleteErrorBranches(t *testing.T) {
	failDocumentsQuery := func(db *gorm.DB, name string) {
		db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table == "documents" {
				tx.AddError(errors.New("forced documents query failure"))
			}
		})
	}
	seedDoc := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
			Audience: model.DocumentAudienceFinished}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	t.Run("fields shape error", func(t *testing.T) {
		tl, _ := setupDocumentToolWithDB(t)
		res := tl.Execute(docTestCtx(), "query_documents", mustMarshal(t, map[string]any{"fields": "[bad"}))
		if res.Success || !strings.Contains(res.Error, "fields 需为") {
			t.Fatalf("坏 fields 应报错, got %+v", res)
		}
	})
	t.Run("query error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedDoc(t, db)
		failDocumentsQuery(db, "cov:fail_query_docs")
		res := tl.Execute(docTestCtx(), "query_documents", json.RawMessage(`{}`))
		if res.Success || !strings.Contains(res.Error, "query documents:") {
			t.Fatalf("查询失败应报错, got %+v", res)
		}
	})
	t.Run("list error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedDoc(t, db)
		failDocumentsQuery(db, "cov:fail_list_docs")
		res := tl.Execute(docTestCtx(), "list_documents", json.RawMessage(`{}`))
		if res.Success || !strings.Contains(res.Error, "list documents:") {
			t.Fatalf("列表失败应报错, got %+v", res)
		}
	})
	t.Run("delete error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedDoc(t, db)
		db.Callback().Update().Before("gorm:update").Register("cov:fail_delete", func(tx *gorm.DB) {
			tx.AddError(errors.New("forced delete failure"))
		})
		res := tl.Execute(docTestCtx(), "delete_document", mustMarshal(t, map[string]any{"id": "d1"}))
		if res.Success || !strings.Contains(res.Error, "delete document:") {
			t.Fatalf("删除失败应报错, got %+v", res)
		}
	})
	t.Run("tags error", func(t *testing.T) {
		tl, db := setupDocumentToolWithDB(t)
		seedDoc(t, db)
		failDocumentsQuery(db, "cov:fail_list_tags")
		res := tl.Execute(docTestCtx(), "list_tags", json.RawMessage(`{}`))
		if res.Success || !strings.Contains(res.Error, "list tags:") {
			t.Fatalf("标签失败应报错, got %+v", res)
		}
	})
}

// padDocNum 把序号补成 3 位，生成可排序的稳定 ID。
func padDocNum(i int) string {
	s := "000" + strconv.Itoa(i)
	return s[len(s)-3:]
}

func TestDocumentPendingListError(t *testing.T) {
	tl, db := setupDocumentToolWithDB(t)
	if err := db.Create(&model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "body",
		Audience: model.DocumentAudienceFinished}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	db.Callback().Query().Before("gorm:query").Register("cov:fail_pending_list", func(tx *gorm.DB) {
		if tx.Statement.Table == "document_annotations" {
			tx.AddError(errors.New("forced pending list failure"))
		}
	})
	res := tl.Execute(docTestCtx(), "list_annotations", mustMarshal(t, map[string]any{"document_id": "d1", "pending": true}))
	if res.Success || !strings.Contains(res.Error, "list annotations:") {
		t.Fatalf("pending 扫描失败应报错, got %+v", res)
	}
}

func TestDocumentSyncImagesErrorsDegrade(t *testing.T) {
	closedDB := func(t *testing.T) *gorm.DB {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		return db
	}

	t.Run("promote fails", func(t *testing.T) {
		_, db := setupDocumentToolWithDB(t)
		tl := NewDocumentTool(service.NewDocumentRepo(db), service.NewDocumentAnnotationRepo(db),
			service.NewDocumentAnnotationReplyRepo(db), service.NewImageAssetRepo(closedDB(t)),
			service.NewImageRefRepo(db))
		var buf bytes.Buffer
		oldOut := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(oldOut)

		res := tl.Execute(docTestCtx(), "create_document", mustMarshal(t, map[string]any{
			"title": "配图", "audience": model.DocumentAudienceFinished,
			"content": "![图](/images/00000000-0000-0000-0000-000000000000.png)",
		}))
		if !res.Success {
			t.Fatalf("配图升级失败不应影响保存, got %+v", res)
		}
		if !strings.Contains(buf.String(), "promote images failed") {
			t.Fatalf("升级失败应记日志, got:\n%s", buf.String())
		}
	})

	t.Run("refs sync fails", func(t *testing.T) {
		_, db := setupDocumentToolWithDB(t)
		tl := NewDocumentTool(service.NewDocumentRepo(db), service.NewDocumentAnnotationRepo(db),
			service.NewDocumentAnnotationReplyRepo(db), service.NewImageAssetRepo(db),
			service.NewImageRefRepo(closedDB(t)))
		var buf bytes.Buffer
		oldOut := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(oldOut)

		res := tl.Execute(docTestCtx(), "create_document", mustMarshal(t, map[string]any{
			"title": "无图", "content": "body", "audience": model.DocumentAudienceFinished,
		}))
		if !res.Success {
			t.Fatalf("引用同步失败不应影响保存, got %+v", res)
		}
		if !strings.Contains(buf.String(), "sync image refs failed") {
			t.Fatalf("引用同步失败应记日志, got:\n%s", buf.String())
		}
	})
}
