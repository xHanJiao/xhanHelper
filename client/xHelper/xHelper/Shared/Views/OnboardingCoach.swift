import Foundation

/// 一轮快速上手里的 7 步：截图资产 + 标题。
/// 文案与截图定稿见 `docs/design/onboarding/design.md`。
struct QuickTourStep: Identifiable, Equatable {
    let index: Int
    let kicker: String
    let imageName: String

    var id: Int { index }
}

/// 新手引导 / 快速上手的纯逻辑：步骤数据、页序、首启判定。
///
/// 首启判定同时受「是否看过」和「是否 UI 测试实例」影响：测试实例不能让引导自动弹出
/// 挡住所有既有用例，但「帮助 → 重看」仍可手动打开。
enum OnboardingCoach {
    static let steps: [QuickTourStep] = [
        QuickTourStep(
            index: 1,
            kicker: "01 · 首页 / 标签栏",
            imageName: "help-tour-07-home"
        ),
        QuickTourStep(
            index: 2,
            kicker: "02 · 浏览器",
            imageName: "help-tour-02-browser"
        ),
        QuickTourStep(
            index: 3,
            kicker: "03 · 文档",
            imageName: "help-tour-04-document"
        ),
        QuickTourStep(
            index: 4,
            kicker: "04 · 灵阅",
            imageName: "help-tour-05-artifact"
        ),
        QuickTourStep(
            index: 5,
            kicker: "05 · 记账",
            imageName: "help-tour-01-bills"
        ),
        QuickTourStep(
            index: 6,
            kicker: "06 · 图片",
            imageName: "help-tour-06-images"
        ),
        QuickTourStep(
            index: 7,
            kicker: "07 · 书架",
            imageName: "help-tour-03-books"
        ),
    ]

    static var pageCount: Int { steps.count }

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

    static func step(at page: Int) -> QuickTourStep {
        steps[clampPage(page) - 1]
    }

    static func shouldAutoShow(seen: Bool, isUITestInstance: Bool) -> Bool {
        !seen && !isUITestInstance
    }

    /// UI 测试实例的环境变量由 `TestInstance.bootstrapIfNeeded()` 注入；抽出来便于单测。
    static func isUITestInstance(environment: [String: String]) -> Bool {
        environment["XHAN_UITEST_SLUG"] != nil
    }
}
