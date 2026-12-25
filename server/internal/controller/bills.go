package controller

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// maxBillsImportBodyBytes — CSV 导入请求体上限（约 4 万行），防止无界读内存。
const maxBillsImportBodyBytes = 4 << 20

// BillHandler — 账单 REST API
type BillHandler struct {
	billRepo *service.BillRepo
}

// NewBillHandler 创建 BillHandler
func NewBillHandler(billRepo *service.BillRepo) *BillHandler {
	return &BillHandler{billRepo: billRepo}
}

// billFilterFromQuery 从 query 解析账单筛选条件（列表/导出/统计共用）
func billFilterFromQuery(c *gin.Context) service.BillFilter {
	return service.BillFilter{
		StartDate:     c.Query("start_date"),
		EndDate:       c.Query("end_date"),
		Category1List: c.QueryArray("category"),
		Keyword:       c.Query("keyword"),
		Owner:         c.Query("owner"),
	}
}

// ListBills GET /api/bills?limit=50&offset=0
func (h *BillHandler) ListBills(c *gin.Context) {
	userID := c.GetString("user_id")
	limit := parseListLimit(c, 50)
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))

	bills, total, err := h.billRepo.ListFiltered(c.Request.Context(), userID, billFilterFromQuery(c), limit, offset)
	if err != nil {
		logging.L().Error("[bills] List", zap.Error(err))
		view.JSONError(c, 500, "query bills failed")
		return
	}
	view.JSONOK(c, gin.H{"bills": bills, "total": total})
}

// StatsBills GET /api/bills/stats — 按当前筛选对全部匹配记录聚合金额
func (h *BillHandler) StatsBills(c *gin.Context) {
	userID := c.GetString("user_id")

	count, sum, err := h.billRepo.Stats(c.Request.Context(), userID, billFilterFromQuery(c))
	if err != nil {
		logging.L().Error("[bills] Stats", zap.Error(err))
		view.JSONError(c, 500, "query bill stats failed")
		return
	}
	view.JSONOK(c, gin.H{"count": count, "sum": sum})
}

// OwnersBills GET /api/bills/owners — 当前用户全部归属人（去重，用户隔离）
func (h *BillHandler) OwnersBills(c *gin.Context) {
	userID := c.GetString("user_id")

	owners, err := h.billRepo.DistinctOwners(c.Request.Context(), userID)
	if err != nil {
		logging.L().Error("[bills] DistinctOwners", zap.Error(err))
		view.JSONError(c, 500, "query bill owners failed")
		return
	}
	view.JSONOK(c, gin.H{"owners": owners})
}

// CategoriesBills GET /api/bills/categories — 当前用户实际用到的全部分类（去重，用户隔离）
func (h *BillHandler) CategoriesBills(c *gin.Context) {
	userID := c.GetString("user_id")

	cats, err := h.billRepo.CategoryOptions(c.Request.Context(), userID)
	if err != nil {
		logging.L().Error("[bills] CategoryOptions", zap.Error(err))
		view.JSONError(c, 500, "query bill categories failed")
		return
	}
	sort.Strings(cats.Category1List)
	view.JSONOK(c, gin.H{"category1_list": cats.Category1List})
}

// ImportBills POST /api/bills/import
func (h *BillHandler) ImportBills(c *gin.Context) {
	userID := c.GetString("user_id")

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBillsImportBodyBytes)
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logging.L().Error("[bills] Import read body", zap.Error(err))
		view.JSONError(c, 400, "read body failed or too large")
		return
	}

	skipped := 0
	var errs []string
	var valid []*model.Bill

	scanner := bufio.NewScanner(strings.NewReader(string(body)))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		// 跳过标题行
		if lineNum == 1 && strings.Contains(line, "项目") {
			continue
		}

		fields := strings.Split(line, ",")
		if len(fields) < 8 {
			skipped++
			errs = append(errs, fmt.Sprintf("第%d行: 字段不足 (需要至少8列，实际%d列)", lineNum, len(fields)))
			continue
		}

		amount, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
		if err != nil || amount == 0 {
			skipped++
			errs = append(errs, fmt.Sprintf("第%d行: 金额解析失败 '%s'", lineNum, fields[1]))
			continue
		}

		item := strings.TrimSpace(fields[0])
		category1 := strings.TrimSpace(fields[2])
		category2 := strings.TrimSpace(fields[3])
		consumeType := strings.TrimSpace(fields[4])
		date := strings.TrimSpace(fields[5])
		date = strings.ReplaceAll(date, "/", "-") // 2026/01/10 → 2026-01-10
		payType := strings.TrimSpace(fields[6])
		owner := strings.TrimSpace(fields[7])
		remark := ""
		if len(fields) > 8 {
			remark = strings.TrimSpace(fields[8])
		}

		// 校验枚举值
		if !contains(model.Category1List, category1) {
			skipped++
			errs = append(errs, fmt.Sprintf("第%d行: 无效一级分类 '%s'", lineNum, category1))
			continue
		}
		if !contains(model.Category2List, category2) {
			skipped++
			errs = append(errs, fmt.Sprintf("第%d行: 无效二级分类 '%s'", lineNum, category2))
			continue
		}

		valid = append(valid, &model.Bill{
			ID:          uuid.New().String(),
			UserID:      userID,
			Item:        item,
			Amount:      amount,
			Category1:   category1,
			Category2:   category2,
			ConsumeType: consumeType,
			Date:        date,
			PayType:     payType,
			Owner:       owner,
			Remark:      remark,
			Status:      model.BillStatusNormal,
		})
	}
	if err := scanner.Err(); err != nil {
		logging.L().Error("[bills] Import scan", zap.Error(err))
		view.JSONError(c, 400, "read csv failed")
		return
	}

	// 校验通过的行一次性批量插入：不再逐行访问数据库。
	if err := h.billRepo.CreateBatch(c.Request.Context(), valid); err != nil {
		logging.L().Error(fmt.Sprintf("[bills] Import batch create user=%s rows=%d", userID, len(valid)), zap.Error(err))
		view.JSONError(c, 500, "import bills failed")
		return
	}

	view.JSONOK(c, gin.H{
		"imported": len(valid),
		"skipped":  skipped,
		"total":    len(valid) + skipped,
		"errors":   errs,
	})
}

// ExportBills GET /api/bills/export
func (h *BillHandler) ExportBills(c *gin.Context) {
	userID := c.GetString("user_id")

	f := billFilterFromQuery(c)

	// 默认最近7天
	if f.StartDate == "" && f.EndDate == "" {
		f.EndDate = time.Now().In(config.BJ).Format("2006-01-02")
		f.StartDate = time.Now().In(config.BJ).AddDate(0, 0, -7).Format("2006-01-02")
	}

	bills, _, err := h.billRepo.ListFiltered(c.Request.Context(), userID, f, 10000, 0)
	if err != nil {
		logging.L().Error("[bills] Export", zap.Error(err))
		view.JSONError(c, 500, "query bills failed")
		return
	}

	var sb strings.Builder
	sb.WriteString("项目,实际消费,一级分类,二级分类,消费类别,日期,消费类型,人员,备注\n")
	// 按日期正序排列（旧→新）
	for i := len(bills) - 1; i >= 0; i-- {
		b := bills[i]
		sb.WriteString(fmt.Sprintf("%s,%.2f,%s,%s,%s,%s,%s,%s,%s\n",
			b.Item, b.Amount, b.Category1, b.Category2,
			b.ConsumeType, strings.ReplaceAll(b.Date, "-", "/"), b.PayType, b.Owner, b.Remark))
	}

	filename := fmt.Sprintf("xhan-helper-bills-%s.csv", time.Now().In(config.BJ).Format("2006-01-02"))
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename="+filename)
	c.String(200, sb.String())
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}
