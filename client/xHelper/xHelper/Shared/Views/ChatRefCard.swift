import SwiftUI

/// 聊天内联引用卡的共用分栏外壳：左插画栏 + 右内容区。
///
/// 左栏严格复用右侧栏首页的 `sidebar_*` 插画；底色是同款 appAccent 淡染，但在接缝前
/// 渐隐到内容底色，所以左右之间没有分隔线（docs/design/chat-card-split）。
/// 所有聊天卡片共用同一尺寸，不随一轮出卡数量（单张 / 多张）变化。
/// iOS 已弃用且没有这套 asset：左栏只留淡染空底，保证两个 target 都能编译。
struct ChatRefCard<Content: View>: View {
    let asset: String
    var showsChevron: Bool = false
    var railOverlay: AnyView? = nil
    let content: Content

    @Environment(\.colorScheme) private var colorScheme

    init(
        asset: String,
        showsChevron: Bool = false,
        railOverlay: AnyView? = nil,
        @ViewBuilder content: () -> Content
    ) {
        self.asset = asset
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
        .frame(width: ArtifactCardMetrics.width, height: ArtifactCardMetrics.height)
        .background(Color("surfaceInput"))
        .clipShape(RoundedRectangle(cornerRadius: ArtifactCardMetrics.cornerRadius))
        .contentShape(RoundedRectangle(cornerRadius: ArtifactCardMetrics.cornerRadius))
    }

    private var insets: EdgeInsets {
        EdgeInsets(top: 10, leading: 12, bottom: 10, trailing: showsChevron ? 6 : 10)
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
                .padding(4)
                .accessibilityHidden(true)
            #endif
            if let railOverlay {
                railOverlay
            }
        }
        .frame(width: ArtifactCardMetrics.railWidth)
        .frame(maxHeight: .infinity)
    }

    private var chevron: some View {
        Image(systemName: "chevron.right")
            .font(.system(size: 8, weight: .semibold))
            .foregroundColor(Color("assistantText").opacity(0.32))
            .padding(.trailing, 8)
            .accessibilityHidden(true)
    }
}

/// 各卡片共用的标题 + 正文排法。
struct ChatCardText: View {
    let title: String
    let subtitle: String
    var subtitleLineLimit: Int? = nil
    var titleIdentifier: String? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            titleText
                .font(.system(size: 13, weight: .semibold))
                .foregroundColor(Color("assistantText"))
                .lineLimit(2)
                .truncationMode(.tail)

            if !subtitle.isEmpty {
                Text(subtitle)
                    .font(.system(size: 11))
                    .foregroundColor(Color("assistantText").opacity(0.6))
                    .lineLimit(subtitleLineLimit ?? 2)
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
