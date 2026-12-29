package controller

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// PersonHandler — 人物卡只读 API（/api/persons）。
//
// 人物卡的写入口全部在聊天里的 record_person 工具；这里只给客户端看的列表和详情。
type PersonHandler struct {
	personRepo *service.PersonRepo
	factRepo   *service.PersonFactRepo
}

func NewPersonHandler(personRepo *service.PersonRepo, factRepo *service.PersonFactRepo) *PersonHandler {
	return &PersonHandler{personRepo: personRepo, factRepo: factRepo}
}

type personListItem struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Aliases         []string   `json:"aliases"`
	Circle          string     `json:"circle"`
	Relation        string     `json:"relation"`
	IsCore          bool       `json:"is_core"`
	Summary         string     `json:"summary"`
	FactCount       int64      `json:"fact_count"`
	LastMentionedAt *time.Time `json:"last_mentioned_at,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type personFactItem struct {
	ID         string    `json:"id"`
	Quote      string    `json:"quote"`
	Topic      string    `json:"topic"`
	SaidAt     time.Time `json:"said_at"`
	SourceType string    `json:"source_type"`
	EventID    *string   `json:"event_id,omitempty"`
}

// ListPersons GET /api/persons?limit=50&offset=0
func (h *PersonHandler) ListPersons(c *gin.Context) {
	userID := c.GetString("user_id")
	limit := parseListLimit(c, 50)
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil {
		// 非法 offset 按第一页处理（与合法负值一致）。
		offset = 0
	}
	if offset < 0 {
		offset = 0
	}
	ctx := c.Request.Context()

	people, err := h.personRepo.ListActiveForPanel(ctx, userID, limit, offset)
	if err != nil {
		logging.L().Error("[person] ListActiveForPanel", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}
	total, err := h.personRepo.CountActive(ctx, userID)
	if err != nil {
		logging.L().Error("[person] CountActive", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}

	ids := make([]string, 0, len(people))
	for i := range people {
		ids = append(ids, people[i].ID)
	}
	counts, err := h.factRepo.CountAllByPersonIDs(ctx, userID, ids)
	if err != nil {
		logging.L().Error("[person] CountAllByPersonIDs", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}

	items := make([]personListItem, 0, len(people))
	for i := range people {
		p := &people[i]
		items = append(items, personListItem{
			ID: p.ID, Name: p.Name, Aliases: personAliases(p),
			Circle: p.Circle, Relation: p.Relation, IsCore: p.IsCore, Summary: p.Summary,
			FactCount: counts[p.ID], LastMentionedAt: p.LastMentionedAt, UpdatedAt: p.UpdatedAt,
		})
	}
	view.JSONOK(c, gin.H{"items": items, "total": total})
}

// GetPerson GET /api/persons/:id?facts_limit=50&facts_offset=0
func (h *PersonHandler) GetPerson(c *gin.Context) {
	userID := c.GetString("user_id")
	id := c.Param("id")
	ctx := c.Request.Context()

	p, err := h.personRepo.FindActiveByID(ctx, userID, id)
	if err != nil {
		logging.L().Error("[person] FindActiveByID", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}
	if p == nil {
		view.JSONError(c, 404, "人物不存在")
		return
	}

	factsLimit, factsOffset := parsePersonFactsPaging(c)
	facts, err := h.factRepo.ListActiveByPerson(ctx, userID, p.ID, factsLimit, factsOffset)
	if err != nil {
		logging.L().Error("[person] ListActiveByPerson", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}
	factTotal, err := h.factRepo.CountActive(ctx, userID, p.ID)
	if err != nil {
		logging.L().Error("[person] CountActive facts", zap.Error(err))
		view.JSONError(c, 500, "查询人物失败")
		return
	}

	items := make([]personFactItem, 0, len(facts))
	for i := range facts {
		f := &facts[i]
		items = append(items, personFactItem{
			ID: f.ID, Quote: f.Quote, Topic: f.Topic, SaidAt: f.SaidAt,
			SourceType: f.SourceType, EventID: f.EventID,
		})
	}
	view.JSONOK(c, gin.H{
		"id": p.ID, "name": p.Name, "aliases": personAliases(p),
		"circle": p.Circle, "relation": p.Relation, "is_core": p.IsCore, "summary": p.Summary,
		"fact_total": factTotal, "facts": items,
		"last_mentioned_at": p.LastMentionedAt, "updated_at": p.UpdatedAt,
	})
}

// parsePersonFactsPaging 解析详情 facts 分页（facts_limit 独立于列表的 limit，上限钳到 listLimitMax）。
func parsePersonFactsPaging(c *gin.Context) (limit, offset int) {
	limit = 50
	if raw := c.Query("facts_limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = clampListLimit(n)
		}
	}
	offset, err := strconv.Atoi(c.DefaultQuery("facts_offset", "0"))
	if err != nil || offset < 0 {
		offset = 0
	}
	return limit, offset
}

// personAliases 解码 aliases；空串/脏 JSON 归一为空数组（JSON []，避免客户端 [String] 解码失败）。
func personAliases(p *model.Person) []string {
	aliases, err := service.DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[person] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
		return []string{}
	}
	if aliases == nil {
		return []string{}
	}
	return aliases
}
