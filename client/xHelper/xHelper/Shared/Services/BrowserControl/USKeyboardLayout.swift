import Foundation

/// 键位定义（对应 CDP `Input.dispatchKeyEvent` 的 key/code/windowsVirtualKeyCode/text）。
/// 键位表按 Puppeteer `USKeyboardLayout` 的常用子集整理；只有纯逻辑，供 `BrowserCDPInput` 和单测共用。
struct BrowserKeyDefinition: Equatable {
    let key: String
    let code: String
    let keyCode: Int
    let text: String?
    let isModifier: Bool
    let modifierBit: Int?

    init(key: String, code: String, keyCode: Int, text: String? = nil,
         isModifier: Bool = false, modifierBit: Int? = nil) {
        self.key = key
        self.code = code
        self.keyCode = keyCode
        self.text = text
        self.isModifier = isModifier
        self.modifierBit = modifierBit
    }
}

/// 解析后的按键组合（如 `Meta+A` / `Shift+Enter`）。
struct BrowserKeyPress: Equatable {
    let definition: BrowserKeyDefinition
    /// CDP `modifiers` 位掩码：Alt=1 / Control=2 / Meta=4 / Shift=8。
    let modifiersMask: Int
    let modifierKeys: [BrowserKeyDefinition]
}

enum USKeyboardLayout {
    /// CDP `Input.dispatchKeyEvent` modifiers 位掩码。
    enum ModifierBit {
        static let alt = 1
        static let control = 2
        static let meta = 4
        static let shift = 8
    }

    static let metaKey = BrowserKeyDefinition(key: "Meta", code: "MetaLeft", keyCode: 91,
                                              isModifier: true, modifierBit: ModifierBit.meta)
    static let controlKey = BrowserKeyDefinition(key: "Control", code: "ControlLeft", keyCode: 17,
                                                 isModifier: true, modifierBit: ModifierBit.control)
    static let altKey = BrowserKeyDefinition(key: "Alt", code: "AltLeft", keyCode: 18,
                                             isModifier: true, modifierBit: ModifierBit.alt)
    static let shiftKey = BrowserKeyDefinition(key: "Shift", code: "ShiftLeft", keyCode: 16,
                                               isModifier: true, modifierBit: ModifierBit.shift)

    private static let namedKeys: [String: BrowserKeyDefinition] = {
        var map: [String: BrowserKeyDefinition] = [
            "enter": BrowserKeyDefinition(key: "Enter", code: "Enter", keyCode: 13, text: "\r"),
            "return": BrowserKeyDefinition(key: "Enter", code: "Enter", keyCode: 13, text: "\r"),
            "tab": BrowserKeyDefinition(key: "Tab", code: "Tab", keyCode: 9),
            "escape": BrowserKeyDefinition(key: "Escape", code: "Escape", keyCode: 27),
            "esc": BrowserKeyDefinition(key: "Escape", code: "Escape", keyCode: 27),
            "backspace": BrowserKeyDefinition(key: "Backspace", code: "Backspace", keyCode: 8),
            "delete": BrowserKeyDefinition(key: "Delete", code: "Delete", keyCode: 46),
            "del": BrowserKeyDefinition(key: "Delete", code: "Delete", keyCode: 46),
            "arrowup": BrowserKeyDefinition(key: "ArrowUp", code: "ArrowUp", keyCode: 38),
            "up": BrowserKeyDefinition(key: "ArrowUp", code: "ArrowUp", keyCode: 38),
            "arrowdown": BrowserKeyDefinition(key: "ArrowDown", code: "ArrowDown", keyCode: 40),
            "down": BrowserKeyDefinition(key: "ArrowDown", code: "ArrowDown", keyCode: 40),
            "arrowleft": BrowserKeyDefinition(key: "ArrowLeft", code: "ArrowLeft", keyCode: 37),
            "left": BrowserKeyDefinition(key: "ArrowLeft", code: "ArrowLeft", keyCode: 37),
            "arrowright": BrowserKeyDefinition(key: "ArrowRight", code: "ArrowRight", keyCode: 39),
            "right": BrowserKeyDefinition(key: "ArrowRight", code: "ArrowRight", keyCode: 39),
            "home": BrowserKeyDefinition(key: "Home", code: "Home", keyCode: 36),
            "end": BrowserKeyDefinition(key: "End", code: "End", keyCode: 35),
            "pageup": BrowserKeyDefinition(key: "PageUp", code: "PageUp", keyCode: 33),
            "pagedown": BrowserKeyDefinition(key: "PageDown", code: "PageDown", keyCode: 34),
            "space": BrowserKeyDefinition(key: " ", code: "Space", keyCode: 32, text: " "),
            " ": BrowserKeyDefinition(key: " ", code: "Space", keyCode: 32, text: " "),
        ]
        for i in 1...12 {
            map["f\(i)"] = BrowserKeyDefinition(key: "F\(i)", code: "F\(i)", keyCode: 111 + i)
        }
        return map
    }()

    private static let shiftedCharacters: [Character: (code: String, keyCode: Int)] = [
        "!": ("Digit1", 49), "@": ("Digit2", 50), "#": ("Digit3", 51), "$": ("Digit4", 52),
        "%": ("Digit5", 53), "^": ("Digit6", 54), "&": ("Digit7", 55), "*": ("Digit8", 56),
        "(": ("Digit9", 57), ")": ("Digit0", 48), "_": ("Minus", 189), "+": ("Equal", 187),
        "{": ("BracketLeft", 219), "}": ("BracketRight", 221), "|": ("Backslash", 220),
        ":": ("Semicolon", 186), "\"": ("Quote", 222), "<": ("Comma", 188), ">": ("Period", 190),
        "?": ("Slash", 191), "~": ("Backquote", 192),
    ]

    private static let punctuation: [Character: (code: String, keyCode: Int)] = [
        "-": ("Minus", 189), "=": ("Equal", 187), "[": ("BracketLeft", 219),
        "]": ("BracketRight", 221), "\\": ("Backslash", 220), ";": ("Semicolon", 186),
        "'": ("Quote", 222), ",": ("Comma", 188), ".": ("Period", 190), "/": ("Slash", 191),
        "`": ("Backquote", 192),
    ]

    /// 单字符（US 布局可打印 ASCII）→ 键位定义；非 ASCII / emoji 返回 nil（调用方走 `Input.insertText`）。
    static func definition(forCharacter character: Character) -> BrowserKeyDefinition? {
        let s = String(character)
        guard s.unicodeScalars.count == 1, let scalar = s.unicodeScalars.first else { return nil }
        if scalar.value >= 0x20 && scalar.value <= 0x7E {
            if character == " " { return namedKeys["space"] }
            let lower = s.lowercased()
            if lower.count == 1, let c = lower.first, c.isLetter, c.isASCII {
                let offset = Int(c.asciiValue ?? 97) - 97
                return BrowserKeyDefinition(key: s, code: "Key\(String(c).uppercased())",
                                            keyCode: 65 + offset, text: s)
            }
            if let digit = s.first, let ascii = digit.asciiValue, ascii >= 48, ascii <= 57 {
                return BrowserKeyDefinition(key: s, code: "Digit\(s)", keyCode: Int(ascii), text: s)
            }
            if let info = punctuation[character] {
                return BrowserKeyDefinition(key: s, code: info.code, keyCode: info.keyCode, text: s)
            }
            if let info = shiftedCharacters[character] {
                return BrowserKeyDefinition(key: s, code: info.code, keyCode: info.keyCode, text: s)
            }
        }
        return nil
    }

    /// 解析工具参数里的按键名：支持 Enter / Tab / Escape / ArrowDown / f1 / 单字符，
    /// 以及 `Meta+A`、`Shift+Tab`、`Control+Enter` 这类修饰键组合（+ 连接）。
    static func parse(_ raw: String) -> BrowserKeyPress? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        // 单独一个 "+" 字符：不是组合键分隔符
        let tokens: [String]
        if trimmed.count == 1 {
            tokens = [trimmed]
        } else {
            tokens = trimmed.split(separator: "+", omittingEmptySubsequences: false).map(String.init)
        }
        guard !tokens.isEmpty, tokens.allSatisfy({ !$0.isEmpty }) else { return nil }
        var modifierKeys: [BrowserKeyDefinition] = []
        var mask = 0
        var index = 0
        while index < tokens.count - 1 {
            guard let mod = modifierDefinition(tokens[index]) else { return nil }
            modifierKeys.append(mod)
            mask |= mod.modifierBit ?? 0
            index += 1
        }
        guard let main = keyDefinition(tokens[index]) else { return nil }
        return BrowserKeyPress(definition: main, modifiersMask: mask, modifierKeys: modifierKeys)
    }

    static func keyDefinition(_ token: String) -> BrowserKeyDefinition? {
        if token.count == 1, let ch = token.first {
            if let literal = definition(forCharacter: ch) { return literal }
        }
        if let named = namedKeys[token.lowercased()] { return named }
        if let mod = modifierDefinition(token) { return mod }
        return nil
    }

    static func modifierDefinition(_ token: String) -> BrowserKeyDefinition? {
        switch token.lowercased() {
        case "meta", "cmd", "command": return metaKey
        case "control", "ctrl": return controlKey
        case "alt", "option": return altKey
        case "shift": return shiftKey
        default: return nil
        }
    }

    static func isPrintableASCII(_ character: Character) -> Bool {
        definition(forCharacter: character) != nil
    }
}
