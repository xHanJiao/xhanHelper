import SwiftUI

struct PersonListView: View {
    @ObservedObject var viewModel: PersonViewModel
    @State private var selectedPersonID: String?
    @State private var detailRefreshToken = UUID()

    var body: some View {
        PageContainer(
            title: "人物",
            icon: "person.2",
            isLoading: viewModel.isLoading,
            errorMessage: viewModel.errorMessage,
            isEmpty: viewModel.people.isEmpty && !viewModel.isLoading,
            emptyMessage: "还没有人物卡，在聊天里介绍一个人试试",
            onRetry: { Task { await viewModel.load() } }
        ) {
            CardGridView(
                items: viewModel.people,
                maxColumns: 3,
                minCardWidth: 260,
                onLoadMore: { await viewModel.loadMore() }
            ) { person in
                PersonCardView(person: person) {
                    selectedPersonID = person.id
                }
            }
        }
        .task {
            await viewModel.load()
            consumePendingOpenPerson()
        }
        .onChange(of: viewModel.pendingOpenPerson, initial: true) { _, id in
            guard id != nil else { return }
            consumePendingOpenPerson()
        }
        .overlay {
            if let id = selectedPersonID {
                PersonDetailOverlay(personID: id, viewModel: viewModel, onClose: { selectedPersonID = nil })
                    .id(detailRefreshToken)
            }
        }
    }

    private func consumePendingOpenPerson() {
        guard let id = viewModel.pendingOpenPerson else { return }
        viewModel.pendingOpenPerson = nil
        // 换 token 强制重挂 overay：同一人已打开时点聊天卡也要重新拉详情。
        detailRefreshToken = UUID()
        selectedPersonID = id
    }
}
