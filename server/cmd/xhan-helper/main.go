package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/appinit"
	"xhan-helper/internal/async"
	"xhan-helper/internal/backup"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/util"
)

func main() {
	if err := logging.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "init logging:", err)
		os.Exit(1)
	}

	// 部署/重启前预检：只加载并校验配置，不碰 DB、不启动服务。
	// 控制脚本靠它在 kill 旧进程之前拦住「新配置起不来」的情况。
	checkOnly := flag.Bool("check-config", false, "只校验配置后退出（成功 0，失败 1）")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		logging.L().Fatal("load config", zap.Error(err))
	}
	if *checkOnly {
		fmt.Println("config ok")
		return
	}
	// 本地环境四者配套（local_env / APP_ENV / 数据根 / token 前缀）必须在碰 DB 之前校验：
	// XHAN_LOCAL_DATA_ROOT 可把库指到任意根，配错时不能先建库/AutoMigrate 再报错。
	if err := appinit.AssertLocalEnv(cfg); err != nil {
		logging.L().Fatal("[local]", zap.Error(err))
	}
	if err := idgen.Init(cfg.Snowflake.NodeID); err != nil {
		logging.L().Fatal("init idgen", zap.Error(err))
	}

	util.PanicHandler = monitor.RecordPanic
	gin.SetMode(cfg.Server.Mode)

	// --- 基础设施 ---
	db := app.InitDB(cfg)
	defer func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
	}()

	embedder := llm.NewEmbedder(cfg.Embedding.APIKey, cfg.Embedding.BaseURL, cfg.Embedding.Model)
	vs := agent.NewVectorStore()
	vsAdapter := agent.NewVectorSearchAdapter(vs)
	infra := app.InitInfra(cfg, db, func(apiKey, baseURL, model string) *llm.Embedder { return embedder }, vsAdapter)

	repos := app.InitRepos(cfg, db)
	if err := repos.WorkerRole.SeedBuiltinRoles(context.Background()); err != nil {
		logging.L().Fatal("[db] seed builtin worker roles failed", zap.Error(err))
	}
	localUserID, err := appinit.EnsureLocalUser(cfg, repos.User)
	if err != nil {
		logging.L().Fatal("[local]", zap.Error(err))
	}
	costRecorder := llmcost.NewDBRecorder(repos.LlmCost)
	monitor.Register("llm_cost_queue", func() any { return costRecorder.Stats() })

	llmClients := app.InitLLM(cfg, llm.NewClient, llm.NewStrongClient, costRecorder)
	llmClients.Flash = llmcost.WrapIOAudit(llmClients.Flash, repos.LLMCallIO)
	llmClients.Strong = llmcost.WrapIOAudit(llmClients.Strong, repos.LLMCallIO)
	llmClients.BgFlash = llmcost.WrapIOAudit(llmClients.BgFlash, repos.LLMCallIO)
	llmClients.BgStrong = llmcost.WrapIOAudit(llmClients.BgStrong, repos.LLMCallIO)

	// 图片描述后处理：上传后异步用多模态模型生成一句描述（后台任务关闭时不接，避免隐藏的外呼）。
	if !cfg.Server.BackgroundTasksDisabled() {
		infra.ImageStore.SetDescriber(agent.NewImageDescriber(llmClients.BgFlash))
	}
	// 描述向量索引：语义搜索用。与描述生成分开接线——删除图片时也要清向量。
	infra.ImageStore.SetIndexer(agent.NewImageIndexer(infra.Embedder, infra.VectorStore, repos.Embedding))

	// --- 工具 & Agent 系统 ---
	tools := appinit.InitTools(cfg, repos, infra, llmClients)
	agents := appinit.InitAgents(cfg, repos, infra, llmClients, tools, vs)

	// LLM 审计保留清理：每日删 7 天前记录
	if !cfg.Server.BackgroundTasksDisabled() {
		cleanup := func(ctx context.Context) {
			cutoff := time.Now().Add(-7 * 24 * time.Hour)
			for {
				n, err := repos.LLMCallIO.CleanupBefore(ctx, cutoff, 500)
				if err != nil {
					logging.L().Error("[llm_audit] retention cleanup error", zap.Error(err))
					return
				}
				if n < 500 {
					return
				}
			}
		}
		go async.NewIntervalRunner("llm_io_retention", 24*time.Hour, cleanup).Start(agents.BGCtx)
	}

	// --- 监控 ---
	appinit.RegisterMonitorSnapshots(vs, repos.Conversation)

	// --- 本地数据备份（仅本地模式；每小时检查、到期才跑）---
	backupSvc := setupLocalBackup(cfg, db, agents.BGCtx)

	// --- 路由 & 服务 ---
	router := appinit.InitRouter(cfg, repos, infra, llmClients, agents, tools, vs, localUserID, backupSvc)
	appinit.Serve(cfg, router, agents.BGCancel)
}

// setupLocalBackup 本地模式下创建备份服务并按需挂调度器；非本地模式返回 nil（不注册路由）。
func setupLocalBackup(cfg *config.Config, db *gorm.DB, bgCtx context.Context) *backup.Service {
	if !cfg.Server.LocalSingleUser || cfg.DB.Driver != "sqlite" {
		return nil
	}
	svc := backup.New(db)
	if !cfg.Backup.Enabled {
		logging.L().Info("[backup] 未启用（可在设置页开启并选择备份位置）")
		return svc
	}
	opts := backup.OptionsFromConfig(cfg)
	logging.L().Info("[backup] 已启用",
		zap.String("dest", opts.Dest),
		zap.Int("interval_days", opts.IntervalDays),
		zap.Int("daily_keep", opts.DailyKeep),
		zap.Int("weekly_keep", opts.WeeklyKeep))
	fn := func(ctx context.Context) {
		// IntervalRunner 不 recover：数据安全任务 panic 不能让它静默停摆。
		defer func() {
			if r := recover(); r != nil {
				logging.L().Error("[backup] panic", zap.Any("panic", r))
			}
		}()
		ar, err := svc.RunIfDue(ctx, opts)
		if err != nil {
			logging.L().Error("[backup] 定时备份失败", zap.Error(err))
			return
		}
		if ar != nil {
			logging.L().Info("[backup] 定时备份完成", zap.String("name", ar.Name))
		}
	}
	go async.NewIntervalRunner("local_backup", time.Hour, fn).RunImmediately().Start(bgCtx)
	monitor.Register("local_backup", svc.Stats)
	return svc
}
