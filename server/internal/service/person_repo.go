package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// PersonRepo — 人物卡数据访问（所有查询强制 user_id 作用域）。
type PersonRepo struct {
	db *gorm.DB
}

func NewPersonRepo(db *gorm.DB) *PersonRepo { return &PersonRepo{db: db} }

// DB 暴露底层连接（构建工具/事务编排用）。
func (r *PersonRepo) DB() *gorm.DB { return r.db }

func (r *PersonRepo) Create(ctx context.Context, p *model.Person) error {
	return r.db.WithContext(ctx).Create(p).Error
}

func (r *PersonRepo) CreateTx(tx *gorm.DB, p *model.Person) error {
	return tx.Create(p).Error
}

// UpdateFields 按 map 更新人物卡（显式字段，允许零值；自动刷 updated_at）。
func (r *PersonRepo) UpdateFields(ctx context.Context, userID, personID string, fields map[string]any) (int64, error) {
	fields["updated_at"] = time.Now()
	res := r.db.WithContext(ctx).Model(&model.Person{}).
		Where("user_id = ? AND id = ?", userID, personID).Updates(fields)
	return res.RowsAffected, res.Error
}

// FindByID 查人物卡（任意状态）。
func (r *PersonRepo) FindByID(ctx context.Context, userID, id string) (*model.Person, error) {
	if userID == "" || id == "" {
		return nil, nil
	}
	var p model.Person
	err := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, id).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find person: %w", err)
	}
	return &p, nil
}

// FindActiveByID 查 active 人物卡（forgotten/merged 视为不存在）。
func (r *PersonRepo) FindActiveByID(ctx context.Context, userID, id string) (*model.Person, error) {
	if userID == "" || id == "" {
		return nil, nil
	}
	var p model.Person
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND id = ? AND status = ?", userID, id, model.PersonStatusActive).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find active person: %w", err)
	}
	return &p, nil
}

// ListActive 分页列出用户 active 人物卡（按 id 升序；limit<=0 默认 500）。
func (r *PersonRepo) ListActive(ctx context.Context, userID string, limit, offset int) ([]model.Person, error) {
	if limit <= 0 {
		limit = 500
	}
	var out []model.Person
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND status = ?", userID, model.PersonStatusActive).
		Order("id ASC").Limit(limit).Offset(offset).Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list active people: %w", err)
	}
	return out, nil
}

// ListActiveForPanel 人物面板列表：active 卡按核心优先、最近提及/更新倒序。
func (r *PersonRepo) ListActiveForPanel(ctx context.Context, userID string, limit, offset int) ([]model.Person, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []model.Person
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND status = ?", userID, model.PersonStatusActive).
		Order("is_core DESC, COALESCE(last_mentioned_at, updated_at) DESC, id DESC").
		Limit(limit).Offset(offset).Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list active people for panel: %w", err)
	}
	return out, nil
}

// CountActive 用户 active 人物卡数。
func (r *PersonRepo) CountActive(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.Person{}).
		Where("user_id = ? AND status = ?", userID, model.PersonStatusActive).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("count active people: %w", err)
	}
	return n, nil
}

// ListAllActive 分页遍历用户全部 active 卡（查重/冲突/搜索等需要完整集合的路径，避免 500 条静默截断）。
func (r *PersonRepo) ListAllActive(ctx context.Context, userID string) ([]model.Person, error) {
	const pageSize = 500
	var out []model.Person
	for offset := 0; ; offset += pageSize {
		page, err := r.ListActive(ctx, userID, pageSize, offset)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < pageSize {
			return out, nil
		}
	}
}

// ListActivePersonIDs 返回用户 active 人物 id 集合（快照过滤用）。
func (r *PersonRepo) ListActivePersonIDs(ctx context.Context, userID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&model.Person{}).
		Where("user_id = ? AND status = ?", userID, model.PersonStatusActive).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list active person ids: %w", err)
	}
	return ids, nil
}

// ListCoreActive 核心关系（is_core=1 AND active），按最近提及/更新排序取前 limit。
func (r *PersonRepo) ListCoreActive(ctx context.Context, userID string, limit int) ([]model.Person, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []model.Person
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND status = ? AND is_core = ?", userID, model.PersonStatusActive, true).
		Order("COALESCE(last_mentioned_at, updated_at) DESC").Order("id DESC").
		Limit(limit).Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list core active people: %w", err)
	}
	return out, nil
}

// SearchActive 在当前用户 active 卡里按规范化主名/别名/关系子串匹配（内存过滤，卡量小）。
func (r *PersonRepo) SearchActive(ctx context.Context, userID, keyword string, limit int) ([]model.Person, error) {
	if limit <= 0 {
		limit = 20
	}
	all, err := r.ListAllActive(ctx, userID)
	if err != nil {
		return nil, err
	}
	kw := NormalizePersonText(keyword)
	if kw == "" {
		return nil, nil
	}
	out := make([]model.Person, 0, min(limit, len(all)))
	for i := range all {
		p := all[i]
		if personMatchesKeyword(&p, kw) {
			out = append(out, p)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func personMatchesKeyword(p *model.Person, normalizedKeyword string) bool {
	if strings.Contains(NormalizePersonText(p.Name), normalizedKeyword) {
		return true
	}
	if strings.Contains(NormalizePersonText(p.Relation), normalizedKeyword) {
		return true
	}
	aliases, err := DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[person_repo] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
	}
	for _, a := range aliases {
		if strings.Contains(NormalizePersonText(a), normalizedKeyword) {
			return true
		}
	}
	return false
}

// FindActiveByNameOrAlias 找规范化主名/别名完全相等的 active 卡（写入口查重用）。
func (r *PersonRepo) FindActiveByNameOrAlias(ctx context.Context, userID, token string) ([]model.Person, error) {
	all, err := r.ListAllActive(ctx, userID)
	if err != nil {
		return nil, err
	}
	nrm := NormalizePersonText(token)
	if nrm == "" {
		return nil, nil
	}
	var out []model.Person
	for i := range all {
		if PersonHasNameOrAlias(&all[i], nrm) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// PersonHasNameOrAlias 判断卡主名或别名（规范化后）等于 nrm。
func PersonHasNameOrAlias(p *model.Person, nrm string) bool {
	if NormalizePersonText(p.Name) == nrm {
		return true
	}
	aliases, err := DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[person_repo] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
	}
	for _, a := range aliases {
		if NormalizePersonText(a) == nrm {
			return true
		}
	}
	return false
}

// UpdateLastMentioned 写入路径刷新 last_mentioned_at（不在注入热路径调）。
func (r *PersonRepo) UpdateLastMentioned(ctx context.Context, userID, personID string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&model.Person{}).
		Where("user_id = ? AND id = ?", userID, personID).
		UpdateColumn("last_mentioned_at", at.UTC()).Error
}

// SetStatus 改人物卡状态（merged/forgotten）。
func (r *PersonRepo) SetStatus(ctx context.Context, userID, personID, status string, mergedInto *string) error {
	fields := map[string]any{"status": status, "updated_at": time.Now()}
	if mergedInto != nil {
		fields["merged_into"] = *mergedInto
	}
	_, err := r.UpdateFields(ctx, userID, personID, fields)
	return err
}

// TxUpdateFields 事务内更新字段（build/merge 用）。
func (r *PersonRepo) TxUpdateFields(tx *gorm.DB, userID, personID string, fields map[string]any) error {
	fields["updated_at"] = time.Now()
	return tx.Model(&model.Person{}).Where("user_id = ? AND id = ?", userID, personID).Updates(fields).Error
}

// UpdateAllFields 全字段更新（含 aliases/summary 等允许清空为空的场景；build 与 loop 共用）。
func (r *PersonRepo) UpdateAllFields(ctx context.Context, p *model.Person) error {
	return r.db.WithContext(ctx).Model(&model.Person{}).
		Where("user_id = ? AND id = ?", p.UserID, p.ID).
		UpdateColumns(map[string]any{
			"name":              p.Name,
			"aliases":           p.Aliases,
			"circle":            p.Circle,
			"relation":          p.Relation,
			"is_core":           p.IsCore,
			"summary":           p.Summary,
			"status":            p.Status,
			"merged_into":       p.MergedInto,
			"last_mentioned_at": p.LastMentionedAt,
			"updated_at":        time.Now(),
		}).Error
}

// FindByMergedInto 找出 merged_into 指向 target 的人物行（回滚冲突检查用，任意状态）。
func (r *PersonRepo) FindByMergedInto(ctx context.Context, userID, targetID string, extraID string) ([]model.Person, error) {
	q := r.db.WithContext(ctx).Where("user_id = ? AND merged_into = ?", userID, targetID)
	if extraID != "" {
		q = q.Where("id <> ?", extraID)
	}
	var out []model.Person
	if err := q.Find(&out).Error; err != nil {
		return nil, fmt.Errorf("find merged_into refs: %w", err)
	}
	return out, nil
}
