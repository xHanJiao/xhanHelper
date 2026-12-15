import Foundation

/// 页面元素矩形（CSS 像素；iframe 偏移已由定位脚本加到顶层视口坐标）。
struct BrowserRect: Equatable {
    let x: Double
    let y: Double
    let width: Double
    let height: Double
}

struct BrowserViewport: Equatable {
    let width: Double
    let height: Double
}

struct BrowserPoint: Equatable {
    let x: Double
    let y: Double
}

/// 元素矩形 → 点击坐标（纯逻辑）。
///
/// 随机偏移交给调用方注入（-0.2...0.2，即原 JS 的 ±0.2 宽高范围），保证单测确定性。
/// 零尺寸或视口外直接报错，不把非法坐标交给 `Input.dispatchMouseEvent`。
enum BrowserClickPointCalculator {
    static func point(in rect: BrowserRect,
                      viewport: BrowserViewport,
                      offsetX: Double,
                      offsetY: Double) throws -> BrowserPoint {
        guard rect.width.isFinite, rect.height.isFinite,
              rect.width >= 1, rect.height >= 1 else {
            throw BrowserControlError.zeroSizedElement
        }
        let x = rect.x + rect.width * (0.5 + offsetX)
        let y = rect.y + rect.height * (0.5 + offsetY)
        guard x >= 0, y >= 0, x <= viewport.width, y <= viewport.height else {
            throw BrowserControlError.pointOutsideViewport(x: x, y: y)
        }
        return BrowserPoint(x: x, y: y)
    }
}
