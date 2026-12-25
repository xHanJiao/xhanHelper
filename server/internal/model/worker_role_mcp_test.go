package model

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkerRoleGroupMCPModel(t *testing.T) {
	if WorkerRoleGroupMCP != "mcp" {
		t.Fatalf("WorkerRoleGroupMCP = %q", WorkerRoleGroupMCP)
	}
	if !slices.Equal(WorkerRoleGroupOrder, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("order = %v", WorkerRoleGroupOrder)
	}
	if WorkerRoleGroupsMax != 6 {
		t.Fatalf("WorkerRoleGroupsMax = %d", WorkerRoleGroupsMax)
	}

	all := []string{"mcp", "bookkeeping", "browser", "files", "retrieval", "content"}
	got, err := NormalizeWorkerRoleGroups(all)
	if err != nil {
		t.Fatalf("6 组应通过: %v", err)
	}
	if !slices.Equal(got, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("normalize = %v", got)
	}

	tooMany := append(append([]string{}, all...), "unknown7")
	if _, err := NormalizeWorkerRoleGroups(tooMany); err == nil {
		t.Fatal("未知组应报错")
	}
	// 7 个合法组不可能（只有 6 个组名），重复去重后仍为 6 → 合法；用未知组测上限外的错误文案含 mcp
	if _, err := NormalizeWorkerRoleGroups([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "mcp") {
		t.Fatalf("未知组错误应列出 mcp: %v", err)
	}
	if _, err := NormalizeWorkerRoleGroups([]string{}); err == nil || !strings.Contains(err.Error(), "1–6") {
		t.Fatalf("空 groups 错误应写 1–6: %v", err)
	}
}
