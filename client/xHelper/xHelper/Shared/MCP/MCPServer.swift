#if os(macOS)
@preconcurrency import Foundation
import Darwin

nonisolated enum MCPServerState: Sendable, Equatable {
    case stopped
    case starting
    case ready
    case error
}

// MCPServer — 单个 MCP 子进程封装。
// JSON-RPC 2.0 over stdio（newline-delimited），pending 路由用 CheckedContinuation。
// 进程用 posix_spawn + POSIX_SPAWN_SETPGROUP 启动（让子进程及其孙进程自成进程组，
// 退出/超时时 SIGTERM→SIGKILL 整组清理，探针 P1：纯 terminate 会留下孙进程）。
// 生命周期由 MCPManager（actor）串行驱动；readLoop / stderr 回调线程只经 lock 触碰内部状态。
nonisolated final class MCPServer: @unchecked Sendable {
    static let stderrMaxLines = 20
    static let stderrLineMaxBytes = 500
    static let stdoutLineMaxBytes = 1_048_576

    let config: MCPServerConfig
    private let startTimeout: TimeInterval
    private let killGrace: TimeInterval
    private let now: @Sendable () -> Date

    private let lock = NSLock()
    private let writeQueue = DispatchQueue(label: "xhanHelper.MCPServer.write")
    private nonisolated(unsafe) var _state: MCPServerState = .stopped
    private nonisolated(unsafe) var _toolsCache: [MCPToolDef] = []
    private nonisolated(unsafe) var _lastUsedAt: Date
    private nonisolated(unsafe) var _inFlight = 0
    private nonisolated(unsafe) var _lastError: String?
    private nonisolated(unsafe) var _stderrTail: [String] = []
    private nonisolated(unsafe) var _invalidLines = 0
    private nonisolated(unsafe) var _pid: Int32?

    private nonisolated(unsafe) var stdinPipe: Pipe?
    private nonisolated(unsafe) var stdoutPipe: Pipe?
    private nonisolated(unsafe) var stderrPipe: Pipe?
    private nonisolated(unsafe) var exitSource: DispatchSourceProcess?
    private nonisolated(unsafe) var processExited = true
    private nonisolated(unsafe) var buffer = Data()
    private nonisolated(unsafe) var discardingOversizeLine = false
    private nonisolated(unsafe) var stderrBuffer = Data()
    private nonisolated(unsafe) var stderrDiscardUntilNewline = false
    private nonisolated(unsafe) var nextID: Int64 = 0
    private nonisolated(unsafe) var pending: [Int64: CheckedContinuation<JSONRPCResponse, Error>] = [:]
    private nonisolated(unsafe) var stopping = false
    private nonisolated(unsafe) var unexpectedExitReported = false
    private nonisolated(unsafe) var throttledInvalidLineLogged = false

    /// 意外退出/EOF 通知（manager 据此移除进程表 + 标记 error）。只触发一次。
    nonisolated(unsafe) var onUnexpectedExit: (@Sendable (String) -> Void)?

    nonisolated init(
        config: MCPServerConfig,
        startTimeout: TimeInterval = MCPDefaults.startTimeout,
        killGrace: TimeInterval = MCPDefaults.killGrace,
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.config = config
        self.startTimeout = startTimeout
        self.killGrace = killGrace
        self.now = now
        self._lastUsedAt = now()
    }

    // MARK: - 线程安全属性

    var state: MCPServerState {
        lock.withLock { _state }
    }

    var toolsCache: [MCPToolDef] {
        lock.withLock { _toolsCache }
    }

    var lastUsedAt: Date {
        lock.withLock { _lastUsedAt }
    }

    var inFlight: Int {
        lock.withLock { _inFlight }
    }

    var lastError: String? {
        lock.withLock { _lastError }
    }

    var stderrTail: [String] {
        lock.withLock { _stderrTail }
    }

    var invalidLines: Int {
        lock.withLock { _invalidLines }
    }

    var pid: Int32? {
        lock.withLock { _pid }
    }

    private func setState(_ newState: MCPServerState) {
        lock.withLock { _state = newState }
    }

    // MARK: - 启动 + MCP 握手

    nonisolated func start() async throws {
        setState(.starting)
        lock.withLock {
            stopping = false
            unexpectedExitReported = false
            throttledInvalidLineLogged = false
            discardingOversizeLine = false
            buffer.removeAll()
            stderrBuffer.removeAll()
            stderrDiscardUntilNewline = false
        }

        // 只透传运行第三方可执行所需的最小宿主环境，避免把宿主 Keys（LLM_* / XHAN_* 等）泄给 MCP 进程。
        let allowedEnvKeys: Set<String> = [
            "HOME", "USER", "LOGNAME", "TMPDIR", "PATH", "LANG", "LC_ALL", "LC_CTYPE",
            "TERM", "SHELL", "__CF_USER_TEXT_ENCODING", "XDG_CONFIG_HOME", "XDG_CACHE_HOME",
        ]
        var env: [String: String] = [:]
        for (key, value) in ProcessInfo.processInfo.environment
        where allowedEnvKeys.contains(key) || key.hasPrefix("LC_") {
            env[key] = value
        }
        let extraPath = "/opt/homebrew/bin:/usr/local/bin"
        env["PATH"] = extraPath + ":" + (env["PATH"] ?? "/usr/bin:/bin")
        if let custom = config.env {
            env.merge(custom) { _, new in new }
        }

        let inPipe = Pipe()
        let outPipe = Pipe()
        let errPipe = Pipe()
        let inRead = inPipe.fileHandleForReading.fileDescriptor
        let inWrite = inPipe.fileHandleForWriting.fileDescriptor
        // 子进程被 kill 后写端可能继续写入：抑制 SIGPIPE，让 write 以错误返回而不是终止宿主进程。
        _ = fcntl(inWrite, F_SETNOSIGPIPE, 1)
        let outRead = outPipe.fileHandleForReading.fileDescriptor
        let outWrite = outPipe.fileHandleForWriting.fileDescriptor
        let errRead = errPipe.fileHandleForReading.fileDescriptor
        let errWrite = errPipe.fileHandleForWriting.fileDescriptor

        func closeAllPipes() {
            for pipe in [inPipe, outPipe, errPipe] {
                try? pipe.fileHandleForReading.close()
                try? pipe.fileHandleForWriting.close()
            }
        }
        var actions: posix_spawn_file_actions_t?
        guard posix_spawn_file_actions_init(&actions) == 0 else {
            closeAllPipes()
            setState(.error)
            throw MCPError(message: "启动 \(config.command) 失败: file_actions_init")
        }
        defer { posix_spawn_file_actions_destroy(&actions) }
        posix_spawn_file_actions_adddup2(&actions, inRead, STDIN_FILENO)
        posix_spawn_file_actions_adddup2(&actions, outWrite, STDOUT_FILENO)
        posix_spawn_file_actions_adddup2(&actions, errWrite, STDERR_FILENO)
        for fd in [inRead, inWrite, outRead, outWrite, errRead, errWrite] where fd > STDERR_FILENO {
            posix_spawn_file_actions_addclose(&actions, fd)
        }

        var attr: posix_spawnattr_t?
        guard posix_spawnattr_init(&attr) == 0 else {
            closeAllPipes()
            setState(.error)
            throw MCPError(message: "启动 \(config.command) 失败: spawnattr_init")
        }
        defer { posix_spawnattr_destroy(&attr) }
        // 独立进程组：pgid = 子进程 pid（0 表示用子进程 pid）；孙进程继承同一进程组。
        // 重置信号处置/掩码：父进程（App/测试）若忽略了 SIGTERM，子进程不能继承忽略。
        var sigDefault = sigset_t()
        sigfillset(&sigDefault)
        posix_spawnattr_setsigdefault(&attr, &sigDefault)
        var emptyMask = sigset_t()
        sigemptyset(&emptyMask)
        posix_spawnattr_setsigmask(&attr, &emptyMask)
        posix_spawnattr_setflags(&attr, Int16(POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_SETSIGDEF | POSIX_SPAWN_SETSIGMASK))
        posix_spawnattr_setpgroup(&attr, 0)

        let argvStrings = ["/usr/bin/env", config.command] + config.args
        let argv: [UnsafeMutablePointer<CChar>?] = argvStrings.map { strdup($0) } + [nil]
        let envp: [UnsafeMutablePointer<CChar>?] = env.map { strdup("\($0.key)=\($0.value)") } + [nil]
        defer {
            for p in argv where p != nil { free(p) }
            for p in envp where p != nil { free(p) }
        }

        var childPid: pid_t = 0
        let rc = posix_spawn(&childPid, "/usr/bin/env", &actions, &attr, argv, envp)
        guard rc == 0 else {
            closeAllPipes()
            let msg = "启动 \(config.command) 失败: \(String(cString: strerror(rc)))"
            setState(.error)
            lock.withLock { _lastError = msg }
            throw MCPError(message: msg)
        }

        // 父进程关闭子端 fd（保留 stdin 写端 / stdout 读端 / stderr 读端）
        try? inPipe.fileHandleForReading.close()
        try? outPipe.fileHandleForWriting.close()
        try? errPipe.fileHandleForWriting.close()

        let pid = childPid
        let source = DispatchSource.makeProcessSource(identifier: pid, eventMask: .exit, queue: DispatchQueue.global()) as DispatchSourceProcess
        source.setEventHandler { [weak self] in
            source.cancel()
            var status: Int32 = 0
            let waited = waitpid(pid, &status, 0)
            let exitStatus: Int32
            if waited == pid {
                let low = status & 0x7f
                if low == 0 {
                    exitStatus = (status >> 8) & 0xff
                } else {
                    exitStatus = 128 + low
                }
            } else {
                exitStatus = -1
            }
            self?.handleProcessExit(status: exitStatus)
        }
        lock.withLock {
            stdinPipe = inPipe
            stdoutPipe = outPipe
            stderrPipe = errPipe
            exitSource = source
            _pid = pid
            processExited = false
        }
        source.resume()

        outPipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            if data.isEmpty {
                self?.handleEOF()
            } else {
                self?.handleData(data)
            }
        }
        errPipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            self?.handleStderr(data)
        }

        do {
            // MCP 握手：initialize → initialized 通知 → tools/list
            let initResp = try await call(method: "initialize", params: [
                "protocolVersion": "2024-11-05",
                "capabilities": [String: Any](),
                "clientInfo": ["name": "xhanHelper", "version": "0.1.0"],
            ], timeoutSecs: startTimeout)
            if initResp.isError {
                throw MCPError(message: "initialize 失败: \(initResp.errorMessage ?? "unknown")")
            }
            try await send(JSONRPC.notificationData(method: "notifications/initialized"))

            let listResp = try await call(method: "tools/list", timeoutSecs: startTimeout)
            if listResp.isError {
                throw MCPError(message: "tools/list 失败: \(listResp.errorMessage ?? "unknown")")
            }
            let tools = MCPToolDef.parseList(from: listResp.result)
            lock.withLock {
                _toolsCache = tools
                _lastUsedAt = now()
                _state = .ready
            }
            MCPLog.info("[MCP] \(config.name) ready, \(tools.count) tools")
        } catch {
            let reason = (error as? MCPError)?.message ?? error.localizedDescription
            lock.withLock { _lastError = reason }
            stop(error: MCPError(message: reason))
            setState(.error)
            throw error
        }
    }

    // MARK: - 停止

    /// 停止进程（幂等）：SIGTERM 进程组 → `killGrace` 后 SIGKILL；pending 立刻以 `error` 失败。
    nonisolated func stop(error: MCPError = MCPError(message: "MCP server 已停止", kind: .notRunning)) {
        stopWithOutcome(error: error)
    }

    private func stopWithOutcome(error: MCPError) {
        let captured = lock.withLock { () -> (Int32?, Bool, Pipe?, Pipe?, Pipe?) in
            stopping = true
            let pid = _pid
            let exited = processExited
            let outP = stdoutPipe
            let errP = stderrPipe
            let inP = stdinPipe
            stdinPipe = nil
            stdoutPipe = nil
            stderrPipe = nil
            _state = .stopped
            return (pid, exited, outP, errP, inP)
        }
        let (pid, wasExited, outPipe, errPipe, inPipe) = captured
        outPipe?.fileHandleForReading.readabilityHandler = nil
        errPipe?.fileHandleForReading.readabilityHandler = nil
        // 不等待 writeQueue：阻塞中的 stdin 写入必须允许 stop 立即发信号/回失败（子进程死亡后写入会自行返回）。
        writeQueue.async { [pipe = inPipe] in
            try? pipe?.fileHandleForWriting.close()
        }
        try? outPipe?.fileHandleForReading.close()
        try? errPipe?.fileHandleForReading.close()
        failAllPending(error)
        guard let pid, !wasExited else { return }

        // 进程组 + 后代进程表（macOS 上某些运行时会把孙进程另起进程组，单杀组会漏）。
        let descendants = Self.collectDescendants(of: pid)
        let pidInfo = Self.processInfo(pid)
        _ = kill(-pid, SIGTERM)
        for d in descendants where Self.isSameProcess(d) { _ = kill(d.pid, SIGTERM) }
        let grace = killGrace
        // 不捕获 self：stop() 后实例很快被释放，弱引用会提前 return 导致忽略 SIGTERM 的进程残留。
        let groupKey = pidInfo.map { ProcKey(pid: pid, startSec: $0.startSec, startUsec: $0.startUsec) }
        DispatchQueue.global().asyncAfter(deadline: .now() + grace) {
            if let groupKey, Self.isSameProcess(groupKey) {
                _ = kill(-pid, SIGKILL)
            }
            for d in descendants where Self.isSameProcess(d) {
                _ = kill(d.pid, SIGKILL)
            }
        }
        MCPLog.info("[MCP] \(config.name) stopped")
    }

    // MARK: - 进程树清理（libproc）

    private struct ProcKey: Sendable {
        let pid: Int32
        let startSec: UInt64
        let startUsec: UInt64
    }

    private static func processInfo(_ pid: Int32) -> (ppid: Int32, startSec: UInt64, startUsec: UInt64)? {
        var info = proc_bsdinfo()
        let sz = Int32(MemoryLayout<proc_bsdinfo>.size)
        guard proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, sz) == sz else { return nil }
        return (Int32(info.pbi_ppid), UInt64(info.pbi_start_tvsec), UInt64(info.pbi_start_tvusec))
    }

    private static func allProcessInfos() -> [Int32: (ppid: Int32, startSec: UInt64, startUsec: UInt64)] {
        var capacity = 4096
        while capacity <= 65_536 {
            var pids = [pid_t](repeating: 0, count: capacity)
            let n = proc_listallpids(&pids, Int32(capacity * MemoryLayout<pid_t>.size))
            if n <= 0 { return [:] }
            if Int(n) >= capacity {
                capacity *= 2
                continue
            }
            var out: [Int32: (ppid: Int32, startSec: UInt64, startUsec: UInt64)] = [:]
            for pid in pids.prefix(Int(n)) where pid > 0 {
                if let info = processInfo(pid) {
                    out[pid] = info
                }
            }
            return out
        }
        return [:]
    }

    private static func collectDescendants(of root: Int32) -> [ProcKey] {
        let all = allProcessInfos()
        var childrenByParent: [Int32: [Int32]] = [:]
        for (pid, info) in all where info.ppid > 0 {
            childrenByParent[info.ppid, default: []].append(pid)
        }
        var result: [ProcKey] = []
        var queue = childrenByParent[root] ?? []
        var seen = Set<Int32>()
        while let pid = queue.popLast() {
            guard seen.insert(pid).inserted else { continue }
            if let info = all[pid] {
                result.append(ProcKey(pid: pid, startSec: info.startSec, startUsec: info.startUsec))
            }
            if let kids = childrenByParent[pid] {
                queue.append(contentsOf: kids)
            }
        }
        return result
    }

    private static func isSameProcess(_ key: ProcKey) -> Bool {
        guard let info = processInfo(key.pid) else { return false }
        return info.startSec == key.startSec && info.startUsec == key.startUsec
    }

    /// 供 manager 快照/错误详情读取（线程安全）。
    func diagnostics() -> (lastError: String?, stderrTail: [String], invalidLines: Int) {
        lock.withLock { (_lastError, _stderrTail, _invalidLines) }
    }

    // MARK: - 工具调用

    /// tools/call；`timeoutSecs` 超时后抛出 `.timeout`（manager 负责杀实例）。
    nonisolated func callTool(name: String, args: [String: Any], timeoutSecs: TimeInterval = MCPDefaults.callTimeoutCap) async throws -> Data {
        lock.withLock {
            _inFlight += 1
            _lastUsedAt = now()
        }
        defer {
            lock.withLock {
                _inFlight -= 1
                _lastUsedAt = now()
            }
        }

        let resp = try await call(method: "tools/call", params: [
            "name": name,
            "arguments": args,
        ], timeoutSecs: timeoutSecs)
        if resp.isError {
            throw MCPError(message: resp.errorMessage ?? "tools/call 失败", kind: .generic)
        }
        guard let result = resp.result else {
            return Data("{}".utf8)
        }
        return try JSONSerialization.data(withJSONObject: result, options: [.sortedKeys])
    }

    // MARK: - JSON-RPC call（pending + continuation）

    nonisolated func call(method: String, params: [String: Any]? = nil, timeoutSecs: TimeInterval) async throws -> JSONRPCResponse {
        let id = lock.withLock {
            nextID += 1
            return nextID
        }

        return try await withCheckedThrowingContinuation { cont in
            let stillRunning = lock.withLock { () -> Bool in
                pending[id] = cont
                return _pid != nil && !stopping && !processExited
            }
            if !stillRunning {
                let c = lock.withLock { pending.removeValue(forKey: id) }
                c?.resume(throwing: MCPError(message: "MCP 进程未运行", kind: .notRunning))
                return
            }

            // 超时兜底先于写入注册：stdin 写入可能被不读输入的子进程阻塞。
            DispatchQueue.global().asyncAfter(deadline: .now() + timeoutSecs) { [weak self] in
                guard let self else { return }
                let c = self.lock.withLock { self.pending.removeValue(forKey: id) }
                c?.resume(throwing: MCPError(message: "\(method) 超时（\(Self.formatSeconds(timeoutSecs))）", kind: .timeout))
            }
            let payload: Data
            do {
                payload = try JSONRPC.requestData(id: id, method: method, params: params)
            } catch {
                let c = lock.withLock { pending.removeValue(forKey: id) }
                c?.resume(throwing: error)
                return
            }
            enqueueWrite(payload) { [weak self] err in
                guard let err, let self else { return }
                let c = self.lock.withLock { self.pending.removeValue(forKey: id) }
                if let c {
                    c.resume(throwing: err)
                } else {
                    MCPLog.info("[MCP] \(self.config.name) 请求写入失败（请求已超时或已停止，忽略）：\(err.message)")
                }
            }
        }
    }

    nonisolated static func formatSeconds(_ secs: TimeInterval) -> String {
        if secs == secs.rounded() {
            return "\(Int(secs))s"
        }
        return String(format: "%.1fs", secs)
    }

    nonisolated private func send(_ data: Data) async throws {
        let error: MCPError? = await withCheckedContinuation { cont in
            enqueueWrite(data) { err in
                cont.resume(returning: err)
            }
        }
        if let error { throw error }
    }

    /// 串行写入队列：同一连接的 NDJSON 行不会交错，且写入阻塞不占用 Swift 并发/actor 线程。
    nonisolated private func enqueueWrite(_ data: Data, completion: @escaping @Sendable (MCPError?) -> Void) {
        writeQueue.async { [weak self] in
            guard let self else {
                completion(MCPError(message: "MCPServer 已释放", kind: .notRunning))
                return
            }
            let fh = self.lock.withLock { self.stdinPipe?.fileHandleForWriting }
            guard let fh else {
                completion(MCPError(message: "MCP 进程未运行", kind: .notRunning))
                return
            }
            do {
                try fh.write(contentsOf: data)
                completion(nil)
            } catch {
                completion(MCPError(message: "写入 MCP 进程失败: \(error.localizedDescription)", kind: .exited))
            }
        }
    }

    // MARK: - stdout readLoop

    nonisolated private func handleData(_ data: Data) {
        typealias PendingCont = CheckedContinuation<JSONRPCResponse, Error>
        let ready: [(PendingCont, JSONRPCResponse)] = lock.withLock {
            var out: [(PendingCont, JSONRPCResponse)] = []
            buffer.append(data)
            if discardingOversizeLine {
                if let idx = buffer.firstIndex(of: 0x0A) {
                    buffer.removeSubrange(buffer.startIndex...idx)
                    discardingOversizeLine = false
                } else {
                    buffer.removeAll(keepingCapacity: false)
                    return out
                }
            }
            while let idx = buffer.firstIndex(of: 0x0A) {
                let line = buffer.subdata(in: buffer.startIndex..<idx)
                buffer.removeSubrange(buffer.startIndex...idx)
                if line.count > Self.stdoutLineMaxBytes {
                    _invalidLines += 1
                    logInvalidLineThrottled(reason: "单行超过 1MB")
                    continue
                }
                guard !line.isEmpty else { continue }
                let trimmed = Self.trimWhitespace(line)
                if trimmed.isEmpty { continue }
                guard let obj = try? JSONSerialization.jsonObject(with: trimmed) as? [String: Any] else {
                    _invalidLines += 1
                    logInvalidLineThrottled(reason: "非 JSON 行")
                    continue
                }
                guard let resp = JSONRPCResponse.parse(object: obj) else {
                    continue // 服务端通知，合法忽略
                }
                guard let id = resp.id else {
                    _invalidLines += 1
                    logInvalidLineThrottled(reason: "缺少 id")
                    continue
                }
                if let c = pending.removeValue(forKey: id) {
                    out.append((c, resp))
                }
            }
            if buffer.count > Self.stdoutLineMaxBytes {
                buffer.removeAll(keepingCapacity: false)
                discardingOversizeLine = true
                _invalidLines += 1
                logInvalidLineThrottled(reason: "stdout 缓冲超过 1MB")
            }
            return out
        }
        for (c, resp) in ready {
            c.resume(returning: resp)
        }
    }

    nonisolated private static func trimWhitespace(_ data: Data) -> Data {
        var start = data.startIndex
        var end = data.endIndex
        while start < end, data[start] == 0x20 || data[start] == 0x09 || data[start] == 0x0D {
            start = data.index(after: start)
        }
        while end > start, data[data.index(before: end)] == 0x20 || data[data.index(before: end)] == 0x09 || data[data.index(before: end)] == 0x0D {
            end = data.index(before: end)
        }
        return data.subdata(in: start..<end)
    }

    private func logInvalidLineThrottled(reason: String) {
        guard !throttledInvalidLineLogged else { return }
        throttledInvalidLineLogged = true
        MCPLog.error("[MCP] \(config.name) stdout 忽略无效行（\(reason)）；后续同类不再逐行记录（累计 \(_invalidLines) 行）")
    }

    // MARK: - stderr readLoop

    nonisolated private func handleStderr(_ data: Data) {
        lock.withLock {
            stderrBuffer.append(data)
            while let idx = stderrBuffer.firstIndex(of: 0x0A) {
                let line = stderrBuffer.subdata(in: stderrBuffer.startIndex..<idx)
                stderrBuffer.removeSubrange(stderrBuffer.startIndex...idx)
                if stderrDiscardUntilNewline {
                    stderrDiscardUntilNewline = false
                    continue
                }
                appendStderrLineLocked(line)
            }
            if stderrBuffer.count > Self.stderrLineMaxBytes {
                let head = Data(stderrBuffer.prefix(Self.stderrLineMaxBytes))
                appendStderrLineLocked(head)
                stderrBuffer.removeAll(keepingCapacity: false)
                stderrDiscardUntilNewline = true
            }
        }
    }

    private nonisolated func appendStderrLineLocked(_ raw: Data) {
        var line = raw
        if line.last == 0x0D { line = line.dropLast() }
        let text = Self.truncateUTF8(String(decoding: line, as: UTF8.self), maxBytes: Self.stderrLineMaxBytes)
        _stderrTail.append(text)
        if _stderrTail.count > Self.stderrMaxLines {
            _stderrTail.removeFirst(_stderrTail.count - Self.stderrMaxLines)
        }
    }

    nonisolated private static func truncateUTF8(_ s: String, maxBytes: Int) -> String {
        if s.utf8.count <= maxBytes { return s }
        var out = ""
        var count = 0
        for ch in s {
            let n = ch.utf8.count
            if count + n > maxBytes { break }
            out.append(ch)
            count += n
        }
        return out
    }

    // MARK: - 退出/EOF

    private func reportUnexpectedExitOnce(_ reason: String) {
        let shouldReport = lock.withLock { () -> Bool in
            guard !stopping, !unexpectedExitReported else { return false }
            unexpectedExitReported = true
            return true
        }
        guard shouldReport else { return }
        MCPLog.error("[MCP] \(config.name) \(reason)")
        lock.withLock {
            _lastError = reason
            _state = .error
        }
        failAllPending(MCPError(message: reason, kind: .exited))
        onUnexpectedExit?(reason)
    }

    nonisolated private func handleEOF() {
        reportUnexpectedExitOnce("stdout closed（进程输出流已关闭）")
    }

    private func handleProcessExit(status: Int32) {
        lock.withLock {
            processExited = true
            _pid = nil
            stdoutPipe?.fileHandleForReading.readabilityHandler = nil
            stderrPipe?.fileHandleForReading.readabilityHandler = nil
        }
        let message = status >= 0 ? "进程退出（exit \(status)）" : "进程退出"
        reportUnexpectedExitOnce(message)
    }

    nonisolated private func failAllPending(_ error: Error) {
        let conts = lock.withLock {
            let r = pending
            pending.removeAll()
            return r
        }
        for (_, c) in conts {
            c.resume(throwing: error)
        }
    }
}
#endif
