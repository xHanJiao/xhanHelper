package agent

import (
	"context"
	"encoding/json"
	"testing"

	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

type rawAccessReader struct{}

func (rawAccessReader) Get(context.Context, string, string) (*model.RawContent, error) {
	return &model.RawContent{ID: "raw-1", UserID: "u1", MimeType: "text/plain", Content: "hello"}, nil
}

// raw_content 必须同时进主循环固定工具集与所有 worker 的基础工具（否则拿到 raw_id 读不回来），
// 并在 plan 模式按只读放行。
func TestRawContentTool_AvailableEverywhere(t *testing.T) {
	if !mainLoopAllowsServerTool("raw_content", "read") {
		t.Fatal("mainLoopServerTools should include raw_content")
	}
	if !containsString(workerBaseServerTools, "raw_content") {
		t.Fatal("workerBaseServerTools should include raw_content")
	}
	reg := tool.NewRegistry()
	reg.Register(tool.NewRawContentTool(rawAccessReader{}))

	// retrieval 组（不依赖客户端）也常驻 raw_content
	ts, err := buildWorkerToolset([]string{"retrieval"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ts.allowed["raw_content"]; !ok {
		t.Fatalf("worker toolset allowed should include raw_content: %v", ts.allowed)
	}
	if !containsToolName(ts.defs, "raw_content") {
		t.Fatalf("worker defs should include raw_content: %v", toolNames(ts.defs))
	}

	// files 组（fs/shell 客户端结果会被默认投影成 raw_id）同样常驻并可调 raw_content.read
	filesTS, err := buildWorkerToolset([]string{"files"}, nil, []ClientTool{
		{ServerName: "fs", Name: "read"}, {ServerName: "fs", Name: "glob"}, {ServerName: "fs", Name: "grep"},
		{ServerName: "shell", Name: "run"},
	}, reg, true)
	if err != nil {
		t.Fatalf("files worker toolset: %v", err)
	}
	if _, ok := filesTS.allowed["raw_content"]; !ok || !containsToolName(filesTS.defs, "raw_content") {
		t.Fatalf("files worker must expose raw_content: allowed=%v defs=%v", filesTS.allowed, toolNames(filesTS.defs))
	}

	// plan 模式只读放行
	res := reg.ExecuteByName(&tool.ExecuteContext{Ctx: context.Background(), UserID: "u1", Mode: model.ConvModePlan},
		"raw_content", "read", json.RawMessage(`{"raw_id":"raw-1"}`))
	if !res.Success {
		t.Fatalf("plan mode should allow raw_content.read: %+v", res)
	}
	// plan 模式下定义的只读工具列表包含 raw_content.read
	found := false
	for _, def := range reg.ReadOnlyToolDefinitions() {
		if def.Name != "raw_content" {
			continue
		}
		for _, fn := range def.Functions {
			if fn.Name == "read" {
				found = true
			}
		}
	}
	if !found {
		t.Error("ReadOnlyToolDefinitions should include raw_content.read")
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
