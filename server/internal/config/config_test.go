package config

import (
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

// merge 对 bool 必须「显式才覆盖」：env 文件没写的键保持 base，写了 false 也要能压过 base true。
func TestMerge_BoolFieldsExplicitOnly(t *testing.T) {
	yes, no := true, false

	// env 项缺失 → base 原样保留（尤其 base 的 false 不能被刷掉）
	base := Config{}
	base.Server.DisableBackgroundTasks = &no
	base.SubAgent.UserContextEnabled = &yes
	merge(&base, &Config{})
	if base.Server.BackgroundTasksDisabled() {
		t.Error("absent disable_background_tasks must keep base false")
	}
	if !base.SubAgent.PromptUserContext() {
		t.Error("absent user_context_enabled must keep base true")
	}

	// env 显式 false 必须能压过 base true（反向：显式 true 压过 base false）
	base2 := Config{}
	base2.Server.DisableBackgroundTasks = &no
	base2.SubAgent.UserContextEnabled = &yes
	env := Config{}
	env.Server.DisableBackgroundTasks = &yes
	env.SubAgent.UserContextEnabled = &no
	merge(&base2, &env)
	if !base2.Server.BackgroundTasksDisabled() {
		t.Error("explicit true must override base false")
	}
	if base2.SubAgent.PromptUserContext() {
		t.Error("explicit false must override base true")
	}
}

func TestValidate_LLMBgAPIKey(t *testing.T) {
	base := Config{DB: DBConfig{Host: "localhost", Driver: "sqlite", Database: "test.db"}, LLM: LLMConfig{APIKey: "sk-main"}}
	cases := []struct {
		name    string
		cfg     *Config
		wantErr string
	}{
		{
			name: "model 配置 + 未展开占位符 → 拒绝启动",
			cfg: func() *Config {
				c := base
				c.LLMBg = LLMConfig{Model: "deepseek-ai/DeepSeek-V4-Flash", APIKey: "${LLM_BG_API_KEY}"}
				return &c
			}(),
			wantErr: "LLM_BG_API_KEY",
		},
		{
			name: "model 配置 + 空 key → 拒绝启动",
			cfg: func() *Config {
				c := base
				c.LLMBg = LLMConfig{Model: "deepseek-ai/DeepSeek-V4-Flash"}
				return &c
			}(),
			wantErr: "LLM_BG_API_KEY",
		},
		{
			name: "model 配置 + 真实 key → 通过",
			cfg: func() *Config {
				c := base
				c.LLMBg = LLMConfig{Model: "deepseek-ai/DeepSeek-V4-Flash", APIKey: "sk-real-key"}
				return &c
			}(),
		},
		{
			name: "model 为空（回退主 LLM）→ 通过",
			cfg:  &base,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validate(c.cfg)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("expected error containing %q, got %v", c.wantErr, err)
			}
		})
	}
}

// admin_users 空串 = ${XHAN_HELPER_ADMIN} 漏注入（YAML 引号内展开为空），必须启动即失败：
// 否则配置看起来「有管理员」，实际所有 /api/admin/* 静默 403（监控看板打不开）。
func TestValidate_RejectsEmptyAdminUser(t *testing.T) {
	cfg := &Config{
		DB:     DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM:    LLMConfig{APIKey: "sk-test"},
		Server: ServerConfig{AdminUsers: []string{""}},
	}
	err := validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "admin_users") {
		t.Fatalf("expected admin_users error, got %v", err)
	}
}

func TestContextWindowFor(t *testing.T) {
	cfg := LLMConfig{
		Model:               "deepseek-v4-flash",
		StrongModel:         "deepseek-v4-pro",
		ContextWindow:       1000000,
		StrongContextWindow: 2000000,
	}
	cases := []struct {
		model string
		want  int
	}{
		{"deepseek-v4-pro", 2000000},   // 强档
		{"deepseek-v4-flash", 1000000}, // 弱档
		{"other-vendor-model", 1000000},
		{"", 1000000},
	}
	for _, c := range cases {
		if got := cfg.ContextWindowFor(c.model); got != c.want {
			t.Errorf("ContextWindowFor(%q) = %d, want %d", c.model, got, c.want)
		}
	}

	// 强档上限未配置（0）→ 回退弱档
	cfg.StrongContextWindow = 0
	if got := cfg.ContextWindowFor("deepseek-v4-pro"); got != 1000000 {
		t.Errorf("strong fallback = %d, want 1000000", got)
	}
}

// config 用字面量而非 model 常量（保持最底层不反向依赖 model），这里钉住两者一致。
func TestChunkDisabledParentsDefaultMatchesModel(t *testing.T) {
	cfg := &Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{APIKey: "sk-test"},
	}
	if err := validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	want := []string{model.EntityTypeMemory, model.EntityTypeNote, model.EntityTypeSummary}
	got := cfg.Vector.ChunkDisabledParents
	if len(got) != len(want) {
		t.Fatalf("ChunkDisabledParents = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ChunkDisabledParents[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// message.extra 检索 trace 保留默认 14 天。
func TestDebugJSONExtraTraceRetentionDefault(t *testing.T) {
	cfg := &Config{DB: DBConfig{Driver: "sqlite", Database: "test.db"}, LLM: LLMConfig{APIKey: "k"}}
	if err := validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got := cfg.LLM.DebugJSON.ExtraTraceRetentionDays; got != 14 {
		t.Errorf("默认应为 14, got %d", got)
	}
}

// merge：env 缺省不覆盖 base；非零（含负数关闭）覆盖。
func TestMergeDebugJSONExtraTraceRetention(t *testing.T) {
	base := Config{}
	base.LLM.DebugJSON.ExtraTraceRetentionDays = 14
	merge(&base, &Config{})
	if base.LLM.DebugJSON.ExtraTraceRetentionDays != 14 {
		t.Error("env 缺省不应覆盖 base")
	}
	merge(&base, &Config{LLM: LLMConfig{DebugJSON: DebugJSONConfig{ExtraTraceRetentionDays: 3}}})
	if base.LLM.DebugJSON.ExtraTraceRetentionDays != 3 {
		t.Errorf("env 非零应覆盖, got %d", base.LLM.DebugJSON.ExtraTraceRetentionDays)
	}
	merge(&base, &Config{LLM: LLMConfig{DebugJSON: DebugJSONConfig{ExtraTraceRetentionDays: -1}}})
	if base.LLM.DebugJSON.ExtraTraceRetentionDays != -1 {
		t.Errorf("负数应覆盖(关闭), got %d", base.LLM.DebugJSON.ExtraTraceRetentionDays)
	}
}

// 本地实例覆盖：只对 sqlite 生效，且非空才覆盖（多 worktree 并行 UI 测试）。
func TestApplyLocalInstanceOverrides(t *testing.T) {
	t.Setenv("XHAN_LOCAL_DATA_ROOT", "/tmp/xhanHelper-dev-uitest-probe")
	t.Setenv("XHAN_LOCAL_PORT", "18977")

	cfg := Config{}
	cfg.DB.Driver = "sqlite"
	cfg.Server.Port = 18924
	applyLocalInstanceOverrides(&cfg)
	if cfg.DB.Database != "/tmp/xhanHelper-dev-uitest-probe/xhan_helper.db" {
		t.Errorf("db path = %q", cfg.DB.Database)
	}
	if cfg.Storage.ImageDir != "/tmp/xhanHelper-dev-uitest-probe/images" {
		t.Errorf("image dir = %q", cfg.Storage.ImageDir)
	}
	if cfg.Server.Port != 18977 {
		t.Errorf("port = %d", cfg.Server.Port)
	}

	// MySQL 的 db.host 不能被本地数据根改写
	my := Config{}
	my.DB.Driver = "mysql"
	my.Server.Port = 3306
	applyLocalInstanceOverrides(&my)
	if my.DB.Database != "" || my.Storage.ImageDir != "" || my.Server.Port != 3306 {
		t.Errorf("mysql 不应被本地实例覆盖：%+v", my)
	}

	// 非法端口只记日志，沿用默认
	t.Setenv("XHAN_LOCAL_PORT", "not-a-port")
	bad := Config{}
	bad.DB.Driver = "sqlite"
	bad.Server.Port = 18924
	applyLocalInstanceOverrides(&bad)
	if bad.Server.Port != 18924 {
		t.Errorf("非法端口应沿用默认，got %d", bad.Server.Port)
	}
}

// UI 测试自起后端：端口/后台任务走环境变量覆盖，prod 不生效。
func TestApplyTestInstanceEnvOverrides(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	t.Setenv("XHAN_SERVER_PORT", "18080")
	t.Setenv("XHAN_DISABLE_BACKGROUND_TASKS", "true")

	cfg := Config{Server: ServerConfig{Port: 8080}}
	applyTestInstanceEnvOverrides(&cfg)
	if cfg.Server.Port != 18080 {
		t.Errorf("port = %d, want 18080", cfg.Server.Port)
	}
	if !cfg.Server.BackgroundTasksDisabled() {
		t.Error("disable_background_tasks env must win")
	}

	// 非法端口/布尔值只记日志，保留原值。
	t.Setenv("XHAN_SERVER_PORT", "abc")
	t.Setenv("XHAN_DISABLE_BACKGROUND_TASKS", "maybe")
	cfg = Config{Server: ServerConfig{Port: 8080}}
	applyTestInstanceEnvOverrides(&cfg)
	if cfg.Server.Port != 8080 || cfg.Server.BackgroundTasksDisabled() {
		t.Errorf("invalid env must keep defaults, got port=%d disabled=%v", cfg.Server.Port, cfg.Server.BackgroundTasksDisabled())
	}

	// prod 忽略测试开关，避免误设环境变量改线上端口/停后台任务。
	t.Setenv("APP_ENV", "prod")
	t.Setenv("XHAN_SERVER_PORT", "18080")
	t.Setenv("XHAN_DISABLE_BACKGROUND_TASKS", "true")
	cfg = Config{Server: ServerConfig{Port: 8080}}
	applyTestInstanceEnvOverrides(&cfg)
	if cfg.Server.Port != 8080 || cfg.Server.BackgroundTasksDisabled() {
		t.Errorf("prod must ignore test env overrides, got port=%d disabled=%v", cfg.Server.Port, cfg.Server.BackgroundTasksDisabled())
	}
}

// UI 生图旅程：测试实例把 image_gen 指向本地假方舟；非法布尔值保留原值，prod 不生效。
func TestApplyTestInstanceEnvOverridesImageGen(t *testing.T) {
	t.Setenv("APP_ENV", "test")
	t.Setenv("XHAN_IMAGE_GEN_ENABLED", "true")
	t.Setenv("XHAN_IMAGE_GEN_BASE_URL", "http://127.0.0.1:19001")
	t.Setenv("XHAN_IMAGE_GEN_API_KEY", "uitest-fake-key")

	cfg := Config{}
	applyTestInstanceEnvOverrides(&cfg)
	if !cfg.ImageGen.IsEnabled() {
		t.Error("image_gen enabled env must win")
	}
	if cfg.ImageGen.BaseURL != "http://127.0.0.1:19001" || cfg.ImageGen.APIKey != "uitest-fake-key" {
		t.Errorf("image_gen env override = %+v", cfg.ImageGen)
	}

	// 非法布尔值只记日志，保留原值（显式 false）。
	t.Setenv("XHAN_IMAGE_GEN_ENABLED", "maybe")
	off := false
	cfg = Config{ImageGen: ImageGenConfig{Enabled: &off}}
	applyTestInstanceEnvOverrides(&cfg)
	if cfg.ImageGen.IsEnabled() {
		t.Error("invalid bool must keep explicit false")
	}

	// prod 不改生图后端，避免误设环境变量让线上打测试地址。
	t.Setenv("APP_ENV", "prod")
	t.Setenv("XHAN_IMAGE_GEN_ENABLED", "true")
	cfg = Config{}
	applyTestInstanceEnvOverrides(&cfg)
	if cfg.ImageGen.IsEnabled() || cfg.ImageGen.BaseURL != "" || cfg.ImageGen.APIKey != "" {
		t.Errorf("prod must ignore image_gen env, got %+v", cfg.ImageGen)
	}
}

func TestValidate_ToolGovernanceDefaults(t *testing.T) {
	cfg := Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{Provider: "deepseek", APIKey: "sk-test"},
	}
	if err := validate(&cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.WebTools.SearchCount != 5 || cfg.WebTools.MaxContentChars != 2500 ||
		cfg.WebTools.SearchMaxChars != 3500 || cfg.WebTools.SearchSummaryMaxChars != 500 {
		t.Errorf("web defaults = %+v", cfg.WebTools)
	}
	if cfg.SubAgent.ExploreMaxIterations != 20 || cfg.SubAgent.ExploreTimeoutSeconds != 600 ||
		cfg.SubAgent.MaxIterationsLimit != 40 || cfg.SubAgent.TimeoutSecondsLimit != 1800 ||
		cfg.SubAgent.CompactionThresholdTokens != 50000 || cfg.SubAgent.ReasoningEffort != "low" {
		t.Errorf("subagent defaults = %+v", cfg.SubAgent)
	}
	if cfg.ToolProjection.DefaultMaxChars != 10000 {
		t.Errorf("tool_projection.default_max_chars = %d, want 10000", cfg.ToolProjection.DefaultMaxChars)
	}
	if cfg.RawContents.PurgeAfterHours != 24 || cfg.RawContents.CleanupIntervalHours != 24 || cfg.RawContents.CleanupBatchRows != 500 {
		t.Errorf("raw_contents defaults = %+v", cfg.RawContents)
	}
}

func TestChatRecentMaxCharsDefaultAndMerge(t *testing.T) {
	cfg := Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{Provider: "deepseek", APIKey: "sk-test"},
	}
	if err := validate(&cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.Chat.RecentMaxChars != ChatDefaultRecentMaxChars || ChatDefaultRecentMaxChars != 2000 {
		t.Errorf("chat.recent_max_chars default = %d, want 2000", cfg.Chat.RecentMaxChars)
	}
	neg := Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{Provider: "deepseek", APIKey: "sk-test"},
	}
	neg.Chat.RecentMaxChars = -1
	if err := validate(&neg); err != nil {
		t.Fatalf("validate negative: %v", err)
	}
	if neg.Chat.RecentMaxChars != -1 {
		t.Errorf("显式 <0 应保留不裁剪语义, got %d", neg.Chat.RecentMaxChars)
	}

	dst := Config{}
	merge(&dst, &Config{Chat: ChatConfig{RecentMaxChars: 3000}})
	if dst.Chat.RecentMaxChars != 3000 {
		t.Errorf("merge positive = %d, want 3000", dst.Chat.RecentMaxChars)
	}
	merge(&dst, &Config{Chat: ChatConfig{RecentMaxChars: -1}})
	if dst.Chat.RecentMaxChars != -1 {
		t.Errorf("merge negative = %d, want -1", dst.Chat.RecentMaxChars)
	}
	merge(&dst, &Config{})
	if dst.Chat.RecentMaxChars != -1 {
		t.Errorf("absent env must keep base, got %d", dst.Chat.RecentMaxChars)
	}
}

func TestMerge_ToolGovernanceFields(t *testing.T) {
	dst := Config{}
	merge(&dst, &Config{
		ToolProjection: ToolProjectionConfig{DefaultMaxChars: 12345},
		RawContents:    RawContentsConfig{PurgeAfterHours: 6, CleanupIntervalHours: 12, CleanupBatchRows: 100},
		WebTools:       WebToolsConfig{SearchCount: 3, MaxContentChars: 2000, SearchMaxChars: 3000, SearchSummaryMaxChars: 200, DailyLimit: -1},
		SubAgent:       SubAgentConfig{CompactionThresholdTokens: 33333, ReasoningEffort: "high"},
	})
	if dst.ToolProjection.DefaultMaxChars != 12345 {
		t.Errorf("tool_projection not merged: %+v", dst.ToolProjection)
	}
	if dst.RawContents.PurgeAfterHours != 6 || dst.RawContents.CleanupIntervalHours != 12 || dst.RawContents.CleanupBatchRows != 100 {
		t.Errorf("raw_contents not merged: %+v", dst.RawContents)
	}
	if dst.WebTools.SearchCount != 3 || dst.WebTools.MaxContentChars != 2000 || dst.WebTools.SearchMaxChars != 3000 ||
		dst.WebTools.SearchSummaryMaxChars != 200 || dst.WebTools.DailyLimit != -1 {
		t.Errorf("web_tools not merged: %+v", dst.WebTools)
	}
	if dst.SubAgent.CompactionThresholdTokens != 33333 {
		t.Errorf("subagent compaction threshold not merged: %+v", dst.SubAgent)
	}
	if dst.SubAgent.ReasoningEffort != "high" {
		t.Errorf("subagent reasoning_effort not merged: %+v", dst.SubAgent)
	}
}

func TestSubAgentReasoningEffort_DefaultMergeAndValidate(t *testing.T) {
	validBase := func() Config {
		return Config{
			DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
			LLM: LLMConfig{Provider: "deepseek", APIKey: "sk-test"},
		}
	}

	cfg := validBase()
	if err := validate(&cfg); err != nil {
		t.Fatalf("validate default: %v", err)
	}
	if cfg.SubAgent.ReasoningEffort != SubAgentDefaultReasoningEffort {
		t.Fatalf("default reasoning_effort=%q want %q", cfg.SubAgent.ReasoningEffort, SubAgentDefaultReasoningEffort)
	}

	// 环境配置显式覆盖 base；未配置时保持 base。
	dst := Config{SubAgent: SubAgentConfig{ReasoningEffort: "low"}}
	merge(&dst, &Config{SubAgent: SubAgentConfig{ReasoningEffort: "high"}})
	if dst.SubAgent.ReasoningEffort != "high" {
		t.Fatalf("merge override got %q want high", dst.SubAgent.ReasoningEffort)
	}
	merge(&dst, &Config{})
	if dst.SubAgent.ReasoningEffort != "high" {
		t.Fatalf("merge absent should keep high, got %q", dst.SubAgent.ReasoningEffort)
	}

	for _, tc := range []struct{ input, want string }{
		{"none", "none"},
		{"low", "low"},
		{"high", "high"},
		{"max", "max"},
		{" HIGH ", "high"},
		{"None", "none"},
	} {
		t.Run("valid_"+tc.input, func(t *testing.T) {
			c := validBase()
			c.SubAgent.ReasoningEffort = tc.input
			if err := validate(&c); err != nil {
				t.Fatalf("validate %q: %v", tc.input, err)
			}
			if c.SubAgent.ReasoningEffort != tc.want {
				t.Fatalf("normalized=%q want %q", c.SubAgent.ReasoningEffort, tc.want)
			}
			if got := c.SubAgent.EffectiveReasoningEffort(); got != tc.want {
				t.Fatalf("EffectiveReasoningEffort=%q want %q", got, tc.want)
			}
		})
	}

	for _, bad := range []string{"medium", "disabled", "minimal", "true"} {
		t.Run("invalid_"+bad, func(t *testing.T) {
			c := validBase()
			c.SubAgent.ReasoningEffort = bad
			err := validate(&c)
			if err == nil || !strings.Contains(err.Error(), "subagent.reasoning_effort") {
				t.Fatalf("invalid reasoning_effort %q should fail with field message, got %v", bad, err)
			}
		})
	}
}

func TestRawContentRetentionDays(t *testing.T) {
	c := Config{Archive: ArchiveConfig{AfterDays: 30}}
	if days, fallback := c.RawContentRetentionDays(); days != 30 || fallback {
		t.Errorf("got %d/%v, want 30/false", days, fallback)
	}
	for _, days := range []int{0, -1} {
		c.Archive.AfterDays = days
		if got, fallback := c.RawContentRetentionDays(); got != RawContentDefaultRetentionDays || !fallback {
			t.Errorf("archive.after_days=%d: got %d/%v, want 14/true", days, got, fallback)
		}
	}
}

func TestCompactionConfigEffectiveAndMerge(t *testing.T) {
	c := Config{}
	if got := c.Compaction.EffectiveThresholdTokens(); got != 150000 {
		t.Errorf("nil threshold should default 150000, got %d", got)
	}
	if c.Compaction.EffectiveKeepTokens() != CompactionDefaultKeepTokens || c.Compaction.EffectiveMaxOutputTokens() != CompactionDefaultMaxOutputTokens {
		t.Errorf("keep/max defaults wrong: %+v", c.Compaction)
	}
	if CompactionDefaultMaxOutputTokens != 32000 {
		t.Errorf("compaction max output default should align opencode 32000, got %d", CompactionDefaultMaxOutputTokens)
	}
	zero := 0
	c.Compaction.ThresholdTokens = &zero
	if got := c.Compaction.EffectiveThresholdTokens(); got != 0 {
		t.Errorf("explicit 0 should disable, got %d", got)
	}
	neg := -5
	c.Compaction.ThresholdTokens = &neg
	if got := c.Compaction.EffectiveThresholdTokens(); got != -5 {
		t.Errorf("explicit negative should disable, got %d", got)
	}

	dst := Config{}
	merge(&dst, &Config{Compaction: CompactionConfig{ThresholdTokens: &zero, KeepTokens: 100, MaxOutputTokens: 512}})
	if dst.Compaction.ThresholdTokens == nil || *dst.Compaction.ThresholdTokens != 0 || dst.Compaction.KeepTokens != 100 || dst.Compaction.MaxOutputTokens != 512 {
		t.Errorf("compaction merge wrong: %+v", dst.Compaction)
	}
}

func TestEffectiveCompactionThreshold_Clamp(t *testing.T) {
	th := 150000
	c := Config{Compaction: CompactionConfig{ThresholdTokens: &th}, LLM: LLMConfig{ContextWindow: 1000000, StrongContextWindow: 1000000}}
	if got, clamped := c.EffectiveCompactionThreshold(); got != 150000 || clamped {
		t.Errorf("no clamp expected, got %d/%v", got, clamped)
	}
	c.LLM.StrongContextWindow = 120000
	if got, clamped := c.EffectiveCompactionThreshold(); got != 120000-CompactionWindowReserveTokens || !clamped {
		t.Errorf("expected clamp to %d, got %d/%v", 120000-CompactionWindowReserveTokens, got, clamped)
	}
	c.LLM.StrongContextWindow = 0
	c.LLM.ContextWindow = 0
	if got, clamped := c.EffectiveCompactionThreshold(); got != 150000 || clamped {
		t.Errorf("unknown window should not clamp, got %d/%v", got, clamped)
	}
	c.Compaction.ThresholdTokens = &zeroInt
	if got, clamped := c.EffectiveCompactionThreshold(); got != 0 || clamped {
		t.Errorf("disabled threshold should stay 0, got %d/%v", got, clamped)
	}
}

var zeroInt = 0

func baseSubAgentCfg() *Config {
	cfg := &Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{Provider: "deepseek", APIKey: "sk-test"},
	}
	return cfg
}

func TestValidate_SubAgentBudgetLimits(t *testing.T) {
	t.Run("省略/0 取默认", func(t *testing.T) {
		cfg := baseSubAgentCfg()
		if err := validate(cfg); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if cfg.SubAgent.ExploreMaxIterations != 20 || cfg.SubAgent.ExploreTimeoutSeconds != 600 ||
			cfg.SubAgent.MaxIterationsLimit != 40 || cfg.SubAgent.TimeoutSecondsLimit != 1800 {
			t.Fatalf("defaults = %+v", cfg.SubAgent)
		}
	})
	t.Run("显式更大 limit 接受", func(t *testing.T) {
		cfg := baseSubAgentCfg()
		cfg.SubAgent.MaxIterationsLimit = 60
		cfg.SubAgent.TimeoutSecondsLimit = 3600
		if err := validate(cfg); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if cfg.SubAgent.MaxIterationsLimit != 60 || cfg.SubAgent.TimeoutSecondsLimit != 3600 {
			t.Fatalf("limits = %+v", cfg.SubAgent)
		}
	})
	for _, tc := range []struct {
		name    string
		mutate  func(c *SubAgentConfig)
		wantSub string
	}{
		{"explore_max_iterations 负值", func(c *SubAgentConfig) { c.ExploreMaxIterations = -1 }, "explore_max_iterations"},
		{"explore_timeout_seconds 负值", func(c *SubAgentConfig) { c.ExploreTimeoutSeconds = -1 }, "explore_timeout_seconds"},
		{"max_iterations_limit 负值", func(c *SubAgentConfig) { c.MaxIterationsLimit = -1 }, "max_iterations_limit"},
		{"timeout_seconds_limit 负值", func(c *SubAgentConfig) { c.TimeoutSecondsLimit = -1 }, "timeout_seconds_limit"},
		{"max_iterations_limit 小于默认值", func(c *SubAgentConfig) { c.ExploreMaxIterations = 20; c.MaxIterationsLimit = 19 }, "max_iterations_limit"},
		{"timeout_seconds_limit 小于默认值", func(c *SubAgentConfig) { c.ExploreTimeoutSeconds = 600; c.TimeoutSecondsLimit = 599 }, "timeout_seconds_limit"},
		{"默认值大于 limit", func(c *SubAgentConfig) { c.ExploreMaxIterations = 50; c.MaxIterationsLimit = 40 }, "max_iterations_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseSubAgentCfg()
			tc.mutate(&cfg.SubAgent)
			err := validate(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) || !strings.Contains(err.Error(), "limit") && !strings.Contains(err.Error(), "非法") {
				t.Fatalf("want error containing %q, got %v", tc.wantSub, err)
			}
		})
	}
}

func TestMerge_SubAgentBudgetLimits(t *testing.T) {
	dst := Config{SubAgent: SubAgentConfig{ExploreMaxIterations: 20, MaxIterationsLimit: 40, TimeoutSecondsLimit: 1800}}
	merge(&dst, &Config{SubAgent: SubAgentConfig{MaxIterationsLimit: 50, TimeoutSecondsLimit: 2400}})
	if dst.SubAgent.MaxIterationsLimit != 50 || dst.SubAgent.TimeoutSecondsLimit != 2400 {
		t.Fatalf("limits merge = %+v", dst.SubAgent)
	}
	merge(&dst, &Config{SubAgent: SubAgentConfig{MaxIterationsLimit: 0, TimeoutSecondsLimit: 0}})
	if dst.SubAgent.MaxIterationsLimit != 50 || dst.SubAgent.TimeoutSecondsLimit != 2400 {
		t.Fatalf("absent limits should keep dst: %+v", dst.SubAgent)
	}
}

func TestShippedConfig_SubAgentDefaultsAndDevOverride(t *testing.T) {
	t.Setenv("XHAN_CONF_DIR", "../../conf")
	t.Setenv("APP_ENV", "dev")
	for _, kv := range [][2]string{
		{"LLM_API_KEY", "sk-test"},
		{"EMBEDDING_API_KEY", "emb-test"},
		{"DOUBAO_VOICE_API_KEY", "voice-test"},
		{"XHAN_HELPER_DB_PASSWORD", "pw"},
		{"ALLOWED_USER", "alice"},
		{"XHAN_HELPER_ADMIN", "admin"},
	} {
		t.Setenv(kv[0], kv[1])
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load shipped config: %v", err)
	}
	sa := cfg.SubAgent
	if sa.ExploreMaxIterations != 20 || sa.ExploreTimeoutSeconds != 600 ||
		sa.MaxIterationsLimit != 40 || sa.TimeoutSecondsLimit != 1800 {
		t.Fatalf("shipped base+dev subagent = %+v", sa)
	}
	// 直接读 conf/config.yaml（不经 dev 覆盖）也应是新默认。
	baseCfg, err := loadFile("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if baseCfg.SubAgent.ExploreMaxIterations != 20 || baseCfg.SubAgent.ExploreTimeoutSeconds != 600 ||
		baseCfg.SubAgent.MaxIterationsLimit != 40 || baseCfg.SubAgent.TimeoutSecondsLimit != 1800 {
		t.Fatalf("shipped base subagent = %+v", baseCfg.SubAgent)
	}
	devCfg, err := loadFile("config.dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if devCfg.SubAgent.ExploreMaxIterations != 0 && devCfg.SubAgent.ExploreMaxIterations != 20 {
		t.Fatalf("config.dev.yaml explore_max_iterations = %d（应删覆盖或改为 20）", devCfg.SubAgent.ExploreMaxIterations)
	}
}
