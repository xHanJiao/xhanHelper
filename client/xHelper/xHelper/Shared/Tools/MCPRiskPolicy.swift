#if os(macOS)
import Foundation

/// 第三方 MCP 工具的风险定级与强制确认纯策略（Foundation-only，可单测）。
///
/// - 未信任（`false`）或解析不出（`nil`）→ L4，且 `requiresMandatory=true`
///   （`mandatory` 优先于全局「完全信任」，触发红色确认条）；
/// - 已信任（`true`）→ L2，免确认。
enum MCPRiskPolicy {
    static func level(trusted: Bool?) -> Int {
        trusted == true ? 2 : 4
    }

    static func requiresMandatory(trusted: Bool?) -> Bool {
        trusted != true
    }
}
#endif
