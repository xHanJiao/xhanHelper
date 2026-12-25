package tool

import (
	"encoding/json"
	"fmt"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
)

type statsArgs struct {
	Year      int    `json:"year,omitempty"`
	Category  string `json:"category,omitempty"`
	Category2 string `json:"category2,omitempty"`
	Owner     string `json:"owner,omitempty"`
}

func (t *BookkeepingTool) getMonthlyStats(ec *ExecuteContext, args json.RawMessage) *Result {
	var a statsArgs
	if err := json.Unmarshal(args, &a); err != nil {
		logging.L().Error("[bookkeeping] parse args", zap.Error(err))
	}
	if a.Year == 0 {
		a.Year = time.Now().In(config.BJ).Year()
	}

	startDate := fmt.Sprintf("%d-01-01", a.Year)
	endDate := fmt.Sprintf("%d-12-31", a.Year)

	rows, err := t.billRepo.MonthlyStats(ec.Ctx, ec.UserID, startDate, endDate, a.Category, a.Category2, a.Owner)
	if err != nil {
		return &Result{Success: false, Error: "monthly stats failed: " + err.Error()}
	}

	result := make(map[string]map[string]interface{})
	for _, r := range rows {
		result[r.Month] = map[string]interface{}{
			"amount": r.Amount,
			"count":  r.Count,
		}
	}

	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}

func (t *BookkeepingTool) getCategoryOptions(ec *ExecuteContext, args json.RawMessage) *Result {
	opts, err := t.billRepo.CategoryOptions(ec.Ctx, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "query category options failed: " + err.Error()}
	}
	data, _ := json.Marshal(opts)
	return &Result{Success: true, Data: data}
}

func (t *BookkeepingTool) getOwnerOptions(ec *ExecuteContext, args json.RawMessage) *Result {
	owners, err := t.billRepo.DistinctOwners(ec.Ctx, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "query owner options failed: " + err.Error()}
	}
	data, _ := json.Marshal(map[string]interface{}{"owners": owners})
	return &Result{Success: true, Data: data}
}

type dateRangeArgs struct {
	StartDate string `json:"start_date,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
	Owner     string `json:"owner,omitempty"`
}

func (t *BookkeepingTool) getCategoryStats(ec *ExecuteContext, args json.RawMessage) *Result {
	var a dateRangeArgs
	if err := json.Unmarshal(args, &a); err != nil {
		logging.L().Error("[bookkeeping] parse args", zap.Error(err))
	}

	rows, err := t.billRepo.CategoryStats(ec.Ctx, ec.UserID, a.StartDate, a.EndDate, a.Owner)
	if err != nil {
		return &Result{Success: false, Error: "category stats failed: " + err.Error()}
	}

	result := make(map[string]map[string]interface{})
	var totalAmount float64
	var totalCount int64
	for _, r := range rows {
		result[r.Category1] = map[string]interface{}{
			"amount": r.Amount,
			"count":  r.Count,
		}
		totalAmount += r.Amount
		totalCount += r.Count
	}
	result["_total"] = map[string]interface{}{
		"amount": totalAmount,
		"count":  totalCount,
	}

	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}
