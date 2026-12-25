#if os(macOS)
import Foundation

nonisolated struct ShellScriptCollection: Equatable, Sendable {
    let scripts: [ShellExplainScript]
    /// 客户端钳制 ≤20（服务端同口径校验）。
    let uninspectedScripts: Int
}

/// 收集高危解释器命令的脚本文件内容（供灾难扫描 + Flash 摘要共用同一份结果，只读一次）。
/// 规则：每个脚本完整文件 ≤16KB、最多 3 个、总 content ≤32KB；超限/读不到/不满足条件不附带并计数（不截断）。
nonisolated enum ShellScriptCollector {
    static let maxScripts = 3
    static let maxScriptBytes = 16384
    static let maxTotalBytes = 32768
    static let maxUninspected = 20

    static func clampUninspected(_ count: Int) -> Int {
        max(0, min(count, maxUninspected))
    }

    static func collect(
        stages: [ShellStagePlan],
        workdir: String,
        fullTrust: Bool = false,
        environment: ShellPlanEnvironment = .live
    ) -> ShellScriptCollection {
        var scripts: [ShellExplainScript] = []
        var totalBytes = 0
        var uninspected = 0
        var seen = Set<String>()

        for stage in stages {
            let base = (stage.executablePath as NSString).lastPathComponent.lowercased()
            guard let scriptArg = scriptPathArgument(base: base, argv: stage.argv) else { continue }

            var raw = scriptArg
            if raw.hasPrefix("~") { raw = (raw as NSString).expandingTildeInPath }
            let abs = raw.hasPrefix("/") ? raw : (workdir as NSString).appendingPathComponent(raw)
            let resolved = environment.resolve(abs)
            if seen.contains(resolved) { continue }
            seen.insert(resolved)

            // 敏感文件 / 未授权目录 / 不存在 / 非普通文件（FIFO 等）：不读，计入未分析
            guard environment.sensitiveCheck(resolved) == nil,
                  environment.fileExists(resolved),
                  !environment.isDirectory(resolved),
                  environment.isRegularFile(resolved),
                  fullTrust || environment.isAuthorized(resolved) else {
                uninspected += 1
                continue
            }
            // 有界读取（最多 16385 字节）：实际读取字节数决定是否超限
            guard let data = environment.readFileBounded(resolved, maxScriptBytes + 1),
                  data.count <= maxScriptBytes else {
                uninspected += 1
                continue
            }
            guard scripts.count < maxScripts, totalBytes + data.count <= maxTotalBytes else {
                uninspected += 1
                continue
            }
            guard let content = String(data: data, encoding: .utf8) else {
                uninspected += 1
                continue
            }
            scripts.append(ShellExplainScript(path: resolved, content: content))
            totalBytes += data.count
        }
        return ShellScriptCollection(scripts: scripts, uninspectedScripts: clampUninspected(uninspected))
    }

    /// 识别「解释器 + 脚本文件参数」的第一个位置参数；`-c/-e/-m/-` 等内联/模块/交互形式返回 nil。
    static func scriptPathArgument(base: String, argv: [String]) -> String? {
        let args = Array(argv.dropFirst())
        let shellBases: Set<String> = ["sh", "bash", "zsh", "dash", "ksh", "csh", "tcsh", "fish"]
        let isPython = base == "python" || base.hasPrefix("python") || base == "pypy" || base.hasPrefix("pypy")
        let nodeBases: Set<String> = ["node", "nodejs"]
        let rubyPerl: Set<String> = ["ruby", "perl"]
        let luaBases: Set<String> = ["lua", "luajit"]
        let isInterpreter = shellBases.contains(base) || isPython || nodeBases.contains(base)
            || base == "deno" || base == "bun" || rubyPerl.contains(base) || base == "php"
            || luaBases.contains(base) || base == "rscript" || base == "tclsh" || base == "wish"
            || base == "osascript" || base == "swift"
        guard isInterpreter else { return nil }

        var i = 0
        // deno / bun / swift 的子命令形式
        if base == "deno" || base == "bun" {
            if let first = args.first {
                if first == "eval" { return nil }
                if ["run", "test", "compile", "bundle", "build"].contains(first) { i = 1 }
            }
        }
        if base == "swift" {
            if let first = args.first, ["run", "build", "test", "package"].contains(first) { return nil }
        }

        while i < args.count {
            let a = args[i]
            if a == "--" {
                return i + 1 < args.count ? cleanScriptArg(args[i + 1]) : nil
            }
            if a == "-" { return nil }
            if a.hasPrefix("-") {
                // 内联代码 / 模块：不读文件
                let inlineFlags: Set<String>
                switch base {
                case _ where shellBases.contains(base) || isPython:
                    inlineFlags = ["-c", "-m"]
                case _ where nodeBases.contains(base) || base == "deno" || base == "bun":
                    inlineFlags = ["-e", "--eval", "-p", "--print"]
                case _ where rubyPerl.contains(base) || luaBases.contains(base) || base == "osascript":
                    inlineFlags = ["-e"]
                case "php":
                    inlineFlags = ["-r"]
                default:
                    inlineFlags = []
                }
                if inlineFlags.contains(a) { return nil }

                // 带值的 flag：跳过参数值
                if consumesValueFlag(base: base, flag: a), !a.contains("="), i + 1 < args.count {
                    i += 2
                    continue
                }
                i += 1
                continue
            }
            return cleanScriptArg(a)
        }
        return nil
    }

    private static func cleanScriptArg(_ raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed != "-" else { return nil }
        return trimmed
    }

    private static func consumesValueFlag(base: String, flag: String) -> Bool {
        let shellBases: Set<String> = ["sh", "bash", "zsh", "dash", "ksh", "csh", "tcsh", "fish"]
        if shellBases.contains(base) {
            return ["-o", "+o", "-O", "+O", "--rcfile", "--init-file"].contains(flag)
        }
        if base == "python" || base.hasPrefix("python") || base == "pypy" || base.hasPrefix("pypy") {
            return ["-W", "-X", "-Q"].contains(flag)
        }
        if base == "node" || base == "nodejs" {
            return ["-r", "--require", "--loader", "--import", "-C", "--conditions"].contains(flag)
        }
        if base == "deno" || base == "bun" {
            return ["--config", "-c", "--env-file", "--import-map"].contains(flag)
        }
        if base == "ruby" || base == "perl" {
            return ["-I", "-r", "-M", "-m"].contains(flag)
        }
        if base == "php" {
            return ["-c", "-d", "-z"].contains(flag)
        }
        if base == "lua" || base == "luajit" {
            return ["-l"].contains(flag)
        }
        if base == "osascript" {
            return ["-l", "-s"].contains(flag)
        }
        if base == "rscript" {
            return ["-e"].contains(flag)
        }
        return false
    }
}
#endif
