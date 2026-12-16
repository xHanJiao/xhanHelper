import Foundation

/// 浏览器控制层错误。必须带明确原因向上抛，不允许静默吞成 nil。
enum BrowserControlError: Error, LocalizedError, Equatable {
    case cdpUnsupported
    case invalidParams(String)
    case cdpError(String)
    case exception(String)
    case invalidResult(String)
    case timeout
    case pageClosed
    case unsupportedKey(String)
    case zeroSizedElement
    case pointOutsideViewport(x: Double, y: Double)

    var errorDescription: String? {
        switch self {
        case .cdpUnsupported:
            return "当前页面引擎不支持 CDP 通道（仅 CEF 支持）"
        case .invalidParams(let message):
            return "CDP 参数错误：\(message)"
        case .cdpError(let message):
            return "CDP 调用失败：\(message)"
        case .exception(let message):
            return "JS 执行异常：\(message)"
        case .invalidResult(let message):
            return "CDP 回包形态异常：\(message)"
        case .timeout:
            return "CDP 调用超时"
        case .pageClosed:
            return "页面已关闭"
        case .unsupportedKey(let key):
            return "不支持的按键：\(key)"
        case .zeroSizedElement:
            return "目标元素尺寸为 0，无法计算点击位置"
        case .pointOutsideViewport(let x, let y):
            return "点击坐标 (\(Int(x)), \(Int(y))) 超出视口范围"
        }
    }
}

/// CDP 参数构造（纯逻辑）。生产 `CefPage.cdpCall` 和单测共用同一份构造器。
enum CDPParams {
    static func runtimeEvaluate(expression: String,
                                contextId: Int? = nil,
                                returnByValue: Bool = true,
                                awaitPromise: Bool = true) -> [String: Any] {
        var params: [String: Any] = [
            "expression": expression,
            "returnByValue": returnByValue,
            "awaitPromise": awaitPromise,
        ]
        if let contextId { params["contextId"] = contextId }
        return params
    }

    static func createIsolatedWorld(frameId: String,
                                    worldName: String,
                                    grantUniversalAccess: Bool = true) -> [String: Any] {
        [
            "frameId": frameId,
            "worldName": worldName,
            "grantUniveralAccess": grantUniversalAccess,
        ]
    }

    static func mouseEvent(type: String,
                           x: Double,
                           y: Double,
                           button: String? = nil,
                           buttons: Int? = nil,
                           clickCount: Int? = nil,
                           deltaX: Double? = nil,
                           deltaY: Double? = nil) -> [String: Any] {
        var params: [String: Any] = ["type": type, "x": x, "y": y]
        if let button { params["button"] = button }
        if let buttons { params["buttons"] = buttons }
        if let clickCount { params["clickCount"] = clickCount }
        if let deltaX { params["deltaX"] = deltaX }
        if let deltaY { params["deltaY"] = deltaY }
        return params
    }

    static func keyEvent(type: String,
                         key: String,
                         code: String,
                         windowsVirtualKeyCode: Int,
                         modifiers: Int = 0,
                         text: String? = nil,
                         unmodifiedText: String? = nil) -> [String: Any] {
        var params: [String: Any] = [
            "type": type,
            "key": key,
            "code": code,
            "windowsVirtualKeyCode": windowsVirtualKeyCode,
            "modifiers": modifiers,
        ]
        if let text { params["text"] = text }
        if let unmodifiedText { params["unmodifiedText"] = unmodifiedText }
        return params
    }

    static func insertText(_ text: String) -> [String: Any] {
        ["text": text]
    }

    static func setFocusEmulationEnabled(_ enabled: Bool) -> [String: Any] {
        ["enabled": enabled]
    }
}

/// CDP 回包解析（纯逻辑）：
/// - 顶层 error / JSON 畸形必须抛错；
/// - `Runtime.evaluate` 的 `exceptionDetails` 抛可读异常；
/// - `unserializableValue`（NaN/Infinity/-0）转成对应数值；
/// - `undefined` / `null` 统一给 `NSNull()`。
enum CDPResponseParser {
    static func parseEnvelope(resultJSON: String?, error: String?) throws -> [String: Any] {
        if let error, !error.isEmpty {
            throw BrowserControlError.cdpError(error)
        }
        guard let resultJSON, !resultJSON.isEmpty else {
            throw BrowserControlError.invalidResult("结果为空")
        }
        guard let data = resultJSON.data(using: .utf8) else {
            throw BrowserControlError.invalidResult("结果不是合法 UTF-8")
        }
        let object: Any
        do {
            object = try JSONSerialization.jsonObject(with: data)
        } catch {
            throw BrowserControlError.invalidResult("结果不是合法 JSON：\(error.localizedDescription)")
        }
        guard let dict = object as? [String: Any] else {
            throw BrowserControlError.invalidResult("结果不是 JSON 对象")
        }
        return dict
    }

    static func parseEvaluateResult(_ result: [String: Any]) throws -> Any {
        if let exception = result["exceptionDetails"] {
            throw BrowserControlError.exception(formatException(exception))
        }
        guard let remote = result["result"] as? [String: Any] else {
            throw BrowserControlError.invalidResult("Runtime.evaluate 缺少 result 字段")
        }
        if let unserializable = remote["unserializableValue"] as? String {
            switch unserializable {
            case "NaN": return Double.nan
            case "Infinity": return Double.infinity
            case "-Infinity": return -Double.infinity
            case "-0": return -0.0
            default: return unserializable
            }
        }
        if let value = remote["value"] {
            return value
        }
        let type = remote["type"] as? String
        if type == "undefined" || type == "null" || remote["subtype"] as? String == "null" {
            return NSNull()
        }
        throw BrowserControlError.invalidResult("Runtime.evaluate 回包无 value（type=\(type ?? "nil")）")
    }

    private static func formatException(_ raw: Any) -> String {
        guard let dict = raw as? [String: Any] else { return String(describing: raw) }
        var parts: [String] = []
        if let exception = dict["exception"] as? [String: Any] {
            if let description = exception["description"] as? String, !description.isEmpty {
                parts.append(description)
            } else if let value = exception["value"] {
                parts.append(String(describing: value))
            }
        }
        if parts.isEmpty, let text = dict["text"] as? String, !text.isEmpty {
            parts.append(text)
        }
        if let line = dict["lineNumber"] as? Int {
            let column = (dict["columnNumber"] as? Int).map { ":\($0)" } ?? ""
            parts.append("line \(line)\(column)")
        }
        return parts.isEmpty ? "未知异常" : parts.joined(separator: " · ")
    }
}

/// CEF 浏览器 CDP 通道（用于 isolated world 编排；生产由 `CefPage` 适配 `devToolsCallMethod`，测试注入 fake）。
protocol BrowserCDPTransport: AnyObject {
    func cdpCall(method: String, params: [String: Any]) async throws -> [String: Any]
}
