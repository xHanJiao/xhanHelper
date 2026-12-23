package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const idleMinimalBase = `
server:
  port: 8080
  admin_users: [admin]
db:
  driver: sqlite
  database: /tmp/x.db
llm:
  provider: deepseek
  api_key: sk-test
  model: flash
  base_url: http://llm
`

func loadIdleTestConfig(t *testing.T, envChat string) (*Config, string) {
	t.Helper()
	dir := writeConf(t, "config.yaml", idleMinimalBase)
	if envChat != "" {
		writeConfForDir(t, dir, "config.dev.yaml", envChat)
	}
	t.Setenv("XHAN_CONF_DIR", dir)
	t.Setenv("APP_ENV", "dev")

	var buf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg, buf.String()
}

func TestIdlePostprocessConfig_DefaultAndPrecedence(t *testing.T) {
	// T-CFG-01: 未配新旧键 → 30，不打 deprecated 日志
	cfg, logs := loadIdleTestConfig(t, "")
	if cfg.Chat.IdlePostprocessMinutes != 30 {
		t.Fatalf("default idle minutes = %d, want 30", cfg.Chat.IdlePostprocessMinutes)
	}
	if strings.Contains(logs, "deprecated") {
		t.Fatalf("default load must not log deprecated: %s", logs)
	}
	// T-CFG-02: 新键优先（同时存在旧键）
	cfg, logs = loadIdleTestConfig(t, "chat:\n  idle_postprocess_minutes: 5\n  session_gap_minutes: 45\n")
	if cfg.Chat.IdlePostprocessMinutes != 5 {
		t.Fatalf("new key should win, got %d", cfg.Chat.IdlePostprocessMinutes)
	}
	if strings.Contains(logs, "deprecated") {
		t.Fatalf("new key set must not log deprecated: %s", logs)
	}
	// T-CFG-03: 仅旧键回退 45 + 一次 deprecated 日志
	cfg, logs = loadIdleTestConfig(t, "chat:\n  session_gap_minutes: 45\n")
	if cfg.Chat.IdlePostprocessMinutes != 45 {
		t.Fatalf("legacy fallback = %d, want 45", cfg.Chat.IdlePostprocessMinutes)
	}
	if strings.Count(logs, "session_gap_minutes is deprecated") != 1 {
		t.Fatalf("deprecated fallback should log exactly once, got: %s", logs)
	}
	// T-CFG-06: 非正值回退矩阵
	cases := []struct {
		name    string
		envChat string
		want    int
	}{
		{"zero_new_with_old", "chat:\n  idle_postprocess_minutes: 0\n  session_gap_minutes: 45\n", 45},
		{"negative_new_with_old", "chat:\n  idle_postprocess_minutes: -1\n  session_gap_minutes: 45\n", 45},
		{"zero_new_no_old", "chat:\n  idle_postprocess_minutes: 0\n", 30},
		{"negative_new_no_old", "chat:\n  idle_postprocess_minutes: -1\n", 30},
		{"positive_new_with_old", "chat:\n  idle_postprocess_minutes: 5\n  session_gap_minutes: 45\n", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := loadIdleTestConfig(t, tc.envChat)
			if cfg.Chat.IdlePostprocessMinutes != tc.want {
				t.Fatalf("idle minutes = %d, want %d", cfg.Chat.IdlePostprocessMinutes, tc.want)
			}
			if cfg.Chat.IdlePostprocessMinutes <= 0 {
				t.Fatalf("idle minutes must stay positive: %d", cfg.Chat.IdlePostprocessMinutes)
			}
		})
	}
}

func TestIdlePostprocessConfig_LegacyKeysLoadAndShippedFilesClean(t *testing.T) {
	// T-CFG-05: 旧窗口/摘要附着键仍可加载解析，业务不读、不报错
	cfg, _ := loadIdleTestConfig(t, `chat:
  history_rounds: 10
  max_window_rounds: 800
  recent_user_msgs: 3
  recent_max_chars: 2000
  summary_attach_count: 1
  summary_attach_max_days: 3
  summary_dedup_threshold: 0.85
`)
	if cfg.Chat.HistoryRounds != 10 || cfg.Chat.MaxWindowRounds != 800 || cfg.Chat.RecentMaxChars != 2000 {
		t.Fatalf("legacy keys should still parse: %+v", cfg.Chat)
	}
	if cfg.Chat.IdlePostprocessMinutes != 30 {
		t.Fatalf("legacy keys should not affect idle default: %d", cfg.Chat.IdlePostprocessMinutes)
	}

	// T-CFG-03 静态检查：所有 conf/config*.yaml 不含 session_gap_minutes 键行（注释行允许）
	confFiles, err := filepath.Glob("../../conf/config*.yaml")
	if err != nil || len(confFiles) == 0 {
		t.Fatalf("glob conf files: %v (%d)", err, len(confFiles))
	}
	keyLine := regexp.MustCompile(`(?m)^\s*session_gap_minutes\s*:`)
	for _, f := range confFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if keyLine.Match(data) {
			t.Fatalf("%s must not contain active session_gap_minutes key line", f)
		}
	}
}

func TestIdlePostprocessConfig_ShippedLoadNoDeprecatedLog(t *testing.T) {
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
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load shipped config: %v", err)
	}
	if cfg.Chat.IdlePostprocessMinutes != 30 {
		t.Fatalf("shipped idle minutes = %d, want 30", cfg.Chat.IdlePostprocessMinutes)
	}
	if strings.Contains(buf.String(), "session_gap_minutes") {
		t.Fatalf("shipped default config must not log deprecated fallback: %s", buf.String())
	}
}
