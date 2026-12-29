import Combine
import Foundation

/// 聊天卡片 → 右栏面板的导航协调器。
///
/// 账单卡只开列表面板；记忆卡要先按 id 拉最新记忆，再让记忆面板弹出详情。
/// 面板内容由 `RightSidebarContentFactory` 建一次，视图里拿不到外部参数，
/// 所以走共享的 `MemoryViewModel.pendingOpenMemory` 把「要打开哪一条」交给列表消费。
@MainActor
final class SidebarEntryCoordinator: ObservableObject {
    static let shared = SidebarEntryCoordinator()

    weak var rightSidebar: RightSidebarManager?
    weak var memoryVM: MemoryViewModel?
    weak var personVM: PersonViewModel?

    private var baseURL = ""
    private var token = ""

    private init() {}

    func configure(baseURL: String, token: String) {
        self.baseURL = baseURL
        self.token = token
    }

    func openPanel(_ panel: BrowsePanel) {
        guard let rightSidebar else {
            let msg = "SidebarEntryCoordinator.rightSidebar 未注入（ContentView.onAppear 接线 bug）"
            LogBuffer.shared.error(msg)
            assertionFailure(msg)
            return
        }
        rightSidebar.isOpen = true
        rightSidebar.openPanel(panel)
    }

    func openPerson(id: String) {
        guard let rightSidebar, let personVM else {
            let msg = "SidebarEntryCoordinator 未注入 rightSidebar/personVM（ContentView.onAppear 接线 bug）"
            LogBuffer.shared.error(msg)
            assertionFailure(msg)
            return
        }
        personVM.pendingOpenPerson = id
        rightSidebar.isOpen = true
        rightSidebar.openPanel(.people)
    }

    func openMemory(id: String) {
        guard let rightSidebar, let memoryVM else {
            let msg = "SidebarEntryCoordinator 未注入 rightSidebar/memoryVM（ContentView.onAppear 接线 bug）"
            LogBuffer.shared.error(msg)
            assertionFailure(msg)
            return
        }
        Task { @MainActor in
            do {
                guard let memory = try await APIClient(baseURL: baseURL, token: token)
                    .batchGetMemories(ids: [id]).first
                else {
                    ToastCenter.shared.show("这条记忆已被合并或删除")
                    return
                }
                memoryVM.showCloudMode = false
                memoryVM.pendingOpenMemory = memory
                rightSidebar.isOpen = true
                rightSidebar.openPanel(.memories)
            } catch {
                LogBuffer.shared.error("SidebarEntryCoordinator.openMemory: \(error)")
                ToastCenter.shared.show("打不开记忆：\(error.localizedDescription)")
            }
        }
    }
}
