import CoreGraphics
import Foundation

/// 新手引导的状态 / 页序 / 卡片宽度纯逻辑；文案与绘制在 `OnboardingCoachView`。
///
/// 首启判定单独抽出来，是因为它同时受「是否看过」和「是否 UI 测试实例」影响：
/// 测试实例不能让引导自动弹出挡住所有既有用例，但「帮助 → 重看」仍可手动打开。
enum OnboardingCoach {
    static let pageCount = 2

    enum Advance: Equatable {
        case page(Int)
        case finish
    }

    static func clampPage(_ page: Int) -> Int {
        min(max(page, 1), pageCount)
    }

    static func advance(from page: Int) -> Advance {
        let current = clampPage(page)
        return current < pageCount ? .page(current + 1) : .finish
    }

    static func back(from page: Int) -> Int? {
        let current = clampPage(page)
        return current > 1 ? current - 1 : nil
    }

    static func shouldAutoShow(seen: Bool, isUITestInstance: Bool) -> Bool {
        !seen && !isUITestInstance
    }

    /// UI 测试实例的环境变量由 `TestInstance.bootstrapIfNeeded()` 注入；抽出来便于单测。
    static func isUITestInstance(environment: [String: String]) -> Bool {
        environment["XHAN_UITEST_SLUG"] != nil
    }

    /// 卡片上限 392；跟随中栏收窄，最少 260（窗口底线 380 时是 340）。
    static func cardWidth(middleWidth: CGFloat) -> CGFloat {
        min(392, max(260, middleWidth - 40))
    }
}
