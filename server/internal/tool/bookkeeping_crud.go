package tool

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// --- 参数类型 ---

type billArgs struct {
	ID          string  `json:"id,omitempty"`
	Item        string  `json:"item,omitempty"`
	Amount      float64 `json:"amount,omitempty"`
	Category1   string  `json:"category1,omitempty"`
	Category2   string  `json:"category2,omitempty"`
	ConsumeType string  `json:"consume_type,omitempty"`
	Date        string  `json:"date,omitempty"`
	PayType     string  `json:"pay_type,omitempty"`
	Owner       string  `json:"owner,omitempty"`
	Remark      string  `json:"remark,omitempty"`
}

func (t *BookkeepingTool) createBill(ec *ExecuteContext, args json.RawMessage) *Result {
	var a billArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.Item == "" || a.Amount == 0 || a.Owner == "" {
		return &Result{Success: false, Error: "item, amount, and owner are required"}
	}
	if a.Date == "" {
		a.Date = time.Now().In(config.BJ).Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", a.Date); err != nil {
		return &Result{Success: false, Error: "日期格式错误，请使用 YYYY-MM-DD 格式，例如 2026-05-28"}
	}
	if a.PayType == "" {
		a.PayType = "现金"
	}

	bill := &model.Bill{
		ID:          uuid.New().String(),
		UserID:      ec.UserID,
		Item:        a.Item,
		Amount:      a.Amount,
		Category1:   a.Category1,
		Category2:   a.Category2,
		ConsumeType: a.ConsumeType,
		Date:        a.Date,
		PayType:     a.PayType,
		Owner:       a.Owner,
		Remark:      a.Remark,
		Status:      model.BillStatusNormal,
	}
	if err := t.billRepo.Create(ec.Ctx, bill); err != nil {
		return &Result{Success: false, Error: "create bill failed: " + err.Error()}
	}

	data, _ := json.Marshal(bill)
	return &Result{Success: true, Data: data}
}

func (t *BookkeepingTool) updateBill(ec *ExecuteContext, args json.RawMessage) *Result {
	var a billArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.ID == "" {
		return &Result{Success: false, Error: "id is required for update"}
	}

	existing, err := t.billRepo.FindByID(ec.Ctx, a.ID)
	if err != nil || existing == nil {
		return &Result{Success: false, Error: "bill not found: " + a.ID}
	}
	if existing.UserID != ec.UserID {
		return &Result{Success: false, Error: "access denied"}
	}

	// 只更新传入的非零值字段：组 map 按列更新，避免整条写回覆盖并发改动的其他字段。
	updates := map[string]interface{}{}
	if a.Item != "" {
		existing.Item = a.Item
		updates["item"] = a.Item
	}
	if a.Amount != 0 {
		existing.Amount = a.Amount
		updates["amount"] = a.Amount
	}
	if a.Category1 != "" {
		existing.Category1 = a.Category1
		updates["category1"] = a.Category1
	}
	if a.Category2 != "" {
		existing.Category2 = a.Category2
		updates["category2"] = a.Category2
	}
	if a.ConsumeType != "" {
		existing.ConsumeType = a.ConsumeType
		updates["consume_type"] = a.ConsumeType
	}
	if a.Date != "" {
		if _, err := time.Parse("2006-01-02", a.Date); err != nil {
			return &Result{Success: false, Error: "日期格式错误，请使用 YYYY-MM-DD 格式，例如 2026-05-28"}
		}
		existing.Date = a.Date
		updates["date"] = a.Date
	}
	if a.PayType != "" {
		existing.PayType = a.PayType
		updates["pay_type"] = a.PayType
	}
	if a.Owner != "" {
		existing.Owner = a.Owner
		updates["owner"] = a.Owner
	}
	if a.Remark != "" {
		existing.Remark = a.Remark
		updates["remark"] = a.Remark
	}

	if err := t.billRepo.UpdateFields(ec.Ctx, a.ID, ec.UserID, updates); err != nil {
		return &Result{Success: false, Error: "update bill failed: " + err.Error()}
	}

	data, _ := json.Marshal(existing)
	return &Result{Success: true, Data: data}
}

type batchUpdateBillsArgs struct {
	StartDate      string  `json:"start_date,omitempty"`
	EndDate        string  `json:"end_date,omitempty"`
	Category       string  `json:"category,omitempty"`
	Category2      string  `json:"category2,omitempty"`
	Keyword        string  `json:"keyword,omitempty"`
	Owner          string  `json:"owner,omitempty"`
	OwnerIsEmpty   bool    `json:"owner_is_empty,omitempty"`
	AmountMin      float64 `json:"amount_min,omitempty"`
	AmountMax      float64 `json:"amount_max,omitempty"`
	ConsumeType    string  `json:"consume_type,omitempty"`
	PayType        string  `json:"pay_type,omitempty"`
	SetOwner       string  `json:"set_owner,omitempty"`
	SetCategory1   string  `json:"set_category1,omitempty"`
	SetCategory2   string  `json:"set_category2,omitempty"`
	SetConsumeType string  `json:"set_consume_type,omitempty"`
	SetPayType     string  `json:"set_pay_type,omitempty"`
	SetRemark      string  `json:"set_remark,omitempty"`
}

func (t *BookkeepingTool) batchUpdateBills(ec *ExecuteContext, args json.RawMessage) *Result {
	var a batchUpdateBillsArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}

	fields := service.BatchUpdateFields{
		Owner:       a.SetOwner,
		Category1:   a.SetCategory1,
		Category2:   a.SetCategory2,
		ConsumeType: a.SetConsumeType,
		PayType:     a.SetPayType,
		Remark:      a.SetRemark,
	}
	if fields == (service.BatchUpdateFields{}) {
		return &Result{Success: false, Error: "至少需要指定一个要修改的字段（set_owner/set_category1/set_category2/set_consume_type/set_pay_type/set_remark）"}
	}

	f := service.BillFilter{
		StartDate:   a.StartDate,
		EndDate:     a.EndDate,
		Category1:   a.Category,
		Category2:   a.Category2,
		Keyword:     a.Keyword,
		Owner:       a.Owner,
		OwnerEmpty:  a.OwnerIsEmpty,
		AmountMin:   a.AmountMin,
		AmountMax:   a.AmountMax,
		ConsumeType: a.ConsumeType,
		PayType:     a.PayType,
	}

	affected, err := t.billRepo.BatchUpdate(ec.Ctx, ec.UserID, f, fields)
	if err != nil {
		return &Result{Success: false, Error: "batch update failed: " + err.Error()}
	}

	data, _ := json.Marshal(map[string]interface{}{"updated": affected})
	return &Result{Success: true, Data: data}
}

func (t *BookkeepingTool) deleteBill(ec *ExecuteContext, args json.RawMessage) *Result {
	var a billArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.ID == "" {
		return &Result{Success: false, Error: "id is required for delete"}
	}

	existing, err := t.billRepo.FindByID(ec.Ctx, a.ID)
	if err != nil || existing == nil {
		return &Result{Success: false, Error: "bill not found: " + a.ID}
	}
	if existing.UserID != ec.UserID {
		return &Result{Success: false, Error: "access denied"}
	}

	if err := t.billRepo.SoftDelete(ec.Ctx, a.ID); err != nil {
		return &Result{Success: false, Error: "delete bill failed: " + err.Error()}
	}

	data, _ := json.Marshal(map[string]string{"deleted_id": a.ID})
	return &Result{Success: true, Data: data}
}
