#if os(macOS)
import Foundation

extension LaunchTipsStore {
    /// App 内单例：键按 dev/prod 分域（`LocalPaths` 不进 SwiftPM 纯逻辑包）。
    static let shared = LaunchTipsStore(
        enabledKey: LocalPaths.scoped("xhan_launch_tips_enabled"),
        shownKey: LocalPaths.scoped("xhan_launch_tips_shown"),
        catalogKey: LocalPaths.scoped("xhan_launch_tips_catalog")
    )
}
#endif
