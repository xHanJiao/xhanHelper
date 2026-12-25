package controller

import (
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

func TestBuildShellAuthorizationsNotice(t *testing.T) {
	raw := json.RawMessage(`[
		{"name":"vault-extract","path":"/Users/me/knowledge/.venv/bin/vault-extract","usage":"vault-extract <pdf> --vault <dir>\n第二行\u001b[31m"},
		{"name":"bad","path":"relative/path"},
		{"name":"","path":"/tmp/x"},
		"not-an-object",
		{"name":"second","path":"/opt/tool","usage":"<script>&\"'"}
	]`)
	got := buildShellAuthorizationsNotice(raw)
	wantParts := []string{
		"<shell_authorized_commands>",
		"- vault-extract (`/Users/me/knowledge/.venv/bin/vault-extract`)：vault-extract &lt;pdf&gt; --vault &lt;dir&gt; 第二行",
		"- second (`/opt/tool`)：&lt;script&gt;&amp;&#34;&#39;",
		"</shell_authorized_commands>",
	}
	for _, p := range wantParts {
		if !strings.Contains(got, p) {
			t.Errorf("notice missing %q\n%s", p, got)
		}
	}
	if strings.Contains(got, "relative/path") || strings.Contains(got, "\x1b") {
		t.Errorf("invalid entries / controls leaked: %q", got)
	}

	if got := buildShellAuthorizationsNotice(nil); got != "" {
		t.Errorf("nil -> %q", got)
	}
	if got := buildShellAuthorizationsNotice(json.RawMessage(`{"not":"array"}`)); got != "" {
		t.Errorf("object -> %q", got)
	}
	if got := buildShellAuthorizationsNotice(json.RawMessage(`[]`)); got != "" {
		t.Errorf("empty -> %q", got)
	}
}

func TestBuildChatModeNotice_PlanNeverInjectsAuthorizations(t *testing.T) {
	raw := json.RawMessage(`[{"name":"tool","path":"/opt/tool"}]`)
	if got := buildChatModeNotice(model.ConvModePlan, true, raw); got != planModeNotice {
		t.Fatalf("plan mode notice must not include authorizations: %q", got)
	}
	// work + 退出计划 + 授权清单：两者都在，退出提示在前
	got := buildChatModeNotice(model.ConvModeWork, true, raw)
	if !strings.HasPrefix(got, planExitNotice) || !strings.Contains(got, "<shell_authorized_commands>") {
		t.Fatalf("work notice missing planExit/auth: %q", got)
	}
	// work 无退出提示、空授权：空串
	if got := buildChatModeNotice(model.ConvModeWork, false, nil); got != "" {
		t.Fatalf("empty objective notice = %q", got)
	}
	// work 只有授权：只有授权块
	got = buildChatModeNotice(model.ConvModeWork, false, raw)
	if strings.Contains(got, planExitNotice) || !strings.Contains(got, "- tool (`/opt/tool`)") {
		t.Fatalf("work auth-only notice = %q", got)
	}
}

func TestBuildShellAuthorizationsNotice_CapsAt50(t *testing.T) {
	items := make([]map[string]string, 0, 55)
	for i := 0; i < 55; i++ {
		items = append(items, map[string]string{
			"name": "tool",
			"path": "/opt/tool",
		})
	}
	raw, _ := json.Marshal(items)
	got := buildShellAuthorizationsNotice(raw)
	if n := strings.Count(got, "- tool (`/opt/tool`)"); n != 50 {
		t.Fatalf("entries = %d want 50", n)
	}
}
