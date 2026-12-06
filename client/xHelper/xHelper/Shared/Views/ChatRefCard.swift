import SwiftUI

/// 聊天内联引用卡的共用分栏外壳：左插画栏 + 右内容区。
///
/// 左栏严格复用右侧栏首页的 `sidebar_*` 插画；底色是同款 appAccent 淡染，但在接缝前
/// 渐隐到内容底色，所以左右之间没有分隔线（docs/design/chat-card-split）。
/// iOS 已弃用且没有这套 asset：左栏只留淡染空底，保证两个 target 都能编译。
struct ChatRefCard<Content: View>: View {
    let asset: String
    var width: CGFloat? = nil
    var height: CGFloat? = nil
    var showsChevron: Bool = false
    var railOverlay: AnyView? = nil
    let content: Content

    @Environment(\.colorScheme) private var colorScheme

    init(
        asset: String,
        width: CGFloat? = nil,
        height: CGFloat? = nil,
        showsChevron: Bool = false,
        railOverlay: AnyView? = nil,
        @ViewBuilder content: () -> Content
    ) {
        self.asset = asset
        self.width = width
        self.height = height
        self.showsChevron = showsChevron
        self.railOverlay = railOverlay
        self.content = content()
    }

    var body: some View {
        HStack(spacing: 0) {
            rail
            content
                .padding(insets)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
            if showsChevron { chevron }
        }
        .modifier(ChatRefCardSize(width: width, height: height))
        .background(Color("surfaceInput"))
        .clipShape(RoundedRectangle(cornerRadius: cornerRadius))
        .contentShape(RoundedRectangle(cornerRadius: cornerRadius))
    }

    private var compact: Bool { width != nil }
    private var cornerRadius: CGFloat {
        compact ? ArtifactCardMetrics.stripCornerRadius : ArtifactCardMetrics.singleCornerRadius
    }
    private var railWidth: CGFloat {
        compact ? ArtifactCardMetrics.stripRailWidth : ArtifactCardMetrics.railWidth
    }
    private var insets: EdgeInsets {
        if compact {
            return EdgeInsets(top: 10, leading: 12, bottom: 10, trailing: showsChevron ? 6 : 10)
        }
        return EdgeInsets(top: 14, leading: 16, bottom: 14, trailing: showsChevron ? 8 : 14)
    }

    private var rail: some View {
        ZStack {
            LinearGradient(
                stops: [
                    .init(color: Color("appAccent").opacity(colorScheme == .dark ? 0.20 : 0.14), location: 0),
                    .init(color: Color("appAccent").opacity(colorScheme == .dark ? 0.06 : 0.04), location: 0.7),
                    .init(color: Color("surfaceInput"), location: 1),
                ],
                startPoint: .leading,
                endPoint: .trailing
            )
            #if os(macOS)
            Image(asset)
                .resizable()
                .scaledToFit()
                .padding(compact ? 4 : 6)
                .accessibilityHidden(true)
            #endif
            if let railOverlay {
                railOverlay
            }
        }
        .frame(width: railWidth)
        .frame(maxHeight: .infinity)
    }

    private var chevron: some View {
        Image(systemName: "chevron.right")
            .font(.system(size: compact ? 8 : 9, weight: .semibold))
            .foregroundColor(Color("assistantText").opacity(0.32))
            .padding(.trailing, compact ? 8 : 12)
            .accessibilityHidden(true)
    }
}

/// 单张卡用 `maxWidth`：宽窗口下正好 360，窄窗口可缩到可用宽、不横向溢出。
/// 条内卡由条子给死宽高。
private struct ChatRefCardSize: ViewModifier {
    let width: CGFloat?
    let height: CGFloat?

    func body(content: Content) -> some View {
        if let width {
            content.frame(width: width, height: height ?? ArtifactCardMetrics.height)
        } else {
            content
                .frame(maxWidth: ArtifactCardMetrics.singleWidth)
                .frame(height: height ?? ArtifactCardMetrics.singleHeight)
        }
    }
}

/// 三张卡共用的标题 + 正文排法（单张 / 条内两档字号与行数）。
struct ChatCardText: View {
    let title: String
    let subtitle: String
    let compact: Bool
    var subtitleLineLimit: Int? = nil
    var titleIdentifier: String? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: compact ? 4 : 6) {
            titleText
                .font(.system(size: compact ? 13 : 14, weight: .semibold))
                .foregroundColor(Color("assistantText"))
                .lineLimit(2)
                .truncationMode(.tail)

            if !subtitle.isEmpty {
                Text(subtitle)
                    .font(.system(size: compact ? 11 : 11.5))
                    .foregroundColor(Color("assistantText").opacity(0.6))
                    .lineLimit(subtitleLineLimit ?? (compact ? 2 : 3))
                    .truncationMode(.tail)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private var titleText: some View {
        if let titleIdentifier {
            Text(title).accessibilityIdentifier(titleIdentifier)
        } else {
            Text(title)
        }
    }
}
