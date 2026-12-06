import SwiftUI

/// 右栏「轮末可能有新数据」的统一提示。
///
/// 契约见 `docs/design/right-sidebar-home/design.md`（2026-12-06）：
/// - 浮在面板内容顶部，不占布局、不改变列表滚动位置；
/// - 点击才执行刷新/合并（用户显式动作），任何列表都不会被自动拉回第一页；
/// - 图片在顶部/空列表时由 `ImageViewModel.refreshNewest()` 直接合并，不出 pill。
struct FreshnessPill: View {
    enum Kind: Equatable {
        case newImages(count: Int)
        case stalePanel
    }

    let kind: Kind
    let onTap: () -> Void

    @Environment(\.colorScheme) private var colorScheme

    private var title: String {
        switch kind {
        case .newImages(let count): return "\(count) 张新图片"
        case .stalePanel: return "有更新 · 刷新"
        }
    }

    private var systemImage: String {
        switch kind {
        case .newImages: return "photo.stack"
        case .stalePanel: return "arrow.clockwise"
        }
    }

    private var identifier: String {
        switch kind {
        case .newImages: return "panel.freshness.image-pill"
        case .stalePanel: return "panel.freshness.stale-pill"
        }
    }

    private var help: String {
        switch kind {
        case .newImages(let count): return "查看 \(count) 张新图片"
        case .stalePanel: return "刷新当前面板"
        }
    }

    var body: some View {
        Button(action: onTap) {
            HStack(spacing: 6) {
                Image(systemName: systemImage)
                    .font(.system(size: 11, weight: .semibold))
                Text(title)
                    .font(.system(size: 12, weight: .semibold))
                if case .newImages = kind {
                    // 点击 = 合并 + 回到顶部，箭头把「会往上走」说清楚
                    Image(systemName: "chevron.up")
                        .font(.system(size: 9, weight: .bold))
                        .opacity(0.65)
                }
            }
            .padding(.horizontal, 12)
            .frame(height: 28)
            .foregroundStyle(Color("appAccent"))
            .background(.regularMaterial, in: Capsule())
            .overlay(Capsule().stroke(Color("appAccent").opacity(0.30), lineWidth: 0.5))
            .shadow(
                color: colorScheme == .dark ? .white.opacity(0.10) : .black.opacity(0.16),
                radius: 10,
                y: 3
            )
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier(identifier)
        .help(help)
    }
}

#Preview("FreshnessPill") {
    VStack(spacing: 16) {
        FreshnessPill(kind: .newImages(count: 3)) {}
        FreshnessPill(kind: .stalePanel) {}
    }
    .padding(40)
    .background(Color("chatBackground"))
}
