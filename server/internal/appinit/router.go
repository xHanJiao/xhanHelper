package appinit

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/backup"
	"xhan-helper/internal/config"
	"xhan-helper/internal/controller"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/middleware"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/service"
)

// RegisterMonitorSnapshots 注册监控快照
func RegisterMonitorSnapshots(vs *agent.VectorStore, convRepo *service.ConversationRepo) {
	snapshots := &snapshotProvider{
		vectorStore: vs,
		convRepo:    convRepo,
	}
	monitor.Register("vector_store", snapshots.VectorStore)
	monitor.Register("active_conversations", snapshots.ActiveConversations)
}

// AssertLocalEnv 本地模式启动断言（第 4 期）：local_env / APP_ENV / 数据根 / token 前缀
// 四者必须配套。任何一处错配都意味着「可能正在写错库」，直接致命退出而不是静默继续。
// 非本地模式不检查。
func AssertLocalEnv(cfg *config.Config) error {
	if !cfg.Server.LocalSingleUser {
		return nil
	}
	env := cfg.Server.LocalEnv
	if env != "dev" && env != "prod" {
		return fmt.Errorf("server.local_env 必须是 dev 或 prod（当前 %q）", env)
	}
	wantAppEnv := "local"
	rootName := "xhanHelper"
	if env == "dev" {
		wantAppEnv = "local.dev"
		rootName = "xhanHelper-dev"
	}
	if got := os.Getenv("APP_ENV"); got != wantAppEnv {
		return fmt.Errorf("local_env=%s 要求 APP_ENV=%s（当前 %q）", env, wantAppEnv, got)
	}
	if cfg.DB.Driver != "sqlite" {
		return fmt.Errorf("本地模式要求 db.driver=sqlite（当前 %q）", cfg.DB.Driver)
	}
	// 数据根：库与图床必须都在 <HOME>/Library/Application Support/<rootName>/ 下。
	// dev 额外允许实例根 `xhanHelper-dev-<slug>`（多 worktree 并行测试，见
	// docs/design/mac-apps/browser-uitest-harness/design.md 第 4 节）。
	if !strings.HasSuffix(cfg.DB.Database, "/xhan_helper.db") {
		return fmt.Errorf("local_env=%s 要求库文件名为 xhan_helper.db（当前 %s）", env, cfg.DB.Database)
	}
	rootDir := strings.TrimSuffix(cfg.DB.Database, "/xhan_helper.db")
	base := filepath.Base(rootDir)
	if base != rootName && !(env == "dev" && isDevInstanceRoot(base)) {
		return fmt.Errorf("local_env=%s 要求数据根为 %s（或 dev 实例根 %s-<slug>），当前 %s", env, rootName, rootName, base)
	}
	if !strings.HasPrefix(cfg.Storage.ImageDir, rootDir+"/") {
		return fmt.Errorf("local_env=%s 要求 image_dir 在 %s/ 下（当前 %s）", env, rootDir, cfg.Storage.ImageDir)
	}
	// token 前缀：app 注入的是 "<env>:<random>"，防串了构建注入的 token
	prefix := env + ":"
	if !strings.HasPrefix(cfg.Server.LocalToken, prefix) {
		return fmt.Errorf("local_env=%s 要求 local_token 以 %q 开头（app 注入形如 %s<random>）", env, prefix, prefix)
	}
	logging.S().Infof("[local] env=%s app_env=%s db=%s", env, wantAppEnv, cfg.DB.Database)
	return nil
}

// isDevInstanceRoot 判断 dev 实例数据根：`xhanHelper-dev-<slug>`，slug 只允许小写字母/数字/连字符。
// 仍要求根目录名带 `xhanHelper-dev` 前缀，避免把 prod 或任意目录当成 dev 沙盒。
func isDevInstanceRoot(base string) bool {
	slug, ok := strings.CutPrefix(base, "xhanHelper-dev-")
	if !ok || slug == "" || len(slug) > 32 {
		return false
	}
	for i, r := range slug {
		if r == '-' {
			if i == 0 || i == len(slug)-1 {
				return false
			}
			continue
		}
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// EnsureLocalUser 本地单用户模式：以「库里的用户」为身份锚点——
// 有且仅有一个就用它（迁移进来的 xhan 原样认领）；空库才新建（默认名 me）；
// 多于一个视为未剪枝，返回错误（由调用方致命退出）。返回 user_id，并把它加进
// admin 列表（内存）——monitor.AdminOnly 依赖 AdminUsers 非空，勿当冗余清理。
// 非本地模式返回 ("", nil)。
func EnsureLocalUser(cfg *config.Config, userRepo *service.UserRepo) (string, error) {
	if !cfg.Server.LocalSingleUser {
		return "", nil
	}
	if cfg.Server.LocalToken == "" {
		return "", fmt.Errorf("local_single_user 需要 local_token（经 XHAN_LOCAL_TOKEN 注入）")
	}
	if err := AssertLocalEnv(cfg); err != nil {
		return "", err
	}

	ctx := context.Background()
	users, err := userRepo.ListAll(ctx)
	if err != nil {
		return "", fmt.Errorf("list users: %w", err)
	}

	var userID, username string
	switch len(users) {
	case 0:
		name := cfg.Server.LocalUsername
		if name == "" {
			name = "me"
		}
		u, err := userRepo.EnsureByUsername(ctx, name)
		if err != nil {
			return "", fmt.Errorf("create local user %q: %w", name, err)
		}
		userID, username = u.ID, u.Username
		logging.S().Warnf("[local] empty db, created local user %q", username)
	case 1:
		userID, username = users[0].ID, users[0].Username
	default:
		return "", fmt.Errorf("本地单用户模式要求库里只有一个用户，当前 %d 个；请先剪枝（见 docs/design/local-sqlite/design.md 第七节）", len(users))
	}

	cfg.Server.AdminUsers = append(cfg.Server.AdminUsers, userID)
	logging.S().Infof("[local] single-user mode: username=%s user_id=%s (auto admin)", username, userID)
	return userID, nil
}

// InitRouter 创建路由、注册所有 handler
func InitRouter(cfg *config.Config, repos *app.Repos, infra *app.Infra, llmClients *app.LLMClients, agents *AgentBundle, tools *ToolsBundle, vs *agent.VectorStore, localUserID string, backupSvc *backup.Service) *gin.Engine {
	localAuth := middleware.LocalAuth{
		Enabled: cfg.Server.LocalSingleUser,
		UserID:  localUserID,
		Token:   cfg.Server.LocalToken,
		Env:     cfg.Server.LocalEnv,
	}
	authMW := middleware.Auth(repos.User, localAuth, cfg.Server.Mode == "release")
	billHandler := controller.NewBillHandler(repos.Bill)
	memHandler := controller.NewMemoryHandler(repos.Mem, tools.EntityPurger)
	agentHandler := controller.NewAgentHandler(repos.Agent, llmClients.BgFlash)
	shellExplainHandler := controller.NewShellExplainHandler(llmClients.Flash)
	promptHandler := controller.NewPromptHandler(repos.Prompt)
	docHandler := controller.NewDocumentHandler(repos.Document)
	annotationReplier := agent.NewAnnotationReplier(&agent.AnnotationReplierConfig{
		AnnoRepo:     repos.DocumentAnnotation,
		DocRepo:      repos.Document,
		ReplyRepo:    repos.DocumentAnnotationReply,
		MsgRepo:      repos.Message,
		SummaryRepo:  repos.ConversationSummary,
		Client:       llmClients.Flash, // 批注回复固定 Flash（与主聊天同源）
		Registry:     tools.Registry,
		ToolExcludes: cfg.Chat.ToolExcludes, // 与主循环/plan 模式同源
	})
	annotationHandler := controller.NewAnnotationHandler(repos.DocumentAnnotation, repos.Document, repos.DocumentAnnotationReply, annotationReplier)
	documentShareHandler := controller.NewDocumentShareHandler(repos.DocumentShare)
	profileHandler := controller.NewProfileHandler(repos.UserProfileFact)
	reminderHandler := controller.NewReminderHandler(repos.Reminder, repos.Conversation, repos.Message)
	eventHandler := controller.NewEventHandler(repos.Event, repos.Mem)
	personHandler := controller.NewPersonHandler(repos.Person, repos.PersonFact)
	messageDebugHandler := controller.NewMessageDebugHandler(repos.Message, repos.Mem, repos.Note, repos.LlmCost, repos.LlmPrice, repos.Person)
	imageHandler := controller.NewImageHandler(infra.ImageStore, repos.ImageRef)
	artifactHandler := controller.NewArtifactHandler(cfg, repos.Artifact, infra.ImageStore, repos.ImageRef)
	voiceHandler := controller.NewVoiceHandler(&cfg.Voice)

	router := controller.NewRouter(&controller.RouterConfig{
		Cfg:                  cfg,
		Orch:                 agents.Orch,
		UserRepo:             repos.User,
		ConvRepo:             repos.Conversation,
		PlanRepo:             repos.ConversationPlan,
		MsgRepo:              repos.Message,
		ArtifactRepo:         repos.Artifact,
		ImageRepo:            infra.ImageStore.Repo(),
		AgentRepo:            repos.Agent,
		BillHandler:          billHandler,
		MemHandler:           memHandler,
		AgentHandler:         agentHandler,
		ShellExplainHandler:  shellExplainHandler,
		PromptHandler:        promptHandler,
		DocumentHandler:      docHandler,
		AnnotationHandler:    annotationHandler,
		DocumentShareHandler: documentShareHandler,
		ProfileHandler:       profileHandler,
		ReminderHandler:      reminderHandler,
		EventHandler:         eventHandler,
		PersonHandler:        personHandler,
		ImageHandler:         imageHandler,
		ArtifactHandler:      artifactHandler,
		VoiceHandler:         voiceHandler,
		ClientBridge:         agents.ClientBridge,
		Destroyer:            agents.Destroyer,
		LlmCostRepo:          repos.LlmCost,
		LlmPriceRepo:         repos.LlmPrice,
		CompactionRepo:       repos.Compaction,
		ExtraMiddleware:      []gin.HandlerFunc{middleware.RequestLogger(logging.L())},
		Ready:                agents.Ready,
		AuthMiddleware:       authMW,
		BackupService:        backupSvc,
		NotifySessionEnd:     conversationIdleNotifier(cfg, agents.CronRunner),
		Runtime:              repos.Runtime,
		ProactiveRepo:        repos.Proactive,
	})

	controller.RegisterAdminExtraRoutes(&controller.AdminExtraRoutesConfig{
		R:                   router,
		UserRepo:            repos.User,
		MessageDebugHandler: messageDebugHandler,
		CronRunner:          agents.CronRunner,
		CompactionRepo:      repos.Compaction,
		AuthMiddleware:      authMW,
		AdminMiddleware:     monitor.AdminOnly(cfg.Server.AdminUsers),
	})

	controller.RegisterCostRoutes(controller.CostRoutesConfig{
		R:               router,
		AuthMiddleware:  authMW,
		AdminMiddleware: monitor.AdminOnly(cfg.Server.AdminUsers),
		Repo:            repos.LlmCost,
		PriceRepo:       repos.LlmPrice,
	})

	controller.RegisterLLMIOAuditRoutes(controller.LLMIOAuditRoutesConfig{
		R:               router,
		AuthMiddleware:  authMW,
		AdminMiddleware: monitor.AdminOnly(cfg.Server.AdminUsers),
		Repo:            repos.LLMCallIO,
	})

	controller.RegisterSubAgentAdminRoutes(controller.SubAgentAdminRoutesConfig{
		R:               router,
		AuthMiddleware:  authMW,
		AdminMiddleware: monitor.AdminOnly(cfg.Server.AdminUsers),
		ConvRepo:        repos.Conversation,
		MsgRepo:         repos.Message,
		CostRepo:        repos.LlmCost,
	})

	return router
}

// Serve 启动 HTTP 服务器并处理优雅关闭
func Serve(cfg *config.Config, router *gin.Engine, bgCancel context.CancelFunc) {
	addr := net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port))
	srv := &http.Server{
		Addr:    addr,
		Handler: router,
		// 只设读头与空闲超时，挡慢连接；不设 ReadTimeout/WriteTimeout——
		// /api/chat 是 SSE 长连接，写超时会直接把流掐断。
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logging.S().Infof("server starting on %s (mode: %s)", addr, cfg.Server.Mode)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logging.L().Fatal("server error", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	// 父进程（app）崩溃时自退，避免孤儿进程占端口（仅本地模式）。
	WatchParent(cfg.Server.LocalSingleUser, 5*time.Second)
	<-quit
	logging.S().Info("shutting down...")

	bgCancel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	logging.S().Info("server stopped")
}

// snapshotProvider 提供监控看板的快照数据
type snapshotProvider struct {
	vectorStore *agent.VectorStore
	convRepo    *service.ConversationRepo
}

func (p *snapshotProvider) VectorStore() any {
	if p.vectorStore == nil {
		return nil
	}
	return p.vectorStore.Stats()
}

func (p *snapshotProvider) ActiveConversations() any {
	if p.convRepo == nil {
		return nil
	}
	n, err := p.convRepo.CountActive(context.Background(), time.Hour)
	if err != nil {
		logging.L().Warn("[monitor] active conversations", zap.Error(err))
		return nil
	}
	return n
}
