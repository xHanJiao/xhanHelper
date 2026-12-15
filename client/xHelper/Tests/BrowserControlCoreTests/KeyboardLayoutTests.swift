import XCTest
@testable import BrowserControlCore

final class KeyboardLayoutTests: XCTestCase {
    func testNamedKeys() {
        XCTAssertEqual(USKeyboardLayout.parse("Enter")?.definition,
                       BrowserKeyDefinition(key: "Enter", code: "Enter", keyCode: 13, text: "\r"))
        XCTAssertEqual(USKeyboardLayout.parse("Tab")?.definition.code, "Tab")
        XCTAssertEqual(USKeyboardLayout.parse("Escape")?.definition.keyCode, 27)
        XCTAssertEqual(USKeyboardLayout.parse("ArrowDown")?.definition.keyCode, 40)
        XCTAssertEqual(USKeyboardLayout.parse("Backspace")?.definition.keyCode, 8)
        XCTAssertEqual(USKeyboardLayout.parse("Delete")?.definition.keyCode, 46)
        XCTAssertEqual(USKeyboardLayout.parse("F5")?.definition.code, "F5")
        XCTAssertEqual(USKeyboardLayout.parse("space")?.definition.text, " ")
    }

    func testCharacters() {
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "a"),
                       BrowserKeyDefinition(key: "a", code: "KeyA", keyCode: 65, text: "a"))
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "A")?.text, "A")
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "A")?.code, "KeyA")
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "7")?.code, "Digit7")
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "7")?.keyCode, 55)
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "!")?.code, "Digit1")
        XCTAssertEqual(USKeyboardLayout.definition(forCharacter: "/")?.code, "Slash")
        // 非 ASCII / emoji 不走键位表，由 Input.insertText 处理
        XCTAssertNil(USKeyboardLayout.definition(forCharacter: "中"))
        XCTAssertNil(USKeyboardLayout.definition(forCharacter: "😀"))
    }

    func testCombosAndModifierMasks() {
        let metaA = USKeyboardLayout.parse("Meta+A")
        XCTAssertEqual(metaA?.definition.key, "A")
        XCTAssertEqual(metaA?.modifiersMask, USKeyboardLayout.ModifierBit.meta)
        XCTAssertEqual(metaA?.modifierKeys.map(\.key), ["Meta"])

        let shiftTab = USKeyboardLayout.parse("Shift+Tab")
        XCTAssertEqual(shiftTab?.definition.key, "Tab")
        XCTAssertEqual(shiftTab?.modifiersMask, USKeyboardLayout.ModifierBit.shift)

        let ctrlShiftEnter = USKeyboardLayout.parse("Control+Shift+Enter")
        XCTAssertEqual(ctrlShiftEnter?.modifiersMask,
                       USKeyboardLayout.ModifierBit.control | USKeyboardLayout.ModifierBit.shift)
        XCTAssertEqual(ctrlShiftEnter?.modifierKeys.map(\.key), ["Control", "Shift"])
    }

    func testInvalidKeys() {
        XCTAssertNil(USKeyboardLayout.parse(""))
        XCTAssertNil(USKeyboardLayout.parse("NotAKey"))
        XCTAssertNil(USKeyboardLayout.parse("Meta+"))
        XCTAssertNil(USKeyboardLayout.parse("Shift+NotAKey"))
    }

    func testPlusIsSingleCharacter() {
        let plus = USKeyboardLayout.parse("+")
        XCTAssertEqual(plus?.definition.key, "+")
        XCTAssertEqual(plus?.modifiersMask, 0)
    }
}
