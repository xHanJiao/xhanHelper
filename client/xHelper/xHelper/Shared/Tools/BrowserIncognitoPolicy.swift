import Foundation

/// 无痕模式的纯判定（SwiftPM `BrowserIncognitoPolicyCore` 可测；视图与 Provider 只调用，不重复条件）。
enum BrowserIncognitoPolicy {
    /// 是否写浏览历史 / 抓 favicon：无痕 tab 都不做（对标 Chrome）。
    static func recordsHistory(isIncognito: Bool) -> Bool { !isIncognito }

    /// 地址栏建议是否合并历史：无痕 tab 只提示收藏，不提示历史。
    static func includesHistorySuggestions(isIncognito: Bool) -> Bool { !isIncognito }

    /// 历史面板「清缓存」应清的 WK store：无痕上下文只清无痕 store（没有就 no-op），绝不碰默认 store。
    enum CacheClearTarget: Equatable {
        case `default`
        case incognito
        case none
    }

    static func cacheClearTarget(isIncognito: Bool, hasIncognitoWKStore: Bool) -> CacheClearTarget {
        guard isIncognito else { return .default }
        return hasIncognitoWKStore ? .incognito : .none
    }
}
