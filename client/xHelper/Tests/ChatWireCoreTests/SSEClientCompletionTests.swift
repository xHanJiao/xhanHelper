import XCTest
@testable import ChatWireCore

/// 服务端 2xx 正常关闭但没派发终帧时，SSEClient 必须回调 onComplete；
/// 有 done/error 的流不能再触发（否则正常回复会被当成断线重载）。
final class SSEClientCompletionTests: XCTestCase {

    private final class StubProtocol: URLProtocol {
        static var status = 200
        static var body = Data()
        static var contentType = "text/event-stream"

        override class func canInit(with request: URLRequest) -> Bool { true }
        override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

        override func startLoading() {
            let resp = HTTPURLResponse(
                url: request.url!, statusCode: Self.status, httpVersion: "HTTP/1.1",
                headerFields: ["Content-Type": Self.contentType])!
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            if !Self.body.isEmpty {
                client?.urlProtocol(self, didLoad: Self.body)
            }
            client?.urlProtocolDidFinishLoading(self)
        }

        override func stopLoading() {}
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

    func testNon2xxCallsOnErrorNotOnComplete() {
        StubProtocol.status = 500
        StubProtocol.body = Data(#"{"err_msg":"boom"}"#.utf8)
        let client = makeClient()
        let failed = expectation(description: "onError")
        var completed = false
        client.onError = { _ in failed.fulfill() }
        client.onComplete = { completed = true }

        client.connect(baseURL: "http://stub.local", token: "t", message: "hi", conversationId: nil, deepMode: false)
        wait(for: [failed], timeout: 3)
        XCTAssertFalse(completed)
    }
}
