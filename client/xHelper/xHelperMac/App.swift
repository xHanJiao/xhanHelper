import SwiftUI
import AppKit
import WebKit
import AVFoundation

extension Notification.Name {
    static let holdToQuitChanged = Notification.Name("HoldToQuitChanged")
}

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate {
    /// 主窗口（`Window` 那一个，唯一）。只有它要套透明机身底；⌘, 设置窗保持系统原生（见 configureWindow）。
    static weak var primaryWindow: NSWindow?

    private(set) var isHoldingQuit = false
    private(set) var holdProgress: Double = 0
    private var quitTimer: Timer?
    private var isQuittingByHold = false

    func applicationDidFinishLaunching(_ notification: Notification) {
        // dev 视觉标识（UI-7）：Dock 图标右下角打一个 dev 角标（两个 .app 图标否则一模一样）。
        applyDevIconBadgeIfNeeded()

        #if DEBUG
        // P0b：Debug 测试实例的本地命令桥（只认 --test-bridge + 测试实例；默认不启动）。
        XHTestBridge.shared.startIfRequested()
        // CEF 合成冒烟（隐藏入口、无菜单项）：⌃⌥⌘B。
        // 见 docs/design/mac-apps/browser-chromium-migration.md 第十三章
        NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
            guard event.keyCode == 11,
                  event.modifierFlags.intersection([.control, .option, .command])
                    == [.control, .option, .command]
            else { return event }
            CefSmokeWindowController.shared.show()
            return nil
        }

        // 同一个冒烟窗的免手按入口：`open <app> --args --cef-smoke[=https://某站]`。
        // 让 agent 能自己跑一遍（合成按键要系统自动化权限，跑不了），也方便指定要验的站。
        if let arg = ProcessInfo.processInfo.arguments.first(where: { $0.hasPrefix("--cef-smoke") }) {
            let url = arg.split(separator: "=", maxSplits: 1).count == 2
                ? String(arg.split(separator: "=", maxSplits: 1)[1])
                : nil
            DispatchQueue.main.async { CefSmokeWindowController.shared.show(urlString: url) }
        }

        // 四层伪装的回归探针：`open <app> --args --cef-probe[=回显请求头的地址]`。
        // 落盘 `cef-probe.json` 后自己退出（由 scripts/cef-regression.sh 判读）；不需要后端。
        if let arg = ProcessInfo.processInfo.arguments.first(where: { $0.hasPrefix("--cef-probe") }) {
            let parts = arg.split(separator: "=", maxSplits: 1)
            let url = parts.count == 2 ? String(parts[1]) : "https://httpbin.org/headers"
            DispatchQueue.main.async { CefSmokeWindowController.shared.runProbe(urlString: url) }
            return
        }

        // 无痕会话隔离探针：`open <app> --args --cef-incognito-probe=<fixture URL>`。
        // 落盘 `cef-incognito-probe.json` 后自己退出（由 scripts/cef-regression.sh 判读）；不需要后端。
        if let arg = ProcessInfo.processInfo.arguments.first(where: { $0.hasPrefix("--cef-incognito-probe") }) {
            let parts = arg.split(separator: "=", maxSplits: 1)
            let url = parts.count == 2 ? String(parts[1]) : ""
            DispatchQueue.main.async { CefSmokeWindowController.shared.runIncognitoProbe(urlString: url) }
            return
        }

        // 第一问题探针：CEF 进程内 CDP（Runtime.evaluate / DOM / AX / Input / isolated world）。
        // `--cef-devtools-probe=<url>` 跑完写 cef-devtools-probe.json 后退出，不需要后端。
        if let arg = ProcessInfo.processInfo.arguments.first(where: { $0.hasPrefix("--cef-devtools-probe") }) {
            let parts = arg.split(separator: "=", maxSplits: 1)
            let url = parts.count == 2 ? String(parts[1]) : "about:blank"
            DispatchQueue.main.async { CefSmokeWindowController.shared.runDevToolsProbe(urlString: url) }
            return
        }

        // 第三问题探针：CEF 指纹残留（UA-CH / worker / ServiceWorker / 窗口尺寸 / CDP 原生覆盖）。
        // `--cef-fingerprint-probe=<url>` 跑完写 cef-fingerprint-probe.json 后退出，不需要后端。
        if let arg = ProcessInfo.processInfo.arguments.first(where: { $0.hasPrefix("--cef-fingerprint-probe") }) {
            let parts = arg.split(separator: "=", maxSplits: 1)
            let url = parts.count == 2 ? String(parts[1]) : "about:blank"
            DispatchQueue.main.async { CefSmokeWindowController.shared.runFingerprintProbe(urlString: url) }
            return
        }
        #endif

        // 本地模式：先把内嵌后端拉起来（窗口秒开，后端在后台初始化）。
        // 未配密钥时不起后端——先走首次配置（UI-1），配置完成后再 start。
        if LocalBackendManager.isActive && LocalBackendManager.shared.isConfigured {
            LocalBackendManager.shared.start()
        }

        // 任意交互刷新空闲计时（Touch ID 空闲锁，UI-10）。
        NSEvent.addLocalMonitorForEvents(
            matching: [.keyDown, .leftMouseDown, .rightMouseDown, .scrollWheel]
        ) { event in
            LocalLockController.shared.noteActivity()
            return event
        }

        NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
            guard let self,
                  event.keyCode == 12,
                  event.modifierFlags.intersection(.deviceIndependentFlagsMask) == .command
            else { return event }

            if isHoldingQuit {
                return nil
            }
            startQuitHold()
            return nil
        }
        NSEvent.addLocalMonitorForEvents(matching: .keyUp) { [weak self] event in
            if event.keyCode == 12,
               event.modifierFlags.intersection(.deviceIndependentFlagsMask) == .command {
                self?.cancelQuitHold()
            }
            return event
        }

        NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
            // 浮层（diff 放大预览 / 大图）打开时，Esc 先收起浮层，不落到下面的「Esc=拒绝」
            if event.keyCode == 53, LightboxCenter.shared.content != nil {
                LightboxCenter.shared.dismiss()
                return nil
            }

            // L3 工具确认：Tab=允许，Esc=拒绝（无需 Command，优先级最高）。
            // 作用于队列队首（多条并发到时逐条处理），移除后自动轮到下一条，连按安全。
            // 全屏输入展开时 Esc 归它（收起面板），不能再当「拒绝」吞掉。
            if AppShortcutBridge.shared.confirmationPending?() == true {
                if event.keyCode == 48, !ChatInputFocus.shared.expandedComposerActive { // Tab
                    AppShortcutBridge.shared.resolveConfirmation?(true)
                    return nil
                }
                if event.keyCode == 53, !ChatInputFocus.shared.expandedComposerActive { // Esc
                    AppShortcutBridge.shared.resolveConfirmation?(false)
                    return nil
                }
            }

            // Esc：浏览器查找栏打开时关闭（无需 Command 修饰）
            if event.keyCode == 53,
               BrowserFindCoordinator.shared.isPresented,
               BrowserFocus.isFocused() {
                BrowserFindCoordinator.shared.close()
                return nil
            }

            // Ctrl+1–9：跳右栏 tab（⌃9 = 最后一个）。仅侧栏打开时生效，焦点无关。
            // 必须放在下面那道 `.command` guard **之前**：这里要求修饰键恰好是 .control。
            // 与顶栏导航的 ⌘1–9 不冲突：面板导航那组是 .command。
            if !event.isARepeat,
               NSApp.modalWindow == nil,
               event.modifierFlags.intersection([.control, .shift, .option, .command]) == .control,
               let rs = BrowserToolProvider.shared.rightSidebar,
               rs.isOpen, rs.hasTabs,
               let position = Self.tabPosition(for: event.keyCode) {
                rs.activateTab(atPosition: position)
                return nil
            }

            guard event.modifierFlags.contains(.command),
                  !event.isARepeat
            else { return event }

            // Cmd+Shift+/（⇧⌘/）：打开帮助。SwiftUI 的 keyboardShortcut 在 Help 菜单组上
            // 不写菜单键等价（真机 AXMenuItemCmdChar 为空），这里按 keyCode 兜底（44 = "/"）。
            if event.keyCode == 44,
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil {
                NotificationCenter.default.post(name: .xhanShowHelp, object: nil)
                return nil
            }

            // Cmd+Shift+B：切换右侧栏（焦点无关，无模态时生效，对齐 VS Code）
            if event.keyCode == 11,
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil {
                BrowserToolProvider.shared.rightSidebar?.toggle()
                return nil
            }

            // Cmd+Shift+M：最大化/还原侧栏内容（焦点无关，无模态时生效；侧栏未开时静默不生效）。
            // M 与系统 Cmd+M（最小化窗口）语义对仗，方便记忆。
            if event.keyCode == 46,
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil,
               BrowserToolProvider.shared.rightSidebar?.isOpen == true {
                BrowserToolProvider.shared.rightSidebar?.isPipChat.toggle()
                return nil
            }

            // Cmd+Shift+E：展开/收起 PiP 聊天悬浮球（仅 PiP 生效；未进 PiP 时静默不生效）。
            if event.keyCode == 14,                                    // 14 = E
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil,
               BrowserToolProvider.shared.rightSidebar?.isPipChat == true {
                BrowserToolProvider.shared.rightSidebar?.pipCollapsed.toggle()
                return nil
            }

            // Cmd+N：新建对话（焦点无关，无模态时生效）
            if event.keyCode == 45,
               !event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil {
                AppShortcutBridge.shared.onNewChat?()
                return nil
            }

            // Cmd+T / Cmd+Shift+T：焦点无关，有 tab 或有关掉的 tab 可恢复时生效。
            // NSApp.modalWindow == nil：模态弹窗（NSAlert.runModal）期间不触发——避免模态 run loop 内改浏览器层级。
            // 「退出」后两者皆空 → Cmd+T 不响应（要从浏览面板重新进浏览器）。
            if event.keyCode == 17,
               NSApp.modalWindow == nil,
               (BrowserToolProvider.shared.rightSidebar?.hasTabs == true
                || BrowserToolProvider.shared.hasRestorableTab) {
                if event.modifierFlags.contains(.shift) {
                    BrowserToolProvider.shared.restoreLastClosedTab()
                } else {
                    BrowserToolProvider.shared.openBlankTab(incognito: BrowserToolProvider.shared.preferredNewTabIncognito)
                }
                return nil
            }

            // Cmd+Shift+[ / Cmd+Shift+]：切换上一个/下一个 tab（焦点无关；仅侧栏打开时生效）
            if (event.keyCode == 33 || event.keyCode == 30),
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil,
               let rs = BrowserToolProvider.shared.rightSidebar,
               rs.isOpen, rs.hasTabs {
                rs.switchTab(delta: event.keyCode == 33 ? -1 : 1)
                return nil
            }

            // Cmd+Shift+↑ / Cmd+Shift+↓：会话列表上/下切换（焦点无关，无模态时生效；
            // 已通过上方 guard 的 !isARepeat 拦截按住重复）
            if event.keyCode == 126 || event.keyCode == 125,
               event.modifierFlags.contains(.shift),
               NSApp.modalWindow == nil {
                AppShortcutBridge.shared.onSwitchConversation?(event.keyCode == 126 ? -1 : 1)
                return nil
            }

            // Cmd+W：全局拦截，禁用默认"关闭窗口"菜单快捷键（防止误触退出）。
            // 顺位：侧栏当前 tab → 浏览器聚焦的当前 tab → 忽略。
            //
            // **不看键盘焦点**（`ChatInputFocus` / 网页内 `BrowserFocus`）：`activeTabId` 就是用户
            // 眼前那个 tab，焦点停在哪不改变这份意图。曾按 `ChatInputFocus` 拦过，但那个标记只由
            // InputBar 的 `@FocusState` 写，焦点落到 WKWebView / tab 条按钮这类非 SwiftUI 视图后
            // 不回 false，于是非网页 tab 的关闭路径被永久堵死（docs/bugs/070）。
            if event.keyCode == 13 {
                // 侧栏收起时不关（tab 不可见，静默关掉会很意外）；分屏下退回浏览器语义——
                // 两窗格同时在，activeTabId 未必是眼前那个，灵阅用 X 关。
                if let rs = BrowserToolProvider.shared.rightSidebar,
                   rs.isOpen,
                   rs.splitTabIds.isEmpty,
                   let id = rs.activeTabId,
                   rs.activeTab?.kind != .home {
                    // 一条入口覆盖三种收尾：网页 session teardown + 恢复栈 / 灵阅恢复栈 / 其余 onClose
                    BrowserToolProvider.shared.closeTab(id)
                } else if BrowserFocus.isFocused() {
                    BrowserToolProvider.shared.closeActiveTab()
                } else {
                    LogBuffer.shared.diag("[Shortcut] ⌘W 未处理：\(BrowserFocus.diagnosis())")
                }
                return nil
            }

            // Cmd+V：聊天输入框聚焦且剪贴板里有图时接管（图进待发附件，不落成文本）。
            // 其余情况一律放行给 TextEditor —— 普通粘字、PiP 小窗粘贴都走原路。
            if event.keyCode == 9,
               event.modifierFlags.intersection(.deviceIndependentFlagsMask) == .command,
               ChatInputFocus.shared.isFocused,
               NSApp.modalWindow == nil,
               let datas = Self.pasteboardImages() {
                AppShortcutBridge.shared.onPasteImages?(datas)
                return nil
            }

            // 浏览器聚焦时拦截浏览器快捷键（事件不下发 → 工具栏 keyboardShortcut/默认菜单不触发）
            if BrowserFocus.isFocused() {
                // ⇧ 是右栏 tab 的地盘（⌘⇧[ / ]）：侧栏收着时那两个键应该什么都不做，
                // 不能被这里当成后退/前进（review P2）。
                let hasShift = event.modifierFlags.contains(.shift)
                switch event.keyCode {
                case 33 where !hasShift: // Cmd+[ 后退
                    BrowserToolProvider.shared.activePage?.goBack()
                    return nil
                case 30 where !hasShift: // Cmd+] 前进
                    BrowserToolProvider.shared.activePage?.goForward()
                    return nil
                case 15: // Cmd+R 刷新
                    BrowserToolProvider.shared.activePage?.reload()
                    return nil
                case 24: // Cmd+= 页面放大
                    Self.zoomActivePage(by: 0.1)
                    return nil
                case 27: // Cmd+- 页面缩小
                    Self.zoomActivePage(by: -0.1)
                    return nil
                case 29: // Cmd+0 缩放复位（对齐 Chrome）
                    BrowserToolProvider.shared.activePage?.setZoomScale(1.0)
                    return nil
                case 3: // Cmd+F 页内查找（WK / CEF 都接）
                    if let page = BrowserToolProvider.shared.activePage {
                        BrowserFindCoordinator.shared.requestShow(page)
                    }
                    return nil
                case 5: // Cmd+G / Cmd+Shift+G 查找跳转（栏显示时才拦截）
                    guard BrowserFindCoordinator.shared.isPresented else { break }
                    if event.modifierFlags.contains(.shift) {
                        BrowserFindCoordinator.shared.previous()
                    } else {
                        BrowserFindCoordinator.shared.next()
                    }
                    return nil
                case 2: // Cmd+D 收藏/取消收藏当前页（对齐 Chrome）
                    Self.toggleBookmarkForActivePage()
                    return nil
                default:
                    break
                }
            } else if Self.isBrowserShortcutKey(event.keyCode) {
                // 诊断：浏览器快捷键因焦点路由被跳过
                let rs = BrowserToolProvider.shared.rightSidebar
                pipLog("shortcut key=\(event.keyCode) skipped: browserNotFocused activeTab=\(rs?.activeTabId ?? "nil") tabs=\(rs?.tabs.count ?? 0) webViewWindow=\(BrowserToolProvider.shared.activeWebView?.window != nil)")
            }

            if event.keyCode == 24 {
                FontSizeManager.shared.increase()
                return nil
            }
            if event.keyCode == 27 {
                FontSizeManager.shared.decrease()
                return nil
            }
            return event
        }

        // 全局按住说话：双 ⌘（app 级常驻，关窗 / PiP 收起也活着）；
        // ⌃⌥V 保留作备用（Carbon 免辅助功能授权，也能吞键）。
        VoiceHotKeyController.shared.start()
        if !GlobalHotKey.registerVoicePushToTalk(
            onPress: { VoiceHotKeyController.shared.hotKeyDown() },
            onRelease: { VoiceHotKeyController.shared.hotKeyUp() }
        ) {
            LogBuffer.shared.warning("[hotkey] ⌃⌥V 注册失败（可能被其它 app 占用），备用热键不可用")
        }
    }

    /// 浏览器页面缩放（Cmd+±，钳制 0.5x–2.5x）。走内核协议：WK 是 `pageZoom`，CEF 是 zoom level。
    private static func zoomActivePage(by delta: Double) {
        guard let page = BrowserToolProvider.shared.activePage else { return }
        page.setZoomScale(min(max(page.zoomScale + delta, 0.5), 2.5))
    }

    /// ⌃1–9 的 keyCode → 序号（1–9，9 = 最后一个）。
    ///
    /// 用 keyCode 而不是字符：数字键在键盘布局不同时字符会变，keyCode 是物理键位。
    private static func tabPosition(for keyCode: UInt16) -> Int? {
        switch keyCode {
        case 18: return 1
        case 19: return 2
        case 20: return 3
        case 21: return 4
        case 23: return 5
        case 22: return 6
        case 26: return 7
        case 28: return 8
        case 25: return 9
        default: return nil
        }
    }

    /// 收藏/取消收藏当前页（Cmd+D，与地址栏星标按钮逻辑一致）
    private static func toggleBookmarkForActivePage() {
        guard let page = BrowserToolProvider.shared.activePage,
              let url = page.url,
              let scheme = url.scheme?.lowercased(),
              scheme == "http" || scheme == "https" else { return }
        BookmarkStore.shared.toggle(title: page.title ?? url.host ?? "", url: url.absoluteString)
    }

    /// 读剪贴板里的图片字节：Finder 复制的图片文件 → 位图（截图/网页复制）→ 都没有则 nil。
    ///
    /// 剪贴板同时带普通文本时不接管（从网页复制图片会带上链接/文字）：让用户拿到文本，
    /// 符合系统预期，也比默默替他决定"要图不要字"好。缩略/重编码由 ChatView 统一做。
    private static func pasteboardImages() -> [Data]? {
        let pb = NSPasteboard.general

        // Finder 复制的图片文件：剪贴板带的是文件路径文本，那不是"要粘的文字"
        if let urls = pb.readObjects(forClasses: [NSURL.self], options: nil) as? [URL] {
            let datas = urls
                .filter { $0.isFileURL && imageExtensions.contains($0.pathExtension.lowercased()) }
                .compactMap { try? Data(contentsOf: $0) }
            if !datas.isEmpty { return datas }
        }

        if let text = pb.string(forType: .string)?.trimmingCharacters(in: .whitespacesAndNewlines),
           !text.isEmpty,
           !text.hasPrefix("/"),
           !text.hasPrefix("file://") {
            return nil
        }

        // 截图给的是 TIFF；网页复制的图常带 PNG。TIFF 由 ImageCompressor 转成 JPEG/PNG
        if let png = pb.data(forType: .png) { return [png] }
        if let tiff = pb.data(forType: .tiff) { return [tiff] }
        return nil
    }

    /// 剪贴板/文件选择允许的图片后缀（HEIC/TIFF/BMP 会在 ChatView 里换格式，服务端只认 png/jpg/gif/webp）
    private static let imageExtensions: Set<String> = [
        "png", "jpg", "jpeg", "gif", "webp", "heic", "heif", "tiff", "tif", "bmp",
    ]

    /// 浏览器快捷键键码集合（诊断用：命中但被焦点路由跳过时打日志）
    private static func isBrowserShortcutKey(_ keyCode: UInt16) -> Bool {
        switch keyCode {
        case 33, 30, 15, 24, 27, 3, 5, 2:
            return true
        default:
            return false
        }
    }

    /// 拦截窗口缩放：宽度不得低于要求的最小内容宽（+ 窗口 chrome）。
    /// 这是**第二道**栅栏：SwiftUI 会把根视图声明的 min 落到 AppKit `contentMinSize`（主约束），
    /// 但 delegate 只覆盖「用户拖拽」这条路径（程序化 setFrame / zoom / 系统平铺都走不到），
    /// 所以两者都留着 —— 值只有一个来源：`WindowMinWidthStore`（见 docs/bugs/033）。
    /// 顶栏是 VStack 最宽子项，漏算会让窗口缩到比顶栏还窄 → 顶栏溢出居中、红绿灯压住下拉框。
    func windowWillResize(_ sender: NSWindow, to frameSize: NSSize) -> NSSize {
        let contentWidth = sender.contentView?.frame.width ?? sender.frame.width
        let chrome = sender.frame.width - contentWidth
        let minFrameWidth = WindowMinWidthStore.shared.width + chrome
        return NSSize(width: max(frameSize.width, minFrameWidth), height: frameSize.height)
    }

    // MARK: 红 X 关闭窗口

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        // 驻留（改动点 9 / UI-9）：红 X 只关窗，app 与本地后端继续在后台跑；
        // Cmd+Q（长按 / 右键退出）才真正终止。首次关窗给小浮窗提示。
        ResidentHint.showIfNeeded()
        return true
    }

    // 关窗后点 Dock 图标回来：必须手动唤回主窗口，别删。
    // CEF 的 1×1 透明 parking window 一直 isVisible，系统因此报 hasVisibleWindows = true，
    // SwiftUI 的 `Window` 场景会以为还有窗口、跳过恢复（docs/bugs/092）。
    // 单窗口 `Window` 下手动 orderFront 不会像当年 `WindowGroup` 那样多开一个（docs/bugs/038）。
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        guard let window = Self.primaryWindow else { return false }
        if window.isMiniaturized {
            window.deminiaturize(nil)
        } else if !window.isVisible {
            window.makeKeyAndOrderFront(nil)
        }
        return true
    }

    /// 驻留：关掉最后一个窗口也不退出（后台任务继续跑）。
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        false
    }

    // MARK: 长按 Cmd+Q 退出

    private func startQuitHold() {
        isHoldingQuit = true
        holdProgress = 0
        postQuitHoldChange()
        let holdDuration: TimeInterval = 0.5
        let interval: TimeInterval = 1.0 / 60.0
        quitTimer = Timer.scheduledTimer(withTimeInterval: interval, repeats: true) { [weak self] timer in
            guard let self else { timer.invalidate(); return }
            self.holdProgress += interval / holdDuration
            if self.holdProgress >= 1.0 {
                timer.invalidate()
                self.quitTimer = nil
                self.holdProgress = 1.0
                self.postQuitHoldChange()
                self.isQuittingByHold = true
                NSApp.terminate(nil)
                DispatchQueue.main.async {
                    self.isHoldingQuit = false
                    self.holdProgress = 0
                    self.postQuitHoldChange()
                }
            } else {
                self.postQuitHoldChange()
            }
        }
    }

    private func cancelQuitHold() {
        guard isHoldingQuit else { return }
        quitTimer?.invalidate()
        quitTimer = nil
        isHoldingQuit = false
        holdProgress = 0
        postQuitHoldChange()
    }

    private func postQuitHoldChange() {
        NotificationCenter.default.post(
            name: .holdToQuitChanged,
            object: nil,
            userInfo: ["isActive": isHoldingQuit, "progress": holdProgress]
        )
    }

    func applicationWillBecomeActive(_ notification: Notification) {
        for window in NSApp.windows {
            Self.configureWindow(window)
        }
    }

    func applicationDidBecomeActive(_ notification: Notification) {
        for window in NSApp.windows {
            Self.configureWindow(window)
        }
        LocalLockController.shared.lockOnActivate()
    }

    func applicationDidResignActive(_ notification: Notification) {
        LocalLockController.shared.noteResignActive()
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        let resources = MCPManager.shared.activeExternalResources()

        if isQuittingByHold {
            isQuittingByHold = false
            Task.detached {
                await MCPManager.shared.shutdown(closeExternal: true)
                await MainActor.run { NSApp.reply(toApplicationShouldTerminate: true) }
            }
            return .terminateLater
        }

        if resources.isEmpty {
            Task.detached {
                await MCPManager.shared.shutdown(closeExternal: false)
                await MainActor.run { NSApp.reply(toApplicationShouldTerminate: true) }
            }
            return .terminateLater
        }

        // 非阻塞 sheet 确认（runModal 会卡主线程 → MainActor.run reply 死锁 → 外部 SIGTERM）
        confirmQuitIfNeeded { confirmed in
            if confirmed {
                Task.detached {
                    await MCPManager.shared.shutdown(closeExternal: true)
                    await MainActor.run { NSApp.reply(toApplicationShouldTerminate: true) }
                }
            } else {
                NSApp.reply(toApplicationShouldTerminate: false)
            }
        }
        return .terminateLater
    }

    func applicationWillTerminate(_ notification: Notification) {
        XHCefRuntime.endIncognitoSession()
        #if DEBUG
        XHTestBridge.shared.shutdown()
        #endif
        // 同步停内嵌后端（最多等 2 秒，超时 SIGKILL），保证不留孤儿进程占端口。
        LocalBackendManager.shared.stopBlocking()
    }

    // MARK: 退出确认（非阻塞 sheet）

    /// 退出确认 sheet 是否正在展示（防重入）
    private var isQuitConfirmShowing = false

    /// 退出确认（非阻塞 sheet）：避免 runModal 卡主线程导致终止流程死锁（→ 外部 SIGTERM）。
    /// 已有一张确认 sheet 时不再弹。
    ///
    /// 驻留态（关窗后 Cmd+Q）可能一个可见窗口都没有：此时**把主窗口叫回来**当宿主再弹 sheet，
    /// 而不是静默放行——否则助手拉起的外部 app 会被不打招呼地关掉。
    private func confirmQuitIfNeeded(completion: @escaping (Bool) -> Void) {
        guard !isQuitConfirmShowing else { return }
        let host = quitConfirmHost()
        guard let host else {
            LogBuffer.shared.warning("退出确认：没有可挂 sheet 的窗口，直接放行")
            completion(true)
            return
        }
        if !host.isVisible {
            host.makeKeyAndOrderFront(nil)
        }
        let resources = MCPManager.shared.activeExternalResources()
        let alert = NSAlert()
        alert.messageText = "退出确认"
        alert.informativeText = "退出时可能导致以下由助手启动的应用随之关闭：\n"
            + resources.map { "• \($0)" }.joined(separator: "\n")
        alert.addButton(withTitle: "确认退出")
        alert.addButton(withTitle: "取消")

        isQuitConfirmShowing = true
        alert.beginSheetModal(for: host) { response in
            self.isQuitConfirmShowing = false
            completion(response == .alertFirstButtonReturn)
        }
    }

    /// 选一个能挂 sheet 的宿主窗口（排除浮动面板；都没有则回退第一个普通窗口
    /// ——它可能只是被「关窗驻留」关掉了，叫回来即可）。
    private func quitConfirmHost() -> NSWindow? {
        if let key = NSApp.keyWindow, !(key is NSPanel) { return key }
        if let main = NSApp.mainWindow, !(main is NSPanel) { return main }
        let normal = NSApp.windows.filter { !($0 is NSPanel) && $0.canBecomeKey }
        return normal.first(where: { $0.isVisible }) ?? normal.first
    }

    /// dev 构建：给 Dock 图标右下角打一个 `dev` 角标；测试实例打 `uitest`。
    /// 两个 .app 的图标资源是同一份，不加角标在 Dock / ⌘Tab 里根本分不出谁是谁
    /// （窗口内另有顶栏 DEV 徽标；测试实例的窗口标题还会带 `[uitest:<slug>]`）。
    private func applyDevIconBadgeIfNeeded() {
        guard LocalPaths.isDev, let base = NSApp.applicationIconImage else { return }
        let size = base.size
        let label = (LocalPaths.instanceSlug == nil ? "dev" : "uitest") as NSString
        let font = NSFont.systemFont(ofSize: size.height * 0.115, weight: .bold)
        let attrs: [NSAttributedString.Key: Any] = [.font: font, .foregroundColor: NSColor.white]
        let textSize = label.size(withAttributes: attrs)
        let padX = textSize.height * 0.5
        let badgeSize = CGSize(width: textSize.width + padX * 2, height: textSize.height * 1.45)
        // 不贴死右下角：macOS 26 会给全出血图标套圆角遮罩，太靠边会被啃掉一角。
        let badgeRect = NSRect(
            x: size.width * 0.965 - badgeSize.width,
            y: size.height * 0.035,
            width: badgeSize.width,
            height: badgeSize.height
        )

        let badged = NSImage(size: size, flipped: false) { _ in
            base.draw(in: NSRect(origin: .zero, size: size))
            // 黑白角标（不引色相）：蓝底图标上无论深浅模式都读得清。
            NSColor.black.withAlphaComponent(0.75).setFill()
            NSBezierPath(roundedRect: badgeRect, xRadius: badgeRect.height / 2, yRadius: badgeRect.height / 2).fill()
            label.draw(
                at: CGPoint(x: badgeRect.minX + padX, y: badgeRect.minY + (badgeRect.height - textSize.height) / 2),
                withAttributes: attrs
            )
            return true
        }
        NSApp.applicationIconImage = badged
    }

    static func configureWindow(_ window: NSWindow) {
        // 只处理主窗口：设置窗（⌘,）要保持系统原生标题栏（D9），别被一起弄透明。
        guard window === primaryWindow else { return }
        // 场景恢复已禁用（见 Window .restorationBehavior(.disabled)），位置/尺寸改由 AppKit frame autosave 恢复。
        if window.frameAutosaveName != "main", !window.setFrameAutosaveName("main") {
            LogBuffer.shared.warning("[App] 主窗设置 frame autosave 名失败")
        }
        // 测试实例在窗口标题里带 slug：人眼（窗口菜单/AX）和 agent 都能分清是谁。
        if let slug = LocalPaths.instanceSlug {
            window.title = "xhanHelper [uitest:\(slug)]"
        } else {
            window.title = "xhanHelper"
        }
        guard window.isOpaque else { return }
        window.isOpaque = false
        window.backgroundColor = .clear
        window.contentView?.wantsLayer = true
        window.contentView?.layer?.backgroundColor = NSColor.clear.cgColor
        window.toolbar = nil
        applyTrafficLightNudge(window)
    }

    // MARK: 红绿灯微调

    /// 三个窗口按钮整体微移（**右 6 / 距窗顶 19**）。系统没有公开的偏移 API，只能改它们的 frame；
    /// 而 AppKit 每次重排标题栏（缩放、改标题、进出全屏）都会复位，所以在重排之后按记下的**系统基准**
    /// 再写一次；写的是「基准 + 偏移」、重复调用幂等，且当前值不等于上次写入值时把它当成系统新基准。
    ///
    /// 纵向**不是手写字面量**：`y = 9 − Layout.trafficLightTopFromWindow`。9 = (标题栏 32 − 按钮高 14)/2
    /// （系统把窗口按钮垂直居中于标题栏）⇒ 距窗顶 = 9 − 偏移；目标 19 由 `topBarTopGap`/胶囊高派生 ⇒ 今天 y = −10。
    /// 于是改顶栏上边距或胶囊高，红绿灯位置自动跟随，不用再手工对账。
    /// 代价：目标位置下按钮会**探出 32pt 标题栏容器 1pt**（origin.y = −1）——已实测（离屏渲染 + `hitTest`）不裁、照常可点，
    /// 属**有意依赖 AppKit 现状**；macOS 大版本改标题栏行为时要回来复验。
    /// 横向偏移的唯一来源是 `Layout.trafficLightNudgeX`（顶栏让位常量由它派生）。
    /// 真机验收：拖拽缩放 / 进出全屏 / 深浅色切换 / 关窗后点 Dock 重开。
    /// shortcut: 只 hook 了「缩放」与「退出全屏」两条复位路径（实测够用），
    ///           若发现别的路径会弹回，再加订阅 `NSWindow.didUpdateNotification`（当前值 ≠ 目标值才写）。
    private static let trafficLightNudge = CGPoint(x: Layout.trafficLightNudgeX,
                                                   y: 9 - Layout.trafficLightTopFromWindow)
    private static weak var nudgeWindow: NSWindow?
    private static var nudgeBase: [CGPoint] = []

    /// 非主窗口（⌘, 设置窗）/ 全屏态不动。
    static func applyTrafficLightNudge(_ window: NSWindow) {
        guard window === primaryWindow,
              window.styleMask.contains(.titled),
              !window.styleMask.contains(.fullScreen) else { return }
        let types: [NSWindow.ButtonType] = [.closeButton, .miniaturizeButton, .zoomButton]
        if nudgeWindow !== window || nudgeBase.count != types.count {
            // SwiftUI 关窗驻留后从 Dock 重开会新建 NSWindow → 基准要重记（首次按钮还没建好时下次再记）。
            nudgeWindow = window
            nudgeBase = types.compactMap { window.standardWindowButton($0)?.frame.origin }
            guard nudgeBase.count == types.count else { nudgeBase = []; return }
        }
        for (i, type) in types.enumerated() {
            guard let button = window.standardWindowButton(type) else { return }
            let current = button.frame.origin
            let written = NSPoint(x: nudgeBase[i].x + trafficLightNudge.x,
                                  y: nudgeBase[i].y + trafficLightNudge.y)
            guard current != written else { continue }  // 还是我们写进去的值
            nudgeBase[i] = current                      // 否则：系统刚重排，当前值就是新基准
            button.setFrameOrigin(NSPoint(x: current.x + trafficLightNudge.x,
                                          y: current.y + trafficLightNudge.y))
        }
    }

    /// 系统重排标题栏后会复位，重排完补一次。
    func windowDidResize(_ notification: Notification) {
        reapplyTrafficLightNudge(notification)
    }

    /// 退出全屏时要补一次：实测 `willExit` 时 `styleMask` 还带 `.fullScreen`（会被跳过），
    /// 到 `didExit` 已清掉，此刻写立刻生效。
    func windowDidExitFullScreen(_ notification: Notification) {
        reapplyTrafficLightNudge(notification)
    }

    private func reapplyTrafficLightNudge(_ notification: Notification) {
        guard let window = notification.object as? NSWindow else { return }
        Self.applyTrafficLightNudge(window)
    }
}

@main
enum xhanHelperLauncher {
    /// 不能用 `@main` 直接挂在 App 上：CEF 的子进程分支必须赶在 NSApplication 起来之前跑。
    /// （macOS 上子进程由 Helper.app 承担，这条是兜底；`swiftc -typecheck` 覆盖不到本文件，只能真机验）
    static func main() {
        TestInstance.bootstrapIfNeeded()
        _ = XHCefRuntime.executeSubprocessIfNeeded()
        // 双保险（docs/bugs/095）：不保存/恢复窗口状态，避免零窗口持久化状态在下次启动被照搬。
        // ApplePersistenceIgnoreState 让 AppKit 直接忽略历史持久化状态（.restorationBehavior(.disabled) 不会清掉旧记录）。
        UserDefaults.standard.set(false, forKey: "NSQuitAlwaysKeepsWindows")
        UserDefaults.standard.set(true, forKey: "ApplePersistenceIgnoreState")
        xhanHelperMacApp.main()
    }
}

struct xhanHelperMacApp: App {
    init() {
        NotificationDelegateRegistrar.register()
    }

    @NSApplicationDelegateAdaptor(AppDelegate.self) var appDelegate
    @StateObject private var deviceManager = DeviceManager()
    @ObservedObject private var localBackend = LocalBackendManager.shared
    @ObservedObject private var lockController = LocalLockController.shared
    @StateObject private var colorSchemeManager = ColorSchemeManager()
    @StateObject private var resizeGhost = ResizeGhostState()
    @StateObject private var windowHandle = LocalWindowHandle()
    /// 窗口最小内容宽的唯一来源（ContentView 写、根视图读）。见 docs/bugs/033。
    @StateObject private var windowMinWidth = WindowMinWidthStore.shared
    @State private var isHoldingQuit = false
    @State private var holdProgress: Double = 0
    /// 用户首次配置窗口点了「稍后配置」→ 主窗口显示未配置空态（UI-4）。
    @State private var onboardingSkipped = false
    /// 首次配置页内容实测高度（`LocalOnboardingView.onContentHeight`）：窗口高度贴内容，无滚动条。
    @State private var onboardingContentHeight: CGFloat = 650
    /// 首次配置窗口是否已居中过（之后内容变化只改高度、顶部锚定，不再 center 免得窗口跳）。
    @State private var onboardingWindowCentered = false
    /// 是否已把窗口套用「主窗口默认尺寸」（一次性；老版本遗留的过小窗口借此放大到新默认）。
    @AppStorage("xhan_main_window_default_applied") private var windowDefaultSizeApplied = false

    var body: some Scene {
        // 单窗口场景（`Window`，不是 `WindowGroup`）：本 app 是「关窗驻留 + 点 Dock 唤回」的用法，
        // 而 `WindowGroup` 允许多窗口 —— 关窗后重新激活时 SwiftUI 会**再建一个**，旧窗口有时还活着
        // （例如被放到已断开的外接屏/iPad 那块屏的空间里），于是同时存在两份顶栏，`⌘1–6` 会落到
        // 看不见的那个窗口上（见 docs/bugs/038）。`Window` 只有一份，从根上消掉这类双窗口问题。
        Window("xhanHelper", id: "main") {
            Group {
                localBackendRoot
            }
            .environmentObject(colorSchemeManager)
            .environmentObject(FontSizeManager.shared)
            .preferredColorScheme(colorSchemeManager.selectedScheme.colorScheme)
            .toast()
            .lightbox()
            .browserDiagnostics()
            .glassWindow()
            .background(LocalWindowReader { window in
                windowHandle.window = window
                AppDelegate.primaryWindow = window
                // 挂 delegate 必须是「每拿到一个窗口就执行一次」：SwiftUI 在关窗驻留后从 Dock 重开时
                // 会新建 NSWindow，而 applicationDidFinishLaunching 早已跑完 —— 漏挂会让
                // windowWillResize / windowShouldClose 对这个窗口整体失效（见 docs/bugs/033）。
                window.delegate = appDelegate
                // 拿到主窗口即配置（别只等 will/didBecomeActive，否则首启可能停在系统标题栏）。
                AppDelegate.configureWindow(window)
                applyWindowSizeForOnboarding()
            })
            .onAppear { applyWindowSizeForOnboarding() }
            .onChange(of: onboardingGateVisible) { _, _ in applyWindowSizeForOnboarding() }
            .onChange(of: onboardingContentHeight) { _, _ in applyWindowSizeForOnboarding() }
            .onChange(of: localBackend.isConfigured) { _, configured in
                // 密钥被清掉（设置页「清除密钥」）→ 回到首次配置。
                if !configured { revealOnboarding() }
            }
            .task {
                // 后端可能在窗口渲染前就已 ready（空库秒起），补一次；否则交给 onChange。
                if localBackend.state == .ready {
                    LocalLockController.shared.start()
                    await deviceManager.onLocalBackendReady()
                }
                await LocalToolRegistry.shared.register(BrowserToolProvider.shared)
                ContentBlocker.load()
                MCPLog.setSink { message, isError in
                    Task { @MainActor in
                        if isError {
                            LogBuffer.shared.error(message)
                        } else {
                            LogBuffer.shared.info(message)
                        }
                    }
                }
                await MCPManager.shared.configure(store: MCPConfigStore.appStore)
                CommandAuthorizationStore.shared.load()
                LocalToolRegistry.shared.register(MCPMetaToolProvider(manager: MCPManager.shared))
                LocalToolRegistry.shared.register(ChartTool())
                LocalToolRegistry.shared.register(CalendarToolProvider())
                LocalToolRegistry.shared.register(FileSystemToolProvider())
                LocalToolRegistry.shared.register(ShellToolProvider(scope: .full))
                LocalToolRegistry.shared.register(ShellToolProvider(scope: .peek))
                AgentWorkspace.ensureExists()
                ToolOutputStore.shared.startHousekeeping()
            }
            .onChange(of: localBackend.state) { _, newState in
                if newState == .ready {
                    LocalLockController.shared.start()
                    Task { await deviceManager.onLocalBackendReady() }
                }
            }
            .onReceive(NotificationCenter.default.publisher(for: .holdToQuitChanged)) { notification in
                if let active = notification.userInfo?["isActive"] as? Bool {
                    isHoldingQuit = active
                }
                if let progress = notification.userInfo?["progress"] as? Double {
                    holdProgress = progress
                }
            }
            .overlay {
                if isHoldingQuit {
                    holdToQuitOverlay
                }
            }
            .overlay {
                // UI-10：运行期重新锁定（回前台 / 空闲 15 分钟）时罩住主窗口。
                if LocalBackendManager.isActive && lockController.isLocked {
                    LocalUnlockView {
                        Task { await LocalLockController.shared.unlock() }
                    }
                    .transition(.opacity)
                }
            }
        }
        .windowResizability(.contentMinSize)
        .defaultSize(Self.chatDefaultContentSize)
        .windowStyle(.hiddenTitleBar)
        // 上次退出时主窗处于关闭态/异常持久化，恢复流程会把「零窗口」状态照搬回来，首启与点 Dock 都不建主窗。
        // 主窗场景不参与窗口恢复（位置仍由 NSWindow Frame autosave 管），且启动/点 Dock 时强制呈现（macOS 15+；见 docs/bugs/095）。
        .restorationBehavior(.disabled)
        .defaultLaunchBehavior(.presented)
        .commands {
            CommandGroup(replacing: .help) {
                Button("xhanHelper 帮助") {
                    NotificationCenter.default.post(name: .xhanShowHelp, object: nil)
                }
                .keyboardShortcut("/", modifiers: [.command, .shift])
            }
        }

        Settings {
            MacSettingsView(deviceManager: deviceManager)
                .environmentObject(colorSchemeManager)
                .environmentObject(FontSizeManager.shared)
                .preferredColorScheme(colorSchemeManager.selectedScheme.colorScheme)
                .background(AppBackdrop())
                .overlay {
                    // 设置窗口是独立 Scene：不盖的话锁定期间照样能看明文密钥 / 点「浏览」。
                    if LocalBackendManager.isActive && lockController.isLocked {
                        LocalUnlockView {
                            Task { await LocalLockController.shared.unlock() }
                        }
                    }
                }
        }
    }

    private var holdToQuitOverlay: some View {
        ZStack {
            Color.black.opacity(0.2)

            VStack(spacing: 20) {
                ZStack {
                    Circle()
                        .stroke(.secondary.opacity(0.15), lineWidth: 5)
                        .frame(width: 56, height: 56)
                    Circle()
                        .trim(from: 0, to: holdProgress)
                        .stroke(XHColor.appAccent, style: StrokeStyle(lineWidth: 5, lineCap: .round))
                        .frame(width: 56, height: 56)
                        .rotationEffect(.degrees(-90))
                        .animation(.linear(duration: 0.05), value: holdProgress)
                    Image(systemName: "xmark")
                        .font(.system(size: 16, weight: .bold))
                        .foregroundColor(.secondary)
                }

                Text("长按 Command + Q 退出")
                    .font(.system(size: 16, weight: .medium))
            }
            .padding(32)
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 20))
            .shadow(color: .black.opacity(0.15), radius: 20, y: 8)
        }
        .ignoresSafeArea()
        .animation(.easeOut(duration: 0.15), value: isHoldingQuit)
    }

    // MARK: - 本地后端启动门（UI-2 / UI-3）

    @ViewBuilder
    private var localBackendRoot: some View {
        if !LocalBackendManager.isActive {
            // 逃生口：设置里显式填了「服务地址」，走原来的登录 / 云端寻址。
            accountRoot
        } else if !localBackend.isConfigured && !onboardingSkipped {
            // UI-1：首次配置（无密钥 → 不起后端，先填密钥）。
            LocalOnboardingView(
                onDone: { startLocalAfterConfig() },
                onSkip: { onboardingSkipped = true },
                onContentHeight: { onboardingContentHeight = $0 }
            )
        } else if !localBackend.isConfigured {
            // UI-4：跳过配置后的未配置空态。
            LocalNotConfiguredView(onConfigure: { onboardingSkipped = false })
        } else {
            switch localBackend.state {
            case .locked:
                // UI-10：Touch ID 解锁门（token 读取需要生物认证）。
                LocalUnlockView { localBackend.unlock() }
            case .ready:
                if deviceManager.isLoggedIn {
                    ContentView(deviceManager: deviceManager, resizeGhost: resizeGhost)
                        // 最小宽由 ContentView 实测后写进 store：这里声明给 SwiftUI，
                        // 它会被落到 NSWindow.contentMinSize（唯一被所有缩放路径尊重的执行器）。
                        .frame(minWidth: windowMinWidth.width, minHeight: 400)
                } else if let err = deviceManager.localBootstrapError {
                    // 后端起来了但载入会话失败：给错误态 + 重试，别让 UI 永久停在 spinner。
                    localBackendFailed(err) { Task { await deviceManager.onLocalBackendReady() } }
                } else {
                    localBackendStarting
                }
            case .idle, .starting:
                localBackendStarting
            case .failed(let reason):
                localBackendFailed(reason) { Task { await localBackend.restart() } }
            }
        }
    }

    /// UI-1 配置完成 → 起本地后端。
    private func startLocalAfterConfig() {
        LocalBackendManager.shared.start()
    }

    /// 是否正处于「首次配置」门（UI-1）。
    private var onboardingGateVisible: Bool {
        LocalBackendManager.isActive && !localBackend.isConfigured && !onboardingSkipped
    }

    /// 回到首次配置（UI-1）：清掉密钥后不能还杵在设置页里。
    /// 关掉设置等普通窗口（`canBecomeKey` 排除导出 PDF 的离屏窗口、`NSPanel` 排除驻留提示），把主窗口叫到前面。
    private func revealOnboarding() {
        onboardingSkipped = false
        let main = windowHandle.window
        for window in NSApp.windows
        where !(window is NSPanel) && window.canBecomeKey && window !== main {
            window.close()
        }
        main?.makeKeyAndOrderFront(nil)
    }

    /// 主窗口默认内容尺寸（全新安装 / 首次进主界面用；也用于把老版本遗留的过小窗口一次性放大）。
    private static let chatDefaultContentSize = CGSize(width: 1180, height: 800)

    /// 按当前屏幕可用区收一下，小外接屏不溢出（左右/上下各留 20）。
    private static func fittedChatDefaultSize(for window: NSWindow) -> CGSize {
        let visible = window.screen?.visibleFrame ?? NSScreen.main?.visibleFrame
            ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        return CGSize(width: min(chatDefaultContentSize.width, visible.width - 40),
                      height: min(chatDefaultContentSize.height, visible.height - 40))
    }

    /// UI-1 把窗口贴到内容：高度用 `LocalOnboardingView` 实测值（本页不滚动，故不预留死区），
    /// 宽度 = 内容 540 + 左右 24 内边距。内容变化时顶部锚定，避免展开/收起「高级」时窗口上下跳；
    /// 配置完成后恢复聊天默认尺寸。
    private func applyWindowSizeForOnboarding() {
        guard let window = windowHandle.window else { return }
        if onboardingGateVisible {
            let maxHeight = (window.screen?.visibleFrame.height ?? 900) - 24
            let height = min(max(onboardingContentHeight, 400), maxHeight)
            // hiddenTitleBar 下 setContentSize 设的是「内容矩形」，窗口 frame 会再加一个标题栏高；
            // 内容自己用负的底部留白（见 LocalOnboardingView）抵掉那个死区，这里按实测高设即可。
            let top = window.frame.maxY
            window.setContentSize(NSSize(width: 588, height: height))
            // setContentSize 以左下角为锚；改完把顶边放回原处，内容变化时窗口不上下跳。
            window.setFrameOrigin(NSPoint(x: window.frame.minX, y: top - window.frame.height))
            if !onboardingWindowCentered {
                onboardingWindowCentered = true
                window.center()
            }
        } else {
            onboardingWindowCentered = false
            let width = window.contentView?.frame.width ?? 0
            // <700：刚离开首次配置页（内容宽 588）→ 恢复聊天默认尺寸
            // !flag：老版本遗留的过小窗口（如 900×450）→ 一次性放大，之后尊重手动调整
            if width < 700 || !windowDefaultSizeApplied {
                windowDefaultSizeApplied = true
                window.setContentSize(Self.fittedChatDefaultSize(for: window))
                window.center()
            }
        }
    }

    @ViewBuilder
    private var accountRoot: some View {
        if deviceManager.isLoggedIn {
            ContentView(deviceManager: deviceManager, resizeGhost: resizeGhost)
                .frame(minWidth: windowMinWidth.width, minHeight: 400)
        } else {
            LoginMacView(deviceManager: deviceManager)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private var localBackendStarting: some View {
        VStack(spacing: 14) {
            ProgressView()
            Text("正在启动本地服务…")
                .foregroundColor(.secondary)
            Text("首次启动需初始化数据库，稍等片刻")
                .font(.caption)
                .foregroundColor(.secondary)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private func localBackendFailed(_ reason: String, retry: @escaping () -> Void) -> some View {
        VStack(spacing: 16) {
            Image(systemName: "exclamationmark.triangle")
                .font(.system(size: 36))
                .foregroundColor(.secondary)
            Text(reason)
                .font(.body)
                .foregroundColor(.secondary)
                .multilineTextAlignment(.center)
                .textSelection(.enabled)
                .frame(maxWidth: 560)
            HStack(spacing: 12) {
                Button("查看日志") { NSWorkspace.shared.open(localBackend.logFileURL) }
                Button("重试", action: retry)
                    .keyboardShortcut(.defaultAction)
            }
            // Touch ID 凭据读不出来时，「重试」只会再撞同一堵墙——给一个真正的出口。
            if LocalAuthService.shared.isActive {
                LocalTouchIDRecoveryLink()
            }
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

// MARK: - Settings

struct MacSettingsView: View {
    @ObservedObject var deviceManager: DeviceManager
    @EnvironmentObject var colorSchemeManager: ColorSchemeManager
    @AppStorage(LocalPaths.scoped("xhan_l3_alert_sound")) private var l3AlertSound = true
    // 提醒是否写成日历事件（默认开；Debug 构建默认关，见 ReminderCalendarMirror.defaultEnabled）
    @AppStorage(ReminderCalendarMirror.enabledKey) private var reminderSyncToCalendar = ReminderCalendarMirror.defaultEnabled
    @State private var calendarStatus = ""
    @State private var calendarAuthorized = false
    @State private var mirroredEventCount = 0
    @State private var showCalendarPurgeConfirm = false
    // key/默认值见 LongReplyAlert（唯一事实来源）；key 带环境后缀，dev/prod 不串味
    @AppStorage(LongReplyAlert.soundKey) private var longReplyAlertSound = LongReplyAlert.defaultSoundEnabled
    @AppStorage(LongReplyAlert.secondsKey) private var longReplyAlertSeconds = LongReplyAlert.defaultSeconds
    @State private var showClearCacheAlert = false
    @State private var showAddDirSheet = false
    @State private var showAddExemptSheet = false
    @State private var showFileAdvanced = false
    @State private var authorizedDirs: [String] = DirectoryAuthorizationManager.shared.permanentDirs
    @State private var exemptPaths: [String] = SensitiveFileBlocker.exemptPaths
    @State private var showHardBlockedAlert = false
    @State private var hardBlockedPath = ""
    // 主动发现（opt-in reflection）：服务端持久化开关 + 阈值
    @State private var reflectionConfig: ProactiveReflectionConfig?
    @State private var reflectionLoading = false
    @State private var reflectionSaving = false
    @State private var reflectionError: String?
    @ObservedObject private var notificationManager = NotificationManager.shared

    // 语音音色：服务端下发白名单，选择存本地（空 = 默认）。
    @AppStorage(VoicePreference.speakerKey) private var storedSpeaker = ""
    // 近场电平闸：off / loose / standard / near，默认 off（与加闸之前完全一致）
    @AppStorage(VoicePreference.nearFieldKey) private var nearFieldRaw = VoicePreference.nearFieldDefault
    @State private var voiceConfig: VoiceConfigInfo?
    @State private var voiceSpeaker = ""
    @State private var voiceNotice: String?
    @State private var previewPlayer: AVAudioPlayer?
    @State private var previewLoading = false
    @State private var previewRequest: Task<Void, Never>?
    @State private var previewTask: Task<Void, Never>?

    private static let previewText = "你好，我是你的聊天助手，今天过得怎么样？"

    private var voiceReady: Bool {
        guard let cfg = voiceConfig, cfg.ready, let list = cfg.speakers, !list.isEmpty else { return false }
        return true
    }

    private var voiceSpeakers: [VoiceSpeaker] { voiceConfig?.speakers ?? [] }

    private var speakerBinding: Binding<String> {
        Binding(
            get: { voiceSpeaker },
            set: { newValue in
                voiceSpeaker = newValue
                storedSpeaker = newValue
                voiceNotice = nil
                stopVoicePreview()
            }
        )
    }

    private func loadVoiceConfig() async {
        let token = deviceManager.token ?? ""
        guard !deviceManager.baseURL.isEmpty, !token.isEmpty else { return }
        do {
            let cfg = try await apiClient.getVoiceConfig()
            voiceConfig = cfg
            guard cfg.ready, let list = cfg.speakers, !list.isEmpty else { return }
            if !storedSpeaker.isEmpty, !list.contains(where: { $0.id == storedSpeaker }) {
                let fallbackName = list.first(where: { $0.id == cfg.speaker })?.name ?? cfg.speaker
                voiceNotice = "已选音色不可用，已切回 \(fallbackName)"
                storedSpeaker = ""
                voiceSpeaker = cfg.speaker
            } else {
                voiceSpeaker = storedSpeaker.isEmpty ? cfg.speaker : storedSpeaker
            }
        } catch {
            // 未启用 / 网络失败：整组不渲染，记一条日志即可。
            LogBuffer.shared.diag("voice config unavailable: \(error.localizedDescription)")
            voiceConfig = nil
        }
    }

    private func loadReflectionConfig() async {
        let token = deviceManager.token ?? ""
        guard !deviceManager.baseURL.isEmpty, !token.isEmpty else {
            reflectionConfig = nil
            reflectionError = nil
            return
        }
        reflectionLoading = true
        reflectionError = nil
        defer { reflectionLoading = false }
        do {
            reflectionConfig = try await apiClient.proactiveGetReflection()
        } catch {
            LogBuffer.shared.warning("[Proactive] load reflection settings failed: \(error.localizedDescription)")
            if reflectionConfig == nil { reflectionConfig = ProactiveReflectionConfig() }
            reflectionError = "加载主动发现设置失败：\(error.localizedDescription)"
        }
    }

    private func setReflectionEnabled(_ enabled: Bool) {
        guard !reflectionSaving else { return }
        let previous = reflectionConfig
        reflectionSaving = true
        reflectionError = nil
        if var current = reflectionConfig {
            current.enabled = enabled
            reflectionConfig = current
        }
        if enabled {
            // 在用户明确开启的语境下请求通知权限；已拒绝则保持开关可用并展示去系统设置入口。
            // UI 测试实例跳过系统权限框，避免模态弹窗卡住既有用例。
            Task {
                _ = await notificationManager.requestProactiveAuthorizationIfNeeded()
            }
        }
        Task {
            defer { reflectionSaving = false }
            do {
                let updated = try await apiClient.proactiveSetReflection(enabled: enabled)
                reflectionConfig = updated
                ProactiveClientService.shared.refreshReflectionConfig()
            } catch {
                reflectionConfig = previous
                reflectionError = "保存主动发现设置失败：\(error.localizedDescription)"
                LogBuffer.shared.warning("[Proactive] save reflection settings failed: \(error.localizedDescription)")
            }
        }
    }

    private func toggleVoicePreview() {
        if previewPlayer != nil {
            stopVoicePreview()
            return
        }
        guard !previewLoading, voiceReady else { return }
        // 聊天窗可能正在朗读：先让它停。
        NotificationCenter.default.post(name: .voicePreviewWillStart, object: nil)
        previewLoading = true
        let speaker = voiceSpeaker
        previewRequest?.cancel()
        previewRequest = Task {
            do {
                let data = try await apiClient.synthesizeSpeech(text: Self.previewText, speaker: speaker)
                // 关闭设置窗 / 切换音色会取消请求：别再出声。
                guard !Task.isCancelled else { return }
                previewLoading = false
                let player = try AVAudioPlayer(data: data)
                previewPlayer = player
                player.play()
                watchPreviewEnd()
            } catch {
                guard !Task.isCancelled else { return }
                previewLoading = false
                LogBuffer.shared.error("voice preview failed: \(error.localizedDescription)")
                ToastCenter.shared.show("试听失败")
            }
        }
    }

    private func watchPreviewEnd() {
        previewTask?.cancel()
        previewTask = Task {
            while let player = previewPlayer, player.isPlaying {
                try? await Task.sleep(for: .milliseconds(200))
            }
            guard !Task.isCancelled else { return }
            stopVoicePreview()
        }
    }

    private func stopVoicePreview() {
        previewRequest?.cancel()
        previewRequest = nil
        previewTask?.cancel()
        previewTask = nil
        previewLoading = false
        previewPlayer?.stop()
        previewPlayer = nil
    }

    private var apiClient: APIClient {
        APIClient(baseURL: deviceManager.baseURL, token: deviceManager.token ?? "")
    }

    private func refreshCalendarStatus() {
        calendarStatus = CalendarStore.shared.statusText
        calendarAuthorized = CalendarStore.shared.isAuthorized
        mirroredEventCount = ReminderCalendarMirror.shared.mirroredCount
    }

    var body: some View {
        Form {
            Section("外观") {
                Picker("", selection: Binding(
                    get: { colorSchemeManager.selectedScheme },
                    set: { newValue in
                        DispatchQueue.main.async {
                            colorSchemeManager.selectedScheme = newValue
                        }
                    }
                )) {
                    ForEach(AppColorScheme.allCases, id: \.self) { scheme in
                        Text(scheme.label).tag(scheme)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
            }

            Section("主动发现") {
                if reflectionLoading && reflectionConfig == nil {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small)
                        Text("加载中…").foregroundStyle(.secondary)
                    }
                } else if let cfg = reflectionConfig {
                    Toggle("主动发现", isOn: Binding(
                        get: { cfg.enabled },
                        set: { newValue in setReflectionEnabled(newValue) }
                    ))
                    .disabled(reflectionSaving)
                    .accessibilityIdentifier("settings.reflection.toggle")
                    Text("开启后，Mac 连续活跃使用约 30 分钟时，助手会联网找可能对你有用的新信息，或对近期未闭环的事问一次；每天最多评估 2 次，没有值得说的不通知。只读记忆/事件/投递历史，可联网搜索并后台只读打开网页（不写文件、不点击、不操作你的页面），可随时关闭。")
                        .font(.caption)
                        .foregroundStyle(.secondary)

                    HStack(spacing: 7) {
                        Image(systemName: "bell")
                            .font(.system(size: 12, weight: .medium))
                            .foregroundStyle(.secondary)
                        Text("系统通知")
                        Spacer()
                        switch notificationManager.proactiveAuthState {
                        case .authorized:
                            HStack(spacing: 4) {
                                Image(systemName: "checkmark.circle.fill")
                                    .foregroundStyle(XHColor.appAccent.opacity(0.85))
                                Text("已开启")
                                    .foregroundStyle(.secondary)
                            }
                        case .denied:
                            HStack(spacing: 8) {
                                HStack(spacing: 4) {
                                    Image(systemName: "exclamationmark.circle.fill")
                                    Text("未开启")
                                }
                                .foregroundStyle(.orange)
                                Button("去系统设置") {
                                    ProactiveSystemSettings.openNotificationSettings()
                                }
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                            }
                        case .notDetermined:
                            HStack(spacing: 8) {
                                Text("未开启")
                                    .foregroundStyle(.secondary)
                                Button("开启通知") {
                                    Task { _ = await notificationManager.requestAuthorization() }
                                }
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                            }
                        }
                    }
                    .font(.system(size: 12.5, weight: .medium))

                    if cfg.enabled && notificationManager.proactiveAuthState == .denied {
                        Text("通知未开启：主动发现结果会留在应用内「待查看」，不会发系统通知。")
                            .font(.caption)
                            .foregroundStyle(.orange)
                    }
                }
                if let reflectionError {
                    Text(reflectionError)
                        .font(.caption)
                        .foregroundStyle(.orange)
                }
            }

            if voiceReady {
                Section("语音") {
                    HStack {
                        Text("音色")
                        Spacer()
                        Picker("", selection: speakerBinding) {
                            ForEach(voiceSpeakers) { speaker in
                                Text(speaker.name).tag(speaker.id)
                            }
                        }
                        .labelsHidden()
                        .pickerStyle(.menu)
                        .fixedSize()
                        Button {
                            toggleVoicePreview()
                        } label: {
                            if previewLoading {
                                ProgressView().controlSize(.small)
                            } else {
                                Image(systemName: previewPlayer != nil ? "stop.fill" : "play.fill")
                            }
                        }
                        .buttonStyle(.borderless)
                        .disabled(previewLoading)
                        .help(previewPlayer != nil ? "停止试听" : "试听当前音色")
                    }
                    if let voiceNotice {
                        Text(voiceNotice)
                            .font(.caption)
                            .foregroundStyle(.orange)
                    }
                    Text("音色只影响语音回复的朗读；切换后下一句生效。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Picker("只响应近处的声音", selection: $nearFieldRaw) {
                        ForEach(NearFieldGate.Sensitivity.allCases) { option in
                            Text(option.label).tag(option.rawValue)
                        }
                    }
                    .pickerStyle(.segmented)
                    Text("关闭＝和以前一样。标准档会忽略远处（隔壁房间）的说话声；"
                         + "被忽略时会有提示，离麦克风远一点说话被吞就切「宽松」。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }

            Section {
                Toggle("提示音", isOn: $l3AlertSound)
                Toggle("久等回复完成提示音", isOn: $longReplyAlertSound)
                Picker("久等阈值", selection: $longReplyAlertSeconds) {
                    if LocalPaths.isDev {
                        Text("1 秒（测试用）").tag(1)
                    }
                    Text("5 秒").tag(5)
                    Text("2 分钟").tag(120)
                    Text("3 分钟").tag(180)
                    Text("5 分钟").tag(300)
                }
                .disabled(!longReplyAlertSound)

                Text("提醒与日历")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .padding(.top, 4)

                Toggle("提醒同步到日历", isOn: $reminderSyncToCalendar)
                Text("开启后新提醒会写成日历事件，到点由日历闹钟提醒，iCloud 会自动同步到手机；写不进日历时回退为系统通知。")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                HStack {
                    Text("日历访问权限")
                    Spacer()
                    Text(calendarStatus).foregroundStyle(.secondary)
                    Button("请求权限") {
                        Task {
                            _ = await CalendarStore.shared.ensureAccess()
                            refreshCalendarStatus()
                        }
                    }
                }
                .task { refreshCalendarStatus() }
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
                    refreshCalendarStatus()
                }
                if !calendarAuthorized {
                    Text("未授权时提醒只在 Mac 上响（系统通知），不会同步到手机。")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                HStack {
                    Text("已写入日历的提醒事件")
                    Spacer()
                    Text("\(mirroredEventCount) 条").foregroundStyle(.secondary)
                    Button("清理…") { showCalendarPurgeConfirm = true }
                        .disabled(mirroredEventCount == 0)
                }
                .confirmationDialog("删除已写入日历的提醒事件？", isPresented: $showCalendarPurgeConfirm, titleVisibility: .visible) {
                    Button("删除 \(mirroredEventCount) 条", role: .destructive) {
                        Task {
                            _ = await ReminderCalendarMirror.shared.purgeAll()
                            refreshCalendarStatus()
                        }
                    }
                    Button("取消", role: .cancel) {}
                } message: {
                    Text("会经 iCloud 同步删除到其他设备；你在日历里对这些事件做过的修改会一起丢失。这些提醒之后改为系统通知，不会再写回日历。")
                }
            } header: {
                Text("提醒")
            }

            Section {
                ForEach(authorizedDirs, id: \.self) { dir in
                    HStack {
                        Text(dir)
                            .font(.system(.body, design: .monospaced))
                            .lineLimit(1)
                            .truncationMode(.middle)
                        Spacer()
                        Button {
                            DirectoryAuthorizationManager.shared.removePermanent(dir)
                            authorizedDirs = DirectoryAuthorizationManager.shared.permanentDirs
                        } label: {
                            Image(systemName: "xmark.circle.fill")
                                .foregroundStyle(.secondary)
                        }
                        .buttonStyle(.plain)
                    }
                }
                if authorizedDirs.isEmpty {
                    Text("暂无永久授权目录")
                        .foregroundStyle(.secondary)
                        .font(.subheadline)
                }
                Button {
                    showAddDirSheet = true
                } label: {
                    Label("添加授权目录", systemImage: "plus")
                }
                .buttonStyle(.borderless)
                .padding(.top, 4)

                Button {
                    withAnimation(.easeInOut(duration: 0.15)) {
                        showFileAdvanced.toggle()
                    }
                } label: {
                    HStack {
                        Text("高级")
                        Spacer()
                        Text("敏感豁免 · 内部目录")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        Image(systemName: "chevron.right")
                            .font(.system(size: 10, weight: .semibold))
                            .foregroundStyle(.tertiary)
                            .rotationEffect(.degrees(showFileAdvanced ? 90 : 0))
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)

                if showFileAdvanced {
                    HStack {
                        Text("敏感文件豁免")
                        Spacer()
                        if exemptPaths.isEmpty {
                            Text("暂无")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        Button("添加…") {
                            showAddExemptSheet = true
                        }
                        .buttonStyle(.borderless)
                    }
                    ForEach(exemptPaths, id: \.self) { path in
                        HStack {
                            Text(path)
                                .font(.system(.body, design: .monospaced))
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Spacer()
                            Button {
                                SensitiveFileBlocker.removeExemption(path)
                                exemptPaths = SensitiveFileBlocker.exemptPaths
                            } label: {
                                Image(systemName: "xmark.circle.fill")
                                    .foregroundStyle(.secondary)
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("Agent 工作区（隐式授权，可读写）")
                                .font(.system(.body, design: .monospaced))
                            Text(AgentWorkspace.rootPath)
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }
                        Spacer()
                        Button("在访达中打开") {
                            AgentWorkspace.ensureExists()
                            NSWorkspace.shared.open(URL(fileURLWithPath: AgentWorkspace.rootPath))
                        }
                        .buttonStyle(.borderless)
                    }
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("工具输出溢出目录（只读，仅 fs 工具可读）")
                                .font(.system(.body, design: .monospaced))
                            Text(ToolOutputStore.shared.rootPath)
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }
                        Spacer()
                        Button("在访达中打开") {
                            NSWorkspace.shared.open(URL(fileURLWithPath: ToolOutputStore.shared.rootPath))
                        }
                        .buttonStyle(.borderless)
                    }
                }
            } header: {
                Text("文件与权限")
            }
            .sheet(isPresented: $showAddDirSheet) {
                AddDirView { dir in
                    DirectoryAuthorizationManager.shared.authorize(dir, permanent: true)
                    authorizedDirs = DirectoryAuthorizationManager.shared.permanentDirs
                }
            }
            .sheet(isPresented: $showAddExemptSheet) {
                AddDirView(
                    title: "添加敏感文件豁免",
                    message: "添加后，该路径将跳过敏感文件拦截（如 .env、.git 内部等）。\n豁免只解除敏感锁，仍受「文件与权限」约束。",
                    allowFiles: true,
                    chooseMessage: "选择要豁免的文件或目录"
                ) { path in
                    if SensitiveFileBlocker.isHardBlocked(path) {
                        hardBlockedPath = path
                        showHardBlockedAlert = true
                    } else {
                        SensitiveFileBlocker.addExemption(path)
                        exemptPaths = SensitiveFileBlocker.exemptPaths
                    }
                }
            }
            .alert("该路径硬性拦截，不可豁免", isPresented: $showHardBlockedAlert) {
                Button("知道了", role: .cancel) {}
            } message: {
                Text("\(hardBlockedPath)\n\n属于高危路径（如 shell 启动文件、.ssh、系统凭证等），为防止任意代码执行与凭证泄露，agent 与用户都无法放行。")
            }

            Section {
                Button {
                    showClearCacheAlert = true
                } label: {
                    Label("清除本地缓存", systemImage: "trash")
                }
                .buttonStyle(.borderless)
                .foregroundStyle(.secondary)

                Button("退出登录", role: .destructive) {
                    Task { await deviceManager.logout() }
                }
                .tint(.red)
            } header: {
                Text("维护")
            }
            .alert("确认清除", isPresented: $showClearCacheAlert) {
                Button("取消", role: .cancel) {}
                Button("清除", role: .destructive) {
                    ArtifactHTMLCache.shared.clearAll()
                    ToolOutputStore.shared.clearAll()
                }
            } message: {
                Text("将清除已下载的灵阅页面与工具临时文件，下次打开会重新下载。聊天记录、图表卡和文档不受影响。")
            }
        }
        .formStyle(.grouped)
        .task {
            await loadVoiceConfig()
            await loadReflectionConfig()
            await notificationManager.refreshProactiveAuthState()
        }
        .onDisappear { stopVoicePreview() }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            Task { await notificationManager.refreshProactiveAuthState() }
        }
        // 让窗口底图（AppBackdrop）透出内容区；设置窗标题栏仍为系统原生（D9）。
        .scrollContentBackground(.hidden)
        .tint(XHColor.appAccent)
        .fixedSize(horizontal: true, vertical: false)
        .padding(.horizontal, 16)
        .frame(minWidth: 380)
    }
}

// MARK: - Login

struct LoginMacView: View {
    @ObservedObject var deviceManager: DeviceManager
    @Environment(\.scenePhase) private var scenePhase
    @State private var username = ""
    @State private var password = ""
    @State private var isRegisterMode = false
    @State private var isLoading = false
    @State private var highlightedIndex = 0
    @FocusState private var focusedField: Field?

    private enum Field { case username, password }

    private var usernameSuggestions: [String] {
        let typed = username.trimmingCharacters(in: .whitespaces)
        guard !typed.isEmpty else { return [] }
        return deviceManager.knownUsernames.filter {
            $0 != typed && $0.lowercased().hasPrefix(typed.lowercased())
        }
    }

    private func moveHighlight(_ delta: Int) {
        let count = usernameSuggestions.count
        guard count > 0 else { return }
        highlightedIndex = min(max(highlightedIndex + delta, 0), count - 1)
    }

    private func applyHighlightedSuggestion() {
        guard !usernameSuggestions.isEmpty else { return }
        username = usernameSuggestions[min(highlightedIndex, usernameSuggestions.count - 1)]
        focusedField = .password
    }

    private var suggestionList: some View {
        VStack(spacing: 0) {
            ForEach(Array(usernameSuggestions.enumerated()), id: \.element) { index, name in
                Button {
                    username = name
                    focusedField = .password
                } label: {
                    HStack(spacing: 8) {
                        Image(systemName: "person.circle")
                            .foregroundStyle(.secondary)
                        Text(name)
                        Spacer()
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, 6)
                    .background(
                        highlightedIndex == index
                            ? Color.accentColor.opacity(0.2)
                            : Color.clear
                    )
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .onHover { hovering in
                    if hovering { highlightedIndex = index }
                }
            }
        }
        .frame(width: 260)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 6))
        .overlay(
            RoundedRectangle(cornerRadius: 6)
                .stroke(Color.primary.opacity(0.1), lineWidth: 1)
        )
        .shadow(radius: 6, y: 2)
    }

    var body: some View {
        VStack(spacing: 24) {
            Spacer()

            Image(systemName: "bubble.left.and.bubble.right.fill")
                .font(.system(size: 56))
                .foregroundColor(XHColor.appAccent)
                .padding(.bottom, 4)

            Text("xhanHelper")
                .font(.system(size: 28, weight: .bold))

            if deviceManager.sessionExpired {
                Text("登录已失效，请重新登录")
                    .font(.caption)
                    .foregroundStyle(.orange)
            }

            VStack(spacing: 12) {
                TextField("用户名", text: $username)
                    .textFieldStyle(.roundedBorder)
                    .frame(maxWidth: 260)
                    .focused($focusedField, equals: .username)
                    .onChange(of: username) { _, _ in highlightedIndex = 0 }
                    .onKeyPress(.downArrow) {
                        guard !usernameSuggestions.isEmpty else { return .ignored }
                        moveHighlight(1)
                        return .handled
                    }
                    .onKeyPress(.upArrow) {
                        guard !usernameSuggestions.isEmpty else { return .ignored }
                        moveHighlight(-1)
                        return .handled
                    }
                    .overlay(alignment: .top) {
                        if focusedField == .username && !usernameSuggestions.isEmpty {
                            suggestionList.offset(y: 30)
                        }
                    }
                    .zIndex(1)

                SecureField("密码", text: $password)
                    .textFieldStyle(.roundedBorder)
                    .frame(maxWidth: 260)
                    .focused($focusedField, equals: .password)
            }
            .onSubmit {
                if focusedField == .username && !usernameSuggestions.isEmpty {
                    applyHighlightedSuggestion()
                } else {
                    Task { await performAuth() }
                }
            }

            if isLoading {
                ProgressView()
                    .scaleEffect(0.8)
            } else {
                Button(isRegisterMode ? "注册" : "登录") {
                    Task { await performAuth() }
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .disabled(username.isEmpty || password.isEmpty)
                .frame(maxWidth: 260)

                Button(isRegisterMode ? "已有账号？登录" : "没有账号？注册") {
                    isRegisterMode.toggle()
                }
                .font(.caption)
                .buttonStyle(.link)
            }

            Spacer()
        }
        .onAppear { Task { await deviceManager.verifySessionOnForeground() } }
        .onChange(of: scenePhase) { _, newPhase in
            guard newPhase == .active else { return }
            Task { await deviceManager.verifySessionOnForeground() }
        }
    }

    private func performAuth() async {
        isLoading = true
        do {
            if isRegisterMode {
                try await deviceManager.register(username: username, password: password)
            } else {
                try await deviceManager.login(username: username, password: password)
            }
        } catch {
            ToastCenter.shared.show(ToastCenter.friendlyErrorText(error, action: isRegisterMode ? "注册" : "登录"))
        }
        isLoading = false
    }
}

// MARK: - 添加授权目录

struct AddDirView: View {
    var title = "添加授权目录"
    var message = "xhanHelper 将永久获得此目录及其子目录的只读访问权限。\n敏感文件（如 .env、SSH 密钥等）始终会被拦截。"
    var allowFiles = false
    var chooseMessage = "选择要授权的目录"
    let onSelect: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var pathText = ""
    @State private var showOpenPanel = false

    var body: some View {
        VStack(spacing: 20) {
            Text(title)
                .font(.headline)

            Text(message)
                .font(.subheadline)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)

            HStack {
                TextField("输入目录路径", text: $pathText)
                    .textFieldStyle(.roundedBorder)
                Button("浏览…") {
                    showOpenPanel = true
                }
                .buttonStyle(.bordered)
            }
            .frame(maxWidth: 400)
            .onAppear {
                DispatchQueue.main.async {
                    showOpenPanel = true
                }
            }

            HStack(spacing: 12) {
                Button("取消") {
                    dismiss()
                }
                .keyboardShortcut(.escape)

                Button("添加") {
                    let resolved = (pathText as NSString).expandingTildeInPath
                    let standardized = (resolved as NSString).standardizingPath
                    guard !standardized.isEmpty else { return }
                    onSelect(standardized)
                    dismiss()
                }
                .keyboardShortcut(.return)
                .disabled(pathText.trimmingCharacters(in: .whitespaces).isEmpty)
            }
            .padding(.top, 8)
        }
        .padding(24)
        .frame(minWidth: 400)
        .background(
            OpenDirectoryPanel(
                isPresented: $showOpenPanel,
                allowFiles: allowFiles,
                chooseMessage: chooseMessage,
                onSelect: { url in
                    pathText = url.path
                }
            )
        )
    }
}

struct OpenDirectoryPanel: NSViewRepresentable {
    @Binding var isPresented: Bool
    var allowFiles = false
    var chooseMessage = "选择要授权的目录"
    let onSelect: (URL) -> Void

    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        DispatchQueue.main.async {
            guard isPresented else { return }
            let panel = NSOpenPanel()
            panel.canChooseDirectories = true
            panel.canChooseFiles = allowFiles
            panel.allowsMultipleSelection = false
            panel.prompt = "选择"
            panel.message = chooseMessage
            panel.begin { response in
                if response == .OK, let url = panel.url {
                    onSelect(url)
                }
                isPresented = false
            }
        }
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {}
}
