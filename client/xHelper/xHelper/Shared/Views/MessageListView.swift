import SwiftUI
#if os(iOS)
import UIKit
#else
import AppKit
#endif

struct MessageListView: View {
    let messages: [Message]
    /// 流式中排队的消息：只渲染在列表底部，不混进 messages（done 按最后一条 user 回填真实 id）
    let pendingSends: [PendingSend]
    let pendingPaused: Bool
    let onDeletePending: (UUID) -> Void
    let onResumePending: () -> Void
    let isStreaming: Bool
    /// 本轮忙碌（准备中/流式中）：消息菜单操作随之收起。
    let isTurnActive: Bool
    /// Fork / Rewind 菜单可用性与动作（视图不发请求，交由 ChatViewModel）
    let isEphemeral: Bool
    let isMessageActionBusy: Bool
    let isCompacting: Bool
    let onForkMessage: (Message) -> Void
    let onRewindMessage: (Message) -> Void
    let isInitialLoading: Bool
    let errorMessage: String?
    let conversationId: String?
    let statusMessage: String?
    let thoughtMessage: String?
    let thoughtDone: Bool
    let toolQueue: [ToolCallDisplay]  // 工具调用展示队列（最新助手气泡下方 pill）
    let verifyStatus: VerifyStatus?   // 响应检验状态（最新助手气泡下方 pill）
    let onOpenDocument: (String) -> Void
    let onOpenArtifact: (String, String) -> Void
    /// 账单卡：打开右栏账单列表
    let onOpenBills: () -> Void
    /// 记忆卡：打开右栏记忆面板并定位该条
    let onOpenMemory: (String) -> Void
    /// 生图占位卡上的「停止」：走现有 stopStreaming 流程。
    let onStopImageGeneration: () -> Void
    let hasMoreBefore: Bool
    let isLoadingMore: Bool
    let loadMoreError: String?
    let onLoadMore: (String) -> Void
    let onRetry: () -> Void
    let baseURL: String
    let token: String
    /// 句级朗读进度（只给最后一条 assistant 消息，其余传 nil）
    let speech: SpeechProgress?
    @ObservedObject private var fontSizeManager = FontSizeManager.shared
    #if os(macOS)
    /// 启动小贴士：新对话空态展示一条，发首条消息即收起。
    @ObservedObject private var launchTips = LaunchTipsStore.shared
    #endif
    /// 首次引导浮层正在显示：空态先让位，避免两层引导同时出现。
    @Environment(\.onboardingCoachVisible) private var coachVisible
    @State private var initialLoadDone = false
    @State private var activeTimeBubbleId: String? = nil
    @State private var autoDismissTask: Task<Void, Never>? = nil
    @State private var menuMessageId: String? = nil
    @State private var menuPoint: CGPoint = .zero
    @State private var menuFrames: [String: CGRect] = [:]
    @State private var menuDismissTask: Task<Void, Never>? = nil
    @State private var menuShownAt: Date = .distantPast
    /// 展开了的横向卡片条（键＝该组第一条消息 id）
    @State private var expandedCardStrips: Set<String> = []
    @State private var viewHeight: CGFloat = 0
    @Binding var scrollPosition: ScrollPosition
    @Binding var showScrollToBottom: Bool

    // MARK: 调试面板
    @State private var debugTarget: MessageDebugTarget? = nil

    /// 消息区底部渐隐高度：内容从底部浮层（输入栏）下方穿过时，窗口最底缘收边用。
    /// 只作用于滚动正文，不波及本视图的 overlay（调试面板）。
    private let bottomFadeHeight: CGFloat = 24

    /// 引导浮层或启动小贴士卡占着空态时，藏掉「暂无消息」（不塌高度）。
    private var hideEmptyPlaceholder: Bool {
        #if os(macOS)
        coachVisible || launchTips.isPresented
        #else
        coachVisible
        #endif
    }

    var body: some View {
        Group {
            if !messages.isEmpty {
                messageScrollView
                    // 底部渐隐：内容从底部浮层下方穿过，窗口最底缘会硬裁内容；最后
                    // bottomFadeHeight 淡出到透明（露出底图/材质），滚动时内容「溶入」。
                    // 挂在滚动正文上、位于各 .overlay 之前 → 调试面板不受影响。
                    .mask {
                        VStack(spacing: 0) {
                            Rectangle().fill(.black)
                            LinearGradient(colors: [.black, .clear],
                                           startPoint: .top, endPoint: .bottom)
                                .frame(height: bottomFadeHeight)
                        }
                    }
            } else {
                MinimumLoadingView(
                    isLoading: isInitialLoading,
                    errorMessage: errorMessage,
                    onRetry: onRetry
                ) {
                    // 引导 / 小贴士期间只藏字、不塌高度：空态塌成 0 会把输入栏拽到窗口顶，
                    // 中栏和引导卡的定位探针也跟着缩（真机回归）。
                    Text("暂无消息")
                        .font(.callout)
                        .foregroundColor(.secondary)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .opacity(hideEmptyPlaceholder ? 0 : 1)
                        .accessibilityHidden(hideEmptyPlaceholder)
                }
            }
        }
        .background(
            GeometryReader { geo in
                Color.clear.onAppear {
                    viewHeight = geo.size.height
                }
                .onChange(of: geo.size.height) { _, h in
                    viewHeight = h
                }
            }
        )
        .onAppear {
            initialLoadDone = false
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) {
                initialLoadDone = true
            }
        }
        .onChange(of: conversationId) { _, _ in
            initialLoadDone = false
            expandedCardStrips.removeAll()
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) {
                initialLoadDone = true
            }
        }
        .onChange(of: messages.count) { _, _ in
            #if os(macOS)
            if !messages.isEmpty { launchTips.consume() }
            #endif
            if !isTurnActive { dismissMenu() }
        }
        .overlay { menuOverlay }
        .sheet(item: $debugTarget) { target in
            MessageDebugPanelView(baseURL: baseURL, token: token, messageID: target.id, onClose: { debugTarget = nil })
        }
    }

    // MARK: Menu overlay

    private var menuOverlay: some View {
        Group {
            if let menuId = menuMessageId, let msg = messages.first(where: { $0.id == menuId }) {
                GeometryReader { overlayGeo in
                    let origin = overlayGeo.frame(in: .global).origin
                    let localX = menuPoint.x - origin.x
                    let localY = menuPoint.y - origin.y
                    let state = menuState(for: msg)
                    VStack(spacing: 0) {
                        menuButton(ForkRewindCore.labelCopy, systemImage: "doc.on.doc") {
                            copyToPasteboard(msg.content)
                            dismissMenu()
                        }
                        if state.showFork || state.showRewind {
                            Divider()
                            if state.showFork {
                                menuButton(ForkRewindCore.labelFork, systemImage: "arrow.triangle.branch",
                                           disabled: state.disabled, identifier: "message.menu.fork") {
                                    guard !state.disabled else { return }
                                    onForkMessage(msg)
                                    dismissMenu()
                                }
                            }
                            if state.showRewind {
                                menuButton(ForkRewindCore.labelRewind, systemImage: "arrow.uturn.backward",
                                           tint: .red, disabled: state.disabled, identifier: "message.menu.rewind") {
                                    guard !state.disabled else { return }
                                    onRewindMessage(msg)
                                    dismissMenu()
                                }
                            }
                        }
                    }
                    .fixedSize(horizontal: true, vertical: false)
                    .background(.regularMaterial)
                    .clipShape(RoundedRectangle(cornerRadius: 12))
                    .shadow(color: .black.opacity(0.15), radius: 8, y: 4)
                    .position(x: localX, y: localY)
                }
            }
        }
    }

    @ViewBuilder
    private func menuButton(_ title: String, systemImage: String, tint: Color? = nil, disabled: Bool = false,
                            identifier: String? = nil, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Label(title, systemImage: systemImage)
                .font(.subheadline)
                .foregroundColor(disabled ? .secondary : (tint ?? .primary))
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .padding(.horizontal, 14).padding(.vertical, 10)
        .accessibilityIdentifier(identifier ?? "message.menu.\(title)")
    }

    // MARK: Pending queue

    /// 流式中排队的消息：虚线气泡 + 「继续」入口。整组在倒序列表里翻转一次，
    /// 内部保持正常从上到下（与 statusMessage 同一套做法）。
    @ViewBuilder
    private var pendingQueueSection: some View {
        if !pendingSends.isEmpty {
            VStack(alignment: .trailing, spacing: 10) {
                HStack(spacing: 8) {
                    Rectangle()
                        .fill(Color.secondary.opacity(0.18))
                        .frame(height: 0.5)
                    Text(pendingPaused
                         ? "已暂停 · 上一条发送失败"
                         : "当前轮结束后依次发送 · \(pendingSends.count) 条")
                        .font(.system(size: 11.5))
                        .foregroundColor(pendingPaused ? .orange : .secondary)
                        .fixedSize()
                    if pendingPaused {
                        Button("继续发送") { onResumePending() }
                            .buttonStyle(.plain)
                            .font(.system(size: 11.5, weight: .semibold))
                            .foregroundColor(Color("appAccent"))
                    }
                    Rectangle()
                        .fill(Color.secondary.opacity(0.18))
                        .frame(height: 0.5)
                }
                .padding(.horizontal, Layout.chatHorizontalPadding)

                ForEach(pendingSends) { item in
                    pendingBubble(item)
                }
            }
            .scaleEffect(y: -1)
        }
    }

    @ViewBuilder
    private func pendingBubble(_ item: PendingSend) -> some View {
        HStack(alignment: .top, spacing: 0) {
            Spacer(minLength: 40)
            VStack(alignment: .leading, spacing: 4) {
                Text("排队中")
                    .font(.system(size: 10.5))
                    .foregroundColor(.secondary)
                if !item.text.isEmpty {
                    Text(item.text)
                        .font(.system(size: fontSizeManager.scaledSize))
                        .foregroundColor(Color("assistantText").opacity(0.66))
                        .fixedSize(horizontal: false, vertical: true)
                }
                if !item.attachments.isEmpty {
                    Text("\(item.attachments.count) 张图")
                        .font(.system(size: 10.5))
                        .foregroundColor(.secondary)
                }
                HStack {
                    Spacer(minLength: 0)
                    Button("删除") { onDeletePending(item.id) }
                        .buttonStyle(.plain)
                        .font(.system(size: 11))
                        .foregroundColor(.secondary)
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 9)
            .background(
                RoundedRectangle(cornerRadius: 16, style: .continuous)
                    .strokeBorder(Color("assistantText").opacity(0.22),
                                  style: StrokeStyle(lineWidth: 1, dash: [4, 3]))
            )
            .frame(maxWidth: 560, alignment: .trailing)
        }
        .padding(.horizontal, Layout.chatHorizontalPadding)
    }

    // MARK: ScrollView

    private var messageScrollView: some View {
        ScrollView {
            VStack(spacing: 18) {
                // 排队气泡：倒序列表的「最底部」，紧跟流式回复之后
                pendingQueueSection
                if let status = statusMessage {
                    HStack {
                        Image(systemName: "brain.head.profile")
                            .font(.caption)
                            .foregroundColor(.secondary)
                        Text(status)
                            .font(.caption)
                            .foregroundColor(.secondary)
                        Spacer()
                    }
                    .padding(.horizontal)
                    .scaleEffect(y: -1)
                }

                ForEach(displayRows.reversed()) { row in
                    switch row {
                    case .message(let msg):
                        messageRowWithGestures(msg)
                    case .cardSlot(let cards):
                        cardSlotRow(cards)
                            .scaleEffect(y: -1)
                    }
                }
                loadMoreHeader
                    .scaleEffect(y: -1)
            }
            .padding(.vertical)
        }
        .scaleEffect(y: -1)
        .defaultScrollAnchor(.top)
        .scrollPosition($scrollPosition)
        .dismissKeyboardOnTap()
        .onScrollPhaseChange { _, newPhase in
            if newPhase != .idle { dismissMenu() }
        }
        .simultaneousGesture(TapGesture().onEnded {
            if Date().timeIntervalSince(menuShownAt) < 0.5 { return }
            dismissMenu()
        })
        .onScrollGeometryChange(for: CGFloat.self, of: { $0.contentOffset.y }, action: { _, newY in
            if isStreaming {
                // 流式期间只灭不亮：消息动态增长导致 contentOffset 有短暂抖动，
                // 放开亮灯会误触发且因后续逻辑无法回底灭灯（按钮常亮 bug）
                if newY <= viewHeight * 0.75, showScrollToBottom {
                    showScrollToBottom = false
                }
            } else {
                let shouldShow = newY > viewHeight * 0.75
                if shouldShow != showScrollToBottom { showScrollToBottom = shouldShow }
            }
        })
    }

    // MARK: Message row

    /// 显示行：普通消息一行；**同一轮的卡片**并成一条横排槽（见 docs/design/html-artifact §9.9）。
    private enum DisplayRow: Identifiable {
        case message(Message)
        case cardSlot([ChatCard])

        var id: String {
            switch self {
            case .message(let m): return m.id
            case .cardSlot(let cards): return "slot_\(cards.first?.id ?? "")"
            }
        }
    }

    /// 卡片槽里的一张卡。文档卡与 HTML 产物卡走两条数据路（独立消息 vs 消息字段），
    /// 但在这里统一成同一种"卡"，才能混排（§9.9）。
    private enum ChatCard: Identifiable {
        case html(ArtifactRef)
        case document(DocumentRef)
        case image(ImageCard)
        case bill(BillRef)
        case memory(MemoryRef)

        var id: String {
            switch self {
            case .html(let ref): return Self.htmlKey(ref.id)
            case .document(let ref): return "doc:\(ref.id)"
            case .image(let card): return Self.imageKey(card.id)
            case .bill(let ref): return "bill:\(ref.id)"
            case .memory(let ref): return "mem:\(ref.id)"
            }
        }

        /// HTML 卡片的去重键（与 `id` 同源，供 `lastCardOwner` 构造键）。
        static func htmlKey(_ artifactID: String) -> String { "html:\(artifactID)" }
        static func imageKey(_ imageID: String) -> String { "img:\(imageID)" }

        static func cards(from artifact: LocalArtifact) -> [ChatCard] {
            switch artifact {
            case .docRefs(let refs): return refs.map { .document($0) }
            case .bill(let ref): return [.bill(ref)]
            case .memory(let ref): return [.memory(ref)]
            case .chart: return []
            }
        }
    }

    /// 卡片 id → 最后一次出现的消息 id。
    /// 改版是原地覆盖（id 不变），但卡会挂到新一轮的消息上；只在最新一处显示，
    /// 否则同一页在聊天流里越改越多张（§9.9）。
    ///
    /// shortcut: 每次 body 重算都是 O(消息数)（流式期间每个 delta 一次）；几百条消息内够用，
    /// 真觉得卡了再提到 ViewModel 里按 messages 版本号缓存。
    private var lastCardOwner: [String: String] {
        var occurrences: [(cardID: String, messageID: String)] = []
        for msg in messages {
            if msg.role == "local_tool_result" {
                if let artifact = msg.localArtifact, artifact.isCardArtifact {
                    occurrences.append(contentsOf: ChatCard.cards(from: artifact).map {
                        (cardID: $0.id, messageID: msg.id)
                    })
                }
            } else if msg.role != "user" {
                occurrences.append(contentsOf: msg.artifactRefs.map {
                    (cardID: ChatCard.htmlKey($0.id), messageID: msg.id)
                })
                occurrences.append(contentsOf: msg.imageCardRefs.map {
                    (cardID: ChatCard.imageKey($0.id), messageID: msg.id)
                })
            }
        }
        return ChatCardDedupe.lastOwner(occurrences)
    }

    private var displayRows: [DisplayRow] {
        #if os(macOS)
        // 一轮 = 一条 user 消息到该轮结束。本轮所有卡片（文档卡 / HTML 卡）收进同一个槽，
        // 槽放在**本轮开头**（user 消息之后、回复正文之前）：先给结果再给解释。
        // 流式期间卡片到达时槽在原地增长，正文往下让。
        var rows: [DisplayRow] = []
        var cards: [ChatCard] = []
        var roundStart: Int?
        let lastOwner = lastCardOwner
        func flush() {
            guard !cards.isEmpty else { return }
            // 按 id 去重：真撞了就是 SwiftUI 的 "ID occurs multiple times" + 可能错行，一行保险
            var seen = Set<String>()
            let slot = DisplayRow.cardSlot(cards.filter { seen.insert($0.id).inserted })
            if let start = roundStart {
                rows.insert(slot, at: start + 1)
            } else {
                // 没有本轮 user 消息（历史首段直接是助手消息）→ 只能放末尾
                rows.append(slot)
            }
            cards.removeAll()
        }
        for msg in messages {
            if msg.role == "user" {
                flush()
                rows.append(.message(msg))
                roundStart = rows.count - 1
                continue
            }
            if msg.role == "local_tool_result" {
                if let artifact = msg.localArtifact, artifact.isCardArtifact {
                    cards.append(contentsOf: ChatCard.cards(from: artifact).filter { lastOwner[$0.id] == msg.id })
                    continue
                }
                rows.append(.message(msg))
                continue
            }
            rows.append(.message(msg))
            cards.append(contentsOf: msg.artifactRefs
                .filter { lastOwner[ChatCard.htmlKey($0.id)] == msg.id }
                .map { .html($0) })
            cards.append(contentsOf: msg.imageCardRefs
                .filter { lastOwner[ChatCard.imageKey($0.id)] == msg.id }
                .map { .image($0) })
        }
        flush()
        return rows
        #else
        // **iOS 不归组**：无右栏、无文档卡，维持逐条渲染。同一页同样只留最新那条消息里的卡。
        let lastOwner = lastCardOwner
        return messages.map { msg in
            guard msg.role != "user" else { return DisplayRow.message(msg) }
            var filtered = msg
            filtered.artifacts = msg.artifactRefs.filter { lastOwner[ChatCard.htmlKey($0.id)] == msg.id }
            filtered.imageCards = msg.imageCardRefs.filter { lastOwner[ChatCard.imageKey($0.id)] == msg.id }
            return .message(filtered)
        }
        #endif
    }

    /// 当前轮的最新 user 消息（本地乐观 ID，尚未被 done 换成服务端 ID）不提供 fork/rewind。
    private func isLocalOptimisticUserMessage(_ msg: Message) -> Bool {
        guard msg.role == "user", isTurnActive else { return false }
        return messages.last(where: { $0.role == "user" })?.id == msg.id
    }

    private func menuState(for msg: Message) -> ForkRewindCore.MenuState {
        ForkRewindCore.menuState(
            role: msg.role,
            id: msg.id,
            isHistory: msg.id != "__streaming__" && !isLocalOptimisticUserMessage(msg),
            isEphemeral: isEphemeral,
            isTurnActive: isTurnActive,
            isCompacting: isCompacting,
            isBusy: isMessageActionBusy
        )
    }

    /// 单条消息一行：各端各自的菜单手势（原样，从滚动区里提出来）
    @ViewBuilder
    private func messageRowWithGestures(_ msg: Message) -> some View {
        let base = messageRowContent(msg)
            .accessibilityIdentifier("message.row.\(msg.id)")
            .scaleEffect(y: -1)

        #if os(macOS)
        // 用户消息：无划词（无 NSTextView），右键整行任意位置弹我们的菜单；
        // 助手消息：纯原生划词 + 原生编辑菜单，不挂右键菜单（见 ChatBubble）
        if msg.role == "user" {
            base.contextMenu {
                let state = menuState(for: msg)
                Button {
                    copyToPasteboard(msg.content)
                } label: {
                    Label(ForkRewindCore.labelCopy, systemImage: "doc.on.doc")
                }
                Button {
                    debugTarget = MessageDebugTarget(id: msg.id)
                } label: {
                    Label(ForkRewindCore.labelDebug, systemImage: "ladybug.fill")
                }
                if state.showFork || state.showRewind {
                    Divider()
                    if state.showFork {
                        Button {
                            onForkMessage(msg)
                        } label: {
                            Label(ForkRewindCore.labelFork, systemImage: "arrow.triangle.branch")
                        }
                        .disabled(state.disabled)
                    }
                    if state.showRewind {
                        Button(role: .destructive) {
                            onRewindMessage(msg)
                        } label: {
                            Label(ForkRewindCore.labelRewind, systemImage: "arrow.uturn.backward")
                        }
                        .disabled(state.disabled)
                    }
                }
            }
        } else {
            base
        }
        #else
        base
            .background(
                GeometryReader { geo in
                    Color.clear.onAppear {
                        menuFrames[msg.id] = geo.frame(in: .global)
                    }
                    .onChange(of: geo.frame(in: .global)) { _, f in
                        menuFrames[msg.id] = f
                    }
                }
            )
            .simultaneousGesture(
                LongPressGesture(minimumDuration: 0.5)
                    .onEnded { _ in
                        if menuMessageId == msg.id {
                            dismissMenu()
                            return
                        }
                        // 不按 content 门控：纯图片 user 消息（content 为空）也要能拿到分叉/回退菜单。
                        let state = menuState(for: msg)
                        let rowCount = 1 + (state.showFork ? 1 : 0) + (state.showRewind ? 1 : 0)
                        let hasExtra = state.showFork || state.showRewind
                        let menuHeight = CGFloat(rowCount) * 40 + (hasExtra ? 1 : 0) + 8
                        let halfHeight = menuHeight / 2
                        let gap: CGFloat = 8
                        if let frame = menuFrames[msg.id], viewHeight > 0 {
                            let screenW = UIScreen.main.bounds.width
                            let menuX = min(max(frame.midX, 90), screenW - 90)
                            if frame.midY > viewHeight * 0.5 {
                                menuPoint = CGPoint(x: menuX,
                                                    y: max(frame.minY - gap - halfHeight, halfHeight + 8))
                            } else {
                                menuPoint = CGPoint(x: menuX,
                                                    y: min(frame.maxY + gap + halfHeight, viewHeight - halfHeight - 8))
                            }
                        } else {
                            menuPoint = CGPoint(x: UIScreen.main.bounds.midX, y: viewHeight * 0.35)
                        }
                        menuShownAt = Date()
                        menuMessageId = msg.id
                        startMenuDismissTimer()
                    }
            )
        #endif
    }

    /// 一行的卡片槽：本轮所有卡片（文档卡 / HTML 卡混排）。
    /// 单张不进条子（不需要收放），但用与条内**完全相同**的尺寸渲染；≥2 张走 `ArtifactCardStrip`。
    @ViewBuilder
    private func cardSlotRow(_ cards: [ChatCard]) -> some View {
        if cards.count == 1, let card = cards.first {
            stripCard(card)
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
                .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            ArtifactCardStrip(items: cards, expanded: cardSlotExpandedBinding(cards)) { card in
                stripCard(card)
            }
            .padding(.horizontal, Layout.chatHorizontalPadding + 14)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    /// 卡片：单张 / 条内共用同一尺寸与样式（`ChatRefCard` 只保留一档）。
    /// 穷尽 switch —— 新增卡片类型时编译器会在这里提醒补渲染。
    @ViewBuilder
    private func stripCard(_ card: ChatCard) -> some View {
        switch card {
        case .html(let ref):
            HTMLArtifactCard(id: ref.id, title: ref.title, summary: ref.summary) {
                onOpenArtifact(ref.id, ref.title)
            }
        case .document(let ref):
            DocumentRefCard(ref: ref) {
                onOpenDocument(ref.id)
            }
        case .image(let card):
            ImageRefCard(
                card: card,
                baseURL: baseURL,
                token: token,
                onOpen: { openImageCard(card) },
                onStop: onStopImageGeneration
            )
        case .bill(let ref):
            #if os(macOS)
            BillRefCard(ref: ref) {
                onOpenBills()
            }
            #endif
        case .memory(let ref):
            #if os(macOS)
            MemoryRefCard(ref: ref) {
                onOpenMemory(ref.id)
            }
            #endif
        }
    }

    /// 当前聊天里所有可看的生成图（按消息顺序），灯箱用它支持左右切。
    private var readyImageCards: [ImageCard] {
        let lastOwner = lastCardOwner
        return messages.flatMap { msg in
            msg.imageCardRefs.filter {
                $0.status == .ready && lastOwner[ChatCard.imageKey($0.id)] == msg.id
            }
        }
    }

    private func openImageCard(_ card: ImageCard) {
        let cards = readyImageCards
        guard let start = cards.firstIndex(where: { $0.id == card.id }) else { return }
        let ids = cards.map(\.id)
        LightboxCenter.shared.present {
            ImageGalleryPreviewView(
                source: .remote(ids, baseURL: baseURL, token: token),
                startIndex: start
            ) {
                LightboxCenter.shared.dismiss()
            }
        }
    }

    /// 展开态按「这一槽的第一张卡 id」记。**槽首一变展开态就丢**（重排把别的卡插到队前、
    /// 或槽首那张被删），这是认了的行为——展开态本就只活 8s，不值得为它加一层稳定 id。
    private func cardSlotExpandedBinding(_ cards: [ChatCard]) -> Binding<Bool> {
        let key = cards.first?.id ?? ""
        return Binding(
            get: { expandedCardStrips.contains(key) },
            set: { on in
                if on { expandedCardStrips.insert(key) } else { expandedCardStrips.remove(key) }
            }
        )
    }

    /// 只发图不写字时 content 为空：此时不渲染空气泡，只显示缩略图条。
    private func hasVisibleContent(_ msg: Message) -> Bool {
        !msg.content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    @ViewBuilder
    private func messageRowContent(_ msg: Message) -> some View {
        VStack(spacing: 12) {
            // 思考块：挂在最后一条 assistant 消息上（流式时是 __streaming__，
            // done 后 id 替换为真实消息 id——仍是最后一条），结束后保留折叠态可展开查看
            if let thought = thoughtMessage, msg.role == "assistant", msg.id == messages.last?.id {
                ThinkingBubble(text: thought, isStreaming: !thoughtDone)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Layout.chatHorizontalPadding)
            }

            // 工具调用 / 响应检验 pill：挂在正文上方（时序：思考 → 工具/校验 → 正文）
            if msg.id == "__streaming__" && (!toolQueue.isEmpty || verifyStatus != nil) {
                ToolActivityToast(toolQueue: toolQueue, verifyStatus: verifyStatus)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Layout.chatHorizontalPadding)
            }

            #if !os(macOS)
            if !msg.artifactRefs.isEmpty {
                // HTML 产物卡片：数据来自消息字段（服务端），正文点开才拉
                ForEach(msg.artifactRefs) { ref in
                    HTMLArtifactCard(id: ref.id, title: ref.title, summary: ref.summary) {
                        onOpenArtifact(ref.id, ref.title)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                // 与正文左缘对齐（正文泡内还有 14 的缩进）
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
            }

            if !msg.imageCardRefs.isEmpty {
                ForEach(msg.imageCardRefs) { card in
                    ImageRefCard(
                        card: card,
                        baseURL: baseURL,
                        token: token,
                        onOpen: { openImageCard(card) },
                        onStop: onStopImageGeneration
                    )
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
            }
            #endif

            if let artifact = msg.localArtifact {
                localArtifactView(artifact)
            } else if msg.role == "user" {
                // 附件图片：气泡上方，点开看大图
                if !msg.imageIds.isEmpty {
                    MessageAttachmentStrip(
                        imageIds: msg.imageIds,
                        baseURL: baseURL,
                        token: token,
                        localImage: msg.localImages.first
                    ) { index in
                        LightboxCenter.shared.present {
                            ImageGalleryPreviewView(
                                source: .remote(msg.imageIds, baseURL: baseURL, token: token),
                                startIndex: index
                            ) { LightboxCenter.shared.dismiss() }
                        }
                    }
                    // 与气泡正文右缘对齐：气泡用的是 chatHorizontalPadding(24) + 正文内边距 14，
                    // 图片条原来只做 trailing 对齐（贴到 0），比文字多探出 38pt
                    .padding(.horizontal, Layout.chatHorizontalPadding + 14)
                    .frame(maxWidth: .infinity, alignment: .trailing)
                }
                if hasVisibleContent(msg) {
                    ChatBubble(text: msg.content, isUser: true, messageId: msg.id, createdAt: msg.createdAt,
                               showTime: activeTimeBubbleId == msg.id,
                               onTapToShowTime: { toggleTimeBubble(msg.id) })
                }
            } else {
                ChatBubble(text: msg.content, isUser: false, messageId: msg.id, createdAt: msg.createdAt,
                           showTime: activeTimeBubbleId == msg.id,
                           onTapToShowTime: { toggleTimeBubble(msg.id) },
                           speech: msg.id == messages.last?.id ? speech : nil)
            }
        }
    }

    /// 本地产物渲染分发：新增类型在这里加一个 case（编译器穷尽检查）。
    /// 文档卡片只在 macOS 出（iOS 无右栏文档面板）。
    @ViewBuilder
    private func localArtifactView(_ artifact: LocalArtifact) -> some View {
        switch artifact {
        case .chart(let cd):
            ChartBubble(chartData: cd)
        case .docRefs(let refs):
            #if os(macOS)
            if !refs.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(refs) { ref in
                        DocumentRefCard(ref: ref) { onOpenDocument(ref.id) }
                    }
                }
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            #endif
        case .bill(let ref):
            #if os(macOS)
            BillRefCard(ref: ref) { onOpenBills() }
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
                .frame(maxWidth: .infinity, alignment: .leading)
            #endif
        case .memory(let ref):
            #if os(macOS)
            MemoryRefCard(ref: ref) { onOpenMemory(ref.id) }
                .padding(.horizontal, Layout.chatHorizontalPadding + 14)
                .frame(maxWidth: .infinity, alignment: .leading)
            #endif
        }
    }

    // MARK: Existing helpers

    private func toggleTimeBubble(_ msgId: String) {
        if menuMessageId != nil {
            dismissMenu()
            return
        }
        autoDismissTask?.cancel()
        autoDismissTask = nil

        if activeTimeBubbleId == msgId {
            withAnimation(.easeInOut(duration: 0.2)) {
                activeTimeBubbleId = nil
            }
            return
        }

        withAnimation(.easeInOut(duration: 0.2)) {
            activeTimeBubbleId = msgId
        }

        autoDismissTask = Task {
            try? await Task.sleep(nanoseconds: 10_000_000_000)
            guard !Task.isCancelled else { return }
            await MainActor.run {
                withAnimation(.easeInOut(duration: 0.2)) {
                    activeTimeBubbleId = nil
                }
            }
        }
    }

    private func dismissMenu() {
        menuDismissTask?.cancel()
        menuDismissTask = nil
        menuMessageId = nil
    }

    private func startMenuDismissTimer() {
        menuDismissTask?.cancel()
        menuDismissTask = Task {
            try? await Task.sleep(nanoseconds: 20_000_000_000)
            guard !Task.isCancelled else { return }
            await MainActor.run {
                menuMessageId = nil
            }
        }
    }

    @ViewBuilder
    private var loadMoreHeader: some View {
        LoadMoreHeader(
            isLoading: isLoadingMore,
            errorMessage: loadMoreError,
            hasMore: hasMoreBefore,
            onLoadMore: { onLoadMore("before") }
        )
        .onScrollVisibilityChange(threshold: 0.1) { isVisible in
            guard isVisible, hasMoreBefore, !isLoadingMore, loadMoreError == nil else { return }
            onLoadMore("before")
        }
    }
}
