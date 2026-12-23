package appinit

import (
	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
)

// conversationIdleNotifier 返回 conversation_idle 调度回调（chat 结束 / PATCH 转无痕共用）：
// 后台任务关闭守卫在 wiring 层短路，不入队也不重置计时。
func conversationIdleNotifier(cfg *config.Config, cron *agent.CronRunner) func(userID, convID string) {
	return func(userID, convID string) {
		if cfg.Server.BackgroundTasksDisabled() {
			return
		}
		cron.ScheduleConversationIdle(userID, convID)
	}
}
