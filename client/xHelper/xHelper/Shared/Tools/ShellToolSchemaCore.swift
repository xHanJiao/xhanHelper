#if os(macOS)
import Foundation

/// `shell__run` 客户端 schema 描述（worker / client_tools 上报用）的纯逻辑构建。
/// 主循环 canonical 描述在服务端；这里只给客户端上报的 `client_tools` 用。
/// 授权清单一变化描述随之变化（空/非空均字节稳定；按 path 升序）。
nonisolated enum ShellToolSchemaCore {
    static let highRiskExamples = "python3、node、npx、uv、curl、sh、wget、osascript 等"

    static func runDescription(
        authorizations: [CommandAuthorizationEntry],
        fullTrust: Bool,
        directoryBlock: String
    ) -> String {
        let workdirRule = fullTrust
            ? "- 工作目录（workdir）默认是 Agent 工作区；完全信任已开启：任意目录可读写（敏感文件 / 灾难目录硬拦仍在）。"
            : "- 工作目录（workdir）默认是 Agent 工作区；命令里引用的文件路径同样必须在可访问目录内，否则会被拒绝。"
        let authorizedSection = authorizedListBlock(authorizations)
        return """
        在用户 Mac 上执行一条终端命令，用于了解项目/环境现状（git status、ls、grep），
        以及做只读文本处理（sort/uniq/cut/jq）、文件增删改（rm/mv/cp/mkdir/touch）、git 写操作（add/commit/checkout）。

        用法：
        - **按风险分级执行**：只读命令免确认；写/删/移动、git 写操作等为红色强制确认（工作区内也需确认）；用户拒绝则不执行。
        - 只读命令：ls/rg/grep/head/sort/uniq/cut/tr/nl/column/jq 等，以及 git 只读（status/log/show/diff/branch -l/…）。
        - 受限命令：find（禁 -exec/-delete 等）、sed（禁 -i/-f 与 e/w/r）、awk（禁 -f 与 system/getline/输出重定向）。
        - git 只做只读与明确写（add/commit/checkout/switch/restore/reset/clean/merge/rebase/cherry-pick/revert/stash/tag/branch/remote）。
        - **高危命令**（\(highRiskExamples)）：无需预先授权，可直接请求，但**每次执行都会由用户确认**（全局完全信任也不能跳过）；被拒绝后不要原样重试。
        - 解释器/包管理器/网络/系统类命令只走上面的「高危命令」确认规则，不要尝试绕过；读/写文件优先用 fs__read / fs__write / fs__edit。
        - 未授权普通命令会被拒绝（不弹确认），需要时请让用户在「首页 更多 → 工具 → 本地命令授权」添加具体可执行文件。
        - 裸名只在固定 PATH（/usr/bin、/bin、/usr/sbin、/sbin、/usr/local/bin、/opt/homebrew/bin）查找；自定义安装路径（nvm/venv/Homebrew 外的目录等）请用绝对路径。
        \(authorizedSection)
        - 支持管道与串联：|  &&  ||  ;
        - 不支持：变量展开（$VAR）、通配符（* ? ~）、重定向（> <）、cd、后台（&）。
          需要切换目录用 workdir 参数；需要找文件可以用 fs__glob。
        \(workdirRule)

        \(directoryBlock)
        - 输出**硬上限 2MB**：命令产生超过 2MB 输出时，超出的字节会被**丢弃且无法恢复**。
          输出可能很大时务必在源头收窄：| head -50、| tail -100、git log --max-count=20 --oneline、按范围分页。
        - 注入上下文约 20KB：超过的部分自动落盘并返回 output_path（output 字段只是尾部预览）。
          output_path 只能由 fs__工具读取（shell 无权限）：用 fs__grep 定位或 fs__read(output_path, ...) 续读落盘内容。
        - 返回 JSON：output（合并 stdout+stderr；截断时为尾部预览）、exit_code、timed_out；
          截断时含 truncated / stored_bytes / output_path。**若 capture_truncated=true，说明命中 2MB 采集上限、
          超出部分已丢失，output_path 里也不是完整输出**，此时必须改用更小的命令重新获取。
        """
    }

    /// 已授权免确认清单（按 path 升序；空表返回空串，不产生可变空段）。
    static func authorizedListBlock(_ authorizations: [CommandAuthorizationEntry]) -> String {
        guard !authorizations.isEmpty else { return "" }
        let sorted = authorizations.sorted { $0.path < $1.path }
        let lines = sorted.map { entry -> String in
            let name = CommandAuthorizationCore.normalizeName(entry.name)
            let path = CommandAuthorizationCore.sanitizeControlText(entry.path)
            var line = "- \(escapeXML(name)) (`\(escapeXML(path))`)"
            let usage = CommandAuthorizationCore.normalizeUsage(entry.usage)
            if !usage.isEmpty {
                line += "：\(escapeXML(usage))"
            }
            return line
        }
        return "已授权免确认命令（直接用绝对路径调用）：\n" + lines.joined(separator: "\n")
    }

    static func escapeXML(_ s: String) -> String {
        s.replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
            .replacingOccurrences(of: "\"", with: "&quot;")
            .replacingOccurrences(of: "'", with: "&#39;")
    }
}
#endif
