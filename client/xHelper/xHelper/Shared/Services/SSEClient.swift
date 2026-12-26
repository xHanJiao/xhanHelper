import Foundation
import OSLog

final class SSEClient: NSObject, URLSessionDataDelegate, @unchecked Sendable {
    private static let log = Logger(subsystem: "com.xhan.xhanHelper", category: "sseclient")

    private var session: URLSession!
    private var lineDecoder = SSELineDecoder()
    private var warnedInvalidUTF8 = false
    /// 当前流的任务；delegate 只采纳它的回调（旧任务 cancel 后仍可能有已入队的回调）
    private var currentTask: URLSessionDataTask?
    private var httpStatusCode: Int?
    /// 2xx 但响应头 X-API-Version 低于本地契约号：丢弃流并在完成时上报可读错误。
    private var responseVersionMismatch = false
    /// 非 2xx 的响应体（服务端统一 JSON 错误）：只为把 errMsg 带出来，避免客户端只看到「HTTP 400」。
    private var errorBody = Data()
    private static let maxErrorBodyBytes = 8 * 1024
    private var eventAssembler = SSEEventAssembler()
    private let lock = NSLock()

    /// 未知事件名（服务端加了新事件、客户端没跟上）：每种名字只警告一次，避免整轮刷屏。
    private let unknownEventLock = NSLock()
    private var warnedUnknownEvents = Set<String>()

    var onEvent: ((StreamEvent) -> Void)?
    var onError: ((Error) -> Void)?
    /// 流在「没收到终帧」的情况下正常结束（HTTP 2xx + 服务端关闭连接）。
    /// 续传连接恰好错过 done/error 时，调用方靠它把 UI 从流式态收尾。
    var onComplete: (() -> Void)?

    /// 本次流是否已派发终帧（done / error / idle / reset）。由 `lock` 保护。
    private var sawTerminal = false

    override convenience init() {
        // SSE 是长连接：URLSession 默认 timeoutIntervalForRequest=60s（语义为「两次数据间隔」），
        // 审批/长工具执行期间若服务端心跳被丢，会先于服务端预算被掐断。显式放到 300s。
        let config = URLSessionConfiguration.default
        config.timeoutIntervalForRequest = 300
        self.init(configuration: config)
    }

    /// 测试注入点：线上走默认 configuration；测试用 URLProtocol stub 时传自己的。
    init(configuration: URLSessionConfiguration) {
        super.init()
        configuration.timeoutIntervalForRequest = 300
        session = URLSession(configuration: configuration, delegate: self, delegateQueue: nil)
    }

    func connect(baseURL: String, token: String, message: String, conversationId: String?, deepMode: Bool, agentId: String? = nil, thinking: Bool? = nil, temperature: Double? = nil, maxTokens: Int? = nil, clientTools: [[String: Any]]? = nil, initMode: String? = nil, verifyEnabled: Bool? = nil, briefAnswer: Bool = false, voiceMode: Bool = false, attachments: [String] = [], ephemeral: Bool = false, shellAuthorizations: [[String: Any]]? = nil, mcpCatalog: [[String: Any]]? = nil) {
        // 上一轮未断开时先取消；cancel() 只是尽力而为，已入队的回调仍会执行，
        // 由下面三个 delegate 里的 task 身份守卫拦掉
        disconnect()
        var body: [String: Any] = ["message": message]
        if let cid = conversationId { body["conversation_id"] = cid }
        if deepMode { body["deep_mode"] = true }
        if let aid = agentId { body["agent_id"] = aid }
        if let t = thinking { body["thinking"] = t }
        if let temp = temperature { body["temperature"] = temp }
        if let mt = maxTokens { body["max_tokens"] = mt }
        if let ct = clientTools, !ct.isEmpty { body["client_tools"] = ct }
        // 已授权免确认的本地命令（名称/绝对路径/用法说明）：主循环模型发现通道（服务端转 notice 注入）
        if let sa = shellAuthorizations, !sa.isEmpty { body["shell_authorizations"] = sa }
        // 空 tab（无会话）场景：客户端已切换的模式经 init_mode 传给服务端，新建会话时落库
        if let im = initMode { body["init_mode"] = im }
        if let ve = verifyEnabled { body["verify_enabled"] = ve }
        // 精炼回答：开则服务端往 system prompt 注入「≤500 字」的输出约束（不走 max_tokens 硬截断）。
        // 会话级开关、每轮随请求发，与 verify_enabled 同族。
        if briefAnswer { body["brief_answer"] = true }
        // 语音轮：服务端注入短回答/无 markdown 约束（回答会被朗读）
        if voiceMode { body["voice_mode"] = true }
        // 附件图片：先经 POST /api/images/upload 上传拿到 image_id，这里只传 id 列表
        if !attachments.isEmpty { body["attachments"] = attachments }
        // 无痕：仅新建会话时生效（客户端空白 tab 开了无痕意图时随首条消息发）
        if ephemeral { body["ephemeral"] = true }
        // 服务端确认条能力协商 + 紧凑 MCP 目录（主动任务能力发现/授权校验；不进 prompt、不含 env）
        ProactiveChatBody.apply(to: &body, mcpCatalog: mcpCatalog)
        let bodyData: Data?
        do {
            bodyData = try JSONSerialization.data(withJSONObject: body)
        } catch {
            Self.log.error("failed to serialize request body: \(error.localizedDescription, privacy: .public)")
            bodyData = nil
        }
        let req: URLRequest
        do {
            req = try APIRequest.makeRequest(
                baseURL: baseURL, token: token, path: "/api/chat", method: "POST",
                body: bodyData, headers: ["Content-Type": "application/json"])
        } catch {
            onError?(error)
            return
        }
        start(session.dataTask(with: req))
    }

    /// 回前台续传：GET + `turn`/`from`，复用同一套 delegate / 任务身份守卫。
    /// 补发断点后的帧并继续跟流；服务端没有可续的轮次时返回一帧 `idle`。
    func resume(baseURL: String, token: String, conversationId: String, turn: String, from: Int64) {
        disconnect()
        var comps = URLComponents()
        comps.path = "/api/chat/stream"
        comps.queryItems = [
            URLQueryItem(name: "conversation_id", value: conversationId),
            URLQueryItem(name: "turn", value: turn),
            URLQueryItem(name: "from", value: String(from)),
        ]
        guard let path = comps.string else {
            onError?(NSError(domain: "APIClient", code: -1000,
                userInfo: [NSLocalizedDescriptionKey: "服务地址无效：\(baseURL)"]))
            return
        }
        let req: URLRequest
        do {
            req = try APIRequest.makeRequest(
                baseURL: baseURL, token: token, path: path, method: "GET",
                headers: ["Accept": "text/event-stream"])
        } catch {
            onError?(error)
            return
        }
        start(session.dataTask(with: req))
    }

    private func start(_ newTask: URLSessionDataTask) {
        lock.withLock {
            // 与 delegate 的守卫同一把锁：只有当前任务的数据/完成回调会被采纳。
            // resume() 在锁外、这之后，所以这里清一次就够，旧状态不会在中间回流。
            currentTask = newTask
            httpStatusCode = nil
            responseVersionMismatch = false
            errorBody.removeAll(keepingCapacity: true)
            sawTerminal = false
            lineDecoder.reset()
            warnedInvalidUTF8 = false
            eventAssembler.reset()
        }
        newTask.resume()
    }

    func disconnect() {
        // 先清 currentTask 再 cancel：cancel 只是尽力而为，先 cancel 会留下一段
        // 「已入队回调仍能通过守卫」的窗口。残留的一类情况是事件已 dispatch、
        // 在 Task { @MainActor } 里等着执行——那部分要按流代次（generation）才能根治。
        let stale: URLSessionDataTask? = lock.withLock {
            let t = currentTask
            currentTask = nil
            lineDecoder.reset()
            warnedInvalidUTF8 = false
            eventAssembler.reset()
            return t
        }
        stale?.cancel()
    }

    // MARK: URLSessionDataDelegate

    nonisolated func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse, completionHandler: @escaping (URLSession.ResponseDisposition) -> Void) {
        guard lock.withLock({ currentTask === dataTask }) else {
            completionHandler(.cancel)
            return
        }
        if let http = response as? HTTPURLResponse {
            lock.withLock {
                httpStatusCode = http.statusCode
                responseVersionMismatch = (200...299).contains(http.statusCode) && APIRequest.isServerOlder(http)
            }
        }
        completionHandler(.allow)
    }

    nonisolated func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        // 旧任务的残留数据不能进新流的解码器
        guard lock.withLock({ currentTask === dataTask }) else { return }
        // 非 2xx（如 404/500 的 JSON 错误体）不是 SSE 流，不喂给行解析器
        if let status = lock.withLock({ httpStatusCode }), !(200...299).contains(status) {
            lock.withLock {
                let room = Self.maxErrorBodyBytes - errorBody.count
                if room > 0 { errorBody.append(contentsOf: data.prefix(room)) }
            }
            return
        }
        if lock.withLock({ responseVersionMismatch }) { return }
        var invalidUTF8 = false
        lock.withLock {
            // 按字节缓冲到完整行再解码：块边界可能切在多字节字符中间，
            // 逐块解码会整块丢弃（曾静默吞掉 client_tool_call，见 SSELineDecoder 注释）
            let (lines, hadInvalidUTF8) = lineDecoder.append(data)
            if hadInvalidUTF8 && !warnedInvalidUTF8 {
                warnedInvalidUTF8 = true
                invalidUTF8 = true
            }
            for line in lines {
                parseLine(line.trimmingCharacters(in: .whitespacesAndNewlines))
            }
        }
        // 锁外打日志；每条流只报第一次，避免工具输出回灌时刷屏
        if invalidUTF8 {
            Self.log.warning("SSE line contained invalid UTF-8; replaced bad bytes instead of dropping the chunk")
        }
    }

    nonisolated func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        // 旧任务的完成回调会把新消息的流式气泡 finishStreaming 掉，必须拦
        guard lock.withLock({ currentTask === task }) else { return }
        if let error = error {
            let nsError = error as NSError
            if nsError.domain == NSURLErrorDomain && nsError.code == NSURLErrorCancelled {
                return
            }
            onError?(error)
            return
        }
        // 传输成功但 HTTP 非 2xx（无 error）：显式上报状态码，避免静默吞掉
        let (status, body, terminal, versionMismatch) = lock.withLock {
            (httpStatusCode, errorBody, sawTerminal, responseVersionMismatch)
        }
        if let status, !(200...299).contains(status) {
            let msg = APIRequest.apiErrorMessage(from: body, status: status)
            let nsError = NSError(domain: "XHANHTTP", code: status, userInfo: [
                NSLocalizedDescriptionKey: msg,
                // 业务判定用这个键（文案契约在服务端 view.JSONError；不要用 localizedDescription 做包含匹配）。
                "XHANErrMsg": msg,
            ])
            onError?(nsError)
            return
        }
        if versionMismatch {
            onError?(NSError(domain: "XHANHTTP", code: 0, userInfo: [
                NSLocalizedDescriptionKey: APIRequest.staleServerMessage,
            ]))
            return
        }
        // 2xx 正常关闭但没派发过终帧：半途断流（含续传错过终帧）。回调方负责收尾。
        if status != nil, !terminal {
            onComplete?()
        }
    }

    // MARK: Line parsing

    private func parseLine(_ line: String) {
        // 不在这里直接派发：一条事件可能有多行 `data:`（payload 里的换行由服务端拆开）
        guard let event = eventAssembler.feed(line) else { return }
        dispatch(event: event.event, data: event.data, id: event.id)
    }

    private func dispatch(event: String, data: String, id: String?) {
        guard let type = StreamEventType.from(eventName: event) else {
            // 注意：本方法在 `lock` 内被调用（见 didReceive data），这里必须用独立的锁。
            let first = unknownEventLock.withLock { warnedUnknownEvents.insert(event).inserted }
            if first {
                Self.log.warning("unknown SSE event (server/client drift): \(event, privacy: .public)")
            }
            return
        }
        switch type {
        case .done, .error, .idle, .reset:
            sawTerminal = true
        default:
            break
        }
        onEvent?(StreamEvent(type: type, data: data, id: id))
    }
}

