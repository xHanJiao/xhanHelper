import Combine
import CoreGraphics
import Foundation
import SwiftUI

#if os(iOS)
import UIKit
#else
import AppKit
#endif

/// 图片库来源筛选：三桶单选，服务端过滤（客户端只筛已加载页会漏图）。
enum ImageSourceFilter: String, CaseIterable, Identifiable {
    case all
    case generated
    case uploaded

    var id: String { rawValue }

    var title: String {
        switch self {
        case .all:      return "全部"
        case .generated: return "AI 生成"
        case .uploaded:  return "上传"
        }
    }

    /// 服务端 `source` 参数；「全部」不传。
    var query: String? { self == .all ? nil : rawValue }

    var emptyMessage: String {
        switch self {
        case .all:       return "暂无图片。上传的图片，以及在对话中发送的图片，都会显示在这里。"
        case .generated: return "没有 AI 生成的图片。"
        case .uploaded:  return "还没有上传的图片。"
        }
    }
}

/// 图片库（右侧栏「图片」页）：分页列表 + 缩略图缓存 + 删除。
///
/// 缩略图**不复用 `AttachmentImageLoader`**：那边存的是全尺寸解码图、会话内不回收，
/// 一页 50 张 2048px 解码就是几百 MB（它服务的是消息里几张图和点开的大图）。
/// 这里按 id 拉字节后立刻降到 256px 再存，条目数封顶。
@MainActor
final class ImageViewModel: ObservableObject {
    @Published private(set) var items: [ImageAssetSummary] = []
    /// 256px 缩略图（按 id），网格渲染前先查这个
    @Published private(set) var thumbs: [String: PlatformImage] = [:]
    /// 终局失败（404 / 解码不出）：显示破图占位，不再重试。网络抖动不记
    @Published private(set) var failed: Set<String> = []
    @Published var isLoading = false
    @Published var errorMessage: String?
    /// 从图片库直接上传中（禁用上传按钮 + 显示进度）
    @Published private(set) var isUploading = false
    /// 来源筛选（默认「全部」）；切换会清空列表重拉第一页
    @Published private(set) var filter: ImageSourceFilter = .all

    /// 多选管理态（对齐文档列表：页头换成选择工具条）
    @Published var isSelecting = false
    @Published var selectedIDs: Set<String> = []
    /// 批量删除进行中（防重入 + 禁用工具条按钮）
    @Published private(set) var isDeleting = false

    /// 轮末拉到、但用户不在顶部时暂存的新图；点 pill 才合入（绝不整表替换）
    @Published private(set) var pendingNewest: [ImageAssetSummary] = []
    /// 点 pill 合并后 +1；列表据此滚回顶部（重复点击也能再次触发）
    @Published private(set) var scrollToTopToken = 0

    /// 列表当前是否在顶部（由 `ImageListView` 的滚动几何维护）。
    /// 刷新时读它决定「直接合并」还是「只出 pill」。
    var isAtTop = true

    private static let pageSize = 50
    private static let thumbMaxPixel = 256
    /// ponytail: 超上限按插入序丢最旧的。真要精细内存回收再上 NSCache/LRU
    private static let thumbCap = 300

    private let apiClient: APIClient
    /// 服务端分页游标：按**回包条数**单调推进，不跟 `items.count` 走
    /// （轮末插到顶部会让 offset 平移，靠 id 去重吸重叠，游标不能因此不动）
    private var nextOffset = 0
    private var hasMore = true
    private var loadingThumbs: Set<String> = []
    private var isRefreshingNewest = false
    /// 筛选切换 +1：在途请求回包时对不上就丢弃，避免旧来源的图混进新列表
    private var generation = 0
    /// 缩略图下载/解码并发上限：一屏 40 张不能同时打网络 + 解码。
    /// 复用「选图即传」的并发闸（已经过 swift test），只是这里限的是下载。
    private let thumbLimiter = ImageUploadLimiter(limit: 4)

    init(apiClient: APIClient) {
        self.apiClient = apiClient
    }

    /// 切换来源筛选：清空已加载列表、回顶、按新来源重拉第一页。
    func setFilter(_ newFilter: ImageSourceFilter) async {
        guard newFilter != filter else { return }
        filter = newFilter
        generation += 1
        exitSelection()
        items = []
        pendingNewest = []
        nextOffset = 0
        hasMore = true
        await load()
    }

    func load() async {
        let gen = generation
        let source = filter.query
        isLoading = true
        hasMore = true
        // 重进页面时给上次失败的图再来一次（服务端可能已把脏记录清掉，列表里就不再有它们）
        failed.removeAll()
        do {
            let resp = try await apiClient.listImages(limit: Self.pageSize, source: source)
            guard gen == generation else { return }
            items = resp.items
            nextOffset = resp.items.count
            // 全量重拉已包含最新一页，暂存的新图没有意义了
            pendingNewest = []
            hasMore = nextOffset < resp.total
            errorMessage = nil
        } catch {
            guard gen == generation else { return }
            LogBuffer.shared.error("ImageViewModel.load: \(error)")
            errorMessage = error.localizedDescription
        }
        isLoading = false
    }

    func loadMore() async {
        guard hasMore, !isLoading else { return }
        let gen = generation
        let source = filter.query
        isLoading = true
        let offset = nextOffset
        do {
            let resp = try await apiClient.listImages(limit: Self.pageSize, offset: offset, source: source)
            guard gen == generation else { return }
            // 按 id 去重：顶部增量合并会平移服务端 offset，翻页可能重取到已显示的图
            let known = Set(items.map(\.id))
            items.append(contentsOf: resp.items.filter { !known.contains($0.id) })
            nextOffset = offset + resp.items.count
            hasMore = !resp.items.isEmpty && nextOffset < resp.total
        } catch {
            guard gen == generation else { return }
            LogBuffer.shared.error("ImageViewModel.loadMore: \(error)")
            errorMessage = error.localizedDescription
        }
        isLoading = false
    }

    /// 轮末增量：只拉第一页，按 id 找出新图。
    /// 顶部/空列表 → 直接合到最前；否则暂存并等用户点 pill（列表和滚动都不动）。
    /// 失败只记日志：下一轮结束或用户手动刷新再试。
    func refreshNewest() async {
        guard !isRefreshingNewest else { return }
        isRefreshingNewest = true
        defer { isRefreshingNewest = false }
        let gen = generation
        let source = filter.query
        do {
            let resp = try await apiClient.listImages(limit: Self.pageSize, source: source)
            guard gen == generation else { return }
            let fresh = FreshItemsMerge.unseen(resp.items, existing: items)
            // 空列表即使 isAtTop 还是 false（滚动视图已被空态拆掉）也直接合入
            if isAtTop || items.isEmpty {
                if !fresh.isEmpty {
                    items = FreshItemsMerge.merged(new: fresh, into: items)
                }
                pendingNewest = []
            } else {
                pendingNewest = fresh
            }
        } catch {
            LogBuffer.shared.error("ImageViewModel.refreshNewest: \(error)")
        }
    }

    /// 点「N 张新图片」：把暂存的新图合到最前，并请求列表滚回顶部。
    func applyPendingNewest() {
        guard !pendingNewest.isEmpty else { return }
        items = FreshItemsMerge.merged(new: pendingNewest, into: items)
        pendingNewest = []
        scrollToTopToken += 1
    }

    /// 拉一张缩略图（幂等，格子进入视野时调）。404 / 解码失败记为终局，显示破图占位；
    /// 其余（网络抖动）只记日志、留占位，重进页面会再试
    func loadThumb(_ id: String) {
        guard thumbs[id] == nil, !failed.contains(id), !loadingThumbs.contains(id) else { return }
        loadingThumbs.insert(id)
        Task {
            await thumbLimiter.acquire()
            defer { thumbLimiter.release() }
            defer { loadingThumbs.remove(id) }
            do {
                let data = try await fetchThumbData(id: id)
                guard let cg = ImageCompressor.thumbnail(data, maxPixel: Self.thumbMaxPixel) else {
                    failed.insert(id)
                    return
                }
                store(thumb: cg, id: id)
            } catch {
                LogBuffer.shared.error("ImageViewModel.loadThumb \(id.prefix(8)): \(error)")
                if (error as NSError).code == 404 { failed.insert(id) }
            }
        }
    }

    /// `thumb=1` 的失败（超大图 / 解码失败）与记录不存在都会回 404；前者原图还在，
    /// 回退原图再判一次终局，避免图片面板和首页缩略图永久破图。
    /// 同时带 fit=1：老后端不认识 thumb，会按 fit=1 返回 1600，不会退化成原图。
    private func fetchThumbData(id: String) async throws -> Data {
        do {
            return try await apiClient.fetchImageData(id: id, fit: true, thumb: true)
        } catch let error as NSError where error.code == 404 {
            LogBuffer.shared.diag("ImageViewModel.loadThumb \(id.prefix(8)): thumb 404，回退原图")
            return try await apiClient.fetchImageData(id: id)
        }
    }

    private func store(thumb cg: CGImage, id: String) {
        #if os(iOS)
        thumbs[id] = UIImage(cgImage: cg)
        #else
        thumbs[id] = NSImage(cgImage: cg, size: NSSize(width: cg.width, height: cg.height))
        #endif
        if thumbs.count > Self.thumbCap, let oldest = thumbs.keys.first(where: { $0 != id }) {
            thumbs.removeValue(forKey: oldest)
        }
    }

    /// 从图片库直接上传若干图片（压缩后走现有上传接口），完成后刷新列表。
    /// 文件选择器给的 URL 需要 security-scoped 访问（沙盒）。
    func upload(urls: [URL]) async {
        guard !urls.isEmpty, !isUploading else { return }
        isUploading = true
        defer { isUploading = false }
        var uploaded = 0
        let total = urls.count
        for url in urls {
            let scoped = url.startAccessingSecurityScopedResource()
            defer { if scoped { url.stopAccessingSecurityScopedResource() } }
            do {
                // 读盘 + 压缩都丢到后台：Data(contentsOf:) 是同步 IO，大图放主线程会卡 UI
                let data = try await Task.detached {
                    let raw = try Data(contentsOf: url)
                    return ImageCompressor.shrink(raw) ?? raw
                }.value
                _ = try await apiClient.uploadImage(data, filename: url.lastPathComponent)
                uploaded += 1
            } catch {
                LogBuffer.shared.error("ImageViewModel.upload \(url.lastPathComponent): \(error)")
            }
        }
        if uploaded > 0 {
            ToastCenter.shared.show(uploaded == total
                ? "已上传 \(uploaded) 张"
                : "已上传 \(uploaded)/\(total) 张，其余失败")
            await load()
            NotificationCenter.default.post(name: .imagesChanged, object: nil)
        } else {
            ToastCenter.shared.show("图片上传失败")
        }
    }

    /// 删除（服务端删记录 + 文件）。失败回滚并报错。
    func delete(id: String) async {
        guard let removed = items.first(where: { $0.id == id }) else { return }
        withAnimation { items.removeAll { $0.id == id } }
        forgetCaches([id])
        do {
            try await apiClient.deleteImage(id: id)
            // 服务端后续行整体前移，游标跟着退一格，否则下一次翻页会跳过一张
            nextOffset = FreshItemsMerge.rewind(offset: nextOffset, deletedCount: 1)
            NotificationCenter.default.post(name: .imagesChanged, object: nil)
        } catch {
            LogBuffer.shared.error("ImageViewModel.delete: \(error)")
            withAnimation { items.append(removed) }
            errorMessage = error.localizedDescription
        }
    }

    /// 已删的图不能再从缓存里显示在消息中（大图缓存 + 缩略图）。
    private func forgetCaches(_ ids: some Sequence<String>) {
        for id in ids {
            AttachmentImageLoader.shared.forget(id: id)
            thumbs.removeValue(forKey: id)
        }
    }

    // MARK: - 多选

    func enterSelection() {
        selectedIDs.removeAll()
        isSelecting = true
    }

    func exitSelection() {
        isSelecting = false
        selectedIDs.removeAll()
    }

    func toggleSelection(_ id: String) {
        if selectedIDs.contains(id) {
            selectedIDs.remove(id)
        } else {
            selectedIDs.insert(id)
        }
    }

    /// 全选当前已加载的图（不额外拉全库）。
    func selectAll() {
        selectedIDs = Set(items.map(\.id))
    }

    /// 批量删除所选：循环单张接口（个人规模够用，量大再上批量端点）。
    /// 404 视为已删；非 404 失败的服务端没删掉，留在列表里（别假装成功）。
    /// 全成功弹一次「已删除 N 张」，否则「已删除 x/N 张，其余失败」。
    func deleteSelected() async {
        guard !isDeleting else { return }
        let ids = selectedIDs
        guard !ids.isEmpty else { return }
        isDeleting = true
        defer { isDeleting = false }

        var deleted = Set<String>()
        for id in ids {
            do {
                try await apiClient.deleteImage(id: id)
                deleted.insert(id)
            } catch {
                if (error as NSError).code == 404 {
                    deleted.insert(id) // 已不存在 = 删成功
                } else {
                    LogBuffer.shared.error("ImageViewModel.deleteSelected(\(id)): \(error)")
                }
            }
        }
        withAnimation { items.removeAll { deleted.contains($0.id) } }
        forgetCaches(deleted)
        if !deleted.isEmpty {
            // 404 也计入 deleted：服务端行已不在，后续 offset 同样前移
            nextOffset = FreshItemsMerge.rewind(offset: nextOffset, deletedCount: deleted.count)
            NotificationCenter.default.post(name: .imagesChanged, object: nil)
        }
        selectedIDs.removeAll()
        isSelecting = false
        ToastCenter.shared.show(deleted.count == ids.count
            ? "已删除 \(deleted.count) 张"
            : "已删除 \(deleted.count)/\(ids.count) 张，其余失败")
    }
}
