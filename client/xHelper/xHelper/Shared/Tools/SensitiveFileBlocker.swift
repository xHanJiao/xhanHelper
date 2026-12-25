import Foundation

/// `nonisolated`：纯静态判定 + UserDefaults/不可变规则，允许从后台任务（shell 解析）调用。
nonisolated enum SensitiveFileBlocker {
    private static let blockedPatterns: [(pattern: String, isRegex: Bool)] = [
        (".env", false),
        (".env.", false),
        (".git-credentials", false),
        ("credentials", false),
        ("secret", false),
        ("id_rsa", false),
        ("id_ed25519", false),
        ("id_ecdsa", false),
        (".pem", false),
        ("/.ssh/", false),
    ]

    private static let blockedExtensions: Set<String> = [
        ".key",
    ]

    // MARK: - 硬性拦截层（不可豁免：任何豁免 / 授权都不放行）

    /// 本机数据根下的敏感目录（shell 授权表 / mcp 配置）：硬拦读写，但不在工具描述的「高危路径」里展示路径。
    private static let hardBlockedDataRootDirs: [String] = {
        let home = NSHomeDirectory()
        let appSupport = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?.path
            ?? (home as NSString).appendingPathComponent("Library/Application Support")
        let dataRoot = (appSupport as NSString).appendingPathComponent(ToolsDataRoot.name)
        return ["\(dataRoot)/shell", "\(dataRoot)/mcp"]
    }()

    /// 高危目录：按路径组件前缀匹配（$HOME 锚定 + 系统）。
    private static let hardBlockedDirs: [String] = {
        let home = NSHomeDirectory()
        return [
            "\(home)/.ssh",
            "\(home)/.gnupg",
            "\(home)/.aws",
            "\(home)/.kube",
            "\(home)/.docker",
            "\(home)/Library/Keychains",
            "\(home)/Library/LaunchAgents",
            "\(home)/Library/LaunchDaemons",
            "/Library/LaunchAgents",
            "/Library/LaunchDaemons",
            "/etc/sudoers.d",
        ]
    }()

    /// 高危文件：精确匹配（$HOME 锚定 + 系统）。写进去 ≈ 任意代码执行 / 凭证泄露。
    private static let hardBlockedFiles: [String] = {
        let home = NSHomeDirectory()
        return [
            "\(home)/.zshrc", "\(home)/.zshenv", "\(home)/.zprofile",
            "\(home)/.zlogin", "\(home)/.zlogout", "\(home)/.zsh_history",
            "\(home)/.bashrc", "\(home)/.bash_profile", "\(home)/.bash_login",
            "\(home)/.bash_history", "\(home)/.profile", "\(home)/.inputrc",
            "\(home)/.netrc", "\(home)/.npmrc", "\(home)/.pypirc",
            "\(home)/.git-credentials", "\(home)/.wgetrc", "\(home)/.curlrc",
            "\(home)/.config/fish/config.fish",
            "\(home)/.config/gh/hosts.yml",
            "/etc/passwd", "/etc/shadow", "/etc/master.passwd", "/etc/sudoers",
        ]
    }()

    /// 硬性拦截路径的展示名（目录 + 文件，HOME 缩写为 `~`）。供提示文案用。
    /// 不包含本机数据根的 shell/mcp 目录（避免把配置路径写进给模型看的工具描述）。
    static var hardBlockedDisplayPaths: [String] {
        (hardBlockedDirs + hardBlockedFiles).map(abbreviateHome)
    }

    /// `NSHomeDirectory()` 前缀替换为 `~`（仅展示用，`/` 根特判）。
    static func abbreviateHome(_ path: String) -> String {
        let home = (NSHomeDirectory() as NSString).standardizingPath
        let resolved = (path as NSString).standardizingPath
        if resolved == home { return "~" }
        if resolved.hasPrefix(home + "/") { return "~" + resolved.dropFirst(home.count) }
        return resolved
    }

    private static func normalized(_ path: String) -> String {
        trimTrailingSlash((path as NSString).standardizingPath).lowercased()
    }

    /// 路径组件前缀匹配（`/` 根目录特判，避免拼出 `//`）。
    private static func isWithin(_ path: String, _ root: String) -> Bool {
        path == root || path.hasPrefix(root == "/" ? "/" : root + "/")
    }

    /// 是否命中硬性拦截（目录按组件前缀、文件精确）。不受豁免影响。
    static func isHardBlocked(_ path: String) -> Bool {
        let resolved = normalized(path)
        for dir in hardBlockedDirs + hardBlockedDataRootDirs where isWithin(resolved, normalized(dir)) {
            return true
        }
        return hardBlockedFiles.contains { resolved == normalized($0) }
    }

    /// 路径是否为任一硬性拦截路径的祖先目录（含自身）——递归命令的根目录判定用。
    static func isAncestorOfHardPath(_ path: String) -> Bool {
        let resolved = normalized(path)
        for hp in hardBlockedDirs + hardBlockedDataRootDirs + hardBlockedFiles where isWithin(normalized(hp), resolved) {
            return true
        }
        return false
    }

    // MARK: - 灾难目录（全信任下防止整目录删除/移动/改权限）

    /// 用户数据根：只保护目录本身及其祖先（子目录放行，项目目录可正常删）。
    private static let catastrophicUserDirs: [String] = {
        let home = NSHomeDirectory()
        return [
            "\(home)/Desktop", "\(home)/Documents", "\(home)/Downloads",
            "\(home)/Library", "\(home)/Movies", "\(home)/Music",
            "\(home)/Pictures", "\(home)/Public", "\(home)/Applications",
        ]
    }()

    /// 系统根：落在目录内一律保护（子目录也不许写/删）。
    /// `/var` / `/private/var` 只保护根本身（下面 exact），否则 `/var/folders` 里的临时目录也会被误杀。
    private static let catastrophicSystemRoots: [String] = [
        "/System", "/Library", "/Applications", "/usr", "/bin", "/sbin",
        "/opt", "/etc", "/private/etc",
        "/private/var/db", "/private/var/log", "/private/var/root",
    ]

    /// 只保护根本身的临时/特殊目录（`/tmp` 是 `/private/tmp` 的 symlink）。
    private static let catastrophicExactDirs: [String] = [
        "/", "/private", "/tmp", "/private/tmp", "/var", "/private/var", "/Volumes",
    ]

    /// 用户灾难目录：目标是目录本身或它的祖先。子目录（项目）不拦。
    static func isCatastrophicUserPath(_ path: String) -> Bool {
        let resolved = normalized(path)
        for dir in catastrophicUserDirs {
            let d = normalized(dir)
            if resolved == d || isWithin(d, resolved) { return true }
        }
        return false
    }

    /// 系统保护目录：目标是目录本身或目录内子路径。
    /// **不**把「系统目录的祖先」算进来：`/private/var` 是 `/private/var/db` 的祖先，
    /// 但它本身由 exact 清单保护，`cp file /var` 这种日常操作不能被子树判定误杀。
    static func isCatastrophicSystemPath(_ path: String) -> Bool {
        let resolved = normalized(path)
        for dir in catastrophicSystemRoots where isWithin(resolved, normalized(dir)) {
            return true
        }
        return false
    }

    /// 只保护根本身的目录。
    static func isCatastrophicExactPath(_ path: String) -> Bool {
        let resolved = normalized(path)
        return catastrophicExactDirs.contains { resolved == normalized($0) }
    }

    /// 外置卷根（`/Volumes/<卷名>`）：只对破坏性命令生效。
    /// `/Volumes` 本身走 exact；卷内具体文件/子目录放行，避免把整块外置盘误判成系统目录。
    static func isCatastrophicVolumeRoot(_ path: String) -> Bool {
        let resolved = normalized(path) // 已 lowercased
        let prefix = "/volumes/"
        guard resolved.hasPrefix(prefix) else { return false }
        let rest = resolved.dropFirst(prefix.count)
        return !rest.isEmpty && !rest.contains("/")
    }

    /// 以上三类并集（文档/单测用；shell 守卫需要区分时才分别调用）。
    static func isCatastrophicTarget(_ path: String) -> Bool {
        isCatastrophicUserPath(path) || isCatastrophicSystemPath(path) || isCatastrophicExactPath(path)
    }

    /// fs 写/编辑目标是否落在系统保护目录。
    /// 全信任下 `isAuthorized` 恒 true，若不拦，`fs__write` 可往 `/usr/local/bin`、
    /// `/opt/homebrew/bin` 写同名可执行文件，后续 shell 的固定 PATH 会优先执行它。
    static func isProtectedWriteTarget(_ path: String) -> Bool {
        isCatastrophicSystemPath(path) || isCatastrophicExactPath(path) || isHardBlocked(path)
    }

    // MARK: - 豁免列表（独立于授权目录：只解除敏感锁，不动授权锁）

    static let exemptionsKey = "fs_sensitive_exempt_paths"

    static var exemptPaths: [String] {
        get { UserDefaults.standard.stringArray(forKey: exemptionsKey) ?? [] }
        set { UserDefaults.standard.set(newValue, forKey: exemptionsKey) }
    }

    static func addExemption(_ path: String) {
        let resolved = (path as NSString).standardizingPath
        // 硬性拦截路径不可豁免
        guard !isHardBlocked(resolved) else { return }
        var paths = exemptPaths
        if !paths.contains(where: { ($0 as NSString).standardizingPath.lowercased() == resolved.lowercased() }) {
            paths.append(resolved)
            exemptPaths = paths
        }
    }

    static func removeExemption(_ path: String) {
        let resolved = (path as NSString).standardizingPath
        var paths = exemptPaths
        paths.removeAll { ($0 as NSString).standardizingPath.lowercased() == resolved.lowercased() }
        exemptPaths = paths
    }

    /// 路径组件级前缀匹配（大小写不敏感，APFS 默认大小写不敏感，与授权管理一致）。
    /// 注意必须按组件匹配：豁免 "…/.git" 不应豁免 "…/.git-credentials"（兄弟文件）。
    static func isExempted(_ path: String) -> Bool {
        let resolved = trimTrailingSlash((path as NSString).standardizingPath).lowercased()
        for p in exemptPaths {
            let candidate = trimTrailingSlash((p as NSString).standardizingPath).lowercased()
            if resolved == candidate || resolved.hasPrefix(candidate + "/") {
                return true
            }
        }
        return false
    }

    private static func trimTrailingSlash(_ path: String) -> String {
        var p = path
        while p.hasSuffix("/"), p.count > 1 {
            p.removeLast()
        }
        return p
    }

    static func check(_ path: String) -> String? {
        let resolved = (path as NSString).standardizingPath

        // 硬性拦截层最先判定：高危路径，豁免 / 授权一律无效
        if isHardBlocked(resolved) {
            return "BLOCKED: 高危路径，硬性拦截（不可豁免）：\(resolved)"
        }

        // 豁免优先：用户显式放行的路径跳过后续敏感规则（仍受授权目录锁约束）
        if isExempted(resolved) {
            return nil
        }

        // .git 内部（与 glob 的 --glob=!**/.git/** 对齐，避免幽灵文件）
        if resolved.contains("/.git/") || resolved.hasSuffix("/.git") {
            return "BLOCKED: cannot access git internals (.git): \(resolved)"
        }

        let fileName = (resolved as NSString).lastPathComponent.lowercased()
        let ext = (resolved as NSString).pathExtension.lowercased()

        if !ext.isEmpty, ext != "pub", blockedExtensions.contains(".\(ext)") {
            return "BLOCKED: cannot access sensitive file type (.\(ext)): \(resolved)"
        }

        for (pattern, _) in blockedPatterns {
            if fileName.contains(pattern) {
                return "BLOCKED: cannot access sensitive file: \(resolved)"
            }
        }

        return nil
    }
}
