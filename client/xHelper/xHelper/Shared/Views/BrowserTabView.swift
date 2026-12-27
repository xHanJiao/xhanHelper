import SwiftUI
import WebKit

struct BrowserTabView: View {
    /// 只认内核协议（`BrowserPage`）：WK 与 CEF 走同一份地址栏/工具栏。
    let page: BrowserPage
    /// 落地页还没 commit 时是否自动把焦点给地址栏（仅空白页需要；换引擎重建的页面传 false）
    var autoFocusAddressBar: Bool = true
    let onSetupErrorBinding: ((_ onError: @escaping (String) -> Void) -> Void)?
    @State private var urlText = ""
    @State private var isLoading = false
    @State private var progress: Double = 0
    @State private var currentURL: URL?
    @State private var canGoBack = false
    @State private var canGoForward = false
    @State private var isHovered = false
    /// 页面状态订阅（切走时撤销，避免 TabSession 与面板双份残留在旧视图上）
    @State private var stateToken: UUID?
    @State private var loadError: String?
    /// 换引擎提示条：当前显示的是哪个 host（nil = 不显示）
    @State private var videoHintHost: String?
    /// 本 tab 会话里已经提示/关掉过的 host（同一页别再弹第二遍）
    @State private var videoHintSeen: Set<String> = []
    /// 媒体检测第 2/3 层的提示文案（页面自己报了"播不了"），nil = 不显示
    @State private var mediaHintNote: String?
    /// 弹这条提示时所在的 host：换站/换页就收起，别把 A 站的结论带到 B 站
    @State private var mediaHintHost: String?
    @State private var suggestions: [URLSuggestion] = []
    @State private var selectedSuggestion = -1
    @State private var showSuggestions = false
    @State private var suppressSuggestions = false
    @State private var didNavigateSelection = false
    /// CEF 页面 HTML5 全屏期间视图被搬到主窗口覆盖层：容器不能把它抢回侧栏。
    @State private var pageIsFullscreen = false
    @FocusState private var urlFocused: Bool
    @FocusState private var findFocused: Bool
    @ObservedObject private var findCoordinator = BrowserFindCoordinator.shared
    @ObservedObject private var downloadStore = DownloadHistoryStore.shared
    @ObservedObject private var bookmarkStore = BookmarkStore.shared
    @ObservedObject private var historyStore = HistoryStore.shared
    @ObservedObject private var bookmarksBarState = BookmarksBarState.shared

    /// 地址栏建议条目：历史与收藏合并，物理存储各自在 history.json / bookmarks.json，这里只是内存快照。
    fileprivate struct URLSuggestion: Identifiable, Equatable {
        let id: UUID
        let title: String
        let url: String
        let host: String
        let isBookmark: Bool
        let historyID: UUID?
        let bookmarkID: UUID?
    }

    var body: some View {
        VStack(spacing: 0) {
            toolbar
            if bookmarksBarState.isVisible {
                BookmarksBarView(page: page)
                Divider()
            }
            if isLoading && progress > 0 && progress < 1 {
                ProgressView(value: progress)
                    .progressViewStyle(.linear)
                    .tint(XHColor.appAccent)
                    .frame(height: 2)
                    .padding(.horizontal, 8)
            }
            Divider()
            if findCoordinator.isPresented {
                findBar
                Divider()
            }
            // 浏览器内确认条：仅内部确认（有下载时关标签、用户点链接下载）。
            // agent 操作可见性与 L3 工具确认均已移入聊天栏，此处不再放活动指示条（避免挤压页面）。
            BrowserAgentConfirmBar()
            engineNoticeBar
            if downloadStore.records.contains(where: { $0.state == .downloading }) {
                downloadsBar
                Divider()
            }
            if let error = loadError {
                BrowserErrorPageView(
                    url: urlText.isEmpty ? (page.url?.absoluteString ?? "") : urlText,
                    error: error,
                    onRetry: { page.reload() }
                )
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                BrowserWebView(page: page, isPageFullscreen: pageIsFullscreen)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .clipped()
            }
        }
        .onAppear {
            // 重置浏览器字段焦点标志（防旧 tab 残留；FocusState 初始 false 不触发 onChange）
            BrowserFocus.isUrlFieldFocused = false
            BrowserFocus.isFindFieldFocused = false
            syncPageState()
            onSetupErrorBinding?({ msg in
                loadError = msg
            })
            stateToken = page.stateObservers.add { syncPageState() }
            // 页内查找按内核协议接（WK 报命中与否、CEF 报命中数）
            findCoordinator.attach(page)
            // 新标签页自动聚焦地址栏
            if autoFocusAddressBar, page.url == nil || Self.isLocalPlaceholder(page.url) {
                DispatchQueue.main.async { urlFocused = true }
            }
        }
        .onChange(of: urlFocused) { _, focused in
            BrowserFocus.isUrlFieldFocused = focused
            if !focused { hideSuggestions() }
        }
        .onChange(of: urlText) { _, new in
            updateSuggestions(for: new)
        }
        .onChange(of: findFocused) { _, focused in
            BrowserFocus.isFindFieldFocused = focused
        }
        .onChange(of: findCoordinator.isPresented) { _, presented in
            if presented { findFocused = true }
        }
        .onChange(of: isLoading) { _, loading in
            if loading { loadError = nil }
        }
        .onDisappear {
            BrowserFocus.isUrlFieldFocused = false
            BrowserFocus.isFindFieldFocused = false
            if let stateToken { page.stateObservers.remove(stateToken) }
            stateToken = nil
        }
    }

    private var toolbar: some View {
        VStack(spacing: 0) {
            addressBarRow
            if showSuggestions && !suggestions.isEmpty {
                suggestionList
            }
        }
        // 显式直角 Rectangle：隔离外层卡片 clipShape 圆角对材质的渲染影响（地址栏保持直角）
        .background(Rectangle().fill(.ultraThinMaterial))
    }

    private var addressBarRow: some View {
        HStack(spacing: 6) {
            // 后退 / 前进
            Button {
                page.goBack()
            } label: {
                Image(systemName: "chevron.left")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.plain)
            .disabled(!canGoBack)
            .opacity(canGoBack ? 1 : 0.3)
            .help("后退")
            .accessibilityIdentifier("browser.back")

            Button {
                page.goForward()
            } label: {
                Image(systemName: "chevron.right")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.plain)
            .disabled(!canGoForward)
            .opacity(canGoForward ? 1 : 0.3)
            .help("前进")
            .accessibilityIdentifier("browser.forward")

            // 加载中显示停止，否则刷新（放在 < > 右边）
            Button {
                if isLoading {
                    page.stopLoading()
                } else {
                    page.reload()
                }
            } label: {
                Image(systemName: isLoading ? "xmark" : "arrow.clockwise")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundColor(.secondary)
            }
            .buttonStyle(.plain)
            .help(isLoading ? "停止" : "重新加载")
            .accessibilityIdentifier("browser.reload")

            securityIndicator

            TextField("输入网址或搜索", text: $urlText)
                .textFieldStyle(.plain)
                .accessibilityIdentifier("browser.addressBar")
                .font(.system(size: 12))
                .focused($urlFocused)
                .onSubmit { navigateToURL() }
                .onKeyPress(.downArrow, phases: .down) { _ in moveSuggestionSelection(1) }
                .onKeyPress(.upArrow, phases: .down) { _ in moveSuggestionSelection(-1) }
                .onKeyPress(.return, phases: .down) { keyPress in
                    #if os(macOS)
                    // 输入法组词中回车是确认拼音，放行给输入法
                    if (NSApp.keyWindow?.firstResponder?.value(forKey: "hasMarkedText") as? Bool) == true {
                        return .ignored
                    }
                    #endif
                    return showSuggestions && didNavigateSelection ? acceptSuggestionFromKeyboard() : .ignored
                }
                .onKeyPress(.tab, phases: .down) { _ in acceptSuggestionFromKeyboard() }
                .onKeyPress(.escape, phases: .down) { _ in handleEscapeKey() }

            mediaPanelButton
            bookmarkButton
            if page.isIncognito {
                Image(systemName: "eyeglasses")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundColor(XHColor.appAccent)
                    .frame(width: 22, height: 22)
                    .help("无痕模式")
                    .accessibilityIdentifier("browser.incognitoIndicator")
            }
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 6)
    }

    /// 本页资源（媒体下载面板）：捕获当前页 webView 打开侧栏「本页资源」tab。
    /// 仅 http(s) 页面可用；每次点击都重新绑定来源页并重扫。
    private var mediaPanelButton: some View {
        Button {
            guard let webView = page.wkWebView else { return }
            BrowserToolProvider.shared.rightSidebar?.openMediaPanel(sourceWebView: webView)
        } label: {
            Image(systemName: "photo.on.rectangle.angled")
                .font(.system(size: 12))
                .foregroundColor(.secondary)
                .frame(width: 22, height: 22)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("browser.mediaPanel")
        // 媒体面板只认 WK 会话（Cookie/媒体嗅探都走 WK），CEF 标签暂不提供
        .disabled(currentPageURL() == nil || page.wkWebView == nil)
        .opacity(currentPageURL() == nil || page.wkWebView == nil ? 0.3 : 1)
        .help(page.wkWebView == nil ? "本页资源仅兼容引擎可用" : "本页媒体资源（视频/图片下载）")
    }

    /// 换引擎提示条（§9.2.3）：
    /// - CEF 标签落到视频白名单域名（仅 videoWhitelistEnabled = true 的回滚场景）→ 「此站的视频需要兼容模式」+ 一键换（D16：留在原引擎、不自动切）；
    /// - 主引擎起不来（缺 framework / 初始化失败）→ 常驻「当前为兼容模式」横幅（§9.2.5 的启动降级）。
    ///
    /// 提示频率由 `EngineHintGate` 控（同站 24h 最多 2 次）；用户已经在偏好表里选过的站不再提示。
    @ViewBuilder
    private var engineNoticeBar: some View {
        if videoHintHost != nil || mediaHintNote != nil {
            noticeBar(
                icon: "play.slash",
                text: mediaHintNote ?? "此站的视频建议用兼容模式打开",
                actionTitle: "用兼容模式打开",
                action: {
                    guard let url = page.url else { return }
                    // 一次性兜底：只在这次打开兼容引擎，不写站点偏好（设置/地址栏的常规划换入口已删）。
                    BrowserToolProvider.shared.openURL(url, engine: .compat, incognito: page.isIncognito)
                },
                onClose: {
                    videoHintHost = nil
                    mediaHintNote = nil
                    mediaHintHost = nil
                }
            )
        } else if page.engine == .compat, BrowserToolProvider.shared.isCefUnavailable {
            noticeBar(
                icon: "exclamationmark.triangle",
                text: "主引擎未启动，当前为兼容模式（原因见 Console 的 [cef]）",
                actionTitle: nil,
                action: nil,
                onClose: nil
            )
        }
    }

    private func noticeBar(icon: String,
                           text: String,
                           actionTitle: String?,
                           action: (() -> Void)?,
                           onClose: (() -> Void)?) -> some View {
        HStack(spacing: 8) {
            Image(systemName: icon)
                .font(.system(size: 11))
            Text(text)
                .font(.system(size: 11))
                .lineLimit(1)
            Spacer(minLength: 4)
            if let actionTitle, let action {
                Button(actionTitle, action: action)
                    .buttonStyle(.plain)
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundColor(XHColor.appAccent)
            }
            if let onClose {
                Button(action: onClose) {
                    Image(systemName: "xmark")
                        .font(.system(size: 10, weight: .semibold))
                }
                .buttonStyle(.plain)
                .foregroundColor(.secondary)
                .help("本次不再提示")
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 5)
        .background(Color.orange.opacity(0.12))
        .overlay(alignment: .bottom) {
            Rectangle().fill(Color.primary.opacity(0.08)).frame(height: 0.5)
        }
    }

    // MARK: - 地址栏建议（历史 + 收藏，前缀匹配，兼容有无协议头）

    /// 建议列表：favicon + 标题 + URL（高亮匹配前缀），悬停显示 X 可单独删除。
    private var suggestionList: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(spacing: 0) {
                    ForEach(Array(suggestions.enumerated()), id: \.element.id) { index, s in
                        SuggestionRow(
                            suggestion: s,
                            isSelected: index == selectedSuggestion,
                            query: urlText,
                            onSelect: { selectSuggestion(at: index) },
                            onDelete: { deleteSuggestion(s) }
                        )
                        .id(s.id)
                    }
                }
                .padding(4)
            }
            .onChange(of: selectedSuggestion) { _, new in
                guard !suggestions.isEmpty, new < suggestions.count else { return }
                withAnimation(.snappy) { proxy.scrollTo(suggestions[new].id, anchor: .center) }
            }
        }
        .accessibilityIdentifier("browser.suggestions")
        .frame(maxHeight: 260)
        // 直角：与地址栏/收藏夹栏保持一致的方形风格
        .background(Rectangle().fill(.regularMaterial))
        .overlay(Rectangle().stroke(Color.primary.opacity(0.08), lineWidth: 0.5))
        .shadow(color: .black.opacity(0.15), radius: 8, y: 3)
        .padding(.horizontal, 8)
        .padding(.bottom, 6)
    }

    /// 逐条删除：历史条目删 history.json，收藏删 bookmarks.json（建议无独立存储，删完即时重算）。
    private func deleteSuggestion(_ s: URLSuggestion) {
        if let hid = s.historyID { historyStore.remove(id: hid) }
        if let bid = s.bookmarkID { bookmarkStore.remove(id: bid) }
        updateSuggestions(for: urlText)
    }

    private func selectSuggestion(at index: Int) {
        guard suggestions.indices.contains(index) else { return }
        urlText = suggestions[index].url
        // 抑制下一次 urlText 变化的建议重算（否则填入完整 URL 后列表又弹出来）
        suppressSuggestions = true
        hideSuggestions()
        navigateToURL()
    }

    private func moveSuggestionSelection(_ delta: Int) -> KeyPress.Result {
        guard showSuggestions, !suggestions.isEmpty else { return .ignored }
        if selectedSuggestion < 0 {
            selectedSuggestion = delta > 0 ? 0 : suggestions.count - 1
        } else {
            selectedSuggestion = (selectedSuggestion + delta + suggestions.count) % suggestions.count
        }
        didNavigateSelection = true
        return .handled
    }

    private func acceptSuggestionFromKeyboard() -> KeyPress.Result {
        guard showSuggestions, !suggestions.isEmpty else { return .ignored }
        selectSuggestion(at: selectedSuggestion)
        return .handled
    }

    private func handleEscapeKey() -> KeyPress.Result {
        guard showSuggestions else { return .ignored }
        hideSuggestions()
        return .handled
    }

    private func hideSuggestions() {
        showSuggestions = false
        suggestions = []
    }

    /// 输入变化时重算建议：<2 字符或失焦不显示；历史优先，收藏补位，按归一化 URL 去重。
    private func updateSuggestions(for text: String) {
        let suppressed = suppressSuggestions
        suppressSuggestions = false
        didNavigateSelection = false
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count >= 2, urlFocused, !suppressed else {
            hideSuggestions()
            return
        }
        var seen: Set<String> = []
        var merged: [URLSuggestion] = []
        func appendHistory(_ e: HistoryStore.HistoryEntry) {
            let key = HistoryStore.normalizeURL(e.url)
            guard !seen.contains(key) else { return }
            seen.insert(key)
            merged.append(URLSuggestion(id: e.id, title: e.title, url: e.url, host: e.host,
                                        isBookmark: false, historyID: e.id, bookmarkID: nil))
        }
        func appendBookmark(_ b: BookmarkStore.Bookmark) {
            let key = HistoryStore.normalizeURL(b.url)
            guard !seen.contains(key) else { return }
            seen.insert(key)
            merged.append(URLSuggestion(id: b.id, title: b.title, url: b.url, host: b.host,
                                        isBookmark: true, historyID: nil, bookmarkID: b.id))
        }
        // 无痕 tab 地址栏不提示历史（对标 Chrome），只提示收藏
        if BrowserIncognitoPolicy.includesHistorySuggestions(isIncognito: page.isIncognito) {
            for e in historyStore.suggest(query: text) { appendHistory(e) }
        }
        for b in bookmarkStore.suggest(query: text, maxResults: 6) { appendBookmark(b) }
        suggestions = merged
        showSuggestions = !merged.isEmpty
        if selectedSuggestion >= merged.count { selectedSuggestion = -1 }
    }

    /// 收藏当前页（原顶栏收藏按钮移至地址栏最右）
    private var bookmarkButton: some View {
        let isBookmarked = currentPageBookmarked()
        return Button {
            guard let url = currentURL ?? page.url,
                  let scheme = url.scheme?.lowercased(),
                  scheme == "http" || scheme == "https" else { return }
            BookmarkStore.shared.toggle(title: page.title ?? url.host ?? "", url: url.absoluteString)
        } label: {
            Image(systemName: isBookmarked ? "star.fill" : "star")
                .font(.system(size: 12))
                .foregroundColor(isBookmarked ? XHColor.appAccent : .secondary)
                .frame(width: 22, height: 22)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("browser.bookmark")
        .disabled(currentPageURL() == nil)
        .opacity(currentPageURL() == nil ? 0.3 : 1)
        .help(isBookmarked ? "取消收藏当前页" : "收藏当前页")
    }

    private func currentPageBookmarked() -> Bool {
        guard let urlStr = currentPageURL() else { return false }
        return BookmarkStore.shared.isBookmarked(url: urlStr)
    }

    private func currentPageURL() -> String? {
        guard let url = (currentURL ?? page.url)?.absoluteString,
              let scheme = URL(string: url)?.scheme?.lowercased(),
              scheme == "http" || scheme == "https" else { return nil }
        return url
    }

    private func navigateToURL() {
        let raw = urlText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !raw.isEmpty else { return }
        let target: URL
        // 本地文件按原样打开；交给引擎路由判给兼容引擎（WK 原生渲染 PDF）。
        if let parsed = URL(string: raw), parsed.scheme?.lowercased() == "file" {
            target = parsed
        } else {
            // 非 URL → 默认搜索引擎兜底（含空格/无域名/无协议等）
            let looksLikeURL = raw.contains("://") || (raw.contains(".") && !raw.contains(" "))
            if looksLikeURL {
                let s = raw.hasPrefix("http") ? raw : "https://\(raw)"
                guard let u = URL(string: s) else { return }
                target = u
            } else {
                let q = raw.urlQueryEscaped
                guard let u = URL(string: "https://cn.bing.com/search?q=\(q)") else { return }
                target = u
            }
        }
        if target.isFileURL, page.engine != .compat {
            // file: 不交给 CEF（PDF 能力未验）；开一个新 compat tab，别把本地文件塞进当前 CEF 页
            BrowserToolProvider.shared.openURL(target, incognito: page.isIncognito)
            // 当前页没变，地址栏别留着刚输入的文件路径（状态订阅不会触发）
            urlText = Self.isLocalPlaceholder(page.url) ? "" : (page.url?.absoluteString ?? "")
        } else {
            page.load(target)
        }
        loadError = nil
    }
    /// 地址栏安全指示：https=锁 / http=警示 / 其他（空白页等）=globe
    @ViewBuilder
    private var securityIndicator: some View {
        switch currentURL?.scheme?.lowercased() {
        case "https":
            Image(systemName: "lock.fill")
                .font(.system(size: 10))
                .foregroundColor(.secondary)
                .help("HTTPS 加密连接")
        case "http":
            Image(systemName: "exclamationmark.triangle.fill")
                .font(.system(size: 11))
                .foregroundColor(.orange)
                .help("明文 HTTP，内容可能被篡改")
        default:
            Image(systemName: "globe")
                .font(.system(size: 12))
                .foregroundColor(.secondary)
        }
    }

    /// 进行中下载的紧凑进度行（每个带取消按钮）
    /// 进行中下载的紧凑进度行（速度/剩余/已用 + 取消按钮），每秒刷新
    private var downloadsBar: some View {
        TimelineView(.periodic(from: .now, by: 1)) { _ in
            VStack(spacing: 4) {
                ForEach(downloadStore.records.filter { $0.state == .downloading }) { item in
                    HStack(spacing: 8) {
                        Image(systemName: "arrow.down.circle")
                            .font(.system(size: 10, weight: .semibold))
                            .foregroundColor(.secondary)
                        VStack(alignment: .leading, spacing: 1) {
                            Text(item.filename)
                                .font(.system(size: 10))
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Text(downloadStats(item))
                                .font(.system(size: 9))
                                .foregroundColor(.secondary)
                                .lineLimit(1)
                        }
                        Spacer(minLength: 8)
                        ProgressView(value: item.progress)
                            .frame(width: 60)
                        Button {
                            downloadStore.cancel(id: item.id)
                        } label: {
                            Image(systemName: "xmark")
                                .font(.system(size: 9, weight: .semibold))
                                .foregroundColor(.secondary)
                                .frame(width: 18, height: 18)
                                .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .help("取消下载")
                    }
                    .padding(.horizontal, 10)
                }
            }
            .padding(.vertical, 5)
            .background(.ultraThinMaterial)
        }
    }

    /// 下载统计行：速度 · 剩余 · 已用（totalBytes 未知时退化为百分比 · 已用）
    private func downloadStats(_ record: DownloadHistoryStore.DownloadRecord) -> String {
        var parts: [String] = []
        if let total = record.totalBytes, total > 0 {
            if record.speedBytesPerSec > 0 {
                let remaining = Double(max(total - record.completedBytes, 0)) / record.speedBytesPerSec
                parts.append("\(DownloadFormat.speedString(record.speedBytesPerSec)) · 剩余 \(DownloadFormat.durationString(remaining))")
            } else {
                parts.append("\(DownloadFormat.byteString(record.completedBytes)) / \(DownloadFormat.byteString(total))")
            }
        } else {
            parts.append("\(Int(record.progress * 100))%")
        }
        parts.append("已用 \(DownloadFormat.durationString(Date().timeIntervalSince(record.startedAt)))")
        return parts.joined(separator: " · ")
    }

    // MARK: - 页内查找（Cmd+F 唤出，Esc 关闭）

    private var findBar: some View {
        HStack(spacing: 6) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 11))
                .foregroundColor(.secondary)

            TextField("在页面中查找", text: $findCoordinator.query)
                .textFieldStyle(.plain)
                .font(.system(size: 12))
                .focused($findFocused)
                .onSubmit { findCoordinator.next() }
                .onChange(of: findCoordinator.query) { _, _ in findCoordinator.queryChanged() }

            if !findCoordinator.query.isEmpty {
                Image(systemName: findCoordinator.matchFound ? "checkmark" : "xmark")
                    .font(.system(size: 10, weight: .bold))
                    .foregroundColor(findCoordinator.matchFound ? .green : .red)
            }

            Button { findCoordinator.previous() } label: {
                Image(systemName: "chevron.up")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 20, height: 20)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("上一个匹配（Shift+⌘G）")

            Button { findCoordinator.next() } label: {
                Image(systemName: "chevron.down")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 20, height: 20)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("下一个匹配（⌘G）")

            Button { findCoordinator.close() } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 20, height: 20)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("关闭查找（Esc）")
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 5)
        .background(.ultraThinMaterial)
    }

    /// 本地占位页（新标签页的 data: URL / about:blank）不该显示在地址栏里；
    /// `file:` 是用户主动打开的本地文件，要显示真实路径。
    private static func isLocalPlaceholder(_ url: URL?) -> Bool {
        guard let scheme = url?.scheme?.lowercased() else { return true }
        return scheme == "about" || scheme == "data"
    }

    /// 从内核读一次全量状态（URL/标题/加载/前进后退），面板不再各自 KVO。
    private func syncPageState() {
        let u = page.url
        currentURL = u
        // 地址栏文本仅在未聚焦时同步（聚焦 = 用户可能正在输入，别覆盖）
        if !urlFocused {
            urlText = u.map { Self.isLocalPlaceholder($0) ? "" : $0.absoluteString } ?? ""
        }
        isLoading = page.isLoading
        canGoBack = page.canGoBack
        canGoForward = page.canGoForward
        // CEF 没有 estimatedProgress，进度条自然不显示（条件要求 progress > 0）
        progress = page.wkWebView?.estimatedProgress ?? 0
        #if os(macOS)
        pageIsFullscreen = (page as? CefPage)?.isPageFullscreen ?? false
        #endif
        updateVideoHint(for: u)
        updateMediaHint(for: u)
    }

    /// 页面自己报了视频播不了（主引擎缺 H.264 / 源格式不支持）→ 同一条提示条，文案说清原因。
    /// 与白名单提示共用频率闸：同一 host 24h 最多 2 次，用户选过引擎就不再烦。
    private func updateMediaHint(for url: URL?) {
        // 换站了：上一条"这个站播不了"的结论不再适用（页面自己的 mediaIssueReason 也已被重置）
        if let shown = mediaHintHost, shown != url?.host {
            mediaHintNote = nil
            mediaHintHost = nil
        }
        guard mediaHintNote == nil,
              page.engine == .cef,
              let reason = page.mediaIssueReason,
              (url?.scheme == "http" || url?.scheme == "https"),
              let host = url?.host,
              !videoHintSeen.contains(host),
              EnginePreferenceStore.engine(for: host) == nil,
              EngineHintGate.canShow(host: host)
        else { return }
        videoHintSeen.insert(host)
        EngineHintGate.record(host: host)
        mediaHintHost = host
        mediaHintNote = reason == "no-h264"
            ? "此页视频需要 H.264，但主引擎当前放不了（会黑屏/无声）"
            : "此页视频的编码主引擎当前放不了（会黑屏/无声）"
    }

    /// 视频站落到主引擎上 → 挂提示条（不自动切，D16）。离开那个域就收起。
    /// 2026-11-27 白名单默认关闭（codec 已补齐）：只有回滚开关打开时才提示。
    private func updateVideoHint(for url: URL?) {
        guard BrowserEngineRouter.videoWhitelistEnabled,
              page.engine == .cef,
              (url?.scheme == "http" || url?.scheme == "https"),
              let host = url?.host,
              BrowserEngineRouter.isVideoHost(host)
        else {
            if videoHintHost != nil { videoHintHost = nil }
            return
        }
        guard videoHintHost != host,
              !videoHintSeen.contains(host),
              EnginePreferenceStore.engine(for: host) == nil,   // 用户选过一次就别再烦
              EngineHintGate.canShow(host: host)
        else { return }
        videoHintSeen.insert(host)
        EngineHintGate.record(host: host)
        videoHintHost = host
    }
}

#if os(macOS)
private struct BrowserWebView: NSViewRepresentable {
    let page: BrowserPage
    /// 只用来触发 updateNSView；权威状态仍读 CefPage.isPageFullscreen。
    let isPageFullscreen: Bool

    func makeNSView(context: Context) -> NSView {
        // WK 兼容页保持原样。CEF 用普通 NSView 容器隔离 SwiftUI 的 AutoLayout：
        // HTML5 全屏时 CEF 视图会被搬进 window.contentView，容器只留一个空壳，
        // 直接返回 CEF 视图会被 SwiftUI 的祖先约束压成 0 尺寸。
        guard page.engine == .cef else { return page.hostingView }
        let container = NSView()
        if isPageFullscreen || (page as? CefPage)?.isPageFullscreen == true {
            return container
        }
        attach(page.hostingView, to: container)
        return container
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        guard page.engine == .cef else {
            if nsView !== page.hostingView {
                pipLog("page hosting view UPDATE (stale!): attached=\(ObjectIdentifier(nsView)) want=\(ObjectIdentifier(page.hostingView))")
            }
            return
        }
        // 全屏 overlay 正拿着视图（或正在搬回）：别从 contentView 抢回侧栏。
        if isPageFullscreen || (page as? CefPage)?.isPageFullscreen == true { return }
        if page.hostingView.superview !== nsView {
            attach(page.hostingView, to: nsView)
        }
    }

    private func attach(_ view: NSView, to container: NSView) {
        view.translatesAutoresizingMaskIntoConstraints = true
        view.autoresizingMask = [.width, .height]
        view.frame = container.bounds
        container.addSubview(view)
    }
}
#else
private struct BrowserWebView: UIViewRepresentable {
    let page: BrowserPage
    let isPageFullscreen: Bool

    func makeUIView(context: Context) -> XHPageView {
        return page.hostingView
    }

    func updateUIView(_ uiView: XHPageView, context: Context) {
        if uiView !== page.hostingView {
            pipLog("page hosting view UPDATE (stale!): attached=\(ObjectIdentifier(uiView)) want=\(ObjectIdentifier(page.hostingView))")
        }
    }
}
#endif

struct BrowserErrorPageView: View {
    let url: String
    let error: String
    let onRetry: () -> Void
    @State private var isHovered = false
    var body: some View {
        VStack(spacing: 16) {
            Spacer()

            Image(systemName: "exclamationmark.triangle")
                .font(.system(size: 32))
                .foregroundColor(.secondary.opacity(0.5))

            VStack(spacing: 4) {
                Text("无法打开网页")
                    .font(.system(size: 14, weight: .semibold))
                Text(url)
                    .font(.system(size: 12))
                    .foregroundColor(.secondary)
                    .lineLimit(2)
                Text(error)
                    .font(.system(size: 11))
                    .foregroundColor(.secondary)
            }

            Button("重试") { onRetry() }
                .buttonStyle(.borderedProminent)
                .controlSize(.small)

            Spacer()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

/// 地址栏建议行：favicon + 标题（收藏带星）+ URL（高亮匹配前缀），悬停出现 X 可单独删除。
private struct SuggestionRow: View {
    let suggestion: BrowserTabView.URLSuggestion
    let isSelected: Bool
    let query: String
    let onSelect: () -> Void
    let onDelete: () -> Void
    @State private var isHovered = false
    @ObservedObject private var faviconStore = FaviconStore.shared

    var body: some View {
        HStack(spacing: 8) {
            favicon
            VStack(alignment: .leading, spacing: 1) {
                HStack(spacing: 4) {
                    Text(suggestion.title)
                        .font(.system(size: 12))
                        .foregroundColor(.primary)
                        .lineLimit(1)
                    if suggestion.isBookmark {
                        Image(systemName: "star.fill")
                            .font(.system(size: 8))
                            .foregroundColor(.yellow)
                    }
                }
                highlightURL
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: 4)
            Button {
                onDelete()
            } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 9, weight: .semibold))
                    .foregroundColor(.secondary)
                    .frame(width: 16, height: 16)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .opacity(isHovered || isSelected ? 1 : 0)
            .help(suggestion.isBookmark ? "删除该收藏" : "从历史记录删除")
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 5)
        .contentShape(Rectangle())
        .background(
            isSelected ? Color.accentColor.opacity(0.15) : Color.clear,
            in: RoundedRectangle(cornerRadius: 5)
        )
        .onHover { isHovered = $0 }
        .onTapGesture { onSelect() }
        .accessibilityIdentifier("browser.suggestion")
    }

    @ViewBuilder
    private var favicon: some View {
        if let img = faviconStore.image(forHost: suggestion.host) {
            #if os(macOS)
            Image(nsImage: img)
                .resizable()
                .interpolation(.medium)
                .frame(width: 14, height: 14)
            #else
            Image(uiImage: img)
                .resizable()
                .interpolation(.medium)
                .frame(width: 14, height: 14)
            #endif
        } else {
            Image(systemName: "globe")
                .font(.system(size: 11))
                .foregroundColor(.secondary)
        }
    }

    /// URL 显示去掉协议头，命中前缀加粗高亮（选中行高亮更明显）。
    private var highlightURL: Text {
        let display = HistoryStore.normalizeURL(suggestion.url)
        let q = HistoryStore.normalizeURL(query)
        guard !q.isEmpty, let range = display.range(of: q) else {
            return Text(display)
        }
        let before = String(display[..<range.lowerBound])
        let match = String(display[range])
        let after = String(display[range.upperBound...])
        if isSelected {
            return Text(before) + Text(match).fontWeight(.semibold).foregroundColor(.primary) + Text(after)
        }
        return Text(before) + Text(match).fontWeight(.semibold) + Text(after)
    }
}
