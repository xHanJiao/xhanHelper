package tool

import (
	"encoding/json"
	"fmt"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// BookkeepingTool — 记账工具
type BookkeepingTool struct {
	billRepo *service.BillRepo
}

// NewBookkeepingTool 创建记账工具
func NewBookkeepingTool(billRepo *service.BillRepo) *BookkeepingTool {
	return &BookkeepingTool{billRepo: billRepo}
}

func (t *BookkeepingTool) Name() string { return "bookkeeping" }
func (t *BookkeepingTool) Description() string {
	return "记账工具，可以新增、修改、删除、查询账单，并且查看账单的统计数据"
}

func (t *BookkeepingTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "只读账单查询与统计（worker 组仅只读；写账单仅主循环）。查账单、月/分类统计、分类/归属选项。",
		Funcs:     []string{"query_bills", "get_monthly_stats", "get_bill_by_id"},
		Others:    "分类统计、分类/归属选项、推送卡片（worker 组仅只读；新增/修改/取消/批量改账单仅主循环）",
		Groups:    []string{WorkerGroupBookkeeping},
	}, true
}

func (t *BookkeepingTool) Functions() []FuncSchema {
	// 共享的字段定义（有枚举约束）
	category1Field := func() map[string]interface{} {
		enums := make([]interface{}, len(model.Category1List))
		for i, v := range model.Category1List {
			enums[i] = v
		}
		return map[string]interface{}{"type": "string", "enum": enums, "description": "一级分类，尽量从列表中选，如果实在选不出来，可以询问用户后自定义输入"}
	}
	category2Field := func() map[string]interface{} {
		enums := make([]interface{}, len(model.Category2List))
		for i, v := range model.Category2List {
			enums[i] = v
		}
		return map[string]interface{}{"type": "string", "enum": enums, "description": "二级分类，尽量从列表中选，如果实在选不出来，可以询问用户后自定义输入"}
	}
	consumeTypeField := func() map[string]interface{} {
		return map[string]interface{}{"type": "string", "enum": []interface{}{"长期", "一次性", "周期"}, "description": "消费类型，可以根据账单的持续性选择，长期表示会持续很久的（比如房租），一次性表示只发生过一次的（比如买个东西），周期表示会定期发生的（比如每个月交水电费）"}
	}
	payTypeField := func() map[string]interface{} {
		return map[string]interface{}{"type": "string", "enum": []interface{}{"现金", "公积金"}, "description": "支付方式，默认现金"}
	}

	return []FuncSchema{
		{
			Name:        "create_bill",
			Display:     "记账",
			Description: "新增一笔账单",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"item":         map[string]interface{}{"type": "string", "description": "项目名称"},
					"amount":       map[string]interface{}{"type": "number", "description": "金额"},
					"category1":    category1Field(),
					"category2":    category2Field(),
					"consume_type": consumeTypeField(),
					"date":         map[string]interface{}{"type": "string", "description": "日期，格式必须为 YYYY-MM-DD（如 2026-05-28），默认今天"},
					"pay_type":     payTypeField(),
					"owner":        map[string]interface{}{"type": "string", "description": "归属人"},
					"remark":       map[string]interface{}{"type": "string", "description": "备注"},
				},
				"required": []interface{}{"item", "amount", "category1", "category2", "consume_type", "owner"},
			},
		},
		{
			Name:        "update_bill",
			Display:     "修改账单",
			Description: "修改已有账单，id 必填",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id":           map[string]interface{}{"type": "string", "description": "账单ID (必填)"},
					"item":         map[string]interface{}{"type": "string", "description": "项目名称"},
					"amount":       map[string]interface{}{"type": "number", "description": "金额"},
					"category1":    category1Field(),
					"category2":    category2Field(),
					"consume_type": consumeTypeField(),
					"date":         map[string]interface{}{"type": "string", "description": "日期，格式必须为 YYYY-MM-DD（如 2026-05-28）"},
					"pay_type":     payTypeField(),
					"owner":        map[string]interface{}{"type": "string", "description": "归属人"},
					"remark":       map[string]interface{}{"type": "string", "description": "备注"},
				},
				"required": []interface{}{"id"},
			},
		},
		{
			Name:        "batch_update_bills",
			Display:     "批量修改账单",
			Description: "根据筛选条件批量修改账单的归属人、分类、消费/支付类型或备注。筛选条件与 query_bills 相同（需至少指定一个筛选条件，防止误改全量）。最多更新 500 条",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"start_date":       map[string]interface{}{"type": "string", "description": "筛选-开始日期，格式 YYYY-MM-DD"},
					"end_date":         map[string]interface{}{"type": "string", "description": "筛选-结束日期，格式 YYYY-MM-DD"},
					"category":         map[string]interface{}{"type": "string", "description": "筛选-按一级分类"},
					"category2":        map[string]interface{}{"type": "string", "description": "筛选-按二级分类"},
					"keyword":          map[string]interface{}{"type": "string", "description": "筛选-按项目名称或备注模糊搜索"},
					"owner":            map[string]interface{}{"type": "string", "description": "筛选-按归属人"},
					"owner_is_empty":   map[string]interface{}{"type": "boolean", "description": "筛选-归属人为空字符串的账单。设为 true 时忽略 owner 参数"},
					"amount_min":       map[string]interface{}{"type": "number", "description": "筛选-金额下限（含）"},
					"amount_max":       map[string]interface{}{"type": "number", "description": "筛选-金额上限（含）"},
					"consume_type":     map[string]interface{}{"type": "string", "enum": []interface{}{"长期", "一次性", "周期"}, "description": "筛选-按消费类型"},
					"pay_type":         map[string]interface{}{"type": "string", "enum": []interface{}{"现金", "公积金"}, "description": "筛选-按支付方式"},
					"set_owner":        map[string]interface{}{"type": "string", "description": "修改-归属人，设为指定值"},
					"set_category1":    category1Field(),
					"set_category2":    category2Field(),
					"set_consume_type": consumeTypeField(),
					"set_pay_type":     payTypeField(),
					"set_remark":       map[string]interface{}{"type": "string", "description": "修改-备注，设为指定值"},
				},
				"required": []interface{}{},
			},
		},
		{
			Name:        "cancel_bill",
			Display:     "删除账单",
			Description: "删除一笔账单（软删除），id 必填",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "账单ID (必填)"},
				},
				"required": []interface{}{"id"},
			},
		},
		{
			Name:        "query_bills",
			Display:     "查询账单",
			Description: "查询账单列表，支持按时间范围、分类、归属人、金额范围、消费/支付类型和关键词筛选，默认返回 50 条，最多 200 条",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"start_date":     map[string]interface{}{"type": "string", "description": "开始日期，格式 YYYY-MM-DD，例如 2026-01-01"},
					"end_date":       map[string]interface{}{"type": "string", "description": "结束日期，格式 YYYY-MM-DD，例如 2026-12-31"},
					"category":       map[string]interface{}{"type": "string", "description": "按一级分类筛选，可选"},
					"category2":      map[string]interface{}{"type": "string", "description": "按二级分类筛选，可选"},
					"keyword":        map[string]interface{}{"type": "string", "description": "按项目名称或备注模糊搜索，可选"},
					"owner":          map[string]interface{}{"type": "string", "description": "按归属人筛选，可选"},
					"owner_is_empty": map[string]interface{}{"type": "boolean", "description": "筛选归属人为空字符串的账单，可选。设为 true 时忽略 owner 参数"},
					"amount_min":     map[string]interface{}{"type": "number", "description": "金额下限（含），可选"},
					"amount_max":     map[string]interface{}{"type": "number", "description": "金额上限（含），可选"},
					"consume_type":   map[string]interface{}{"type": "string", "enum": []interface{}{"长期", "一次性", "周期"}, "description": "按消费类型筛选，可选"},
					"pay_type":       map[string]interface{}{"type": "string", "enum": []interface{}{"现金", "公积金"}, "description": "按支付方式筛选，可选"},
					"sort_by":        map[string]interface{}{"type": "string", "enum": []interface{}{"date", "amount"}, "description": "排序字段，可选 date 或 amount，默认 date"},
					"sort_order":     map[string]interface{}{"type": "string", "enum": []interface{}{"asc", "desc"}, "description": "排序方向，asc 升序或 desc 降序，默认 desc"},
					"limit":          map[string]interface{}{"type": "integer", "description": "返回条数，默认50，最大200"},
				},
			},
		},
		{
			Name:        "get_bill_by_id",
			Display:     "账单详情",
			Description: "根据 ID 查询单条账单详情",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "账单ID（必填）"},
				},
				"required": []interface{}{"id"},
			},
		},
		{
			Name:        "get_monthly_stats",
			Display:     "月度统计",
			Description: "按月汇总账单金额和数量，用于月度分析和对比。可筛选一级/二级分类和归属人",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"year":      map[string]interface{}{"type": "integer", "description": "年份，如2026。不传默认当前年"},
					"category":  map[string]interface{}{"type": "string", "description": "按一级分类筛选，可选"},
					"category2": map[string]interface{}{"type": "string", "description": "按二级分类筛选，可选"},
					"owner":     map[string]interface{}{"type": "string", "description": "按归属人筛选，可选"},
				},
			},
		},
		{
			Name:        "get_category_stats",
			Display:     "分类统计",
			Description: "按一级分类汇总账单金额，用于消费结构分析。可筛选日期范围和归属人",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"start_date": map[string]interface{}{"type": "string", "description": "开始日期，格式 YYYY-MM-DD，例如 2026-01-01"},
					"end_date":   map[string]interface{}{"type": "string", "description": "结束日期，格式 YYYY-MM-DD，例如 2026-12-31"},
					"owner":      map[string]interface{}{"type": "string", "description": "按归属人筛选，可选"},
				},
			},
		},
		{
			Name:        "get_category_options",
			Display:     "分类选项",
			Description: "获取当前用户账单中使用过的一级/二级分类列表及映射关系",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			Name:        "get_owner_options",
			Display:     "归属人选项",
			Description: "获取当前用户所有账单的归属人列表（去重），用于了解有哪些归属人可供筛选",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			Name:        "push_card",
			Display:     "推送卡片",
			Description: pushCardDesc,
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{"type": "string", "description": "账单 ID（先用 query_bills / get_bill_by_id 查到）"},
				},
				"required": []string{"id"},
			},
		},
	}
}

// --- Execute ---

// ReadOnlyFuncs — 查询/统计/选项类只读，增删改为写（plan 模式拦截）
func (t *BookkeepingTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{
		"query_bills":          true,
		"get_bill_by_id":       true,
		"get_monthly_stats":    true,
		"get_category_stats":   true,
		"get_category_options": true,
		"get_owner_options":    true,
		"push_card":            true,
	}
}

func (t *BookkeepingTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "create_bill":
		return t.createBill(ec, args)
	case "update_bill":
		return t.updateBill(ec, args)
	case "batch_update_bills":
		return t.batchUpdateBills(ec, args)
	case "cancel_bill":
		return t.deleteBill(ec, args)
	case "query_bills":
		return t.queryBills(ec, args)
	case "get_bill_by_id":
		return t.getBillByID(ec, args)
	case "get_monthly_stats":
		return t.getMonthlyStats(ec, args)
	case "get_category_stats":
		return t.getCategoryStats(ec, args)
	case "get_category_options":
		return t.getCategoryOptions(ec, args)
	case "get_owner_options":
		return t.getOwnerOptions(ec, args)
	case "push_card":
		return t.pushBillCard(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("bookkeeping: unknown function %s", funcName)}
	}
}
