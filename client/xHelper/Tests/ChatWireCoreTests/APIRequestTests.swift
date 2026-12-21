import XCTest
@testable import ChatWireCore

final class APIRequestTests: XCTestCase {
    private final class StubProtocol: URLProtocol {
        static var status = 200
        static var headers: [String: String] = [:]
        static var body = Data()
        static var lastRequest: URLRequest?

        override class func canInit(with request: URLRequest) -> Bool { true }
        override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

        override func startLoading() {
            Self.lastRequest = request
            let resp = HTTPURLResponse(
                url: request.url!, statusCode: Self.status, httpVersion: "HTTP/1.1",
                headerFields: Self.headers)!
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            if !Self.body.isEmpty {
                client?.urlProtocol(self, didLoad: Self.body)
            }
            client?.urlProtocolDidFinishLoading(self)
        }

        override func stopLoading() {}

        static func reset(status: Int = 200, headers: [String: String] = [:], body: Data = Data()) {
            Self.status = status
            Self.headers = headers
            Self.body = body
            Self.lastRequest = nil
        }
    }

    override func setUp() {
        super.setUp()
        StubProtocol.reset()
    }

    private func makeSession() -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        return URLSession(configuration: config)
    }

    private func httpResponse(status: Int = 200, headers: [String: String] = [:]) -> HTTPURLResponse {
        HTTPURLResponse(
            url: URL(string: "https://h.example/api/x")!, statusCode: status,
            httpVersion: "HTTP/1.1", headerFields: headers)!
    }

    // MARK: Headers / version

    func testHeadersAndVersionConstants() {
        XCTAssertEqual(APIRequest.apiVersion, 1)
        XCTAssertEqual(APIRequest.platform, "macos")
        XCTAssertFalse(APIRequest.clientVersion.isEmpty)
        let headers = APIRequest.headers
        XCTAssertEqual(headers["X-API-Version"], "1")
        XCTAssertEqual(headers["X-Client-Platform"], "macos")
        XCTAssertEqual(headers["X-Client-Version"], APIRequest.clientVersion)
    }

    // MARK: makeRequest

    func testMakeRequestInjectsHeadersTokenAndFields() throws {
        let body = Data("hello".utf8)
        let req = try APIRequest.makeRequest(
            baseURL: "https://h.example", token: "tok", path: "/api/x?a=1",
            method: "POST", body: body, headers: ["Content-Type": "application/json"],
            timeout: 120)
        XCTAssertEqual(req.url?.absoluteString, "https://h.example/api/x?a=1")
        XCTAssertEqual(req.httpMethod, "POST")
        XCTAssertEqual(req.httpBody, body)
        XCTAssertEqual(req.timeoutInterval, 120)
        XCTAssertEqual(req.value(forHTTPHeaderField: "Authorization"), "Bearer tok")
        XCTAssertEqual(req.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertEqual(req.value(forHTTPHeaderField: "X-API-Version"), "1")
        XCTAssertEqual(req.value(forHTTPHeaderField: "X-Client-Platform"), "macos")
        XCTAssertEqual(req.value(forHTTPHeaderField: "X-Client-Version"), APIRequest.clientVersion)
    }

    func testMakeRequestNilOrEmptyTokenHasNoAuthorization() throws {
        for token in [nil, ""] as [String?] {
            let req = try APIRequest.makeRequest(
                baseURL: "https://h.example", token: token, path: "/api/x")
            XCTAssertNil(req.value(forHTTPHeaderField: "Authorization"))
            XCTAssertEqual(req.httpMethod, "GET")
            XCTAssertNil(req.httpBody)
        }
    }

    func testMakeRequestPreservesCustomHeadersAndKeepsContractHeaders() throws {
        let req = try APIRequest.makeRequest(
            baseURL: "https://h.example", token: "tok", path: "/api/artifacts/1/html",
            headers: ["If-None-Match": "etag-1", "Accept": "application/json"])
        XCTAssertEqual(req.value(forHTTPHeaderField: "If-None-Match"), "etag-1")
        XCTAssertEqual(req.value(forHTTPHeaderField: "Accept"), "application/json")
        XCTAssertEqual(req.value(forHTTPHeaderField: "X-API-Version"), "1")
    }

    func testMakeRequestInvalidBaseURL() {
        XCTAssertThrowsError(try APIRequest.makeRequest(
            baseURL: "127.0.0.1:8080", token: "tok", path: "/api/x")) { error in
            let ns = error as NSError
            XCTAssertEqual(ns.domain, "APIClient")
            XCTAssertEqual(ns.code, -1000)
            XCTAssertEqual(ns.localizedDescription, "服务地址无效：127.0.0.1:8080")
        }
    }

    // MARK: apiErrorMessage

    func testAPIErrorMessageParsesErrMsgAndFallbacks() {
        let errMsg = Data(#"{"status":"error","errorCode":426,"errMsg":"客户端版本过旧，请刷新页面或更新客户端"}"#.utf8)
        XCTAssertEqual(APIRequest.apiErrorMessage(from: errMsg, status: 426), "客户端版本过旧，请刷新页面或更新客户端")

        let errMsgUnderscore = Data(#"{"err_msg":"underscore"}"#.utf8)
        XCTAssertEqual(APIRequest.apiErrorMessage(from: errMsgUnderscore, status: 500), "underscore")

        let legacyError = Data(#"{"error":"legacy"}"#.utf8)
        XCTAssertEqual(APIRequest.apiErrorMessage(from: legacyError, status: 400), "legacy")

        let priority = Data(#"{"errMsg":"first","err_msg":"second","error":"third"}"#.utf8)
        XCTAssertEqual(APIRequest.apiErrorMessage(from: priority, status: 400), "first")

        let emptyErrMsg = Data(#"{"errMsg":"","err_msg":"fallback"}"#.utf8)
        XCTAssertEqual(APIRequest.apiErrorMessage(from: emptyErrMsg, status: 400), "fallback")

        XCTAssertEqual(APIRequest.apiErrorMessage(from: Data("not-json".utf8), status: 500), "HTTP 500")
        XCTAssertEqual(APIRequest.apiErrorMessage(from: Data(), status: 404), "HTTP 404")
    }

    // MARK: Server version

    func testServerVersionAndIsServerOlder() {
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: [:])), 1)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": "abc"])), 1)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": "-1"])), 1)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": "0"])), 0)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": "1"])), 1)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": "2"])), 2)
        XCTAssertEqual(APIRequest.serverVersion(from: httpResponse(headers: ["X-API-Version": " 2 "])), 2)

        XCTAssertTrue(APIRequest.isServerOlder(httpResponse(headers: ["X-API-Version": "0"])))
        XCTAssertFalse(APIRequest.isServerOlder(httpResponse(headers: ["X-API-Version": "1"])))
        XCTAssertFalse(APIRequest.isServerOlder(httpResponse(headers: ["X-API-Version": "2"])))
        XCTAssertFalse(APIRequest.isServerOlder(httpResponse(headers: [:])))
    }

    // MARK: send

    func testSendSuccessAndMissingOrNewerServerVersion() async throws {
        let req = try APIRequest.makeRequest(baseURL: "https://h.example", token: "t", path: "/api/x")
        for headers in [["X-API-Version": "1"], [:], ["X-API-Version": "2"]] {
            StubProtocol.reset(status: 200, headers: headers, body: Data("ok".utf8))
            let (data, http) = try await APIRequest.send(req, session: makeSession())
            XCTAssertEqual(data, Data("ok".utf8))
            XCTAssertEqual(http.statusCode, 200)
        }
    }

    func testSendOldServerThrowsReadableError() async throws {
        StubProtocol.reset(status: 200, headers: ["X-API-Version": "0"], body: Data("should-not-return".utf8))
        let req = try APIRequest.makeRequest(baseURL: "https://h.example", token: "t", path: "/api/x")
        do {
            _ = try await APIRequest.send(req, session: makeSession())
            XCTFail("应抛服务端版本过旧错误")
        } catch {
            let ns = error as NSError
            XCTAssertEqual(ns.localizedDescription, APIRequest.staleServerMessage)
        }
    }

    func testSend426ThrowsReadableErrMsg() async throws {
        let errMsg = "客户端版本过旧，请刷新页面或更新客户端"
        StubProtocol.reset(
            status: 426, headers: ["X-API-Version": "1"],
            body: Data(#"{"status":"error","errorCode":426,"errMsg":"\#(errMsg)"}"#.utf8))
        let req = try APIRequest.makeRequest(baseURL: "https://h.example", token: "t", path: "/api/x")
        do {
            _ = try await APIRequest.send(req, session: makeSession())
            XCTFail("应抛 426 错误")
        } catch {
            let ns = error as NSError
            XCTAssertEqual(ns.code, 426)
            XCTAssertEqual(ns.localizedDescription, errMsg)
        }
    }

    func testSend426NonJSONFallsBackToHTTPStatus() async throws {
        StubProtocol.reset(status: 426, headers: ["X-API-Version": "1"], body: Data("bad-gateway".utf8))
        let req = try APIRequest.makeRequest(baseURL: "https://h.example", token: "t", path: "/api/x")
        do {
            _ = try await APIRequest.send(req, session: makeSession())
            XCTFail("应抛 426 错误")
        } catch {
            let ns = error as NSError
            XCTAssertEqual(ns.code, 426)
            XCTAssertEqual(ns.localizedDescription, "HTTP 426")
        }
    }

    func testSendPassesThroughOtherStatuses() async throws {
        for status in [401, 500] {
            StubProtocol.reset(
                status: status, headers: ["X-API-Version": "1"],
                body: Data(#"{"status":"error","errorCode":\#(status),"errMsg":"err"}"#.utf8))
            let req = try APIRequest.makeRequest(baseURL: "https://h.example", token: "t", path: "/api/x")
            let (data, http) = try await APIRequest.send(req, session: makeSession())
            XCTAssertEqual(http.statusCode, status)
            XCTAssertFalse(data.isEmpty)
        }
    }

    // MARK: Source guard

    private func repoRoot(file: StaticString = #filePath) throws -> URL {
        var dir = URL(fileURLWithPath: "\(file)").deletingLastPathComponent()
        for _ in 0..<12 {
            if FileManager.default.fileExists(atPath: dir.appendingPathComponent("client/xHelper/Package.swift").path) {
                return dir
            }
            dir = dir.deletingLastPathComponent()
        }
        throw NSError(domain: "APIRequestTests", code: 1,
                      userInfo: [NSLocalizedDescriptionKey: "找不到仓库根（从 \(file) 向上 12 层）"])
    }

    private func count(_ needle: String, in text: String) -> Int {
        text.components(separatedBy: needle).count - 1
    }

    func testSourceGuardAllBackendRequestsGoThroughAPIRequest() throws {
        let services = try repoRoot().appendingPathComponent("client/xHelper/xHelper/Shared/Services")
        func source(_ name: String) throws -> String {
            try String(contentsOf: services.appendingPathComponent(name), encoding: .utf8)
        }
        let apiClient = try source("APIClient.swift")
        let deviceManager = try source("DeviceManager.swift")
        let sseClient = try source("SSEClient.swift")

        let files: [(String, String)] = [
            ("APIClient.swift", apiClient),
            ("DeviceManager.swift", deviceManager),
            ("SSEClient.swift", sseClient),
        ]
        for (name, text) in files {
            XCTAssertFalse(text.contains("URLRequest("), "\(name) 不应直接构造 URLRequest，必须走 APIRequest.makeRequest")
            XCTAssertFalse(text.contains("URLRequest(url:"), "\(name) 不应直接构造 URLRequest")
            XCTAssertFalse(text.contains("URLSession.shared.data"), "\(name) 不应直接 URLSession.shared.data，必须走 APIRequest.send/delegate")
        }
        XCTAssertFalse(deviceManager.contains("parseAuthError"), "DeviceManager 旧 parseAuthError 应已移除")
        XCTAssertFalse(sseClient.contains("err_msg"), "SSEClient 旧 err_msg 键解析应已移除")

        XCTAssertEqual(count("APIRequest.makeRequest(", in: apiClient), 15, "APIClient 请求构造点数")
        XCTAssertEqual(count("APIRequest.makeRequest(", in: deviceManager), 4, "DeviceManager 请求构造点数")
        XCTAssertEqual(count("APIRequest.makeRequest(", in: sseClient), 2, "SSEClient 请求构造点数")
        XCTAssertEqual(count("APIRequest.send(", in: apiClient), 7, "APIClient 响应收口点数")
        XCTAssertEqual(count("APIRequest.send(", in: deviceManager), 4, "DeviceManager 响应收口点数")
    }
}

// S-09：multipart 上传请求构造走统一 APIRequest（契约版本/平台/版本头 + boundary + 文件名/字节）
final class APIRequestMultipartTests: XCTestCase {
    func testMultipartRequestHeadersAndBody() throws {
        let data = Data([0x3C, 0x70, 0x3E, 0xE4, 0xB8, 0xAD, 0x3C, 0x2F, 0x70, 0x3E])
        let req = try APIRequest.makeMultipartFileRequest(
            baseURL: "https://helper.example", token: "tok-1",
            path: "/api/artifacts/import", fileName: "../../目录/页面 \"x\".html", fileData: data)
        XCTAssertEqual(req.httpMethod, "POST")
        XCTAssertEqual(req.url?.absoluteString, "https://helper.example/api/artifacts/import")
        XCTAssertEqual(req.value(forHTTPHeaderField: "Authorization"), "Bearer tok-1")
        XCTAssertEqual(req.value(forHTTPHeaderField: APIRequest.headerAPIVersion), String(APIRequest.apiVersion))
        XCTAssertEqual(req.value(forHTTPHeaderField: APIRequest.headerClientPlatform), APIRequest.platform)
        XCTAssertEqual(req.value(forHTTPHeaderField: APIRequest.headerClientVersion), APIRequest.clientVersion)
        let ct = try XCTUnwrap(req.value(forHTTPHeaderField: "Content-Type"))
        XCTAssertTrue(ct.hasPrefix("multipart/form-data; boundary="))
        let boundary = String(ct.dropFirst("multipart/form-data; boundary=".count))
        let body = try XCTUnwrap(req.httpBody)
        let text = String(decoding: body, as: UTF8.self)
        XCTAssertTrue(text.contains("--\(boundary)\r\n"))
        XCTAssertTrue(text.contains("name=\"file\""))
        // 文件名只取 basename，引号/换行被替换（不注入头）
        XCTAssertTrue(text.contains("filename=\"页面 _x_.html\""))
        XCTAssertFalse(text.contains("../../"))
        XCTAssertTrue(text.contains("\r\n\r\n"))
        XCTAssertTrue(text.hasSuffix("\r\n--\(boundary)--\r\n"))
        // 字节原样（含 UTF-8 中文）
        let range = try XCTUnwrap(body.range(of: data))
        XCTAssertFalse(range.isEmpty)
    }

    func testMultipartBodyDeterministicWithBoundary() {
        let built = APIRequest.multipartBody(fieldName: "file", fileName: "a.md", fileData: Data("hi".utf8), boundary: "B")
        let expected = "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.md\"\r\nContent-Type: application/octet-stream\r\n\r\nhi\r\n--B--\r\n"
        XCTAssertEqual(built.body, Data(expected.utf8))
        XCTAssertEqual(built.contentType, "multipart/form-data; boundary=B")
    }
}
