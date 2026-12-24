import SwiftUI
#if os(macOS)
import AppKit
#endif

/// 双态「驾驶舱」输入栏（macOS）。
///
/// InputBar 只负责：区域摆放（状态行/展开行/编辑器/尾部动作）、收起↔展开动画、
/// 玻璃容器样式、聚焦/Return/打字空闲等编辑逻辑。具体按钮通过多个
/// @ViewBuilder 闭包从外部（ChatView）注入，各自带 ButtonVisibility 决定
/// 在收起态/展开态是否出现。增删按钮不改本文件。
struct InputBar<StatusRow: View, StatusRowExtras: View, TrailingActions: View, BottomLeading: View, AttachmentTraySlot: View>: View {
    @Binding var text: String
    @Binding var isEditing: Bool
    let isStreaming: Bool
    var dismissKeyboardToken: UUID?
    /// 回焦请求：变化即把焦点移回编辑器（全屏输入收起/发送后由外部触发）。
    var focusToken: UUID? = nil
    /// 容器描边/光晕色（随会话模式由外部计算传入）。
    var containerTint: Color
    /// 已挂附件（草稿区缩略图）。仅用于计算 canSend——只发图不写字也要能发。
    var hasAttachments: Bool = false
    /// 手动压缩上下文进行中：输入区让位给占位提示（不可编辑），草稿暂存，完成后恢复。
    var isCompacting: Bool = false
    /// fork/rewind 请求在途：冻结发送（VM 层也会拦截）。
    var isMessageActionBusy: Bool = false
    /// 输入框聚焦变化回调：⌘V 粘贴要在共享同一 VM 的主视图/PiP 两个 ChatView 之间
    /// 认出"是谁在输入"，所以焦点态除了全局标记还要往上传一份。
    var onFocusChange: ((Bool) -> Void)? = nil
    /// ⌃C（输入框聚焦时）：清空草稿（文字由 text 绑定自理，图片由外部一并清）。
    var onClearAll: (() -> Void)? = nil
    /// 裸 ↑/↓：发送历史召回。返回 true 表示已接管，编辑器不再移动光标。
    var onHistoryNavigate: ((_ up: Bool, _ atDocumentStart: Bool) -> Bool)? = nil
    let onSend: () -> Void
    let onStop: () -> Void
    /// Tab（仅输入框聚焦时）：循环计划模式（关/计划）。
    let onToggleMode: () -> Void
    /// 状态行胶囊（收起态与展开态都渲染，显示与否由各按钮自声明）。
    let statusRow: (InputBarContext) -> StatusRow
    /// 状态行上方多出的一行（折叠的更多操作；不注入时为空视图，不占空间）。
    let statusRowExtras: (InputBarContext) -> StatusRowExtras
    /// 尾部动作按钮（🎤/发送/停止等，位置随态变化）。
    let trailingActions: (InputBarContext) -> TrailingActions
    /// 底部左侧槽（上下文圆环等；不注入时为空视图）。
    let bottomLeading: (InputBarContext) -> BottomLeading
    /// 编辑器下方的附件缩略图托盘（不注入时为空视图）。
    let attachmentTray: (InputBarContext) -> AttachmentTraySlot
    /// 语音会话期间顶替文本行的音波条（非 nil 时编辑器让位）。
    /// 用 AnyView 而不是再加一个泛型槽：整个 InputBar 调用表达式已顶到类型检查预算。
    var voiceStrip: AnyView? = nil

    @EnvironmentObject var fontSizeManager: FontSizeManager
#if os(macOS)
    @FocusState private var isFocused: Bool
    @State private var idleTask: Task<Void, Never>?
    /// 流式呼吸光晕相位（0…1），用 CGFloat 使阴影平滑呼吸。
    @State private var streamingGlow: CGFloat = 0
#endif

    /// 便捷 init（无展开行 / 底部左侧槽 / 附件托盘）。
    init(
        text: Binding<String>,
        isEditing: Binding<Bool>,
        isStreaming: Bool,
        dismissKeyboardToken: UUID? = nil,
        focusToken: UUID? = nil,
        containerTint: Color = Color("appAccent"),
        onSend: @escaping () -> Void,
        onStop: @escaping () -> Void,
        onToggleMode: @escaping () -> Void = {},
        @ViewBuilder         statusRow: @escaping (InputBarContext) -> StatusRow,
        @ViewBuilder trailingActions: @escaping (InputBarContext) -> TrailingActions
    ) where BottomLeading == EmptyView, AttachmentTraySlot == EmptyView, StatusRowExtras == EmptyView {
        self.init(
            text: text,
            isEditing: isEditing,
            isStreaming: isStreaming,
            dismissKeyboardToken: dismissKeyboardToken,
            focusToken: focusToken,
            containerTint: containerTint,
            onSend: onSend,
            onStop: onStop,
            onToggleMode: onToggleMode,
            statusRow: statusRow,
            statusRowExtras: { _ in EmptyView() },
            trailingActions: trailingActions,
            bottomLeading: { _ in EmptyView() },
            attachmentTray: { _ in EmptyView() }
        )
    }

    /// 完整 init（可注入展开行、底部左侧槽、附件托盘）。
    init(
        text: Binding<String>,
        isEditing: Binding<Bool>,
        isStreaming: Bool,
        dismissKeyboardToken: UUID? = nil,
        focusToken: UUID? = nil,
        containerTint: Color = Color("appAccent"),
        hasAttachments: Bool = false,
        isCompacting: Bool = false,
        isMessageActionBusy: Bool = false,
        onFocusChange: ((Bool) -> Void)? = nil,
        onClearAll: (() -> Void)? = nil,
        onHistoryNavigate: ((_ up: Bool, _ atDocumentStart: Bool) -> Bool)? = nil,
        onSend: @escaping () -> Void,
        onStop: @escaping () -> Void,
        onToggleMode: @escaping () -> Void = {},
        voiceStrip: AnyView? = nil,
        @ViewBuilder statusRow: @escaping (InputBarContext) -> StatusRow,
        @ViewBuilder statusRowExtras: @escaping (InputBarContext) -> StatusRowExtras,
        @ViewBuilder trailingActions: @escaping (InputBarContext) -> TrailingActions,
        @ViewBuilder bottomLeading: @escaping (InputBarContext) -> BottomLeading,
        @ViewBuilder attachmentTray: @escaping (InputBarContext) -> AttachmentTraySlot
    ) {
        self.voiceStrip = voiceStrip
        self._text = text
        self._isEditing = isEditing
        self.isStreaming = isStreaming
        self.dismissKeyboardToken = dismissKeyboardToken
        self.focusToken = focusToken
        self.containerTint = containerTint
        self.hasAttachments = hasAttachments
        self.isCompacting = isCompacting
        self.isMessageActionBusy = isMessageActionBusy
        self.onFocusChange = onFocusChange
        self.onClearAll = onClearAll
        self.onHistoryNavigate = onHistoryNavigate
        self.onSend = onSend
        self.onStop = onStop
        self.onToggleMode = onToggleMode
        self.statusRow = statusRow
        self.statusRowExtras = statusRowExtras
        self.trailingActions = trailingActions
        self.bottomLeading = bottomLeading
        self.attachmentTray = attachmentTray
    }

    var body: some View {
#if os(macOS)
        macOSBody
#else
        iOSBody
#endif
    }

    // MARK: - 状态上下文

    private var hasText: Bool {
        !text.trimmingCharacters(in: .whitespaces).isEmpty
    }

    private var canSendNow: Bool {
        !isCompacting && !isMessageActionBusy && (hasText || hasAttachments)
    }

    private var context: InputBarContext {
        InputBarContext(
            isStreaming: isStreaming,
            canSend: canSendNow
        )
    }

    // MARK: - macOS 输入栏

#if os(macOS)
    @State private var barWidth: CGFloat = 720
    /// 历史回填后等 text 真正写进 NSTextView，再把光标落到末尾。
    @State private var pendingHistoryCaret = false
    /// 压缩中收到回焦请求：等编辑器重新出现后再落实。
    @State private var pendingFocusAfterCompacting = false

    /// 输入法组词中：方向键在候选里移动、Return 是确认拼音，都该放行。
    private var isIMEComposing: Bool {
        (NSApp.keyWindow?.firstResponder?.value(forKey: "hasMarkedText") as? Bool) == true
    }

    private var macOSBody: some View {
        VStack(alignment: .trailing, spacing: 0) {
            twoRowLayout
            // 语音会话开始/结束时编辑器↔音波条互换，高度差走一次短动画，避免胶囊硬跳
            .animation(.easeOut(duration: 0.2), value: voiceStrip == nil)
            .background(
                GeometryReader { proxy in
                    Color.clear
                        .onAppear { barWidth = proxy.size.width }
                        .onChange(of: proxy.size.width) { _, w in barWidth = w }
                }
            )
            .padding(.horizontal, 14)
            .padding(.vertical, 6)
            .background {
                // 语音档不要外框。macOS 26 的 Material 本身就是一块带高光的玻璃（连 .ultraThinMaterial
                // 也会画出可见的板子），拿不到"只有模糊没有面"，所以语音档直接不铺底。
                // 语音行是 safeAreaInset 浮层，滚到底时正文停在它上方，只有中途滚动会从控件后面穿过。
                if voiceStrip == nil || isCompacting {
                    // 不再用 .regularMaterial：非不透明窗上，窗口每次重绘（光标闪烁）都会让材质
                    // 重新采样背景、整块偶发变亮 200ms（docs/bugs/086）。固定霜色虽没有实时模糊，
                    // 但不会闪；颜色用输入面 token，浅/深色自动解析。
                    RoundedRectangle(cornerRadius: 20, style: .continuous)
                        .fill(Color("surfaceInput"))
                }
            }
            // 整颗胶囊（含 14/6 留白）都可点聚焦：留白区点击走此手势把焦点移入编辑器，
            // 按钮/编辑器本体由子视图优先消费（SwiftUI 子视图手势优先），不受影响。
            .contentShape(RoundedRectangle(cornerRadius: 20, style: .continuous))
            .onTapGesture {
                // 语音会话/压缩中编辑器被顶替，焦点不能落到看不见的编辑器上
                guard voiceStrip == nil, !isCompacting else { return }
                isFocused = true
            }
            .shadow(
                color: (voiceStrip == nil || isCompacting) ? containerTint.opacity(0.18 + streamingGlow * 0.14) : .clear,
                radius: 10 + streamingGlow * 7
            )
        }
        .frame(maxWidth: 720, alignment: .trailing)
        .padding(.horizontal, Layout.chatHorizontalPadding)
        .padding(.bottom, 24)
        .frame(maxWidth: .infinity, alignment: .center)
        .animation(.easeInOut(duration: 0.4), value: containerTint)
        .onChange(of: isStreaming) { _, streaming in
            if streaming {
                withAnimation(.easeInOut(duration: 1.6).repeatForever(autoreverses: true)) {
                    streamingGlow = 1
                }
            } else {
                withAnimation(.easeOut(duration: 0.3)) {
                    streamingGlow = 0
                }
            }
        }
        // 回焦请求挂在容器级：压缩中编辑器不在视图树里，挂在编辑器上会被吃掉。
        .onChange(of: focusToken) { _, _ in
            guard voiceStrip == nil else { return }
            if isCompacting {
                pendingFocusAfterCompacting = true
            } else {
                isFocused = true
            }
        }
        .onChange(of: isCompacting) { _, compacting in
            guard !compacting, pendingFocusAfterCompacting else { return }
            pendingFocusAfterCompacting = false
            guard voiceStrip == nil else { return }
            Task { @MainActor in
                try? await Task.sleep(for: .milliseconds(60))
                guard !Task.isCancelled, !isCompacting, voiceStrip == nil else { return }
                isFocused = true
            }
        }
    }

    /// 两行布局：编辑器全宽在上，附件托盘居中，模式/发送按钮右对齐在下。
    /// 折叠的更多操作（statusRowExtras）展开时插在按钮行上方，同一胶囊内，
    /// 宽度受胶囊约束——窄窗也不会戳出框。
    private var twoRowLayout: some View {
        VStack(spacing: 6) {
            if isCompacting {
                compactingPlaceholder
            } else if let voiceStrip {
                voiceStrip
            } else {
                editor
            }
            if voiceStrip == nil {
                attachmentTray(context)
                statusRowExtras(context)
            }
            HStack(spacing: 4) {
                if voiceStrip != nil {
                    // 语音模式：只剩「按住说 / 退出语音对话 / 停止」，整组水平居中
                    Spacer(minLength: 0)
                    statusRow(context)
                    trailingActions(context)
                    Spacer(minLength: 0)
                } else {
                    bottomLeading(context)
                    Spacer(minLength: 0)
                    statusRow(context)
                    trailingActions(context)
                }
            }
        }
    }

    /// 压缩中：输入区让位给占位提示（形态 C：灰字无 spinner），高度沿用当前草稿（封顶 4 行）
    /// 避免多行草稿压缩时输入栏塌缩；草稿仍在 `text` 绑定里，压缩结束/失败后恢复并可编辑。
    private var compactingPlaceholder: some View {
        let scaledSize = fontSizeManager.scaledSize
        let font = NSFont.systemFont(ofSize: scaledSize)
        let lineHeight = font.ascender + abs(font.descender) + font.leading
        let textWidth = max(barWidth - 12, 1)
        let contentHeight = measuredHeight(text, width: textWidth, font: font)
        let placeholderHeight = min(max(contentHeight, lineHeight), lineHeight * 4)
        return HStack(alignment: .top, spacing: 0) {
            Text("正在压缩上下文…")
                .font(.system(size: scaledSize))
                .foregroundStyle(.secondary)
            Spacer(minLength: 0)
        }
        .frame(height: placeholderHeight, alignment: .topLeading)
        .padding(.horizontal, 6)
        .padding(.vertical, 6)
        .accessibilityIdentifier("chat.compactingPlaceholder")
    }

    private var editor: some View {
        let scaledSize = fontSizeManager.scaledSize
        let font = NSFont.systemFont(ofSize: scaledSize)
        let lineHeight = font.ascender + abs(font.descender) + font.leading
        let textWidth = max(barWidth - 12, 1)
        let contentHeight = measuredHeight(text, width: textWidth, font: font)
        let editorHeight = min(max(contentHeight, lineHeight), lineHeight * 4)
        return TextEditor(text: $text)
            .focused($isFocused)
            .accessibilityIdentifier("chat.input")
            .onChange(of: text) { _, newText in
                if pendingHistoryCaret {
                    pendingHistoryCaret = false
                    moveChatEditorCaretToEnd(matching: newText)
                }
                idleTask?.cancel()
                if !isEditing {
                    isEditing = true
                }
                idleTask = Task {
                    try? await Task.sleep(for: .seconds(5))
                    guard !Task.isCancelled else { return }
                    isEditing = false
                }
            }
            .onChange(of: isFocused) { _, new in
                // 焦点态往上报（ChatView 统一写 ChatInputFocus，供 ⌘V 粘贴判定）
                onFocusChange?(new)
                if !new {
                    idleTask?.cancel()
                    isEditing = false
                }
            }
            .onDisappear {
                // 输入框被移除（切页/收起）时焦点态不会自己变，留着会误判 ⌘V 该接管
                onFocusChange?(false)
            }
            // ↑/↓：发送历史召回。↑ 只在空草稿或光标在全文开头时接管；↓ 只在浏览历史时。
            // 带修饰键的箭头（选区/按词跳）与输入法组词一律放行给编辑器。
            .onKeyPress(.upArrow, phases: .down) { keyPress in
                guard chatHistoryModifiersAllowed(keyPress.modifiers), !isIMEComposing else { return .ignored }
                let before = text
                guard onHistoryNavigate?(true, chatEditorIsAtDocumentStart()) == true else { return .ignored }
                if text != before { pendingHistoryCaret = true }
                return .handled
            }
            .onKeyPress(.downArrow, phases: .down) { keyPress in
                guard chatHistoryModifiersAllowed(keyPress.modifiers), !isIMEComposing else { return .ignored }
                let before = text
                guard onHistoryNavigate?(false, false) == true else { return .ignored }
                if text != before { pendingHistoryCaret = true }
                return .handled
            }
            // Return：单独按发送；Shift+Return / Option+Return 换行（放行给 TextEditor）。
            // 流式中也放行：由上层决定直接发还是排队（见 ChatViewModel.sendDraft）。
            .onKeyPress(.return, phases: .down) { keyPress in
                let modifiers = keyPress.modifiers
                guard !modifiers.contains(.shift), !modifiers.contains(.option) else { return .ignored }
                // IME 组合态下交给输入法确认。
                if isIMEComposing {
                    return .ignored
                }
                if text.trimmingCharacters(in: .whitespaces).isEmpty {
                    return .handled
                }
                DispatchQueue.main.async {
                    onSend()
                }
                return .handled
            }
            // Tab（仅输入框聚焦时）：循环计划模式（关/计划）。焦点不在聊天输入框时（PiP 收起/浏览器/地址栏）不会触发。
            // 流式进行中不响应，避免回合中途误切模式（胶囊点击不受影响）。
            .onKeyPress(.tab, phases: .down) { _ in
                guard !isStreaming else { return .handled }
                onToggleMode()
                return .handled
            }
            // ⌃C（仅输入框聚焦时）：清空草稿（文字与待发图片）。⌘C（复制）不受影响。
            .onKeyPress(KeyEquivalent("c"), phases: .down) { keyPress in
                guard keyPress.modifiers.contains(.control) else { return .ignored }
                onClearAll?()
                return .handled
            }
            .scrollContentBackground(.hidden)
            // 多行溢出、框内滚动时隐藏滚动条；用 .never 而非 .hidden——.hidden 在
            // macOS 接上带滚轮鼠标后仍会把滚动条带回来，.never 才不看指点设备一律隐藏。
            .scrollIndicators(.never, axes: .vertical)
            .font(.system(size: scaledSize))
            .frame(height: editorHeight)
            .background(InputBarScrollHider(reapplyToken: "\(barWidth)-\(scaledSize)"))
            .padding(.leading, 6)
            .padding(.trailing, 6)
            .padding(.vertical, 6)
    }

    /// 用独立 TextKit 栈按宽度算折行高度，不依赖 TextEditor 内部视图（其 ideal
    /// height 会被 SwiftUI 缓存，宽度变化后不重算）。
    private func measuredHeight(_ text: String, width: CGFloat, font: NSFont) -> CGFloat {
        let storage = NSTextStorage(attributedString: NSAttributedString(
            string: text.isEmpty ? " " : text,
            attributes: [.font: font]
        ))
        let container = NSTextContainer(size: CGSize(width: width, height: .greatestFiniteMagnitude))
        container.lineFragmentPadding = 0
        let manager = NSLayoutManager()
        manager.addTextContainer(container)
        storage.addLayoutManager(manager)
        manager.ensureLayout(for: container)
        return ceil(manager.usedRect(for: container).height)
    }
#endif

    // MARK: - iOS 分支（保持原交互，按钮由外部注入）

#if os(iOS)
    private var iOSBody: some View {
        VStack(alignment: .trailing, spacing: 0) {
            HStack(alignment: .center, spacing: 8) {
                if isCompacting {
                    Text("正在压缩上下文…")
                        .font(.system(size: fontSizeManager.scaledSize))
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.leading, 12)
                        .padding(.trailing, 12)
                        .padding(.vertical, 8)
                        .background(Color("surfaceInput"))
                        .cornerRadius(16)
                        .accessibilityIdentifier("chat.compactingPlaceholder")
                } else {
                    CustomTextView(
                        text: $text,
                        dismissKeyboardToken: dismissKeyboardToken,
                        isDisabled: false,
                        placeholder: "输入消息...",
                        fontSize: fontSizeManager.scaledSize,
                        onSubmit: {
                            if hasText {
                                onSend()
                            }
                        }
                    )
                    .padding(.leading, 12)
                    .padding(.trailing, 12)
                    .padding(.vertical, 8)
                    .background(Color("surfaceInput"))
                    .cornerRadius(16)
                }

                trailingActions(context)
            }
            .padding(.horizontal, Layout.chatHorizontalPadding)
            .padding(.vertical, 12)
        }
        .frame(maxWidth: .infinity)
    }
#endif
}

#if os(macOS)
/// 方向键历史只认裸箭头：⌘/⌥/⇧/⌃ 分别给快捷键、按词/选区，不能吞。
func chatHistoryModifiersAllowed(_ modifiers: EventModifiers) -> Bool {
    modifiers.intersection([.command, .option, .shift, .control]).isEmpty
}

/// 聊天输入框的光标是否在全文最开头（无选区）。调用点保证 TextEditor 正持有焦点。
func chatEditorIsAtDocumentStart() -> Bool {
    guard let textView = NSApp.keyWindow?.firstResponder as? NSTextView else { return false }
    let range = textView.selectedRange()
    return range.length == 0 && range.location == 0
}

/// 文本真正写进 NSTextView 后再把光标放到末尾，否则继续打字会插到开头。
/// 没写进去就隔 10ms 重试（最多 5 次）；期间用户开始改字（string 对不上）就停手。
func moveChatEditorCaretToEnd(matching expected: String) {
    func attempt(_ remaining: Int) {
        guard let textView = NSApp.keyWindow?.firstResponder as? NSTextView,
              textView.string == expected else {
            guard remaining > 0 else { return }
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.01) { attempt(remaining - 1) }
            return
        }
        let end = (expected as NSString).length
        textView.setSelectedRange(NSRange(location: end, length: 0))
        textView.scrollRangeToVisible(NSRange(location: end, length: 0))
    }
    DispatchQueue.main.async { attempt(5) }
}

/// 调整 TextEditor 内部的 AppKit 视图：把 NSTextView 的 `lineFragmentPadding` /
/// `textContainerInset` 归零，使真实文本可用宽 == `measuredHeight` 假设的宽（两者都用零内边距）。
/// 否则 AppKit 默认 lineFragmentPadding=5 会让真实折行比测量早 10pt，
/// 文字已折到第二行时测量仍算一行，输入框不加高（要多打 1~2 字才跳）。
/// 布局切换/宽度/字号变化会重建 TextEditor 的内部视图（恢复默认值），
/// 因此传入 reapplyToken：token 变化时 updateNSView 重新应用。
/// （滚动条隐藏不在此处，改由 TextEditor 上的 `.scrollIndicators(.never, axes: .vertical)` 负责。）
struct InputBarScrollHider: NSViewRepresentable {
    /// 变化即触发重新应用。
    var reapplyToken: String

    func makeNSView(context: Context) -> NSView {
        NSView()
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        apply(from: nsView)
    }

    private func apply(from nsView: NSView) {
        DispatchQueue.main.async {
            guard let root = nsView.superview else { return }
            var queue: [NSView] = [root]
            while !queue.isEmpty {
                let view = queue.removeFirst()
                if let textView = view as? NSTextView {
                    textView.textContainerInset = .zero
                    textView.textContainer?.lineFragmentPadding = 0
                }
                queue.append(contentsOf: view.subviews)
            }
        }
    }
}
#endif

// MARK: - Previews

#Preview("Idle") {
    @Previewable @State var text = ""
    @Previewable @State var isEditing = false

    VStack {
        Spacer()
        InputBar(
            text: $text,
            isEditing: $isEditing,
            isStreaming: false,
            onSend: {},
            onStop: {}
        ) { ctx in
            HStack(spacing: 4) {
                ModePill(context: ctx, mode: .off) {}
            }
        } trailingActions: { ctx in
            SendStopButton(context: ctx, isStreaming: false, canSend: ctx.canSend, onSend: {}, onStop: {})
        }
    }
    .frame(height: 260)
    .environmentObject(FontSizeManager.shared)
}

#Preview("Compacting（形态 C）") {
    @Previewable @State var text = "帮我再对比一下 X-M5 和 X-T30 III……"
    @Previewable @State var isEditing = false

    VStack {
        Spacer()
        InputBar(
            text: $text,
            isEditing: $isEditing,
            isStreaming: false,
            containerTint: Color("appAccent"),
            hasAttachments: false,
            isCompacting: true,
            onSend: {},
            onStop: {},
            statusRow: { ctx in
                HStack(spacing: 4) {
                    ModePill(context: ctx, mode: .normal) {}
                    CompactPill(context: ctx, isEnabled: true, isCompacting: true, action: {})
                }
            },
            statusRowExtras: { _ in EmptyView() },
            trailingActions: { ctx in
                SendStopButton(
                    context: ctx,
                    isStreaming: false,
                    canSend: ctx.canSend,
                    isCompacting: true,
                    onSend: {},
                    onStop: {}
                )
            },
            bottomLeading: { _ in EmptyView() },
            attachmentTray: { _ in EmptyView() }
        )
    }
    .frame(height: 260)
    .background(Color("chatBackground"))
    .environmentObject(FontSizeManager.shared)
}

#Preview("Streaming") {
    @Previewable @State var text = "正在思考..."
    @Previewable @State var isEditing = false

    VStack {
        Spacer()
        InputBar(
            text: $text,
            isEditing: $isEditing,
            isStreaming: true,
            onSend: {},
            onStop: {}
        ) { ctx in
            HStack(spacing: 4) {
                ModePill(context: ctx, mode: .normal) {}
            }
        } trailingActions: { ctx in
            SendStopButton(context: ctx, isStreaming: true, canSend: true, onSend: {}, onStop: {})
        }
    }
    .frame(height: 260)
    .environmentObject(FontSizeManager.shared)
}

#Preview("Agent Menu (expanded)") {
    @Previewable @State var text = ""
    @Previewable @State var isEditing = false

    VStack {
        Spacer()
        InputBar(
            text: $text,
            isEditing: $isEditing,
            isStreaming: false,
            onSend: {},
            onStop: {}
        ) { ctx in
            HStack(spacing: 4) {
                ModePill(context: ctx, mode: .off) {}
                AgentPickerButton(
                    context: ctx,
                    activeAgentID: "agent-active",
                    activeAgentName: "生活管家",
                    agents: [
                        InputBarAgent(
                            id: "agent-active",
                            userId: "u1",
                            name: "生活管家",
                            systemPrompt: "负责生活记录的智能体",
                            summary: "记账、提醒、日程",
                            model: "deepseek-v4-flash",
                            paramsJson: nil,
                            createdAt: "2026-08-01T10:00:00Z",
                            active: true
                        ),
                        InputBarAgent(
                            id: "agent-reader",
                            userId: "u1",
                            name: "读书助手",
                            systemPrompt: "读书方法论的智能体",
                            summary: "读书、拆书、笔记",
                            model: "deepseek-v4-flash",
                            paramsJson: nil,
                            createdAt: "2026-07-20T10:00:00Z",
                            active: false
                        ),
                        InputBarAgent(
                            id: "agent-dev",
                            userId: "u1",
                            name: "代码评审官",
                            systemPrompt: "评审代码的智能体",
                            summary: "评审、重构、测试",
                            model: "deepseek-v4-pro",
                            paramsJson: nil,
                            createdAt: "2026-07-01T10:00:00Z",
                            active: false
                        ),
                        InputBarAgent(
                            id: "agent-translator",
                            userId: "u1",
                            name: "翻译官",
                            systemPrompt: "翻译校对的智能体",
                            summary: "翻译、润色、校对",
                            model: "deepseek-v4-flash",
                            paramsJson: nil,
                            createdAt: "2026-06-15T10:00:00Z",
                            active: false
                        )
                    ],
                    hasMore: true,
                    initiallyPresented: true
                )
                EphemeralPill(context: ctx, isOn: false, isBlank: true) {}
            }
        } trailingActions: { ctx in
            SendStopButton(context: ctx, isStreaming: false, canSend: ctx.canSend, onSend: {}, onStop: {})
        }
    }
    .frame(height: 460)
    .environmentObject(FontSizeManager.shared)
}
