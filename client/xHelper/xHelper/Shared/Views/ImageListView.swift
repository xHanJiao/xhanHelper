import SwiftUI

/// 图片库网格（右侧栏「图片」页）：缩略图 + 来源/体积 + 描述 + 删除 + 点击预览大图。
/// 上传在顶栏胶囊里的 `tab-upload`（由 `PanelTabView` 接管文件选择），页内不再有第二条工具条。
struct ImageListView: View {
    @ObservedObject var viewModel: ImageViewModel
    let baseURL: String
    let token: String

    /// 待确认删除的图（只有"删了会裂图"的才走确认）
    @State private var pendingDelete: ImageAssetSummary?

    private static let thumbMinWidth: CGFloat = 150
    /// 「点 pill 回顶」的锚点
    private static let gridTopID = "image.grid.top"

    var body: some View {
        VStack(spacing: 0) {
            filterBar
            PageContainer(
                title: "图片",
                icon: "photo.on.rectangle.angled",
                // 只有首屏空列表才整页转圈：翻页别把已显示的图换成 spinner
                isLoading: viewModel.isLoading && viewModel.items.isEmpty,
                errorMessage: viewModel.errorMessage,
                isEmpty: viewModel.items.isEmpty && !viewModel.isLoading,
                emptyMessage: viewModel.filter.emptyMessage,
                emptyActionTitle: viewModel.filter == .all ? nil : "显示全部",
                onEmptyAction: { Task { await viewModel.setFilter(.all) } },
                onRetry: { Task { await viewModel.load() } }
            ) {
                grid
            }
        }
        .task {
            // 面板重挂 = 从顶部开始：重置滚动判定，避免上次的 false 卡住自动合并
            viewModel.isAtTop = true
            await viewModel.load()
        }
        .alert("删除这张图片？", isPresented: isConfirming, presenting: pendingDelete) { item in
            Button("删除", role: .destructive) { Task { await viewModel.delete(id: item.id) } }
            Button("取消", role: .cancel) {}
        } message: { item in
            Text(confirmMessage(item))
        }
    }

    /// 来源筛选条：内容区常驻（空态也在），顶栏胶囊只放动作。
    /// 选中态实心 accent：状态一眼可见，不依赖菜单展开。
    private var filterBar: some View {
        HStack(spacing: 6) {
            ForEach(ImageSourceFilter.allCases) { filter in
                filterChip(filter)
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
    }

    private func filterChip(_ filter: ImageSourceFilter) -> some View {
        let selected = viewModel.filter == filter
        return Button {
            Task { await viewModel.setFilter(filter) }
        } label: {
            Text(filter.title)
                .font(.system(size: 12, weight: selected ? .semibold : .regular))
                .foregroundStyle(selected ? Color("chatBackground") : Color.secondary)
                .padding(.horizontal, 10)
                .padding(.vertical, 3)
                .background {
                    if selected {
                        Capsule().fill(Color("appAccent"))
                    } else {
                        Capsule().strokeBorder(Color.secondary.opacity(0.3))
                    }
                }
                .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("image.filter.\(filter.rawValue)")
    }

    private var isConfirming: Binding<Bool> {
        Binding(get: { pendingDelete != nil }, set: { if !$0 { pendingDelete = nil } })
    }

    private var grid: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVGrid(columns: [GridItem(.adaptive(minimum: Self.thumbMinWidth), spacing: 10)],
                          spacing: 10) {
                    ForEach(viewModel.items) { item in
                        tile(item)
                            .onAppear {
                                viewModel.loadThumb(item.id)
                                if item.id == viewModel.items.last?.id {
                                    Task { await viewModel.loadMore() }
                                }
                            }
                    }
                }
                .id(Self.gridTopID)
                .padding(10)
            }
            // 顶部判定给 ImageViewModel.refreshNewest 用：在顶 → 直接合并；不在顶 → 只出 pill
            .onScrollGeometryChange(for: Bool.self) { geometry in
                geometry.contentOffset.y <= 1
            } action: { _, atTop in
                viewModel.isAtTop = atTop
            }
            // 点「N 张新图片」合入后才回顶；用户手动滚动不会触发
            .onChange(of: viewModel.scrollToTopToken) { _, _ in
                withAnimation(.easeInOut(duration: 0.2)) {
                    proxy.scrollTo(Self.gridTopID, anchor: .top)
                }
            }
        }
    }

    private func tile(_ item: ImageAssetSummary) -> some View {
        let selecting = viewModel.isSelecting
        let selected = viewModel.selectedIDs.contains(item.id)
        return VStack(spacing: 0) {
            // 缩略图：Color.clear 定住格子尺寸，图片只作 overlay（不参与布局）。
            // 宽图 .fill 按高度缩放后宽度会超出格子；直接放进 ZStack 时 clipped 裁不掉，
            // 会盖住左右邻居（真机踩过）。overlay 里多出来的部分由 clipped 正常裁掉。
            Color.clear
                .overlay {
                    if let thumb = viewModel.thumbs[item.id] {
                        Image(platformImage: thumb)
                            .resizable()
                            .aspectRatio(contentMode: .fill)
                    } else if viewModel.failed.contains(item.id) {
                        // 记录在、文件已被清理：破图占位，别一直转圈
                        Image(systemName: "photo.badge.exclamationmark")
                            .font(.system(size: 22))
                            .foregroundStyle(.secondary)
                    } else {
                        ProgressView().controlSize(.small)
                    }
                }
                .frame(height: 110)
                .frame(maxWidth: .infinity)
                .background(.quaternary.opacity(0.3))
                .clipped()
                // 独立的预览/多选按钮：整格 VStack 上挂 identifier 会把子元素（删除按钮）
                // 的 identifier 全部覆盖成同一个，测试就点不到删除。透明按钮只覆盖缩略图区。
                .overlay {
                    Button {
                        if selecting {
                            viewModel.toggleSelection(item.id)
                        } else {
                            presentPreview(item)
                        }
                    } label: {
                        Color.clear
                    }
                    .buttonStyle(.plain)
                    .help("预览")
                    .accessibilityLabel("预览图片")
                    .accessibilityIdentifier("image.open.\(item.id)")
                }
                .overlay(alignment: .topTrailing) {
                    if selecting {
                        CardSelectionBadge(isSelected: selected)
                    } else {
                        deleteButton(item)
                    }
                }

            HStack(spacing: 4) {
                Text(sourceLabel(item.source))
                    .font(.system(size: 10, weight: .medium))
                if item.referenced {
                    Text("使用中")
                        .font(.system(size: 9))
                        .padding(.horizontal, 4)
                        .padding(.vertical, 1)
                        .background(Color.orange.opacity(0.2), in: Capsule())
                }
                Spacer(minLength: 0)
                Text(byteText(item.bytes))
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
                    // UI 回归门按 identifier 等新图自动出现（文本还可能撞车，不能只靠 wait_text）
                    .accessibilityIdentifier("image.tile.\(item.id)")
            }
            .padding(.horizontal, 6)
            .padding(.vertical, 4)

            // 固定两行描述位：没描述的图（生成图常见）若不留白，整格会矮 32pt，
            // LazyVGrid 同行内垂直居中 → 整张卡片看起来下沉错位（docs/bugs/090）。
            Text(item.description ?? "")
                .font(.system(size: 10))
                .foregroundColor(.secondary)
                .lineLimit(2)
                .multilineTextAlignment(.leading)
                .frame(maxWidth: .infinity, alignment: .leading)
                .frame(height: 26, alignment: .topLeading)   // 10pt 字号两行 = 26
                .padding(.horizontal, 6)
                .padding(.bottom, 6)
        }
        .background(.quaternary.opacity(0.18), in: RoundedRectangle(cornerRadius: 8))
        .contentShape(Rectangle())
        .onTapGesture {
            if selecting {
                viewModel.toggleSelection(item.id)
            } else {
                presentPreview(item)
            }
        }
        .help(helpText(item))
    }

    private func deleteButton(_ item: ImageAssetSummary) -> some View {
        Button {
            if needsConfirm(item) {
                pendingDelete = item
            } else {
                Task { await viewModel.delete(id: item.id) }
            }
        } label: {
            Image(systemName: "xmark.circle.fill")
                .font(.system(size: 14))
                .foregroundStyle(.white, .black.opacity(0.45))
        }
        .buttonStyle(.plain)
        .padding(4)
        .help("删除")
        .accessibilityIdentifier("image.delete.\(item.id)")
    }

    /// 大图预览：全尺寸按需拉（只有点开过的图才进共享缓存）
    private func presentPreview(_ item: ImageAssetSummary) {
        AttachmentImageLoader.shared.load(id: item.id, baseURL: baseURL, token: token)
        LightboxCenter.shared.present {
            ImagePreviewOverlay(item: item, baseURL: baseURL, token: token) {
                LightboxCenter.shared.dismiss()
            }
        }
    }

    // MARK: - 文案

    /// 只有"删了会裂图"才确认：被消息引用，或来自聊天以外的来源（文档/网页/本地）
    private func needsConfirm(_ item: ImageAssetSummary) -> Bool {
        item.referenced || item.source != "chat"
    }

    private func confirmMessage(_ item: ImageAssetSummary) -> String {
        if item.referenced {
            return "删除后，引用这张图片的消息会显示为空白。"
        }
        return "删除后，正在使用这张图片的内容会显示为空白。"
    }

    private func sourceLabel(_ source: String) -> String {
        SidebarHomeFormat.imageSourceLabel(source)
    }

    private func byteText(_ bytes: Int64) -> String {
        ByteCountFormatter.string(fromByteCount: bytes, countStyle: .file)
    }

    private func helpText(_ item: ImageAssetSummary) -> String {
        var parts = [sourceLabel(item.source), byteText(item.bytes), String(item.createdAt.prefix(10))]
        if item.referenced { parts.append("已被消息引用") }
        if viewModel.failed.contains(item.id) { parts.append("文件已丢失（等待自动清理）") }
        parts.append(item.hasFileId ? "已传 DeepSeek" : "未传 DeepSeek")
        parts.append(item.mime)
        return parts.joined(separator: " · ")
    }
}

/// 预览浮层内容：等共享缓存里的大图到位（`load` 在打开时已经发起）。
/// 非 private：首页图片卡点行也复用同一份预览。
struct ImagePreviewOverlay: View {
    let item: ImageAssetSummary
    let baseURL: String
    let token: String
    let onClose: () -> Void

    @ObservedObject private var loader = AttachmentImageLoader.shared

    var body: some View {
        Group {
            if let image = loader.cached(item.id) {
                AttachmentPreviewView(image: image, summary: item.description, onClose: onClose)
            } else if loader.failed.contains(item.id) {
                Text("图片已被清理")
                    .foregroundStyle(.secondary)
                    .frame(width: 320, height: 240)
            } else {
                ProgressView()
                    .controlSize(.large)
                    .frame(width: 320, height: 240)
            }
        }
        .task(id: item.id) {
            loader.load(id: item.id, baseURL: baseURL, token: token)
        }
    }
}
