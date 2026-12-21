import XCTest
@testable import ChatWireCore

/// 服务端 2xx 正常关闭但没派发终帧时，SSEClient 必须回调 onComplete；
/// 有 done/error 的流不能再触发（否则正常回复会被当成断线重载）。
final class SSEClientCompletionTests: XCTestCase {

    private final class StubProtocol: URLProtocol {
        static var status = 200
        static var body = Data()
        static var contentType = "text/event-stream"
        static var extraHeaders: [String: String] = [:]
        static var lastRequest: URLRequest?

        override class func canInit(with request: URLRequest) -> Bool { true }
        override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

        override func startLoading() {
            Self.lastRequest = request
            var headers = ["Content-Type": Self.contentType]
            for (k, v) in Self.extraHeaders { headers[k] = v }
            let resp = HTTPURLResponse(
                url: request.url!, statusCode: Self.status, httpVersion: "HTTP/1.1",
                headerFields: headers)!
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            if !Self.body.isEmpty {
                client?.urlProtocol(self, didLoad: Self.body)
            }
            client?.urlProtocolDidFinishLoading(self)
        }

        override func stopLoading() {}

        static func reset() {
            status = 200
            body = Data()
            contentType = "text/event-stream"
            extraHeaders = [:]
            lastRequest = nil
        }
    }

    override func setUp() {
        super.setUp()
        StubProtocol.reset()
    }

    private func makeClient() -> SSEClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        return SSEClient(configuration: config)
    }

    private func stream(_ text: String) -> Data { Data(text.utf8) }

    func testCleanCloseWithoutTerminalCallsOnComplete() {
        StubProtocol.status = 200
        StubProtocol.body = stream("event: meta\ndata: {\"turn_id\":\"t1\"}\n\n")
        let client = makeClient()
        let done = expectation(description: "onComplete")
        var events: [String] = []
        var errors: [Error] = []
        client.onEvent = { events.append($0.type.rawValue) }
        client.onError = { errors.append($0) }
        client.onComplete = { done.fulfill() }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [done], timeout: 3)
        XCTAssertEqual(events, [StreamEventType.meta.rawValue])
        XCTAssertTrue(errors.isEmpty)
    }

    func testTerminalEventSuppressesOnComplete() {
        StubProtocol.status = 200
        StubProtocol.body = stream("event: done\ndata: {}\n\n")
        let client = makeClient()
        let done = expectation(description: "no onComplete")
        done.isInverted = true
        client.onComplete = { done.fulfill() }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [done], timeout: 1)
    }

    func testNon2xxCallsOnErrorWithServerErrMsg() {
        StubProtocol.status = 500
        StubProtocol.body = Data(#"{"errMsg":"boom"}"#.utf8)
        let client = makeClient()
        let failed = expectation(description: "onError")
        var completed = false
        var caught: Error?
        client.onError = { caught = $0; failed.fulfill() }
        client.onComplete = { completed = true }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [failed], timeout: 3)
        XCTAssertFalse(completed)
        XCTAssertEqual(caught?.localizedDescription, "boom")
    }

    func test426CallsOnErrorWithReadableErrMsg() {
        let errMsg = "客户端版本过旧，请刷新页面或更新客户端"
        StubProtocol.status = 426
        StubProtocol.extraHeaders = ["X-API-Version": "1"]
        StubProtocol.body = Data(#"{"status":"error","errorCode":426,"errMsg":"\#(errMsg)"}"#.utf8)
        let client = makeClient()
        let failed = expectation(description: "onError")
        var completed = false
        var events: [String] = []
        var caught: Error?
        client.onEvent = { events.append($0.type.rawValue) }
        client.onError = { caught = $0; failed.fulfill() }
        client.onComplete = { completed = true }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [failed], timeout: 3)
        XCTAssertFalse(completed)
        XCTAssertTrue(events.isEmpty)
        XCTAssertEqual(caught?.localizedDescription, errMsg)
    }

    func testServerOlderThanClientErrorsAndDropsStream() {
        StubProtocol.status = 200
        StubProtocol.extraHeaders = ["X-API-Version": "0"]
        StubProtocol.body = stream("event: meta\ndata: {\"turn_id\":\"t1\"}\n\n")
        let client = makeClient()
        let failed = expectation(description: "onError")
        var events: [String] = []
        var completed = false
        var caught: Error?
        client.onEvent = { events.append($0.type.rawValue) }
        client.onError = { caught = $0; failed.fulfill() }
        client.onComplete = { completed = true }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [failed], timeout: 3)
        XCTAssertFalse(completed)
        XCTAssertTrue(events.isEmpty)
        XCTAssertEqual(caught?.localizedDescription, APIRequest.staleServerMessage)
    }

    func testConnectAndResumeRequestsCarryCommonHeaders() {
        // connect
        StubProtocol.status = 200
        StubProtocol.body = Data()
        let client = makeClient()
        let connected = expectation(description: "connect complete")
        client.onComplete = { connected.fulfill() }
        client.connect(baseURL: "http://stub.local", token: "tok", message: "hi", conversationId: "conv-1", deepMode: false)
        wait(for: [connected], timeout: 3)

        let connectReq = StubProtocol.lastRequest
        XCTAssertEqual(connectReq?.url?.path, "/api/chat")
        XCTAssertEqual(connectReq?.httpMethod, "POST")
        XCTAssertEqual(connectReq?.value(forHTTPHeaderField: "Authorization"), "Bearer tok")
        XCTAssertEqual(connectReq?.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertEqual(connectReq?.value(forHTTPHeaderField: "X-API-Version"), "1")
        XCTAssertEqual(connectReq?.value(forHTTPHeaderField: "X-Client-Platform"), "macos")
        XCTAssertEqual(connectReq?.value(forHTTPHeaderField: "X-Client-Version"), APIRequest.clientVersion)

        // resume
        StubProtocol.lastRequest = nil
        let resumed = expectation(description: "resume complete")
        client.onComplete = { resumed.fulfill() }
        client.resume(baseURL: "http://stub.local", token: "tok", conversationId: "conv-1", turn: "turn-1", from: 5)
        wait(for: [resumed], timeout: 3)

        let resumeReq = StubProtocol.lastRequest
        XCTAssertEqual(resumeReq?.url?.path, "/api/chat/stream")
        XCTAssertEqual(resumeReq?.httpMethod, "GET")
        XCTAssertEqual(resumeReq?.value(forHTTPHeaderField: "Authorization"), "Bearer tok")
        XCTAssertEqual(resumeReq?.value(forHTTPHeaderField: "Accept"), "text/event-stream")
        XCTAssertEqual(resumeReq?.value(forHTTPHeaderField: "X-API-Version"), "1")
        XCTAssertEqual(resumeReq?.value(forHTTPHeaderField: "X-Client-Platform"), "macos")
        XCTAssertEqual(resumeReq?.value(forHTTPHeaderField: "X-Client-Version"), APIRequest.clientVersion)
        let query = URLComponents(url: resumeReq!.url!, resolvingAgainstBaseURL: false)?.queryItems ?? []
        XCTAssertEqual(query.first(where: { $0.name == "conversation_id" })?.value, "conv-1")
        XCTAssertEqual(query.first(where: { $0.name == "turn" })?.value, "turn-1")
        XCTAssertEqual(query.first(where: { $0.name == "from" })?.value, "5")
    }
}
