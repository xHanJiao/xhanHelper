package controller

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync/atomic"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/backup"
	"xhan-helper/internal/config"
	"xhan-helper/internal/middleware"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tips"
	"xhan-helper/internal/view"
	"xhan-helper/internal/web"
)

// trustedProxyCIDRs — 只信任回环反代（nginx）。直连客户端用 RemoteAddr，
// 避免伪造 X-Forwarded-For 绕过登录限流。
var trustedProxyCIDRs = []string{"127.0.0.1", "::1"}

// RouterConfig — 路由注册所需的所有依赖
type RouterConfig struct {
	Cfg                  *config.Config
	Orch                 *agent.Orchestrator
	Runtime              *service.ConversationRuntime
	UserRepo             *service.UserRepo
	ConvRepo             *service.ConversationRepo
	PlanRepo             *service.ConversationPlanRepo
	MsgRepo              *service.MessageRepo
	ArtifactRepo         *service.ArtifactRepo
	ImageRepo            *service.ImageAssetRepo
	AgentRepo            *service.AgentRepo
	BillHandler          *BillHandler
	MemHandler           *MemoryHandler
	AgentHandler         *AgentHandler
	ShellExplainHandler  *ShellExplainHandler
	PromptHandler        *PromptHandler
	DocumentHandler      *DocumentHandler
	AnnotationHandler    *AnnotationHandler
	DocumentShareHandler *DocumentShareHandler
	ProfileHandler       *ProfileHandler
	ReminderHandler      *ReminderHandler
	EventHandler         *EventHandler
	PersonHandler        *PersonHandler
	ImageHandler         *ImageHandler
	ArtifactHandler      *ArtifactHandler
	VoiceHandler         *VoiceHandler
	ClientBridge         *agent.ClientToolBridge
	Destroyer            *agent.EphemeralDestroyer
	LlmCostRepo          *service.LlmCostRepo
	LlmPriceRepo         *service.LlmPriceRepo
	CompactionRepo       *service.ConversationCompactionRepo
	ExtraMiddleware      []gin.HandlerFunc
	Ready                *atomic.Bool    // 后台向量预热完成标志；nil 视为已就绪
	AuthMiddleware       gin.HandlerFunc // Bearer 认证（含本地单用户直通），由装配层构造一次
	BackupService        *backup.Service // 仅本地模式创建；nil 则不注册备份路由
	// NotifySessionEnd 重置会话空闲后处理任务（PATCH 转无痕时用，令空闲任务到期后接管销毁）。
	// 由装配层注入，含后台任务开关守卫（关闭后台任务时短路）。
	NotifySessionEnd func(userID, convID string)
	// ProactiveRepo 主动任务仓储（nil = 未启用，不注册 proactive 路由）。
	ProactiveRepo *service.ProactiveRepo
}

// NewRouter 注册所有路由
func NewRouter(rc *RouterConfig) *gin.Engine {

	// 关闭 gin 自动重定向（尾斜杠/大小写修正会返回 301，而 301 响应不带 CORS 头，
	// 跨域直连下浏览器报误导性的 "Cross-origin redirection denied"）——错误路径直接 404。
	r := gin.New()
	// 只信任回环反代（nginx）：gin 从右往左取 X-Forwarded-For 里第一个非受信地址，
	// 客户端自己伪造的左侧地址不会影响 ClientIP()/限流 key。
	if err := r.SetTrustedProxies(trustedProxyCIDRs); err != nil {
		panic("set trusted proxies: " + err.Error())
	}
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	// 请求日志由 middleware.RequestLogger 统一输出（含 /a /s 不记 query、/api/share token 打码）；
	// 不要挂 gin.Logger()：它默认把 RawQuery 原样写进 stdout（会泄漏内容域/分享 token）。
	r.Use(gin.Recovery())
	// 通参绑定放在 ExtraMiddleware（RequestLogger）之前，日志才能读到 rid/client/api。
	r.Use(middleware.RequestMetaMiddleware())

	for _, m := range rc.ExtraMiddleware {
		r.Use(m)
	}

	r.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Authorization", "Content-Type", "X-Request-ID", "X-API-Version", "X-Client-Platform", "X-Client-Version"},
		ExposeHeaders:    []string{"X-Request-ID", "X-API-Version"},
		AllowCredentials: false,
	}))
	// 放在 CORS 之后：预检已被 CORS 中间件直接 204，不会误拦。
	r.Use(middleware.RequireAPIVersion())

	// 无需认证 — 账号注册/登录（共享一个失败限流器，按 IP+用户名 计数）
	authLimiter := newAuthFailureLimiter()
	cookieCfg := authCookieConfig{
		ttlMinutes:  rc.Cfg.Server.TokenTTLMinutes,
		releaseMode: rc.Cfg.Server.Mode == "release",
	}
	r.POST("/api/auth/register", registerUser(rc.UserRepo, rc.Cfg.Server.RegistrationEnabled, rc.Cfg.Server.AllowedUsers, rc.Cfg.Server.AdminUsers, authLimiter, cookieCfg))
	r.POST("/api/auth/login", loginUser(rc.UserRepo, rc.Cfg.Server.AdminUsers, authLimiter, cookieCfg))
	// 公开分享（消息分享已下线，只保留旧链接的前端提示页）
	r.GET("/api/share/artifacts/:token", rc.ArtifactHandler.ViewSharedArtifact)
	r.GET("/api/share/artifacts/:token/images/:id", rc.ArtifactHandler.ServeShareImage)
	r.GET("/api/share/:token", rc.DocumentShareHandler.ViewSharedDocument)
	// 内容域端点（content_origin 反代到这里；token 只在 query，日志脱敏）：登录态短时 token / 公开分享 token
	r.GET("/a/:id", rc.ArtifactHandler.ServeContent)
	r.GET("/s", rc.ArtifactHandler.ServeSharedContent)
	// 图床公开读：仅服务 Visibility=public 的图（文档配图/分享页/PDF 导出；<img> 带不了请求头）
	r.GET("/images/:file", rc.ImageHandler.ServePublic)
	// 健康分级（无认证）：starting = HTTP 已就绪、后台向量预热中；ready = 预热完成。
	// 有意不探数据库：探针只回答「进程/HTTP 是否活着」，库连接状态不该由这个公开接口承担。
	r.GET("/api/health", func(c *gin.Context) {
		status := "ready"
		if rc.Ready != nil && !rc.Ready.Load() {
			status = "starting"
		}
		c.JSON(http.StatusOK, gin.H{"status": status})
	})
	// 需要认证
	auth := r.Group("/api")
	auth.Use(rc.AuthMiddleware)
	{
		// 本地模式：立即备份（数据根整体打包；见 docs/design/local-backup）
		if rc.Cfg.Server.LocalSingleUser && rc.BackupService != nil {
			auth.POST("/local/backup", localBackupTrigger(rc.Cfg, rc.BackupService))
		}
		auth.POST("/auth/refresh", refreshToken(rc.UserRepo, rc.Cfg.Server.AdminUsers, cookieCfg))
		auth.POST("/auth/logout", logoutUser(rc.UserRepo, cookieCfg))
		auth.POST("/auth/change-password", changePassword(rc.UserRepo))
		auth.POST("/chat", chat(rc.Orch, rc.Cfg, rc.ConvRepo, rc.MsgRepo, rc.AgentRepo, rc.ImageHandler.Store(), rc.Runtime))
		auth.GET("/chat/stream", chatStream(rc.ConvRepo))
		auth.POST("/chat/tool-result", chatToolResult(rc.ClientBridge))
		auth.POST("/chat/stop", stopChat(rc.ConvRepo, rc.Runtime))
		if rc.ProactiveRepo != nil && rc.Orch != nil {
			ph := NewProactiveHandler(rc.ProactiveRepo, rc.ConvRepo, rc.Orch, rc.Cfg)
			auth.POST("/chat/tool-confirm", ph.ToolConfirm)
			auth.GET("/proactive/overview", ph.Overview)
			auth.GET("/proactive/reflection", ph.GetReflection)
			auth.PUT("/proactive/reflection", ph.PutReflection)
			auth.POST("/proactive/reflection/eligible", ph.ReflectionEligible)
			auth.GET("/proactive/pending-run", ph.PendingRun)
			auth.GET("/proactive/pending-deliveries", ph.PendingDeliveries)
			auth.POST("/proactive/runs/:id/execute", ph.ExecuteRun)
			auth.POST("/proactive/deliveries/open", ph.OpenDeliveries)
			auth.POST("/proactive/deliveries/dismiss", ph.DismissDeliveries)
		}
		if rc.ShellExplainHandler != nil {
			auth.POST("/shell/explain", rc.ShellExplainHandler.Explain)
		}
		auth.GET("/llm-config", llmConfig(rc.Cfg, rc.AgentRepo))
		// 小贴士目录：随二进制内嵌，客户端整份缓存（docs/design/tips-remote/design.md）
		auth.GET("/tips", func(c *gin.Context) { view.JSONOK(c, tips.Bundled()) })
		auth.POST("/conversations", createConversation(rc.ConvRepo, rc.AgentRepo))
		auth.GET("/conversations", listConversations(rc.ConvRepo, rc.AgentRepo))
		auth.GET("/conversations/default", getDefaultConversation(rc.ConvRepo, rc.AgentRepo))
		auth.GET("/conversations/:id/messages", getMessages(rc.ConvRepo, rc.MsgRepo, rc.ArtifactRepo, rc.ImageRepo))
		auth.GET("/conversations/:id/messages-v2", getMessagesCursor(rc.MsgRepo, rc.ConvRepo, rc.ArtifactRepo, rc.ImageRepo))
		auth.GET("/conversations/:id/message-costs", getMessageCosts(rc.MsgRepo, rc.ConvRepo, rc.LlmCostRepo, rc.LlmPriceRepo))
		auth.DELETE("/conversations/:id/messages/:msgId", deleteMessage(rc.MsgRepo, rc.ConvRepo))
		auth.PATCH("/conversations/:id", renameConversation(rc.ConvRepo, rc.AgentRepo))
		auth.PATCH("/conversations/:id/mode", updateConversationMode(rc.ConvRepo))
		auth.PATCH("/conversations/:id/ephemeral", updateConversationEphemeral(rc.ConvRepo, rc.NotifySessionEnd))
		auth.GET("/conversations/:id/plans", getConversationPlan(rc.ConvRepo, rc.PlanRepo))
		auth.GET("/conversations/:id/usage", getConversationUsage(rc.ConvRepo, rc.MsgRepo, rc.CompactionRepo, rc.LlmCostRepo, rc.LlmPriceRepo, rc.Cfg))
		auth.DELETE("/conversations/:id", deleteConversation(rc.ConvRepo, rc.Destroyer))
		auth.POST("/conversations/:id/restore", restoreConversation(rc.ConvRepo))
		auth.POST("/conversations/:id/compact", compactConversation(rc.Orch, rc.ConvRepo, rc.AgentRepo, rc.Runtime))
		auth.POST("/conversations/:id/fork", forkConversation(rc.ConvRepo, rc.AgentRepo))
		auth.POST("/conversations/:id/rewind", rewindConversation(rc.ConvRepo))
		auth.GET("/bills", rc.BillHandler.ListBills)
		auth.GET("/bills/stats", rc.BillHandler.StatsBills)
		auth.GET("/bills/owners", rc.BillHandler.OwnersBills)
		auth.GET("/bills/categories", rc.BillHandler.CategoriesBills)
		auth.GET("/bills/export", rc.BillHandler.ExportBills)
		auth.POST("/bills/import", rc.BillHandler.ImportBills)
		auth.GET("/profile", rc.ProfileHandler.GetProfile)
		auth.POST("/profile/facts", rc.ProfileHandler.CreateFact)
		auth.PATCH("/profile/facts/:id", rc.ProfileHandler.UpdateFact)
		auth.DELETE("/profile/facts/:id", rc.ProfileHandler.DeleteFact)
		auth.GET("/memories", rc.MemHandler.ListMemories)
		auth.GET("/memories/topics", rc.MemHandler.ListMemoryTopics)
		auth.DELETE("/memories/:id", rc.MemHandler.DeleteMemory)
		auth.POST("/memories/batch", rc.MemHandler.BatchGetMemories)
		auth.POST("/memories/batch-delete", rc.MemHandler.BatchDeleteMemories)
		auth.PATCH("/memories/:id/rating", rc.MemHandler.SetMemoryRating)
		auth.GET("/event-threads", rc.EventHandler.ListEvents)
		auth.GET("/event-threads/:id", rc.EventHandler.GetEvent)
		auth.GET("/persons", rc.PersonHandler.ListPersons)
		auth.GET("/persons/:id", rc.PersonHandler.GetPerson)
		auth.POST("/agents", rc.AgentHandler.CreateAgent)
		auth.GET("/agents", rc.AgentHandler.ListAgents)
		auth.GET("/agents/:id", rc.AgentHandler.GetAgent)
		auth.PATCH("/agents/:id", rc.AgentHandler.UpdateAgent)
		auth.DELETE("/agents/:id", rc.AgentHandler.DeleteAgent)
		auth.GET("/agents-for-input-bar", rc.AgentHandler.ListAgentsForInputBar)
		auth.GET("/prompts", rc.PromptHandler.ListPrompts)
		auth.POST("/prompts", rc.PromptHandler.CreatePrompt)
		auth.POST("/prompts/:id/rollback", rc.PromptHandler.RollbackPrompt)
		auth.DELETE("/prompts/:id", rc.PromptHandler.DeletePrompt)
		auth.POST("/documents/import", rc.DocumentHandler.ImportDocument)
		auth.GET("/documents", rc.DocumentHandler.ListDocuments)
		auth.GET("/documents/tags", rc.DocumentHandler.ListDocumentTags)
		auth.GET("/documents/trash", rc.DocumentHandler.ListTrashDocuments)
		auth.POST("/documents/trash/restore", rc.DocumentHandler.RestoreAllTrashDocuments)
		auth.DELETE("/documents/trash", rc.DocumentHandler.PurgeAllTrashDocuments)
		auth.GET("/documents/:id", rc.DocumentHandler.GetDocument)
		auth.DELETE("/documents/:id", rc.DocumentHandler.DeleteDocument)
		auth.POST("/documents/:id/restore", rc.DocumentHandler.RestoreDocument)
		auth.POST("/documents/:id/share", rc.DocumentShareHandler.CreateShare)
		auth.GET("/documents/:id/share", rc.DocumentShareHandler.GetShare)
		// 文档划线批注：列表/新建挂在文档下，改/删/重挂挂在批注下
		auth.GET("/documents/:id/annotations", rc.AnnotationHandler.ListAnnotations)
		auth.POST("/documents/:id/annotations", rc.AnnotationHandler.CreateAnnotation)
		auth.PATCH("/annotations/:id", rc.AnnotationHandler.UpdateAnnotation)
		auth.DELETE("/annotations/:id", rc.AnnotationHandler.DeleteAnnotation)
		auth.POST("/annotations/:id/relocate", rc.AnnotationHandler.RelocateAnnotation)
		auth.GET("/annotations/:id/replies", rc.AnnotationHandler.ListReplies)
		auth.POST("/annotations/:id/reply", rc.AnnotationHandler.ReplyAnnotation)
		auth.GET("/reminders", rc.ReminderHandler.ListReminders)
		auth.POST("/reminders/:id/ack", rc.ReminderHandler.AckReminder)
		auth.POST("/reminders/:id/cancel", rc.ReminderHandler.CancelReminder)
		// 图床：上传 + 管理 + 私有读（鉴权 + owner）
		auth.POST("/images/upload", rc.ImageHandler.Upload)
		auth.GET("/images", rc.ImageHandler.List)
		auth.GET("/images/:id/file", rc.ImageHandler.ServePrivate)
		auth.DELETE("/images/:id", rc.ImageHandler.Delete)

		// 语音聊天：TTS 由服务端代打豆包；ASR 用一次性 ticket 连 WebSocket
		auth.GET("/voice/config", rc.VoiceHandler.Status)
		auth.POST("/voice/asr-ticket", rc.VoiceHandler.Ticket)
		auth.POST("/voice/tts", rc.VoiceHandler.TTS)
		r.GET("/api/voice/asr", rc.VoiceHandler.ASR)

		// HTML 产物：正文出口（JSON / 裸 HTML + ETag；消息列表只带摘要，见 docs/design/html-artifact §4.1）
		auth.POST("/artifacts/import", rc.ArtifactHandler.ImportArtifact)
		auth.GET("/artifacts", rc.ArtifactHandler.ListArtifacts)
		auth.GET("/artifacts/tags", rc.ArtifactHandler.ListArtifactTags)
		auth.GET("/artifacts/:id", rc.ArtifactHandler.GetArtifact)
		auth.GET("/artifacts/:id/html", rc.ArtifactHandler.ServeArtifactHTML)
		auth.GET("/artifacts/:id/render-url", rc.ArtifactHandler.RenderArtifactURL)
		auth.DELETE("/artifacts/:id", rc.ArtifactHandler.DeleteArtifact)
		auth.POST("/artifacts/batch-delete", rc.ArtifactHandler.BatchDeleteArtifacts)
		auth.POST("/artifacts/:id/share", rc.ArtifactHandler.CreateArtifactShare)
		auth.DELETE("/artifacts/:id/share", rc.ArtifactHandler.DeleteArtifactShare)
	}

	// 管理员路由
	admin := r.Group("/api/admin", rc.AuthMiddleware, monitor.AdminOnly(rc.Cfg.Server.AdminUsers))
	admin.GET("/health", monitor.HealthHandlerGlobal())
	admin.POST("/users", createUserByAdmin(rc.UserRepo))
	admin.GET("/users", listUsers(rc.UserRepo))
	admin.POST("/users/:id/reset-password", resetUserPassword(rc.UserRepo))

	// 本地模式：Go 直接托管内嵌前端。云端由 nginx 托管且二进制里未必有 dist，
	// 故按 local_single_user 门控，避免意外把云端也变成 serve SPA 回落。
	if rc.Cfg.Server.LocalSingleUser {
		registerEmbeddedFrontend(r)
	}

	return r
}

// registerEmbeddedFrontend 用内嵌的 front-end/dist 托管前端：
// 静态文件直接命中；缺失路径仅当「无扩展名」时回落到 index.html（SPA 路由刷新不 404），
// 缺失的带扩展名资源与目录请求一律 404（避免把丢的 JS/CSS 渲染成 HTML、避免目录列表）。
func registerEmbeddedFrontend(r *gin.Engine) {
	dist := web.DistFS()
	fileServer := http.FileServer(http.FS(dist))
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		if strings.HasPrefix(p, "/api") || strings.HasPrefix(p, "/images") {
			view.JSONError(c, http.StatusNotFound, "not found")
			return
		}
		if c.Request.Method != http.MethodGet {
			c.Status(http.StatusNotFound)
			return
		}
		if name := strings.TrimPrefix(p, "/"); name != "" {
			if info, err := fs.Stat(dist, strings.TrimSuffix(name, "/")); err == nil {
				if info.IsDir() {
					c.Status(http.StatusNotFound)
					return
				}
				fileServer.ServeHTTP(c.Writer, c.Request)
				return
			}
		}
		if path.Ext(p) != "" {
			c.Status(http.StatusNotFound)
			return
		}
		index, err := fs.ReadFile(dist, "index.html")
		if err != nil {
			view.JSONError(c, http.StatusNotFound, "frontend not embedded")
			return
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", index)
	})
}
