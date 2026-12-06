package app

import (
	"log"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
)

// LLMClientFactory 用于创建 LLM 客户端，可注入 mock 测试
type LLMClientFactory func(cfg config.LLMConfig) (llm.LLMClient, error)

// InitLLM 创建 LLM 客户端（Flash + Strong），并包裹成本追踪层。
// llm_bg.model 配置后，额外创建后台客户端对（BgFlash/BgStrong），
// 供后台任务使用；未配置时 Bg 回退为主客户端。
func InitLLM(cfg *config.Config, newClient, newStrongClient LLMClientFactory, costRecorder llmcost.Recorder) *LLMClients {
	llmClient, err := newClient(cfg.LLM)
	if err != nil {
		log.Fatal("create llm client:", err)
	}
	llmClient = llmcost.WrapLLMClient(llmClient, costRecorder)

	strongClient, _ := newStrongClient(cfg.LLM)
	if strongClient != nil {
		log.Printf("[llm] strong model available: %s", cfg.LLM.StrongModel)
		strongClient = llmcost.WrapLLMClient(strongClient, costRecorder)
	}

	// 后台客户端对：llm_bg.model 为空 → 复用主客户端（零配置环境行为不变）
	bgFlash, bgStrong := llmClient, strongClient
	if cfg.LLMBg.Model != "" {
		bgClient, err := newClient(cfg.LLMBg)
		if err != nil {
			log.Fatal("create bg llm client:", err)
		}
		bgFlash = llmcost.WrapLLMClient(bgClient, costRecorder)
		bgFlash = llm.WrapRetry(bgFlash)

		if bgStrongClient, _ := newStrongClient(cfg.LLMBg); bgStrongClient != nil {
			bgStrong = llmcost.WrapLLMClient(bgStrongClient, costRecorder)
			bgStrong = llm.WrapRetry(bgStrong)
		}
	}

	return &LLMClients{Flash: llmClient, Strong: strongClient, BgFlash: bgFlash, BgStrong: bgStrong}
}
