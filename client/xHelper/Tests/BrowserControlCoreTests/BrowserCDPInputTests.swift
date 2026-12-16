import XCTest
@testable import BrowserControlCore

final class BrowserCDPInputTests: XCTestCase {
    private final class Recorder {
        var calls: [(method: String, params: [String: Any])] = []
        var sleeps: [Int] = []
        var error: Error?
        var nextErrorOnCall: Int?
        var offsets: [Double] = []
        var offsetIndex = 0

        func makeInput() -> BrowserCDPInput {
            BrowserCDPInput(call: { [weak self] method, params in
                guard let self else { return [:] }
                self.calls.append((method, params))
                if let error = self.error, self.nextErrorOnCall == nil || self.calls.count == self.nextErrorOnCall {
                    throw error
                }
                return [:]
            }, sleep: { [weak self] ms in
                self?.sleeps.append(ms)
            }, randomInt: { range in
                // 固定取区间上界，单测可控
                return range.upperBound
            }, randomOffset: { [weak self] in
                guard let self, self.offsetIndex < self.offsets.count else { return 0 }
                let value = self.offsets[self.offsetIndex]
                self.offsetIndex += 1
                return value
            })
        }
    }

    func testClickSequenceAndDelay() async throws {
        let recorder = Recorder()
        let input = recorder.makeInput()
        try await input.click(x: 120, y: 210)
        XCTAssertEqual(recorder.calls.map(\.method), [
            "Input.dispatchMouseEvent", "Input.dispatchMouseEvent", "Input.dispatchMouseEvent",
        ])
        XCTAssertEqual(recorder.calls[0].params["type"] as? String, "mouseMoved")
        XCTAssertEqual(recorder.calls[1].params["type"] as? String, "mousePressed")
        XCTAssertEqual(recorder.calls[1].params["button"] as? String, "left")
        XCTAssertEqual(recorder.calls[1].params["buttons"] as? Int, 1)
        XCTAssertEqual(recorder.calls[1].params["clickCount"] as? Int, 1)
        XCTAssertEqual(recorder.calls[2].params["type"] as? String, "mouseReleased")
        XCTAssertEqual(recorder.calls[2].params["buttons"] as? Int, 0)
        XCTAssertEqual(recorder.sleeps, [150])
    }

    func testTypeUsesKeyEventsForASCIIAndInsertTextForUnicode() async throws {
        let recorder = Recorder()
        let input = recorder.makeInput()
        try await input.type("a中!")
        XCTAssertEqual(recorder.calls.map(\.method), [
            "Input.dispatchKeyEvent", "Input.dispatchKeyEvent",
            "Input.insertText",
            "Input.dispatchKeyEvent", "Input.dispatchKeyEvent",
        ])
        // a：keyDown 带 text，随后 keyUp
        XCTAssertEqual(recorder.calls[0].params["type"] as? String, "keyDown")
        XCTAssertEqual(recorder.calls[0].params["key"] as? String, "a")
        XCTAssertEqual(recorder.calls[0].params["text"] as? String, "a")
        XCTAssertEqual(recorder.calls[1].params["type"] as? String, "keyUp")
        // 中文：insertText
        XCTAssertEqual(recorder.calls[2].params["text"] as? String, "中")
        // !：shifted char 键位 code Digit1
        XCTAssertEqual(recorder.calls[3].params["code"] as? String, "Digit1")
        XCTAssertEqual(recorder.calls[3].params["key"] as? String, "!")
        XCTAssertEqual(recorder.sleeps, [200, 200, 200])
    }

    func testPressEnterAndComboModifierMasks() async throws {
        let recorder = Recorder()
        let input = recorder.makeInput()
        try await input.press("Enter")
        XCTAssertEqual(recorder.calls.count, 2)
        XCTAssertEqual(recorder.calls[0].params["type"] as? String, "keyDown")
        XCTAssertEqual(recorder.calls[0].params["text"] as? String, "\r")
        XCTAssertEqual(recorder.calls[0].params["windowsVirtualKeyCode"] as? Int, 13)
        XCTAssertEqual(recorder.calls[1].params["type"] as? String, "keyUp")

        recorder.calls.removeAll()
        try await input.press("Meta+A")
        XCTAssertEqual(recorder.calls.count, 4)
        XCTAssertEqual(recorder.calls[0].params["key"] as? String, "Meta")
        XCTAssertEqual(recorder.calls[0].params["modifiers"] as? Int, 4)
        XCTAssertEqual(recorder.calls[1].params["key"] as? String, "A")
        XCTAssertEqual(recorder.calls[1].params["modifiers"] as? Int, 4)
        XCTAssertNil(recorder.calls[1].params["text"], "带 Meta 的组合键不应插入文本")
        XCTAssertEqual(recorder.calls[2].params["type"] as? String, "keyUp")
        XCTAssertEqual(recorder.calls[3].params["key"] as? String, "Meta")
        XCTAssertEqual(recorder.calls[3].params["modifiers"] as? Int, 0)
    }

    func testPressUnknownKeyThrows() async {
        let input = Recorder().makeInput()
        do {
            try await input.press("NotAKey")
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError, .unsupportedKey("NotAKey"))
        }
    }

    func testInsertTextDeleteScrollAndErrorPropagation() async throws {
        let recorder = Recorder()
        let input = recorder.makeInput()
        try await input.insertText("中文")
        XCTAssertEqual(recorder.calls[0].method, "Input.insertText")
        XCTAssertEqual(recorder.calls[0].params["text"] as? String, "中文")

        try await input.deleteSelection()
        XCTAssertEqual(recorder.calls[1].params["key"] as? String, "Delete")
        XCTAssertEqual(recorder.calls[2].params["type"] as? String, "keyUp")

        recorder.calls.removeAll()
        try await input.scroll(x: 500, y: 400, deltaX: 10, deltaY: 300)
        XCTAssertEqual(recorder.calls.count, 1)
        XCTAssertEqual(recorder.calls[0].params["type"] as? String, "mouseWheel")
        XCTAssertEqual(recorder.calls[0].params["deltaX"] as? Double, 10)
        XCTAssertEqual(recorder.calls[0].params["deltaY"] as? Double, 300)

        recorder.calls.removeAll()
        recorder.nextErrorOnCall = 2
        recorder.error = BrowserControlError.cdpError("Input failed")
        do {
            try await input.click(x: 1, y: 2)
            XCTFail("should throw")
        } catch {
            XCTAssertEqual(error as? BrowserControlError, .cdpError("Input failed"))
        }
        XCTAssertEqual(recorder.calls.count, 2)
    }

    func testInjectedRandomOffset() {
        let recorder = Recorder()
        recorder.offsets = [0.2, -0.2]
        let input = recorder.makeInput()
        XCTAssertEqual(input.randomOffset(), 0.2)
        XCTAssertEqual(input.randomOffset(), -0.2)
    }
}
