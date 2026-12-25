package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// worker 角色工具组 ID（协议一部分；tool.WorkerGroupOrder 引用这里，保持单一事实源）。
const (
	WorkerRoleGroupContent     = "content"
	WorkerRoleGroupRetrieval   = "retrieval"
	WorkerRoleGroupFiles       = "files"
	WorkerRoleGroupBrowser     = "browser"
	WorkerRoleGroupBookkeeping = "bookkeeping"
	WorkerRoleGroupMCP         = "mcp"
)

// WorkerRoleGroupOrder — 固定组顺序（目录输出 + 角色 groups 规范化共用，字节稳定）。
var WorkerRoleGroupOrder = []string{
	WorkerRoleGroupContent,
	WorkerRoleGroupRetrieval,
	WorkerRoleGroupFiles,
	WorkerRoleGroupBrowser,
	WorkerRoleGroupBookkeeping,
	WorkerRoleGroupMCP,
}

// 角色字段长度上限（rune）。
const (
	WorkerRoleNameMax        = 50
	WorkerRoleDescriptionMax = 200
	WorkerRolePlaybookMax    = 4000
	WorkerRoleGroupsMax      = 6
)

// WorkerRoleEffortDefault — 角色 reasoning_effort 默认值（角色不继承全局 subagent.reasoning_effort）。
const WorkerRoleEffortDefault = "low"

// WorkerRole — 每个用户可编辑的 worker 角色（LLM 通过 worker_role 工具管理）。
type WorkerRole struct {
	ID              string    `gorm:"primaryKey;size:36" json:"id"`
	UserID          string    `gorm:"size:36;not null;uniqueIndex:uk_worker_roles_user_name" json:"user_id"`
	Name            string    `gorm:"size:50;not null;uniqueIndex:uk_worker_roles_user_name" json:"name"`
	Description     string    `gorm:"size:200;not null" json:"description"`
	Playbook        string    `gorm:"type:text;not null" json:"playbook"`
	GroupsJSON      string    `gorm:"type:text;not null" json:"groups_json"`
	WhitelistJSON   string    `gorm:"type:text;not null" json:"whitelist_json"`
	ReasoningEffort string    `gorm:"size:10;not null;default:low" json:"reasoning_effort"`
	MaxIterations   int       `gorm:"not null;default:0" json:"max_iterations"`
	TimeoutSeconds  int       `gorm:"not null;default:0" json:"timeout_seconds"`
	IsBuiltin       bool      `gorm:"not null" json:"is_builtin"`
	Enabled         bool      `gorm:"not null" json:"enabled"` // 无 gorm default:true：显式 false 必须落 false
	CreatedAt       time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func isControlOrNewline(r rune) bool {
	return r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r)
}

// NormalizeWorkerRoleName 先 trim 前后空白再校验：非空、≤50 rune、禁止内部空白/换行/控制字符。
func NormalizeWorkerRoleName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("角色 name 必填")
	}
	if utf8.RuneCountInString(name) > WorkerRoleNameMax {
		return "", fmt.Errorf("角色 name 超长：%d > %d 字符", utf8.RuneCountInString(name), WorkerRoleNameMax)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || isControlOrNewline(r) {
			return "", fmt.Errorf("角色 name 不能包含空白或控制字符（%q）", name)
		}
	}
	return name, nil
}

// NormalizeWorkerRoleDescription 单行描述：trim 后非空、≤200 rune、禁止换行/控制字符。
func NormalizeWorkerRoleDescription(raw string) (string, error) {
	desc := strings.TrimSpace(raw)
	if desc == "" {
		return "", fmt.Errorf("角色 description 必填")
	}
	if utf8.RuneCountInString(desc) > WorkerRoleDescriptionMax {
		return "", fmt.Errorf("角色 description 超长：%d > %d 字符", utf8.RuneCountInString(desc), WorkerRoleDescriptionMax)
	}
	for _, r := range desc {
		if isControlOrNewline(r) {
			return "", fmt.Errorf("角色 description 必须是单行文本（禁止换行/制表符/控制字符）")
		}
	}
	return desc, nil
}

// NormalizeWorkerRolePlaybook trim 后非空、≤4000 rune。
func NormalizeWorkerRolePlaybook(raw string) (string, error) {
	pb := strings.TrimSpace(raw)
	if pb == "" {
		return "", fmt.Errorf("角色 playbook 必填")
	}
	if utf8.RuneCountInString(pb) > WorkerRolePlaybookMax {
		return "", fmt.Errorf("角色 playbook 超长：%d > %d 字符", utf8.RuneCountInString(pb), WorkerRolePlaybookMax)
	}
	return pb, nil
}

// NormalizeWorkerRoleGroups 去重、校验成员（content/retrieval/files/browser/bookkeeping/mcp）、1–6 个，
// 按 WorkerRoleGroupOrder 规范化顺序（字节稳定）。
func NormalizeWorkerRoleGroups(groups []string) ([]string, error) {
	if len(groups) == 0 {
		return nil, fmt.Errorf("角色 groups 必填（1–%d 个：%s）", WorkerRoleGroupsMax, strings.Join(WorkerRoleGroupOrder, " / "))
	}
	valid := make(map[string]bool, len(WorkerRoleGroupOrder))
	for _, g := range WorkerRoleGroupOrder {
		valid[g] = true
	}
	seen := make(map[string]bool, len(groups))
	for _, raw := range groups {
		g := strings.TrimSpace(raw)
		if g == "" {
			return nil, fmt.Errorf("角色 groups 不能包含空字符串")
		}
		if !valid[g] {
			return nil, fmt.Errorf("未知工具组 %q（可选：%s）", g, strings.Join(WorkerRoleGroupOrder, " / "))
		}
		seen[g] = true
	}
	if len(seen) > WorkerRoleGroupsMax {
		return nil, fmt.Errorf("角色 groups 最多 %d 个，当前 %d 个", WorkerRoleGroupsMax, len(seen))
	}
	out := make([]string, 0, len(seen))
	for _, g := range WorkerRoleGroupOrder {
		if seen[g] {
			out = append(out, g)
		}
	}
	return out, nil
}

// NormalizeWorkerRoleEffort：空 → low；必须是 none|low|high|max（小写化）。
func NormalizeWorkerRoleEffort(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return WorkerRoleEffortDefault, nil
	}
	switch v {
	case "none", "low", "high", "max":
		return v, nil
	default:
		return "", fmt.Errorf("角色 reasoning_effort 非法: %q（可选 none|low|high|max）", raw)
	}
}

// ValidateWorkerRoleBudget：max_iterations 0 或 2..limit；timeout_seconds 0 或 30..limit。
func ValidateWorkerRoleBudget(maxIterations, timeoutSeconds, maxIterationsLimit, timeoutSecondsLimit int) error {
	if maxIterationsLimit <= 0 {
		maxIterationsLimit = 40
	}
	if timeoutSecondsLimit <= 0 {
		timeoutSecondsLimit = 1800
	}
	if maxIterations < 0 || (maxIterations > 0 && (maxIterations < 2 || maxIterations > maxIterationsLimit)) {
		return fmt.Errorf("max_iterations 非法: %d（可选 0=用全局默认，或 2..%d）", maxIterations, maxIterationsLimit)
	}
	if timeoutSeconds < 0 || (timeoutSeconds > 0 && (timeoutSeconds < 30 || timeoutSeconds > timeoutSecondsLimit)) {
		return fmt.Errorf("timeout_seconds 非法: %d（可选 0=用全局默认，或 30..%d）", timeoutSeconds, timeoutSecondsLimit)
	}
	return nil
}

// ParseWorkerRoleWhitelistJSON 严格解析角色 whitelist：顶层必须是 JSON 对象；
// 每个值必须是字符串数组（null 非法），元素去空白、去重；per-key `[]` 合法（显式拒绝）。
// 空串视为无额外限制（旧值兼容）。
func ParseWorkerRoleWhitelistJSON(raw string) (map[string][]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string][]string{}, nil
	}
	return decodeWhitelistBytes([]byte(trimmed))
}

// DecodeWorkerRoleWhitelistRaw 解析工具入参的 whitelist 字段（json.RawMessage）：
// 顶层必须是 JSON 对象，null/数组/标量报错。
func DecodeWorkerRoleWhitelistRaw(raw json.RawMessage) (map[string][]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string][]string{}, nil
	}
	return decodeWhitelistBytes(trimmed)
}

func decodeWhitelistBytes(b []byte) (map[string][]string, error) {
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("whitelist 必须是 JSON 对象（server_name/tool → 函数数组）: %v", err)
	}
	if obj == nil {
		return nil, fmt.Errorf("whitelist 顶层必须是 JSON 对象（不能是 null）")
	}
	out := make(map[string][]string, len(obj))
	for key, val := range obj {
		k := strings.TrimSpace(key)
		if k == "" {
			return nil, fmt.Errorf("whitelist key 不能为空")
		}
		var arr []string
		tv := bytes.TrimSpace(val)
		if len(tv) == 0 || tv[0] != '[' {
			return nil, fmt.Errorf("whitelist[%q] 必须是字符串数组", key)
		}
		if err := json.Unmarshal(tv, &arr); err != nil {
			return nil, fmt.Errorf("whitelist[%q] 必须是字符串数组: %v", key, err)
		}
		if arr == nil {
			arr = []string{}
		}
		seen := make(map[string]bool, len(arr))
		norm := make([]string, 0, len(arr))
		for _, fn := range arr {
			fn = strings.TrimSpace(fn)
			if fn == "" {
				return nil, fmt.Errorf("whitelist[%q] 不能包含空函数名", key)
			}
			if fn == "*" {
				return nil, fmt.Errorf("whitelist[%q] 不支持通配符 *（省略 key 即继承组默认）", key)
			}
			if seen[fn] {
				continue
			}
			seen[fn] = true
			norm = append(norm, fn)
		}
		out[k] = norm
	}
	return out, nil
}

// MarshalWorkerRoleWhitelist 序列化 whitelist（map 键排序由 json.Marshal 保证，字节稳定）。
func MarshalWorkerRoleWhitelist(wl map[string][]string) string {
	if len(wl) == 0 {
		return "{}"
	}
	norm := make(map[string][]string, len(wl))
	for k, v := range wl {
		if v == nil {
			v = []string{}
		}
		norm[k] = v
	}
	b, err := json.Marshal(norm)
	if err != nil {
		// map[string][]string 不会序列化失败；显式兜底避免静默吞错。
		panic(fmt.Sprintf("[model] marshal worker role whitelist failed: %v", err))
	}
	return string(b)
}

// MarshalWorkerRoleGroups 序列化 groups（已规范化有序）。
func MarshalWorkerRoleGroups(groups []string) string {
	b, err := json.Marshal(groups)
	if err != nil {
		panic(fmt.Sprintf("[model] marshal worker role groups failed: %v", err))
	}
	return string(b)
}

// RoleGroups 解析 WorkerRole.GroupsJSON。
func (r *WorkerRole) RoleGroups() ([]string, error) {
	if strings.TrimSpace(r.GroupsJSON) == "" {
		return nil, nil
	}
	var groups []string
	if err := json.Unmarshal([]byte(r.GroupsJSON), &groups); err != nil {
		return nil, fmt.Errorf("角色 %q groups_json 解析失败: %w", r.Name, err)
	}
	return groups, nil
}

// RoleWhitelist 解析 WorkerRole.WhitelistJSON（空串视为空 map）。
func (r *WorkerRole) RoleWhitelist() (map[string][]string, error) {
	wl, err := ParseWorkerRoleWhitelistJSON(r.WhitelistJSON)
	if err != nil {
		return nil, fmt.Errorf("角色 %q whitelist_json 解析失败: %w", r.Name, err)
	}
	return wl, nil
}

// SetRoleConfig 把规范化后的 groups/whitelist 写入 JSON 列。
func (r *WorkerRole) SetRoleConfig(groups []string, wl map[string][]string) {
	r.GroupsJSON = MarshalWorkerRoleGroups(groups)
	r.WhitelistJSON = MarshalWorkerRoleWhitelist(wl)
}

// BuiltinWorkerRoleSpec — 内置角色模板（seed 用；不含 ID/UserID/时间戳）。
type BuiltinWorkerRoleSpec struct {
	Name            string
	Description     string
	Playbook        string
	Groups          []string
	ReasoningEffort string
}

// BuiltinWorkerRoles 返回四个内置角色（researcher / ledger_keeper / doc_builder / bookkeeping_review）。
func BuiltinWorkerRoles() []BuiltinWorkerRoleSpec {
	return []BuiltinWorkerRoleSpec{
		{
			Name:        "researcher",
			Description: "只读多来源调研/选购/政策核验",
			Playbook: "## 调研员\n" +
				"- 只做只读调研：先 web.search 列来源，需要正文再 web.fetch；JS 渲染/登录态/交互页面才用 browser，优先汇总页与官方页。\n" +
				"- 先列清单再分批细查；同一来源失败 2 次换源，累计 4 次网络失败停止开页。\n" +
				"- 不编造：每条结论给出来源（URL/标题/日期），区分事实、推断与未证实。\n" +
				"- 返回 key_facts（事实 — 来源），不确定项写进 open_questions；不要抄大段网页原文。",
			Groups:          []string{WorkerRoleGroupContent, WorkerRoleGroupRetrieval, WorkerRoleGroupBrowser},
			ReasoningEffort: WorkerRoleEffortDefault,
		},
		{
			Name:        "ledger_keeper",
			Description: "台账/看板/手账维护",
			Playbook: "## 台账维护\n" +
				"- 修改前先读当前结构：文档先 outline 或按 char_offset/char_limit 读窗口，HTML 先看结构/片段，不要整篇读回。\n" +
				"- 局部精确改：文档用局部替换，HTML 按改动大小选 patch（text/image/html/inner/outer/insert/remove），不要整页重传。\n" +
				"- 改完回头核对文档与看板/页面数据一致，不顺手改无关内容。\n" +
				"- 返回 doc_id/artifact_id + changes（目标 + 位置 + 一句话）；失败写入写进 failed。",
			Groups:          []string{WorkerRoleGroupContent, WorkerRoleGroupFiles, WorkerRoleGroupRetrieval},
			ReasoningEffort: WorkerRoleEffortDefault,
		},
		{
			Name:        "doc_builder",
			Description: "文档与灵阅页生成/编辑",
			Playbook: "## 文档与灵阅页\n" +
				"- 写文档前先查是否已有目标文档（list_documents/query_documents）；再改时先看 outline 或窗口局部替换。\n" +
				"- 生成灵阅页用 html.create，改版用 html.patch（文字/图片/内层/整块/插入/删除/样式），不要整页重传。\n" +
				"- 展示已有内容用 push_card，不要为出卡改内容或新建页面。\n" +
				"- 返回 doc_id / artifact_id + changes；不要抄大段正文。",
			Groups:          []string{WorkerRoleGroupContent},
			ReasoningEffort: WorkerRoleEffortDefault,
		},
		{
			Name:        "bookkeeping_review",
			Description: "账单统计/预算决算/核对（只读）",
			Playbook: "## 账单复盘（只读）\n" +
				"- 只读：用 query_bills / get_bill_by_id / get_monthly_stats / get_category_stats / get_category_options / get_owner_options 查数与统计；禁止写账单（写账单仅主循环）。\n" +
				"- 先确认口径（时间范围/分类/归属人），再取数核对；必要时用 retrieval 查历史约定与决定。\n" +
				"- 输出数字 + 口径 + 来源字段；发现异常/疑似漏记/退款项写进 key_facts 或 open_questions，不擅自改数据。",
			Groups:          []string{WorkerRoleGroupBookkeeping, WorkerRoleGroupRetrieval},
			ReasoningEffort: WorkerRoleEffortDefault,
		},
	}
}
