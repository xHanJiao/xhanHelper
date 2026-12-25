#if os(macOS)
import Foundation
import CryptoKit
import Darwin

/// 具体工具授权条目（存 `<ToolsDataRoot>/shell/commands.json`）。
nonisolated struct CommandAuthorizationEntry: Codable, Equatable, Sendable, Identifiable {
    let name: String
    let path: String
    let usage: String
    let sha256: String
    let createdAt: String

    var id: String { path }

    enum CodingKeys: String, CodingKey {
        case name, path, usage, sha256
        case createdAt = "created_at"
    }

    init(name: String, path: String, usage: String, sha256: String, createdAt: String) {
        self.name = name
        self.path = path
        self.usage = usage
        self.sha256 = sha256
        self.createdAt = createdAt
    }
}

nonisolated struct CommandAuthorizationFile: Codable, Equatable, Sendable {
    var version: Int
    var commands: [CommandAuthorizationEntry]
}

nonisolated enum CommandAuthorizationEntryStatus: Equatable, Sendable {
    case valid
    case changed
    case missing
    case permissionUnsafe(String)

    var isUsable: Bool { self == .valid }

    var displayText: String {
        switch self {
        case .valid: return "有效"
        case .changed: return "文件已变更"
        case .missing: return "已缺失"
        case .permissionUnsafe(let reason): return "权限异常：\(reason)"
        }
    }
}

nonisolated enum CommandAuthorizationError: LocalizedError, Equatable, Sendable {
    case invalidPath(String)
    case notExecutable(String)
    case notRegularFile(String)
    case permissionUnsafe(String)
    case highRiskCommand(String)
    case builtinCommand(String)
    case duplicate(String)
    case limitReached(Int)
    case io(String)

    var errorDescription: String? {
        switch self {
        case .invalidPath(let detail):
            return "路径无效：\(detail)"
        case .notExecutable(let path):
            return "文件不可执行：\(path)"
        case .notRegularFile(let path):
            return "不是普通可执行文件：\(path)"
        case .permissionUnsafe(let detail):
            return "文件权限不安全：\(detail)"
        case .highRiskCommand(let base):
            return "「\(base)」属于高危命令，无需添加，执行时会单独确认"
        case .builtinCommand(let base):
            return "「\(base)」是内置命令，已有既有规则，无需添加"
        case .duplicate(let path):
            return "该路径已授权：\(path)"
        case .limitReached(let max):
            return "授权条目已达上限（\(max) 条），请先移除不用的命令"
        case .io(let detail):
            return "授权配置读写失败：\(detail)"
        }
    }
}

/// 授权条目的纯逻辑校验/哈希/编解码（无 UI，可单测）。
nonisolated enum CommandAuthorizationCore {
    static let maxEntries = 50
    static let nameMaxRunes = 50
    static let usageMaxRunes = 500
    static let configVersion = 1

    /// 本机数据根目录（`~/Library/Application Support/<ToolsDataRoot.name>`）。
    static var dataRootURL: URL {
        let appSupport = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Application Support")
        return appSupport.appendingPathComponent(ToolsDataRoot.name, isDirectory: true)
    }

    static var shellDirectoryURL: URL {
        dataRootURL.appendingPathComponent("shell", isDirectory: true)
    }

    // MARK: - 规范化 / 哈希

    /// 剥 ANSI/控制字符、把换行/制表符转空格、trim（与服务端 `sanitizeShellAuthField` 同口径）。
    static func sanitizeControlText(_ raw: String) -> String {
        var s = raw
        if let re = try? NSRegularExpression(pattern: "\u{1B}\\[[0-9;?]*[ -/]*[@-~]") {
            s = re.stringByReplacingMatches(
                in: s, range: NSRange(location: 0, length: (s as NSString).length), withTemplate: "")
        }
        let scalars = s.unicodeScalars.compactMap { scalar -> UnicodeScalar? in
            if scalar == "\n" || scalar == "\r" || scalar == "\t" { return " " }
            if scalar.value < 0x20 || scalar.value == 0x7f { return nil }
            return scalar
        }
        return String(String.UnicodeScalarView(scalars)).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func normalizeName(_ raw: String) -> String {
        let trimmed = sanitizeControlText(raw)
        let runes = Array(trimmed)
        return runes.count > nameMaxRunes ? String(runes.prefix(nameMaxRunes)) : trimmed
    }

    /// 用法说明：剥 ANSI/控制字符，换行/制表符转空格，trim，并截断到 ≤500 字符。
    static func normalizeUsage(_ raw: String) -> String {
        let s = sanitizeControlText(raw)
        let runes = Array(s)
        return runes.count > usageMaxRunes ? String(runes.prefix(usageMaxRunes)) : s
    }

    static func sha256Hex(data: Data) -> String {
        SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
    }

    static func sha256Hex(fileAt path: String) throws -> String {
        let data: Data
        do {
            data = try Data(contentsOf: URL(fileURLWithPath: path))
        } catch {
            throw CommandAuthorizationError.io("读取文件失败（\(path)）：\(error.localizedDescription)")
        }
        return sha256Hex(data: data)
    }

    static func isValidSHA256(_ s: String) -> Bool {
        s.count == 64 && s.allSatisfy(\.isHexDigit)
    }

    static func isoTimestamp(_ date: Date = Date()) -> String {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f.string(from: date)
    }

    // MARK: - 权限 / 执行目标校验

    /// 可执行目标校验：普通文件、可执行、属主为当前用户或 root、group/other 不可写。
    static func executablePermissionError(_ path: String) -> String? {
        let fm = FileManager.default
        var isDir: ObjCBool = false
        guard fm.fileExists(atPath: path, isDirectory: &isDir) else {
            return "文件不存在：\(path)"
        }
        if isDir.boolValue { return "不是普通文件：\(path)" }
        guard fm.isExecutableFile(atPath: path) else {
            return "文件不可执行：\(path)"
        }
        guard let attrs = try? fm.attributesOfItem(atPath: path) else {
            return "无法读取文件属性：\(path)"
        }
        guard (attrs[.type] as? FileAttributeType) == .typeRegular else {
            return "不是普通文件：\(path)"
        }
        let owner = (attrs[.ownerAccountID] as? NSNumber)?.uint32Value ?? UInt32.max
        let uid = getuid()
        guard owner == uid || owner == 0 else {
            return "文件属主不可信：\(path)"
        }
        let perms = (attrs[.posixPermissions] as? NSNumber)?.uint16Value ?? 0
        if perms & 0o022 != 0 {
            return "文件可被同组或其他用户修改：\(path)"
        }
        return nil
    }

    /// shebang 解析结果：无 shebang / 解析到解释器 / shebang 存在但无法解析（缺失解释器等）。
    enum ShebangResolution: Equatable, Sendable {
        case none
        case interpreter(String)
        case unresolved(String)
    }

    /// shebang 解释器解析：`#!/usr/bin/python3` 或 `#!/usr/bin/env python3`（env 后在固定 PATH 查找）。
    static func shebangResolution(ofFileAt path: String) -> ShebangResolution {
        guard let head = boundedRead(path: path, maxBytes: 256) else {
            return .unresolved("无法读取脚本头")
        }
        guard let text = String(data: head, encoding: .utf8), text.hasPrefix("#!") else {
            return .none
        }
        let line = text.split(separator: "\n", maxSplits: 1, omittingEmptySubsequences: false).first.map(String.init) ?? text
        let parts = line.dropFirst(2).split(whereSeparator: { $0 == " " || $0 == "\t" }).map(String.init)
        guard let first = parts.first, !first.isEmpty else {
            return .unresolved("shebang 解释器为空")
        }
        if (first as NSString).lastPathComponent == "env" {
            guard !parts.dropFirst().isEmpty else {
                return .unresolved("shebang env 缺少解释器")
            }
            for p in parts.dropFirst() {
                if p.hasPrefix("-") || p.contains("=") { continue }
                for dir in ShellCommandParser.trustedPathDirs {
                    let cand = (dir as NSString).appendingPathComponent(p)
                    if FileManager.default.isExecutableFile(atPath: cand) { return .interpreter(FsPath.resolve(cand)) }
                }
                return .unresolved("无法解析脚本解释器：\(p)")
            }
            return .unresolved("shebang env 缺少解释器")
        }
        return .interpreter(first)
    }

    /// 兼容查询：解析到解释器时返回其路径。
    static func shebangInterpreterPath(ofFileAt path: String) -> String? {
        if case .interpreter(let interpreter) = shebangResolution(ofFileAt: path) {
            return interpreter
        }
        return nil
    }

    static func shebangError(ofFileAt path: String) -> String? {
        switch shebangResolution(ofFileAt: path) {
        case .none:
            return nil
        case .unresolved(let detail):
            return "脚本解释器不可信（\(detail)）"
        case .interpreter(let interpreter):
            if let err = executablePermissionError(interpreter) {
                return "脚本解释器不可信（\(err)）"
            }
            return nil
        }
    }

    /// 有界读取：最多读 `maxBytes` 字节（实际读到的字节数决定，不依赖 stat 预判）。
    static func boundedRead(path: String, maxBytes: Int) -> Data? {
        guard let fh = FileHandle(forReadingAtPath: path) else { return nil }
        defer { try? fh.close() }
        do {
            return try fh.read(upToCount: maxBytes)
        } catch {
            return nil
        }
    }

    // MARK: - 配置权限

    /// 配置文件/目录权限校验：属主当前用户、无 group/other 权限位（文件 0600、目录 0700）。
    /// 不存在的文件/目录返回 nil（首次保存时创建）。
    static func configPermissionsError(file: URL, directory: URL) -> String? {
        let fm = FileManager.default
        var isDir: ObjCBool = false
        if fm.fileExists(atPath: directory.path, isDirectory: &isDir) {
            if !isDir.boolValue { return "配置路径不是目录：\(directory.path)" }
            if let err = permissionError(path: directory.path, wantDirectory: true) { return "目录\(err)" }
        }
        if fm.fileExists(atPath: file.path) {
            if let err = permissionError(path: file.path, wantDirectory: false) { return "文件\(err)" }
        }
        return nil
    }

    private static func permissionError(path: String, wantDirectory: Bool) -> String? {
        let fm = FileManager.default
        guard let attrs = try? fm.attributesOfItem(atPath: path) else {
            return "无法读取权限：\(path)"
        }
        if wantDirectory, (attrs[.type] as? FileAttributeType) != .typeDirectory {
            return "不是目录：\(path)"
        }
        if !wantDirectory, (attrs[.type] as? FileAttributeType) != .typeRegular {
            return "不是普通文件：\(path)"
        }
        let owner = (attrs[.ownerAccountID] as? NSNumber)?.uint32Value ?? UInt32.max
        guard owner == getuid() else {
            return "属主不是当前用户：\(path)"
        }
        let perms = (attrs[.posixPermissions] as? NSNumber)?.uint16Value ?? 0
        if perms & 0o077 != 0 {
            return "权限过宽（应为 \(wantDirectory ? "0700" : "0600")）：\(path)"
        }
        return nil
    }

    // MARK: - 添加/加载校验

    /// 校验候选可执行文件并生成条目；保留条目列表用于重复/上限校验。
    static func makeEntry(
        path rawPath: String,
        name rawName: String?,
        usage rawUsage: String,
        existing: [CommandAuthorizationEntry],
        now: Date = Date()
    ) throws -> CommandAuthorizationEntry {
        let resolved = try validateCandidatePath(rawPath, existing: existing)
        let base = (resolved as NSString).lastPathComponent
        let normalizedName = normalizeName(rawName ?? "")
        let name = normalizedName.isEmpty ? String(base.prefix(nameMaxRunes)) : normalizedName
        let usage = normalizeUsage(rawUsage)
        let hash = try sha256Hex(fileAt: resolved)
        return CommandAuthorizationEntry(
            name: name,
            path: resolved,
            usage: usage,
            sha256: hash,
            createdAt: isoTimestamp(now)
        )
    }

    /// 重新计算 hash（更新授权），保持原名称/用法/创建时间。
    static func refreshAuthorization(
        for entry: CommandAuthorizationEntry,
        existingOthers: [CommandAuthorizationEntry]
    ) throws -> CommandAuthorizationEntry {
        let resolved = try validateCandidatePath(entry.path, existing: existingOthers)
        guard resolved == entry.path else {
            throw CommandAuthorizationError.invalidPath("路径变化（\(entry.path) → \(resolved)），请重新添加")
        }
        let hash = try sha256Hex(fileAt: resolved)
        return CommandAuthorizationEntry(
            name: entry.name,
            path: entry.path,
            usage: entry.usage,
            sha256: hash,
            createdAt: entry.createdAt
        )
    }

    private static func validateCandidatePath(_ rawPath: String, existing: [CommandAuthorizationEntry]) throws -> String {
        let trimmed = rawPath.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.hasPrefix("/") else {
            throw CommandAuthorizationError.invalidPath("必须填写绝对路径")
        }
        if trimmed.contains(where: { $0 == "\n" || $0 == "\r" || ($0.unicodeScalars.first.map { $0.value < 0x20 } ?? false) }) {
            throw CommandAuthorizationError.invalidPath("路径包含换行或控制字符")
        }
        let resolved = FsPath.resolve(trimmed)
        if SensitiveFileBlocker.isHardBlocked(resolved) {
            throw CommandAuthorizationError.invalidPath("位于硬拦目录，不可授权：\(resolved)")
        }
        let fm = FileManager.default
        var isDir: ObjCBool = false
        guard fm.fileExists(atPath: resolved, isDirectory: &isDir) else {
            throw CommandAuthorizationError.invalidPath("文件不存在：\(resolved)")
        }
        if isDir.boolValue { throw CommandAuthorizationError.notRegularFile(resolved) }
        guard fm.isExecutableFile(atPath: resolved) else {
            throw CommandAuthorizationError.notExecutable(resolved)
        }
        if let detail = executablePermissionError(resolved) {
            throw CommandAuthorizationError.permissionUnsafe(detail)
        }
        if let detail = shebangError(ofFileAt: resolved) {
            throw CommandAuthorizationError.permissionUnsafe(detail)
        }
        let base = (resolved as NSString).lastPathComponent
        if ShellCommandParser.isHighRiskBasename(base) {
            throw CommandAuthorizationError.highRiskCommand(base)
        }
        if ShellCommandParser.isWhitelistedName(base) {
            throw CommandAuthorizationError.builtinCommand(base)
        }
        if existing.contains(where: { $0.path == resolved }) {
            throw CommandAuthorizationError.duplicate(resolved)
        }
        if existing.count >= maxEntries {
            throw CommandAuthorizationError.limitReached(maxEntries)
        }
        return resolved
    }

    /// 加载时校验条目结构；不合格返回 nil（调用方丢弃并记录）。
    static func sanitizeLoadedEntry(_ entry: CommandAuthorizationEntry) -> CommandAuthorizationEntry? {
        let rawPath = entry.path
        guard rawPath.hasPrefix("/"), !rawPath.isEmpty else { return nil }
        if rawPath.contains(where: { $0 == "\n" || $0 == "\r" || $0 == "\t"
            || ($0.unicodeScalars.first.map { $0.value < 0x20 || $0.value == 0x7f } ?? false) }) {
            return nil
        }
        guard isValidSHA256(entry.sha256) else { return nil }
        let base = (rawPath as NSString).lastPathComponent
        if ShellCommandParser.isHighRiskBasename(base) { return nil }
        if ShellCommandParser.isWhitelistedName(base) { return nil }
        let name = normalizeName(entry.name)
        guard !name.isEmpty else { return nil }
        let resolvedPath = FsPath.resolve(rawPath)
        return CommandAuthorizationEntry(
            name: name,
            path: resolvedPath,
            usage: normalizeUsage(entry.usage),
            sha256: entry.sha256.lowercased(),
            createdAt: entry.createdAt
        )
    }

    // MARK: - 状态 / 执行前校验

    static func entryStatus(_ entry: CommandAuthorizationEntry) -> CommandAuthorizationEntryStatus {
        let fm = FileManager.default
        var isDir: ObjCBool = false
        guard fm.fileExists(atPath: entry.path, isDirectory: &isDir) else {
            return .missing
        }
        if let detail = executablePermissionError(entry.path) {
            return .permissionUnsafe(detail)
        }
        if let detail = shebangError(ofFileAt: entry.path) {
            return .permissionUnsafe(detail)
        }
        guard let hash = try? sha256Hex(fileAt: entry.path) else {
            return .permissionUnsafe("无法读取文件：\(entry.path)")
        }
        if hash.lowercased() != entry.sha256.lowercased() {
            return .changed
        }
        return .valid
    }

    static func executionValidationReason(_ entry: CommandAuthorizationEntry) -> String? {
        let status = entryStatus(entry)
        guard status == .valid else {
            return "授权命令已变更或缺失，请在「本地命令授权」重新授权：\(entry.path)"
        }
        return nil
    }

    // MARK: - JSON 编解码

    static func encode(_ entries: [CommandAuthorizationEntry]) throws -> Data {
        let file = CommandAuthorizationFile(version: configVersion, commands: entries)
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        do {
            return try encoder.encode(file)
        } catch {
            throw CommandAuthorizationError.io("编码失败：\(error.localizedDescription)")
        }
    }

    /// 主循环 `/api/chat` 可选字段 `shell_authorizations`：只含 name/path/usage，按 path 升序（≤50）。
    static func shareList(_ entries: [CommandAuthorizationEntry]) -> [[String: Any]] {
        entries.sorted { $0.path < $1.path }.prefix(maxEntries).map { entry in
            ["name": entry.name, "path": entry.path, "usage": entry.usage]
        }
    }

    /// 解码并过滤无效条目（高危/内置/格式非法）；返回 (合法条目, 丢弃数)。
    static func decode(_ data: Data) throws -> (entries: [CommandAuthorizationEntry], dropped: Int) {
        let file: CommandAuthorizationFile
        do {
            file = try JSONDecoder().decode(CommandAuthorizationFile.self, from: data)
        } catch {
            throw CommandAuthorizationError.io("配置损坏：\(error.localizedDescription)")
        }
        guard file.version == configVersion else {
            throw CommandAuthorizationError.io("不支持的配置版本：\(file.version)")
        }
        var out: [CommandAuthorizationEntry] = []
        var seen = Set<String>()
        var dropped = 0
        for raw in file.commands {
            guard let entry = sanitizeLoadedEntry(raw), !seen.contains(entry.path) else {
                dropped += 1
                continue
            }
            seen.insert(entry.path)
            out.append(entry)
        }
        return (out, dropped)
    }
}
#endif
