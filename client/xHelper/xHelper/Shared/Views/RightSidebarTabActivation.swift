import SwiftUI

/// 详情 tab 可见性触发：从不可见变可见（含首次挂载已可见）时执行一次 action。
/// 只负责「何时触发」，请求去重 / 错误处理由各 feature 自己的 loader 管。
private struct RightSidebarTabActivationModifier: ViewModifier {
    @ObservedObject var manager: RightSidebarManager
    let tabID: String
    let action: () -> Void

    func body(content: Content) -> some View {
        content.onChange(of: manager.isTabDisplayed(tabID), initial: true) { _, visible in
            if visible { action() }
        }
    }
}

extension View {
    func onTabActivated(manager: RightSidebarManager, tabID: String, perform action: @escaping () -> Void) -> some View {
        modifier(RightSidebarTabActivationModifier(manager: manager, tabID: tabID, action: action))
    }
}
