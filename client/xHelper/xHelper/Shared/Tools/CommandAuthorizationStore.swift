#if os(macOS)
import Foundation
import Darwin

/// 本机命令授权表存储：唯一读写方，线程安全不可变快照（NSLock）。
/// 路径 `Application Support/<ToolsDataRoot>/shell/commands.json`（0600、目录 0700、原子写 + `.bak`）；
/// 损坏/权限异常按空表处理（fail closed，保留原文件不覆盖）。
nonisolated final class CommandAuthorizationStore: @unchecked Sendable {
    static let shared = CommandAuthorizationStore(dataRoot: CommandAuthorizationCore.dataRootURL)

    let dataRoot: URL
    private let lock = NSLock()
    private var entries: [CommandAuthorizationEntry] = []
    private var loadErrorMessage: String?
    private var hasLoaded = false

    init(dataRoot: URL) {
        self.dataRoot = dataRoot
    }

    var configDirectoryURL: URL {
        dataRoot.appendingPathComponent("shell", isDirectory: true)
    }

    var configFileURL: URL {
        configDirectoryURL.appendingPathComponent("commands.json")
    }

    var backupFileURL: URL {
        configDirectoryURL.appendingPathComponent("commands.json.bak")
    }

    // MARK: - 读取 / 快照

    /// 线程安全快照（供 ShellCommandPolicy / 工具 schema 同步读取）。
    func snapshot() -> [CommandAuthorizationEntry] {
        lock.lock()
        defer { lock.unlock() }
        return entries
    }

    var loadError: String? {
        lock.lock()
        defer { lock.unlock() }
        return loadErrorMessage
    }

    /// 启动/进入设置页时加载。损坏/权限异常 → 日志 + 空表 + loadError（不覆盖原文件）。
    func load() {
        lock.lock()
        defer { lock.unlock() }
        loadLocked()
    }

    private func ensureLoadedLocked() {
        if !hasLoaded { loadLocked() }
    }

    private func loadLocked() {
        hasLoaded = true
        let fm = FileManager.default
        if let permErr = CommandAuthorizationCore.configPermissionsError(
            file: configFileURL, directory: configDirectoryURL) {
            print("[CommandAuthorizationStore] 授权配置权限异常，按空表处理：\(permErr)")
            entries = []
            loadErrorMessage = "授权配置权限异常：\(permErr)"
            return
        }
        guard fm.fileExists(atPath: configFileURL.path) else {
            entries = []
            loadErrorMessage = nil
            return
        }
        do {
            let data = try Data(contentsOf: configFileURL)
            let decoded = try CommandAuthorizationCore.decode(data)
            if decoded.dropped > 0 {
                print("[CommandAuthorizationStore] 丢弃 \(decoded.dropped) 条非法/高危/内置授权条目")
            }
            entries = decoded.entries
            loadErrorMessage = nil
        } catch {
            print("[CommandAuthorizationStore] 授权配置加载失败（按空表处理）：\(error.localizedDescription)")
            entries = []
            loadErrorMessage = "授权配置损坏：\(error.localizedDescription)"
        }
    }

    func status(for entry: CommandAuthorizationEntry) -> CommandAuthorizationEntryStatus {
        CommandAuthorizationCore.entryStatus(entry)
    }

    // MARK: - 变更

    /// 添加一条授权（校验绝对路径/可执行/属主权限/高危/内置/重复/上限；保存 hash）。
    @discardableResult
    func add(path: String, name: String? = nil, usage: String = "") throws -> CommandAuthorizationEntry {
        lock.lock()
        defer { lock.unlock() }
        ensureLoadedLocked()
        let entry = try CommandAuthorizationCore.makeEntry(
            path: path, name: name, usage: usage, existing: entries)
        let updated = entries + [entry]
        try persistLocked(updated)
        entries = updated
        loadErrorMessage = nil
        return entry
    }

    /// 重新校验并重算 hash（文件更新后用户点「更新授权」）。
    @discardableResult
    func updateAuthorization(path: String) throws -> CommandAuthorizationEntry {
        lock.lock()
        defer { lock.unlock() }
        ensureLoadedLocked()
        guard let idx = entries.firstIndex(where: { $0.path == path }) else {
            throw CommandAuthorizationError.invalidPath("未找到授权条目：\(path)")
        }
        let current = entries[idx]
        let others = entries.filter { $0.path != path }
        let refreshed = try CommandAuthorizationCore.refreshAuthorization(for: current, existingOthers: others)
        var updated = entries
        updated[idx] = refreshed
        try persistLocked(updated)
        entries = updated
        loadErrorMessage = nil
        return refreshed
    }

    /// 编辑名称/用法说明（不改路径与 hash）。
    @discardableResult
    func updateDescription(path: String, name: String, usage: String) throws -> CommandAuthorizationEntry {
        lock.lock()
        defer { lock.unlock() }
        ensureLoadedLocked()
        guard let idx = entries.firstIndex(where: { $0.path == path }) else {
            throw CommandAuthorizationError.invalidPath("未找到授权条目：\(path)")
        }
        let current = entries[idx]
        let normalizedName = CommandAuthorizationCore.normalizeName(name)
        let effectiveName = normalizedName.isEmpty
            ? String((current.path as NSString).lastPathComponent.prefix(CommandAuthorizationCore.nameMaxRunes))
            : normalizedName
        let updatedEntry = CommandAuthorizationEntry(
            name: effectiveName,
            path: current.path,
            usage: CommandAuthorizationCore.normalizeUsage(usage),
            sha256: current.sha256,
            createdAt: current.createdAt
        )
        var updated = entries
        updated[idx] = updatedEntry
        try persistLocked(updated)
        entries = updated
        return updatedEntry
    }

    /// 移除授权条目（立即生效）。
    @discardableResult
    func remove(path: String) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        ensureLoadedLocked()
        guard entries.contains(where: { $0.path == path }) else { return false }
        let updated = entries.filter { $0.path != path }
        do {
            try persistLocked(updated)
        } catch {
            print("[CommandAuthorizationStore] 移除保存失败：\(error.localizedDescription)")
            return false
        }
        entries = updated
        return true
    }

    // MARK: - 持久化

    private func persistLocked(_ newEntries: [CommandAuthorizationEntry]) throws {
        let fm = FileManager.default
        do {
            if !fm.fileExists(atPath: configDirectoryURL.path) {
                try fm.createDirectory(at: configDirectoryURL, withIntermediateDirectories: true,
                                       attributes: [.posixPermissions: 0o700])
            }
            try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: configDirectoryURL.path)
        } catch {
            throw CommandAuthorizationError.io("创建配置目录失败：\(error.localizedDescription)")
        }
        let data = try CommandAuthorizationCore.encode(newEntries)
        if fm.fileExists(atPath: configFileURL.path) {
            do {
                let old = try Data(contentsOf: configFileURL)
                try atomicWrite(old, to: backupFileURL)
            } catch {
                throw CommandAuthorizationError.io("备份旧配置失败：\(error.localizedDescription)")
            }
        }
        try atomicWrite(data, to: configFileURL)
    }

    /// 写临时文件（0600）→ fsync → rename 原子替换 → 目录 fsync。
    private func atomicWrite(_ data: Data, to dest: URL) throws {
        let fm = FileManager.default
        let dir = dest.deletingLastPathComponent()
        if !fm.fileExists(atPath: dir.path) {
            do {
                try fm.createDirectory(at: dir, withIntermediateDirectories: true,
                                       attributes: [.posixPermissions: 0o700])
            } catch {
                throw CommandAuthorizationError.io("创建目录失败：\(error.localizedDescription)")
            }
        }
        let tmp = dir.appendingPathComponent(".\(dest.lastPathComponent).tmp-\(UUID().uuidString)")
        do {
            try data.write(to: tmp, options: [])
            try fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: tmp.path)
            let fd = open(tmp.path, O_RDONLY)
            guard fd >= 0 else {
                throw CommandAuthorizationError.io("打开临时文件失败：\(String(cString: strerror(errno)))")
            }
            if fsync(fd) != 0 {
                let msg = String(cString: strerror(errno))
                close(fd)
                throw CommandAuthorizationError.io("fsync 失败：\(msg)")
            }
            close(fd)
            if rename(tmp.path, dest.path) != 0 {
                throw CommandAuthorizationError.io("rename 失败：\(String(cString: strerror(errno)))")
            }
            try? fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: dest.path)
            let dirFD = open(dir.path, O_RDONLY)
            if dirFD >= 0 {
                if fsync(dirFD) != 0 {
                    print("[CommandAuthorizationStore] 目录 fsync 失败：\(String(cString: strerror(errno)))")
                }
                close(dirFD)
            }
        } catch {
            try? fm.removeItem(at: tmp)
            if let e = error as? CommandAuthorizationError { throw e }
            throw CommandAuthorizationError.io(error.localizedDescription)
        }
    }
}
#endif
