package config

import (
	"strings"
	"testing"
)

func baseValidCfg() *Config {
	return &Config{
		DB:  DBConfig{Driver: "sqlite", Database: "test.db"},
		LLM: LLMConfig{APIKey: "sk-test"},
	}
}

func TestArtifactOriginsDefaultsAndValidate(t *testing.T) {
	// 非 release：留空给开发默认（content.localhost ≠ localhost）
	cfg := baseValidCfg()
	if err := validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.Server.ContentOrigin != "http://content.localhost:8080" || cfg.Server.WebOrigin != "http://localhost:5173" {
		t.Fatalf("默认 origin 不对: %q %q", cfg.Server.ContentOrigin, cfg.Server.WebOrigin)
	}
	if cfg.Artifact.AllowScripts {
		t.Fatal("allow_scripts 默认必须为 false")
	}
	if cfg.Artifact.EffectiveJS(1) {
		t.Fatal("allow_scripts=false 时 v1 不应生效 JS")
	}

	// kill switch 语义：allow_scripts && policy_version >= 1
	on := ArtifactConfig{AllowScripts: true}
	if on.EffectiveJS(0) || on.EffectiveJS(1) != true || on.EffectiveJS(2) != true {
		t.Fatalf("EffectiveJS 口径不对")
	}

	// release：必填、https、host 不同、无路径/查询/用户信息
	badCases := []struct {
		name    string
		content string
		web     string
		want    string
	}{
		{"missing", "", "", "content_origin"},
		{"missing web", "https://content.xhanx.cn", "", "web_origin"},
		{"http in release", "http://content.xhanx.cn", "https://helper.xhanx.cn", "https"},
		{"http web in release", "https://content.xhanx.cn", "http://helper.xhanx.cn", "https"},
		{"same host different port", "https://xhanx.cn:8443", "https://xhanx.cn", "同 host"},
		{"same host", "https://xhanx.cn", "https://xhanx.cn", "同 host"},
		{"same host case", "https://XHANX.cn", "https://xhanx.cn", "同 host"},
		{"path", "https://content.xhanx.cn/a", "https://helper.xhanx.cn", "路径"},
		{"query", "https://content.xhanx.cn?x=1", "https://helper.xhanx.cn", "查询"},
		{"userinfo", "https://u:p@content.xhanx.cn", "https://helper.xhanx.cn", "用户信息"},
		{"relative", "content.xhanx.cn", "https://helper.xhanx.cn", "绝对 URL"},
	}
	for _, tc := range badCases {
		c := baseValidCfg()
		c.Server.Mode = "release"
		c.Server.ContentOrigin = tc.content
		c.Server.WebOrigin = tc.web
		err := validate(c)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: 应报含 %q 的错误，实际 %v", tc.name, tc.want, err)
		}
	}

	c := baseValidCfg()
	c.Server.Mode = "release"
	c.Server.ContentOrigin = "https://content.xhanx.cn/"
	c.Server.WebOrigin = "https://helper.xhanx.cn/"
	if err := validate(c); err != nil {
		t.Fatalf("合法 release origin 应通过: %v", err)
	}
	if c.Server.ContentOrigin != "https://content.xhanx.cn" || c.Server.WebOrigin != "https://helper.xhanx.cn" {
		t.Fatalf("尾部斜杠应规范化去掉: %q %q", c.Server.ContentOrigin, c.Server.WebOrigin)
	}

	// 非 release 显式同 host 也要拒绝
	c = baseValidCfg()
	c.Server.ContentOrigin = "http://localhost:8080"
	c.Server.WebOrigin = "http://localhost:5173"
	if err := validate(c); err == nil || !strings.Contains(err.Error(), "同 host") {
		t.Fatalf("开发环境同 host 也应拒绝: %v", err)
	}
}

func TestMergeArtifactConfig(t *testing.T) {
	base := Config{}
	base.Server.ContentOrigin = "https://content.xhanx.cn"
	base.Server.WebOrigin = "https://helper.xhanx.cn"
	merge(&base, &Config{})
	if base.Server.ContentOrigin != "https://content.xhanx.cn" || base.Server.WebOrigin != "https://helper.xhanx.cn" {
		t.Fatal("env 缺省不应覆盖 base origins")
	}
	env := Config{}
	env.Server.ContentOrigin = "http://content.localhost:8080"
	env.Server.WebOrigin = "http://localhost:5173"
	env.Artifact.AllowScripts = true
	merge(&base, &env)
	if base.Server.ContentOrigin != "http://content.localhost:8080" || base.Server.WebOrigin != "http://localhost:5173" {
		t.Fatalf("env origins 应覆盖: %q %q", base.Server.ContentOrigin, base.Server.WebOrigin)
	}
	if !base.Artifact.AllowScripts {
		t.Fatal("allow_scripts=true 应覆盖 base false")
	}
	// false 不会把 base true 压回去（默认即 false；kill switch 关只需改回配置默认）
	base2 := Config{}
	base2.Artifact.AllowScripts = true
	merge(&base2, &Config{})
	if !base2.Artifact.AllowScripts {
		t.Fatal("env 缺省不应覆盖 allow_scripts")
	}
}
