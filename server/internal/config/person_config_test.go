package config

import (
	"strings"
	"testing"

	"xhan-helper/internal/agent/ctxresource"
)

func fullCustomPersonConfig() PersonConfig {
	return PersonConfig{
		LoopMaxIterations:    3,
		TopicDedupeSim:       0.5,
		MaxCards:             2,
		MaxCandidates:        1,
		InjectFacts:          1,
		InjectBudgetChars:    100,
		FactQuoteMaxChars:    50,
		SummaryMaxRunes:      500,
		SummaryMinChars:      100,
		SummaryInputFacts:    5,
		SummaryInputMaxRunes: 1000,
		CoreRelationsMax:     3,
		FactsPageSize:        10,
		MaxSnapshotPeople:    4,
	}
}

func TestPersonConfig_DefaultsAndSchemaConstants(t *testing.T) {
	d := DefaultPersonConfig()
	want := PersonConfig{
		LoopMaxIterations:    8,
		TopicDedupeSim:       0.85,
		MaxCards:             5,
		MaxCandidates:        3,
		InjectFacts:          3,
		InjectBudgetChars:    6000,
		FactQuoteMaxChars:    200,
		SummaryMaxRunes:      1200,
		SummaryMinChars:      200,
		SummaryInputFacts:    30,
		SummaryInputMaxRunes: 8000,
		CoreRelationsMax:     12,
		FactsPageSize:        20,
		MaxSnapshotPeople:    8,
	}
	if d != want {
		t.Fatalf("defaults = %+v, want %+v", d, want)
	}
	var zero PersonConfig
	if err := applyPersonDefaults(&zero); err != nil {
		t.Fatalf("apply defaults: %v", err)
	}
	if zero != want {
		t.Fatalf("zero defaults = %+v, want %+v", zero, want)
	}
	// 非零自定义值不被默认值覆盖。
	custom := fullCustomPersonConfig()
	if err := applyPersonDefaults(&custom); err != nil {
		t.Fatalf("apply custom: %v", err)
	}
	if custom != fullCustomPersonConfig() {
		t.Fatalf("custom values overwritten: %+v", custom)
	}
	// schema 硬上限常量与 ctxresource 校验常量同值。
	if PersonSchemaSummaryMaxRunes != 4000 || PersonSchemaFactQuoteMaxRunes != 2000 || PersonSchemaFactsPageSizeMax != 50 {
		t.Fatalf("schema constants = %d/%d/%d", PersonSchemaSummaryMaxRunes, PersonSchemaFactQuoteMaxRunes, PersonSchemaFactsPageSizeMax)
	}
	if PersonSchemaSummaryMaxRunes != ctxresource.SchemaSummaryMaxRunes ||
		PersonSchemaFactQuoteMaxRunes != ctxresource.SchemaFactQuoteMaxRunes {
		t.Fatalf("config schema constants drift from ctxresource: %d/%d vs %d/%d",
			PersonSchemaSummaryMaxRunes, PersonSchemaFactQuoteMaxRunes,
			ctxresource.SchemaSummaryMaxRunes, ctxresource.SchemaFactQuoteMaxRunes)
	}
}

func TestPersonConfig_ApplyDefaultsRejectsInvalid(t *testing.T) {
	negCases := []struct {
		key string
		mut func(*PersonConfig)
	}{
		{"loop_max_iterations", func(c *PersonConfig) { c.LoopMaxIterations = -1 }},
		{"max_cards", func(c *PersonConfig) { c.MaxCards = -1 }},
		{"max_candidates", func(c *PersonConfig) { c.MaxCandidates = -1 }},
		{"inject_facts", func(c *PersonConfig) { c.InjectFacts = -1 }},
		{"inject_budget_chars", func(c *PersonConfig) { c.InjectBudgetChars = -1 }},
		{"fact_quote_max_chars", func(c *PersonConfig) { c.FactQuoteMaxChars = -1 }},
		{"summary_max_runes", func(c *PersonConfig) { c.SummaryMaxRunes = -1 }},
		{"summary_min_chars", func(c *PersonConfig) { c.SummaryMinChars = -1 }},
		{"summary_input_facts", func(c *PersonConfig) { c.SummaryInputFacts = -1 }},
		{"summary_input_max_runes", func(c *PersonConfig) { c.SummaryInputMaxRunes = -1 }},
		{"core_relations_max", func(c *PersonConfig) { c.CoreRelationsMax = -1 }},
		{"facts_page_size", func(c *PersonConfig) { c.FactsPageSize = -1 }},
		{"max_snapshot_people", func(c *PersonConfig) { c.MaxSnapshotPeople = -1 }},
	}
	for _, tc := range negCases {
		t.Run("negative_"+tc.key, func(t *testing.T) {
			var c PersonConfig
			tc.mut(&c)
			err := applyPersonDefaults(&c)
			if err == nil || !strings.Contains(err.Error(), "person."+tc.key) {
				t.Fatalf("err = %v, want contains person.%s", err, tc.key)
			}
		})
	}
	invalid := []struct {
		name string
		mut  func(*PersonConfig)
		want string
	}{
		{"sim negative", func(c *PersonConfig) { c.TopicDedupeSim = -0.1 }, "person.topic_dedupe_sim"},
		{"sim above one", func(c *PersonConfig) { c.TopicDedupeSim = 1.0001 }, "person.topic_dedupe_sim"},
		{"min gt max", func(c *PersonConfig) {
			c.SummaryMaxRunes = 500
			c.SummaryMinChars = 501
		}, "person.summary_min_chars"},
		{"summary max above schema", func(c *PersonConfig) { c.SummaryMaxRunes = PersonSchemaSummaryMaxRunes + 1 }, "person.summary_max_runes"},
		{"fact quote above schema", func(c *PersonConfig) { c.FactQuoteMaxChars = PersonSchemaFactQuoteMaxRunes + 1 }, "person.fact_quote_max_chars"},
		{"facts page above schema", func(c *PersonConfig) { c.FactsPageSize = PersonSchemaFactsPageSizeMax + 1 }, "person.facts_page_size"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			var c PersonConfig
			tc.mut(&c)
			err := applyPersonDefaults(&c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
	// 合法边界：全部正数、sim=1、min<=max、schema 上限等号。
	edge := PersonConfig{
		LoopMaxIterations:    1,
		TopicDedupeSim:       1,
		MaxCards:             1,
		MaxCandidates:        1,
		InjectFacts:          1,
		InjectBudgetChars:    1,
		FactQuoteMaxChars:    PersonSchemaFactQuoteMaxRunes,
		SummaryMaxRunes:      PersonSchemaSummaryMaxRunes,
		SummaryMinChars:      PersonSchemaSummaryMaxRunes,
		SummaryInputFacts:    1,
		SummaryInputMaxRunes: 1,
		CoreRelationsMax:     1,
		FactsPageSize:        PersonSchemaFactsPageSizeMax,
		MaxSnapshotPeople:    1,
	}
	if err := applyPersonDefaults(&edge); err != nil {
		t.Fatalf("legal boundary rejected: %v", err)
	}
	if edge.TopicDedupeSim != 1 || edge.SummaryMaxRunes != 4000 || edge.FactsPageSize != 50 {
		t.Fatalf("legal boundary mutated: %+v", edge)
	}
	tinySim := PersonConfig{TopicDedupeSim: 0.0001}
	if err := applyPersonDefaults(&tinySim); err != nil {
		t.Fatalf("tiny positive sim rejected: %v", err)
	}
}

func TestValidate_PersonConfigErrors(t *testing.T) {
	cfg := baseSubAgentCfg()
	if err := validate(cfg); err != nil {
		t.Fatalf("validate defaults: %v", err)
	}
	if cfg.Person != DefaultPersonConfig() {
		t.Fatalf("validate did not apply person defaults: %+v", cfg.Person)
	}
	bad := baseSubAgentCfg()
	bad.Person.FactsPageSize = 51
	if err := validate(bad); err == nil || !strings.Contains(err.Error(), "person.facts_page_size") {
		t.Fatalf("validate invalid person err = %v", err)
	}
}

func TestPersonConfig_EffectiveAndMerge(t *testing.T) {
	d := DefaultPersonConfig()
	if got := (PersonConfig{}).Effective(); got != d {
		t.Fatalf("zero effective = %+v, want defaults %+v", got, d)
	}
	partial := PersonConfig{MaxCards: 2, SummaryMinChars: 100, MaxSnapshotPeople: 3}
	eff := partial.Effective()
	if eff.MaxCards != 2 || eff.SummaryMinChars != 100 || eff.MaxSnapshotPeople != 3 {
		t.Fatalf("partial overrides lost: %+v", eff)
	}
	if eff.LoopMaxIterations != d.LoopMaxIterations || eff.TopicDedupeSim != d.TopicDedupeSim ||
		eff.MaxCandidates != d.MaxCandidates || eff.InjectFacts != d.InjectFacts ||
		eff.InjectBudgetChars != d.InjectBudgetChars || eff.FactQuoteMaxChars != d.FactQuoteMaxChars ||
		eff.SummaryMaxRunes != d.SummaryMaxRunes || eff.SummaryInputFacts != d.SummaryInputFacts ||
		eff.SummaryInputMaxRunes != d.SummaryInputMaxRunes || eff.CoreRelationsMax != d.CoreRelationsMax ||
		eff.FactsPageSize != d.FactsPageSize {
		t.Fatalf("missing defaults in effective: %+v", eff)
	}
	// 全字段覆盖（含 float）走 mergePersonConfig。
	dst := DefaultPersonConfig()
	src := fullCustomPersonConfig()
	mergePersonConfig(&dst, &src)
	if dst != fullCustomPersonConfig() {
		t.Fatalf("mergePersonConfig full override wrong: %+v", dst)
	}
	// 零值 src 不覆盖。
	before := dst
	mergePersonConfig(&dst, &PersonConfig{})
	if dst != before {
		t.Fatalf("zero src must not override: %+v", dst)
	}
	// 顶层 merge 只覆盖非零字段。
	cfgDst := &Config{Person: DefaultPersonConfig()}
	merge(cfgDst, &Config{Person: PersonConfig{MaxCards: 4, FactsPageSize: 10, MaxSnapshotPeople: 2}})
	if cfgDst.Person.MaxCards != 4 || cfgDst.Person.FactsPageSize != 10 || cfgDst.Person.MaxSnapshotPeople != 2 {
		t.Fatalf("top-level merge override wrong: %+v", cfgDst.Person)
	}
	if cfgDst.Person.InjectFacts != PersonDefaultInjectFacts || cfgDst.Person.TopicDedupeSim != PersonDefaultTopicDedupeSim {
		t.Fatalf("top-level merge clobbered defaults: %+v", cfgDst.Person)
	}
	// 全字段 merge 经顶层 merge 同样生效。
	fullDst := &Config{}
	fullSrc := &Config{Person: fullCustomPersonConfig()}
	merge(fullDst, fullSrc)
	if fullDst.Person != fullCustomPersonConfig() {
		t.Fatalf("top-level merge all person fields wrong: %+v", fullDst.Person)
	}
}

func TestPersonConfig_YAMLLoadMergeAndEnvOverride(t *testing.T) {
	base := minimalBase + `
person:
  loop_max_iterations: 6
  topic_dedupe_sim: 0.7
  max_cards: 4
  inject_facts: 2
  facts_page_size: 10
  max_snapshot_people: 0
`
	dir := writeConf(t, "config.yaml", base)
	writeConfForDir(t, dir, "config.dev.yaml", `
person:
  max_cards: 2
  core_relations_max: 5
`)
	t.Setenv("XHAN_CONF_DIR", dir)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_PATH", "/tmp/person-test.db")
	t.Setenv("LLM_API_KEY", "key-1")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := cfg.Person
	if p.LoopMaxIterations != 6 || p.TopicDedupeSim != 0.7 || p.InjectFacts != 2 || p.FactsPageSize != 10 {
		t.Fatalf("base person fields wrong: %+v", p)
	}
	if p.MaxCards != 2 || p.CoreRelationsMax != 5 {
		t.Fatalf("env yaml override wrong: %+v", p)
	}
	// 缺省字段（含显式 0 的 max_snapshot_people）回落默认。
	if p.MaxCandidates != 3 || p.InjectBudgetChars != 6000 || p.FactQuoteMaxChars != 200 ||
		p.SummaryMaxRunes != 1200 || p.SummaryMinChars != 200 || p.SummaryInputFacts != 30 ||
		p.SummaryInputMaxRunes != 8000 || p.MaxSnapshotPeople != 8 {
		t.Fatalf("omitted person fields should use defaults: %+v", p)
	}

	// 非法 env 覆盖触发校验失败。
	badDir := writeConf(t, "config.yaml", minimalBase)
	writeConfForDir(t, badDir, "config.dev.yaml", "person:\n  facts_page_size: 51\n")
	t.Setenv("XHAN_CONF_DIR", badDir)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "person.facts_page_size") {
		t.Fatalf("invalid person override err = %v", err)
	}
}

func TestShippedConfig_PersonDefaultsMatchConfigYAML(t *testing.T) {
	t.Setenv("XHAN_CONF_DIR", "../../conf")
	baseCfg, err := loadFile("config.yaml")
	if err != nil {
		t.Fatalf("load shipped base: %v", err)
	}
	if baseCfg.Person != DefaultPersonConfig() {
		t.Fatalf("conf/config.yaml person = %+v, want defaults %+v", baseCfg.Person, DefaultPersonConfig())
	}
	// 走完整 Load（base + dev 无 person 覆盖）后仍是同一份默认值。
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
	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load shipped config: %v", err)
	}
	if loaded.Person != DefaultPersonConfig() {
		t.Fatalf("shipped loaded person = %+v, want defaults %+v", loaded.Person, DefaultPersonConfig())
	}
}
