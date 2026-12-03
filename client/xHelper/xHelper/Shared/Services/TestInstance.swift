#if os(macOS)
import Darwin
import Foundation

/// UI 测试多实例：在 `main()` 最早期把 slug / 数据根 / 端口写进进程环境。
///
/// 为什么走环境变量：数据根名在三个分属不同 SwiftPM target 的文件里各有一份
/// （`LocalPaths` / `ToolsDataRoot` / `LocalToolResultStore`），彼此不能引用；
/// 入口写一次、三处读同一份，`LocalBackendManager` 的启动一致性断言才不会炸。
///
/// slug 来源（仅 Debug）：
/// - `--test-instance <slug>`（或 `--test-instance=<slug>`）；
/// - 否则取 bundle id `xhanx.cn.xHelperMac.dev.<slug>` 的后缀。
/// Release 不解析、不写环境（`bootstrapIfNeeded` 是空实现）。
nonisolated enum TestInstance {
    static let bundlePrefix = "xhanx.cn.xHelperMac.dev."
    static let dataRootPrefix = "xhanHelper-dev-"

    #if DEBUG
    static func bootstrapIfNeeded() {
        guard let slug = resolveSlug() else { return }
        let root = dataRootPrefix + slug
        setenv("XHAN_UITEST_SLUG", slug, 1)
        setenv("XHAN_UITEST_DATA_ROOT_NAME", root, 1)
        // 远程测试模式：连外部 dev 服务器（`make dev` 的 :8080），不起内嵌后端。
        if ProcessInfo.processInfo.arguments.contains("--test-remote-server") {
            setenv("XHAN_UITEST_REMOTE_SERVER", "1", 1)
        }
        // 18924 起 50 个槽位；同机多个实例撞槽时顺延。
        setenv("XHAN_UITEST_BACKEND_PORT", String(pickPort(from: 18924 + Int(stableHash(slug) % 50))), 1)
        // CEF CDP（P0b 用）：19024 起 50 个槽位。
        setenv("XHAN_UITEST_CDP_PORT", String(pickPort(from: 19024 + Int(stableHash(slug) % 50))), 1)
    }
    #else
    static func bootstrapIfNeeded() {}
    #endif

    #if DEBUG
    static func resolveSlug() -> String? {
        let args = ProcessInfo.processInfo.arguments
        if let i = args.firstIndex(of: "--test-instance"), i + 1 < args.count {
            return sanitize(args[i + 1])
        }
        if let arg = args.first(where: { $0.hasPrefix("--test-instance=") }) {
            return sanitize(String(arg.dropFirst("--test-instance=".count)))
        }
        guard let bid = Bundle.main.bundleIdentifier else { return nil }
        return slug(fromBundleID: bid)
    }
    #endif

    /// `xhanx.cn.xHelperMac.dev.<slug>` → slug；默认 Debug id（无后缀）返回 nil。
    static func slug(fromBundleID bid: String) -> String? {
        guard bid.hasPrefix(bundlePrefix) else { return nil }
        return sanitize(String(bid.dropFirst(bundlePrefix.count)))
    }

    /// 只留小写字母/数字/连字符，连续非法字符压成一个 `-`，首尾去 `-`，最长 20。
    static func sanitize(_ raw: String) -> String? {
        var out = ""
        var pendingDash = false
        for ch in raw.lowercased() {
            if (ch >= "a" && ch <= "z") || (ch >= "0" && ch <= "9") {
                if pendingDash, !out.isEmpty { out.append("-") }
                pendingDash = false
                out.append(ch)
            } else {
                pendingDash = true
            }
            if out.count >= 20 { break }
        }
        return out.isEmpty ? nil : out
    }

    /// FNV-1a：给端口槽位一个跨进程稳定的偏移。
    static func stableHash(_ s: String) -> UInt32 {
        var hash: UInt32 = 2_166_136_261
        for byte in s.utf8 {
            hash ^= UInt32(byte)
            hash = hash &* 16_777_619
        }
        return hash
    }

    /// 从 start 起找一个能 bind 的回环端口；全被占则返回 start（后端会报地址占用）。
    static func pickPort(from start: Int) -> Int {
        for offset in 0..<50 where isPortFree(start + offset) {
            return start + offset
        }
        return start
    }

    private static func isPortFree(_ port: Int) -> Bool {
        guard port > 0, port <= 65_535 else { return false }
        let fd = socket(AF_INET, SOCK_STREAM, 0)
        guard fd >= 0 else { return false }
        defer { close(fd) }
        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = in_port_t(UInt16(port).bigEndian)
        addr.sin_addr = in_addr(s_addr: inet_addr("127.0.0.1"))
        let bound = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        return bound == 0
    }
}
#endif
