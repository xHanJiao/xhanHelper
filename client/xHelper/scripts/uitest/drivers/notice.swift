// UI 测试提示蒙版：全屏淡黑 + 居中提示，忽略鼠标、不抢焦点/键盘。
// 只在侵入用例（物理鼠标/键盘）期间由 conftest 起停；非侵入用例不显示。
// 由 run_uitest.sh 预编译为二进制，kill 进程即消失。
import AppKit

let title = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "UI 测试进行中"
let subtitle = CommandLine.arguments.count > 2 ? CommandLine.arguments[2] : "独占鼠标与键盘 · 中止：uitestd stop"

final class NoticeWindow: NSWindow {
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }
}

final class NoticeDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        for screen in NSScreen.screens {
            let window = NoticeWindow(
                contentRect: screen.frame,
                styleMask: .borderless,
                backing: .buffered,
                defer: false
            )
            window.level = .screenSaver
            window.isOpaque = false
            window.backgroundColor = NSColor.black.withAlphaComponent(0.55)
            window.ignoresMouseEvents = true
            window.hasShadow = false
            window.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]

            let container = NSView(frame: screen.frame)
            container.wantsLayer = true

            let titleLabel = NSTextField(labelWithString: title)
            titleLabel.font = .systemFont(ofSize: 30, weight: .semibold)
            titleLabel.textColor = .white
            titleLabel.alignment = .center

            let subtitleLabel = NSTextField(labelWithString: subtitle)
            subtitleLabel.font = .systemFont(ofSize: 14)
            subtitleLabel.textColor = NSColor.white.withAlphaComponent(0.75)
            subtitleLabel.alignment = .center

            let stack = NSStackView(views: [titleLabel, subtitleLabel])
            stack.orientation = .vertical
            stack.spacing = 10
            stack.translatesAutoresizingMaskIntoConstraints = false
            container.addSubview(stack)
            NSLayoutConstraint.activate([
                stack.centerXAnchor.constraint(equalTo: container.centerXAnchor),
                stack.centerYAnchor.constraint(equalTo: container.centerYAnchor),
                stack.leadingAnchor.constraint(greaterThanOrEqualTo: container.leadingAnchor, constant: 24),
                stack.trailingAnchor.constraint(lessThanOrEqualTo: container.trailingAnchor, constant: -24),
            ])

            window.contentView = container
            window.orderFrontRegardless()
        }
    }
}

let app = NSApplication.shared
let delegate = NoticeDelegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)

// pytest 被 SIGKILL 时子进程会被过继：父进程变了就自己退出，别留一块关不掉的蒙版。
let parentPID = getppid()
Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { _ in
    if getppid() != parentPID { exit(0) }
}

app.run()
