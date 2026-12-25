import XCTest
#if os(macOS)
@testable import MCPCore

final class JSONRPCTests: XCTestCase {
    func testRequestAndNotificationDataAndParseLine() throws {
        let req = try JSONRPC.requestData(id: 7, method: "tools/list", params: ["x": 1])
        XCTAssertTrue(req.last == 0x0A)
        let parsed = JSONRPCResponse.parse(req.dropLast())
        XCTAssertEqual(parsed?.id, 7)
        let note = try JSONRPC.notificationData(method: "notifications/initialized")
        XCTAssertNil(JSONRPCResponse.parse(note.dropLast()))
        XCTAssertNil(JSONRPCResponse.parse(Data("not-json".utf8)))
        let notif = try XCTUnwrap(JSONSerialization.jsonObject(with: note.dropLast()) as? [String: Any])
        XCTAssertNil(JSONRPCResponse.parse(object: notif), "通知（无 id/result/error）返回 nil")
        let bad = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(#"{"id":1,"error":{"code":-32601,"message":"no"}}"#.utf8)) as? [String: Any])
        let errResp = try XCTUnwrap(JSONRPCResponse.parse(object: bad))
        XCTAssertTrue(errResp.isError)
        XCTAssertEqual(errResp.errorMessage, "no")
        XCTAssertEqual(errResp.errorCode, -32601)
        let err = MCPError(message: "boom", kind: .timeout)
        XCTAssertEqual(err.errorDescription, "boom")
        XCTAssertEqual(err.kind, .timeout)
    }

    func testLogSinkInjectionAndNoSinkInfoNoop() {
        MCPLog.setSink(nil)
        MCPLog.info("no-sink-info-noop")
        var captured: [(String, Bool)] = []
        MCPLog.setSink { msg, isError in captured.append((msg, isError)) }
        MCPLog.info("info-msg")
        MCPLog.error("err-msg")
        MCPLog.setSink(nil)
        XCTAssertEqual(captured.map(\.0), ["info-msg", "err-msg"])
        XCTAssertEqual(captured.map(\.1), [false, true])
    }
}
#endif
