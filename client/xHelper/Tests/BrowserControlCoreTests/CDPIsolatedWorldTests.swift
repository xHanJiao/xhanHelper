import XCTest
@testable import BrowserControlCore

private final class MockCDPTransport: BrowserCDPTransport {
    enum HandlerError: Error { case missing }

    var calls: [(method: String, params: [String: Any])] = []
    var handler: ((String, [String: Any]) async throws -> [String: Any])?

    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any] {
        calls.append((method, params))
        guard let handler else { throw HandlerError.missing }
        return try await handler(method, params)
    }

    func count(_ method: String) -> Int {
        calls.filter { $0.method == method }.count
    }
}

final class CDPIsolatedWorldTests: XCTestCase {
    private func frameTreeResult() -> [String: Any] {
        ["frameTree": ["frame": ["id": "FRAME-1"]]]
    }

    private func makeWorld(_ transport: MockCDPTransport) -> CDPIsolatedWorld {
        CDPIsolatedWorld(transport: transport)
    }

    func testCachesFrameAndContextAcrossEvaluations() async throws {
        let transport = MockCDPTransport()
        transport.handler = { method, _ in
            switch method {
            case "Page.getFrameTree": return ["frameTree": ["frame": ["id": "FRAME-1"]]]
            case "Page.createIsolatedWorld": return ["executionContextId": 99]
            case "Runtime.evaluate": return ["result": ["type": "string", "value": "ok"]]
            default: return [:]
            }
        }
        let world = makeWorld(transport)
        let first = try await world.evaluate("document.title")
        let second = try await world.evaluate("document.body.innerText")
        XCTAssertEqual(first as? String, "ok")
        XCTAssertEqual(second as? String, "ok")
        XCTAssertEqual(transport.count("Page.getFrameTree"), 1)
        XCTAssertEqual(transport.count("Page.createIsolatedWorld"), 1)
        XCTAssertEqual(transport.count("Runtime.evaluate"), 2)

        let createCall = try XCTUnwrap(transport.calls.first { $0.method == "Page.createIsolatedWorld" })
        XCTAssertEqual(createCall.params as NSDictionary,
                       ["frameId": "FRAME-1", "worldName": "xhan-agent", "grantUniveralAccess": true] as NSDictionary)
        let evalCalls = transport.calls.filter { $0.method == "Runtime.evaluate" }
        XCTAssertEqual(evalCalls[0].params["contextId"] as? Int, 99)
        XCTAssertEqual(evalCalls[0].params["returnByValue"] as? Bool, true)
        XCTAssertEqual(evalCalls[0].params["awaitPromise"] as? Bool, true)
        XCTAssertEqual(evalCalls[0].params["expression"] as? String, "document.title")
    }

    func testInvalidateRecreatesContextOnly() async throws {
        let transport = MockCDPTransport()
        transport.handler = { method, _ in
            switch method {
            case "Page.getFrameTree": return ["frameTree": ["frame": ["id": "FRAME-1"]]]
            case "Page.createIsolatedWorld": return ["executionContextId": 5]
            case "Runtime.evaluate": return ["result": ["type": "number", "value": 1]]
            default: return [:]
            }
        }
        let world = makeWorld(transport)
        _ = try await world.evaluate("1")
        world.invalidate()
        _ = try await world.evaluate("1")
        XCTAssertEqual(transport.count("Page.getFrameTree"), 1)
        XCTAssertEqual(transport.count("Page.createIsolatedWorld"), 2)
    }

    func testContextLostRecreatesFrameAndContextAndRetriesOnce() async throws {
        let transport = MockCDPTransport()
        var creates = 0
        var evals = 0
        transport.handler = { method, _ in
            switch method {
            case "Page.getFrameTree":
                return ["frameTree": ["frame": ["id": creates == 0 ? "FRAME-1" : "FRAME-2"]]]
            case "Page.createIsolatedWorld":
                creates += 1
                return ["executionContextId": 10 + creates]
            case "Runtime.evaluate":
                evals += 1
                if evals == 1 {
                    throw BrowserControlError.cdpError("Cannot find context with specified id")
                }
                return ["result": ["type": "string", "value": "recovered"]]
            default: return [:]
            }
        }
        let world = makeWorld(transport)
        let value = try await world.evaluate("document.title")
        XCTAssertEqual(value as? String, "recovered")
        XCTAssertEqual(transport.count("Page.getFrameTree"), 2)
        XCTAssertEqual(transport.count("Page.createIsolatedWorld"), 2)
        XCTAssertEqual(transport.count("Runtime.evaluate"), 2)
        let evalsParams = transport.calls.filter { $0.method == "Runtime.evaluate" }.dropFirst()
        XCTAssertEqual(evalsParams.first?.params["contextId"] as? Int, 12)
    }

    func testContextLostRetriesOnlyOnce() async throws {
        let transport = MockCDPTransport()
        transport.handler = { method, _ in
            switch method {
            case "Page.getFrameTree": return ["frameTree": ["frame": ["id": "F"]]]
            case "Page.createIsolatedWorld": return ["executionContextId": 1]
            case "Runtime.evaluate":
                throw BrowserControlError.cdpError("Cannot find context with specified id")
            default: return [:]
            }
        }
        let world = makeWorld(transport)
        do {
            _ = try await world.evaluate("1")
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError,
                           .cdpError("Cannot find context with specified id"))
        }
        XCTAssertEqual(transport.count("Runtime.evaluate"), 2)
    }

    func testNonContextErrorIsNotRetriedAndExceptionPropagates() async throws {
        let transport = MockCDPTransport()
        transport.handler = { method, _ in
            switch method {
            case "Page.getFrameTree": return ["frameTree": ["frame": ["id": "F"]]]
            case "Page.createIsolatedWorld": return ["executionContextId": 1]
            case "Runtime.evaluate":
                throw BrowserControlError.exception("ReferenceError: x")
            default: return [:]
            }
        }
        let world = makeWorld(transport)
        do {
            _ = try await world.evaluate("x")
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError, .exception("ReferenceError: x"))
        }
        XCTAssertEqual(transport.count("Runtime.evaluate"), 1)
    }

    func testMissingFrameOrContextThrowsInvalidResult() async throws {
        let transport = MockCDPTransport()
        transport.handler = { method, _ in
            if method == "Page.getFrameTree" { return ["frameTree": [String: Any]()] }
            return [:]
        }
        let world = makeWorld(transport)
        do {
            _ = try await world.evaluate("1")
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError,
                           .invalidResult("Page.getFrameTree 缺少根 frame id"))
        }

        let transport2 = MockCDPTransport()
        transport2.handler = { method, _ in
            if method == "Page.getFrameTree" { return ["frameTree": ["frame": ["id": "F"]]] }
            if method == "Page.createIsolatedWorld" { return [:] }
            return [:]
        }
        let world2 = CDPIsolatedWorld(transport: transport2)
        do {
            _ = try await world2.evaluate("1")
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError,
                           .invalidResult("Page.createIsolatedWorld 缺少 executionContextId"))
        }
    }
}
