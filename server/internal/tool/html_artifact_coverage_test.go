package tool

// 补齐 html_artifact 拆分后各文件的剩余可达分支：参数校验、DB 错误降级、
// 配额 TTL、结构读取边界。解析器（x/net/html）几乎不返回 parse error，
// 对应防御分支不硬造输入（见交付说明）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func covArtifactCtx() *ExecuteContext {
	return &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1", TurnID: "turn-cov"}
}

func TestHTMLArtifactExecuteUnknownFunc(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	res := tl.Execute(covArtifactCtx(), "nope", json.RawMessage(`{}`))
	if res.Success || !strings.Contains(res.Error, "未知函数") {
		t.Fatalf("未知函数应报错, got %+v", res)
	}
}

func TestHTMLArtifactResultJSONMarshalError(t *testing.T) {
	res := resultJSON(map[string]any{"bad": func() {}})
	if res.Success || !strings.Contains(res.Error, "结果序列化失败") {
		t.Fatalf("不可序列化值应降级为错误结果, got %+v", res)
	}
}

func TestHTMLArtifactValidateTagsTooLong(t *testing.T) {
	long := strings.Repeat("标", maxArtifactTagsLen+1)
	if _, msg := validateArtifactTags(long); !strings.Contains(msg, "标签总长超过") {
		t.Fatalf("单标签超长应拒绝, got %q", msg)
	}
}

func TestHTMLArtifactAllowOneTTLAndQuota(t *testing.T) {
	tl := &HTMLArtifactTool{turnCount: map[string]turnCounter{
		"old": {n: 1, at: time.Now().Add(-turnCounterTTL - time.Minute)},
	}}
	if !tl.allowOne("new") {
		t.Fatal("新 turn 应放行")
	}
	if _, ok := tl.turnCount["old"]; ok {
		t.Fatal("过期计数应被清理")
	}
	tl2 := &HTMLArtifactTool{turnCount: map[string]turnCounter{}}
	for i := 0; i < maxArtifactsPerTurn; i++ {
		if !tl2.allowOne("turn") {
			t.Fatalf("第 %d 次应放行", i+1)
		}
	}
	if tl2.allowOne("turn") {
		t.Fatal("超出单轮配额应拒绝")
	}
}

func TestHTMLArtifactCreateArgValidation(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	cases := []struct {
		name string
		args json.RawMessage
		want string
	}{
		{"decode error", json.RawMessage(`{"nope":1}`), "invalid args"},
		{"empty html", artArgs("标题", "摘要", " "), "html 必填"},
		{"title too long", artArgs(strings.Repeat("标", maxArtifactTitleLen+1), "摘要", samplePage), "title 超过"},
		{"summary too long", artArgs("标题", strings.Repeat("摘", maxArtifactSumLen+1), samplePage), "summary 超过"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := tl.Execute(ec, "create", tc.args)
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("want %q, got %+v", tc.want, res)
			}
		})
	}

	res := tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", TurnID: "turn-no-conv"},
		"create", artArgs("标题", "摘要", samplePage))
	if res.Success || !strings.Contains(res.Error, "没有会话上下文") {
		t.Fatalf("空 ConvID 应拒绝, got %+v", res)
	}
}

func TestHTMLArtifactManageArgValidation(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	res := tl.Execute(ec, "list", json.RawMessage(`{"nope":1}`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("list decode error, got %+v", res)
	}
	res = tl.Execute(ec, "delete", json.RawMessage(`{"nope":1}`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("delete decode error, got %+v", res)
	}

	// limit > 30 应夹到 30（种子 32 页：total=32，items=30）。
	base := time.Now().Add(-time.Hour)
	seed := make([]model.Artifact, 32)
	for i := range seed {
		seed[i] = model.Artifact{ID: "p" + pad2(i), UserID: "u1", ConversationID: "c1",
			Title: "页", Summary: "s", Tags: "测试标签", HTML: samplePage, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
	}
	if err := db.Create(&seed).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	res = tl.Execute(ec, "list", json.RawMessage(`{"limit":31}`))
	if !res.Success {
		t.Fatalf("list failed: %s", res.Error)
	}
	var out struct {
		Items []struct {
			ArtifactID string `json:"artifact_id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if out.Total != 32 || len(out.Items) != 30 {
		t.Fatalf("limit 应夹到 30: total=%d items=%d", out.Total, len(out.Items))
	}

	// offset < 0 应回落到 0：第一条仍是最新的。
	res = tl.Execute(ec, "list", json.RawMessage(`{"limit":1,"offset":-5}`))
	if !res.Success {
		t.Fatalf("list offset failed: %s", res.Error)
	}
	out.Items = nil
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(out.Items) != 1 || out.Items[0].ArtifactID != "p"+pad2(31) {
		t.Fatalf("offset<0 应落到第一页最新项, got %+v", out.Items)
	}

	// 超 100 个 id 直接拒绝。
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = "x" + pad2(i)
	}
	args, _ := json.Marshal(map[string]any{"artifact_ids": ids})
	res = tl.Execute(ec, "delete", args)
	if res.Success || !strings.Contains(res.Error, "最多删 100 页") {
		t.Fatalf("超量删除应拒绝, got %+v", res)
	}
}

func pad2(i int) string {
	return string([]byte{byte('a' + i/26), byte('a' + i%26)})
}

func TestHTMLArtifactGetViewValidationAndTreeTruncation(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	longClass := strings.Repeat("c", maxOutlineClassRunes+5)
	page := `<html><body><div class="` + longClass + `"><p>` + strings.Repeat("内容", 120) + `</p></div></body></html>`
	res := tl.Execute(ec, "create", artArgs("结构页", "测试", page))
	if !res.Success {
		t.Fatalf("create failed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)

	args, _ := json.Marshal(map[string]string{"artifact_id": id, "view": "bogus"})
	res = tl.Execute(ec, "get", args)
	if res.Success || !strings.Contains(res.Error, "未知 view") {
		t.Fatalf("未知 view 应报错, got %+v", res)
	}

	args, _ = json.Marshal(map[string]string{"artifact_id": id, "view": "block"})
	res = tl.Execute(ec, "get", args)
	if res.Success || !strings.Contains(res.Error, "需要 nid") {
		t.Fatalf("block 缺 nid 应报错, got %+v", res)
	}

	args, _ = json.Marshal(map[string]string{"artifact_id": id, "view": "tree"})
	res = tl.Execute(ec, "get", args)
	if !res.Success {
		t.Fatalf("tree failed: %s", res.Error)
	}
	var tree struct {
		Nodes []struct {
			Class          string `json:"class"`
			ClassTruncated bool   `json:"class_truncated"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(res.Data, &tree); err != nil {
		t.Fatalf("decode tree: %v", err)
	}
	found := false
	for _, n := range tree.Nodes {
		if n.Class != "" {
			found = true
			if !n.ClassTruncated || utf8.RuneCountInString(n.Class) > maxOutlineClassRunes {
				t.Fatalf("超长 class 应截断并标记: %+v", n)
			}
		}
	}
	if !found {
		t.Fatal("tree 应包含带 class 的容器")
	}
}

func TestHTMLArtifactDBErrorsDegrade(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	// 先建一页，再关库制造统一的 DB 错误。
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed create: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if res := tl.Execute(ec, "get", mustJSON(t, map[string]string{"artifact_id": id})); res.Success || !strings.Contains(res.Error, "读页面失败") {
		t.Fatalf("get DB error: %+v", res)
	}
	if res := tl.Execute(ec, "list", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "查页面列表失败") {
		t.Fatalf("list DB error: %+v", res)
	}
	if res := tl.Execute(ec, "list_tags", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "查标签失败") {
		t.Fatalf("list_tags DB error: %+v", res)
	}
	if res := tl.Execute(ec, "delete", mustJSON(t, map[string]any{"artifact_ids": []string{id}})); res.Success || !strings.Contains(res.Error, "查页面失败") {
		t.Fatalf("delete DB error: %+v", res)
	}
	if res := tl.Execute(ec, "create", reviseArgs("改", "摘要", samplePage, id)); res.Success || !strings.Contains(res.Error, "查页面失败") {
		t.Fatalf("create revision DB error: %+v", res)
	}
	if res := tl.Execute(ec, "patch", mustJSON(t, map[string]any{"artifact_id": id, "title": "新标题"})); res.Success || !strings.Contains(res.Error, "读页面失败") {
		t.Fatalf("patch DB error: %+v", res)
	}
}

func TestHTMLArtifactCreateRevisionUpdateError(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed create: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	db.Callback().Update().Before("gorm:update").Register("cov:fail_revision", func(tx *gorm.DB) {
		tx.AddError(errors.New("forced update failure"))
	})
	res = tl.Execute(ec, "create", reviseArgs("改过", "摘要", samplePage, id))
	if res.Success || !strings.Contains(res.Error, "保存页面失败") {
		t.Fatalf("改版 Update 失败应报错, got %+v", res)
	}
}

func TestHTMLArtifactCreateInsertError(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	db.Callback().Create().Before("gorm:create").Register("cov:fail_create", func(tx *gorm.DB) {
		tx.AddError(errors.New("forced create failure"))
	})
	res := tl.Execute(covArtifactCtx(), "create", artArgs("页", "摘要", samplePage))
	if res.Success || !strings.Contains(res.Error, "保存页面失败") {
		t.Fatalf("新建 Create 失败应报错, got %+v", res)
	}
}

func TestHTMLArtifactDeleteErrors(t *testing.T) {
	t.Run("DeleteMany error", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		if err := db.Create(&model.Artifact{ID: "p1", UserID: "u1", ConversationID: "c1",
			Title: "页", Summary: "s", Tags: "标签", HTML: samplePage}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		db.Callback().Delete().Before("gorm:delete").Register("cov:fail_delete", func(tx *gorm.DB) {
			tx.AddError(errors.New("forced delete failure"))
		})
		res := tl.Execute(covArtifactCtx(), "delete", mustJSON(t, map[string]any{"artifact_ids": []string{"p1"}}))
		if res.Success || !strings.Contains(res.Error, "删除页面失败") {
			t.Fatalf("DeleteMany 失败应报错, got %+v", res)
		}
	})

	t.Run("Unpin error degrades", func(t *testing.T) {
		_, db, images, cleanup := setupArtifactTool(t)
		defer cleanup()
		if err := db.Create(&model.Artifact{ID: "p1", UserID: "u1", ConversationID: "c1",
			Title: "页", Summary: "s", Tags: "标签", HTML: samplePage}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		closedDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "refs-closed.db")), &gorm.Config{})
		if err != nil {
			t.Fatalf("open closed db: %v", err)
		}
		sqlDB, err := closedDB.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		// 页面删除成功、解绑引用失败：只降级日志，整体仍算删除成功。
		tl := NewHTMLArtifactTool(service.NewArtifactRepo(db), images, service.NewImageRefRepo(closedDB))
		res := tl.Execute(covArtifactCtx(), "delete", mustJSON(t, map[string]any{"artifact_ids": []string{"p1"}}))
		if !res.Success {
			t.Fatalf("Unpin 失败应降级成功, got %+v", res)
		}
	})
}

func TestHTMLArtifactPatchMetaError(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	if err := db.Create(&model.Artifact{ID: "p1", UserID: "u1", ConversationID: "c1",
		Title: "页", Summary: "s", Tags: "标签", HTML: samplePage, SourceHTML: samplePage}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	db.Callback().Update().Before("gorm:update").Register("cov:fail_meta", func(tx *gorm.DB) {
		tx.AddError(errors.New("forced update failure"))
	})
	res := tl.Execute(covArtifactCtx(), "patch", mustJSON(t, map[string]any{"artifact_id": "p1", "title": "新标题"}))
	if res.Success || !strings.Contains(res.Error, "保存标题/摘要/标签失败") {
		t.Fatalf("SetMeta 失败应报错, got %+v", res)
	}
}

func TestHTMLArtifactPatchSaveError(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed create: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	out := getOutlineResult(t, tl, id)
	block := outlineByNID(t, out, "t1")
	db.Callback().Update().Before("gorm:update").Register("cov:fail_save", func(tx *gorm.DB) {
		tx.AddError(errors.New("forced update failure"))
	})
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"ops":         []map[string]string{{"nid": "t1", "hash": block.Hash, "text": "改过"}},
	}))
	if res.Success || !strings.Contains(res.Error, "保存页面失败") {
		t.Fatalf("UpdateIfSourceUnchanged 失败应报错, got %+v", res)
	}
}

func TestHTMLArtifactPreparePageImageErrors(t *testing.T) {
	t.Run("image repo error", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying db: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		page := `<html><body><p>` + strings.Repeat("内容", 120) + `</p><img src="image:11111111-1111-4111-8111-111111111111"></body></html>`
		res := tl.Execute(covArtifactCtx(), "create", artArgs("页", "摘要", page))
		if res.Success || !strings.Contains(res.Error, "查图片记录") {
			t.Fatalf("图片记录查询失败应报错, got %+v", res)
		}
	})

	t.Run("image file lost", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		asset := model.ImageAsset{ID: "22222222-2222-4222-8222-222222222222", UserID: "u1", Ext: "png", Mime: "image/png",
			Bytes: 10, Visibility: "private", Source: "upload"}
		if err := db.Create(&asset).Error; err != nil {
			t.Fatalf("seed asset: %v", err)
		}
		page := `<html><body><p>` + strings.Repeat("内容", 120) + `</p><img src="image:22222222-2222-4222-8222-222222222222"></body></html>`
		res := tl.Execute(covArtifactCtx(), "create", artArgs("页", "摘要", page))
		if res.Success || !strings.Contains(res.Error, "文件已丢失") {
			t.Fatalf("文件丢失应报错, got %+v", res)
		}
	})
}

func TestHTMLArtifactSyncImageRefsErrorsDegrade(t *testing.T) {
	closed, err := gorm.Open(sqlite.Open("file:cov-closed?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB, err := closed.DB()
	if err != nil {
		t.Fatalf("underlying: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	images := service.NewImageStore(t.TempDir(), 1<<20, service.NewImageAssetRepo(closed), nil)
	tl := NewHTMLArtifactTool(service.NewArtifactRepo(closed), images, service.NewImageRefRepo(closed))

	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)
	// refs.Sync 与 MarkReferenced 都失败：两条都要降级成日志，不影响调用方。
	tl.syncImageRefs(covArtifactCtx(), "p1", []string{"img1"})
	logs := buf.String()
	if !strings.Contains(logs, "[html] sync image refs") {
		t.Fatalf("Sync 失败应记日志, got:\n%s", logs)
	}
	if !strings.Contains(logs, "[html] mark referenced") {
		t.Fatalf("MarkReferenced 失败应记日志, got:\n%s", logs)
	}
}

// —— 第二轮补齐：参数校验、改版边界、!ok 竞态分支 ——

func TestHTMLArtifactCreateRevisionTagAndBigPage(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed create: %s", res.Error)
	}
	id := artifactIDFrom(t, res)

	// 改版显式传 6 个标签 → 标签数量校验失败。
	res = tl.Execute(ec, "create", reviseWithTagsArgs(samplePage, id, "a,b,c,d,e,f"))
	if res.Success || !strings.Contains(res.Error, "标签最多") {
		t.Fatalf("改版标签超量应拒绝, got %+v", res)
	}

	// 改版重传 >10KB 整页 → 返回 patch 提示。
	big := samplePage + strings.Repeat("<p>追加内容</p>", 1200)
	if len(big) <= 10<<10 {
		t.Fatalf("测试页应超过 10KB, got %d", len(big))
	}
	res = tl.Execute(ec, "create", reviseArgs("页", "摘要", big, id))
	if !res.Success {
		t.Fatalf("大页改版失败: %s", res.Error)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if tip, _ := out["tip"].(string); !strings.Contains(tip, "html.patch") {
		t.Fatalf("大页改版应提示走 patch, got %+v", out)
	}

	_ = db
}

func TestHTMLArtifactPatchArgAndNotFound(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()

	if res := tl.Execute(ec, "patch", json.RawMessage(`{"nope":1}`)); res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("patch decode error: %+v", res)
	}
	if res := tl.Execute(ec, "patch", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "artifact_id 必填") {
		t.Fatalf("patch 空 id: %+v", res)
	}
	if res := tl.Execute(ec, "patch", mustJSON(t, map[string]string{"artifact_id": "missing-id", "title": "新"})); res.Success || !strings.Contains(res.Error, "读不到页面") {
		t.Fatalf("patch 不存在: %+v", res)
	}
}

func TestHTMLArtifactGetDecodeError(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	res := tl.Execute(covArtifactCtx(), "get", json.RawMessage(`{"nope":1}`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("get decode error: %+v", res)
	}
}

func TestHTMLArtifactLegacyFallbackError(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	// 老页面：没有 source_html，只有整页 html。
	if err := db.Create(&model.Artifact{ID: "legacy1", UserID: "u1", ConversationID: "c1",
		Title: "老页", Summary: "s", Tags: "标签", HTML: samplePage}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	// GetForRead 带 Select（窄列）放行；回退读整页（无 Select）时失败。
	db.Callback().Query().Before("gorm:query").Register("cov:fail_full_read", func(tx *gorm.DB) {
		if len(tx.Statement.Selects) == 0 {
			tx.AddError(errors.New("forced full-read failure"))
		}
	})
	res := tl.Execute(covArtifactCtx(), "get", mustJSON(t, map[string]string{"artifact_id": "legacy1", "view": "full"}))
	if res.Success || !strings.Contains(res.Error, "读页面失败") {
		t.Fatalf("老页整页回退读失败应报错, got %+v", res)
	}
}

func TestHTMLArtifactPatchApplyEditError(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"ops":         []map[string]string{{"nid": "nope", "hash": "x", "text": "改"}},
	}))
	if res.Success {
		t.Fatal("未知 nid 应报错")
	}
	if !strings.Contains(res.Error, "nid") && !strings.Contains(res.Error, "块") {
		t.Fatalf("错误文案应可读, got %q", res.Error)
	}
}

func TestHTMLArtifactPatchPreparePageError(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	t1 := outlineByNID(t, getOutlineResult(t, tl, id), "t1")
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"insert": []map[string]string{{
			"after": "t1", "hash": t1.Hash,
			"html": `<p>新块 <img src="image:33333333-3333-4333-8333-333333333333"></p>`,
		}},
	}))
	if res.Success || !strings.Contains(res.Error, "不可用") {
		t.Fatalf("引用不存在的图应报错, got %+v", res)
	}
}

func TestHTMLArtifactUpdateRaceBranches(t *testing.T) {
	// Update/SetMeta 返回 ok=false：在 update 前把行删掉，UPDATE 影响 0 行。
	raceDelete := func(db *gorm.DB, id string) {
		db.Callback().Update().Before("gorm:update").Register("cov:delete_before_update", func(tx *gorm.DB) {
			if err := tx.Exec("DELETE FROM artifacts WHERE id = ?", id).Error; err != nil {
				tx.AddError(err)
			}
		})
	}

	t.Run("create revision !ok", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		ec := covArtifactCtx()
		res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
		if !res.Success {
			t.Fatalf("seed: %s", res.Error)
		}
		id := artifactIDFrom(t, res)
		raceDelete(db, id)
		res = tl.Execute(ec, "create", reviseArgs("改", "摘要", samplePage, id))
		if res.Success || !strings.Contains(res.Error, "要改的页面") {
			t.Fatalf("改版撞删除应报不存在, got %+v", res)
		}
	})

	t.Run("patch meta !ok", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		if err := db.Create(&model.Artifact{ID: "p1", UserID: "u1", ConversationID: "c1",
			Title: "页", Summary: "s", Tags: "标签", HTML: samplePage, SourceHTML: samplePage}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		raceDelete(db, "p1")
		res := tl.Execute(covArtifactCtx(), "patch", mustJSON(t, map[string]any{"artifact_id": "p1", "title": "新"}))
		if res.Success || !strings.Contains(res.Error, "页面已变") {
			t.Fatalf("SetMeta 撞删除应报页面已变, got %+v", res)
		}
	})

	t.Run("patch save !ok", func(t *testing.T) {
		tl, db, _, cleanup := setupArtifactTool(t)
		defer cleanup()
		ec := covArtifactCtx()
		res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
		if !res.Success {
			t.Fatalf("seed: %s", res.Error)
		}
		id := artifactIDFrom(t, res)
		t1 := outlineByNID(t, getOutlineResult(t, tl, id), "t1")
		raceDelete(db, id)
		res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
			"artifact_id": id,
			"ops":         []map[string]string{{"nid": "t1", "hash": t1.Hash, "text": "改"}},
		}))
		if res.Success || !strings.Contains(res.Error, "页面已变") {
			t.Fatalf("UpdateIfSourceUnchanged 撞删除应报页面已变, got %+v", res)
		}
	})
}

func TestHTMLArtifactPatchStyleHashError(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := covArtifactCtx()
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	// 页面有 <style>，但 hash 对不上 → ReplaceStyle 返回 ErrStyleHash。
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"style":       "h1{color:#900}",
		"style_hash":  "deadbeef",
	}))
	if res.Success || !strings.Contains(res.Error, "样式") {
		t.Fatalf("过期 style_hash 应拒绝, got %+v", res)
	}
}

func TestHTMLArtifactListCountUntaggedErrorDegrades(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	if err := db.Create(&model.Artifact{ID: "p1", UserID: "u1", ConversationID: "c1",
		Title: "页", Summary: "s", Tags: "标签", HTML: samplePage}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	// 只让 CountUntagged 的 WHERE（tags IS NULL）失败；ListByTags 的计数照常。
	fired := false
	db.Callback().Query().Before("gorm:query").Register("cov:fail_untagged_count", func(tx *gorm.DB) {
		w, ok := tx.Statement.Clauses["WHERE"]
		if !ok {
			return
		}
		we, ok := w.Expression.(clause.Where)
		if !ok {
			return
		}
		for _, e := range we.Exprs {
			if ex, ok := e.(clause.Expr); ok && strings.Contains(ex.SQL, "tags IS NULL") {
				fired = true
				tx.AddError(errors.New("forced untagged count failure"))
				return
			}
		}
	})
	res := tl.Execute(covArtifactCtx(), "list", json.RawMessage(`{}`))
	if !res.Success {
		t.Fatalf("count 失败不应影响列表, got %+v", res)
	}
	if !fired {
		t.Fatal("失败注入未命中 CountUntagged 查询，测试没有验证到降级分支")
	}
	var out map[string]any
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := out["untagged"]; ok {
		t.Fatal("count 失败时不应带 untagged")
	}
}
