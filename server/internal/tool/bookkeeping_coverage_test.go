package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// setupBookkeepingWithDB 与 setupBookkeepingTool 同构，额外暴露 db 供错误注入。
func setupBookkeepingWithDB(t *testing.T) (*BookkeepingTool, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Bill{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	return NewBookkeepingTool(service.NewBillRepo(db)), db
}

// closedBookkeepingTool 返回指向已关闭库的工具，稳定触发仓储错误分支。
func closedBookkeepingTool(t *testing.T) *BookkeepingTool {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return NewBookkeepingTool(service.NewBillRepo(db))
}

func billTestCtx() *ExecuteContext {
	return &ExecuteContext{Ctx: context.Background(), UserID: "u1"}
}

func captureBookkeepingLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func TestBookkeepingExecuteUnknown(t *testing.T) {
	tool, _ := setupBookkeepingWithDB(t)
	res := tool.Execute(billTestCtx(), "nope", json.RawMessage(`{}`))
	if res.Success || !strings.Contains(res.Error, "unknown function nope") {
		t.Fatalf("未知函数应报错, got %+v", res)
	}
}

func TestBookkeepingCreateUpdateValidation(t *testing.T) {
	tool, db := setupBookkeepingWithDB(t)
	ec := billTestCtx()

	res := tool.Execute(ec, "create_bill", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}
	res = tool.Execute(ec, "create_bill", mustMarshal(t, map[string]any{"item": "", "amount": 0, "owner": ""}))
	if res.Success || !strings.Contains(res.Error, "item, amount, and owner are required") {
		t.Fatalf("缺必填字段应报错, got %+v", res)
	}

	if err := db.Create(&model.Bill{ID: "b1", UserID: "u1", Item: "旧", Amount: 1,
		Category1: "餐饮", Category2: "啤酒", ConsumeType: "一次性", Date: "2026-01-01",
		PayType: "现金", Owner: "张三", Status: model.BillStatusNormal}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	res = tool.Execute(ec, "update_bill", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}
	res = tool.Execute(ec, "update_bill", json.RawMessage(`{}`))
	if res.Success || !strings.Contains(res.Error, "id is required for update") {
		t.Fatalf("缺 id 应报错, got %+v", res)
	}
	res = tool.Execute(ec, "update_bill", mustMarshal(t, map[string]any{"id": "missing"}))
	if res.Success || !strings.Contains(res.Error, "bill not found") {
		t.Fatalf("账单不存在应报错, got %+v", res)
	}

	if err := db.Create(&model.Bill{ID: "b2", UserID: "u2", Item: "别人的", Amount: 1,
		Status: model.BillStatusNormal}).Error; err != nil {
		t.Fatalf("seed other: %v", err)
	}
	res = tool.Execute(ec, "update_bill", mustMarshal(t, map[string]any{"id": "b2", "item": "改"}))
	if res.Success || !strings.Contains(res.Error, "access denied") {
		t.Fatalf("越权更新应报错, got %+v", res)
	}

	res = tool.Execute(ec, "update_bill", mustMarshal(t, map[string]any{
		"id": "b1", "item": "新", "amount": 9.9, "category1": "交通", "category2": "地铁",
		"consume_type": "周期", "pay_type": "公积金",
	}))
	if !res.Success {
		t.Fatalf("全字段更新失败: %s", res.Error)
	}
	var got model.Bill
	if err := db.First(&got, "id = ?", "b1").Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Item != "新" || got.Amount != 9.9 || got.Category1 != "交通" || got.Category2 != "地铁" ||
		got.ConsumeType != "周期" || got.PayType != "公积金" {
		t.Fatalf("更新字段未落库, got %+v", got)
	}
}

func TestBookkeepingRepoErrors(t *testing.T) {
	failBillUpdate := func(db *gorm.DB, name string) {
		db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table == "bills" {
				tx.AddError(errors.New("forced bill update failure"))
			}
		})
	}

	t.Run("create error", func(t *testing.T) {
		tool := closedBookkeepingTool(t)
		res := tool.Execute(billTestCtx(), "create_bill", mustMarshal(t, map[string]any{
			"item": "咖啡", "amount": 10, "owner": "张三",
		}))
		if res.Success || !strings.Contains(res.Error, "create bill failed:") {
			t.Fatalf("落库失败应报错, got %+v", res)
		}
	})

	t.Run("update error", func(t *testing.T) {
		tool, db := setupBookkeepingWithDB(t)
		if err := db.Create(&model.Bill{ID: "b1", UserID: "u1", Item: "旧", Amount: 1,
			Status: model.BillStatusNormal}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		failBillUpdate(db, "cov:fail_bill_update")
		res := tool.Execute(billTestCtx(), "update_bill", mustMarshal(t, map[string]any{"id": "b1", "item": "新"}))
		if res.Success || !strings.Contains(res.Error, "update bill failed:") {
			t.Fatalf("更新落库失败应报错, got %+v", res)
		}
	})

	t.Run("batch update error", func(t *testing.T) {
		tool, db := setupBookkeepingWithDB(t)
		failBillUpdate(db, "cov:fail_bill_batch")
		res := tool.Execute(billTestCtx(), "batch_update_bills", mustMarshal(t, map[string]any{"set_owner": "张三"}))
		if res.Success || !strings.Contains(res.Error, "batch update failed:") {
			t.Fatalf("批量更新失败应报错, got %+v", res)
		}
	})

	t.Run("delete error", func(t *testing.T) {
		tool, db := setupBookkeepingWithDB(t)
		if err := db.Create(&model.Bill{ID: "b1", UserID: "u1", Item: "旧", Amount: 1,
			Status: model.BillStatusNormal}).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
		failBillUpdate(db, "cov:fail_bill_delete")
		res := tool.Execute(billTestCtx(), "cancel_bill", mustMarshal(t, map[string]any{"id": "b1"}))
		if res.Success || !strings.Contains(res.Error, "delete bill failed:") {
			t.Fatalf("删除失败应报错, got %+v", res)
		}
	})

	t.Run("query error", func(t *testing.T) {
		tool := closedBookkeepingTool(t)
		res := tool.Execute(billTestCtx(), "query_bills", json.RawMessage(`{}`))
		if res.Success || !strings.Contains(res.Error, "query bills failed:") {
			t.Fatalf("查询失败应报错, got %+v", res)
		}
	})

	t.Run("stats and options errors", func(t *testing.T) {
		tool := closedBookkeepingTool(t)
		cases := map[string]string{
			"get_monthly_stats":    "monthly stats failed:",
			"get_category_stats":   "category stats failed:",
			"get_category_options": "query category options failed:",
			"get_owner_options":    "query owner options failed:",
		}
		for fn, want := range cases {
			res := tool.Execute(billTestCtx(), fn, json.RawMessage(`{}`))
			if res.Success || !strings.Contains(res.Error, want) {
				t.Fatalf("%s 失败应报错, got %+v", fn, res)
			}
		}
	})
}

func TestBookkeepingParseAndLimitEdges(t *testing.T) {
	tool, db := setupBookkeepingWithDB(t)
	ec := billTestCtx()
	bills := []model.Bill{
		{ID: "b1", UserID: "u1", Item: "a", Amount: 1, Date: "2026-01-01", Status: model.BillStatusNormal},
		{ID: "b2", UserID: "u1", Item: "b", Amount: 2, Date: "2026-01-02", Status: model.BillStatusNormal},
		{ID: "b3", UserID: "u1", Item: "c", Amount: 3, Date: "2026-01-03", Status: model.BillStatusNormal},
	}
	if err := db.Create(&bills).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	logs := captureBookkeepingLog(t)
	res := tool.Execute(ec, "query_bills", json.RawMessage(`{bad`))
	if !res.Success {
		t.Fatalf("坏参数应降级继续查询, got %+v", res)
	}
	if !strings.Contains(logs.String(), "parse args error") {
		t.Fatalf("坏参数应留痕, got:\n%s", logs.String())
	}

	// 再塞 201 条，让总数越过 200，验证 limit 上限与默认值真的生效。
	more := make([]model.Bill, 0, 201)
	for i := 0; i < 201; i++ {
		more = append(more, model.Bill{ID: fmt.Sprintf("bx%03d", i), UserID: "u1", Item: "x",
			Amount: 1, Date: "2026-02-01", Status: model.BillStatusNormal})
	}
	if err := db.Create(&more).Error; err != nil {
		t.Fatalf("seed more: %v", err)
	}
	var page struct {
		Bills  []billSummary `json:"bills"`
		Notice string        `json:"notice"`
	}
	res = tool.Execute(ec, "query_bills", mustMarshal(t, map[string]any{"limit": 500}))
	if !res.Success {
		t.Fatalf("超限 limit 应成功, got %+v", res)
	}
	if err := json.Unmarshal(res.Data, &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Bills) != 200 || !strings.Contains(page.Notice, "前 200 条") {
		t.Fatalf("limit 500 应截断到 200, got len=%d notice=%q", len(page.Bills), page.Notice)
	}

	res = tool.Execute(ec, "query_bills", json.RawMessage(`{}`))
	if !res.Success {
		t.Fatalf("默认 limit 应成功, got %+v", res)
	}
	if err := json.Unmarshal(res.Data, &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Bills) != 50 || !strings.Contains(page.Notice, "前 50 条") {
		t.Fatalf("默认 limit 应为 50, got len=%d notice=%q", len(page.Bills), page.Notice)
	}

	// 总数大于 limit 时带 notice，提示模型缩小范围。
	res = tool.Execute(ec, "query_bills", mustMarshal(t, map[string]any{"limit": 1}))
	if !res.Success || !strings.Contains(string(res.Data), "仅返回前 1 条") {
		t.Fatalf("截断应带 notice, got %s", res.Data)
	}

	res = tool.Execute(ec, "get_bill_by_id", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}

	res = tool.Execute(ec, "batch_update_bills", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("批量更新坏参数应报错, got %+v", res)
	}

	logs.Reset()
	res = tool.Execute(ec, "get_monthly_stats", json.RawMessage(`{bad`))
	if !res.Success {
		t.Fatalf("月度统计坏参数应降级继续, got %+v", res)
	}
	if !strings.Contains(logs.String(), "parse args error") {
		t.Fatalf("坏参数应留痕, got:\n%s", logs.String())
	}

	logs.Reset()
	res = tool.Execute(ec, "get_category_stats", json.RawMessage(`{bad`))
	if !res.Success {
		t.Fatalf("分类统计坏参数应降级继续, got %+v", res)
	}
	if !strings.Contains(logs.String(), "parse args error") {
		t.Fatalf("坏参数应留痕, got:\n%s", logs.String())
	}
}
