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
#if DEBUG
    /// UI 测试桥：按启动时序重放一次新手引导 / 小贴士（测试实例平时不自动弹）。
    static let xhanSimulateLaunch = Notification.Name("xhan.simulateLaunch")
#endif
}

extension View {
    /// 浮层通用的「Esc 关闭」：挂一个不可见的取消按钮，不依赖焦点。
    func closeOnEscape(_ action: @escaping () -> Void) -> some View {
        background {
            Button("关闭", action: action)
                .keyboardShortcut(.cancelAction)
                .opacity(0)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
    }
}
