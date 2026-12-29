package llmcost

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// llmcostLocalNames 返回该文件引用 llmcost 包时使用的本地名（含别名导入/包内未限定调用 ""）。
func llmcostLocalNames(file *ast.File) (map[string]bool, error) {
	names := map[string]bool{}
	if file.Name.Name == "llmcost" {
		names[""] = true
	}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		if p != "xhan-helper/internal/llmcost" {
			continue
		}
		if imp.Name != nil {
			switch imp.Name.Name {
			case "_":
				continue
			case ".":
				names[""] = true
			default:
				names[imp.Name.Name] = true
			}
			continue
		}
		names["llmcost"] = true
	}
	return names, nil
}

// subConstArg 解析 WithScenario 第二参为 llmcost.Sub* 常量名（兼容别名导入与包内未限定写法）。
func subConstArg(arg ast.Expr, names map[string]bool) (string, bool) {
	switch a := arg.(type) {
	case *ast.SelectorExpr:
		id, ok := a.X.(*ast.Ident)
		if !ok || id.Name == "" || !names[id.Name] {
			return "", false
		}
		return a.Sel.Name, true
	case *ast.Ident:
		if !names[""] {
			return "", false
		}
		return a.Name, true
	}
	return "", false
}

// subConsts 子场景常量标识符 → 值（与 types.go 的 AllSubCategories 一一对应）。
var subConsts = map[string]string{
	"SubReActLoop": SubReActLoop, "SubVerify": SubVerify, "SubTitle": SubTitle,
	"SubSubAgentRun": SubSubAgentRun, "SubAnnotationReply": SubAnnotationReply, "SubCompaction": SubCompaction,
	"SubEventAssemble": SubEventAssemble, "SubProfileExtract": SubProfileExtract,
	"SubProfileColdStart": SubProfileColdStart, "SubProfileRewrite": SubProfileRewrite,
	"SubSummary": SubSummary, "SubImageDescribe": SubImageDescribe,
	"SubThemeDiscoverConv": SubThemeDiscoverConv, "SubThemeDiscoverStats": SubThemeDiscoverStats,
	"SubThemeAnalyze": SubThemeAnalyze, "SubStateVerify": SubStateVerify, "SubStateUpdate": SubStateUpdate,
	"SubReminderGen": SubReminderGen, "SubRecordMemory": SubRecordMemory, "SubShellExplain": SubShellExplain,
	"SubAgentSummary": SubAgentSummary, "SubEvalPreLabel": SubEvalPreLabel,
	"SubRecordPerson": SubRecordPerson, "SubPersonBuild": SubPersonBuild,
}

// llmCallSite — 生产代码里的一次 LLM 调用点（file + 外层函数 + selector + 次数）。
type llmCallSite struct {
	File string
	Func string
	Sel  string
	Kind string // turn | background | excluded | shared
}

// llmCallGold 生产代码里的全部 Chat/ChatSync/ChatWithRawJSON 调用点。
// 新增调用点必须归类：turn（本轮归属）/ background / excluded / shared（infra 包装器或共享执行器）。
var llmCallGold = []llmCallSite{
	// infra 包装器（透传/装饰，不直接决定场景归属）
	{"internal/llm/retry.go", "Chat", "Chat", "shared"},
	{"internal/llm/retry.go", "ChatWithRawJSON", "ChatWithRawJSON", "shared"},
	{"internal/llm/retry.go", "ChatSync", "ChatSync", "shared"},
	{"internal/llm/temperature.go", "Chat", "Chat", "shared"},
	{"internal/llm/temperature.go", "ChatSync", "ChatSync", "shared"},
	{"internal/llm/temperature.go", "ChatWithRawJSON", "ChatWithRawJSON", "shared"},
	{"internal/llmcost/decorator.go", "Chat", "Chat", "shared"},
	{"internal/llmcost/decorator.go", "ChatSync", "ChatSync", "shared"},
	{"internal/llmcost/decorator.go", "ChatWithRawJSON", "ChatWithRawJSON", "shared"},
	{"internal/llmcost/io_audit.go", "Chat", "Chat", "shared"},
	{"internal/llmcost/io_audit.go", "ChatWithRawJSON", "ChatWithRawJSON", "shared"},
	{"internal/llmcost/io_audit.go", "ChatSync", "ChatSync", "shared"},
	// 共享执行器（被多类场景复用，场景由调用方 ctx 决定）
	{"internal/agent/mini_react.go", "Run", "ChatSync", "shared"},
	{"internal/agent/mini_react.go", "runForcedFinishRound", "ChatSync", "shared"},
	// 本轮归属（turn）
	{"internal/agent/orchestrator_react.go", "runOneRound", "Chat", "turn"},
	{"internal/agent/orchestrator_verify.go", "verifyAndMaybeRetry", "ChatSync", "turn"},
	{"internal/agent/topic_namer.go", "nameTopic", "ChatSync", "turn"}, // 经 record_memory 继承
	{"internal/tool/reminder.go", "generateContent", "ChatSync", "turn"},
	{"internal/agent/person_loop_summary.go", "callPersonSummaryLLM", "ChatSync", "turn"},
	// 后台 / 管理（background）
	{"internal/agent/profile_worker.go", "chatExtractWithQuotaRetry", "ChatSync", "background"},
	{"internal/agent/image_describer.go", "Describe", "ChatSync", "background"},
	{"internal/agent/profile_consolidate.go", "callLLM", "ChatSync", "background"},
	{"internal/controller/agent.go", "generateSummary", "ChatSync", "background"},
	{"internal/controller/shell_explain.go", "Explain", "ChatSync", "background"},
	{"internal/agent/person_build.go", "callSeedLLM", "ChatSync", "background"},
	{"internal/agent/person_build_discover.go", "callDiscoverLLM", "ChatSync", "background"},
	{"internal/agent/person_build_discover.go", "callDiscoverAdjudicateLLM", "ChatSync", "background"},
	{"cmd/person-build/main.go", "Chat", "Chat", "shared"},
	{"cmd/person-build/main.go", "ChatSync", "ChatSync", "shared"},
	{"cmd/person-build/main.go", "ChatWithRawJSON", "ChatWithRawJSON", "shared"},
	// 明确排除本轮归属（excluded）
	{"internal/agent/orchestrator.go", "GenerateTitle", "ChatSync", "excluded"},
	{"internal/agent/compaction.go", "generateCompactionSummary", "ChatSync", "excluded"},
}

// goldCounts 覆盖非 1 次的 gold 调用点（其余默认 1 次）。
var goldCounts = map[string]int{
	"internal/agent/mini_react.go|Run|ChatSync": 3,
}

var detachWhitelist = map[string]bool{
	"internal/agent/compaction.go":       true,
	"internal/agent/compaction_flow.go":  true,
	"internal/agent/orchestrator.go":     true,
	"internal/agent/annotation_reply.go": true,
}

func TestScenarioStaticScan(t *testing.T) {
	serverRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goFiles := []string{}
	for _, root := range []string{filepath.Join(serverRoot, "internal"), filepath.Join(serverRoot, "cmd")} {
		if _, statErr := os.Stat(root); statErr != nil {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			goFiles = append(goFiles, path)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(goFiles)

	fset := token.NewFileSet()
	actual := map[string]int{}
	withScenarioSubs := []string{}
	withScenarioBad := []string{}
	detachFiles := map[string]bool{}

	for _, path := range goFiles {
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		rel, relErr := filepath.Rel(serverRoot, path)
		if relErr != nil {
			t.Fatal(relErr)
		}
		rel = filepath.ToSlash(rel)
		localNames, namesErr := llmcostLocalNames(file)
		if namesErr != nil {
			t.Fatalf("resolve imports %s: %v", rel, namesErr)
		}
		scan := func(node ast.Node, funcName string) {
			ast.Inspect(node, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, isSel := call.Fun.(*ast.SelectorExpr)
				if isSel {
					switch sel.Sel.Name {
					case "Chat", "ChatSync", "ChatWithRawJSON":
						key := rel + "|" + funcName + "|" + sel.Sel.Name
						actual[key]++
					}
				}
				callName := ""
				isLLMCostCall := false
				if isSel {
					callName = sel.Sel.Name
					if id, ok := sel.X.(*ast.Ident); ok && id.Name != "" && localNames[id.Name] {
						isLLMCostCall = true
					}
				} else if id, ok := call.Fun.(*ast.Ident); ok && localNames[""] {
					callName = id.Name
					isLLMCostCall = true
				}
				if !isLLMCostCall {
					return true
				}
				switch callName {
				case "WithScenario":
					if len(call.Args) != 3 {
						withScenarioBad = append(withScenarioBad, rel+":"+funcName+" args != 3")
						return true
					}
					constName, ok := subConstArg(call.Args[1], localNames)
					if !ok {
						withScenarioBad = append(withScenarioBad, rel+":"+funcName+" second arg is not a llmcost sub const")
						return true
					}
					val, ok := subConsts[constName]
					if !ok {
						withScenarioBad = append(withScenarioBad, rel+":"+funcName+" unregistered sub const: "+constName)
						return true
					}
					if _, ok := scenarioRegistry[val]; !ok {
						withScenarioBad = append(withScenarioBad, rel+":"+funcName+" const not in registry: "+constName)
						return true
					}
					withScenarioSubs = append(withScenarioSubs, val)
				case "DetachTurnAnchor":
					detachFiles[rel] = true
				}
				return true
			})
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body != nil {
					scan(fn.Body, fn.Name.Name)
				}
				continue
			}
			// 包级变量初始化等非函数声明中的调用也要纳入扫描
			scan(decl, "<package>")
		}
	}

	// ① LLM 调用点与 gold list 精确一致（file + 外层函数 + selector + 次数）
	gold := map[string]llmCallSite{}
	for _, g := range llmCallGold {
		key := g.File + "|" + g.Func + "|" + g.Sel
		if _, dup := gold[key]; dup {
			t.Fatalf("duplicate gold entry: %s", key)
		}
		switch g.Kind {
		case "turn", "background", "excluded", "shared":
		default:
			t.Fatalf("invalid gold kind %q for %s", g.Kind, key)
		}
		gold[key] = g
	}
	for key, count := range actual {
		g, ok := gold[key]
		if !ok {
			t.Errorf("新增/未归类 LLM 调用点: %s（%d 次）— 请在 scenario_scan_test.go 归类", key, count)
			continue
		}
		want := goldCounts[key]
		if want == 0 {
			want = 1
		}
		if count != want {
			t.Errorf("LLM 调用点 %s 次数=%d，gold 期望 %d（%s）；请更新 gold list", key, count, want, g.Kind)
		}
	}
	for key, g := range gold {
		if actual[key] == 0 {
			t.Errorf("gold LLM 调用点已不存在: %s (%s)", key, g.Kind)
		}
	}

	// ② WithScenario 第二参必须是已登记 llmcost.Sub* 常量
	for _, bad := range withScenarioBad {
		t.Errorf("WithScenario 调用不规范: %s", bad)
	}
	if len(withScenarioSubs) == 0 {
		t.Fatal("未扫描到任何 WithScenario 调用点")
	}

	// ③ DetachTurnAnchor 调用点白名单
	for f := range detachFiles {
		if !detachWhitelist[f] {
			t.Errorf("DetachTurnAnchor 调用点不在白名单: %s", f)
		}
	}
	if len(detachFiles) == 0 {
		t.Fatal("未扫描到任何 DetachTurnAnchor 调用点")
	}

	// ④ 已登记但无人用的场景（历史上线前的子类）：显式列出，新增/变动需人工确认
	used := map[string]bool{}
	for _, sub := range withScenarioSubs {
		used[sub] = true
	}
	unused := []string{}
	for sub := range scenarioRegistry {
		if !used[sub] {
			unused = append(unused, sub)
		}
	}
	sort.Strings(unused)
	wantUnused := []string{
		SubEvalPreLabel, SubStateUpdate, SubStateVerify, SubSummary,
		SubThemeAnalyze, SubThemeDiscoverConv, SubThemeDiscoverStats,
	}
	sort.Strings(wantUnused)
	if strings.Join(unused, ",") != strings.Join(wantUnused, ",") {
		t.Errorf("未使用场景列表 = %v，期望 %v（新增/移除场景请确认）", unused, wantUnused)
	}
}

func TestScenarioScan_AliasImportAndSubConstArg(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", `package p
import lc "xhan-helper/internal/llmcost"
import other "example.com/other"
func f() {
	_ = lc.WithScenario(nil, lc.SubVerify, lc.ScenarioSpec{})
	_ = other.WithScenario(nil, other.SubVerify, nil)
}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	names, err := llmcostLocalNames(file)
	if err != nil {
		t.Fatal(err)
	}
	if !names["lc"] || names["llmcost"] || names["other"] {
		t.Fatalf("local names = %v, want only alias lc", names)
	}
	calls := 0
	checkedOther := false
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "WithScenario" || len(call.Args) != 3 {
			return true
		}
		id, _ := sel.X.(*ast.Ident)
		if id != nil && id.Name == "lc" {
			calls++
			if got, ok := subConstArg(call.Args[1], names); !ok || got != "SubVerify" {
				t.Errorf("lc.SubVerify resolved = %q ok=%v", got, ok)
			}
		} else if id != nil && id.Name == "other" {
			checkedOther = true
			if _, ok := subConstArg(call.Args[1], names); ok {
				t.Error("other.SubVerify must not resolve as llmcost sub const")
			}
		}
		return true
	})
	if calls != 1 || !checkedOther {
		t.Fatalf("alias calls=%d checkedOther=%v", calls, checkedOther)
	}
}
