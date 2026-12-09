import SwiftUI

private struct OnboardingCoachVisibleKey: EnvironmentKey {
    static let defaultValue = false
}

extension EnvironmentValues {
    /// 首次引导浮层正在显示。空态等「第二层引导」据此让位，避免叠两层。
    var onboardingCoachVisible: Bool {
        get { self[OnboardingCoachVisibleKey.self] }
        set { self[OnboardingCoachVisibleKey.self] = newValue }
    }
}

extension Notification.Name {
    /// 菜单栏「帮助」/ 首页「更多」→ 主窗打开帮助 sheet。
    static let xhanShowHelp = Notification.Name("xhan.showHelp")
    /// 新对话空态「全部小贴士 →」→ 帮助 sheet 直接落在「小贴士」。
    static let xhanShowHelpTips = Notification.Name("xhan.showHelpTips")
}
