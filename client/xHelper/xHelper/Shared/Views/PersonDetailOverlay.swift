import SwiftUI

struct PersonDetailOverlay: View {
    let personID: String
    @ObservedObject var viewModel: PersonViewModel
    let onClose: () -> Void

    var body: some View {
        ZStack {
            Color.black.opacity(0.2)
                .ignoresSafeArea()
                .onTapGesture { onClose() }

            DetailSheet(onClose: onClose) {
                if let detail = viewModel.detail, detail.id == personID {
                    PersonDetailContent(
                        detail: detail,
                        isLoadingMoreFacts: viewModel.isLoadingMoreFacts,
                        factsMoreError: viewModel.factsMoreError,
                        onLoadMoreFacts: { Task { await viewModel.loadMoreFacts(id: personID) } }
                    )
                } else if viewModel.isLoadingDetail {
                    ProgressView()
                } else if let error = viewModel.detailErrorMessage {
                    VStack(alignment: .leading, spacing: 8) {
                        Text("详情加载失败：\(error)")
                            .font(.system(size: FontSizeManager.shared.scaledSize * 0.94))
                            .foregroundColor(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        Button("重试") {
                            Task { await viewModel.loadDetail(id: personID) }
                        }
                    }
                } else {
                    ProgressView()
                }
            }
            .frame(minWidth: 400, maxWidth: 700)
            .clipShape(RoundedRectangle(cornerRadius: 16))
            .padding(40)
            .transition(.opacity.combined(with: .scale(0.95)))
        }
        .animation(.easeOut(duration: 0.2), value: personID)
        .task(id: personID) { await viewModel.loadDetail(id: personID) }
    }
}
