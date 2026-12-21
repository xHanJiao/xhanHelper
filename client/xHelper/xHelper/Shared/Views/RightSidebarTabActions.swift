import SwiftUI
import Combine

/// 列表/工具 tab 的顶栏动作（原来散在各面板页头里）。
///
/// 面板内部的可变状态（搜索框、二次确认、回收站批量）留在内容区，这里只放「跨面板同义」的动作：
/// 刷新、多选、导入、导出。具体执行走通知回到 `PanelTabView`，避免把 UI 状态搬进顶栏注册表。
enum SidebarPanelAction: String {
    case refresh
    case multiselect
    case upload
    case exportCSV
    case importBook
    case importDocuments
    case importArtifacts
}

struct SidebarPanelActionEvent {
    let panel: BrowsePanel
    let action: SidebarPanelAction
}

extension Notification.Name {
    static let sidebarPanelAction = Notification.Name("xhan.sidebarPanelAction")
}

enum RightSidebarTabActions {
    /// 注册「列表 tab 动作」组（priority 7：低于浏览器 10 / 文档详情 8 / 灵阅详情 8）。
    @MainActor
    static func register(
        manager: RightSidebarManager,
        documentVM: DocumentViewModel,
        artifactVM: ArtifactViewModel,
        imageVM: ImageViewModel
    ) {
        func post(_ action: SidebarPanelAction) {
            guard let panel = manager.activePanel else { return }
            NotificationCenter.default.post(
                name: .sidebarPanelAction,
                object: SidebarPanelActionEvent(panel: panel, action: action)
            )
        }

        var buttons: [TopBarButton] = [
            TopBarButton(id: "tab-refresh",
                         icon: { "arrow.clockwise" },
                         enabled: { true },
                         action: { post(.refresh) },
                         help: { "刷新" },
                         isRefresh: true),
            TopBarButton(id: "tab-multiselect",
                         icon: { "checkmark.circle" },
                         // 空列表不进多选（原来这三处页头各自 disable）
                         enabled: { !isListEmpty() },
                         action: { post(.multiselect) },
                         help: { "多选管理" },
                         visible: {
                             if manager.activePanel == .documents {
                                 return documentVM.mode == .list
                             }
                             if manager.activePanel == .artifacts {
                                 return artifactVM.mode == .list
                             }
                             return manager.activePanel == .images
                         }),
            // 上传图片：原先在图片页自己的上传条里，挪进胶囊保持顶栏动作一致。
            // 上传中换 hourglass + 禁用；完成后 ImageViewModel.upload 自己 toast + 刷新。
            TopBarButton(id: "tab-upload",
                         icon: { imageVM.isUploading ? "hourglass" : "square.and.arrow.down" },
                         enabled: { !imageVM.isUploading },
                         action: { post(.upload) },
                         help: { imageVM.isUploading ? "正在上传…" : "上传图片" },
                         visible: { manager.activePanel == .images }),
            TopBarButton(id: "tab-export-csv",
                         icon: { "tray.and.arrow.up" },
                         enabled: { true },
                         action: { post(.exportCSV) },
                         help: { "导出 CSV" },
                         visible: { manager.activePanel == .bills }),
        ]

        func isListEmpty() -> Bool {
            switch manager.activePanel {
            case .documents: return documentVM.documents.isEmpty
            case .artifacts: return artifactVM.items.isEmpty
            case .images:    return imageVM.items.isEmpty
            default:         return true
            }
        }

        #if os(macOS)
        buttons.insert(TopBarButton(id: "tab-import-documents",
                                    icon: { "square.and.arrow.down" },
                                    enabled: { true },
                                    action: { post(.importDocuments) },
                                    help: { "导入 Markdown 文档（.md / .markdown，可多选或拖拽）" },
                                    visible: { manager.activePanel == .documents && documentVM.mode == .list }),
                       at: buttons.count - 1)
        buttons.insert(TopBarButton(id: "tab-import-artifacts",
                                    icon: { "square.and.arrow.down" },
                                    enabled: { true },
                                    action: { post(.importArtifacts) },
                                    help: { "导入 HTML 为灵阅页面（.html / .htm，可多选或拖拽）" },
                                    visible: { manager.activePanel == .artifacts && artifactVM.mode == .list }),
                       at: buttons.count - 1)
        buttons.insert(TopBarButton(id: "tab-import-book",
                                    icon: { BookViewModel.shared.isImporting ? "hourglass" : "tray.and.arrow.down" },
                                    enabled: { !BookViewModel.shared.isImporting },
                                    action: { post(.importBook) },
                                    help: { BookViewModel.shared.isImporting ? "正在导入…" : "导入 EPUB" },
                                    visible: { manager.activePanel == .books }),
                       at: buttons.count - 1)
        #endif

        TopBarRegistry.shared.register(TopBarGroup(
            id: "tab-actions",
            slot: .center,
            priority: 7,
            buttons: buttons,
            visible: { manager.isOpen && manager.activePanel != nil },
            autoOverflow: true
        ))
    }
}
