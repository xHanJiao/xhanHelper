package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func writeConf(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

const minimalBase = `
server:
  port: 8080
  admin_users: [admin]
db:
  driver: sqlite
  database: ${DB_PATH}
llm:
  provider: deepseek
  api_key: ${LLM_API_KEY}
  model: flash
  base_url: http://llm
`

func TestLoad_MergesEnvAndExpandsVars(t *testing.T) {
	dir := writeConf(t, "config.yaml", minimalBase)
	writeConfForDir(t, dir, "config.dev.yaml", "server:\n  port: 9090\nllm:\n  model: dev-model\n")
	t.Setenv("XHAN_CONF_DIR", dir)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_PATH", "/tmp/test.db")
	t.Setenv("LLM_API_KEY", "key-1")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 9090 || cfg.LLM.Model != "dev-model" {
		t.Fatalf("merge failed: %+v", cfg)
	}
	if cfg.DB.Database != "/tmp/test.db" || cfg.LLM.APIKey != "key-1" {
		t.Fatalf("env expansion failed: %+v", cfg)
	}
	if cfg.DB.DSN() != "/tmp/test.db" {
		t.Fatalf("sqlite DSN = %q", cfg.DB.DSN())
	}
}

func writeConfForDir(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestLoad_Errors(t *testing.T) {
	t.Setenv("XHAN_CONF_DIR", t.TempDir())
	t.Setenv("APP_ENV", "dev")
	if _, err := Load(); err == nil {
		t.Fatal("missing config.yaml must fail")
	}

	dir := writeConf(t, "config.yaml", minimalBase)
	t.Setenv("XHAN_CONF_DIR", dir)
	writeConfForDir(t, dir, "config.dev.yaml", "server: [bad")
	if _, err := Load(); err == nil {
		t.Fatal("invalid env yaml must fail")
	}

	dir = writeConf(t, "config.yaml", "server:\n  admin_users: [admin]\ndb:\n  driver: sqlite\n  database: /tmp/x\nllm:\n  provider: deepseek\n")
	t.Setenv("XHAN_CONF_DIR", dir)
	t.Setenv("APP_ENV", "dev")
	if _, err := Load(); err == nil {
		t.Fatal("missing llm api key must fail validation")
	}
}

func TestConfigHelpers(t *testing.T) {
	yes, no := true, false
	if (&ImageGenConfig{}).IsEnabled() || !(&ImageGenConfig{Enabled: &yes}).IsEnabled() || (&ImageGenConfig{Enabled: &no}).IsEnabled() {
		t.Fatal("ImageGenConfig.IsEnabled")
	}
	if (&LLMConfig{}).DebugPersist() || !(&LLMConfig{DebugPersistJSON: &yes}).DebugPersist() || (&LLMConfig{DebugPersistJSON: &no}).DebugPersist() {
		t.Fatal("LLMConfig.DebugPersist")
	}

	mysql := DBConfig{Driver: "mysql", User: "u", Password: "p", Host: "h", Port: 3306, Database: "d", Charset: "utf8"}
	if got := mysql.DSN(); got != "u:p@tcp(h:3306)/d?charset=utf8&parseTime=true" {
		t.Fatalf("mysql DSN = %q", got)
	}

	activity := &ActivityConfig{}
	if loc, err := activity.DayLocation(); err != nil || loc != nil {
		t.Fatalf("empty timezone = %v %v", loc, err)
	}
	activity.DayTimezone = "Asia/Shanghai"
	if loc, err := activity.DayLocation(); err != nil || loc == nil {
		t.Fatalf("valid timezone = %v %v", loc, err)
	}
	activity.DayTimezone = "Not/AZone"
	if _, err := activity.DayLocation(); err == nil {
		t.Fatal("invalid timezone must fail")
	}
}

func TestResolveEnvAndApplyOverrides(t *testing.T) {
	t.Setenv("XHAN_LLM_BASE_URL", "http://env-llm")
	t.Setenv("XHAN_LLM_MODEL", "env-model")
	t.Setenv("XHAN_EMBEDDING_BASE_URL", "http://env-embedding")
	t.Setenv("XHAN_EMBEDDING_MODEL", "embedding-model")
	t.Setenv("XHAN_EMBEDDING_API_KEY", "embedding-key")
	t.Setenv("XHAN_BACKUP_ENABLED", "true")
	t.Setenv("XHAN_BACKUP_DEST", "/backup")
	t.Setenv("XHAN_BACKUP_INTERVAL_DAYS", "3")
	t.Setenv("XHAN_BACKUP_DAILY_KEEP", "bad")
	t.Setenv("XHAN_BACKUP_WEEKLY_KEEP", "4")

	cfg := &Config{}
	cfg.LLM.BaseURL = "${XHAN_LLM_BASE_URL}"
	cfg.LLMBg.BaseURL = "bg"
	cfg.DB.Password = "${XHAN_BACKUP_DEST}"
	cfg.Server.LocalToken = "${XHAN_BACKUP_DEST}"
	resolveEnvVars(cfg)
	if cfg.LLM.BaseURL != "http://env-llm" || cfg.LLMBg.BaseURL != "http://env-llm" || cfg.LLM.Model != "env-model" {
		t.Fatalf("llm overrides = %+v", cfg.LLM)
	}
	if cfg.DB.Password != "/backup" || cfg.Server.LocalToken != "/backup" {
		t.Fatalf("env expansion = %+v", cfg)
	}
	if cfg.Embedding.BaseURL != "http://env-embedding" ||
		cfg.Embedding.Model != "embedding-model" ||
		cfg.Embedding.APIKey != "embedding-key" {
		t.Fatalf("embedding overrides = %+v", cfg.Embedding)
	}
	if !cfg.Backup.Enabled || cfg.Backup.Dest != "/backup" || cfg.Backup.IntervalDays != 3 || cfg.Backup.WeeklyKeep != 4 {
		t.Fatalf("backup overrides = %+v", cfg.Backup)
	}
	// 非法 XHAN_BACKUP_DAILY_KEEP 只记日志，保持默认值。
	if cfg.Backup.DailyKeep != 0 {
		t.Fatalf("invalid daily keep should be ignored, got %d", cfg.Backup.DailyKeep)
	}
}

func TestVoiceConfig(t *testing.T) {
	v := &VoiceConfig{}
	if v.Ready() {
		t.Fatal("empty voice should not be ready")
	}
	v.Enabled = true
	v.APIKey = "k"
	if !v.Ready() {
		t.Fatal("enabled+key should be ready")
	}
	dst := &VoiceConfig{}
	mergeVoice(dst, &VoiceConfig{Enabled: true, APIKey: "k", TTS: VoiceTTSConfig{Endpoint: "e", Speaker: "s"}})
	if !dst.Enabled || dst.APIKey != "k" || dst.TTS.Endpoint != "e" || dst.TTS.Speaker != "s" {
		t.Fatalf("mergeVoice = %+v", dst)
	}
}

// TestMerge_CopiesConfiguredFields 用反射把所有导出字段填成非零，覆盖 merge 的逐字段分支。
// merge 只负责「非零覆盖」，具体业务默认值由 validate/defaults 负责；这里只钉复制行为。
func TestMerge_CopiesConfiguredFields(t *testing.T) {
	src := &Config{}
	fillConfigNonZero(reflect.ValueOf(src).Elem())
	dst := &Config{}
	merge(dst, src)
	if dst.Server.Host != src.Server.Host || dst.Server.Port != src.Server.Port {
		t.Fatalf("server not merged: %+v", dst.Server)
	}
	if dst.DB.Driver != src.DB.Driver || dst.LLM.Model != src.LLM.Model {
		t.Fatalf("db/llm not merged: %+v %+v", dst.DB, dst.LLM)
	}
	if !reflect.DeepEqual(dst.SubAgent, src.SubAgent) {
		t.Fatalf("subagent not merged: %+v vs %+v", dst.SubAgent, src.SubAgent)
	}
	if dst.Retrieval.Memory != src.Retrieval.Memory {
		t.Fatalf("source weights not merged: %+v", dst.Retrieval.Memory)
	}
}

func fillConfigNonZero(v reflect.Value) {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillConfigNonZero(v.Elem())
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Now()))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanSet() {
				fillConfigNonZero(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.IsNil() {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		fillConfigNonZero(v.Index(0))
	case reflect.Map:
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		key := reflect.New(v.Type().Key()).Elem()
		fillConfigNonZero(key)
		val := reflect.New(v.Type().Elem()).Elem()
		fillConfigNonZero(val)
		v.SetMapIndex(key, val)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Interface:
		// 配置里没有需要填充的接口字段。
	}
}

func TestMergeVoiceAndDebugJSON(t *testing.T) {
	dst := &VoiceConfig{}
	src := &VoiceConfig{
		Enabled: true, APIKey: "k",
		TTS: VoiceTTSConfig{Endpoint: "e", ResourceID: "r", Speaker: "s", Format: "f"},
		ASR: VoiceASRConfig{Endpoint: "ae", ResourceID: "ar", Language: "zh"},
	}
	mergeVoice(dst, src)
	if dst.TTS.ResourceID != "r" || dst.TTS.Format != "f" || dst.ASR.Endpoint != "ae" || dst.ASR.Language != "zh" {
		t.Fatalf("mergeVoice = %+v", dst)
	}

	base := DebugJSONConfig{}
	mergeDebugJSON(&base, &DebugJSONConfig{})
	if base != (DebugJSONConfig{}) {
		t.Fatalf("empty debug json should not change base: %+v", base)
	}
	mergeDebugJSON(&base, &DebugJSONConfig{RetentionDays: 3, FlushIntervalMs: 2, MaxBytesPerFlush: 4})
	if base.RetentionDays != 3 || base.FlushIntervalMs != 2 || base.MaxBytesPerFlush != 4 {
		t.Fatalf("mergeDebugJSON = %+v", base)
	}
}
