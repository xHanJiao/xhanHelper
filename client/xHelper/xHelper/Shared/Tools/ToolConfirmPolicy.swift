import Foundation

/// 「完全信任」开关的持久化键与无隔离快照。
///
/// 开关本体在 `ToolTrustStore`（@MainActor，负责 UI 发布）；FsCore 的纯逻辑
/// （`DirectoryAuthorizationManager` 等）也要读同一个值，所以键和读取放这里。
nonisolated enum ToolTrustFlags {
    static let defaultsKey = "xhan_full_trust"

    static var isFullTrust: Bool {
        UserDefaults.standard.bool(forKey: defaultsKey)
    }
}

/// 工具风险等级表 + 「等级 → 要不要弹确认条」的映射。
///
/// 两者放同一个文件、一起镜像进 SwiftPM 的 FsCore target（单测 `Tests/FsCoreTests/ToolConfirmPolicyTests.swift`），
/// 因为它们合起来就是「AI 能不能不问就动手」的唯一契约：
///   - `ToolRiskLevels`：纯数据（哪类工具算几级），`LocalToolRegistry` 读它。
///   - `ToolConfirmPolicy`：等级 → 是否确认。
///
/// 改这里的任何一条都会改变安全姿态 —— 改前先让单测给出新预期。
nonisolated enum ToolRiskLevels {

    /// flatName（`namespace__function`）→ 风险等级；未登记按 `defaultLevel`。
    ///
    /// - L1 / L2：只读 / 低风险 → 免确认。
    /// - L3：**一般风险，默认免确认**（如打开网址）。唯一例外是 fs 工具的 L3 —— `LocalToolRegistry`
    ///   的 fs 分支把「写文件」与「读未授权路径」都算成 3 → 必须确认。
    /// - L4：**高危，必弹红色确认条**。
    ///
    /// 所以：**新工具「本意要确认」就给它 L4** —— L3 是免确认的，没有启动期校验会替你兜（但本表有单测）。
    /// shell / shell_peek 不在表内：它们按命令动态定级（只读 2 / 写·执行 4）。
    /// 等级仅供客户端执行控制，不随 schema 下发给 LLM。
    static let byTool: [String: Int] = [
        // L1 只读
        "browser__agent_browser_snapshot": 1,
        "browser__agent_browser_read": 1,
        "browser__agent_browser_get_text": 1,
        "browser__agent_browser_get_value": 1,
        "browser__agent_browser_get_url": 1,
        "browser__agent_browser_get_title": 1,
        "browser__agent_browser_list_tabs": 1,
        "browser__agent_browser_wait_for_load": 1,
        "browser__agent_browser_wait_for_selector": 1,
        // L3 一般风险（免确认）：打开任意 URL（可能导航到任意站点）
        "browser__agent_browser_open": 3,
        // L4 高危（红色必弹）：下载文件到本地 —— 与 fs 写同属「往磁盘落文件」，必须确认
        "browser__agent_browser_download": 4,
        // L3 需确认（fs 分支特例）：本地文件写入（覆盖/追加/编辑，破坏性操作）
        "fs__write": 3,
        "fs__edit": 3,
        // L2 只读（显式登记：默认等级一旦调整，不至于把日历读连带变成必弹）
        "calendar__list_events": 2,
        "calendar__search_events": 2,
        // L4 高危（红色必弹）：往用户日历里写/改/删事件 —— 会同步到手机，且删改难以回滚
        "calendar__create_event": 4,
        "calendar__update_event": 4,
        "calendar__delete_event": 4,
    ]

    /// 未登记工具的等级（低风险写）。改它会一次性影响所有第三方 MCP 工具。
    static let defaultLevel = 2

    static func level(for flatName: String) -> Int {
        byTool[flatName] ?? defaultLevel
    }

    /// tainted（本轮读过网页内容）时强制确认的浏览器写/交互函数。
    /// 这些函数大多落在默认 L2，不靠 `level >= 4` 兜底，必须显式列出。
    static let taintSinkBrowserFuncs: Set<String> = [
        "agent_browser_click", "agent_browser_click_text",
        "agent_browser_fill", "agent_browser_type",
        "agent_browser_press", "agent_browser_select",
        "agent_browser_check", "agent_browser_uncheck",
        "agent_browser_go_back", "agent_browser_go_forward",
    ]

    /// 判断客户端工具在 tainted 时是否属于需要强制确认的高风险 sink。
    /// - L4 一律算（download / calendar 写 / shell 写执行 / 第三方高危工具）。
    /// - 浏览器写/交互按白名单；`open` 只在跨域导航时算（防把数据带到别的站点）。
    /// - fs 写/编辑算；fs 读与只读 shell 不算（外带数据仍需浏览器写或 open，已门控）。
    static func isTaintSink(
        flatName: String,
        level: Int,
        crossHostNavigation: Bool = false
    ) -> Bool {
        if level >= 4 { return true }
        if flatName == "browser__agent_browser_open" { return crossHostNavigation }
        if flatName.hasPrefix("browser__") {
            let function = String(flatName.dropFirst("browser__".count))
            return taintSinkBrowserFuncs.contains(function)
        }
        return flatName == "fs__write" || flatName == "fs__edit"
    }
}

/// 「等级 → 要不要弹确认条」的唯一映射。
///
/// 语义（改 `ToolRiskLevels` 前先读这段）：
/// - L1 / L2：免确认，直接执行。
/// - L3：**一般风险，默认免确认**（打开网址、浏览器交互等）。唯一例外是 fs 工具的 L3——registry 的
///   fs 分支把「写文件」和「读未授权路径」都算成 3（后者兼作「批准后临时授权该路径」的入口），必须确认。
/// - L4：**高危，必弹红色确认条**，且拿到红色 UI「请求执行高危操作」。当前有：shell 写/执行、
///   browser 的写盘（download）、日历的建/改/删（会同步到手机）。
///
/// 两个运行时开关（都只影响确认条，不影响硬拦截：命令白名单 / 不支持语法 / 敏感文件 / 高危路径 /
/// 灾难目录 / 未授权 workdir）：
/// - `forcedL3`：敏感上下文动态升级（高敏域 / http 明文页 / 用户标签写入授权），**默认任何情况都必须确认**
///   （防注入最后一道）。
/// - `fullTrust`：全局「完全信任」，**优先于 forcedL3**：常规确认都不弹，任意目录可读写。
///   例外是 `mandatory`：浏览器操作用户自己的标签、以及 tainted 后的高风险 sink（每 turn 首次），
///   全信任下仍确认。
///   硬拦截不变（见 `SensitiveFileBlocker` 与 shell 解析器）。
nonisolated enum ToolConfirmPolicy {

    enum Requirement {
        /// 免确认，直接执行。
        case none
        /// 弹常规确认条。
        case confirm
        /// 弹红色确认条（`ToolConfirmation.hardened`）。
        case hardened
    }

    static func requirement(
        level: Int,
        isFileSystemTool: Bool,
        forcedL3: Bool = false,
        fullTrust: Bool = false,
        mandatory: Bool = false
    ) -> Requirement {
        // mandatory 优先于 fullTrust：用户标签写 / tainted sink 的确认不能被全信任吃掉。
        if mandatory { return level >= 4 ? .hardened : .confirm }
        // fullTrust 优先：连 forcedL3（防注入）也不弹；硬拦截在各自执行层兜底。
        if fullTrust { return .none }
        if forcedL3 { return level >= 4 ? .hardened : .confirm }
        if level >= 4 { return .hardened }
        if level == 3, isFileSystemTool { return .confirm }
        return .none
    }
}

/// tainted sink 的「每轮确认一次」记录。
///
/// key 用服务端下发的 `turn_id`：用户每发一条消息，服务端 taint 重置、turn 变化，
/// 新 turn 必须重新确认；同一 turn 内用户允许一次后，后续 sink 不再重复弹。
/// 缺 turn 上下文（异常 payload / 旧客户端）时维持逐次确认。
nonisolated struct TaintConfirmationStore {
    private var confirmedTurns: Set<String> = []
    private let capacity = 32

    func needsConfirm(turnID: String?) -> Bool {
        guard let turnID, !turnID.isEmpty else { return true }
        return !confirmedTurns.contains(turnID)
    }

    mutating func markConfirmed(turnID: String?) {
        guard let turnID, !turnID.isEmpty else { return }
        // 只保留最近一小段窗口；超限清空比逐个淘汰简单，代价是最多多弹一次。
        if confirmedTurns.count >= capacity { confirmedTurns.removeAll(keepingCapacity: true) }
        confirmedTurns.insert(turnID)
    }
}
