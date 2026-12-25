package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// WorkerRoleTool — LLM 管理 worker 角色（CRUD）与查询 worker 工具组/函数定义的只读入口。
type WorkerRoleTool struct {
	roleRepo     *service.WorkerRoleRepo
	registry     *Registry
	maxIterLimit int
	timeoutLimit int
}

// NewWorkerRoleTool 创建 worker_role 工具。limits <=0 时回退配置默认上限（40 / 1800）。
func NewWorkerRoleTool(roleRepo *service.WorkerRoleRepo, registry *Registry, maxIterationsLimit, timeoutSecondsLimit int) *WorkerRoleTool {
	if maxIterationsLimit <= 0 {
		maxIterationsLimit = config.SubAgentDefaultMaxIterationsLimit
	}
	if timeoutSecondsLimit <= 0 {
		timeoutSecondsLimit = config.SubAgentDefaultTimeoutSecondsLimit
	}
	return &WorkerRoleTool{
		roleRepo:     roleRepo,
		registry:     registry,
		maxIterLimit: maxIterationsLimit,
		timeoutLimit: timeoutSecondsLimit,
	}
}

func (t *WorkerRoleTool) Name() string { return "worker_role" }

func (t *WorkerRoleTool) Description() string {
	return "管理 worker 子任务角色（增删改查）与查询 worker 工具组/函数定义（inspect_tools）；角色决定 task(role=...) 的工具面、playbook、思考档位与默认预算。"
}

func (t *WorkerRoleTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "worker 角色。查/建/改/删角色；inspect_tools 查 worker 工具组与函数定义（写角色 playbook/白名单前先查）。",
		Funcs:     []string{"list_roles", "get_role", "create_role", "update_role", "inspect_tools"},
		Others:    "delete_role",
	}, true
}

func (t *WorkerRoleTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{
		"list_roles":    true,
		"get_role":      true,
		"inspect_tools": true,
	}
}

func (t *WorkerRoleTool) Functions() []FuncSchema {
	whitelistDesc := "可选。工具/客户端白名单 JSON 对象：key 为所选组内的工具名或客户端 server_name（fs/shell/browser/ui/mcp），值为函数名数组；空数组 [] = 显式拒绝该工具/客户端；省略 key = 继承组默认。不支持通配符 *。"
	return []FuncSchema{
		{
			Name:        "list_roles",
			Display:     "角色列表",
			Description: "列出当前用户的全部 worker 角色摘要（含禁用），按 name 排序。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			Name:        "get_role",
			Display:     "查看角色",
			Description: "获取指定 worker 角色的完整配置（playbook/groups/whitelist/effort/预算/enabled/is_builtin）。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name": map[string]interface{}{"type": "string", "description": "角色名"},
				},
				"required": []interface{}{"name"},
			},
		},
		{
			Name:        "create_role",
			Display:     "创建角色",
			Description: "创建 worker 角色。写 playbook/whitelist 前先用 inspect_tools 查看工具组与函数名；模型固定 Flash，仅 reasoning_effort 可配。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":             map[string]interface{}{"type": "string", "description": "角色名（≤50 字符，无空白/控制字符，用户内唯一；创建后不可改名）"},
					"description":      map[string]interface{}{"type": "string", "description": "单行简介（≤200 字符），展示在主循环角色清单里"},
					"playbook":         map[string]interface{}{"type": "string", "description": "角色专属操作指引（≤4000 字符，非空）"},
					"groups":           map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}, "description": "允许的工具组，1–6 个：content / retrieval / files / browser / bookkeeping（只读）/ mcp（本机 MCP，需 Mac 在线）"},
					"whitelist":        map[string]interface{}{"type": "object", "description": whitelistDesc},
					"reasoning_effort": map[string]interface{}{"type": "string", "enum": []string{"none", "low", "high", "max"}, "description": "思考档位，默认 low"},
					"max_iterations":   map[string]interface{}{"type": "integer", "description": "默认最大轮次（含强制收敛轮）；省略/0 = 用全局默认，否则 2..上限"},
					"timeout_seconds":  map[string]interface{}{"type": "integer", "description": "默认超时秒数；省略/0 = 用全局默认，否则 30..上限"},
					"enabled":          map[string]interface{}{"type": "boolean", "description": "是否启用，默认 true"},
				},
				"required": []interface{}{"name", "description", "playbook", "groups"},
			},
		},
		{
			Name:        "update_role",
			Display:     "更新角色",
			Description: "局部更新 worker 角色（name 不可改）。预算显式传 0 可清回全局默认；whitelist 传 {} 可清空。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":             map[string]interface{}{"type": "string", "description": "角色名（定位用，不可改）"},
					"description":      map[string]interface{}{"type": "string", "description": "新的单行简介"},
					"playbook":         map[string]interface{}{"type": "string", "description": "新的 playbook"},
					"groups":           map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}, "description": "新的工具组列表（1–6 个：content / retrieval / files / browser / bookkeeping / mcp）"},
					"whitelist":        map[string]interface{}{"type": "object", "description": "新的白名单对象（{} 清空）；" + whitelistDesc},
					"reasoning_effort": map[string]interface{}{"type": "string", "enum": []string{"none", "low", "high", "max"}, "description": "新的思考档位"},
					"max_iterations":   map[string]interface{}{"type": "integer", "description": "新的默认最大轮次；显式 0 = 清回全局默认"},
					"timeout_seconds":  map[string]interface{}{"type": "integer", "description": "新的默认超时秒数；显式 0 = 清回全局默认"},
					"enabled":          map[string]interface{}{"type": "boolean", "description": "启用/禁用"},
				},
				"required": []interface{}{"name"},
			},
		},
		{
			Name:        "delete_role",
			Display:     "删除角色",
			Description: "删除自定义 worker 角色（内置角色不可删；旧子任务已有快照不受影响）。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name": map[string]interface{}{"type": "string", "description": "角色名"},
				},
				"required": []interface{}{"name"},
			},
		},
		{
			Name:        "inspect_tools",
			Display:     "查看工具定义",
			Description: "只读查询 worker 可见的工具组、工具与函数定义（summary 截短描述；detail=full 带完整参数 schema，输出过大时会被投影为 raw_id 供 raw_content.read 续读）。groups 与 tools 同时传时取交集。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"groups": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}, "description": "只查这些组（content / retrieval / files / browser / bookkeeping / mcp，可选 1–6 个）；省略=全部"},
					"tools":  map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}, "description": "只查这些工具名或客户端 server_name；省略=全部"},
					"detail": map[string]interface{}{"type": "string", "enum": []string{"summary", "full"}, "description": "summary（默认，简短）或 full（含参数 schema）"},
				},
			},
		},
	}
}

func (t *WorkerRoleTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if ec == nil {
		return &Result{Success: false, Error: "缺少执行上下文"}
	}
	switch funcName {
	case "list_roles":
		return t.listRoles(ec, args)
	case "get_role":
		return t.getRole(ec, args)
	case "create_role":
		return t.createRole(ec, args)
	case "update_role":
		return t.updateRole(ec, args)
	case "delete_role":
		return t.deleteRole(ec, args)
	case "inspect_tools":
		return t.inspectTools(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("worker_role: 未知函数 %s", funcName)}
	}
}

type roleView struct {
	Name            string              `json:"name"`
	Description     string              `json:"description"`
	Playbook        string              `json:"playbook"`
	Groups          []string            `json:"groups"`
	Whitelist       map[string][]string `json:"whitelist"`
	ReasoningEffort string              `json:"reasoning_effort"`
	MaxIterations   int                 `json:"max_iterations"`
	TimeoutSeconds  int                 `json:"timeout_seconds"`
	IsBuiltin       bool                `json:"is_builtin"`
	Enabled         bool                `json:"enabled"`
}

func roleToView(role *model.WorkerRole) (*roleView, error) {
	groups, err := role.RoleGroups()
	if err != nil {
		return nil, err
	}
	wl, err := role.RoleWhitelist()
	if err != nil {
		return nil, err
	}
	return &roleView{
		Name:            role.Name,
		Description:     role.Description,
		Playbook:        role.Playbook,
		Groups:          groups,
		Whitelist:       wl,
		ReasoningEffort: role.ReasoningEffort,
		MaxIterations:   role.MaxIterations,
		TimeoutSeconds:  role.TimeoutSeconds,
		IsBuiltin:       role.IsBuiltin,
		Enabled:         role.Enabled,
	}, nil
}

func (t *WorkerRoleTool) listRoles(ec *ExecuteContext, _ json.RawMessage) *Result {
	roles, err := t.roleRepo.ListByUser(context.Background(), ec.UserID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] list_roles user=%s repo", ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	views := make([]*roleView, 0, len(roles))
	for i := range roles {
		v, verr := roleToView(&roles[i])
		if verr != nil {
			logging.L().Error(fmt.Sprintf("[worker_role] list_roles role=%q parse", roles[i].Name), zap.Error(verr))
			return &Result{Success: false, Error: verr.Error()}
		}
		// 摘要列表不带 playbook 全文，控制主上下文体积。
		v.Playbook = ""
		views = append(views, v)
	}
	data, err := json.Marshal(views)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("角色列表序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

func (t *WorkerRoleTool) getRole(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	name, err := model.NormalizeWorkerRoleName(req.Name)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	role, err := t.roleRepo.FindByName(context.Background(), ec.UserID, name)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] get_role name=%s repo", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	if role == nil {
		return &Result{Success: false, Error: t.roleNotFoundError(ec, name)}
	}
	v, err := roleToView(role)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("角色序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

type createRoleArgs struct {
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Playbook        string          `json:"playbook"`
	Groups          []string        `json:"groups"`
	Whitelist       json.RawMessage `json:"whitelist"`
	ReasoningEffort string          `json:"reasoning_effort"`
	MaxIterations   int             `json:"max_iterations"`
	TimeoutSeconds  int             `json:"timeout_seconds"`
	Enabled         *bool           `json:"enabled"`
}

func (t *WorkerRoleTool) createRole(ec *ExecuteContext, args json.RawMessage) *Result {
	var req createRoleArgs
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	name, err := model.NormalizeWorkerRoleName(req.Name)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	desc, err := model.NormalizeWorkerRoleDescription(req.Description)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	playbook, err := model.NormalizeWorkerRolePlaybook(req.Playbook)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	groups, err := model.NormalizeWorkerRoleGroups(req.Groups)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	wl, err := model.DecodeWorkerRoleWhitelistRaw(req.Whitelist)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	groups, wl, err = ValidateRoleTooling(t.registry, groups, wl)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	effort, err := model.NormalizeWorkerRoleEffort(req.ReasoningEffort)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if err := model.ValidateWorkerRoleBudget(req.MaxIterations, req.TimeoutSeconds, t.maxIterLimit, t.timeoutLimit); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	// 预查重名（友好报错）；并发仍由唯一索引兜底。
	existing, err := t.roleRepo.FindByName(context.Background(), ec.UserID, name)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] create_role name=%s repo", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	if existing != nil {
		return &Result{Success: false, Error: fmt.Sprintf("角色 %q 已存在（可改用 update_role 修改）", name)}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	role := &model.WorkerRole{
		ID:              uuid.New().String(),
		UserID:          ec.UserID,
		Name:            name,
		Description:     desc,
		Playbook:        playbook,
		ReasoningEffort: effort,
		MaxIterations:   req.MaxIterations,
		TimeoutSeconds:  req.TimeoutSeconds,
		IsBuiltin:       false,
		Enabled:         enabled,
	}
	role.SetRoleConfig(groups, wl)
	if err := t.roleRepo.Create(context.Background(), role); err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] create_role name=%s repo", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	logging.S().Infof("[worker_role] create_role user=%s name=%s", ec.UserID, name)
	v, err := roleToView(role)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("角色序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

type updateRoleArgs struct {
	Name            string          `json:"name"`
	Description     *string         `json:"description"`
	Playbook        *string         `json:"playbook"`
	Groups          *[]string       `json:"groups"`
	Whitelist       json.RawMessage `json:"whitelist"`
	ReasoningEffort *string         `json:"reasoning_effort"`
	MaxIterations   *int            `json:"max_iterations"`
	TimeoutSeconds  *int            `json:"timeout_seconds"`
	Enabled         *bool           `json:"enabled"`
}

func (t *WorkerRoleTool) updateRole(ec *ExecuteContext, args json.RawMessage) *Result {
	var req updateRoleArgs
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	name, err := model.NormalizeWorkerRoleName(req.Name)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	current, err := t.roleRepo.FindByName(context.Background(), ec.UserID, name)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] update_role name=%s repo", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	if current == nil {
		return &Result{Success: false, Error: t.roleNotFoundError(ec, name)}
	}
	groups, err := current.RoleGroups()
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	wl, err := current.RoleWhitelist()
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	desc := current.Description
	playbook := current.Playbook
	effort := current.ReasoningEffort
	maxIter := current.MaxIterations
	timeout := current.TimeoutSeconds
	enabled := current.Enabled

	if req.Description != nil {
		if desc, err = model.NormalizeWorkerRoleDescription(*req.Description); err != nil {
			return &Result{Success: false, Error: err.Error()}
		}
	}
	if req.Playbook != nil {
		if playbook, err = model.NormalizeWorkerRolePlaybook(*req.Playbook); err != nil {
			return &Result{Success: false, Error: err.Error()}
		}
	}
	if req.Groups != nil {
		if groups, err = model.NormalizeWorkerRoleGroups(*req.Groups); err != nil {
			return &Result{Success: false, Error: err.Error()}
		}
	}
	if len(req.Whitelist) > 0 {
		if wl, err = model.DecodeWorkerRoleWhitelistRaw(req.Whitelist); err != nil {
			return &Result{Success: false, Error: err.Error()}
		}
	}
	if req.ReasoningEffort != nil {
		if effort, err = model.NormalizeWorkerRoleEffort(*req.ReasoningEffort); err != nil {
			return &Result{Success: false, Error: err.Error()}
		}
	}
	if req.MaxIterations != nil {
		maxIter = *req.MaxIterations
	}
	if req.TimeoutSeconds != nil {
		timeout = *req.TimeoutSeconds
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	groups, wl, err = ValidateRoleTooling(t.registry, groups, wl)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if err := model.ValidateWorkerRoleBudget(maxIter, timeout, t.maxIterLimit, t.timeoutLimit); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	updated := *current
	updated.Description = desc
	updated.Playbook = playbook
	updated.ReasoningEffort = effort
	updated.MaxIterations = maxIter
	updated.TimeoutSeconds = timeout
	updated.Enabled = enabled
	updated.SetRoleConfig(groups, wl)
	if err := t.roleRepo.Update(context.Background(), &updated); err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] update_role name=%s repo", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	logging.S().Infof("[worker_role] update_role user=%s name=%s", ec.UserID, name)
	v, err := roleToView(&updated)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("角色序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

func (t *WorkerRoleTool) deleteRole(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	name, err := model.NormalizeWorkerRoleName(req.Name)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if err := t.roleRepo.Delete(context.Background(), ec.UserID, name); err != nil {
		logging.L().Error(fmt.Sprintf("[worker_role] delete_role name=%s", name), zap.Error(err))
		return &Result{Success: false, Error: err.Error()}
	}
	logging.S().Infof("[worker_role] delete_role user=%s name=%s", ec.UserID, name)
	data, _ := json.Marshal(map[string]interface{}{"name": name, "message": "角色已删除"})
	return &Result{Success: true, Data: data}
}

func (t *WorkerRoleTool) roleNotFoundError(ec *ExecuteContext, name string) string {
	roles, err := t.roleRepo.ListByUser(context.Background(), ec.UserID)
	if err != nil {
		logging.L().Error("[worker_role] list roles for error hint failed", zap.Error(err))
		return fmt.Sprintf("角色 %q 不存在", name)
	}
	names := make([]string, 0, len(roles))
	for _, r := range roles {
		names = append(names, r.Name)
	}
	return fmt.Sprintf("角色 %q 不存在（可用：%s）", name, strings.Join(names, " / "))
}

// ---- inspect_tools ----

const (
	inspectSummaryFuncDescMax = 20
	inspectSummaryToolDescMax = 20
)

type inspectFunc struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	ReadOnly    bool                   `json:"read_only"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
}

type inspectTool struct {
	Name       string        `json:"name"`
	ShortDesc  string        `json:"short_desc"`
	ServerName string        `json:"server_name,omitempty"`
	Client     bool          `json:"client,omitempty"`
	Functions  []inspectFunc `json:"functions,omitempty"`
	Note       string        `json:"note,omitempty"`
}

type inspectGroup struct {
	ID             string        `json:"id"`
	Label          string        `json:"label"`
	RequiresClient bool          `json:"requires_client"`
	Tools          []inspectTool `json:"tools"`
}

type inspectResult struct {
	Groups []inspectGroup `json:"groups"`
	Note   string         `json:"note,omitempty"`
}

func (t *WorkerRoleTool) inspectTools(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Groups []string `json:"groups"`
		Tools  []string `json:"tools"`
		Detail string   `json:"detail"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	detail := strings.ToLower(strings.TrimSpace(req.Detail))
	if detail == "" {
		detail = "summary"
	}
	if detail != "summary" && detail != "full" {
		return &Result{Success: false, Error: fmt.Sprintf("detail 非法: %q（可选 summary / full）", req.Detail)}
	}
	selected := make(map[string]bool)
	if len(req.Groups) > 0 {
		for _, raw := range req.Groups {
			g := strings.TrimSpace(raw)
			if _, ok := WorkerGroupMetas[g]; !ok {
				return &Result{Success: false, Error: fmt.Sprintf("未知工具组 %q（可选：%s）", raw, strings.Join(WorkerGroupOrder, " / "))}
			}
			selected[g] = true
		}
	} else {
		for _, g := range WorkerGroupOrder {
			selected[g] = true
		}
	}
	toolFilter := make(map[string]bool, len(req.Tools))
	for _, raw := range req.Tools {
		name := strings.TrimSpace(raw)
		if name == "" {
			return &Result{Success: false, Error: "tools 过滤项不能为空"}
		}
		toolFilter[name] = true
	}
	matchedFilter := make(map[string]bool, len(toolFilter))
	available := make([]string, 0)
	groupsOut := make([]inspectGroup, 0, len(WorkerGroupOrder))
	for _, g := range WorkerGroupOrder {
		if !selected[g] {
			continue
		}
		meta := WorkerGroupMetas[g]
		grp := inspectGroup{ID: g, Label: meta.Label, RequiresClient: meta.RequiresClient}
		// 客户端工具静态元数据（服务端没有函数 schema，不伪造）。
		for _, ct := range meta.ClientTools {
			available = append(available, ct.ServerName, ct.Name)
			match := len(toolFilter) == 0 || toolFilter[ct.ServerName] || toolFilter[ct.Name]
			if !match {
				continue
			}
			matchedFilter[ct.ServerName] = true
			matchedFilter[ct.Name] = true
			entry := inspectTool{
				Name:       ct.Name,
				ShortDesc:  truncateInspectDesc(ct.ShortDesc, inspectSummaryToolDescMax),
				ServerName: ct.ServerName,
				Client:     true,
			}
			if detail == "full" {
				entry.ShortDesc = ct.ShortDesc
			}
			if ct.ServerName == "ui" {
				entry.Functions = []inspectFunc{{
					Name:        "ask_user",
					Description: "请求用户介入（验证码/登录墙等）；运行时函数名为 ask_user（不是展示名 ui.ask_user）",
					ReadOnly:    true,
				}}
			} else {
				entry.Note = "整组放行或运行期验证"
			}
			grp.Tools = append(grp.Tools, entry)
		}
		// 服务端工具：已注册且 Catalog 可见；函数已应用组级 ServerFuncWhitelist（bookkeeping 只列只读）。
		for _, name := range t.registry.WorkerToolsForGroups([]string{g}) {
			available = append(available, name)
			match := len(toolFilter) == 0 || toolFilter[name]
			if !match {
				continue
			}
			matchedFilter[name] = true
			tl := t.registry.Get(name)
			if tl == nil {
				continue
			}
			provider, ok := tl.(CatalogProvider)
			if !ok {
				continue
			}
			cat, visible := provider.Catalog()
			if !visible {
				continue
			}
			toolEntry := inspectTool{Name: name, ShortDesc: truncateInspectDesc(cat.ShortDesc, inspectSummaryToolDescMax)}
			if detail == "full" {
				toolEntry.ShortDesc = cat.ShortDesc
			}
			base := WorkerGroupServerFuncWhitelist(t.registry, []string{g}, name)
			allow := make(map[string]bool, len(base))
			for _, fn := range base {
				allow[fn] = true
			}
			ro := tl.ReadOnlyFuncs()
			for _, fn := range tl.Functions() {
				if base != nil && !allow[fn.Name] {
					continue
				}
				f := inspectFunc{
					Name:     fn.Name,
					ReadOnly: ro[fn.Name],
				}
				if detail == "full" {
					f.Description = fn.Description
					f.Parameters = fn.Parameters
				} else {
					f.Description = truncateInspectDesc(fn.Description, inspectSummaryFuncDescMax)
				}
				toolEntry.Functions = append(toolEntry.Functions, f)
			}
			grp.Tools = append(grp.Tools, toolEntry)
		}
		if len(toolFilter) > 0 && len(grp.Tools) == 0 {
			continue
		}
		groupsOut = append(groupsOut, grp)
	}
	if len(toolFilter) > 0 {
		var unknown []string
		for name := range toolFilter {
			if !matchedFilter[name] {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			// 稳定排序错误里的未知项。
			for i := 1; i < len(unknown); i++ {
				for j := i; j > 0 && unknown[j] < unknown[j-1]; j-- {
					unknown[j], unknown[j-1] = unknown[j-1], unknown[j]
				}
			}
			return &Result{Success: false, Error: fmt.Sprintf("未知工具 %q（可选：%s）", strings.Join(unknown, ", "), strings.Join(dedupeSortedStrings(available), " / "))}
		}
	}
	out := inspectResult{Groups: groupsOut}
	if detail == "summary" {
		out.Note = "detail=full 可看完整函数描述与参数 schema；groups/tools 同时传时取交集"
	} else {
		out.Note = "客户端工具函数名以运行期上报为准（ui 的运行时函数名为 ask_user）"
	}
	data, err := json.Marshal(out)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("inspect_tools 序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

// truncateInspectDesc 单行规范化后截取首句/≤max rune（summary 体积控制）。
func truncateInspectDesc(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ")), " ")
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if idx := strings.Index(s, "。"); idx >= 0 {
		first := []rune(s[:idx+len("。")])
		if len(first) <= max {
			return string(first)
		}
	}
	return string(runes[:max-1]) + "…"
}

func dedupeSortedStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
