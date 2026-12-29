package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// PersonTopicEmbedder — topic 归并使用的 embed 回调（agent 层传入）。
type PersonTopicEmbedder func(ctx context.Context, text string) ([]float64, error)

// PersonTopicRepo — 用户级 topic 词表。
type PersonTopicRepo struct {
	db *gorm.DB
}

func NewPersonTopicRepo(db *gorm.DB) *PersonTopicRepo { return &PersonTopicRepo{db: db} }

func (r *PersonTopicRepo) DB() *gorm.DB { return r.db }

func (r *PersonTopicRepo) ListByUser(ctx context.Context, userID string) ([]model.PersonTopic, error) {
	var out []model.PersonTopic
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("name ASC").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list person topics: %w", err)
	}
	return out, nil
}

// EnsureSeeds 惰性补齐种子 topic（幂等：ON CONFLICT DO NOTHING）。
func (r *PersonTopicRepo) EnsureSeeds(ctx context.Context, userID string, embedFn PersonTopicEmbedder) error {
	seeds := PersonTopicSeeds()
	var existing []model.PersonTopic
	if err := r.db.WithContext(ctx).Where("user_id = ? AND is_seed = ?", userID, true).Find(&existing).Error; err != nil {
		return fmt.Errorf("list seed topics: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, t := range existing {
		have[t.Name] = true
	}
	var toInsert []model.PersonTopic
	for _, name := range seeds {
		if have[name] {
			continue
		}
		emb := ""
		if embedFn != nil {
			if vec, err := embedFn(ctx, name); err != nil {
				logging.L().Warn("[person_topic] embed seed topic failed (keep empty embedding)", zap.String("topic", name), zap.Error(err))
			} else if b, err := json.Marshal(vec); err != nil {
				logging.L().Warn("[person_topic] marshal seed topic embedding failed (keep empty embedding)", zap.String("topic", name), zap.Error(err))
			} else {
				emb = string(b)
			}
		}
		toInsert = append(toInsert, model.PersonTopic{
			ID: idgen.Next(), UserID: userID, Name: name, Embedding: emb, IsSeed: true,
		})
	}
	if len(toInsert) == 0 {
		return nil
	}
	if err := r.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&toInsert).Error; err != nil {
		return fmt.Errorf("insert seed topics: %w", err)
	}
	return nil
}

// ResolveTopicForWrite 预计算 topic 归并（精确相等复用 → 余弦 ≥ sim 复用 → 新建），不写新建行：
// 需要新建时返回 pending（由调用方在写事务内调 CreateResolvedTopicTx 落库，避免锁内网络耗时/事务外孤儿）。
// embed 失败保留截断原词 + Warn（不阻断 fact 写入）；空 topic 落「其它」。
func (r *PersonTopicRepo) ResolveTopicForWrite(ctx context.Context, userID, raw string, sim float64, embedFn PersonTopicEmbedder) (string, *model.PersonTopic, error) {
	if err := r.EnsureSeeds(ctx, userID, embedFn); err != nil {
		return "", nil, err
	}
	topics, err := r.ListByUser(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "其它", nil, nil
	}
	normRaw := NormalizePersonTopic(raw)
	low := strings.ToLower(normRaw)
	for _, t := range topics {
		if strings.ToLower(t.Name) == low {
			return t.Name, nil, nil
		}
	}
	var vec []float64
	if embedFn != nil {
		v, eerr := embedFn(ctx, normRaw)
		if eerr != nil {
			logging.L().Warn("[person_topic] embed topic failed, keep raw word", zap.String("topic", normRaw), zap.Error(eerr))
			return normRaw, nil, nil
		}
		vec = v
	}
	if len(vec) > 0 {
		bestName := ""
		bestSim := -1.0
		for _, t := range topics {
			if strings.TrimSpace(t.Embedding) == "" {
				continue
			}
			var tv []float64
			if err := json.Unmarshal([]byte(t.Embedding), &tv); err != nil {
				logging.L().Warn("[person_topic] decode topic embedding failed, skip", zap.String("topic_id", t.ID), zap.Error(err))
				continue
			}
			simVal, ok := cosineSimilarity(vec, tv)
			if !ok {
				continue
			}
			if simVal > bestSim {
				bestSim = simVal
				bestName = t.Name
			}
		}
		if bestName != "" && bestSim >= sim {
			return bestName, nil, nil
		}
	}
	emb := ""
	if len(vec) > 0 {
		if b, err := json.Marshal(vec); err != nil {
			logging.L().Warn("[person_topic] marshal topic embedding failed (store empty embedding)", zap.String("topic", normRaw), zap.Error(err))
		} else {
			emb = string(b)
		}
	}
	pending := &model.PersonTopic{ID: idgen.Next(), UserID: userID, Name: normRaw, Embedding: emb, IsSeed: false}
	return normRaw, pending, nil
}

// CreateResolvedTopicTx 在写事务内落库 pending 非种子 topic；并发/已存在同名（忽略大小写）时复用已有行名。
func (r *PersonTopicRepo) CreateResolvedTopicTx(tx *gorm.DB, t *model.PersonTopic) (finalName string, created bool, err error) {
	if t == nil {
		return "", false, nil
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(t)
	if res.Error != nil {
		return "", false, fmt.Errorf("create person topic: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		return t.Name, true, nil
	}
	var existing model.PersonTopic
	if err := tx.Where("user_id = ? AND LOWER(name) = ?", t.UserID, strings.ToLower(t.Name)).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return t.Name, false, nil
		}
		return "", false, fmt.Errorf("resolve existing person topic: %w", err)
	}
	return existing.Name, false, nil
}

// NormalizeAndStore 归一 topic 并立即落库（在线写路径用）。
func (r *PersonTopicRepo) NormalizeAndStore(ctx context.Context, userID, raw string, sim float64, embedFn PersonTopicEmbedder) (string, error) {
	name, pending, err := r.ResolveTopicForWrite(ctx, userID, raw, sim, embedFn)
	if err != nil {
		return "", err
	}
	if pending == nil {
		return name, nil
	}
	finalName, _, err := r.CreateResolvedTopicTx(r.db.WithContext(ctx), pending)
	if err != nil {
		return "", err
	}
	return finalName, nil
}

func cosineSimilarity(a, b []float64) (float64, bool) {
	if len(a) == 0 || len(a) != len(b) {
		return 0, false
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0, false
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb)), true
}

// CreateTopicTx 事务内新建 topic（冲突跳过）。
func (r *PersonTopicRepo) CreateTopicTx(tx *gorm.DB, t *model.PersonTopic) (bool, error) {
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(t)
	return res.RowsAffected > 0, res.Error
}

// FindByName 查用户某 topic 名。
func (r *PersonTopicRepo) FindByName(ctx context.Context, userID, name string) (*model.PersonTopic, error) {
	var t model.PersonTopic
	err := r.db.WithContext(ctx).Where("user_id = ? AND name = ?", userID, name).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find person topic: %w", err)
	}
	return &t, nil
}
