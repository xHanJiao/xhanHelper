import XCTest
@testable import BrowserControlCore

final class CDPProtocolTests: XCTestCase {
    private func assertEqualDict(_ actual: [String: Any], _ expected: [String: Any],
                                 file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertEqual(actual as NSDictionary, expected as NSDictionary, file: file, line: line)
    }

    func testRuntimeEvaluateParams() {
        assertEqualDict(CDPParams.runtimeEvaluate(expression: "1+1"),
                        ["expression": "1+1", "returnByValue": true, "awaitPromise": true])
        assertEqualDict(CDPParams.runtimeEvaluate(expression: "document.title", contextId: 7),
                        ["expression": "document.title", "returnByValue": true,
                         "awaitPromise": true, "contextId": 7])
    }

    func testIsolatedWorldParamsUseCDPTypo() {
        assertEqualDict(CDPParams.createIsolatedWorld(frameId: "F1", worldName: "xhan-agent"),
                        ["frameId": "F1", "worldName": "xhan-agent", "grantUniveralAccess": true])
    }

    func testInputParams() {
        assertEqualDict(CDPParams.mouseEvent(type: "mousePressed", x: 10, y: 20,
                                             button: "left", buttons: 1, clickCount: 1),
                        ["type": "mousePressed", "x": 10.0, "y": 20.0, "button": "left",
                         "buttons": 1, "clickCount": 1])
        assertEqualDict(CDPParams.keyEvent(type: "keyDown", key: "Enter", code: "Enter",
                                           windowsVirtualKeyCode: 13, modifiers: 4,
                                           text: "\r", unmodifiedText: "\r"),
                        ["type": "keyDown", "key": "Enter", "code": "Enter",
                         "windowsVirtualKeyCode": 13, "modifiers": 4, "text": "\r",
                         "unmodifiedText": "\r"])
        assertEqualDict(CDPParams.insertText("中文"), ["text": "中文"])
        assertEqualDict(CDPParams.setFocusEmulationEnabled(true), ["enabled": true])
    }

    func testEnvelopeRejectsErrorAndMalformedJSON() {
        XCTAssertThrowsError(try CDPResponseParser.parseEnvelope(resultJSON: nil, error: "boom")) { error in
            XCTAssertEqual(error as? BrowserControlError, .cdpError("boom"))
        }
        XCTAssertThrowsError(try CDPResponseParser.parseEnvelope(resultJSON: "", error: nil))
        XCTAssertThrowsError(try CDPResponseParser.parseEnvelope(resultJSON: "not-json", error: nil))
        XCTAssertThrowsError(try CDPResponseParser.parseEnvelope(resultJSON: "[]", error: nil))
        XCTAssertEqual(try? CDPResponseParser.parseEnvelope(resultJSON: #"{"result":{}}"#, error: nil).count, 1)
    }

    func testEvaluateResultValuesAndUnserializable() throws {
        let number = try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "number", "value": 42]])
        XCTAssertEqual(number as? Int, 42)
        XCTAssertEqual(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "string", "value": "ok"]]) as? String, "ok")
        XCTAssertEqual(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "boolean", "value": true]]) as? Bool, true)
        XCTAssertTrue(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "undefined"]]) is NSNull)
        XCTAssertTrue(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "object", "subtype": "null"]]) is NSNull)

        let nan = try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "number", "unserializableValue": "NaN"]]) as? Double
        XCTAssertTrue(nan?.isNaN == true)
        XCTAssertEqual(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "number", "unserializableValue": "Infinity"]]) as? Double, .infinity)
        XCTAssertEqual(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "number", "unserializableValue": "-Infinity"]]) as? Double, -.infinity)
        let negZero = try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "number", "unserializableValue": "-0"]]) as? Double
        XCTAssertEqual(negZero, 0)
        XCTAssertEqual(negZero?.sign, .minus)
    }

    func testEvaluateExceptionIsReadable() {
        let exception: [String: Any] = [
            "exceptionDetails": [
                "text": "Uncaught",
                "lineNumber": 3,
                "columnNumber": 12,
                "exception": ["description": "SyntaxError: Unexpected token"],
            ],
        ]
        XCTAssertThrowsError(try CDPResponseParser.parseEvaluateResult(exception)) { error in
            guard case .exception(let message) = error as? BrowserControlError else {
                return XCTFail("expected exception, got \(error)")
            }
            XCTAssertTrue(message.contains("SyntaxError: Unexpected token"), message)
            XCTAssertTrue(message.contains("line 3:12"), message)
        }
    }

    func testEvaluateResultMissingValueThrows() {
        XCTAssertThrowsError(try CDPResponseParser.parseEvaluateResult([String: Any]())) { error in
            XCTAssertEqual(error as? BrowserControlError, .invalidResult("Runtime.evaluate 缺少 result 字段"))
        }
        XCTAssertThrowsError(try CDPResponseParser.parseEvaluateResult(
            ["result": ["type": "object"]])) { error in
            guard case .invalidResult = error as? BrowserControlError else {
                return XCTFail("expected invalidResult, got \(error)")
            }
        }
    }
}
