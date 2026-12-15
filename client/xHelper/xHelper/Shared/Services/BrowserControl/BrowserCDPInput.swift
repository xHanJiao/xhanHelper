import Foundation

/// CDP `Input.*` 编排（可注入 transport / sleep / RNG）。生产 CEF 交互与单测共用同一份逻辑。
final class BrowserCDPInput {
    typealias Call = (String, [String: Any]) async throws -> [String: Any]
    typealias Sleep = (Int) async -> Void
    typealias RandomInt = (ClosedRange<Int>) -> Int
    typealias RandomOffset = () -> Double

    private let call: Call
    private let sleep: Sleep
    private let randomInt: RandomInt
    let randomOffset: RandomOffset

    init(call: @escaping Call,
         sleep: @escaping Sleep = { ms in try? await Task.sleep(for: .milliseconds(ms)) },
         randomInt: @escaping RandomInt = { Int.random(in: $0) },
         randomOffset: @escaping RandomOffset = { Double.random(in: -0.2...0.2) }) {
        self.call = call
        self.sleep = sleep
        self.randomInt = randomInt
        self.randomOffset = randomOffset
    }

    /// 一次完整点击：mouseMoved → mousePressed → 随机延迟 → mouseReleased。
    func click(x: Double, y: Double) async throws {
        _ = try await call("Input.dispatchMouseEvent",
            CDPParams.mouseEvent(type: "mouseMoved", x: x, y: y))
        _ = try await call("Input.dispatchMouseEvent",
            CDPParams.mouseEvent(type: "mousePressed", x: x, y: y,
                                 button: "left", buttons: 1, clickCount: 1))
        await sleep(randomInt(50...150))
        _ = try await call("Input.dispatchMouseEvent",
            CDPParams.mouseEvent(type: "mouseReleased", x: x, y: y,
                                 button: "left", buttons: 0, clickCount: 1))
    }

    func insertText(_ text: String) async throws {
        _ = try await call("Input.insertText", CDPParams.insertText(text))
    }

    /// 删除当前选区（fill 清空时用：全选后按 Delete）。
    func deleteSelection() async throws {
        try await press("Delete")
    }

    /// 逐字符输入（拟人化 40–200ms 间隔）：可打印 ASCII 走带 text 的 keyDown→keyUp；
    /// 中文/emoji 等非 ASCII 走 `Input.insertText`（不伪造 key 事件）。
    func type(_ text: String) async throws {
        for character in text {
            if let definition = USKeyboardLayout.definition(forCharacter: character) {
                try await dispatchKey(definition: definition, modifiersMask: 0, forceNoText: false)
                _ = try await call("Input.dispatchKeyEvent",
                    CDPParams.keyEvent(type: "keyUp", key: definition.key, code: definition.code,
                                       windowsVirtualKeyCode: definition.keyCode, modifiers: 0))
            } else {
                try await insertText(String(character))
            }
            await sleep(randomInt(40...200))
        }
    }

    /// 按键 / 组合键（如 Enter、Tab、Meta+A、Shift+Tab）。
    func press(_ spec: String) async throws {
        guard let parsed = USKeyboardLayout.parse(spec) else {
            throw BrowserControlError.unsupportedKey(spec)
        }
        var currentMask = 0
        for modifier in parsed.modifierKeys {
            guard let bit = modifier.modifierBit else { continue }
            currentMask |= bit
            _ = try await call("Input.dispatchKeyEvent",
                CDPParams.keyEvent(type: "rawKeyDown", key: modifier.key, code: modifier.code,
                                   windowsVirtualKeyCode: modifier.keyCode, modifiers: currentMask))
        }
        let suppressText = (parsed.modifiersMask & (USKeyboardLayout.ModifierBit.meta | USKeyboardLayout.ModifierBit.control)) != 0
        try await dispatchKey(definition: parsed.definition,
                              modifiersMask: parsed.modifiersMask,
                              forceNoText: suppressText)
        _ = try await call("Input.dispatchKeyEvent",
            CDPParams.keyEvent(type: "keyUp", key: parsed.definition.key, code: parsed.definition.code,
                               windowsVirtualKeyCode: parsed.definition.keyCode,
                               modifiers: parsed.modifiersMask))
        for modifier in parsed.modifierKeys.reversed() {
            guard let bit = modifier.modifierBit else { continue }
            currentMask &= ~bit
            _ = try await call("Input.dispatchKeyEvent",
                CDPParams.keyEvent(type: "keyUp", key: modifier.key, code: modifier.code,
                                   windowsVirtualKeyCode: modifier.keyCode, modifiers: currentMask))
        }
    }

    /// 滚轮滚动：以给定视口坐标下发 mouseWheel（正 deltaY 向下，正 deltaX 向右）。
    func scroll(x: Double, y: Double, deltaX: Int, deltaY: Int) async throws {
        _ = try await call("Input.dispatchMouseEvent",
            CDPParams.mouseEvent(type: "mouseWheel", x: x, y: y,
                                 deltaX: Double(deltaX), deltaY: Double(deltaY)))
    }

    private func dispatchKey(definition: BrowserKeyDefinition,
                             modifiersMask: Int,
                             forceNoText: Bool) async throws {
        let text = forceNoText ? nil : definition.text
        let type = (text?.isEmpty == false) ? "keyDown" : "rawKeyDown"
        _ = try await call("Input.dispatchKeyEvent",
            CDPParams.keyEvent(type: type, key: definition.key, code: definition.code,
                               windowsVirtualKeyCode: definition.keyCode, modifiers: modifiersMask,
                               text: text, unmodifiedText: text))
    }
}
