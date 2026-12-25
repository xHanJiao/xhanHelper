#if os(macOS)
import Foundation
import CoreFoundation
import Darwin

// MARK: - 展示/状态模型（Foundation-only）

nonisolated struct MCPInvalidEntry: Equatable, Sendable {
    let name: String
    let reason: String
}

nonisolated struct MCPLoadStatus: Equatable, Sendable {
    let loadError: String?
    let readOnly: Bool
    let version: Int
    let invalidEntries: [MCPInvalidEntry]
    let hasBackup: Bool

    static let empty = MCPLoadStatus(loadError: nil, readOnly: false, version: 1, invalidEntries: [], hasBackup: false)
}

nonisolated struct MCPCatalogCache: @unchecked Sendable {
    let name: String
    let tools: [MCPToolDef]
    let schemasOmitted: Bool
}

nonisolated struct MCPImportDraft: Equatable, Sendable {
    let name: String
    let commandPreview: String
    let entry: MCPServerEntry?
    let error: String?
    let alreadyExists: Bool
}

nonisolated enum MCPConfigStoreError: LocalizedError, Equatable {
    case readOnlyVersion(Int)
    case invalidEntry(name: String, reason: String)
    case notFound(String)
    case backupUnavailable(String)
    case io(String)

    var errorDescription: String? {
        switch self {
        case .readOnlyVersion(let v):
            return "配置由更高版本写入（version \(v)），当前版本只读"
        case .invalidEntry(let name, let reason):
            return "配置条目 \(name) 非法：\(reason)"
        case .notFound(let name):
            return "未找到 MCP 服务 \(name)"
        case .backupUnavailable(let reason):
            return "无法用 .bak 恢复：\(reason)"
        case .io(let detail):
            return "配置读写失败：\(detail)"
        }
    }
}

nonisolated enum MCPTrustMirrorSequencer {
    private static let lock = NSLock()
    private static var value: UInt64 = 0

    static func next() -> UInt64 {
        lock.withLock {
            value &+= 1
            return value
        }
    }
}

/// 同步信任快照镜像（@MainActor；LocalToolRegistry / ChatViewModel 同步读取，不需要 await actor）。
/// 异步写入带递增序号，乱序完成时旧快照不会覆盖新快照。
@MainActor
enum MCPTrustMirror {
    static var snapshot: [String: Bool] = [:]
    private static var appliedSequence: UInt64 = 0

    static func apply(_ newSnapshot: [String: Bool], sequence: UInt64) {
        guard sequence >= appliedSequence else { return }
        appliedSequence = sequence
        snapshot = newSnapshot
    }
}

// MARK: - 配置校验（表单与导入共用）

nonisolated enum MCPConfigValidation {
    static let reservedNames: Set<String> = [
        "fs", "shell", "shell_peek", "browser", "calendar", "chart", "ui", "mcp",
    ]
    static let nameMaxLength = 32
    static let descriptionMaxLength = 40

    /// 只校验格式与保留名（不含重名）。
    nonisolated static func validateName(_ raw: String) -> String? {
        if raw.isEmpty {
            return "名称必填"
        }
        if raw.count > nameMaxLength {
            return "名称最多 \(nameMaxLength) 个字符"
        }
        let pattern = "^(?!.*__)[A-Za-z0-9_-]{1,32}$"
        if raw.range(of: pattern, options: .regularExpression) == nil {
            return "名称只能包含字母、数字、- 和 _，且不能包含连续 __"
        }
        if reservedNames.contains(raw) {
            return "名称 \(raw) 是内置保留名，请换一个"
        }
        return nil
    }

    nonisolated static func validateName(_ raw: String, existing: Set<String>, allowSelf: Bool = false, selfName: String? = nil) -> String? {
        if let err = validateName(raw) { return err }
        if existing.contains(raw), !(allowSelf && raw == selfName) {
            return "已有同名服务，请换一个名称"
        }
        return nil
    }

    nonisolated static func normalizeDescription(_ raw: String) -> String {
        let single = raw
            .replacingOccurrences(of: "\r\n", with: " ")
            .replacingOccurrences(of: "\n", with: " ")
            .replacingOccurrences(of: "\r", with: " ")
        let trimmed = single.trimmingCharacters(in: .whitespacesAndNewlines)
        return String(trimmed.prefix(descriptionMaxLength))
    }

    nonisolated static func validateCommand(_ raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return "命令必填" }
        if trimmed.contains("\n") || trimmed.contains("\r") { return "命令不能包含换行" }
        return nil
    }
}

// MARK: - MCPConfigStore

/// 本机 MCP 配置与 schema 缓存的唯一磁盘读写方（actor，不占主线程）。
///
/// 目录：`<rootDirectory>/`（App 传 `~/Library/Application Support/<ToolsDataRoot>/mcp`）
/// - `servers.json`（0600）：`{version:1, servers:[...]}`；未知字段保留
/// - `servers.json.bak`：最近一次成功保存前的备份
/// - `cache/<name>.json`（0600）：每服务工具 schema 快照
actor MCPConfigStore {
    nonisolated static let supportedVersion = 1
    nonisolated static let cacheFullLimitBytes = 1_048_576

    nonisolated let rootDirectory: URL

    private let fm = FileManager.default
    private(set) var entries: [MCPServerEntry] = []
    private(set) var status: MCPLoadStatus = .empty
    private(set) var trustSnapshot: [String: Bool] = [:]

    // 未知字段保留：根对象与每个已知条目的原始 dict
    private var rawRoot: [String: Any] = [:]
    private var rawByServer: [String: [String: Any]] = [:]

    nonisolated var serversURL: URL { rootDirectory.appendingPathComponent("servers.json") }
    nonisolated var backupURL: URL { rootDirectory.appendingPathComponent("servers.json.bak") }
    nonisolated var cacheDirectoryURL: URL { rootDirectory.appendingPathComponent("cache", isDirectory: true) }

    init(rootDirectory: URL) {
        self.rootDirectory = rootDirectory
    }

    // MARK: 加载

    @discardableResult
    func load() -> [MCPServerEntry] {
        rawRoot = [:]
        rawByServer = [:]
        entries = []
        trustSnapshot = [:]
        let backupExists = fm.fileExists(atPath: backupURL.path)
        do {
            try createDirectories()
        } catch {
            let reason = (error as? MCPConfigStoreError)?.errorDescription ?? error.localizedDescription
            MCPLog.error("[MCPConfigStore] \(reason)")
            status = MCPLoadStatus(loadError: reason, readOnly: false, version: Self.supportedVersion,
                                   invalidEntries: [], hasBackup: backupExists)
            updateMirrorSync()
            return []
        }
        guard fm.fileExists(atPath: serversURL.path) else {
            status = MCPLoadStatus(loadError: nil, readOnly: false, version: Self.supportedVersion,
                                   invalidEntries: [], hasBackup: backupExists)
            updateMirrorSync()
            return []
        }

        let data: Data
        do {
            data = try Data(contentsOf: serversURL)
        } catch {
            let reason = "无法读取 servers.json：\(error.localizedDescription)"
            MCPLog.error("[MCPConfigStore] \(reason)")
            status = MCPLoadStatus(loadError: reason, readOnly: false, version: Self.supportedVersion,
                                   invalidEntries: [], hasBackup: backupExists)
            updateMirrorSync()
            return []
        }

        let parsed: ParsedRoot
        do {
            parsed = try parseRoot(data)
        } catch {
            let reason = (error as? MCPConfigStoreError)?.errorDescription ?? error.localizedDescription
            MCPLog.error("[MCPConfigStore] servers.json 载入失败：\(reason)")
            status = MCPLoadStatus(loadError: reason, readOnly: false, version: Self.supportedVersion,
                                   invalidEntries: [], hasBackup: backupExists)
            updateMirrorSync()
            return []
        }

        rawRoot = parsed.rawRoot
        rawByServer = parsed.rawByServer
        entries = parsed.entries
        trustSnapshot = Dictionary(uniqueKeysWithValues: parsed.entries.map { ($0.name, $0.trusted) })
        status = MCPLoadStatus(
            loadError: nil,
            readOnly: parsed.version > Self.supportedVersion,
            version: parsed.version,
            invalidEntries: parsed.invalidEntries,
            hasBackup: backupExists
        )
        updateMirrorSync()
        return entries
    }

    func currentEntries() -> [MCPServerEntry] { entries }
    func loadStatus() -> MCPLoadStatus { status }
    func currentTrustSnapshot() -> [String: Bool] { trustSnapshot }

    // MARK: 保存 / 变更

    /// 校验并原子保存（写临时文件 → fsync → rename）。保存前把当前好文件备份成 `.bak`；
    /// 当前文件损坏时先另存坏文件（有 `.bak` → `.corrupt-<ts>`；无 → `.bak`）。`version` 过高只读拒绝。
    func save(entries newEntries: [MCPServerEntry]) throws {
        if status.readOnly {
            throw MCPConfigStoreError.readOnlyVersion(status.version)
        }
        var seen = Set<String>()
        var normalized: [[String: Any]] = []
        var kept: [MCPServerEntry] = []
        var rawByServerNew: [String: [String: Any]] = [:]
        for entry in newEntries {
            if let err = MCPConfigValidation.validateName(entry.name) {
                throw MCPConfigStoreError.invalidEntry(name: entry.name, reason: err)
            }
            if seen.contains(entry.name) {
                throw MCPConfigStoreError.invalidEntry(name: entry.name, reason: "名称重复")
            }
            if let err = MCPConfigValidation.validateCommand(entry.command) {
                throw MCPConfigStoreError.invalidEntry(name: entry.name, reason: err)
            }
            for key in entry.env.keys where key.isEmpty {
                throw MCPConfigStoreError.invalidEntry(name: entry.name, reason: "环境变量键不能为空")
            }
            seen.insert(entry.name)
            let clean = MCPServerEntry(
                name: entry.name,
                command: entry.command.trimmingCharacters(in: .whitespacesAndNewlines),
                args: entry.args,
                env: entry.env,
                description: MCPConfigValidation.normalizeDescription(entry.description),
                enabled: entry.enabled,
                trusted: entry.trusted,
                toolAllowlist: entry.toolAllowlist
            )
            kept.append(clean)
            var raw = rawByServer[entry.name] ?? [:]
            raw["name"] = clean.name
            raw["command"] = clean.command
            raw["args"] = clean.args
            raw["env"] = clean.env
            raw["description"] = clean.description
            raw["enabled"] = clean.enabled
            raw["trusted"] = clean.trusted
            if let allow = clean.toolAllowlist {
                raw["tool_allowlist"] = allow.sorted()
            } else {
                raw["tool_allowlist"] = NSNull()
            }
            rawByServerNew[entry.name] = raw
            normalized.append(raw)
        }

        try createDirectories()
        try backupCurrentFileForSave()

        var root = rawRoot
        root["version"] = Self.supportedVersion
        root["servers"] = normalized
        let data: Data
        do {
            data = try JSONSerialization.data(withJSONObject: root, options: [.prettyPrinted, .sortedKeys])
        } catch {
            throw MCPConfigStoreError.io("编码配置失败：\(error.localizedDescription)")
        }
        try atomicWrite(data, to: serversURL, permissions: 0o600)

        rawRoot = root
        rawByServer = rawByServerNew
        entries = kept
        trustSnapshot = Dictionary(uniqueKeysWithValues: kept.map { ($0.name, $0.trusted) })
        status = MCPLoadStatus(
            loadError: nil,
            readOnly: false,
            version: Self.supportedVersion,
            invalidEntries: [],
            hasBackup: fm.fileExists(atPath: backupURL.path)
        )
        updateMirrorSync()
        cleanOrphanCaches(keeping: seen)
    }

    /// 替换或追加一条（`originalName` 用于编辑时保留原名称位置/原名只读）。返回新列表。
    @discardableResult
    func upsert(_ entry: MCPServerEntry, originalName: String? = nil) throws -> [MCPServerEntry] {
        var list = entries
        if let key = originalName, let idx = list.firstIndex(where: { $0.name == key }) {
            list[idx] = entry
        } else if let idx = list.firstIndex(where: { $0.name == entry.name }) {
            list[idx] = entry
        } else {
            list.append(entry)
        }
        try save(entries: list)
        return entries
    }

    @discardableResult
    func setEnabled(_ name: String, _ enabled: Bool) throws -> [MCPServerEntry] {
        var list = entries
        guard let idx = list.firstIndex(where: { $0.name == name }) else {
            throw MCPConfigStoreError.notFound(name)
        }
        let old = list[idx]
        if old.enabled == enabled { return list }
        list[idx] = MCPServerEntry(
            name: old.name, command: old.command, args: old.args, env: old.env,
            description: old.description, enabled: enabled, trusted: old.trusted,
            toolAllowlist: old.toolAllowlist
        )
        try save(entries: list)
        return entries
    }

    @discardableResult
    func remove(_ name: String) throws -> [MCPServerEntry] {
        var list = entries
        guard list.contains(where: { $0.name == name }) else {
            throw MCPConfigStoreError.notFound(name)
        }
        list.removeAll { $0.name == name }
        try save(entries: list)
        return entries
    }

    /// 导入确认后批量写入（同名/非法跳过）。返回实际新增条目。
    @discardableResult
    func importEntries(_ drafts: [MCPServerEntry]) throws -> [MCPServerEntry] {
        if status.readOnly {
            throw MCPConfigStoreError.readOnlyVersion(status.version)
        }
        var list = entries
        var existing = Set(list.map(\.name))
        var added: [MCPServerEntry] = []
        for draft in drafts {
            if existing.contains(draft.name) { continue }
            if MCPConfigValidation.validateName(draft.name) != nil { continue }
            if MCPConfigValidation.validateCommand(draft.command) != nil { continue }
            list.append(draft)
            existing.insert(draft.name)
            added.append(draft)
        }
        guard !added.isEmpty else { return [] }
        try save(entries: list)
        return added
    }

    // MARK: .bak 恢复

    @discardableResult
    func recoverFromBackup() throws -> [MCPServerEntry] {
        guard fm.fileExists(atPath: backupURL.path) else {
            throw MCPConfigStoreError.backupUnavailable("没有 .bak 备份文件")
        }
        let data: Data
        do {
            data = try Data(contentsOf: backupURL)
        } catch {
            throw MCPConfigStoreError.backupUnavailable("无法读取 .bak：\(error.localizedDescription)")
        }
        let parsed: ParsedRoot
        do {
            parsed = try parseRoot(data)
        } catch {
            let reason = (error as? MCPConfigStoreError)?.errorDescription ?? error.localizedDescription
            throw MCPConfigStoreError.backupUnavailable(reason)
        }
        if parsed.version > Self.supportedVersion {
            throw MCPConfigStoreError.backupUnavailable("备份由更高版本写入（version \(parsed.version)）")
        }
        try createDirectories()
        try atomicWrite(data, to: serversURL, permissions: 0o600)
        rawRoot = parsed.rawRoot
        rawByServer = parsed.rawByServer
        entries = parsed.entries
        trustSnapshot = Dictionary(uniqueKeysWithValues: parsed.entries.map { ($0.name, $0.trusted) })
        status = MCPLoadStatus(
            loadError: nil,
            readOnly: false,
            version: parsed.version,
            invalidEntries: parsed.invalidEntries,
            hasBackup: true
        )
        updateMirrorSync()
        cleanOrphanCaches(keeping: Set(parsed.entries.map(\.name)))
        return entries
    }

    // MARK: 错误格式化（供 UI 显示原因）

    nonisolated static func describe(_ error: Error) -> String {
        if let storeError = error as? MCPConfigStoreError {
            return storeError.errorDescription ?? "\(storeError)"
        }
        return error.localizedDescription
    }

    // MARK: JSON 导入解析

    /// 解析 Claude/Cursor/Cline 风格 `{"mcpServers":{...}}`、服务器映射或单个 server 对象。
    /// 不写盘；返回逐条草稿（可导入/已存在/错误原因）。
    nonisolated static func parseImport(_ text: String, existingNames: Set<String>) -> [MCPImportDraft] {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            return [MCPImportDraft(name: "(JSON)", commandPreview: "", entry: nil, error: "请粘贴 JSON 配置", alreadyExists: false)]
        }
        guard let data = trimmed.data(using: .utf8),
              let obj = try? JSONSerialization.jsonObject(with: data) else {
            return [MCPImportDraft(name: "(JSON)", commandPreview: "", entry: nil, error: "不是合法的 JSON", alreadyExists: false)]
        }
        guard let root = obj as? [String: Any] else {
            return [MCPImportDraft(name: "(JSON)", commandPreview: "", entry: nil, error: "顶层必须是 JSON 对象", alreadyExists: false)]
        }

        var servers: [(name: String, raw: [String: Any])] = []
        if let mcpServers = root["mcpServers"] {
            guard let map = mcpServers as? [String: Any] else {
                return [MCPImportDraft(name: "(mcpServers)", commandPreview: "", entry: nil, error: "mcpServers 必须是对象", alreadyExists: false)]
            }
            for key in map.keys.sorted() {
                guard let raw = map[key] as? [String: Any] else {
                    return [MCPImportDraft(name: key, commandPreview: "", entry: nil, error: "服务配置必须是 JSON 对象", alreadyExists: existingNames.contains(key))]
                }
                servers.append((key, raw))
            }
            if servers.isEmpty {
                return [MCPImportDraft(name: "(JSON)", commandPreview: "", entry: nil, error: "mcpServers 里没有服务", alreadyExists: false)]
            }
        } else if root["command"] != nil || root["args"] != nil || root["env"] != nil {
            guard let name = (root["name"] as? String) ?? (root["server_name"] as? String), !name.isEmpty else {
                return [MCPImportDraft(name: "(未命名)", commandPreview: "", entry: nil, error: "单个服务对象需要 name 字段", alreadyExists: false)]
            }
            servers.append((name, root))
        } else if !root.isEmpty, root.values.allSatisfy({ $0 is [String: Any] }) {
            for key in root.keys.sorted() {
                guard let raw = root[key] as? [String: Any] else { continue }
                servers.append((key, raw))
            }
        } else {
            return [MCPImportDraft(name: "(JSON)", commandPreview: "", entry: nil, error: "无法识别 JSON 结构：需要 {\"mcpServers\":{...}}、服务器映射或单个服务对象", alreadyExists: false)]
        }

        return servers.map { item in
            let exists = existingNames.contains(item.name)
            let preview = commandPreview(item.raw)
            if let nameErr = MCPConfigValidation.validateName(item.name) {
                return MCPImportDraft(name: item.name, commandPreview: preview, entry: nil, error: nameErr, alreadyExists: exists)
            }
            do {
                let entry = try parseEntry(item.raw, name: item.name)
                return MCPImportDraft(name: item.name, commandPreview: preview, entry: entry, error: nil, alreadyExists: exists)
            } catch {
                let reason = (error as? MCPConfigStoreError)?.errorDescription ?? error.localizedDescription
                let brief = reason.replacingOccurrences(of: "配置条目 \(item.name) 非法：", with: "")
                return MCPImportDraft(name: item.name, commandPreview: preview, entry: nil, error: brief, alreadyExists: exists)
            }
        }
    }

    nonisolated private static func commandPreview(_ raw: [String: Any]) -> String {
        guard let command = raw["command"] as? String, !command.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return "（缺少 command）"
        }
        var preview = command
        if let args = raw["args"] as? [Any] {
            let strs = args.compactMap { $0 as? String }
            if !strs.isEmpty { preview += " " + strs.joined(separator: " ") }
        }
        return preview.count > 120 ? String(preview.prefix(120)) + "…" : preview
    }

    // MARK: 缓存读写

    /// 读取 `cache/*.json`；单服务损坏只跳过该服务（记录日志）。孤儿缓存也返回，由调用方按配置过滤。
    func loadCaches() -> [String: MCPCatalogCache] {
        var out: [String: MCPCatalogCache] = [:]
        guard fm.fileExists(atPath: cacheDirectoryURL.path) else { return out }
        let names: [String]
        do {
            names = try fm.contentsOfDirectory(atPath: cacheDirectoryURL.path)
        } catch {
            MCPLog.error("[MCPConfigStore] 读取缓存目录失败：\(error.localizedDescription)")
            return out
        }
        for file in names where file.hasSuffix(".json") {
            let url = cacheDirectoryURL.appendingPathComponent(file)
            do {
                let data = try Data(contentsOf: url)
                let parsed = try Self.parseCache(data, fallbackName: String(file.dropLast(5)))
                out[parsed.name] = parsed
            } catch {
                MCPLog.error("[MCPConfigStore] 缓存损坏已跳过 \(file): \(error.localizedDescription)")
            }
        }
        return out
    }

    /// 写入单服务 schema 缓存；紧凑 JSON > 1MB 时降级为仅 `name + description`（`schemas_omitted: true`）。
    /// `isCurrent` 在真正落盘前求值：配置已变更（过期探测结果）时跳过写盘，避免旧 schema 覆盖新缓存。
    @discardableResult
    func saveCache(name: String, tools: [MCPToolDef], isCurrent: (@Sendable () -> Bool)? = nil) throws -> MCPCatalogCache {
        try createDirectories()
        let cacheDir = cacheDirectoryURL
        var isDir: ObjCBool = false
        if !fm.fileExists(atPath: cacheDir.path, isDirectory: &isDir) || !isDir.boolValue {
            do {
                try fm.createDirectory(at: cacheDir, withIntermediateDirectories: true,
                                       attributes: [.posixPermissions: 0o700])
            } catch {
                throw MCPConfigStoreError.io("创建缓存目录失败：\(error.localizedDescription)")
            }
        }
        let fetchedAt = ISO8601DateFormatter().string(from: Date())
        let fullObj: [String: Any] = [
            "version": 1,
            "name": name,
            "fetched_at": fetchedAt,
            "tools": tools.map { t -> [String: Any] in
                var obj: [String: Any] = ["name": t.name, "description": t.description]
                if let schema = t.inputSchema { obj["input_schema"] = schema }
                return obj
            },
            "schemas_omitted": false,
        ]
        var omitted = false
        var payload: Data
        do {
            payload = try JSONSerialization.data(withJSONObject: fullObj, options: [.sortedKeys])
        } catch {
            throw MCPConfigStoreError.io("编码缓存失败：\(error.localizedDescription)")
        }
        if payload.count > Self.cacheFullLimitBytes {
            omitted = true
            let degradedObj: [String: Any] = [
                "version": 1,
                "name": name,
                "fetched_at": fetchedAt,
                "tools": tools.map { ["name": $0.name, "description": $0.description] as [String: Any] },
                "schemas_omitted": true,
            ]
            do {
                payload = try JSONSerialization.data(withJSONObject: degradedObj, options: [.sortedKeys])
            } catch {
                throw MCPConfigStoreError.io("编码降级缓存失败：\(error.localizedDescription)")
            }
        }
        let cacheTools = omitted
            ? tools.map { MCPToolDef(name: $0.name, description: $0.description, inputSchema: nil) }
            : tools
        let cache = MCPCatalogCache(name: name, tools: cacheTools, schemasOmitted: omitted)
        if let isCurrent, !isCurrent() {
            MCPLog.info("[MCPConfigStore] 跳过过期缓存写入 \(name)")
            return cache
        }
        let url = cacheDir.appendingPathComponent(Self.cacheFileName(name))
        try atomicWrite(payload, to: url, permissions: 0o600)
        return cache
    }

    func deleteCache(name: String) {
        let url = cacheDirectoryURL.appendingPathComponent(Self.cacheFileName(name))
        guard fm.fileExists(atPath: url.path) else { return }
        do {
            try fm.removeItem(at: url)
        } catch {
            MCPLog.error("[MCPConfigStore] 删除缓存失败 \(name): \(error.localizedDescription)")
        }
    }

    // MARK: - 内部

    private struct ParsedRoot {
        let rawRoot: [String: Any]
        let rawByServer: [String: [String: Any]]
        let entries: [MCPServerEntry]
        let invalidEntries: [MCPInvalidEntry]
        let version: Int
    }

    private func parseRoot(_ data: Data) throws -> ParsedRoot {
        let obj: Any
        do {
            obj = try JSONSerialization.jsonObject(with: data)
        } catch {
            throw MCPConfigStoreError.io("servers.json 不是合法的 JSON（\(error.localizedDescription)）")
        }
        guard let root = obj as? [String: Any] else {
            throw MCPConfigStoreError.io("servers.json 顶层必须是 JSON 对象")
        }
        var version = Self.supportedVersion
        if let rawVersion = root["version"] {
            if let n = rawVersion as? NSNumber, CFGetTypeID(n) != CFBooleanGetTypeID() {
                let v = n.intValue
                guard v >= 1 else {
                    throw MCPConfigStoreError.io("servers.json 的 version 非法：\(v)")
                }
                version = v
            } else {
                throw MCPConfigStoreError.io("servers.json 的 version 必须是正整数")
            }
        }
        var rawServers: [Any] = []
        if let raw = root["servers"] {
            guard let arr = raw as? [Any] else {
                throw MCPConfigStoreError.io("servers.json 的 servers 必须是数组")
            }
            rawServers = arr
        }
        var entries: [MCPServerEntry] = []
        var invalid: [MCPInvalidEntry] = []
        var rawByServer: [String: [String: Any]] = [:]
        var seen = Set<String>()
        for (index, item) in rawServers.enumerated() {
            guard let raw = item as? [String: Any] else {
                invalid.append(MCPInvalidEntry(name: "第 \(index + 1) 条", reason: "条目必须是 JSON 对象"))
                continue
            }
            let rawName = raw["name"] as? String
            let displayName = rawName.flatMap { $0.isEmpty ? nil : $0 } ?? "第 \(index + 1) 条"
            guard let name = rawName, !name.isEmpty else {
                invalid.append(MCPInvalidEntry(name: displayName, reason: "缺少 name"))
                continue
            }
            if let err = MCPConfigValidation.validateName(name) {
                invalid.append(MCPInvalidEntry(name: displayName, reason: err))
                continue
            }
            if seen.contains(name) {
                invalid.append(MCPInvalidEntry(name: displayName, reason: "名称重复"))
                continue
            }
            do {
                let entry = try Self.parseEntry(raw, name: name)
                entries.append(entry)
                rawByServer[name] = raw
                seen.insert(name)
            } catch {
                let reason = (error as? MCPConfigStoreError)?.errorDescription ?? error.localizedDescription
                let brief = reason.replacingOccurrences(of: "配置条目 \(name) 非法：", with: "")
                invalid.append(MCPInvalidEntry(name: displayName, reason: brief))
            }
        }
        return ParsedRoot(rawRoot: root, rawByServer: rawByServer, entries: entries,
                          invalidEntries: invalid, version: version)
    }

    nonisolated private static func parseEntry(_ raw: [String: Any], name: String) throws -> MCPServerEntry {
        func fail(_ reason: String) -> MCPConfigStoreError {
            MCPConfigStoreError.invalidEntry(name: name, reason: reason)
        }
        guard let command = raw["command"] as? String else {
            throw fail("缺少 command")
        }
        let trimmedCommand = command.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmedCommand.isEmpty {
            throw fail("命令必填")
        }
        if trimmedCommand.contains("\n") || trimmedCommand.contains("\r") {
            throw fail("命令不能包含换行")
        }
        var args: [String] = []
        if let rawArgs = raw["args"] {
            guard let arr = rawArgs as? [Any] else { throw fail("args 必须是字符串数组") }
            for a in arr {
                guard let s = a as? String else { throw fail("args 必须是字符串数组") }
                args.append(s)
            }
        }
        var env: [String: String] = [:]
        if let rawEnv = raw["env"] {
            if !(rawEnv is NSNull) {
                guard let dict = rawEnv as? [String: Any] else { throw fail("env 必须是字符串键值对") }
                for (k, v) in dict {
                    guard !k.isEmpty else { throw fail("环境变量键不能为空") }
                    guard let s = v as? String else { throw fail("env 必须是字符串键值对") }
                    env[k] = s
                }
            }
        }
        var description = ""
        if let rawDesc = raw["description"] {
            if !(rawDesc is NSNull) {
                guard let s = rawDesc as? String else { throw fail("description 必须是字符串") }
                description = MCPConfigValidation.normalizeDescription(s)
            }
        }
        var enabled = true
        if let rawEnabled = raw["enabled"] {
            guard let b = rawEnabled as? Bool else { throw fail("enabled 必须是布尔值") }
            enabled = b
        }
        var trusted = false
        if let rawTrusted = raw["trusted"] {
            guard let b = rawTrusted as? Bool else { throw fail("trusted 必须是布尔值") }
            trusted = b
        }
        var allowlist: Set<String>? = nil
        if let rawAllow = raw["tool_allowlist"] {
            if !(rawAllow is NSNull) {
                guard let arr = rawAllow as? [Any] else { throw fail("tool_allowlist 必须是字符串数组或 null") }
                var set = Set<String>()
                for a in arr {
                    guard let s = a as? String else { throw fail("tool_allowlist 必须是字符串数组或 null") }
                    set.insert(s)
                }
                allowlist = set
            }
        }
        return MCPServerEntry(
            name: name,
            command: trimmedCommand,
            args: args,
            env: env,
            description: description,
            enabled: enabled,
            trusted: trusted,
            toolAllowlist: allowlist
        )
    }

    nonisolated private static func cacheFileName(_ name: String) -> String {
        // 名称规则已限制为 [A-Za-z0-9_-]；直接使用
        "\(name).json"
    }

    nonisolated private static func parseCache(_ data: Data, fallbackName: String) throws -> MCPCatalogCache {
        guard let obj = try JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            throw MCPConfigStoreError.io("缓存顶层必须是 JSON 对象")
        }
        let name = (obj["name"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? fallbackName
        let omitted = (obj["schemas_omitted"] as? Bool) ?? false
        guard let rawTools = obj["tools"] as? [Any] else {
            throw MCPConfigStoreError.io("缓存缺少 tools 数组")
        }
        var tools: [MCPToolDef] = []
        for item in rawTools {
            guard let t = item as? [String: Any], let toolName = t["name"] as? String, !toolName.isEmpty else {
                continue
            }
            let desc = t["description"] as? String ?? ""
            let schema = omitted ? nil : (t["input_schema"] as? [String: Any])
            tools.append(MCPToolDef(name: toolName, description: desc, inputSchema: schema))
        }
        return MCPCatalogCache(name: name, tools: tools, schemasOmitted: omitted)
    }

    private func createDirectories() throws {
        var isDir: ObjCBool = false
        if fm.fileExists(atPath: rootDirectory.path, isDirectory: &isDir) {
            guard isDir.boolValue else {
                throw MCPConfigStoreError.io("创建配置目录失败：路径不是目录")
            }
        } else {
            do {
                try fm.createDirectory(at: rootDirectory, withIntermediateDirectories: true,
                                       attributes: [.posixPermissions: 0o700])
            } catch {
                throw MCPConfigStoreError.io("创建配置目录失败：\(error.localizedDescription)")
            }
        }
        do {
            try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: rootDirectory.path)
        } catch {
            throw MCPConfigStoreError.io("设置配置目录权限失败：\(error.localizedDescription)")
        }
    }

    private func backupCurrentFileForSave() throws {
        guard fm.fileExists(atPath: serversURL.path) else { return }
        if status.loadError != nil {
            // 当前文件损坏且从未成功载入：不覆盖已有的好 .bak（坏文件另存 .corrupt-<ts>）
            if fm.fileExists(atPath: backupURL.path) {
                let stamp = Self.timestamp()
                var corruptURL = rootDirectory.appendingPathComponent("servers.json.corrupt-\(stamp)")
                var n = 2
                while fm.fileExists(atPath: corruptURL.path) {
                    corruptURL = rootDirectory.appendingPathComponent("servers.json.corrupt-\(stamp)-\(n)")
                    n += 1
                }
                try copyFile0600(from: serversURL, to: corruptURL)
            } else {
                try copyFile0600(from: serversURL, to: backupURL)
            }
        } else {
            try copyFile0600(from: serversURL, to: backupURL)
        }
    }

    private func copyFile0600(from src: URL, to dst: URL) throws {
        let data: Data
        do {
            data = try Data(contentsOf: src)
        } catch {
            throw MCPConfigStoreError.io("备份配置读取失败：\(error.localizedDescription)")
        }
        try atomicWrite(data, to: dst, permissions: 0o600)
    }

    /// 写临时文件（0600）→ fsync → rename 原子替换。
    private func atomicWrite(_ data: Data, to dest: URL, permissions: Int) throws {
        let dir = dest.deletingLastPathComponent()
        if !fm.fileExists(atPath: dir.path) {
            do {
                try fm.createDirectory(at: dir, withIntermediateDirectories: true,
                                       attributes: [.posixPermissions: 0o700])
            } catch {
                throw MCPConfigStoreError.io("创建目录失败：\(error.localizedDescription)")
            }
        }
        let tmp = dir.appendingPathComponent(".\(dest.lastPathComponent).tmp-\(UUID().uuidString)")
        do {
            try data.write(to: tmp, options: [])
            try fm.setAttributes([.posixPermissions: permissions], ofItemAtPath: tmp.path)
            let fd = open(tmp.path, O_RDONLY)
            guard fd >= 0 else {
                let err = String(cString: strerror(errno))
                try? fm.removeItem(at: tmp)
                throw MCPConfigStoreError.io("打开临时文件失败：\(err)")
            }
            if fsync(fd) != 0 {
                let err = String(cString: strerror(errno))
                close(fd)
                try? fm.removeItem(at: tmp)
                throw MCPConfigStoreError.io("fsync 失败：\(err)")
            }
            close(fd)
            if rename(tmp.path, dest.path) != 0 {
                let err = String(cString: strerror(errno))
                try? fm.removeItem(at: tmp)
                throw MCPConfigStoreError.io("rename 失败：\(err)")
            }
            do {
                try fm.setAttributes([.posixPermissions: permissions], ofItemAtPath: dest.path)
            } catch {
                MCPLog.error("[MCPConfigStore] 设置权限失败 \(dest.lastPathComponent): \(error.localizedDescription)")
            }
            let dirFD = open(dir.path, O_RDONLY)
            if dirFD >= 0 {
                if fsync(dirFD) != 0 {
                    MCPLog.error("[MCPConfigStore] 目录 fsync 失败：\(String(cString: strerror(errno)))")
                }
                close(dirFD)
            } else {
                MCPLog.error("[MCPConfigStore] 打开目录失败：\(String(cString: strerror(errno)))")
            }
        } catch {
            if let storeError = error as? MCPConfigStoreError { throw storeError }
            try? fm.removeItem(at: tmp)
            throw MCPConfigStoreError.io(error.localizedDescription)
        }
    }

    private func cleanOrphanCaches(keeping names: Set<String>) {
        guard fm.fileExists(atPath: cacheDirectoryURL.path) else { return }
        let files: [String]
        do {
            files = try fm.contentsOfDirectory(atPath: cacheDirectoryURL.path)
        } catch {
            MCPLog.error("[MCPConfigStore] 读取缓存目录失败（跳过孤儿清理）：\(error.localizedDescription)")
            return
        }
        for file in files where file.hasSuffix(".json") {
            let stem = String(file.dropLast(5))
            if names.contains(stem) { continue }
            let url = cacheDirectoryURL.appendingPathComponent(file)
            do {
                try fm.removeItem(at: url)
            } catch {
                MCPLog.error("[MCPConfigStore] 清理孤儿缓存失败 \(file): \(error.localizedDescription)")
            }
        }
    }

    nonisolated private static func timestamp() -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyyMMdd-HHmmss"
        return f.string(from: Date())
    }

    /// 更新 @MainActor 信任镜像（同步版仅可在无挂起点时调用；actor 内部调用安全）。
    private func updateMirrorSync() {
        let snapshot = trustSnapshot
        let sequence = MCPTrustMirrorSequencer.next()
        Task { @MainActor in
            MCPTrustMirror.apply(snapshot, sequence: sequence)
        }
    }
}
#endif
