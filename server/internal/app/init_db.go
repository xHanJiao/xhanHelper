package app

import (
	"context"
	"os"
	"path/filepath"
	"regexp"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// collationNameRe — information_schema 返回的 collation 只允许字母/数字/下划线（拼进 ALTER 前校验）。
var collationNameRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// AllModels 返回需要建表/迁移的全部模型。
// InitDB 及同进程内的运维工具共用这一份模型清单。
func AllModels() []any {
	return []any{
		&model.User{},
		&model.UserToken{},
		&model.Conversation{},
		&model.Message{},
		&model.Artifact{},
		&model.Bill{},
		&model.UserMemory{},
		&model.Note{},
		&model.Agent{},
		&model.WorkerRole{},
		&model.UserPrompt{},
		&model.Embedding{},
		&model.Event{},
		&model.Reminder{},
		&model.EmbeddingChunk{},
		&model.ConceptEmbedding{},
		&model.DelayedTask{},
		&model.Document{},
		&model.DocumentAnnotation{},
		&model.DocumentAnnotationReply{},
		&model.DocumentShare{},
		&model.MessageShare{},
		&model.ContentVersion{},
		&model.SearchUsage{},
		&model.ConversationSummary{},
		&model.ConversationPlan{},
		&model.UserProfile{},
		&model.UserProfileFact{},
		&model.ProfileRewriteState{},
		&model.LLMCallIO{},
		&model.LlmCostDetail{},
		&model.LlmModelPrice{},
		&model.ImageAsset{},
		&model.ImageRef{},
		&model.RawContent{},
		&model.ConversationCompaction{},
		&model.PostProcessState{},
		&model.ProactiveTask{},
		&model.ProactiveRun{},
		&model.ProactiveDelivery{},
		&model.Person{},
		&model.PersonFact{},
		&model.PersonTopic{},
		&model.PersonBuildRun{},
	}
}

// InitDB 创建并迁移数据库
func InitDB(cfg *config.Config) *gorm.DB {
	logging.L().Info("[config] server settings",
		zap.String("env", os.Getenv("APP_ENV")),
		zap.Int("port", cfg.Server.Port),
		zap.String("mode", cfg.Server.Mode))
	// 不打完整 DSN：mysql 的 DSN 里带数据库密码，日志会流向文件/部署日志。
	if cfg.DB.Driver == "sqlite" {
		logging.L().Info("[config] db settings",
			zap.String("driver", "sqlite"),
			zap.String("database", cfg.DB.Database))
	} else {
		logging.L().Info("[config] db settings",
			zap.String("driver", cfg.DB.Driver),
			zap.String("host", cfg.DB.Host),
			zap.Int("port", cfg.DB.Port),
			zap.String("database", cfg.DB.Database),
			zap.String("user", cfg.DB.User))
	}
	logging.L().Info("[config] llm settings",
		zap.String("provider", cfg.LLM.Provider),
		zap.String("model", cfg.LLM.Model),
		zap.String("strong_model", cfg.LLM.StrongModel))
	logging.L().Info("[config] embedding settings",
		zap.String("model", cfg.Embedding.Model),
		zap.String("base_url", cfg.Embedding.BaseURL))

	if cfg.DB.Driver == "sqlite" {
		if dir := filepath.Dir(cfg.DB.Database); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				logging.L().Fatal("[db] create sqlite dir failed", zap.String("dir", dir), zap.Error(err))
			}
		}
	}

	db := service.NewDB(cfg.DB)

	if err := db.AutoMigrate(AllModels()...); err != nil {
		// schema 与代码不一致时带病运行只会在运行时炸（且可能写坏数据），所有环境都拒绝启动。
		logging.L().Fatal("[db] AutoMigrate failed (refusing to start)", zap.Error(err))
	}

	// AutoMigrate 新建的表可能和历史表不是同一 collation，跨表 id 子查询会 Illegal mix（见函数注释）。
	alignImageRefsCollation(db)

	if n, err := purgeLegacyPlaintextTokens(db); err != nil {
		logging.L().Fatal("[db] purge legacy plaintext tokens failed (refusing to start)", zap.Error(err))
	} else if n > 0 {
		logging.L().Info("[db] purged legacy plaintext tokens; affected clients must log in again", zap.Int64("rows", n))
	}

	// 画像 v2 字段搬家（幂等）：旧字段名 → 新字段名、非白名单字段置过时、按新配额收敛。
	// 必须与代码里的字段白名单同步上线，否则旧字段名会继续注入而新字段永远为空。
	profileRepo := service.NewUserProfileFactRepo(db)
	if renamed, retired, err := profileRepo.MigrateLegacyFields(context.Background()); err != nil {
		logging.L().Fatal("[db] migrate profile fields failed (refusing to start)", zap.Error(err))
	} else if renamed+retired > 0 {
		logging.L().Info("[db] profile fields migrated", zap.Int64("renamed", renamed), zap.Int64("retired", retired))
	}
	// conversations.is_ephemeral 与 extra 不一致告警（不静默；backfill 命令收敛）。
	if mismatched, aerr := service.CountEphemeralInconsistent(context.Background(), db); aerr != nil {
		logging.L().Error("[db] audit is_ephemeral consistency failed", zap.Error(aerr))
	} else if mismatched > 0 {
		logging.L().Error("[db] conversations.is_ephemeral inconsistent with extra, run cmd/conversation-ephemeral-backfill", zap.Int64("rows", mismatched))
	}

	// v2 时间列回填（幂等）：老行没有 observed_at/last_seen_at，用 created_at 近似。
	if n, err := profileRepo.BackfillFactTimestamps(context.Background()); err != nil {
		logging.L().Fatal("[db] backfill profile fact timestamps failed (refusing to start)", zap.Error(err))
	} else if n > 0 {
		logging.L().Info("[db] profile fact timestamps backfilled", zap.Int64("rows", n))
	}

	return db
}

// purgeLegacyPlaintextTokens 删除旧版明文 token（36 位 UUID）。
// token 现在存 SHA-256 的 64 位 hex；旧行无法再匹配，留着只会泄露明文，启动时直接清掉。
func purgeLegacyPlaintextTokens(db *gorm.DB) (int64, error) {
	res := db.Where("LENGTH(token) = 36").Delete(&model.UserToken{})
	return res.RowsAffected, res.Error
}

// alignImageRefsCollation — 把 image_refs 的 collation 对齐到 image_assets。
//
// 为什么需要：AutoMigrate 建的新表和库里历史表可能不是同一 collation（实测 dev MySQL：
// image_assets/artifacts = utf8mb4_0900_ai_ci，image_refs = utf8mb4_unicode_ci），
// 清理任务的 `id NOT IN (SELECT image_id FROM image_refs)` 和 Prune 的 owner 子查询
// 会直接报 Illegal mix of collations，导致 pinned 排除与引用对账全部失效。
//
// 以 image_assets 为准（图片是引用关系的中心），SQLite 无此问题。失败只记日志：
// 迁移失败时清理降级，但不阻塞服务启动。
func alignImageRefsCollation(db *gorm.DB) {
	if db.Dialector.Name() != "mysql" {
		return
	}
	var want, got string
	if err := db.Raw(`SELECT table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'image_assets'`).Scan(&want).Error; err != nil {
		logging.L().Warn("[db] read image_assets collation failed", zap.Error(err))
		return
	}
	if want == "" || !collationNameRe.MatchString(want) {
		return
	}
	if err := db.Raw(`SELECT table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'image_refs'`).Scan(&got).Error; err != nil {
		logging.L().Warn("[db] read image_refs collation failed", zap.Error(err))
		return
	}
	if got == want {
		return
	}
	if err := db.Exec("ALTER TABLE image_refs CONVERT TO CHARACTER SET utf8mb4 COLLATE " + want).Error; err != nil {
		logging.L().Warn("[db] align image_refs collation failed", zap.String("want", want), zap.Error(err))
		return
	}
	logging.L().Info("[db] image_refs collation aligned", zap.String("from", got), zap.String("to", want))
}
