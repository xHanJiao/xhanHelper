import Foundation

// 自家后端请求的唯一工厂：统一注入契约版本/客户端平台/构建版本，并校验响应版本与可读错误文案。
// 工程使用 SWIFT_DEFAULT_ACTOR_ISOLATION = MainActor；全部成员显式 nonisolated，
// 才能在 SSEClient 的 nonisolated delegate 回调里调用。
nonisolated enum APIRequest {
    nonisolated static let apiVersion = 1
    nonisolated static let staleServerMessage = "服务端版本过旧，请稍后重试"

    nonisolated static let headerAPIVersion = "X-API-Version"
    nonisolated static let headerClientPlatform = "X-Client-Platform"
    nonisolated static let headerClientVersion = "X-Client-Version"

    nonisolated static var platform: String {
        #if os(iOS)
        return "ios"
        #else
        return "macos"
        #endif
    }

    nonisolated static var clientVersion: String {
        let short = (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String)?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let build = (Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String)?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !short.isEmpty && !build.isEmpty { return "\(short)(\(build))" }
        if !short.isEmpty { return short }
        return "dev"
    }

    nonisolated static var headers: [String: String] {
        [
            headerAPIVersion: String(apiVersion),
            headerClientPlatform: platform,
            headerClientVersion: clientVersion,
        ]
    }

    nonisolated static func makeRequest(
        baseURL: String,
        token: String?,
        path: String,
        method: String = "GET",
        body: Data? = nil,
        headers extraHeaders: [String: String] = [:],
        timeout: TimeInterval? = nil
    ) throws -> URLRequest {
        guard let url = URL(string: "\(baseURL)\(path)") else {
            throw NSError(domain: "APIClient", code: -1000,
                          userInfo: [NSLocalizedDescriptionKey: "服务地址无效：\(baseURL)"])
        }
        var req = URLRequest(url: url)
        req.httpMethod = method
        if let body { req.httpBody = body }
        if let timeout { req.timeoutInterval = timeout }
        var merged = extraHeaders
        for (key, value) in APIRequest.headers { merged[key] = value }
        if let token, !token.isEmpty {
            merged["Authorization"] = "Bearer \(token)"
        }
        for (key, value) in merged {
            req.setValue(value, forHTTPHeaderField: key)
        }
        return req
    }

    /// 构造 multipart/form-data 请求体（单文件字段 `file`）。边界随机，文件名只取 basename 并经 UTF-8 写入。
    nonisolated static func multipartBody(
        fieldName: String = "file",
        fileName: String,
        fileData: Data,
        boundary: String = "xhan-\(UUID().uuidString)"
    ) -> (body: Data, contentType: String) {
        var body = Data()
        let safeName = (fileName as NSString).lastPathComponent
            .replacingOccurrences(of: "\"", with: "_")
            .replacingOccurrences(of: "\r", with: "_")
            .replacingOccurrences(of: "\n", with: "_")
        func append(_ s: String) { body.append(Data(s.utf8)) }
        append("--\(boundary)\r\n")
        append("Content-Disposition: form-data; name=\"\(fieldName)\"; filename=\"\(safeName)\"\r\n")
        append("Content-Type: application/octet-stream\r\n\r\n")
        body.append(fileData)
        append("\r\n--\(boundary)--\r\n")
        return (body, "multipart/form-data; boundary=\(boundary)")
    }

    /// 上传单个导入文件：走统一工厂注入 X-API-Version / X-Client-Platform / X-Client-Version（S-09）。
    nonisolated static func makeMultipartFileRequest(
        baseURL: String,
        token: String?,
        path: String,
        fieldName: String = "file",
        fileName: String,
        fileData: Data,
        timeout: TimeInterval? = 60
    ) throws -> URLRequest {
        let built = multipartBody(fieldName: fieldName, fileName: fileName, fileData: fileData)
        return try makeRequest(
            baseURL: baseURL, token: token, path: path, method: "POST",
            body: built.body, headers: ["Content-Type": built.contentType], timeout: timeout)
    }

    /// 解析统一 JSON 包装的 errMsg（兼容 err_msg/error 旧键）；解析不出退回 HTTP 状态码。
    nonisolated static func apiErrorMessage(from data: Data, status: Int) -> String {
        if let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
            for key in ["errMsg", "err_msg", "error"] {
                if let msg = obj[key] as? String, !msg.isEmpty { return msg }
            }
        }
        return "HTTP \(status)"
    }

    /// 响应头 X-API-Version：缺失/非数字按 1（机制上线前老服务端）；数值 0 保留为 0（用于自检/测试）。
    nonisolated static func serverVersion(from response: HTTPURLResponse) -> Int {
        guard let raw = response.value(forHTTPHeaderField: headerAPIVersion) else { return 1 }
        let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let version = Int(text), version >= 0 else { return 1 }
        return version
    }

    nonisolated static func isServerOlder(_ response: HTTPURLResponse) -> Bool {
        serverVersion(from: response) < apiVersion
    }

    /// 统一发自家后端请求：426 或服务端版本低于本地契约号时抛可读 NSError；其他状态原样返回给调用方处理。
    nonisolated static func send(
        _ request: URLRequest,
        session: URLSession = .shared
    ) async throws -> (Data, HTTPURLResponse) {
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse else {
            throw URLError(.badServerResponse)
        }
        if http.statusCode == 426 {
            let msg = apiErrorMessage(from: data, status: 426)
            throw NSError(domain: "XHANHTTP", code: 426,
                          userInfo: [NSLocalizedDescriptionKey: msg])
        }
        if isServerOlder(http) {
            throw NSError(domain: "XHANHTTP", code: 0,
                          userInfo: [NSLocalizedDescriptionKey: staleServerMessage])
        }
        return (data, http)
    }
}
