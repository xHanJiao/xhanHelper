package app

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"regexp"

	"gorm.io/gorm"

	"xhan-helper/internal/config"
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
	}
}

// InitDB 创建并迁移数据库
func InitDB(cfg *config.Config) *gorm.DB {
	log.Printf("[config] env=%s server.port=%d server.mode=%s",
		os.Getenv("APP_ENV"), cfg.Server.Port, cfg.Server.Mode)
	// 不打完整 DSN：mysql 的 DSN 里带数据库密码，日志会流向文件/部署日志。
	if cfg.DB.Driver == "sqlite" {
		log.Printf("[config] db.driver=sqlite db.database=%s", cfg.DB.Database)
	} else {
		log.Printf("[config] db.driver=%s db.address=%s:%d db.name=%s db.user=%s",
			cfg.DB.Driver, cfg.DB.Host, cfg.DB.Port, cfg.DB.Database, cfg.DB.User)
	}
	log.Printf("[config] llm.provider=%s llm.model=%s llm.strong_model=%s llm.key=%s...",
		cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.StrongModel, cfg.LLM.APIKey[:min(8, len(cfg.LLM.APIKey))])
	log.Printf("[config] embedding.model=%s embedding.key=%s... embedding.base_url=%s",
		cfg.Embedding.Model, cfg.Embedding.APIKey[:min(8, len(cfg.Embedding.APIKey))], cfg.Embedding.BaseURL)

	if cfg.DB.Driver == "sqlite" {
		if dir := filepath.Dir(cfg.DB.Database); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				log.Fatalf("[db] create sqlite dir %s: %v", dir, err)
			}
		}
	}

	db := service.NewDB(cfg.DB)

	if err := db.AutoMigrate(AllModels()...); err != nil {
		// schema 与代码不一致时带病运行只会在运行时炸（且可能写坏数据），所有环境都拒绝启动。
		log.Fatalf("[db] AutoMigrate failed (refusing to start): %v", err)
	}

	// AutoMigrate 新建的表可能和历史表不是同一 collation，跨表 id 子查询会 Illegal mix（见函数注释）。
	alignImageRefsCollation(db)

	if n, err := purgeLegacyPlaintextTokens(db); err != nil {
		log.Fatalf("[db] purge legacy plaintext tokens failed (refusing to start): %v", err)
	} else if n > 0 {
		log.Printf("[db] purged %d legacy plaintext tokens; affected clients must log in again", n)
	}

	// 画像 v2 字段搬家（幂等）：旧字段名 → 新字段名、非白名单字段置过时、按新配额收敛。
	// 必须与代码里的字段白名单同步上线，否则旧字段名会继续注入而新字段永远为空。
	profileRepo := service.NewUserProfileFactRepo(db)
	if renamed, retired, err := profileRepo.MigrateLegacyFields(context.Background()); err != nil {
		log.Fatalf("[db] migrate profile fields failed (refusing to start): %v", err)
	} else if renamed+retired > 0 {
		log.Printf("[db] profile fields migrated: renamed=%d retired=%d", renamed, retired)
	}
	// v2 时间列回填（幂等）：老行没有 observed_at/last_seen_at，用 created_at 近似。
	if n, err := profileRepo.BackfillFactTimestamps(context.Background()); err != nil {
		log.Fatalf("[db] backfill profile fact timestamps failed (refusing to start): %v", err)
	} else if n > 0 {
		log.Printf("[db] profile fact timestamps backfilled: %d rows", n)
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
		log.Printf("[db] read image_assets collation failed: %v", err)
		return
	}
	if want == "" || !collationNameRe.MatchString(want) {
		return
	}
	if err := db.Raw(`SELECT table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'image_refs'`).Scan(&got).Error; err != nil {
		log.Printf("[db] read image_refs collation failed: %v", err)
		return
	}
	if got == want {
		return
	}
	if err := db.Exec("ALTER TABLE image_refs CONVERT TO CHARACTER SET utf8mb4 COLLATE " + want).Error; err != nil {
		log.Printf("[db] align image_refs collation to %s failed: %v", want, err)
		return
	}
	log.Printf("[db] image_refs collation aligned: %s -> %s", got, want)
}
