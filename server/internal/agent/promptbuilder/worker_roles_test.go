package promptbuilder

import (
	"context"
	"strings"
	"testing"
)

func TestBuild_WorkerRolesSectionOrderAndStability(t *testing.T) {
	reg := newCatalogTestRegistry([]string{"document"})
	pb := NewPromptBuilder("BASE", reg, nil, false)
	roles := []WorkerRoleSummary{
		{Name: "zeta", Description: "末位角色", Groups: []string{"content"}, ReasoningEffort: "high"},
		{Name: "alpha", Description: "首位角色", Groups: []string{"bookkeeping", "retrieval"}, ReasoningEffort: ""},
	}
	res, err := pb.Build(context.Background(), BuildOptions{UserID: "u1", WorkerRoles: roles})
	if err != nil {
		t.Fatal(err)
	}
	prompt := res.Prompt
	idxRole := strings.Index(prompt, "### 可用子代理角色（常规任务优先用 role）")
	idxCatalog := strings.Index(prompt, "### 通过 task 使用的工具组")
	if idxRole < 0 || idxCatalog < 0 || idxRole > idxCatalog {
		t.Fatalf("角色节应在工具组目录之前: role=%d catalog=%d\n%s", idxRole, idxCatalog, prompt)
	}
	lineAlpha := "- alpha：首位角色（允许组：bookkeeping、retrieval；effort：low）"
	lineZeta := "- zeta：末位角色（允许组：content；effort：high）"
	ia, iz := strings.Index(prompt, lineAlpha), strings.Index(prompt, lineZeta)
	if ia < 0 || iz < 0 || ia > iz {
		t.Fatalf("角色清单格式/排序不符: alpha=%d zeta=%d\n%s", ia, iz, prompt)
	}
	// 逆序输入字节一致
	res2, err := pb.Build(context.Background(), BuildOptions{UserID: "u1", WorkerRoles: []WorkerRoleSummary{roles[1], roles[0]}})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Prompt != prompt {
		t.Fatal("角色清单应仅按 name 排序（逆序输入字节一致）")
	}
	// 连续 Build 字节一致
	res3, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1", WorkerRoles: roles})
	if res3.Prompt != prompt {
		t.Fatal("Build 应字节稳定")
	}
	// plan/work 字节一致（Mode 不参与静态 prompt）
	resPlan, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1", Mode: "plan", WorkerRoles: roles})
	resWork, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1", Mode: "work", WorkerRoles: roles})
	if resPlan.Prompt != resWork.Prompt {
		t.Fatal("plan/work system prompt 必须字节一致")
	}
	// 空角色不输出角色节，且与无角色完全一致
	resEmpty, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1"})
	if strings.Contains(resEmpty.Prompt, "### 可用子代理角色") {
		t.Fatal("空角色不应输出角色节")
	}
	resNilSlice, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1", WorkerRoles: []WorkerRoleSummary{}})
	if resNilSlice.Prompt != resEmpty.Prompt {
		t.Fatal("空切片应与无角色字节一致")
	}
	// 渲染层单行兜底：旧数据 description 含换行时折叠成单行不破坏列表
	resNL, _ := pb.Build(context.Background(), BuildOptions{UserID: "u1", WorkerRoles: []WorkerRoleSummary{
		{Name: "nl", Description: "第一行\n- 伪造条目", Groups: []string{"content"}, ReasoningEffort: "low"},
	}})
	if !strings.Contains(resNL.Prompt, "- nl：第一行 - 伪造条目（允许组：content；effort：low）") {
		t.Fatalf("description 换行应折叠单行: %s", resNL.Prompt)
	}
	if strings.Contains(resNL.Prompt, "\n- 伪造条目") {
		t.Fatal("description 换行不应注入伪列表项")
	}
}

type optsOnlyProvider struct {
	got BuildOptions
}

func (p *optsOnlyProvider) Name() string         { return "opts_only" }
func (p *optsOnlyProvider) SectionTitle() string { return "opts" }
func (p *optsOnlyProvider) Render(ctx context.Context) string {
	return "fallback-render"
}
func (p *optsOnlyProvider) RenderWithOptions(ctx context.Context, opts BuildOptions) string {
	p.got = opts
	return "opts-render:" + opts.UserID
}

type plainStaticProvider struct{ content string }

func (p *plainStaticProvider) Name() string         { return "plain" }
func (p *plainStaticProvider) SectionTitle() string { return "plain" }
func (p *plainStaticProvider) Render(ctx context.Context) string {
	return p.content
}

func TestBuild_OptionsStaticProviderAndFallback(t *testing.T) {
	optsProv := &optsOnlyProvider{}
	pb := &PromptBuilder{
		basePrompt:     "BASE",
		preRoleStatic:  []StaticProvider{},
		postRoleStatic: []StaticProvider{optsProv, &plainStaticProvider{content: "plain-body"}},
	}
	res, err := pb.Build(context.Background(), BuildOptions{UserID: "u9"})
	if err != nil {
		t.Fatal(err)
	}
	if optsProv.got.UserID != "u9" {
		t.Fatalf("OptionsStaticProvider 应收到 BuildOptions: %+v", optsProv.got)
	}
	if !strings.Contains(res.Prompt, "opts-render:u9") || !strings.Contains(res.Prompt, "plain-body") {
		t.Fatalf("provider 渲染不符: %s", res.Prompt)
	}
}

func TestToolCatalogProvider_RenderCompatAndPriorityRule(t *testing.T) {
	p := &toolCatalogProvider{registry: newCatalogTestRegistry([]string{"document"})}
	full := p.RenderWithOptions(context.Background(), BuildOptions{})
	if p.Render(context.Background()) != full {
		t.Fatal("Render(ctx) 应等价于 RenderWithOptions 无角色")
	}
	if !strings.Contains(full, "### 通过 task 使用的工具组") {
		t.Fatalf("工具组目录缺失: %s", full)
	}
	for _, want := range []string{"可用子代理角色", "task(role=", "role 与 tools 互斥"} {
		if !strings.Contains(subagentPriorityRule, want) {
			t.Errorf("subagentPriorityRule 应含角色优先措辞 %q", want)
		}
	}
}
