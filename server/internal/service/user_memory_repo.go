package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/util"
)

// UserMemoryRepo — 用户记忆数据访问
type UserMemoryRepo struct {
	db *gorm.DB
}

// NewUserMemoryRepo 创建 UserMemoryRepo
func NewUserMemoryRepo(db *gorm.DB) *UserMemoryRepo {
	return &UserMemoryRepo{db: db}
}

// Create 创建新记忆
func (r *UserMemoryRepo) Create(ctx context.Context, m *model.UserMemory) error {
	return r.db.WithContext(ctx).Create(m).Error
}

// ListByUser 分页获取用户记忆，支持关键词/来源/topic 过滤，limit<=0 时默认 50
func (r *UserMemoryRepo) ListByUser(ctx context.Context, userID, keyword, source, topic string, limit, offset int) ([]model.UserMemory, int64, error) {
	if limit <= 0 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Where("user_id = ?", userID)
	if keyword != "" {
		like := "%" + keyword + "%"
		q = q.Where("memory_value LIKE ? OR memory_key LIKE ?", like, like)
	}
	if source != "" {
		q = q.Where("source = ?", source)
	}
	if topic != "" {
		q = q.Where("topic = ?", topic)
	}

	var total int64
	if err := q.Model(&model.UserMemory{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var list []model.UserMemory
	err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&list).Error
	return list, total, err
}

// ListByUserForDiscover 分页取某用户非无痕来源的记忆（person-build --discover 用；稳定排序 created_at DESC, id DESC）。
func (r *UserMemoryRepo) ListByUserForDiscover(ctx context.Context, userID string, limit, offset int) ([]model.UserMemory, int64, error) {
	if limit <= 0 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Model(&model.UserMemory{}).Where("user_id = ?", userID).Where(ephemeralMemoryExclusion)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []model.UserMemory
	err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&list).Error
	return list, total, err
}

// FindByID 按 ID 查单条记忆
func (r *UserMemoryRepo) FindByID(ctx context.Context, userID, id string) (*model.UserMemory, error) {
	var m model.UserMemory
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &m, err
}

// Delete 删除记忆
func (r *UserMemoryRepo) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.UserMemory{ID: id}).Error
}

// BatchDelete 批量删除记忆（按 ID + 用户过滤）。
func (r *UserMemoryRepo) BatchDelete(ctx context.Context, ids []string, userID string) error {
	if len(ids) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).
		Where("id IN ? AND user_id = ?", ids, userID).Delete(&model.UserMemory{}).Error
}

// ListIDsBySourceConvs 取出这些会话写下的记忆 id（无痕销毁用）。
func (r *UserMemoryRepo) ListIDsBySourceConvs(ctx context.Context, convIDs []string) ([]string, error) {
	var ids []string
	if len(convIDs) == 0 {
		return nil, nil
	}
	err := r.db.WithContext(ctx).Model(&model.UserMemory{}).
		Where("source_conv_id IN ?", convIDs).Pluck("id", &ids).Error
	return ids, err
}

// DeleteIDs 按 id 删记忆行（调用方已清完派生数据）。
// 无痕销毁专用：系统内部清理。
func (r *UserMemoryRepo) DeleteIDs(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Where("id IN ?", ids).Delete(&model.UserMemory{})
	return res.RowsAffected, res.Error
}

// GetByIDs 按 ID 列表查询
func (r *UserMemoryRepo) GetByIDs(ctx context.Context, ids []string) ([]model.UserMemory, error) {
	var list []model.UserMemory
	err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&list).Error
	return list, err
}

// GetByIDsAndUser 按 ID 列表 + 用户 ID 查询
func (r *UserMemoryRepo) GetByIDsAndUser(ctx context.Context, ids []string, userID string) ([]model.UserMemory, error) {
	var list []model.UserMemory
	err := r.db.WithContext(ctx).Where("id IN ? AND user_id = ?", ids, userID).Find(&list).Error
	return list, err
}

// ListRecentByUser 按 updated_at 倒序取最近记忆（reflection brief 用）。
func (r *UserMemoryRepo) ListRecentByUser(ctx context.Context, userID string, limit int) ([]model.UserMemory, error) {
	if limit <= 0 {
		limit = 15
	}
	if limit > 100 {
		limit = 100
	}
	var rows []model.UserMemory
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("updated_at DESC, id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListAllUsersMemoriesPaginated 分页获取所有用户的记忆（仅用于 warmup 加载向量库），limit<=0 时默认 100
func (r *UserMemoryRepo) ListAllUsersMemoriesPaginated(ctx context.Context, limit, offset int) ([]model.UserMemory, error) {
	if limit <= 0 {
		limit = 100
	}
	var list []model.UserMemory
	err := r.db.WithContext(ctx).Limit(limit).Offset(offset).Find(&list).Error
	return list, err
}

// ListUpdatedSince 返回 since 之后创建或改写的记忆（旧查询，保留给其它既有调用/测试）。
// updated_at 是「记忆内容变了」的唯一时间信号：创建与内容 Update 会刷新它；
// 确认计数/评分/event_id 回写走 UpdateColumn(s)，不会刷新。新 event_assemble 用 ListChangedAfter。
func (r *UserMemoryRepo) ListUpdatedSince(ctx context.Context, userID string, since time.Time) ([]model.UserMemory, error) {
	var list []model.UserMemory
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND updated_at >= ?", userID, since).
		Order("updated_at ASC").
		Find(&list).Error
	return list, err
}

// ephemeralMemoryExclusion — 排除 source_conv_id 指向无痕会话（conversations.is_ephemeral=1）的记忆。
// MySQL/SQLite 同 SQL；source_conv_id 为空的历史/构建记忆保留。
const ephemeralMemoryExclusion = "NOT EXISTS (SELECT 1 FROM conversations c WHERE c.id = user_memories.source_conv_id AND c.is_ephemeral = 1)"

// ListByEventIDs 返回挂在指定事件下的记忆（拼装候选打分用，按事件分组由调用方做）。
func (r *UserMemoryRepo) ListByEventIDs(ctx context.Context, userID string, eventIDs []string) ([]model.UserMemory, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	var list []model.UserMemory
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND event_id IN ?", userID, eventIDs).
		Where(ephemeralMemoryExclusion).
		Order("created_at DESC, id DESC").
		Find(&list).Error
	return list, err
}

// CountByEventIDs 按事件聚合记忆数（只查 event_id + COUNT，不拉正文大字段；排除无痕来源记忆）。
func (r *UserMemoryRepo) CountByEventIDs(ctx context.Context, userID string, eventIDs []string) (map[string]int, error) {
	if len(eventIDs) == 0 {
		return map[string]int{}, nil
	}
	var rows []struct {
		EventID string
		Count   int
	}
	err := r.db.WithContext(ctx).Model(&model.UserMemory{}).
		Select("event_id, COUNT(*) AS count").
		Where("user_id = ? AND event_id IN ?", userID, eventIDs).
		Where(ephemeralMemoryExclusion).
		Group("event_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.EventID] = row.Count
	}
	return counts, nil
}

// Update 覆盖一条记忆的内容（topic / memory_value / facts）。改内容不碰 confirm 计数。
// 派生数据（向量/chunk/概念）由调用方在写库后重建。
func (r *UserMemoryRepo) Update(ctx context.Context, id, topic, memoryValue string, facts *string) error {
	// 空 id 时 GORM 会丢弃 PK 条件 → 退化成全表更新（且本方法无 user_id 余件）。挡住 typo。
	if id == "" {
		return errors.New("memory id 为空")
	}
	return r.db.WithContext(ctx).Model(&model.UserMemory{ID: id}).
		Updates(map[string]interface{}{
			"topic":        topic,
			"memory_key":   topic,
			"memory_value": memoryValue,
			"facts":        facts,
			"content_hash": util.MD5Hex(memoryValue),
		}).Error
}

// BatchUpdateConfirm 批量更新确认计数（口径 B：被当轮新召回且注入最终上下文）。
// 非内容更新：用 UpdateColumns 避免刷新 updated_at（event_assemble 的水位时间信号只认内容变更）。
func (r *UserMemoryRepo) BatchUpdateConfirm(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.UserMemory{}).
		Where("id IN ?", ids).
		UpdateColumns(map[string]interface{}{
			"confirm_count":     gorm.Expr("confirm_count + 1"),
			"last_confirmed_at": gorm.Expr("CURRENT_TIMESTAMP"),
		}).Error
}

// SetRating 设置用户对某条记忆的反馈（0 未评 / 1 有用 / -1 没用）。按 user 归属更新，主键进 Model。
// 非内容更新：UpdateColumn 不刷新 updated_at。
func (r *UserMemoryRepo) SetRating(ctx context.Context, userID, id string, rating int) error {
	if id == "" {
		return errors.New("memory id 为空")
	}
	return r.db.WithContext(ctx).Model(&model.UserMemory{ID: id}).
		Where("user_id = ?", userID).
		UpdateColumn("rating", rating).Error
}

// ListChangedAfter 按 (updated_at, id) 游标取内容变更过的记忆（事件拼装输入）。
//   - t 为零值 / 无已处理游标：不按时间截断，从头按 (updated_at, id) 升序返回；
//   - ids 为空：更新迟于或等于 t 的行（同时间戳迟到的新行也能查到）；
//   - ids 非空：updated_at > t 或 (updated_at = t 且 id 不在 ids 内)。
//
// 结果按 updated_at ASC, id ASC，单次最多 limit 条（limit<=0 默认 200）。
func (r *UserMemoryRepo) ListChangedAfter(ctx context.Context, userID string, t time.Time, ids []string, limit int) ([]model.UserMemory, error) {
	if limit <= 0 {
		limit = 200
	}
	q := r.db.WithContext(ctx).Where("user_id = ?", userID)
	if !t.IsZero() {
		if len(ids) == 0 {
			q = q.Where("updated_at >= ?", t)
		} else {
			q = q.Where("(updated_at > ? OR (updated_at = ? AND id NOT IN ?))", t, t, ids)
		}
	}
	var list []model.UserMemory
	if err := q.Order("updated_at ASC, id ASC").Limit(limit).Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list changed memories after: %w", err)
	}
	return list, nil
}

// MemoryUpdatedAt — 某用户最新记忆更新时间 + 同刻全部记忆 ID（event 水位初始化用）。
type MemoryUpdatedAt struct {
	UpdatedAt time.Time
	IDs       []string
}

// LatestMemoryUpdatesByUsers 一次查询取各用户 MAX(updated_at) 以及同刻全部记忆 ID（窗口函数，按用户分块）。
// 无记忆的用户不出现在 map 中。
func (r *UserMemoryRepo) LatestMemoryUpdatesByUsers(ctx context.Context, userIDs []string) (map[string]MemoryUpdatedAt, error) {
	return r.latestMemoryUpdatesByUsers(r.db.WithContext(ctx), userIDs)
}

// LatestMemoryUpdatesByUsersTx 事务内版本（启动迁移 Phase A 用）。
func (r *UserMemoryRepo) LatestMemoryUpdatesByUsersTx(tx *gorm.DB, userIDs []string) (map[string]MemoryUpdatedAt, error) {
	return r.latestMemoryUpdatesByUsers(tx, userIDs)
}

func (r *UserMemoryRepo) latestMemoryUpdatesByUsers(q *gorm.DB, userIDs []string) (map[string]MemoryUpdatedAt, error) {
	out := make(map[string]MemoryUpdatedAt, len(userIDs))
	const chunkSize = 200
	for start := 0; start < len(userIDs); start += chunkSize {
		end := min(start+chunkSize, len(userIDs))
		chunk := userIDs[start:end]
		var rows []struct {
			UserID    string
			ID        string
			UpdatedAt time.Time
		}
		err := q.Raw(`
			SELECT user_id, id, updated_at FROM (
				SELECT user_id, id, updated_at,
					RANK() OVER (PARTITION BY user_id ORDER BY updated_at DESC) AS rk
				FROM user_memories
				WHERE user_id IN ?
			) t WHERE rk = 1 ORDER BY user_id ASC, id ASC`, chunk).Scan(&rows).Error
		if err != nil {
			return nil, fmt.Errorf("latest memory updates by users: %w", err)
		}
		for _, row := range rows {
			cur := out[row.UserID]
			cur.UpdatedAt = row.UpdatedAt
			cur.IDs = append(cur.IDs, row.ID)
			out[row.UserID] = cur
		}
	}
	return out, nil
}

// TopicCount — topic + 计数结果
type TopicCount struct {
	Topic string `json:"topic"`
	Count int64  `json:"count"`
}

// SearchMemoriesByCursor 按关键词搜索记忆，cursor 分页（DESC，最新在前）。
// keywords 之间为 OR 关系。topic 为空时不过滤。after/before 为 nil 时不过滤时间。cursor 为 nil 表示首页。
func (r *UserMemoryRepo) SearchMemoriesByCursor(ctx context.Context, userID string, keywords []string, topic string, after, before *time.Time, cursor *time.Time, limit int) ([]model.UserMemory, bool, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	q := r.db.WithContext(ctx).Model(&model.UserMemory{}).Where("user_id = ?", userID).
		Where(ephemeralMemoryExclusion)

	if topic != "" {
		q = q.Where("topic = ?", topic)
	}
	if len(keywords) > 0 {
		var ors []string
		var args []any
		for _, kw := range keywords {
			kw = strings.TrimSpace(kw)
			if kw == "" {
				continue
			}
			ors = append(ors, "memory_value LIKE ?")
			args = append(args, "%"+kw+"%")
		}
		if len(ors) > 0 {
			q = q.Where("("+strings.Join(ors, " OR ")+")", args...)
		}
	}
	if after != nil {
		q = q.Where("created_at > ?", *after)
	}
	if before != nil {
		q = q.Where("created_at < ?", *before)
	}
	if cursor != nil {
		q = q.Where("created_at < ?", *cursor)
	}

	var list []model.UserMemory
	if err := q.Order("created_at DESC").Limit(limit + 1).Find(&list).Error; err != nil {
		return nil, false, err
	}

	hasMore := len(list) > limit
	if hasMore {
		list = list[:limit]
	}
	return list, hasMore, nil
}

// DistinctTopics 返回用户所有不重复 topic 及对应记忆数量，按 count 倒序。
// 有意排除空 topic（reuseTopic 候选集不该含空值）。
func (r *UserMemoryRepo) DistinctTopics(ctx context.Context, userID string) ([]TopicCount, error) {
	var results []TopicCount
	err := r.db.WithContext(ctx).Model(&model.UserMemory{}).
		Select("topic, COUNT(*) AS count").
		Where("user_id = ? AND topic != ''", userID).
		Group("topic").Order("count DESC").
		Find(&results).Error
	if err != nil {
		return nil, err
	}
	return results, nil
}
