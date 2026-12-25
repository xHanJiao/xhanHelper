#if os(macOS)
import Foundation

/// 灾难脚本模式扫描（确定性，best-effort）。
/// shortcut: 子串/正则 best-effort，混淆（base64/拼接）可绕过，只挡直白灾难命令，真正隔离需 OS 沙箱。
/// 只用于高危命令（内置 l4 已有形式守卫/路径守卫；授权脚本由用户 hash 锁定不扫）。
nonisolated enum ShellDangerScanner {

    /// 提取内联代码参数（`sh -c`、`python3 -c`、`node -e`、`osascript -e` 等）。
    static func inlineCodeArguments(stages: [ShellStage]) -> [String] {
        var out: [String] = []
        for stage in stages {
            let argv = stage.argv
            guard argv.count > 2 else { continue }
            let base = ((argv[0] as NSString).lastPathComponent).lowercased()
            let isShell = ["sh", "bash", "zsh", "dash", "ksh", "csh", "tcsh", "fish"].contains(base)
            let isPython = base == "python" || base.hasPrefix("python") || base.hasPrefix("pypy")
            let isNode = ["node", "nodejs", "bun"].contains(base)
            let isDeno = base == "deno"
            let isPerlRubyLua = ["perl", "ruby", "lua", "luajit"].contains(base)
            let isPHP = base == "php"
            let isAppleScript = base == "osascript"
            var i = 1
            while i < argv.count {
                let a = argv[i]
                if isShell || isPython {
                    if a == "-c", i + 1 < argv.count { out.append(argv[i + 1]); i += 2; continue }
                } else if isNode {
                    if a == "-e" || a == "--eval" || a == "-p" || a == "--print", i + 1 < argv.count {
                        out.append(argv[i + 1]); i += 2; continue
                    }
                } else if isDeno {
                    if a == "eval", i + 1 < argv.count { out.append(argv[i + 1]); i += 2; continue }
                } else if isPerlRubyLua {
                    if a == "-e", i + 1 < argv.count { out.append(argv[i + 1]); i += 2; continue }
                } else if isPHP {
                    if a == "-r", i + 1 < argv.count { out.append(argv[i + 1]); i += 2; continue }
                } else if isAppleScript {
                    if a == "-e", i + 1 < argv.count { out.append(argv[i + 1]); i += 2; continue }
                }
                i += 1
            }
        }
        return out
    }

    /// 扫描文本列表（整条命令 + 内联代码参数 + 脚本文本）；命中返回拒绝原因（不含正文）。
    static func dangerReason(in texts: [String]) -> String? {
        for raw in texts {
            let text = normalize(raw)
            guard !text.isEmpty else { continue }
            if let reason = dangerousReason(inNormalized: text) { return reason }
        }
        return nil
    }

    private static func normalize(_ s: String) -> String {
        var stripped = s
        if let re = try? NSRegularExpression(pattern: "\u{1B}\\[[0-9;?]*[ -/]*[@-~]") {
            stripped = re.stringByReplacingMatches(
                in: s, range: NSRange(location: 0, length: (s as NSString).length), withTemplate: "")
        }
        return stripped.replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
    }

    private static func dangerousReason(inNormalized text: String) -> String? {
        let lower = text.lowercased()

        // 1) 递归强制删除灾难目标（rm -rf /、rm -r -f /、rm --recursive --force /）
        for args in rmArgumentRuns(in: lower) {
            if isRecursiveForcedRm(args), let target = catastrophicTarget(in: args) {
                return "命中灾难脚本模式：递归强制删除（\(target)），已拒绝；如为误报请改写命令"
            }
        }

        // 2) 脚本 API 直接删灾难目录（shutil.rmtree('/') / os.remove / Path.unlink）
        if let target = catastrophicApiCallTarget(in: lower) {
            return "命中灾难脚本模式：脚本删除系统/用户目录（\(target)），已拒绝；如为误报请改写命令"
        }

        // 3) 磁盘/分区破坏
        if isDiskDestroy(lower) {
            return "命中灾难脚本模式：磁盘/分区破坏操作，已拒绝"
        }

        // 4) 递归改权限到灾难目录
        if let target = recursivePermChangeTarget(in: lower) {
            return "命中灾难脚本模式：递归修改系统/用户目录权限（\(target)），已拒绝"
        }

        // 5) base64 等解码后管道给 shell
        if matches(lower, #"\bbase64\b[^\n|]*\|\s*(?:sh|bash|zsh|python3?|perl|node)\b"#) {
            return "命中灾难脚本模式：解码内容管道给 shell 执行，已拒绝"
        }

        // 6) 直接写磁盘设备 / LaunchAgents 写入 / 关闭 SIP
        if matches(lower, #"(?:>\s*/dev/(?:disk|rdisk|sd|nvme)|\bof=/dev/(?:disk|rdisk|sd|nvme))"#) {
            return "命中灾难脚本模式：直接写入磁盘设备，已拒绝"
        }
        if isLaunchAgentWrite(lower) {
            return "命中灾难脚本模式：写入/修改系统启动项（LaunchAgents/LaunchDaemons），已拒绝"
        }
        if matches(lower, #"\bcsrutil\b[^\n;&|]*\bdisable\b"#) {
            return "命中灾难脚本模式：修改系统完整性保护（csrutil disable），已拒绝"
        }

        // 7) 破坏性操作 + 灾难路径/硬拦配置 同时出现
        if let destructive = destructiveOperation(in: lower),
           let mention = catastrophicMentions(in: text).first {
            return "命中灾难脚本模式：\(destructive) 作用于灾难路径（\(mention)），已拒绝"
        }
        return nil
    }

    // MARK: - rm 解析

    private static func rmArgumentRuns(in text: String) -> [String] {
        guard let re = try? NSRegularExpression(pattern: #"(?:^|[^A-Za-z0-9_])rm\s+([^\n;&|)]*)"#) else { return [] }
        let ns = text as NSString
        return re.matches(in: text, range: NSRange(location: 0, length: ns.length)).compactMap { m in
            guard m.numberOfRanges > 1 else { return nil }
            return ns.substring(with: m.range(at: 1))
        }
    }

    private static func isRecursiveForcedRm(_ args: String) -> Bool {
        let tokens = shellWords(args)
        var recursive = false
        var force = false
        for t in tokens {
            if t == "--recursive" { recursive = true }
            if t == "--force" || t == "--no-preserve-root" { if t == "--force" { force = true } }
            if t.hasPrefix("-"), !t.hasPrefix("--"), t.count > 1 {
                let flags = t.dropFirst()
                if flags.contains("r") || flags.contains("R") { recursive = true }
                if flags.contains("f") { force = true }
            }
        }
        return recursive && force
    }

    private static func catastrophicTarget(in args: String) -> String? {
        for t in shellWords(args) where !t.hasPrefix("-") {
            let cleaned = stripQuotes(t)
            if isCatastrophicToken(cleaned) { return cleaned }
        }
        return nil
    }

    private static func shellWords(_ s: String) -> [String] {
        var out: [String] = []
        var cur = ""
        var quote: Character?
        for ch in s {
            if let q = quote {
                if ch == q { quote = nil } else { cur.append(ch) }
                continue
            }
            if ch == "'" || ch == "\"" {
                quote = ch
                continue
            }
            if ch == " " || ch == "\t" {
                if !cur.isEmpty { out.append(cur); cur = "" }
            } else {
                cur.append(ch)
            }
        }
        if !cur.isEmpty { out.append(cur) }
        return out.map(stripQuotes)
    }

    private static func stripQuotes(_ s: String) -> String {
        s.trimmingCharacters(in: CharacterSet(charactersIn: " \t\n'\"`"))
    }

    // MARK: - 灾难路径

    static func isCatastrophicToken(_ raw: String) -> Bool {
        var t = stripQuotes(raw).lowercased()
        // `/*` 等同根目录
        if t.hasSuffix("/*") { t = String(t.dropLast(1)) }
        if t == "$home" || t == "${home}" { t = NSHomeDirectory().lowercased() }
        if t.hasPrefix("~") {
            let rest = String(t.dropFirst())
            if rest.isEmpty || rest.hasPrefix("/") {
                t = NSHomeDirectory().lowercased() + rest
            }
        }
        while t.count > 1 && t.hasSuffix("/") { t.removeLast() }
        guard !t.isEmpty else { return false }
        if t == "/" || t == "/users" { return true }

        let homeRaw = NSHomeDirectory().lowercased()
        let homeResolved = FsPath.resolve(NSHomeDirectory()).lowercased()
        let homes = Set([homeRaw, homeResolved])
        for home in homes {
            if t == home { return true }
            let userDirs = ["/desktop", "/documents", "/downloads", "/library", "/movies", "/music",
                            "/pictures", "/public", "/applications"]
            for d in userDirs where t == home + d { return true }
            // 硬拦配置/启动项：目录本身及子路径都算灾难
            let hardPaths = ["/.ssh", "/.gnupg", "/.aws", "/.kube", "/.docker", "/.zshrc", "/.zshenv",
                             "/.zprofile", "/.bashrc", "/.bash_profile", "/.profile", "/library/keychains",
                             "/library/launchagents", "/library/launchdaemons"]
            for hp in hardPaths where t == home + hp || t.hasPrefix(home + hp + "/") {
                return true
            }
        }
        let systemDirs = ["/system", "/library", "/applications", "/usr", "/bin", "/sbin",
                          "/opt", "/etc", "/private", "/var", "/volumes", "/etc/sudoers.d"]
        for d in systemDirs where t == d || t.hasPrefix(d + "/") { return true }
        return false
    }

    static func catastrophicMentions(in text: String) -> [String] {
        let pattern = #"(?i)(?:\$\{?home\}?|~/[^\s'"`);,|&]*|~|/users/[a-z0-9_.-]+(?:/[^\s'"`);,|&]*)?|/(?:system|library|applications|usr|bin|sbin|opt|etc|private|var|volumes)(?:/[^\s'"`);,|&]*)?|(?<![\w:/])/(?=\*?(?:[\s'"`),;&|]|$)))"#
        guard let re = try? NSRegularExpression(pattern: pattern) else { return [] }
        let ns = text as NSString
        var out: [String] = []
        for m in re.matches(in: text, range: NSRange(location: 0, length: ns.length)) {
            var token = stripQuotes(ns.substring(with: m.range))
            token = token.trimmingCharacters(in: CharacterSet(charactersIn: "),;&|"))
            if !token.isEmpty, isCatastrophicToken(token) { out.append(token) }
            if out.count >= 3 { break }
        }
        return out
    }

    // MARK: - 脚本 API / 磁盘 / 权限

    private static func catastrophicApiCallTarget(in lower: String) -> String? {
        let patterns = [
            #"(?:shutil\.rmtree|\brmtree|\brm_rf|fileutils\.rm_rf|os\.remove|os\.unlink|os\.rmdir|os\.removedirs)\s*\(\s*([^,)\n]+)"#,
            #"\bpath\s*\(\s*([^,)\n]+)\s*\)\s*\.\s*(?:unlink|rmdir)\s*\("#,
        ]
        for pattern in patterns {
            guard let re = try? NSRegularExpression(pattern: pattern) else { continue }
            let ns = lower as NSString
            for m in re.matches(in: lower, range: NSRange(location: 0, length: ns.length)) where m.numberOfRanges > 1 {
                var arg = stripQuotes(ns.substring(with: m.range(at: 1)))
                if let eq = arg.firstIndex(of: "="), arg[..<eq].allSatisfy({ $0.isLetter || $0 == "_" }) {
                    arg = stripQuotes(String(arg[arg.index(after: eq)...]))
                }
                // Python 字符串前缀 r/b/f/u
                while let first = arg.first, "rbfu".contains(first), arg.count > 1,
                      (arg.dropFirst().first == "'" || arg.dropFirst().first == "\"") {
                    arg = stripQuotes(String(arg.dropFirst()))
                }
                arg = stripQuotes(arg)
                if isCatastrophicToken(arg) { return arg }
            }
        }
        return nil
    }

    private static func isDiskDestroy(_ lower: String) -> Bool {
        if matches(lower, #"\bmkfs(\.[a-z0-9]+)?\b"#) { return true }
        if matches(lower, #"\bdiskutil\s+(?:erase\w*|zerodisk|secureerase|partitiondisk|apfs\s+delete)\b"#) { return true }
        if matches(lower, #"\bdd\b[^\n;&|]*\bof=/dev/"#) { return true }
        return false
    }

    private static func recursivePermChangeTarget(in lower: String) -> String? {
        guard let re = try? NSRegularExpression(pattern: #"\b(?:chmod|chown)\b([^\n;&|]*)"#) else { return nil }
        let ns = lower as NSString
        for m in re.matches(in: lower, range: NSRange(location: 0, length: ns.length)) where m.numberOfRanges > 1 {
            let args = ns.substring(with: m.range(at: 1))
            let tokens = shellWords(args)
            var recursive = false
            var targets: [String] = []
            for t in tokens {
                if t == "--recursive" { recursive = true; continue }
                if t.hasPrefix("-"), !t.hasPrefix("--") {
                    if t.dropFirst().contains("r") || t.dropFirst().contains("R") { recursive = true }
                    continue
                }
                if !t.isEmpty { targets.append(t) }
            }
            if recursive, let target = targets.first(where: { isCatastrophicToken($0) }) { return target }
        }
        return nil
    }

    private static func isLaunchAgentWrite(_ lower: String) -> Bool {
        guard lower.contains("launchagents") || lower.contains("launchdaemons") else { return false }
        if matches(lower, #"(?:>|\bcp\b|\bmv\b|\binstall\b|\btee\b|\bwrite\b|\bwrite_text\b|\bplistlib\b|\bplist\b|defaults\s+write|launchctl\s+(?:load|bootstrap|submit|enable)|open\s*\([^)]*['"](?:w|a)['"])"#) {
            return true
        }
        return false
    }

    private static func destructiveOperation(in lower: String) -> String? {
        if matches(lower, #"\bchmod\b[^\n;&|]*\s(?:-r\b|-R\b|--recursive\b)"#)
            || matches(lower, #"\bchown\b[^\n;&|]*\s(?:-r\b|-R\b|--recursive\b)"#) {
            return "递归修改权限"
        }
        if matches(lower, #"\bdefaults\s+write\b"#) { return "defaults write" }
        if matches(lower, #"\blaunchctl\b"#) { return "launchctl" }
        if matches(lower, #"\bcsrutil\b"#) { return "csrutil" }
        if matches(lower, #"\b(?:shutil\.rmtree|\brmtree|\brm_rf|os\.remove|os\.unlink|os\.rmdir|os\.removedirs)\s*\("#) {
            return "删除操作"
        }
        if matches(lower, #"\bdiskutil\s+erase"#) { return "diskutil erase" }
        if matches(lower, #"(?:>\s*/dev/|\bof=/dev/)"#) { return "写磁盘设备" }
        if matches(lower, #"\bbase64\b[^\n|]*\|\s*(?:sh|bash|zsh)\b"#) { return "解码管道执行" }
        return nil
    }

    private static func matches(_ text: String, _ pattern: String) -> Bool {
        guard let re = try? NSRegularExpression(pattern: pattern, options: [.caseInsensitive]) else { return false }
        return re.firstMatch(in: text, range: NSRange(location: 0, length: (text as NSString).length)) != nil
    }
}
#endif
