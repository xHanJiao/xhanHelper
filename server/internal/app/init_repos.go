package app

import (
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/service"
)

// Repos 聚合全部 DB 级别的 repo，按需传入下游
type Repos struct {
	DB                      *gorm.DB                     // 底层连接（VACUUM 等运维操作用）
	Runtime                 *service.ConversationRuntime // 全局唯一会话运行时协调器（opLock + chat 活跃登记）
	User                    *service.UserRepo
	Conversation            *service.ConversationRepo
	Message                 *service.MessageRepo
	Artifact                *service.ArtifactRepo
	Bill                    *service.BillRepo
	Mem                     *service.UserMemoryRepo
	Note                    *service.NoteRepo
	Agent                   *service.AgentRepo
	WorkerRole              *service.WorkerRoleRepo
	Prompt                  *service.UserPromptRepo
	Embedding               *service.EmbeddingRepo
	Event                   *service.EventRepo
	Chunk                   *service.EmbeddingChunkRepo
	ConceptEmbed            *service.ConceptEmbeddingRepo
	Reminder                *service.ReminderRepo
	DelayedTask             *service.DelayedTaskRepo
	Document                *service.DocumentRepo
	DocumentAnnotation      *service.DocumentAnnotationRepo
	DocumentAnnotationReply *service.DocumentAnnotationReplyRepo
	DocumentShare           *service.DocumentShareRepo
	Version                 *service.VersionRepo
	ConversationSummary     *service.ConversationSummaryRepo
	ConversationPlan        *service.ConversationPlanRepo
	UserProfile             *service.UserProfileRepo
	UserProfileFact         *service.UserProfileFactRepo
	ProfileRewriteState     *service.ProfileRewriteStateRepo
	LlmCost                 *service.LlmCostRepo
	LlmPrice                *service.LlmPriceRepo
	LLMCallIO               *service.LLMCallIORepo
	SearchUsage             *service.SearchUsageRepo
	ImageRef                *service.ImageRefRepo
	RawContent              *service.RawContentRepo
	Compaction              *service.ConversationCompactionRepo
	PostProcessState        *service.PostProcessStateRepo
	Proactive               *service.ProactiveRepo
	Person                  *service.PersonRepo
	PersonFact              *service.PersonFactRepo
	PersonTopic             *service.PersonTopicRepo
	PersonBuildRun          *service.PersonBuildRunRepo
}

// InitRepos 创建所有 repo 实例
func InitRepos(cfg *config.Config, db *gorm.DB) *Repos {
	docRepo := service.NewDocumentRepo(db)
	runtime := service.NewConversationRuntime()
	msgRepo := service.NewMessageRepo(db, runtime)
	return &Repos{
		DB:                      db,
		Runtime:                 runtime,
		User:                    service.NewUserRepo(db, cfg.Server.TokenTTLMinutes, cfg.Server.MaxTokensPerUser),
		Conversation:            service.NewConversationRepo(db, runtime),
		Message:                 msgRepo,
		Artifact:                service.NewArtifactRepo(db),
		Bill:                    service.NewBillRepo(db),
		Mem:                     service.NewUserMemoryRepo(db),
		Note:                    service.NewNoteRepo(db),
		Agent:                   service.NewAgentRepo(db),
		WorkerRole:              service.NewWorkerRoleRepo(db),
		Prompt:                  service.NewUserPromptRepo(db),
		Embedding:               service.NewEmbeddingRepo(db),
		Event:                   service.NewEventRepo(db),
		Chunk:                   service.NewEmbeddingChunkRepo(db),
		ConceptEmbed:            service.NewConceptEmbeddingRepo(db),
		Reminder:                service.NewReminderRepo(db),
		DelayedTask:             service.NewDelayedTaskRepo(db),
		Document:                docRepo,
		DocumentAnnotation:      service.NewDocumentAnnotationRepo(db),
		DocumentAnnotationReply: service.NewDocumentAnnotationReplyRepo(db),
		DocumentShare:           service.NewDocumentShareRepo(db, docRepo),
		Version:                 service.NewVersionRepo(db),
		ConversationSummary:     service.NewConversationSummaryRepo(db),
		ConversationPlan:        service.NewConversationPlanRepo(db),
		UserProfile:             service.NewUserProfileRepo(db),
		UserProfileFact:         service.NewUserProfileFactRepo(db),
		ProfileRewriteState:     service.NewProfileRewriteStateRepo(db),
		LlmCost:                 service.NewLlmCostRepo(db),
		LlmPrice:                service.NewLlmPriceRepo(db),
		LLMCallIO:               service.NewLLMCallIORepo(db),
		SearchUsage:             service.NewSearchUsageRepo(db),
		ImageRef:                service.NewImageRefRepo(db),
		RawContent:              service.NewRawContentRepo(db),
		Compaction:              service.NewConversationCompactionRepo(db, runtime),
		PostProcessState:        service.NewPostProcessStateRepo(db),
		Proactive:               service.NewProactiveRepo(db),
		Person:                  service.NewPersonRepo(db),
		PersonFact:              service.NewPersonFactRepo(db),
		PersonTopic:             service.NewPersonTopicRepo(db),
		PersonBuildRun:          service.NewPersonBuildRunRepo(db),
	}
}
