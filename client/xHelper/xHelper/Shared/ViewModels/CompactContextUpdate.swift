import Foundation

/// 手动压缩成功后，用返回的 `tokens_before / tokens_after` 差值即时修正输入栏圆环的 contextTokens。
///
/// 口径：compaction 的 tokens 是「有效历史」估算（不含 system prompt / tools / 资源区），
/// 而 `contextTokens` 是上一轮真实 `prompt_tokens`（整份请求）；两者口径不同，只按差值下调，
/// 下一轮聊天 `done` 的真实 `context_tokens` 会覆盖。
enum CompactContextUpdate {
    /// 返回修正后的 contextTokens；nil 表示不更新（旧后端缺字段 / 压缩未减少 token）。
    static func adjustedTokens(current: Int, tokensBefore: Int?, tokensAfter: Int?) -> Int? {
        guard let before = tokensBefore, let after = tokensAfter else { return nil }
        let saved = before - after
        guard saved > 0 else { return nil }
        return max(0, current - saved)
    }
}
