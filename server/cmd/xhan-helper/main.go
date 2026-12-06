package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/appinit"
	"xhan-helper/internal/async"
	"xhan-helper/internal/backup"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/util"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	// 部署/重启前预检：只加载并校验配置，不碰 DB、不启动服务。
	// 控制脚本靠它在 kill 旧进程之前拦住「新配置起不来」的情况。
	checkOnly := flag.Bool("check-config", false, "只校验配置后退出（成功 0，失败 1）")
	activityStatus := flag.Bool("activity-status", false, "打印活动埋点派生层状态（JSON）后退出；供部署门禁")
	activityRecompute := flag.Bool("activity-recompute", false, "立即全量重算活动埋点派生层后退出；维护窗口手动用")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		log.Fatal("load config:", err)
	}
	if *checkOnly {
		fmt.Println("config ok")
		return
	}
	// 本地环境四者配套（local_env / APP_ENV / 数据根 / token 前缀）必须在碰 DB 之前校验：
	// XHAN_LOCAL_DATA_ROOT 可把库指到任意根，配错时不能先建库/AutoMigrate 再报错。
	if err := appinit.AssertLocalEnv(cfg); err != nil {
		log.Fatalf("[local] %v", err)
	}
	if *activityStatus || *activityRecompute {
		runActivityMaintenance(cfg, *activityStatus)
		return
	}

	if err := idgen.Init(cfg.Snowflake.NodeID); err != nil {
		log.Fatal("init idgen:", err)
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

	// --- 活动埋点 events.db（仅本机 sqlite 且开关打开）---
	activityStore := setupActivity(cfg)
	defer closeActivity(activityStore)
	// 系统变更事件（doc.* / memory.* / bill.created / reminder.*）：GORM 写回调统一收口。
	activity.RegisterChangeCallbacks(db, activityStore)

	embedder := llm.NewEmbedder(cfg.Embedding.APIKey, cfg.Embedding.BaseURL, cfg.Embedding.Model)
	vs := agent.NewVectorStore()
	vsAdapter := agent.NewVectorSearchAdapter(vs)
	infra := app.InitInfra(cfg, db, func(apiKey, baseURL, model string) *llm.Embedder { return embedder }, vsAdapter)

	repos := app.InitRepos(cfg, db)
	localUserID, err := appinit.EnsureLocalUser(cfg, repos.User)
	if err != nil {
		log.Fatalf("[local] %v", err)
	}
	costRecorder := llmcost.NewDBRecorder(repos.LlmCost)
	monitor.Register("llm_cost_queue", func() any { return costRecorder.Stats() })

	llmClients := app.InitLLM(cfg, llm.NewClient, llm.NewStrongClient, costRecorder)
	llmClients.Flash = llmcost.WrapIOAudit(llmClients.Flash, repos.LLMCallIO)
	llmClients.Strong = llmcost.WrapIOAudit(llmClients.Strong, repos.LLMCallIO)
	llmClients.BgFlash = llmcost.WrapIOAudit(llmClients.BgFlash, repos.LLMCallIO)
	llmClients.BgStrong = llmcost.WrapIOAudit(llmClients.BgStrong, repos.LLMCallIO)

	// 活动埋点：llm.call.started/ended + llm.first_token（store 为 nil 时原样返回）
	llmClients.Flash = activity.WrapLLMClient(llmClients.Flash, activityStore, "main_flash")
	llmClients.Strong = activity.WrapLLMClient(llmClients.Strong, activityStore, "main_strong")
	llmClients.BgFlash = activity.WrapLLMClient(llmClients.BgFlash, activityStore, "bg_flash")
	llmClients.BgStrong = activity.WrapLLMClient(llmClients.BgStrong, activityStore, "bg_strong")

	// BatchDelete 走显式 emit（批量删除拿不到逐行 PK，是变更回调的唯一例外）。
	repos.Mem.SetActivity(activityStore)

	// 图片描述后处理：上传后异步用多模态模型生成一句描述（后台任务关闭时不接，避免隐藏的外呼）。
	if !cfg.Server.BackgroundTasksDisabled() {
		infra.ImageStore.SetDescriber(agent.NewImageDescriber(llmClients.BgFlash))
	}
	// 描述向量索引：语义搜索用。与描述生成分开接线——删除图片时也要清向量。
	infra.ImageStore.SetIndexer(agent.NewImageIndexer(infra.Embedder, infra.VectorStore, repos.Embedding))

	// --- 工具 & Agent 系统 ---
	tools := appinit.InitTools(cfg, repos, infra, llmClients, activityStore)
	agents := appinit.InitAgents(cfg, repos, infra, llmClients, tools, vs, activityStore)

	// LLM 审计保留清理：每日删 7 天前记录
	if !cfg.Server.BackgroundTasksDisabled() {
		cleanup := func(ctx context.Context) {
			cutoff := time.Now().Add(-7 * 24 * time.Hour)
			for {
				n, err := repos.LLMCallIO.CleanupBefore(ctx, cutoff, 500)
				if err != nil {
					log.Printf("[llm_audit] retention cleanup error: %v", err)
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
	router := appinit.InitRouter(cfg, repos, infra, llmClients, agents, tools, vs, localUserID, backupSvc, activityStore)
	appinit.Serve(cfg, router, agents.BGCancel)
}

// setupActivity 打开 events.db；禁用时返回 nil（不建库）。
// 路径：activity.db_path 显式指定；否则主库为 sqlite 时与主库同目录。主库非 sqlite 且未指定 → fatal（禁止静默写当前目录）。
// 打开失败按可降级处理：埋点坏了不该拖垮主服务，就地记录后继续。
func setupActivity(cfg *config.Config) *activity.Store {
	if !cfg.Activity.IsEnabled() {
		log.Printf("[activity] 未启用（activity.enabled=false）")
		return nil
	}
	absPath, err := activityDBPath(cfg)
	if err != nil {
		log.Fatal(err)
	}
	st, err := activity.Open(absPath, true)
	if err != nil {
		log.Printf("[activity] 打开 events.db 失败，埋点停用：%v", err)
		return nil
	}
	st.SetWatermarkMode(cfg.Activity.WatermarkModeNormalized())
	// validate 已保证 day_timezone 可加载；这里再兜一层，绝不静默。
	if loc, err := cfg.Activity.DayLocation(); err != nil {
		log.Printf("[activity] day_timezone 解析失败，沿用主机 Local：%v", err)
	} else {
		activity.SetDayLocation(loc)
	}
	log.Printf("[activity] events.db=%s enabled=true watermark_mode=%s day_timezone=%s",
		absPath, st.WatermarkMode(), dayTimezoneLabel(cfg.Activity.DayTimezone))
	return st
}

// activityDBPath 解析 events.db 的绝对路径（服务启动与运维命令共用同一口径）。
func activityDBPath(cfg *config.Config) (string, error) {
	path := cfg.Activity.DBPath
	if path == "" {
		if cfg.DB.Driver != "sqlite" {
			return "", fmt.Errorf("[activity] 已启用但未配置 activity.db_path，且主库非 sqlite（driver=%s）：请显式指定 events.db 路径", cfg.DB.Driver)
		}
		path = activity.DBPath(cfg.DB.Database)
	}
	// 相对路径解析成绝对路径，避免跑在不同 CWD（如改 systemd）时 events.db 静默落到别处。
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("[activity] 解析 events.db 路径 %q: %w", path, err)
	}
	return absPath, nil
}

// runActivityMaintenance 处理 events.db 的一次性运维命令：状态查询或立即全量重算。
// 不碰主库、不启动服务；状态查询用只读连接，重算中也能读。
func runActivityMaintenance(cfg *config.Config, status bool) {
	if !cfg.Activity.IsEnabled() {
		if status {
			fmt.Println(`{"enabled":false,"running":false,"due":false}`)
			return
		}
		log.Fatal("[activity] 未启用（activity.enabled=false），无法重算")
	}
	path, err := activityDBPath(cfg)
	if err != nil {
		log.Fatal(err)
	}
	// 重建/日期边界与「一天」的时区一致；状态里的 next_recompute_at 也用它。
	if loc, err := cfg.Activity.DayLocation(); err != nil {
		log.Printf("[activity] day_timezone 解析失败，沿用主机 Local：%v", err)
	} else {
		activity.SetDayLocation(loc)
	}
	if status {
		st, err := activity.OpenReadOnly(path)
		if err != nil {
			// 读不到状态不装健康：输出 unknown，由调用方（部署门禁）决定是否放行。
			printActivityStatusError(err.Error())
			return
		}
		defer closeActivity(st)
		state, err := st.RecomputeStatus(activity.RecomputeMaxAge)
		if err != nil {
			printActivityStatusError(err.Error())
			return
		}
		state.Enabled = true
		out, err := json.Marshal(state)
		if err != nil {
			log.Fatalf("[activity] 状态序列化失败: %v", err)
		}
		fmt.Println(string(out))
		return
	}
	st, err := activity.Open(path, true)
	if err != nil {
		log.Fatalf("[activity] 打开 events.db 失败: %v", err)
	}
	defer closeActivity(st)
	if err := st.Recompute(); err != nil {
		log.Fatalf("[activity] 重算失败: %v", err)
	}
}

// printActivityStatusError 用 json.Marshal 拼错误状态，保证调用方拿到合法 JSON。
func printActivityStatusError(msg string) {
	out, err := json.Marshal(map[string]any{
		"enabled": true, "running": false, "due": true, "error": msg,
	})
	if err != nil {
		log.Printf("[activity] 状态输出失败: %v", err)
		return
	}
	fmt.Println(string(out))
}

// closeActivity 关闭 events.db；nil 安全（未启用时也走这条 defer）。
func closeActivity(st *activity.Store) {
	if st == nil {
		return
	}
	if err := st.Close(); err != nil {
		log.Printf("[activity] close events.db: %v", err)
	}
}

// dayTimezoneLabel 返回日志用的时区标签（空 = 主机 Local）。
func dayTimezoneLabel(tz string) string {
	if tz == "" {
		return "Local"
	}
	return tz
}

// setupLocalBackup 本地模式下创建备份服务并按需挂调度器；非本地模式返回 nil（不注册路由）。
func setupLocalBackup(cfg *config.Config, db *gorm.DB, bgCtx context.Context) *backup.Service {
	if !cfg.Server.LocalSingleUser || cfg.DB.Driver != "sqlite" {
		return nil
	}
	svc := backup.New(db)
	if !cfg.Backup.Enabled {
		log.Printf("[backup] 未启用（可在设置页开启并选择备份位置）")
		return svc
	}
	opts := backup.OptionsFromConfig(cfg)
	log.Printf("[backup] 已启用：dest=%s interval=%d天 保留=%d+%d",
		opts.Dest, opts.IntervalDays, opts.DailyKeep, opts.WeeklyKeep)
	fn := func(ctx context.Context) {
		// IntervalRunner 不 recover：数据安全任务 panic 不能让它静默停摆。
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[backup] panic: %v", r)
			}
		}()
		ar, err := svc.RunIfDue(ctx, opts)
		if err != nil {
			log.Printf("[backup] 定时备份失败：%v", err)
			return
		}
		if ar != nil {
			log.Printf("[backup] 定时备份完成：%s", ar.Name)
		}
	}
	go async.NewIntervalRunner("local_backup", time.Hour, fn).RunImmediately().Start(bgCtx)
	monitor.Register("local_backup", svc.Stats)
	return svc
}
