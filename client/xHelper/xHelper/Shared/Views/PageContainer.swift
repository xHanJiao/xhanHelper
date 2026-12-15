import SwiftUI

struct PageContainer<Content: View>: View {
    let title: String
    let icon: String
    let isLoading: Bool
    let errorMessage: String?
    let isEmpty: Bool
    let emptyMessage: String
    /// 空态可选动作（如图片筛选的「显示全部」）；两个都非 nil 才渲染按钮
    let emptyActionTitle: String?
    let onEmptyAction: (() -> Void)?
    let onRetry: (() -> Void)?
    @ViewBuilder let content: () -> Content

    init(
        title: String,
        icon: String,
        isLoading: Bool = false,
        errorMessage: String? = nil,
        isEmpty: Bool = false,
        emptyMessage: String = "暂无数据",
        emptyActionTitle: String? = nil,
        onEmptyAction: (() -> Void)? = nil,
        onRetry: (() -> Void)? = nil,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.title = title
        self.icon = icon
        self.isLoading = isLoading
        self.errorMessage = errorMessage
        self.isEmpty = isEmpty
        self.emptyMessage = emptyMessage
        self.emptyActionTitle = emptyActionTitle
        self.onEmptyAction = onEmptyAction
        self.onRetry = onRetry
        self.content = content
    }

    var body: some View {
        Group {
            if isLoading {
                Spacer()
                ProgressView()
                    .accessibilityIdentifier("page.loading")
                Spacer()
            } else if let error = errorMessage {
                Spacer()
                VStack(spacing: 12) {
                    Text(error)
                        .foregroundColor(.secondary)
                        .accessibilityIdentifier("page.error")
                    if let retry = onRetry {
                        Button("重试", action: retry)
                            .accessibilityIdentifier("page.retry")
                    }
                }
                Spacer()
            } else if isEmpty {
                Spacer()
                VStack(spacing: 8) {
                    Image(systemName: icon).font(.largeTitle).foregroundColor(.secondary.opacity(0.5))
                    Text(emptyMessage)
                        .foregroundColor(.secondary)
                        .accessibilityIdentifier("page.empty")
                    if let title = emptyActionTitle, let action = onEmptyAction {
                        Button(title, action: action)
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .accessibilityIdentifier("page.emptyAction")
                    }
                }
                Spacer()
            } else {
                content()
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
        }
    }
}
