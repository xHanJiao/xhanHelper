package promptbuilder

import "context"

// personRule — 主循环人物实体规则（工具规则段；plan/work 共用同一份字节，限制在执行层）。
// 不写进 corePrinciples（人格准则），细节交给 record_person / person 工具 description。
const personRule = `回答前：当前消息提到上下文里没有解释的人名/称呼时，先用 person 工具查（search/get/facts，必要时 event.search(keyword=...)），查不到再说不知道；**没检索过不得断言「没记过」「不认识」「不是你记的」**。当轮 <resource_zone> 的 ` + "`- p:`" + ` 行带 ambiguous_via= 时，结合当前消息限定词（如「公司的」「我弟」）与最近对话上下文判断是谁；判不了就反问或调 person.get 查详情，不要硬选。
- 记录时：第三人称的稳定人物信息（关系/别名/称谓/稳定属性）→ 调 record_person；用户自己的长期信息 → record_memory；只是路过提到的人名不记。用户明确说「这个别记/别写进记忆/忘掉某人」时，不要调用 record_person / record_memory；已有卡要求忘掉时调 record_person(name=..., note="用户要求忘掉")。
- 来源口径：system 前缀 <core_relations> 是常驻核心关系行（p:<id> 名字[分组] 关系，无摘要与事实；要细节用 person.get(id)，不用额外按关系词搜索）；system <people> 是此前压缩保留的旧快照（不带 facts）；当轮 <resource_zone> 的 ` + "`- p:`" + ` 行是本轮名字命中且未被快照去重的人（带摘要 + 最近 facts）；冲突或需要细节以当轮行 / person.get 为准。`

type personRuleProvider struct{}

func (p *personRuleProvider) Name() string         { return "person_rule" }
func (p *personRuleProvider) SectionTitle() string { return "人物信息" }
func (p *personRuleProvider) Render(ctx context.Context) string {
	return personRule
}
